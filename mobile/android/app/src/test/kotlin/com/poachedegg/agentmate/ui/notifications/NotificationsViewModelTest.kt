package com.poachedegg.agentmate.ui.notifications

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.InboxAction
import com.poachedegg.agentmate.data.remote.dto.InboxItem
import com.poachedegg.agentmate.data.remote.dto.InboxKind
import com.poachedegg.agentmate.data.remote.dto.InboxPage
import com.poachedegg.agentmate.data.remote.dto.InboxState
import com.poachedegg.agentmate.data.remote.dto.InboxSummary
import com.poachedegg.agentmate.data.repository.InboxRepository
import com.poachedegg.agentmate.notifications.FakeExactAlarm
import com.poachedegg.agentmate.notifications.FakeGateStore
import com.poachedegg.agentmate.notifications.FakeSnapshotStore
import com.poachedegg.agentmate.notifications.FakeSystemNotifier
import com.poachedegg.agentmate.notifications.ForegroundTracker
import com.poachedegg.agentmate.notifications.NotificationCenter
import com.poachedegg.agentmate.notifications.NotificationDataKeys
import com.poachedegg.agentmate.notifications.NotificationDestination
import com.poachedegg.agentmate.notifications.NotificationType
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import kotlinx.coroutines.withTimeout
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 通知中心页（收件箱）ViewModel 单测（假仓库 + 假存储，不连真实服务）：
 * 首屏三态、页签与状态筛选的重拉参数、提醒完成 / 推迟（含 13905 固定提示）、
 * 归档 / 移回、全部已读、归档已处理项、点击已读并跳转、实时事件按筛选插入、
 * 摘要与角标校准。
 */

/** 领域侧的一条收件箱项（测试用便捷构造） */
private fun inboxItem(
    id: String,
    kind: InboxKind = InboxKind.NOTICE,
    state: InboxState = InboxState.OPEN,
    readAt: String? = null,
    actions: List<InboxAction> = emptyList(),
    type: String = "system",
    title: String = "标题$id",
    body: String = "正文$id",
) = InboxItem(
    id = id,
    type = type,
    kind = kind,
    state = state,
    resolution = null,
    title = title,
    body = body,
    data = emptyMap(),
    readAt = readAt,
    resolvedAt = null,
    archivedAt = null,
    createdAt = "2026-11-28T09:00:00+08:00",
    actions = actions,
)

private fun pageOf(
    vararg items: InboxItem,
    total: Int = items.size,
    page: Int = 1,
) = InboxPage(
    items = items.toList(),
    total = total,
    page = page,
    pageSize = 20,
    unreadCount = items.count { it.readAt == null },
)

/** 筛选参数的记录（断言页签 / 状态切换传对了查询参数） */
private data class ListQuery(val kind: InboxKind?, val state: InboxState?, val page: Int)

@OptIn(ExperimentalCoroutinesApi::class)
class NotificationsViewModelTest {

