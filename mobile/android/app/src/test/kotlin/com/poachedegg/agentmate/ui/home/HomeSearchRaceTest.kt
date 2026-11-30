package com.poachedegg.agentmate.ui.home

import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.remote.SseClient
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.sync.SessionGate
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineName
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Before
import org.junit.Test

/** 会话列表 ViewModel 单测：搜索请求乱序（慢的旧结果不得覆盖新搜索词）与静默刷新不闪加载 */
@OptIn(ExperimentalCoroutinesApi::class)
class HomeSearchRaceTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 会话仓库桩：每次刷新挂到调用方释放的门上再返回空页 */
    private class GateConversationRepository : ConversationRepository {
        // 导出 Word（S15）：本测试不覆盖导出流程，桩实现直接不可用
        override suspend fun exportConversationWord(
            conversationId: String,
            exportDir: java.io.File,
            fallbackTitle: String?,
        ): Result<java.io.File> = Result.failure(UnsupportedOperationException())

        data class Query(val search: String?)

        val queries = mutableListOf<Query>()
        var nextGate = CompletableDeferred<Unit>()

        override suspend fun listConversations(
            page: Int, pageSize: Int, search: String?, pinned: Boolean?,
            archived: Boolean, folderId: String?,
        ): Result<ConversationPage> {
            val gate = CompletableDeferred<Unit>()
            queries += Query(search)
            nextGate = gate
            gate.await()
            return Result.success(ConversationPage(emptyList(), 0, false))
        }

        override suspend fun getConversation(conversationId: String) =
            Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun getMainConversation(): Result<Conversation> =
            Result.failure(UnsupportedOperationException())

        override suspend fun usageSummary(conversationId: String): Result<com.poachedegg.agentmate.model.ConversationUsageSummary> =
            Result.failure(UnsupportedOperationException())

        override suspend fun createConversation(agentId: String, title: String?, variables: Map<String, String>?) =
            Result.failure<Conversation>(UnsupportedOperationException())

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
            Result.failure<List<com.poachedegg.agentmate.model.Agent>>(UnsupportedOperationException())

        override suspend fun getAgent(agentId: String) =
            Result.failure<com.poachedegg.agentmate.model.Agent>(UnsupportedOperationException())

        override suspend fun createAgent(form: com.poachedegg.agentmate.model.AgentForm) =
            Result.failure<com.poachedegg.agentmate.model.Agent>(UnsupportedOperationException())

        override suspend fun updateAgent(agentId: String, form: com.poachedegg.agentmate.model.AgentForm) =
            Result.failure<com.poachedegg.agentmate.model.Agent>(UnsupportedOperationException())

        override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> = Result.success(Unit)
        override suspend fun cloneAgent(agentId: String, name: String?) =
            Result.failure<com.poachedegg.agentmate.model.Agent>(UnsupportedOperationException())

        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())
        override suspend fun generateAvatar(agentId: String, prompt: String): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
            Result.failure(UnsupportedOperationException())

    }

    private fun newViewModel(convRepo: GateConversationRepository): HomeViewModel =
        HomeViewModel(
            conversationRepository = convRepo,
            agentRepository = FakeAgentRepository(),
            syncChannelManager = SyncChannelManager(
                sseClient = SseClient(OkHttpClient()),
                tokenStore = InMemoryTokenStore(TokenPair("a", "r")),
                json = TestRetrofit.json,
                baseUrl = "http://localhost:1/api/v1/",
                sessionGate = SessionGate().apply { open() },
                ioDispatcher = Dispatchers.IO,
                scope = CoroutineScope(SupervisorJob() + CoroutineName("test")),
            ),
        )

    @Test
    fun `慢的旧搜索结果不得覆盖新的搜索词`() = runTest {
        val convRepo = GateConversationRepository()
        val vm = newViewModel(convRepo)
        advanceUntilIdle()

        // 初始刷新挂起（旧查询，无关键词）
        assertEquals(1, convRepo.queries.size)
        assertEquals(null, convRepo.queries[0].search)

        // 用户输入新关键词：旧刷新应被取消，只留新查询
        vm.setSearchQuery("周报")
        advanceUntilIdle()
        assertEquals("旧刷新应被取消、只留新查询", 2, convRepo.queries.size)
        assertEquals("周报", convRepo.queries.last().search)

        // 旧查询即使先完成也不落库（Job 已被取消）
        convRepo.nextGate.complete(Unit)
        advanceUntilIdle()
        assertEquals("取消后的旧任务不应产生第三次请求", 2, convRepo.queries.size)
    }

    @Test
    fun `静默刷新不进入加载态`() = runTest {
        val convRepo = GateConversationRepository()
        val vm = newViewModel(convRepo)
        advanceUntilIdle()
        convRepo.nextGate.complete(Unit)
        advanceUntilIdle()
        assertFalse("初始完成后不在加载态", vm.uiState.value.isLoading)

        // 同步联动的内部路径（message.created → refreshSilently）：不应闪加载视图
        vm.refreshSilently()
        assertFalse("静默刷新不应进入加载态", vm.uiState.value.isLoading)
        convRepo.nextGate.complete(Unit)
        advanceUntilIdle()
        assertFalse(vm.uiState.value.isLoading)
    }
}
