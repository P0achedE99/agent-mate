package com.poachedegg.agentmate.ui.home

import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.remote.SseParser
import com.poachedegg.agentmate.data.remote.SseTransport
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.data.remote.dto.AgentBriefDto
import com.poachedegg.agentmate.data.remote.dto.ConversationDto
import com.poachedegg.agentmate.data.remote.dto.ConversationUpdatedEventData
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.sync.SessionGate
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import kotlinx.serialization.encodeToString
import okhttp3.Request
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 首页回顶信号与筛选口径单测：
 * - 创建会话成功、刷新换掉列表首条时回顶信号恰好 +1；SSE created 只 patch 不发信号，
 *   先到后到都不重复；搜索中刷新换头不打断；
 * - patchConversation 按当前筛选（归档/置顶）把不符合的会话移出或忽略；
 * - 刷新被取消时取消异常原样抛出（会抛 CancellationException 的门控仓库），
 *   不得把 error 盖成「Job was cancelled」。
 *
 * 与 HomeConversationDedupTest 同一套装卸约定：Main 与 runTest 同源（Unconfined），
 * 门控仓库挂门由用例放行。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class HomeScrollSignalTest {

    /** 与 HomeConversationDedupTest 同一套装卸约定：Main 与 runTest 同源 */
    private fun scrollTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 会话仓库桩：列表调用按到达顺序挂门等放行并取预置页数据；创建挂门由用例放行。
     *  门控挂起（gate.await）在调用方 Job 被取消时原样抛 CancellationException，即
     *  「会抛 CancellationException 的仓库」——与修复后真实仓库的契约一致。 */
    private class StubConversationRepository : ConversationRepository {
        // 导出 Word（S15）：本测试不覆盖导出流程，桩实现直接不可用
        override suspend fun exportConversationWord(
            conversationId: String,
            exportDir: java.io.File,
            fallbackTitle: String?,
        ): Result<java.io.File> = Result.failure(UnsupportedOperationException())

        data class ListQuery(val page: Int, val search: String?)

        val listCalls = mutableListOf<ListQuery>()
        private val listGates = ArrayDeque<CompletableDeferred<Unit>>()
        private val listPages = ArrayDeque<ConversationPage>()
        var createGate = CompletableDeferred<Conversation>()

        /** 预置一次列表调用的返回页（按调用顺序消费）；未预置回空页 */
        fun enqueuePage(page: ConversationPage) {
            listPages += page
        }

        /** 放行最早一次挂起的列表调用 */
        fun releaseNextList() {
            val gate = listGates.removeFirstOrNull() ?: error("没有挂起的列表调用")
            gate.complete(Unit)
        }

        override suspend fun listConversations(
            page: Int, pageSize: Int, search: String?, pinned: Boolean?,
            archived: Boolean, folderId: String?,
        ): Result<ConversationPage> {
            val gate = CompletableDeferred<Unit>()
            listGates += gate
            listCalls += ListQuery(page, search)
            gate.await()
            val result = listPages.removeFirstOrNull() ?: ConversationPage(emptyList(), 0, false)
            return Result.success(result)
        }

        override suspend fun getConversation(conversationId: String) =
            Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun getMainConversation(): Result<Conversation> =
            Result.failure(UnsupportedOperationException())

        override suspend fun usageSummary(conversationId: String): Result<com.poachedegg.agentmate.model.ConversationUsageSummary> =
            Result.failure(UnsupportedOperationException())

        override suspend fun createConversation(agentId: String, title: String?, variables: Map<String, String>?): Result<Conversation> {
            return Result.success(createGate.await())
        }

        override suspend fun updateConversation(
            conversationId: String, title: String?, pinned: Boolean?,
            archived: Boolean?, agentId: String?, variables: Map<String, String>?,
            memoryEnabled: Boolean?,
        ) = Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun deleteConversation(conversationId: String): Result<Unit> = Result.success(Unit)
        override suspend fun listMessages(conversationId: String, beforeId: String?, limit: Int) =
            Result.failure<com.poachedegg.agentmate.model.MessagePage>(UnsupportedOperationException())

        override suspend fun confirmToolCall(conversationId: String, callId: String, approve: Boolean): Result<Unit> =
            Result.failure(UnsupportedOperationException())
        override suspend fun stopGeneration(conversationId: String): Result<Unit> = Result.success(Unit)
        override suspend fun rateMessage(messageId: String, rating: com.poachedegg.agentmate.model.FeedbackRating): Result<Unit> =
            Result.success(Unit)

        override suspend fun deleteMessage(messageId: String): Result<Unit> = Result.success(Unit)
        override suspend fun batchDeleteConversations(ids: List<String>) =
            Result.failure<com.poachedegg.agentmate.model.BatchDeleteResult>(UnsupportedOperationException())

        override suspend fun listFolders() =
            Result.failure<List<com.poachedegg.agentmate.model.Folder>>(UnsupportedOperationException())

        override suspend fun createFolder(name: String) =
            Result.failure<com.poachedegg.agentmate.model.Folder>(UnsupportedOperationException())

        override suspend fun renameFolder(folderId: String, name: String) =
            Result.failure<com.poachedegg.agentmate.model.Folder>(UnsupportedOperationException())

        override suspend fun deleteFolder(folderId: String): Result<Unit> = Result.success(Unit)
        override suspend fun moveConversationToFolder(conversationId: String, folderId: String?) =
            Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun uploadImage(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun uploadDocument(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun presignedUrl(fileId: String) = Result.failure<String>(UnsupportedOperationException())

        override suspend fun openChatStream(
            request: com.poachedegg.agentmate.data.repository.ChatStreamRequest,
            lastEventId: String?,
            onEvent: (com.poachedegg.agentmate.model.ChatEvent) -> Unit,
        ): com.poachedegg.agentmate.data.repository.ChatStreamOutcome =
            throw UnsupportedOperationException()
    }

    private class FakeAgentRepository : AgentRepository {
        override suspend fun listAgents() =
            Result.failure<List<Agent>>(UnsupportedOperationException())

        override suspend fun getAgent(agentId: String) = Result.failure<Agent>(UnsupportedOperationException())
        override suspend fun createAgent(form: com.poachedegg.agentmate.model.AgentForm) =
            Result.failure<Agent>(UnsupportedOperationException())

        override suspend fun updateAgent(agentId: String, form: com.poachedegg.agentmate.model.AgentForm) =
            Result.failure<Agent>(UnsupportedOperationException())

        override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> = Result.success(Unit)
        override suspend fun cloneAgent(agentId: String, name: String?) =
            Result.failure<Agent>(UnsupportedOperationException())

        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())
        override suspend fun generateAvatar(agentId: String, prompt: String): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
            Result.failure(UnsupportedOperationException())

    }

    /** SSE 传输桩：连接挂起保持通道，emit 直达帧回调 */
    private class FakeSseTransport : SseTransport {
        val requests = mutableListOf<Request>()
        var onFrame: ((SseParser.Frame) -> Unit)? = null

        override suspend fun open(
            request: Request,
            shouldStop: () -> Boolean,
            onFrame: (SseParser.Frame) -> Unit,
        ) {
            requests += request
            this.onFrame = onFrame
            awaitCancellation()
        }

        fun emit(frame: SseParser.Frame) {
            onFrame?.invoke(frame)
        }
    }

    private class Rig(
        val transport: FakeSseTransport,
        val manager: SyncChannelManager,
        val scope: CoroutineScope,
    )

    /** 管理器与虚拟时间调度器同源；门已开、令牌已备，start 即连接 */
    private fun newRig(scheduler: kotlinx.coroutines.test.TestCoroutineScheduler): Rig {
        val dispatcher = UnconfinedTestDispatcher(scheduler)
        val transport = FakeSseTransport()
        val scope = CoroutineScope(SupervisorJob() + dispatcher)
        val manager = SyncChannelManager(
            sseClient = transport,
            tokenStore = InMemoryTokenStore(TokenPair("a", "r")),
            json = TestRetrofit.json,
            baseUrl = "http://localhost:1/api/v1/",
            sessionGate = SessionGate().apply { open() },
            ioDispatcher = dispatcher,
            scope = scope,
        )
        manager.disableJitterForTest()
        return Rig(transport, manager, scope)
    }

    private fun conversation(
        id: String,
        title: String = "会话 $id",
        pinned: Boolean = false,
        archived: Boolean = false,
    ) = Conversation(
        id = id,
        agentId = "a-1",
        agent = AgentBrief("a-1", "助手", null),
        title = title,
        pinned = pinned,
        archived = archived,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
    )

    /** 构造服务端 conversation.updated 帧，data 里带完整会话（可指定置顶/归档状态） */
    private fun conversationUpdatedFrame(
        id: String,
        action: String = "created",
        title: String = "SSE 版",
        pinned: Boolean = false,
        archived: Boolean = false,
    ): SseParser.Frame {
        val payload = TestRetrofit.json.encodeToString(
            ConversationUpdatedEventData(
                conversationId = id,
                action = action,
                conversation = ConversationDto(
                    id = id,
                    agentId = "a-1",
                    agent = AgentBriefDto(id = "a-1", name = "助手"),
                    title = title,
                    pinned = pinned,
                    archived = archived,
                    createdAt = "2026-01-01T00:00:00Z",
                    updatedAt = "2026-01-01T00:00:00Z",
                ),
            ),
        )
        return SseParser.Frame("evt-$id-$action-$pinned-$archived", "conversation.updated", payload)
    }

    private fun ids(vm: HomeViewModel) = vm.uiState.value.conversations.map { it.id }

    /** 装配 VM 与 SSE 通道：初始刷新挂门未放行，回顶信号从 0 起算 */
    private suspend fun TestScope.setup(
        repo: StubConversationRepository,
    ): Pair<HomeViewModel, Rig> {
        val rig = newRig(testScheduler)
        val vm = HomeViewModel(repo, FakeAgentRepository(), rig.manager)
        rig.manager.start()
        advanceUntilIdle()
        assertTrue("同步通道应已连接", rig.transport.requests.isNotEmpty())
        return vm to rig
    }

    // ---- 用例 a：创建成功后回顶信号恰好加一次 ----

    @Test
    fun `创建成功回顶信号加一次_SSE创建事件先到`() = scrollTest {
        val repo = StubConversationRepository()
        val (vm, rig) = setup(repo)
        assertEquals("初始刷新未放行，信号为 0", 0, vm.scrollToTop.value)

        // SSE created 先到：只 patch 前置，不发信号
        rig.transport.emit(conversationUpdatedFrame("c-new"))
        advanceUntilIdle()
        assertEquals(listOf("c-new"), ids(vm))
        assertEquals("SSE 事件本身不发信号", 0, vm.scrollToTop.value)

        // 创建成功（响应后到）：恰好加一次
        vm.createConversation("a-1")
        repo.createGate.complete(conversation("c-new", title = "响应版"))
        advanceUntilIdle()

        assertEquals("SSE 先到时创建成功恰好加一次", 1, vm.scrollToTop.value)
        assertEquals("列表仍去重", listOf("c-new"), ids(vm))
        rig.scope.cancel()
    }

    @Test
    fun `创建成功回顶信号加一次_SSE创建事件后到`() = scrollTest {
        val repo = StubConversationRepository()
        val (vm, rig) = setup(repo)

        // 创建响应先到：加一次
        vm.createConversation("a-1")
        repo.createGate.complete(conversation("c-new", title = "响应版"))
        advanceUntilIdle()
        assertEquals(1, vm.scrollToTop.value)

        // SSE created 后到：只原位替换，不再加信号
        rig.transport.emit(conversationUpdatedFrame("c-new", title = "SSE 版"))
        advanceUntilIdle()
        assertEquals("SSE 后到不重复加信号", 1, vm.scrollToTop.value)
        assertEquals("后到的 SSE 数据原位覆盖", "SSE 版", vm.uiState.value.conversations.single().title)
        rig.scope.cancel()
    }

    // ---- 用例 b：静默刷新换首条加信号，首条不变不加 ----

    @Test
    fun `静默刷新首条变化时信号加一_首条不变不加`() = scrollTest {
        val repo = StubConversationRepository()
        val (vm, rig) = setup(repo)

        // 初始刷新：首条 null → c-a，加一次
        repo.enqueuePage(ConversationPage(listOf(conversation("c-a")), 1, false))
        repo.releaseNextList()
        advanceUntilIdle()
        assertEquals(1, vm.scrollToTop.value)

        // 静默刷新换头：c-a → c-new，加一次
        repo.enqueuePage(ConversationPage(listOf(conversation("c-new"), conversation("c-a")), 2, false))
        vm.refreshSilently()
        repo.releaseNextList()
        advanceUntilIdle()
        assertEquals("静默刷新换头应加一次", 2, vm.scrollToTop.value)
        assertEquals(listOf("c-new", "c-a"), ids(vm))

        // 静默刷新首条不变：不加
        repo.enqueuePage(ConversationPage(listOf(conversation("c-new"), conversation("c-a")), 2, false))
        vm.refreshSilently()
        repo.releaseNextList()
        advanceUntilIdle()
        assertEquals("首条不变不得加信号", 2, vm.scrollToTop.value)
        rig.scope.cancel()
    }

    // ---- 用例 c：搜索词非空时刷新首条变化不加信号 ----

    @Test
    fun `搜索词非空时刷新首条变化不加信号`() = scrollTest {
        val repo = StubConversationRepository()
        val (vm, rig) = setup(repo)

        repo.enqueuePage(ConversationPage(listOf(conversation("c-a")), 1, false))
        repo.releaseNextList()
        advanceUntilIdle()
        assertEquals(1, vm.scrollToTop.value)

        // 输入搜索词触发防抖刷新，返回的首条与刷新前不同
        vm.setSearchQuery("周报")
        advanceUntilIdle()
        assertEquals("刷新应带上搜索词", "周报", repo.listCalls.last().search)
        repo.enqueuePage(ConversationPage(listOf(conversation("c-匹配"), conversation("c-a")), 2, false))
        repo.releaseNextList()
        advanceUntilIdle()

        assertEquals("搜索中刷新换头不得打断用户", 1, vm.scrollToTop.value)
        assertEquals(listOf("c-匹配", "c-a"), ids(vm))
        rig.scope.cancel()
    }

    // ---- 用例 d：取消异常不得把 error 置为「Job was cancelled」 ----

    @Test
    fun `刷新被静默刷新取消时不盖错误页`() = scrollTest {
        val repo = StubConversationRepository()
        val (vm, rig) = setup(repo)
        // 初始刷新是非静默的，正在加载中
        assertTrue(vm.uiState.value.isLoading)

        // 静默刷新取消在途的非静默刷新：门控仓库原样抛 CancellationException，
        // ViewModel 不得把它当成失败结果写进 error
        vm.refreshSilently()
        advanceUntilIdle()

        // 队列里第一个门属于已被取消的旧刷新，第二个才是静默刷新
        repo.releaseNextList()
        repo.enqueuePage(ConversationPage(emptyList(), 0, false))
        repo.releaseNextList()
        advanceUntilIdle()

        assertNull("取消异常不得被当成错误上屏", vm.uiState.value.error)
        assertFalse(vm.uiState.value.isLoading)
        rig.scope.cancel()
    }

    // ---- 用例 e：patchConversation 按当前筛选移出或忽略 ----

    @Test
    fun `全部视图收到归档事件后会话移出列表`() = scrollTest {
        val repo = StubConversationRepository()
        val (vm, rig) = setup(repo)

        repo.enqueuePage(ConversationPage(listOf(conversation("c-a"), conversation("c-b")), 2, false))
        repo.releaseNextList()
        advanceUntilIdle()
        assertEquals(listOf("c-a", "c-b"), ids(vm))

        // 归档事件到达：不符合「全部」（未归档）口径，移出
        rig.transport.emit(conversationUpdatedFrame("c-a", action = "updated", archived = true))
        advanceUntilIdle()
        assertEquals("归档的会话应移出「全部」列表", listOf("c-b"), ids(vm))

        // 不在列表里的会话发归档事件：忽略、不插入
        rig.transport.emit(conversationUpdatedFrame("c-x", action = "created", archived = true))
        advanceUntilIdle()
        assertEquals("不符合筛选的事件不得插入列表", listOf("c-b"), ids(vm))
        rig.scope.cancel()
    }

    @Test
    fun `置顶视图收到取消置顶事件后会话移出列表`() = scrollTest {
        val repo = StubConversationRepository()
        val (vm, rig) = setup(repo)

        repo.enqueuePage(ConversationPage(listOf(conversation("c-a")), 1, false))
        repo.releaseNextList()
        advanceUntilIdle()

        // 切到置顶视图：刷新返回置顶版 c-a
        vm.setFilter(SessionFilter.PINNED)
        advanceUntilIdle()
        repo.enqueuePage(ConversationPage(listOf(conversation("c-a", pinned = true)), 1, false))
        repo.releaseNextList()
        advanceUntilIdle()
        assertEquals(listOf("c-a"), ids(vm))
        assertEquals("首条 id 未变不加信号", 1, vm.scrollToTop.value)

        // 取消置顶事件到达：不符合置顶口径，移出
        rig.transport.emit(conversationUpdatedFrame("c-a", action = "updated", pinned = false))
        advanceUntilIdle()
        assertTrue("取消置顶的会话应移出置顶列表", ids(vm).isEmpty())
        rig.scope.cancel()
    }
}