    private fun runTest2(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return kotlinx.coroutines.test.runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    @Before
    fun setUp() {
        Dispatchers.setMain(UnconfinedTestDispatcher())
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    private fun newViewModel(
        repository: FakeInboxRepository = FakeInboxRepository(),
        center: NotificationCenter = NotificationCenter(FakeSystemNotifier(), ForegroundTracker()),
    ): NotificationsViewModel = NotificationsViewModel(
        repository = repository,
        notificationCenter = center,
        gateStore = FakeGateStore(),
        exactAlarmCapability = FakeExactAlarm(true),
        snapshotStore = FakeSnapshotStore(),
    )

    // ---- 列表三态 ----

    @Test
    fun `首屏加载成功展示列表并取摘要`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a"), inboxItem("b", readAt = "r")))
        repo.summaryResult = Result.success(InboxSummary(unread = 1, openTotal = 2, openConfirms = 0, openReminders = 0, byKind = mapOf("notice" to 2)))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        assertFalse(vm.uiState.value.isLoading)
        assertEquals(listOf("a", "b"), vm.uiState.value.items.map { it.id })
        assertNull(vm.uiState.value.error)
        // 默认筛选：全部页签 + 待处理
        assertEquals(ListQuery(kind = null, state = InboxState.OPEN, page = 1), repo.listCalls.single())
        assertEquals(1, repo.summaryCalls)
        assertEquals(1, vm.uiState.value.summary?.unread)
    }

    @Test
    fun `首屏失败展示错误并可重试`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.failure(IllegalStateException("网络开小差"))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        assertEquals("网络开小差", vm.uiState.value.error)

        repo.listResults += Result.success(pageOf(inboxItem("a")))
        vm.refresh()
        withTimeout(1000) { vm.uiState.first { it.error == null } }
        assertEquals(listOf("a"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `首屏成功按摘要校准铃铛角标`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a")))
        repo.summaryResult = Result.success(InboxSummary(unread = 7, openTotal = 1, openConfirms = 0, openReminders = 0, byKind = emptyMap()))
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        newViewModel(repository = repo, center = center)
        withTimeout(1000) { center.unreadCount.first { it == 7 } }
        assertEquals(7, center.unreadCount.value)
    }

    // ---- 页签与筛选 ----

    @Test
    fun `切分类页签带kind参数回到第一页重拉`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a")))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        repo.listResults += Result.success(pageOf(inboxItem("r1", kind = InboxKind.REMINDER)))
        vm.setTab(InboxTab.REMINDER)
        withTimeout(1000) { vm.uiState.first { it.items.firstOrNull()?.id == "r1" } }

        assertEquals(InboxKind.REMINDER, repo.listCalls.last().kind)
        assertEquals(InboxState.OPEN, repo.listCalls.last().state)
        assertEquals(1, repo.listCalls.last().page)
        assertEquals(InboxTab.REMINDER, vm.uiState.value.tab)
    }

    @Test
    fun `切状态筛选带state参数重拉`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a")))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        repo.listResults += Result.success(pageOf(inboxItem("done1", state = InboxState.RESOLVED)))
        vm.setStateFilter(InboxState.RESOLVED)
        withTimeout(1000) { vm.uiState.first { it.items.firstOrNull()?.id == "done1" } }

        assertEquals(InboxState.RESOLVED, repo.listCalls.last().state)
        assertEquals(InboxState.RESOLVED, vm.uiState.value.stateFilter)
    }

    @Test
    fun `加载更多合并且按id去重`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a"), inboxItem("b"), total = 3))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        repo.listResults += Result.success(pageOf(inboxItem("b"), inboxItem("c"), total = 3, page = 2))
        vm.loadMore()
        withTimeout(1000) { vm.uiState.first { !it.isLoadingMore } }

