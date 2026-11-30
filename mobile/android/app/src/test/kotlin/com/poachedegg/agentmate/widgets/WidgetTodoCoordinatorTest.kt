package com.poachedegg.agentmate.widgets

import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.RefreshOutcome
import com.poachedegg.agentmate.data.network.RefreshTokenCall
import com.poachedegg.agentmate.data.network.SessionGeneration
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.network.TokenRefresher
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.TodoApi
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.TaskDto
import com.poachedegg.agentmate.data.remote.dto.TaskDraftDto
import com.poachedegg.agentmate.data.remote.dto.TaskListDto
import com.poachedegg.agentmate.data.remote.dto.TaskParseRequest
import com.poachedegg.agentmate.data.remote.dto.TaskSnoozeRequest
import java.time.ZoneId
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import retrofit2.Response

/**
 * 待办小组件编排核心（WidgetTodoCoordinator）的会话守卫单测（P1-1）：
 * - 续期轮换（刷新令牌在请求期间被轮换）期间到达的结果照常写回；
 * - 登出期间到达的结果被丢弃（不把旧账号的待办标题写回桌面）；
 * - 登出再登录（换账号）期间到达的结果同样被丢弃。
 */
/** 造数（顶层：嵌套的 FakeTodoApi 看不到外部类成员，参照 TodoViewModelTest 的做法） */
private fun task(id: String, due: String? = "2026-11-29T10:00:00+08:00", remindAt: String? = null) = TaskDto(
    id = id, title = "任务$id", notes = "", dueAt = due, remindAt = remindAt,
    repeatRule = null, status = "pending", completedAt = null,
    createdAt = "2026-11-20T00:00:00+08:00", updatedAt = "2026-11-20T00:00:00+08:00",
)

private fun doneTask(taskId: String) = TaskDto(
    id = taskId, title = "任务", notes = "", dueAt = null, remindAt = null,
    repeatRule = null, status = "done", completedAt = null,
    createdAt = "2026-11-20T00:00:00+08:00", updatedAt = "2026-11-20T00:00:00+08:00",
)

@OptIn(ExperimentalCoroutinesApi::class)
class WidgetTodoCoordinatorTest {

    // ---- 假件 ----

    /** 可脚本化的待办接口：401 失败入队 + 请求钩子（模拟请求期间的会话变化） */
    private class FakeTodoApi : TodoApi {
        val listQueries = mutableListOf<Map<String, String?>>()
        val listResults = ArrayDeque<Result<ApiEnvelope<TaskListDto>>>()
        /** 每次列表请求前触发的钩子：在请求「进行中」改变会话状态 */
        var onList: (suspend () -> Unit)? = null
        /** 固定分页积压：非 null 时按 page/pageSize 分页供应，验证翻页取全 */
        var backlog: List<TaskDto>? = null
        val completeCalls = mutableListOf<String>()
        /** 勾选请求「进行中」的钩子：模拟期间会话变化 */
        var onComplete: (suspend () -> Unit)? = null
        /** true = 勾选请求按服务端失败处理 */
        var completeShouldFail = false

        override suspend fun listTasks(
            status: String?,
            q: String?,
            from: String?,
            to: String?,
            page: Int,
            pageSize: Int,
        ): ApiEnvelope<TaskListDto> {
            onList?.let { it() }
            listQueries += mapOf(
                "status" to status, "from" to from, "to" to to,
                "page" to page.toString(), "pageSize" to pageSize.toString(),
            )
            backlog?.let { list ->
                val fromIdx = (page - 1) * pageSize
                val slice = list.drop(fromIdx).take(pageSize)
                return envelopeOf(slice, total = list.size)
            }
            return listResults.removeFirstOrNull()?.getOrThrow() ?: envelopeOf(emptyList(), total = 0)
        }

