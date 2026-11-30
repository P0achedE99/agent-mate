package com.poachedegg.agentmate.ui.home

import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.SseClient
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import kotlinx.coroutines.CoroutineName
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Before
import org.junit.Test

/** 会话列表 ViewModel 单测（C2）：带变量智能体的表单流转 */
@OptIn(ExperimentalCoroutinesApi::class)
class HomeVariablesFormTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 会话仓库桩：记录建会话调用 */
    private class FakeConversationRepository : ConversationRepository {
        // 导出 Word（S15）：本测试不覆盖导出流程，桩实现直接不可用
        override suspend fun exportConversationWord(
            conversationId: String,
            exportDir: java.io.File,
            fallbackTitle: String?,
        ): Result<java.io.File> = Result.failure(UnsupportedOperationException())

        val createdVariables = mutableListOf<Map<String, String>?>()

        override suspend fun listConversations(
            page: Int,
            pageSize: Int,
            search: String?,
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
        ): Result<ConversationPage> = Result.success(ConversationPage(emptyList(), 0, false))

        override suspend fun getConversation(conversationId: String): Result<Conversation> =
            Result.failure(UnsupportedOperationException())

        override suspend fun getMainConversation(): Result<Conversation> =
            Result.failure(UnsupportedOperationException())

        override suspend fun usageSummary(conversationId: String): Result<com.poachedegg.agentmate.model.ConversationUsageSummary> =
            Result.failure(UnsupportedOperationException())

        override suspend fun createConversation(
            agentId: String,
            title: String?,
            variables: Map<String, String>?,
        ): Result<Conversation> {
            createdVariables += variables
            return Result.failure(IllegalStateException("skip navigation"))
        }

        override suspend fun updateConversation(
            conversationId: String,
            title: String?,
            pinned: Boolean?,
            archived: Boolean?,
            agentId: String?,
            variables: Map<String, String>?,
            memoryEnabled: Boolean?,
        ): Result<Conversation> = Result.failure(UnsupportedOperationException())

        override suspend fun deleteConversation(conversationId: String): Result<Unit> = Result.success(Unit)
        override suspend fun listMessages(conversationId: String, beforeId: String?, limit: Int): Result<com.poachedegg.agentmate.model.MessagePage> =
            Result.failure(UnsupportedOperationException())

        override suspend fun confirmToolCall(conversationId: String, callId: String, approve: Boolean): Result<Unit> =
            Result.failure(UnsupportedOperationException())
        override suspend fun stopGeneration(conversationId: String): Result<Unit> = Result.success(Unit)
        override suspend fun rateMessage(messageId: String, rating: com.poachedegg.agentmate.model.FeedbackRating): Result<Unit> =
            Result.success(Unit)

        override suspend fun deleteMessage(messageId: String): Result<Unit> = Result.success(Unit)
        override suspend fun batchDeleteConversations(ids: List<String>): Result<com.poachedegg.agentmate.model.BatchDeleteResult> =
            Result.failure(UnsupportedOperationException())

        override suspend fun listFolders(): Result<List<com.poachedegg.agentmate.model.Folder>> =
            Result.failure(UnsupportedOperationException())
        override suspend fun createFolder(name: String): Result<com.poachedegg.agentmate.model.Folder> =
            Result.failure(UnsupportedOperationException())
        override suspend fun renameFolder(folderId: String, name: String): Result<com.poachedegg.agentmate.model.Folder> =
            Result.failure(UnsupportedOperationException())

        override suspend fun deleteFolder(folderId: String): Result<Unit> = Result.success(Unit)
        override suspend fun moveConversationToFolder(conversationId: String, folderId: String?): Result<Conversation> =
            Result.failure(UnsupportedOperationException())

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

    /** 智能体仓库桩：只返回给定列表 */
    private class FakeAgentRepository(private val agents: List<Agent>) : AgentRepository {
        override suspend fun listAgents(): Result<List<Agent>> = Result.success(agents)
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

    private val variabledAgent = Agent(
        id = "a-var",
        name = "带变量助手",
        description = "",
        variables = listOf("名字"),
        systemPrompt = "你是{{名字}}",
        modelConfig = com.poachedegg.agentmate.model.AgentModelConfig("p", "m", 0.5, 1.0, 512),
        greeting = "",
        suggestedQuestions = emptyList(),
        enabledTools = emptyList(),
        isBuiltin = false,
    )

    private fun newViewModel(agentRepo: AgentRepository, convRepo: ConversationRepository): HomeViewModel =
        HomeViewModel(
            conversationRepository = convRepo,
            agentRepository = agentRepo,
            syncChannelManager = SyncChannelManager(
                sseClient = SseClient(OkHttpClient()),
                tokenStore = InMemoryTokenStore(),
                json = TestRetrofit.json,
                baseUrl = "http://localhost:1/api/v1/",
                sessionGate = com.poachedegg.agentmate.data.sync.SessionGate(),
                ioDispatcher = Dispatchers.IO,
                scope = CoroutineScope(SupervisorJob() + Dispatchers.IO + CoroutineName("test")),
            ),
        )

    @Test
    fun `带变量的智能体先弹表单不直接建会话`() = runTest {
        val convRepo = FakeConversationRepository()
        val vm = newViewModel(FakeAgentRepository(listOf(variabledAgent)), convRepo)
        vm.ensureAgents()

        vm.onAgentSelected(variabledAgent)

        assertNotNull("应先弹变量表单", vm.uiState.value.pendingVariablesAgent)
        assertEquals("表单确认前不应建会话", 0, convRepo.createdVariables.size)
    }

    @Test
    fun `表单确认提交变量值`() = runTest {
        val convRepo = FakeConversationRepository()
        val vm = newViewModel(FakeAgentRepository(listOf(variabledAgent)), convRepo)
        vm.ensureAgents()
        vm.onAgentSelected(variabledAgent)

        vm.confirmVariablesForm(mapOf("名字" to "小安"))

        assertNull("表单应关闭", vm.uiState.value.pendingVariablesAgent)
        assertEquals(listOf<Map<String, String>?>(mapOf("名字" to "小安")), convRepo.createdVariables)
    }

    @Test
    fun `表单允许留空提交`() = runTest {
        val convRepo = FakeConversationRepository()
        val vm = newViewModel(FakeAgentRepository(listOf(variabledAgent)), convRepo)
        vm.ensureAgents()
        vm.onAgentSelected(variabledAgent)

        vm.confirmVariablesForm(mapOf("名字" to ""))

        assertEquals(listOf<Map<String, String>?>(mapOf("名字" to "")), convRepo.createdVariables)
    }

    @Test
    fun `取消表单不建会话`() = runTest {
        val convRepo = FakeConversationRepository()
        val vm = newViewModel(FakeAgentRepository(listOf(variabledAgent)), convRepo)
        vm.ensureAgents()
        vm.onAgentSelected(variabledAgent)

        vm.cancelVariablesForm()

        assertNull(vm.uiState.value.pendingVariablesAgent)
        assertEquals(0, convRepo.createdVariables.size)
    }

    @Test
    fun `无变量智能体直接建会话`() = runTest {
        val plainAgent = variabledAgent.copy(id = "a-plain", variables = emptyList())
        val convRepo = FakeConversationRepository()
        val vm = newViewModel(FakeAgentRepository(listOf(plainAgent)), convRepo)
        vm.ensureAgents()

        vm.onAgentSelected(plainAgent)

        assertNull(vm.uiState.value.pendingVariablesAgent)
        assertEquals(listOf<Map<String, String>?>(emptyMap()), convRepo.createdVariables)
    }

    /** 表单相关的接口异常归类（与删除冲突共用数据通路） */
    @Test
    fun `409 错误包携带 data`() {
        val error = ApiException(12100, "还有会话在使用", httpStatus = 409)
        assertEquals(409, error.httpStatus)
    }
}
