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
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 首页会话列表去重单测：服务端在写响应前就广播 conversation.updated(created)，
 * SSE 与创建 201 响应、以及分页翻动可能让同一会话出现两次；LazyColumn 按 id
 * 设 key，重复 key 会直接抛 IllegalArgumentException 崩进程。
 * 这里逐个覆盖事件乱序入口，并做「任意序列后 id 无重复」的不变量断言。
 *
 * 与 MemoryViewModelTest 同一套装卸约定：Main 与 runTest 同源（Unconfined），
 * 事件收集经 backgroundScope 在发射前就订阅完成。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class HomeConversationDedupTest {

    /** 与 ChatViewModelTest 同一套装卸约定：Main 与 runTest 同源 */
    private fun dedupTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 会话仓库桩：列表调用按到达顺序挂门等放行并取预置页数据；创建挂门由用例放行 */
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
        val createCalls = mutableListOf<Pair<String, Map<String, String>?>>()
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
            createCalls += agentId to variables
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

    /** SSE 传输桩：与 SyncChannelManagerTest 同一套；连接挂起保持通道，emit 直达帧回调 */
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

    private fun conversation(id: String, title: String = "会话 $id") = Conversation(
        id = id,
        agentId = "a-1",
        agent = AgentBrief("a-1", "助手", null),
        title = title,
        pinned = false,
        archived = false,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
    )

    /** 构造服务端 conversation.updated 帧，data 里带完整会话 */
    private fun conversationUpdatedFrame(id: String, action: String = "created", title: String = "SSE 版"): SseParser.Frame {
        val payload = TestRetrofit.json.encodeToString(
            ConversationUpdatedEventData(
                conversationId = id,
                action = action,
                conversation = ConversationDto(
                    id = id,
                    agentId = "a-1",
                    agent = AgentBriefDto(id = "a-1", name = "助手"),
                    title = title,
                    pinned = false,
                    archived = false,
                    createdAt = "2026-01-01T00:00:00Z",
                    updatedAt = "2026-01-01T00:00:00Z",
                ),
            ),
        )
        return SseParser.Frame("evt-$id-$action", "conversation.updated", payload)
    }

    private fun ids(vm: HomeViewModel) = vm.uiState.value.conversations.map { it.id }

    /** 通用不变量：任意操作序列后列表 id 不得重复（重复 key 会让 LazyColumn 崩溃） */
    private fun assertNoDuplicateIds(vm: HomeViewModel) {
        val all = ids(vm)
        assertEquals("列表 id 出现重复：$all", all.distinct().size, all.size)
    }

    /** 装配 VM、SSE 通道与事件收集器：收集器先订阅，杜绝发射丢失 */
    private suspend fun TestScope.setup(
        repo: StubConversationRepository,
    ): Triple<HomeViewModel, Rig, MutableList<String>> {
        val rig = newRig(testScheduler)
        val vm = HomeViewModel(repo, FakeAgentRepository(), rig.manager)
        val openIds = mutableListOf<String>()
        backgroundScope.launch {
            vm.events.collect { e -> if (e is HomeUiEvent.OpenConversation) openIds += e.conversationId }
        }
        rig.manager.start()
        advanceUntilIdle()
        assertTrue("同步通道应已连接", rig.transport.requests.isNotEmpty())
        return Triple(vm, rig, openIds)
    }

    @Test
    fun `SSE创建事件先到时新会话只出现一次且OpenConversation恰好一次`() = dedupTest {
        val repo = StubConversationRepository()
        val (vm, rig, openIds) = setup(repo)

        // SSE 先到：服务端在写响应前广播，patchConversation 前置同一条
        rig.transport.emit(conversationUpdatedFrame("c-new"))
        advanceUntilIdle()
        assertEquals(listOf("c-new"), ids(vm))
        assertNoDuplicateIds(vm)

        // 用户此时点开新建（创建请求在途），响应后到：upsert 应原位替换而不是再前置一次
        vm.createConversation("a-1")
        advanceUntilIdle()
        repo.createGate.complete(conversation("c-new", title = "响应版"))
        advanceUntilIdle()

        assertEquals("SSE 先到、响应后到时新会话只出现一次", listOf("c-new"), ids(vm))
        assertEquals("OpenConversation 恰好发出一次", listOf("c-new"), openIds)
        assertEquals("原位替换保留 SSE 插入的位置", "响应版", vm.uiState.value.conversations.single().title)
        rig.scope.cancel()
    }

    @Test
    fun `创建响应先到SSE后到时原位替换不重复`() = dedupTest {
        val repo = StubConversationRepository()
        val (vm, rig, openIds) = setup(repo)

        // 创建响应先到：前置一次
        vm.createConversation("a-1")
        repo.createGate.complete(conversation("c-new", title = "响应版"))
        advanceUntilIdle()
        assertEquals(listOf("c-new"), ids(vm))

        // SSE 后到：同 id 应替换而不是再插一条
        rig.transport.emit(conversationUpdatedFrame("c-new", title = "SSE 版"))
        advanceUntilIdle()

        assertEquals("创建响应先到、SSE 后到时只替换不重复", listOf("c-new"), ids(vm))
        assertEquals("OpenConversation 恰好发出一次", listOf("c-new"), openIds)
        assertEquals("后到的 SSE 数据原位覆盖", "SSE 版", vm.uiState.value.conversations.single().title)
        rig.scope.cancel()
    }

    @Test
    fun `创建在途期间首刷已含新会话时响应到达不重复`() = dedupTest {
        val rig = newRig(testScheduler)
        val repo = StubConversationRepository()
        val vm = HomeViewModel(repo, FakeAgentRepository(), rig.manager)
        val openIds = mutableListOf<String>()
        backgroundScope.launch {
            vm.events.collect { e -> if (e is HomeUiEvent.OpenConversation) openIds += e.conversationId }
        }
        advanceUntilIdle()
        assertTrue(vm.uiState.value.isLoading)

        // 创建在途（挂门）
        vm.createConversation("a-1")
        advanceUntilIdle()
        assertEquals(1, repo.createCalls.size)

        // 创建期间第一页刷新完成，结果已含新会话
        repo.enqueuePage(ConversationPage(listOf(conversation("c-new", title = "首刷版"), conversation("c-old")), 2, false))
        repo.releaseNextList()
        advanceUntilIdle()
        assertEquals(listOf("c-new", "c-old"), ids(vm))

        // 创建响应到达：upsert 原位替换
        repo.createGate.complete(conversation("c-new", title = "响应版"))
        advanceUntilIdle()

        assertEquals("首刷已含新会话时响应到达不得重复前置", listOf("c-new", "c-old"), ids(vm))
        assertEquals("OpenConversation 恰好发出一次", listOf("c-new"), openIds)
        assertEquals("响应版", vm.uiState.value.conversations.first().title)
        rig.scope.cancel()
    }

    @Test
    fun `loadMore第二页与第一页重叠id不重复`() = dedupTest {
        val rig = newRig(testScheduler)
        val repo = StubConversationRepository()
        val vm = HomeViewModel(repo, FakeAgentRepository(), rig.manager)
        advanceUntilIdle()

        repo.enqueuePage(ConversationPage(listOf(conversation("c-a"), conversation("c-b")), 3, true))
        repo.releaseNextList()
        advanceUntilIdle()
        assertEquals(listOf("c-a", "c-b"), ids(vm))

        // 翻页期间旧会话漂移进第二页（c-b 重叠）
        vm.loadMore()
        advanceUntilIdle()
        repo.enqueuePage(ConversationPage(listOf(conversation("c-b"), conversation("c-c")), 3, false))
        repo.releaseNextList()
        advanceUntilIdle()

        assertEquals("重叠条目只保留一次", listOf("c-a", "c-b", "c-c"), ids(vm))
        assertNoDuplicateIds(vm)
        assertFalse(vm.uiState.value.hasMore)
        rig.scope.cancel()
    }

    @Test
    fun `任意操作序列后列表id无重复`() = dedupTest {
        val repo = StubConversationRepository()
        val (vm, rig, openIds) = setup(repo)

        // 首刷两页数据到位
        repo.enqueuePage(ConversationPage(listOf(conversation("c-a"), conversation("c-b")), 4, true))
        repo.releaseNextList()
        advanceUntilIdle()
        assertNoDuplicateIds(vm)

        // SSE created 前置
        rig.transport.emit(conversationUpdatedFrame("c-new"))
        advanceUntilIdle()
        assertNoDuplicateIds(vm)

        // 用户在 SSE 之后点开新建（请求在途），响应随后 upsert
        vm.createConversation("a-1")
        advanceUntilIdle()
        repo.createGate.complete(conversation("c-new", title = "响应版"))
        advanceUntilIdle()
        assertNoDuplicateIds(vm)

        // 翻页含重叠
        vm.loadMore()
        advanceUntilIdle()
        repo.enqueuePage(ConversationPage(listOf(conversation("c-b"), conversation("c-c")), 4, false))
        repo.releaseNextList()
        advanceUntilIdle()
        assertNoDuplicateIds(vm)

        // SSE 改名与删除
        rig.transport.emit(conversationUpdatedFrame("c-a", action = "updated", title = "改名版"))
        advanceUntilIdle()
        assertNoDuplicateIds(vm)
        rig.transport.emit(conversationUpdatedFrame("c-b", action = "deleted"))
        advanceUntilIdle()
        assertNoDuplicateIds(vm)

        assertEquals(listOf("c-new", "c-a", "c-c"), ids(vm))
        assertEquals("改名后标题更新", "改名版", vm.uiState.value.conversations.first { it.id == "c-a" }.title)
        assertEquals("整个序列只发一次 OpenConversation", listOf("c-new"), openIds)
        rig.scope.cancel()
    }
}