        /** 入队一次成功列表页 */
        fun queueSuccess(tasks: List<TaskDto>) {
            listResults += Result.success(ApiEnvelope(code = 0, message = "", data = TaskListDto(list = tasks, total = tasks.size, page = 1, pageSize = WIDGET_TODO_PAGE_SIZE)))
        }

        /** 入队一次 401 失败列表页 */
        fun queueUnauthorized() {
            listResults += Result.failure(ApiException(businessCode = 0, message = "未授权", httpStatus = 401))
        }

        override suspend fun createTask(body: com.poachedegg.agentmate.data.remote.TaskWriteRequest): ApiEnvelope<TaskDto> =
            TODO("本页不使用")

        override suspend fun getTask(taskId: String): ApiEnvelope<TaskDto> = TODO("本页不使用")

        override suspend fun updateTask(taskId: String, body: com.poachedegg.agentmate.data.remote.TaskWriteRequest): ApiEnvelope<TaskDto> =
            TODO("本页不使用")

        override suspend fun deleteTask(taskId: String): Response<Unit> = TODO("本页不使用")

        override suspend fun completeTask(taskId: String): ApiEnvelope<TaskDto> {
            onComplete?.let { it() }
            completeCalls += taskId
            if (completeShouldFail) throw ApiException(businessCode = 500, message = "服务端开小差", httpStatus = 500)
            return ApiEnvelope(code = 0, message = "", data = doneTask(taskId))
        }

        override suspend fun reopenTask(taskId: String): ApiEnvelope<TaskDto> = TODO("本页不使用")

        override suspend fun snoozeTask(taskId: String, body: TaskSnoozeRequest): ApiEnvelope<TaskDto> = TODO("本页不使用")

        override suspend fun parseTask(body: TaskParseRequest): ApiEnvelope<TaskDraftDto> = TODO("本页不使用")

        private fun envelopeOf(tasks: List<TaskDto>, total: Int) = ApiEnvelope(
            code = 0,
            message = "",
            data = TaskListDto(list = tasks, total = total, page = 1, pageSize = WIDGET_TODO_PAGE_SIZE),
        )
    }

    private class FakeRefreshCall : RefreshTokenCall {
        val refreshCalls = mutableListOf<String>()
        val outcomes = ArrayDeque<RefreshOutcome>()
        override suspend fun refresh(refreshToken: String): RefreshOutcome {
            refreshCalls += refreshToken
            return outcomes.removeFirstOrNull() ?: RefreshOutcome.Transient
        }
    }

    /** 内存快照仓：记录写入内容与次数供断言 */
    private class FakeSnapshotStore : WidgetTodoSnapshotStore {
        var snapshot = WidgetTodoSnapshot()
        var loggedOutDigest: String? = null
        var writeCount = 0
        override fun write(snapshot: WidgetTodoSnapshot) {
            this.snapshot = snapshot
            writeCount += 1
        }
        override fun readSync(): WidgetTodoSnapshot = snapshot
        override fun markLoggedOutHint(refreshToken: String) {
            loggedOutDigest = loggedOutTokenDigest(refreshToken)
        }
        override fun clearLoggedOutHint() {
            loggedOutDigest = null
        }
        override fun loggedOutHintMatches(refreshToken: String?): Boolean =
            refreshToken != null && loggedOutDigest == loggedOutTokenDigest(refreshToken)
    }


    private fun TestScope.newCoordinator(
        api: FakeTodoApi,
        store: InMemoryTokenStore,
        refresh: FakeRefreshCall = FakeRefreshCall(),
        snapshotStore: FakeSnapshotStore = FakeSnapshotStore(),
    ): WidgetTodoCoordinator = WidgetTodoCoordinator(
        gateway = WidgetTodoGateway(
            todoApi = api,
            refreshTokenCall = refresh,
            tokenRefresher = TokenRefresher(store),
            tokenStore = store,
        ),
        snapshotStore = snapshotStore,
        tokenStore = store,
        sessionGeneration = SessionGeneration(store, UnconfinedTestDispatcher(testScheduler)),
        presence = WidgetTodoPresence { true },
    )