        assertEquals(listOf("a", "b", "c"), vm.uiState.value.items.map { it.id })
        assertFalse(vm.uiState.value.hasMore)
        assertEquals(2, repo.listCalls.last().page)
    }

    // ---- 点击：已读 + 跳转 ----

    @Test
    fun `点击未读通知走收件箱已读并跳转`() = runTest2 {
        val repo = FakeInboxRepository()
        val item = inboxItem(
            "rem1",
            kind = InboxKind.REMINDER,
            type = NotificationType.REMINDER_DUE,
            actions = listOf(InboxAction.COMPLETE, InboxAction.SNOOZE),
        ).copy(data = mapOf(NotificationDataKeys.TASK_ID to "t-1"))
        repo.listResults += Result.success(pageOf(item))
        // 摘要口径给 5：markRead 本地 addUnread(-1) 后会被摘要校准回 5，
        // 固化「角标 = 收件箱摘要的 unread」而不是列表响应的 unread_count
        repo.summaryResult = Result.success(InboxSummary(unread = 5, openTotal = 1, openConfirms = 0, openReminders = 1, byKind = emptyMap()))
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        val vm = newViewModel(repository = repo, center = center)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        val event = async { withTimeout(1000) { vm.events.first() } }
        vm.open(vm.uiState.value.items[0])
        assertEquals(
            NotificationsUiEvent.Open(NotificationDestination.TodoTask("t-1")),
            event.await(),
        )
        assertEquals(listOf("rem1"), repo.markReadCalls)
        // 角标以收件箱摘要为准（若还按本地减一会是 4）
        assertEquals(5, center.unreadCount.value)
    }

    // ---- 行内动作 ----

    @Test
    fun `完成提醒走act接口且待处理视图里移除`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(
            pageOf(inboxItem("r1", kind = InboxKind.REMINDER, actions = listOf(InboxAction.COMPLETE, InboxAction.SNOOZE))),
        )
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        repo.actResult = Result.success(inboxItem("r1", kind = InboxKind.REMINDER, state = InboxState.RESOLVED, readAt = "r"))
        vm.act(vm.uiState.value.items[0], InboxAction.COMPLETE)
        withTimeout(1000) { vm.uiState.first { it.items.isEmpty() } }

        assertEquals(listOf("r1"), repo.actCalls.map { it.itemId })
        assertEquals(InboxAction.COMPLETE, repo.actCalls.single().action)
        assertNull(repo.actCalls.single().snoozeMinutes)
        assertEquals(R.string.inbox_completed_toast, vm.uiState.value.infoRes)
        assertTrue(vm.uiState.value.actingId == null)
    }

    @Test
    fun `推迟固定带60分钟`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(
            pageOf(inboxItem("r1", kind = InboxKind.REMINDER, actions = listOf(InboxAction.COMPLETE, InboxAction.SNOOZE))),
        )
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        repo.actResult = Result.success(inboxItem("r1", kind = InboxKind.REMINDER, state = InboxState.RESOLVED))
        vm.act(vm.uiState.value.items[0], InboxAction.SNOOZE)
        withTimeout(1000) { vm.uiState.first { it.items.isEmpty() } }

        assertEquals(INBOX_SNOOZE_MINUTES, repo.actCalls.single().snoozeMinutes)
        assertEquals(R.string.inbox_snoozed_toast, vm.uiState.value.infoRes)
    }

    @Test
    fun `已处理视图里完成则就地替换不移除`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(
            pageOf(inboxItem("r1", kind = InboxKind.REMINDER, state = InboxState.OPEN)),
        )
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        // 切到「已处理」：先入队结果再触发（主调度器立即执行刷新）
        repo.listResults += Result.success(pageOf(inboxItem("r1", kind = InboxKind.REMINDER, state = InboxState.RESOLVED)))
        vm.setStateFilter(InboxState.RESOLVED)
        withTimeout(1000) { vm.uiState.first { it.stateFilter == InboxState.RESOLVED && !it.isLoading } }

        repo.actResult = Result.success(inboxItem("r1", kind = InboxKind.REMINDER, state = InboxState.RESOLVED, readAt = "r"))
        vm.act(vm.uiState.value.items[0], InboxAction.COMPLETE)

        // 已处理状态仍匹配筛选：就地替换而不是移除
        assertEquals(listOf("r1"), vm.uiState.value.items.map { it.id })
        assertEquals(InboxState.RESOLVED, vm.uiState.value.items[0].state)
        assertNull(vm.uiState.value.actingId)
    }

    @Test
    fun `确认未接的业务码给固定提示`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(
            pageOf(inboxItem("c1", kind = InboxKind.CONFIRM, actions = listOf(InboxAction.APPROVE, InboxAction.REJECT))),
        )
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        repo.actResult = Result.failure(ApiException(businessCode = 13905, message = "确认通道未接线", httpStatus = 409))
        vm.act(vm.uiState.value.items[0], InboxAction.APPROVE)
        withTimeout(1000) { vm.uiState.first { it.actionErrorHintRes != null } }

        assertEquals(R.string.inbox_confirm_offline_hint, vm.uiState.value.actionErrorHintRes)
        assertNull(vm.uiState.value.infoRes)
    }

    @Test
    fun `归档从当前视图移除_移回收件箱同样`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("n1")))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        repo.archiveResult = Result.success(inboxItem("n1", state = InboxState.ARCHIVED))
        vm.archive(vm.uiState.value.items[0])
        withTimeout(1000) { vm.uiState.first { it.items.isEmpty() } }
        assertEquals(R.string.inbox_archived_item_toast, vm.uiState.value.infoRes)

        // 已归档视图里移回：先入队结果再切筛选，open 状态不再匹配 archived 筛选，移除
        repo.listResults += Result.success(pageOf(inboxItem("n1", state = InboxState.ARCHIVED)))
        vm.setStateFilter(InboxState.ARCHIVED)
        withTimeout(1000) { vm.uiState.first { it.stateFilter == InboxState.ARCHIVED && !it.isLoading } }
        repo.restoreResult = Result.success(inboxItem("n1", state = InboxState.OPEN))
        vm.restore(vm.uiState.value.items[0])
        withTimeout(1000) { vm.uiState.first { it.items.isEmpty() } }
        assertEquals(R.string.inbox_restored_toast, vm.uiState.value.infoRes)
    }

    // ---- 顶部全局动作 ----

    @Test
    fun `全部已读就地置已读并清角标`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a"), inboxItem("b")))
        repo.summaryResult = Result.success(InboxSummary(unread = 0, openTotal = 2, openConfirms = 0, openReminders = 0, byKind = emptyMap()))
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        val vm = newViewModel(repository = repo, center = center)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        vm.markAllRead()
        withTimeout(1000) { vm.uiState.first { it.infoRes == R.string.notifications_all_read_toast } }

        assertEquals(1, repo.markAllCalls)
        assertEquals(0, center.unreadCount.value)
        assertTrue(vm.uiState.value.items.all { it.isRead })
    }

    @Test
    fun `全部已读不把已归档条目本地置已读`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(
            pageOf(inboxItem("a"), inboxItem("done1", state = InboxState.RESOLVED), inboxItem("arc1", state = InboxState.ARCHIVED)),
        )
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        vm.markAllRead()
        withTimeout(1000) { vm.uiState.first { it.infoRes == R.string.notifications_all_read_toast } }

        // 接口只动收件箱内（未归档）的通知：已归档的本地也不能置已读
        val byId = vm.uiState.value.items.associateBy { it.id }
        assertTrue(byId.getValue("a").isRead)
        assertTrue(byId.getValue("done1").isRead)
        assertTrue(!byId.getValue("arc1").isRead)
    }

    @Test
    fun `全部已读进行中防连点`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a")))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        repo.markAllGate = gate
        vm.markAllRead()
        vm.markAllRead()
        assertEquals(1, repo.markAllCalls)
        gate.complete(Unit)
        advanceUntilIdle()
        assertEquals(1, repo.markAllCalls)
    }

    @Test
    fun `归档已处理项进行中防连点`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a")))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        repo.archiveAllGate = gate
        vm.archiveProcessed()
        vm.archiveProcessed()
        assertEquals(1, repo.archiveAllCalls)
        gate.complete(Unit)
        advanceUntilIdle()
        assertEquals(1, repo.archiveAllCalls)
    }

    @Test
    fun `归档已处理项提示条数并整页重拉`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a")))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        repo.archiveAllResult = Result.success(4)
        repo.listResults += Result.success(pageOf(inboxItem("fresh")))
        vm.archiveProcessed()
        withTimeout(1000) { vm.uiState.first { it.items.firstOrNull()?.id == "fresh" } }

        assertEquals(1, repo.archiveAllCalls)
        // 不传筛选：批量归档交给后端保护未处理的提醒与待确认
        assertNull(repo.archiveAllKind)
        assertNull(repo.archiveAllState)
        assertEquals(R.string.inbox_archived_toast, vm.uiState.value.infoRes)
        assertEquals(4, vm.uiState.value.infoArg)
    }

    @Test
    fun `已处理不能重复操作后重拉列表刷掉失效按钮`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(
            pageOf(inboxItem("r1", kind = InboxKind.REMINDER, actions = listOf(InboxAction.COMPLETE, InboxAction.SNOOZE))),
        )
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }
        val callsBefore = repo.listCalls.size

        // 后端说这条早就处理过（13903）：本地动作清单过期，重拉一次列表
        repo.actResult = Result.failure(com.poachedegg.agentmate.data.remote.ApiException(businessCode = 13903, message = "已处理不能重复操作", httpStatus = 409))
        repo.listResults += Result.success(pageOf(inboxItem("r1", kind = InboxKind.REMINDER, state = InboxState.RESOLVED, readAt = "r")))
        vm.act(vm.uiState.value.items[0], InboxAction.COMPLETE)

        withTimeout(1000) { vm.uiState.first { it.items.firstOrNull()?.state == InboxState.RESOLVED } }
        assertTrue(repo.listCalls.size > callsBefore)
        // 静默重拉：不置整页加载标志（不转圈、滚动位置不动）
        assertFalse(vm.uiState.value.isLoading)
        assertFalse(vm.uiState.value.isRefreshing)
        assertNull(vm.uiState.value.error)
    }

    @Test
    fun `下拉刷新失败保留列表走行内错误`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("keep")))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        repo.listResults += Result.failure(IllegalStateException("网络开小差"))
        vm.pullRefresh()
        withTimeout(1000) { vm.uiState.first { !it.isRefreshing } }

        // 旧列表保留：不换整页错误态
        assertEquals(listOf("keep"), vm.uiState.value.items.map { it.id })
        assertNull(vm.uiState.value.error)
        assertEquals("网络开小差", vm.uiState.value.actionError)
    }

    @Test
    fun `首屏在途时下拉刷新失败_两个加载标志都被清掉`() = runTest2 {
        val repo = FakeInboxRepository()
        val vm = newViewModel(repository = repo)

        // refresh 的请求挂起在门闩上：isLoading 一直是 true
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        repo.listGate = gate
        repo.listResults += Result.success(pageOf(inboxItem("stale")))
        vm.refresh()
        assertTrue(vm.uiState.value.isLoading)

        // 在途期间的下拉刷新直接失败：isLoading 不能悬着
        repo.listResults += Result.failure(IllegalStateException("刷新失败"))
        vm.pullRefresh()
        withTimeout(1000) { vm.uiState.first { !it.isRefreshing } }
        assertFalse(vm.uiState.value.isLoading)
        assertEquals("刷新失败", vm.uiState.value.actionError)
        assertNull(vm.uiState.value.error)

        // 旧请求随后到达：过期丢弃，状态不再被碰
        gate.complete(Unit)
        advanceUntilIdle()
        assertFalse(vm.uiState.value.isLoading)
        assertFalse(vm.uiState.value.isRefreshing)
        assertNull(vm.uiState.value.error)
    }

    @Test
    fun `全部已读失败后标志复位走行内错误`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a")))
        repo.markAllResult = Result.failure(IllegalStateException("全部已读失败"))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        vm.markAllRead()
        withTimeout(1000) { vm.uiState.first { !it.markingAll } }

        assertFalse(vm.uiState.value.markingAll)
        assertEquals("全部已读失败", vm.uiState.value.actionError)
    }

    @Test
    fun `归档已处理项失败后标志复位走行内错误`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("a")))
        repo.archiveAllResult = Result.failure(IllegalStateException("批量归档失败"))
        val vm = newViewModel(repository = repo)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        vm.archiveProcessed()
        withTimeout(1000) { vm.uiState.first { !it.archivingAll } }

        assertFalse(vm.uiState.value.archivingAll)
        assertEquals("批量归档失败", vm.uiState.value.actionError)
        assertEquals(listOf("a"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `过期请求的失败不覆盖新结果`() = runTest2 {
        val repo = FakeInboxRepository()
        val vm = newViewModel(repository = repo)

        // refresh 的请求挂起在门闩上（在途旧请求），拿的是一条注定过期的失败
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        repo.listGate = gate
        repo.listResults += Result.failure(IllegalStateException("旧请求失败了"))
        vm.refresh()

        // 更新的下拉刷新直接完成：列表变成 fresh
        repo.listResults += Result.success(pageOf(inboxItem("fresh")))
        vm.pullRefresh()
        withTimeout(1000) { vm.uiState.first { !it.isRefreshing && !it.isLoading } }
        assertEquals(listOf("fresh"), vm.uiState.value.items.map { it.id })

        // 旧请求的失败这才到达：不盖掉新结果，也不产生整页错误
        gate.complete(Unit)
        advanceUntilIdle()
        assertEquals(listOf("fresh"), vm.uiState.value.items.map { it.id })
        assertNull(vm.uiState.value.error)
    }

    @Test
    fun `过期请求的成功不覆盖新结果`() = runTest2 {
        val repo = FakeInboxRepository()
        val vm = newViewModel(repository = repo)

        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        repo.listGate = gate
        repo.listResults += Result.success(pageOf(inboxItem("stale")))
        vm.refresh()

        // 切页签触发更新请求（门闩已被占用，这次直接完成）
        repo.listResults += Result.success(pageOf(inboxItem("rem1", kind = InboxKind.REMINDER)))
        vm.setTab(InboxTab.REMINDER)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }
        assertEquals(listOf("rem1"), vm.uiState.value.items.map { it.id })

        // 旧请求的成功这才到达：不把 stale 写回列表
        gate.complete(Unit)
        advanceUntilIdle()
        assertEquals(listOf("rem1"), vm.uiState.value.items.map { it.id })
        assertNull(vm.uiState.value.error)
    }

    @Test
    fun `实时通知插入后重拉摘要`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("old")))
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        val vm = newViewModel(repository = repo, center = center)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }
        val summaryCallsBefore = repo.summaryCalls

        center.onReceived(
            com.poachedegg.agentmate.data.remote.dto.AppNotification(
                id = "fresh",
                type = NotificationType.REMINDER_DUE,
                title = "新提醒",
                body = "",
                data = emptyMap(),
                readAt = null,
                createdAt = "2026-11-28T10:00:00+08:00",
            ),
        )
        withTimeout(1000) { vm.uiState.first { it.items.firstOrNull()?.id == "fresh" } }
        withTimeout(1000) { vm.uiState.first { it.summary != null } }

        assertTrue(repo.summaryCalls > summaryCallsBefore)
    }

    // ---- 实时事件 ----

    @Test
    fun `实时到达的通知按筛选插入列表最前`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("old")))
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        val vm = newViewModel(repository = repo, center = center)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }

        center.onReceived(
            com.poachedegg.agentmate.data.remote.dto.AppNotification(
                id = "fresh",
                type = NotificationType.REMINDER_DUE,
                title = "新提醒",
                body = "",
                data = emptyMap(),
                readAt = null,
                createdAt = "2026-11-28T10:00:00+08:00",
            ),
        )
        withTimeout(1000) { vm.uiState.first { it.items.firstOrNull()?.id == "fresh" } }

        assertEquals(listOf("fresh", "old"), vm.uiState.value.items.map { it.id })
        assertEquals(InboxKind.REMINDER, vm.uiState.value.items.first().kind)
        assertEquals(listOf(InboxAction.COMPLETE, InboxAction.SNOOZE), vm.uiState.value.items.first().actions)
    }

    @Test
    fun `实时通知不匹配当前筛选时不插入`() = runTest2 {
        val repo = FakeInboxRepository()
        repo.listResults += Result.success(pageOf(inboxItem("old")))
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        val vm = newViewModel(repository = repo, center = center)
        withTimeout(1000) { vm.uiState.first { !it.isLoading } }
        vm.setStateFilter(InboxState.ARCHIVED)
        withTimeout(1000) { vm.uiState.first { it.stateFilter == InboxState.ARCHIVED } }

        center.onReceived(
            com.poachedegg.agentmate.data.remote.dto.AppNotification(
                id = "fresh",
                type = NotificationType.SYSTEM,
                title = "系统消息",
                body = "",
                data = emptyMap(),
                readAt = null,
                createdAt = "2026-11-28T10:00:00+08:00",
            ),
        )
        withTimeout(1000) { vm.uiState.first { it.stateFilter == InboxState.ARCHIVED && !it.isLoading } }
        // 新通知是 open 状态，不该出现在「已归档」视图里
        assertTrue(vm.uiState.value.items.none { it.id == "fresh" })
    }

    /** 收件箱假仓库：记录调用，结果按队列吐出 */
    private class FakeInboxRepository : InboxRepository {
        val listCalls = mutableListOf<ListQuery>()
        val listResults = ArrayDeque<Result<InboxPage>>()

        /** 非空时挂起下一个 list 调用（制造在途请求，测过期序号）；一次性 */
        var listGate: kotlinx.coroutines.CompletableDeferred<Unit>? = null

        /** 非空时挂起 markAllRead（测防连点） */
        var markAllGate: kotlinx.coroutines.CompletableDeferred<Unit>? = null

        /** 非空时挂起 archiveAll（测防连点） */
        var archiveAllGate: kotlinx.coroutines.CompletableDeferred<Unit>? = null
        var summaryResult: Result<InboxSummary> = Result.success(
            InboxSummary(unread = 0, openTotal = 0, openConfirms = 0, openReminders = 0, byKind = emptyMap()),
        )
        var summaryCalls = 0
        val markReadCalls = mutableListOf<String>()
        var markReadResult: Result<InboxItem> = Result.success(inboxItem("x", readAt = "read-locally"))
        val actCalls = mutableListOf<ActCall>()
        var actResult: Result<InboxItem> = Result.failure(UnsupportedOperationException())
        val archiveCalls = mutableListOf<String>()
        var archiveResult: Result<InboxItem> = Result.failure(UnsupportedOperationException())
        val restoreCalls = mutableListOf<String>()
        var restoreResult: Result<InboxItem> = Result.failure(UnsupportedOperationException())
        var markAllCalls = 0
        var markAllResult: Result<Unit> = Result.success(Unit)
        var archiveAllCalls = 0
        var archiveAllKind: InboxKind? = null
        var archiveAllState: InboxState? = null
        var archiveAllResult: Result<Int> = Result.success(0)

        data class ActCall(val itemId: String, val action: InboxAction, val snoozeMinutes: Int?)

        override suspend fun list(
            kind: InboxKind?,
            state: InboxState?,
            type: String?,
            page: Int,
            pageSize: Int,
        ): Result<InboxPage> {
            listCalls += ListQuery(kind, state, page)
            val result = listResults.removeFirstOrNull() ?: Result.success(pageOf())
            val hold = listGate
            listGate = null
            hold?.await()
            return result
        }

        override suspend fun summary(): Result<InboxSummary> {
            summaryCalls += 1
            return summaryResult
        }

        override suspend fun markRead(notificationId: String): Result<InboxItem> {
            markReadCalls += notificationId
            return markReadResult
        }

        override suspend fun archive(notificationId: String): Result<InboxItem> {
            archiveCalls += notificationId
            return archiveResult
        }

        override suspend fun restore(notificationId: String): Result<InboxItem> {
            restoreCalls += notificationId
            return restoreResult
        }

        override suspend fun act(
            notificationId: String,
            action: InboxAction,
            snoozeMinutes: Int?,
        ): Result<InboxItem> {
            actCalls += ActCall(notificationId, action, snoozeMinutes)
            return actResult
        }

        override suspend fun markAllRead(): Result<Unit> {
            markAllCalls += 1
            markAllGate?.await()
            return markAllResult
        }

        override suspend fun archiveAll(kind: InboxKind?, state: InboxState?): Result<Int> {
            archiveAllCalls += 1
            archiveAllKind = kind
            archiveAllState = state
            archiveAllGate?.await()
            return archiveAllResult
        }
    }
}
