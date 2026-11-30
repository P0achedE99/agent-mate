package com.poachedegg.agentmate.ui.home

import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.sync.SessionGate
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.data.remote.SseParser
import com.poachedegg.agentmate.data.remote.SseTransport
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.remote.dto.AgentBriefDto
import com.poachedegg.agentmate.data.remote.dto.ConversationDto
import com.poachedegg.agentmate.data.remote.dto.ConversationUpdatedEventData
import com.poachedegg.agentmate.data.remote.dto.MessageAppendedEventData
import com.poachedegg.agentmate.data.remote.dto.MessageDto
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.BatchDeleteResult
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.Folder
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.MessagePage
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import okhttp3.Request
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * T1 主对话在会话列表侧的行为：主对话从普通列表的数据层排除（刷新、翻页合并、
 * 同步 patch 都不进列）、只剩主对话时空态标记、入口取或建后进入并呈选中态、
 * 失败透出错误、`message.appended` 触发列表静默刷新。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class MainConversationTest {

    private fun mainTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 可脚本化的会话仓库：记录关键调用；可按页号注入固定页（翻页用） */
    private class StubConversationRepository : ConversationRepository {
        // 导出 Word（S15）：本测试不覆盖导出流程，桩实现直接不可用
        override suspend fun exportConversationWord(
            conversationId: String,
            exportDir: java.io.File,
            fallbackTitle: String?,
        ): Result<java.io.File> = Result.failure(UnsupportedOperationException())

        var mainResult: Result<Conversation> = Result.failure(UnsupportedOperationException())
        val mainCalls = mutableListOf<Int>()
        var listConversationsCalls = 0
        val batchDeleteCalls = mutableListOf<List<String>>()
        var batchDeleteResult: Result<BatchDeleteResult> =
            Result.success(BatchDeleteResult(deleted = 1))
        val conversations = MutableStateFlow<List<Conversation>>(emptyList())

        /** 页号 → 固定响应；未命中时回退到 [conversations]（hasMore=false） */
        val pagesByNumber = mutableMapOf<Int, ConversationPage>()

        override suspend fun listConversations(
            page: Int,
            pageSize: Int,
            search: String?,
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
        ): Result<ConversationPage> {
            listConversationsCalls += 1
            pagesByNumber[page]?.let { return Result.success(it) }
            return Result.success(
                ConversationPage(conversations.value, total = conversations.value.size, hasMore = false),
            )
        }

        override suspend fun getConversation(conversationId: String) =
            Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun getMainConversation(): Result<Conversation> {
            mainCalls += 1
            return mainResult
        }

        override suspend fun usageSummary(conversationId: String) =
            Result.failure<com.poachedegg.agentmate.model.ConversationUsageSummary>(UnsupportedOperationException())

        override suspend fun createConversation(agentId: String, title: String?, variables: Map<String, String>?) =
            Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun updateConversation(
            conversationId: String,
            title: String?,
            pinned: Boolean?,
            archived: Boolean?,
            agentId: String?,
            variables: Map<String, String>?,
            memoryEnabled: Boolean?,
        ) = Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun deleteConversation(conversationId: String) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun listMessages(conversationId: String, beforeId: String?, limit: Int) =
            Result.failure<MessagePage>(UnsupportedOperationException())

        override suspend fun stopGeneration(conversationId: String) = Result.success(Unit)

        override suspend fun confirmToolCall(conversationId: String, callId: String, approve: Boolean) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun rateMessage(messageId: String, rating: FeedbackRating) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun deleteMessage(messageId: String) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun batchDeleteConversations(ids: List<String>): Result<BatchDeleteResult> {
            batchDeleteCalls += ids
            return batchDeleteResult
        }

        override suspend fun listFolders() = Result.success(emptyList<Folder>())

        override suspend fun createFolder(name: String) = Result.failure<Folder>(UnsupportedOperationException())

        override suspend fun renameFolder(folderId: String, name: String) =
            Result.failure<Folder>(UnsupportedOperationException())

        override suspend fun deleteFolder(folderId: String) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun moveConversationToFolder(conversationId: String, folderId: String?) =
            Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun uploadImage(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun uploadDocument(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun presignedUrl(fileId: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun openChatStream(
            request: com.poachedegg.agentmate.data.repository.ChatStreamRequest,
            lastEventId: String?,
            onEvent: (com.poachedegg.agentmate.model.ChatEvent) -> Unit,
        ) = throw UnsupportedOperationException()
    }

    private class FakeAgentRepository : AgentRepository {
        override suspend fun listAgents() = Result.success(emptyList<Agent>())
        override suspend fun getAgent(agentId: String) = Result.failure<Agent>(UnsupportedOperationException())
        override suspend fun createAgent(form: AgentForm) = Result.failure<Agent>(UnsupportedOperationException())
        override suspend fun updateAgent(agentId: String, form: AgentForm) =
            Result.failure<Agent>(UnsupportedOperationException())
        override suspend fun deleteAgent(agentId: String, force: Boolean) =
            Result.failure<Unit>(UnsupportedOperationException())
        override suspend fun cloneAgent(agentId: String, name: String?) =
            Result.failure<Agent>(UnsupportedOperationException())
        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())
        override suspend fun generateAvatar(agentId: String, prompt: String): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
            Result.failure(UnsupportedOperationException())

    }

    /** SSE 传输桩：连接挂起保持通道，emit 直达帧回调（与 HomeScrollSignalTest 同型） */
    private class FakeSseTransport : SseTransport {
        var onFrame: ((SseParser.Frame) -> Unit)? = null

        override suspend fun open(
            request: Request,
            shouldStop: () -> Boolean,
            onFrame: (SseParser.Frame) -> Unit,
        ) {
            this.onFrame = onFrame
            awaitCancellation()
        }

        fun emit(frame: SseParser.Frame) = onFrame?.invoke(frame)
    }

    private class Rig(
        val repo: StubConversationRepository,
        val transport: FakeSseTransport,
        val vm: HomeViewModel,
    )

    /** 管理器与虚拟时间调度器同源；门已开、令牌已备，start 即连接；可传入预置好的仓库桩 */
    private fun TestScope.newRig(repo: StubConversationRepository = StubConversationRepository()): Rig {
        val dispatcher = UnconfinedTestDispatcher(testScheduler)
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
        manager.start()
        val vm = HomeViewModel(repo, FakeAgentRepository(), manager)
        advanceUntilIdle()
        return Rig(repo, transport, vm)
    }

    private fun conversation(id: String, isMain: Boolean = false) = Conversation(
        id = id,
        agentId = "a-1",
        agent = AgentBrief("a-1", "助手", null),
        title = if (isMain) "主对话" else "会话 $id",
        pinned = false,
        archived = false,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        isMain = isMain,
    )

    private fun mainConversation() = conversation("c-main", isMain = true)

    /** 构造 conversation.updated 的 SSE 帧 */
    private fun conversationUpdatedFrame(dto: ConversationDto, action: String = "updated"): SseParser.Frame {
        val payload = TestRetrofit.json.encodeToString(
            ConversationUpdatedEventData.serializer(),
            ConversationUpdatedEventData(
                conversationId = dto.id,
                action = action,
                conversation = dto,
            ),
        )
        return SseParser.Frame("evt-${dto.id}", "conversation.updated", payload)
    }

    /** 构造 message.appended 的 SSE 帧 */
    private fun messageAppendedFrame(conversationId: String, messageId: String): SseParser.Frame {
        val payload = TestRetrofit.json.encodeToString(
            MessageAppendedEventData.serializer(),
            MessageAppendedEventData(
                conversationId = conversationId,
                message = MessageDto(
                    id = messageId,
                    conversationId = conversationId,
                    role = "assistant",
                    content = "该交报告了",
                    status = "completed",
                    origin = "reminder",
                    createdAt = "2026-01-02T07:00:00+08:00",
                ),
            ),
        )
        return SseParser.Frame("evt-$messageId", "message.appended", payload)
    }

    @Test
    fun `入口取或建成功后发进入事件且主对话不进普通列表`() = mainTest {
        val rig = newRig()
        val opened = mutableListOf<String>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) {
            rig.vm.events.collect { if (it is HomeUiEvent.OpenConversation) opened += it.conversationId }
        }
        rig.repo.mainResult = Result.success(mainConversation())

        rig.vm.openMainConversation()
        advanceUntilIdle()

        assertEquals(1, rig.repo.mainCalls.size)
        assertEquals(listOf("c-main"), opened)
        // 数据层排除：主对话只从入口卡片进，普通列表里不能出现
        assertTrue(rig.vm.uiState.value.conversations.isEmpty())
        assertEquals("c-main", rig.vm.uiState.value.mainConversationId)
        assertEquals("c-main", rig.vm.uiState.value.activeConversationId)
        assertTrue(
            isMainEntrySelected(
                rig.vm.uiState.value.mainConversationId,
                rig.vm.uiState.value.activeConversationId,
            ),
        )
        assertFalse(rig.vm.mainOpening.value)
    }

    @Test
    fun `入口取或建失败透出错误不发进入事件`() = mainTest {
        val rig = newRig()
        val opened = mutableListOf<String>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) {
            rig.vm.events.collect { if (it is HomeUiEvent.OpenConversation) opened += it.conversationId }
        }
        rig.repo.mainResult = Result.failure(RuntimeException("网络不可用"))

        rig.vm.openMainConversation()
        advanceUntilIdle()

        assertEquals("网络不可用", rig.vm.uiState.value.actionError)
        assertTrue(opened.isEmpty())
        assertFalse(rig.vm.mainOpening.value)
    }

    @Test
    fun `刷新排除主对话后多选批量删除只含普通会话`() = mainTest {
        val rig = newRig()
        rig.repo.conversations.value = listOf(mainConversation(), conversation("c-2"), conversation("c-3"))
        rig.vm.refreshSilently()
        advanceUntilIdle()

        // 主对话已在数据层被排除，列表只剩普通会话
        assertEquals(listOf("c-2", "c-3"), rig.vm.uiState.value.conversations.map { it.id })

        // 普通会话的多选与批量删除行为不变；列表里没有主对话可误勾
        rig.vm.enterSelectionMode("c-2")
        assertTrue(rig.vm.uiState.value.selectionMode)
        rig.vm.toggleSelected("c-3")
        rig.vm.selectAll()
        assertEquals(setOf("c-2", "c-3"), rig.vm.uiState.value.selectedIds)

        rig.vm.batchDeleteSelected()
        advanceUntilIdle()
        assertEquals(listOf(listOf("c-2", "c-3")), rig.repo.batchDeleteCalls)
    }

    @Test
    fun `刷新与翻页合并都排除主对话`() = mainTest {
        // 翻页漂移场景：主对话也可能出现在第二页，合并时同样要排除；
        // 页面桩必须在建 ViewModel 前备好，init 的首刷要消费第 1 页拿到 hasMore=true
        val repo = StubConversationRepository()
        repo.pagesByNumber[1] = ConversationPage(
            listOf(mainConversation(), conversation("c-1")), total = 3, hasMore = true,
        )
        repo.pagesByNumber[2] = ConversationPage(
            listOf(conversation("c-2"), mainConversation()), total = 3, hasMore = false,
        )
        val rig = newRig(repo)
        assertEquals(listOf("c-1"), rig.vm.uiState.value.conversations.map { it.id })

        rig.vm.loadMore()
        advanceUntilIdle()

        assertEquals(listOf("c-1", "c-2"), rig.vm.uiState.value.conversations.map { it.id })
        assertFalse(rig.vm.uiState.value.hasMore)
        assertEquals("c-main", rig.vm.uiState.value.mainConversationId)
    }

    @Test
    fun `只剩主对话时列表为空并标记 onlyMain`() = mainTest {
        val rig = newRig()
        rig.repo.conversations.value = listOf(mainConversation())
        rig.vm.refreshSilently()
        advanceUntilIdle()

        assertTrue(rig.vm.uiState.value.conversations.isEmpty())
        assertTrue(rig.vm.uiState.value.onlyMainConversation)
    }

    @Test
    fun `有普通会话时不标记 onlyMain`() = mainTest {
        val rig = newRig()
        rig.repo.conversations.value = listOf(mainConversation(), conversation("c-1"))
        rig.vm.refreshSilently()
        advanceUntilIdle()

        assertFalse(rig.vm.uiState.value.onlyMainConversation)
    }

    @Test
    fun `同步更新主对话不进普通列表`() = mainTest {
        val rig = newRig()
        rig.repo.conversations.value = listOf(conversation("c-1"))
        rig.vm.refreshSilently()
        advanceUntilIdle()

        rig.transport.emit(
            conversationUpdatedFrame(
                ConversationDto(
                    id = "c-main",
                    agentId = "a-1",
                    agent = AgentBriefDto("a-1", "助手"),
                    title = "主对话",
                    pinned = false,
                    archived = false,
                    createdAt = "2026-01-01T00:00:00Z",
                    updatedAt = "2026-01-01T00:00:00Z",
                    isMain = true,
                ),
            ),
        )
        advanceUntilIdle()

        // 主对话的同步 patch 只记录 id，不插入普通列表
        assertEquals(listOf("c-1"), rig.vm.uiState.value.conversations.map { it.id })
        assertEquals("c-main", rig.vm.uiState.value.mainConversationId)
    }

    @Test
    fun `打开普通会话后主对话入口退出选中态`() = mainTest {
        val rig = newRig()
        rig.repo.mainResult = Result.success(mainConversation())
        rig.vm.openMainConversation()
        advanceUntilIdle()
        assertTrue(
            isMainEntrySelected(
                rig.vm.uiState.value.mainConversationId,
                rig.vm.uiState.value.activeConversationId,
            ),
        )

        rig.vm.setActiveConversation("c-9")
        assertFalse(
            isMainEntrySelected(
                rig.vm.uiState.value.mainConversationId,
                rig.vm.uiState.value.activeConversationId,
            ),
        )
    }

    @Test
    fun `message_appended 同步事件触发列表静默刷新`() = mainTest {
        val rig = newRig()
        advanceUntilIdle()
        val callsBefore = rig.repo.listConversationsCalls

        rig.transport.emit(messageAppendedFrame("c-1", "m-1"))
        advanceUntilIdle()

        assertTrue(
            "appended 事件后应再拉一次列表（前后 $callsBefore → ${rig.repo.listConversationsCalls}）",
            rig.repo.listConversationsCalls > callsBefore,
        )
    }
}