    private fun run(block: suspend TestScope.() -> Unit): TestResult = runTest { block() }

    // ---- 用例 ----

    @Test
    fun `续期轮换期间到达的结果照常写回`() = run {
        val store = InMemoryTokenStore(initial = TokenPair("a0", "r0"))
        val refresh = FakeRefreshCall().apply { outcomes += RefreshOutcome.Success(TokenPair("a1", "r1")) }
        val api = FakeTodoApi()
        api.queueUnauthorized()
        api.queueSuccess(listOf(task("t-1")))
        val snapshots = FakeSnapshotStore()
        val coordinator = newCoordinator(api, store, refresh, snapshots)

        val fetch = coordinator.refreshNow()

        // 401 → 续期（刷新令牌 r0 轮换成 r1）→ 重试成功：轮换不是换会话，结果必须写回
        assertTrue("fetch=$fetch", fetch is WidgetTodoGateway.Fetch.Ok)
        assertEquals(listOf("t-1"), snapshots.snapshot.entries.map { it.id })
        assertEquals(listOf("r0"), refresh.refreshCalls)
        assertEquals(TokenPair("a1", "r1"), store.read())
    }

    @Test
    fun `登出期间到达的结果被丢弃`() = run {
        val store = InMemoryTokenStore(initial = TokenPair("a0", "r0"))
        val api = FakeTodoApi()
        // 请求「进行中」用户登出（令牌被清）：响应正常返回，但结果不得写回
        api.onList = { store.clear() }
        api.queueSuccess(listOf(task("t-1")))
        val snapshots = FakeSnapshotStore()
        val coordinator = newCoordinator(api, store, snapshotStore = snapshots)

        val fetch = coordinator.refreshNow()

        // 有真实数据返回（守卫真的挡了东西），但被登出守卫丢弃：不落快照
        assertTrue("fetch=$fetch", fetch is WidgetTodoGateway.Fetch.Ok)
        assertEquals(0, snapshots.snapshot.entries.size)
        assertEquals("快照不应被写入", 0, snapshots.writeCount)
    }

    @Test
    fun `登出再登录期间到达的结果被丢弃`() = run {
        val store = InMemoryTokenStore(initial = TokenPair("a0", "r0"))
        val api = FakeTodoApi()
        // 请求进行中登出并换账号登录：会话代数 +1，旧结果不得写回新账号的桌面
        api.onList = {
            store.clear()
            store.save(TokenPair("b1", "s1"))
        }
        api.queueSuccess(listOf(task("t-1")))
        val snapshots = FakeSnapshotStore()
        val coordinator = newCoordinator(api, store, snapshotStore = snapshots)

        val fetch = coordinator.refreshNow()

        assertTrue("fetch=$fetch", fetch is WidgetTodoGateway.Fetch.Ok)
        assertEquals(0, snapshots.snapshot.entries.size)
        assertEquals("快照不应被写入", 0, snapshots.writeCount)
    }

    @Test
    fun `积压超过一页时翻页取全再按紧急度截断`() = run {
        val store = InMemoryTokenStore(initial = TokenPair("a0", "r0"))
        val api = FakeTodoApi()
        // 服务端按提醒时间升序：58 条更早提醒的过期任务在前，今天的在第 2 页
        val backlog = List(58) { index ->
            task(id = "old-$index", due = "2026-11-20T09:00:00+08:00", remindAt = "2026-11-01T00:00:00+08:00")
        } + listOf(task(id = "today", due = "2026-11-29T18:00:00+08:00", remindAt = "2026-11-29T17:00:00+08:00"))
        api.backlog = backlog
        val snapshots = FakeSnapshotStore()
        val coordinator = newCoordinator(api, store, snapshotStore = snapshots)

        val fetch = coordinator.refreshNow()

        assertTrue("fetch=$fetch", fetch is WidgetTodoGateway.Fetch.Ok)
        // 翻页取全：请求了 2 页（旧的只取第一页会漏掉后面的条目）
        assertEquals(2, api.listQueries.size)
        val ids = snapshots.snapshot.entries.map { it.id }
        // 展示层按截止时间升序与 50 条上限截断：最紧急（最逾期）的 50 条在列
        assertEquals(50, ids.size)
        assertEquals((0 until 50).map { "old-$it" }, ids)
    }

    @Test
    fun `积压未超上限时今天的任务不被旧积压挤出`() = run {
        val store = InMemoryTokenStore(initial = TokenPair("a0", "r0"))
        val api = FakeTodoApi()
        // 30 条更早提醒的过期任务在前，今天的在页内靠后：取全后按截止时间排序，
        // 今天的应进入快照（总量未超 50 条展示上限）
        val backlog = List(30) { index ->
            task(id = "old-$index", due = "2026-11-20T09:00:00+08:00", remindAt = "2026-11-01T00:00:00+08:00")
        } + listOf(task(id = "today", due = "2026-11-29T18:00:00+08:00", remindAt = "2026-11-29T17:00:00+08:00"))
        api.backlog = backlog
        val snapshots = FakeSnapshotStore()
        val coordinator = newCoordinator(api, store, snapshotStore = snapshots)

        val fetch = coordinator.refreshNow()

        assertTrue("fetch=$fetch", fetch is WidgetTodoGateway.Fetch.Ok)
        assertEquals(1, api.listQueries.size)
        val ids = snapshots.snapshot.entries.map { it.id }
        assertTrue("today 应在快照里：$ids", "today" in ids)
    }

    @Test
    fun `勾选完成后就地移除该条`() = run {
        val store = InMemoryTokenStore(initial = TokenPair("a0", "r0"))
        val api = FakeTodoApi()
        val snapshots = FakeSnapshotStore()
        snapshots.snapshot = WidgetTodoSnapshot(entries = listOf(WidgetTodoEntry(id = "t-1", title = "交报告")))
        val coordinator = newCoordinator(api, store, snapshotStore = snapshots)

        coordinator.complete("t-1")

        // 服务端已完成：就地移除该条（权威数据由窗口外的后台刷新落盘）
        assertEquals(listOf("t-1"), api.completeCalls)
        assertEquals(0, snapshots.snapshot.entries.size)
    }

    @Test
    fun `勾选失败回滚置灰`() = run {
        val store = InMemoryTokenStore(initial = TokenPair("a0", "r0"))
        val api = FakeTodoApi()
        api.completeShouldFail = true
        val snapshots = FakeSnapshotStore()
        snapshots.snapshot = WidgetTodoSnapshot(entries = listOf(WidgetTodoEntry(id = "t-1", title = "交报告")))
        val coordinator = newCoordinator(api, store, snapshotStore = snapshots)

        coordinator.complete("t-1")

        // 失败回滚：条目保留且置灰清除（乐观标记被回写一次置灰 + 一次回滚）
        assertEquals(listOf("t-1"), snapshots.snapshot.entries.map { it.id })
        assertFalse(snapshots.snapshot.entries[0].done)
    }

    @Test
    fun `勾选时已登出则不写快照`() = run {
        val store = InMemoryTokenStore(initial = TokenPair("a0", "r0"))
        val api = FakeTodoApi()
        val snapshots = FakeSnapshotStore()
        snapshots.snapshot = WidgetTodoSnapshot(entries = listOf(WidgetTodoEntry(id = "t-1", title = "交报告")))
        val coordinator = newCoordinator(api, store, snapshotStore = snapshots)
        // 勾选请求发出后登出：网关报未登录（completeTask false），守卫不写回
        api.onComplete = { store.clear() }

        coordinator.complete("t-1")

        assertEquals(listOf("t-1"), api.completeCalls)
        assertEquals("登出后的回滚不得写回", 1, snapshots.writeCount) // 只有置灰那一次
        assertTrue(snapshots.snapshot.entries[0].done)
    }
}
