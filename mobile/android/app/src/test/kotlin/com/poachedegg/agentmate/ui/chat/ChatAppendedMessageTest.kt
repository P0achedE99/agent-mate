package com.poachedegg.agentmate.ui.chat

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskDraft
import com.poachedegg.agentmate.data.remote.dto.TaskFormInput
import com.poachedegg.agentmate.data.remote.dto.TaskPage
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ChatStreamOutcome
import com.poachedegg.agentmate.data.repository.ChatStreamRequest
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.repository.TodoRepository
import com.poachedegg.agentmate.data.repository.VoiceOption
import com.poachedegg.agentmate.data.repository.VoiceRepository
import com.poachedegg.agentmate.data.repository.VoiceSettingsRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.media.CallAudioRouter
import com.poachedegg.agentmate.media.CallSettingsRepository
import com.poachedegg.agentmate.media.MicSensitivity
import com.poachedegg.agentmate.media.RecordedSegment
import com.poachedegg.agentmate.media.RecorderAutoFinish
import com.poachedegg.agentmate.media.SpeechAudioSink
import com.poachedegg.agentmate.media.SpeechAudioStream
import com.poachedegg.agentmate.media.SpeechFocusController
import com.poachedegg.agentmate.media.SpeechPlayer
import com.poachedegg.agentmate.media.VoiceRecorder
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.BatchDeleteResult
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.ConversationUsageSummary
import com.poachedegg.agentmate.model.Folder
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.model.MessageCard
import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.ReminderCardAction
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream

/**
 * T1 主对话在对话页的行为：`message.appended` 的插入位置（接在父消息后、
 * 流式生成中插入、别的会话不落地）、`message.updated` 的整条替换（附件
 * 后到挂回、树里没有的不新增、流式中的不覆盖）、会话费用汇总的三态、
 * 提醒卡片的三个按钮与成功/失败反馈。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class ChatAppendedMessageTest {

    /** 与 ChatViewModelTest 同一套装卸约定：Main 与 runTest 同源 */
    private fun chatTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 全量历史可变的会话仓库：listMessages 恒回当前快照（首屏与对账共用） */
    private open class FakeConversationRepository : ConversationRepository {
        // 导出 Word（S15）：本测试不覆盖导出流程，桩实现直接不可用
        override suspend fun exportConversationWord(
            conversationId: String,
            exportDir: java.io.File,
            fallbackTitle: String?,
        ): Result<java.io.File> = Result.failure(UnsupportedOperationException())

        val history = mutableListOf<ChatMessage>()
        val usageSummaryCalls = mutableListOf<String>()
        var usageSummaryResult: Result<ConversationUsageSummary> =
            Result.success(ConversationUsageSummary(0, 0, null, 0, 0))
        var onStream: (suspend (ChatStreamRequest, (ChatEvent) -> Unit) -> ChatStreamOutcome)? = null

        override suspend fun listConversations(
            page: Int,
            pageSize: Int,
            search: String?,
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
        ): Result<ConversationPage> = Result.failure(UnsupportedOperationException())

        override suspend fun getConversation(conversationId: String): Result<Conversation> =
            Result.success(conversation())

        override suspend fun getMainConversation(): Result<Conversation> =
            Result.failure(UnsupportedOperationException())

        override suspend fun usageSummary(conversationId: String): Result<ConversationUsageSummary> {
            usageSummaryCalls += conversationId
            return usageSummaryResult
        }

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
            Result.success(MessagePage(history.toList(), hasMore = false))

        override suspend fun stopGeneration(conversationId: String) = Result.success(Unit)

        override suspend fun confirmToolCall(conversationId: String, callId: String, approve: Boolean) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun rateMessage(messageId: String, rating: FeedbackRating) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun deleteMessage(messageId: String) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun batchDeleteConversations(ids: List<String>) =
            Result.failure<BatchDeleteResult>(UnsupportedOperationException())

        override suspend fun listFolders() = Result.failure<List<Folder>>(UnsupportedOperationException())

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
            request: ChatStreamRequest,
            lastEventId: String?,
            onEvent: (ChatEvent) -> Unit,
        ): ChatStreamOutcome = onStream?.invoke(request, onEvent)
            ?: ChatStreamOutcome(reachedEnd = true, lastEventId = null)
    }

    private class FakeTodoRepository : TodoRepository {
        val completeCalls = mutableListOf<String>()
        val snoozeCalls = mutableListOf<Pair<String, Int>>()
        var gate: CompletableDeferred<Unit>? = null
        var snoozeResult: Result<Task> = Result.success(task())

        override suspend fun list(status: String, page: Int, pageSize: Int) =
            Result.failure<TaskPage>(UnsupportedOperationException())

        override suspend fun create(form: TaskFormInput) = Result.failure<Task>(UnsupportedOperationException())

        override suspend fun update(taskId: String, form: TaskFormInput) =
            Result.failure<Task>(UnsupportedOperationException())

        override suspend fun delete(taskId: String) = Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun complete(taskId: String): Result<Task> {
            completeCalls += taskId
            gate?.await()
            return Result.success(task())
        }

        override suspend fun reopen(taskId: String) = Result.failure<Task>(UnsupportedOperationException())

        override suspend fun snooze(taskId: String, minutes: Int): Result<Task> {
            snoozeCalls += taskId to minutes
            return snoozeResult
        }

        override suspend fun parse(text: String) = Result.failure<TaskDraft>(UnsupportedOperationException())

        private fun task() = Task(
            id = "t-1",
            title = "任务",
            notes = "",
            dueAt = null,
            remindAt = null,
            repeatRule = null,
            status = TaskStatus.PENDING,
            completedAt = null,
            createdAt = "2026-01-01T00:00:00Z",
        )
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

    private class FakeSyncEventSource : SyncEventSource {
        val flow = MutableSharedFlow<SyncEvent>(extraBufferCapacity = 8)
        override val events: SharedFlow<SyncEvent> = flow
        fun emit(event: SyncEvent) = flow.tryEmit(event)
    }

    // ---- 语音相关最小桩（本文件用例不触碰语音路径） ----

    private class StubVoiceRecorder : VoiceRecorder {
        private val recordingFlow = MutableStateFlow(false)
        override val recording: StateFlow<Boolean> = recordingFlow
        override val level: StateFlow<Float> = MutableStateFlow(0f)
        override val totalDurationMs: StateFlow<Long> = MutableStateFlow(0L)
        override val segmentCount: StateFlow<Int> = MutableStateFlow(0)
        override val autoFinished: SharedFlow<RecorderAutoFinish> = MutableSharedFlow()
        override fun start() {}
        override fun requestStop() {}
        override suspend fun awaitResult(): List<RecordedSegment> = emptyList()
        override fun release() {}
    }

    private class StubVoiceRepository : VoiceRepository {
        override suspend fun transcribe(wav: ByteArray, fileName: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun synthesizeSpeech(text: String, voice: String?) =
            Result.success(SpeechAudioStream(ByteArrayInputStream(byteArrayOf(0, 0, 0, 0)), "audio/pcm"))

        override suspend fun listVoices(): Result<List<VoiceOption>> =
            Result.failure(UnsupportedOperationException())
    }

    private class StubVoiceSettings : VoiceSettingsRepository {
        override val ttsVoice: Flow<String?> = MutableStateFlow("stella")
        override val autoReadEnabled: Flow<Boolean> = MutableStateFlow(false)
        override suspend fun setTtsVoice(id: String?) {}
        override suspend fun setAutoReadEnabled(enabled: Boolean) {}
    }

    private class StubCallSettings : CallSettingsRepository {
        override val micSensitivity: Flow<MicSensitivity> = MutableStateFlow(MicSensitivity.MEDIUM)
        override suspend fun setMicSensitivity(value: MicSensitivity) {}
    }

    private class StubCallAudioRouter : CallAudioRouter {
        override var speakerOn: Boolean = true
        override fun activate(startOnSpeaker: Boolean) {}
        override fun setSpeaker(on: Boolean) {}
        override fun deactivate() {}
    }

    private class StubFocus : SpeechFocusController {
        override fun acquire(onLoss: () -> Unit): Boolean = true
        override fun release() {}
    }

    private class StubSink : SpeechAudioSink {
        override fun start(sampleRate: Int) {}
        override fun write(pcm: ByteArray) {}
        override suspend fun drain() {}
        override fun pause() {}
        override fun resume() {}
        override fun release() {}
    }

    /** 装配结果：被测 ViewModel 与可断言的桩 */
    private class Rig(
        val vm: ChatViewModel,
        val repo: FakeConversationRepository,
        val todo: FakeTodoRepository,
        val sync: FakeSyncEventSource,
    )

    private fun TestScope.newViewModel(
        repo: FakeConversationRepository,
        todo: FakeTodoRepository = FakeTodoRepository(),
        sync: FakeSyncEventSource = FakeSyncEventSource(),
        holder: com.poachedegg.agentmate.notifications.VisibleConversationHolder =
            com.poachedegg.agentmate.notifications.VisibleConversationHolder(),
    ): Rig {
        val dispatcher = UnconfinedTestDispatcher(testScheduler)
        val player = SpeechPlayer(
            synthesizer = { text -> StubVoiceRepository().synthesizeSpeech(text, "stella").getOrThrow() },
            scope = CoroutineScope(dispatcher),
            sinkFactory = { StubSink() },
            dispatcher = dispatcher,
            focus = StubFocus(),
        )
        val vm = ChatViewModel(
            savedStateHandle = SavedStateHandle(mapOf("sessionId" to "c-1")),
            conversationRepository = repo,
            agentRepository = FakeAgentRepository(),
            syncEventSource = sync,
            voiceRepository = StubVoiceRepository(),
            voiceSettings = StubVoiceSettings(),
            callSettings = StubCallSettings(),
            speechPlayer = player,
            recorder = StubVoiceRecorder(),
            callAudioRouter = StubCallAudioRouter(),
            todoRepository = todo,
            visibleConversation = holder,
            appearanceRepository = StubAppearanceRepository(),
            shareInbound = com.poachedegg.agentmate.entrypoints.ShareInboundBus(),
            mainConversationCache = com.poachedegg.agentmate.ui.main.MainConversationCache(),
            draftMemory = ChatDraftMemory(),
            widgetSuggestionCache = com.poachedegg.agentmate.widgets.WidgetSuggestionCache.NONE,
            chatInputFocus = com.poachedegg.agentmate.entrypoints.ChatInputFocusBus(),
        )
        return Rig(vm, repo, todo, sync)
    }

    /** 背景偏好桩：ChatViewModel 构造必填，测试不关心其内容 */
    private class StubAppearanceRepository : com.poachedegg.agentmate.data.repository.AppearanceRepository {
        override val personalization =
            kotlinx.coroutines.flow.MutableStateFlow(com.poachedegg.agentmate.data.repository.PersonalizationPrefs())
        override suspend fun setColorMode(mode: com.poachedegg.agentmate.ui.theme.ColorMode) {}
        override suspend fun setCustomColors(primary: Int, secondary: Int) {}
        override suspend fun setUiSize(size: com.poachedegg.agentmate.ui.theme.UiSize) {}
        override suspend fun importChatBackground(uriString: String): Boolean = false
        override suspend fun setChatBackgroundParams(brightness: Int, blurDp: Int, dimPercent: Int) {}
        override suspend fun resetChatBackground() {}
    }

    private fun message(
        id: String,
        role: MessageRole = MessageRole.ASSISTANT,
        parent: String? = null,
        content: String = "内容 $id",
        origin: MessageOrigin = MessageOrigin.CHAT,
        card: MessageCard? = null,
        createdAt: String = "2026-01-01T00:00:0${id.hashCode().toString().let { (it[0] - '0').coerceIn(0, 9) }}Z",
    ) = ChatMessage(
        id = id,
        conversationId = "c-1",
        role = role,
        content = content,
        reasoningContent = null,
        toolCalls = emptyList(),
        citations = emptyList(),
        attachments = emptyList(),
        status = MessageStatus.COMPLETED,
        usage = null,
        model = null,
        errorMessage = null,
        parentMessageId = parent,
        createdAt = createdAt,
        origin = origin,
        card = card,
    )

    private fun reminderCard() = MessageCard(
        type = ReminderCardAction.TYPE_REMINDER,
        taskId = "t-1",
        title = "去上课",
        dueAt = "2026-01-02T07:00:00+08:00",
        repeat = false,
        missed = true,
        actions = listOf(ReminderCardAction.COMPLETE, ReminderCardAction.SNOOZE_1H, ReminderCardAction.SNOOZE_TOMORROW),
    )

    private fun reminderMessage(parent: String = "a-1") = message(
        id = "m-rem",
        origin = MessageOrigin.REMINDER,
        parent = parent,
        card = reminderCard(),
    )

    // ---- message.appended：插入位置 ----

    @Test
    fun `appended 消息按 parent_message_id 接在当前叶子之后`() = chatTest {
        val repo = FakeConversationRepository().apply {
            history += message("u-1", role = MessageRole.USER, parent = null)
            history += message("a-1", parent = "u-1")
        }
        val rig = newViewModel(repo)
        runCurrent()
        assertEquals(listOf("u-1", "a-1"), rig.vm.uiState.value.path.map { it.id })

        // 系统追加的提醒消息：父节点是当前叶子 a-1 → 路径延展到它
        rig.sync.emit(
            SyncEvent.MessageAppended(
                conversationId = "c-1",
                message = message("m-r", origin = MessageOrigin.REMINDER, parent = "a-1", card = reminderCard()),
            ),
        )
        runCurrent()

        assertEquals(listOf("u-1", "a-1", "m-r"), rig.vm.uiState.value.path.map { it.id })
    }

    @Test
    fun `appended 消息挂在非叶子节点时不切换当前分支`() = chatTest {
        val repo = FakeConversationRepository().apply {
            history += message("u-1", role = MessageRole.USER, parent = null)
            history += message("a-1", parent = "u-1")
            // 另一条早分支：a-old 挂在 u-1 下（不是当前叶子）
            history += message("a-old", parent = "u-1", createdAt = "2025-01-01T00:00:00Z")
        }
        val rig = newViewModel(repo)
        runCurrent()
        assertEquals(listOf("u-1", "a-1"), rig.vm.uiState.value.path.map { it.id })

        rig.sync.emit(
            SyncEvent.MessageAppended(
                conversationId = "c-1",
                message = message("m-x", origin = MessageOrigin.SYSTEM, parent = "a-old"),
            ),
        )
        runCurrent()

        // 当前分支不动：新消息只在树上就位（切分支后可见），路径仍是原叶子
        assertEquals(listOf("u-1", "a-1"), rig.vm.uiState.value.path.map { it.id })
    }

    @Test
    fun `流式生成中 appended 消息插到流式助手消息之后`() = chatTest {
        val repo = FakeConversationRepository().apply {
            history += message("u-1", role = MessageRole.USER, parent = null)
            history += message("a-1", parent = "u-1")
        }
        val gate = CompletableDeferred<Unit>()
        repo.onStream = { request, onEvent ->
            check(request is ChatStreamRequest.Send)
            onEvent(ChatEvent.MessageStart(messageId = "m-a", model = "test-model"))
            onEvent(ChatEvent.MessageDelta("生成中"))
            gate.await()
            onEvent(ChatEvent.MessageDone(messageId = "m-a", finishReason = "stop"))
            ChatStreamOutcome(reachedEnd = true, lastEventId = null)
        }
        val rig = newViewModel(repo)
        runCurrent()
        rig.vm.setDraft("问题")
        rig.vm.send()
        runCurrent()
        assertTrue(rig.vm.uiState.value.isStreaming)

        // 流式进行中收到主动消息，父节点是正在生成的助手消息 → 接在它后面
        rig.sync.emit(
            SyncEvent.MessageAppended(
                conversationId = "c-1",
                message = message("m-r2", origin = MessageOrigin.AUTOMATION, parent = "m-a"),
            ),
        )
        runCurrent()
        val path = rig.vm.uiState.value.path.map { it.id }
        assertTrue("流式消息应在路径里", "m-a" in path)
        assertTrue("主动消息应在路径里", "m-r2" in path)
        assertTrue("主动消息应排在流式消息之后", path.indexOf("m-a") < path.indexOf("m-r2"))

        gate.complete(Unit)
        advanceUntilIdle()
        assertFalse(rig.vm.uiState.value.isStreaming)
    }

    @Test
    fun `别的会话的 appended 消息不落地`() = chatTest {
        val repo = FakeConversationRepository().apply {
            history += message("u-1", role = MessageRole.USER, parent = null)
        }
        val rig = newViewModel(repo)
        runCurrent()

        // 事件信封与消息本体都属于别的会话（过滤器看的是 message.conversation_id）
        rig.sync.emit(
            SyncEvent.MessageAppended(
                conversationId = "c-other",
                message = message("m-o", parent = "u-1").copy(conversationId = "c-other"),
            ),
        )
        runCurrent()

        assertEquals(listOf("u-1"), rig.vm.uiState.value.path.map { it.id })
    }

    // ---- message.updated：整条替换（附件可能后到） ----

    @Test
    fun `updated 消息整条替换树里那条_附件挂回后可见`() = chatTest {
        val repo = FakeConversationRepository().apply {
            history += message("u-1", role = MessageRole.USER, parent = null)
            history += message("a-1", parent = "u-1")
        }
        val rig = newViewModel(repo)
        runCurrent()
        assertEquals(listOf("u-1", "a-1"), rig.vm.uiState.value.path.map { it.id })

        // 生视频完成：服务端把文件挂回助手消息 → 整条替换
        val withVideo = message("a-1", parent = "u-1", content = "视频已生成").copy(
            attachments = listOf(
                MessageAttachment(
                    fileId = "f-1",
                    fileName = "demo.mp4",
                    mimeType = "video/mp4",
                    sizeBytes = 1024L,
                ),
            ),
        )
        rig.sync.emit(SyncEvent.MessageUpdated(conversationId = "c-1", message = withVideo))
        runCurrent()

        // 路径不变，内容与附件按新快照整条替换
        assertEquals(listOf("u-1", "a-1"), rig.vm.uiState.value.path.map { it.id })
        val replaced = rig.vm.uiState.value.path.single { it.id == "a-1" }
        assertEquals("视频已生成", replaced.content)
        assertEquals(1, replaced.attachments.size)
        assertEquals("video/mp4", replaced.attachments[0].mimeType)
    }

    @Test
    fun `updated 消息不在树里时不新增`() = chatTest {
        val repo = FakeConversationRepository().apply {
            history += message("u-1", role = MessageRole.USER, parent = null)
        }
        val rig = newViewModel(repo)
        runCurrent()

        // 更新事件只负责已有消息；新消息走 created / appended
        rig.sync.emit(
            SyncEvent.MessageUpdated(conversationId = "c-1", message = message("m-fresh", parent = "u-1")),
        )
        runCurrent()

        assertEquals(listOf("u-1"), rig.vm.uiState.value.path.map { it.id })
    }

    @Test
    fun `别的会话的 updated 消息不落地`() = chatTest {
        val repo = FakeConversationRepository().apply {
            history += message("u-1", role = MessageRole.USER, parent = null)
            history += message("a-1", parent = "u-1")
        }
        val rig = newViewModel(repo)
        runCurrent()

        rig.sync.emit(
            SyncEvent.MessageUpdated(
                conversationId = "c-other",
                message = message("a-1", parent = "u-1").copy(conversationId = "c-other"),
            ),
        )
        runCurrent()

        assertEquals("内容 a-1", rig.vm.uiState.value.path.single { it.id == "a-1" }.content)
    }

    @Test
    fun `流式生成中的消息不被 updated 覆盖`() = chatTest {
        val repo = FakeConversationRepository().apply {
            history += message("u-1", role = MessageRole.USER, parent = null)
        }
        val gate = CompletableDeferred<Unit>()
        repo.onStream = { request, onEvent ->
            check(request is ChatStreamRequest.Send)
            onEvent(ChatEvent.MessageStart(messageId = "m-a", model = "test-model"))
            onEvent(ChatEvent.MessageDelta("生成中"))
            gate.await()
            onEvent(ChatEvent.MessageDone(messageId = "m-a", finishReason = "stop"))
            ChatStreamOutcome(reachedEnd = true, lastEventId = null)
        }
        val rig = newViewModel(repo)
        runCurrent()
        rig.vm.setDraft("问题")
        rig.vm.send()
        runCurrent()
        assertTrue(rig.vm.uiState.value.isStreaming)

        // 流式进行中收到同一条消息的旧快照：不让它覆盖流内增量
        rig.sync.emit(
            SyncEvent.MessageUpdated(
                conversationId = "c-1",
                message = message("m-a", parent = "u-1", content = "旧快照"),
            ),
        )
        runCurrent()
        assertEquals("生成中", rig.vm.uiState.value.path.single { it.id == "m-a" }.content)

        gate.complete(Unit)
        advanceUntilIdle()
        assertFalse(rig.vm.uiState.value.isStreaming)
    }

    // ---- 会话费用汇总（B 费用行） ----

    @Test
    fun `进入会话拉一次费用汇总并写入状态`() = chatTest {
        val repo = FakeConversationRepository().apply {
            history += message("u-1", role = MessageRole.USER, parent = null)
            usageSummaryResult = Result.success(
                ConversationUsageSummary(inputTokens = 120, outputTokens = 45, cost = "0.5000", billedCalls = 2, unbilledCalls = 1),
            )
        }
        val rig = newViewModel(repo)
        runCurrent()

        assertEquals(listOf("c-1"), repo.usageSummaryCalls)
        val summary = rig.vm.uiState.value.usageSummary
        assertTrue(summary != null)
        assertEquals(120L, summary!!.inputTokens)
        assertEquals("0.5000", summary.cost)
        assertEquals(1, summary.unbilledCalls)
    }

    @Test
    fun `费用汇总拉取失败静默_状态保持 null`() = chatTest {
        val repo = FakeConversationRepository().apply {
            usageSummaryResult = Result.failure(RuntimeException("网络不可用"))
        }
        val rig = newViewModel(repo)
        runCurrent()

        assertEquals(1, repo.usageSummaryCalls.size)
        assertNull(rig.vm.uiState.value.usageSummary)
    }

    @Test
    fun `手动刷新费用汇总_cost 为 null 原样保留`() = chatTest {
        val rig = newViewModel(FakeConversationRepository())
        runCurrent()
        rig.repo.usageSummaryResult = Result.success(
            ConversationUsageSummary(10, 5, cost = null, billedCalls = 0, unbilledCalls = 3),
        )
        rig.vm.refreshUsageSummary()
        runCurrent()

        val summary = rig.vm.uiState.value.usageSummary!!
        assertNull(summary.cost)
        assertEquals(3, summary.unbilledCalls)
    }

    // ---- 提醒卡片（T1） ----

    private fun repoWithReminder(): FakeConversationRepository = FakeConversationRepository().apply {
        history += message("u-1", role = MessageRole.USER, parent = null)
        history += message("a-1", parent = "u-1")
        history += reminderMessage()
    }

    @Test
    fun `提醒卡片完成动作调待办完成接口并置 done`() = chatTest {
        val events = mutableListOf<ChatUiEvent>()
        val rig = newViewModel(repoWithReminder())
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) {
            rig.vm.events.collect { events += it }
        }
        runCurrent()

        rig.vm.onReminderAction(reminderMessage(), ReminderCardAction.COMPLETE)
        runCurrent()

        assertEquals(listOf("t-1"), rig.todo.completeCalls)
        assertTrue(rig.vm.uiState.value.reminderCards.getValue("m-rem").done)
        assertTrue(events.any { it is ChatUiEvent.ReminderActionSucceeded && it.action == ReminderCardAction.COMPLETE })
    }

    @Test
    fun `提醒卡片推迟 1 小时带 60 分钟`() = chatTest {
        val rig = newViewModel(repoWithReminder())
        runCurrent()

        rig.vm.onReminderAction(reminderMessage(), ReminderCardAction.SNOOZE_1H)
        runCurrent()

        assertEquals(listOf("t-1" to 60), rig.todo.snoozeCalls)
        assertTrue(rig.vm.uiState.value.reminderCards.getValue("m-rem").done)
    }

    @Test
    fun `提醒卡片推迟到明天的分钟数落在 1 到 1440`() = chatTest {
        val rig = newViewModel(repoWithReminder())
        runCurrent()

        rig.vm.onReminderAction(reminderMessage(), ReminderCardAction.SNOOZE_TOMORROW)
        runCurrent()

        val minutes = rig.todo.snoozeCalls.single().second
        assertTrue("minutes 应在 1..1440，实际 $minutes", minutes in 1..1440)
    }

    @Test
    fun `提醒卡片失败透出后端说明_清错后可重试`() = chatTest {
        val rig = newViewModel(repoWithReminder())
        rig.todo.snoozeResult = Result.failure(
            ApiException(businessCode = 13705, message = "该任务没有提醒时间，不能推迟提醒", httpStatus = 422),
        )
        runCurrent()

        rig.vm.onReminderAction(reminderMessage(), ReminderCardAction.SNOOZE_1H)
        runCurrent()
        val failed = rig.vm.uiState.value.reminderCards.getValue("m-rem")
        assertFalse(failed.done)
        assertEquals("该任务没有提醒时间，不能推迟提醒", failed.error)

        rig.vm.clearReminderError("m-rem")
        runCurrent()
        assertNull(rig.vm.uiState.value.reminderCards.getValue("m-rem").error)
        // 清错后可再次提交
        rig.vm.onReminderAction(reminderMessage(), ReminderCardAction.SNOOZE_1H)
        runCurrent()
        assertEquals(2, rig.todo.snoozeCalls.size)
    }

    @Test
    fun `提醒卡片提交在途时再点被忽略`() = chatTest {
        val rig = newViewModel(repoWithReminder())
        rig.todo.gate = CompletableDeferred()
        runCurrent()

        rig.vm.onReminderAction(reminderMessage(), ReminderCardAction.COMPLETE)
        runCurrent()
        assertTrue(rig.vm.uiState.value.reminderCards.getValue("m-rem").busy)
        // 在途再点：不产生第二次调用
        rig.vm.onReminderAction(reminderMessage(), ReminderCardAction.COMPLETE)
        runCurrent()
        assertEquals(1, rig.todo.completeCalls.size)
        rig.todo.gate!!.complete(Unit)
        runCurrent()
        assertTrue(rig.vm.uiState.value.reminderCards.getValue("m-rem").done)
    }

    @Test
    fun `成功后按钮置灰_再点不再发起请求`() = chatTest {
        val rig = newViewModel(repoWithReminder())
        runCurrent()

        rig.vm.onReminderAction(reminderMessage(), ReminderCardAction.COMPLETE)
        runCurrent()
        rig.vm.onReminderAction(reminderMessage(), ReminderCardAction.COMPLETE)
        runCurrent()
        assertEquals(1, rig.todo.completeCalls.size)
    }
}

/** 仓库桩用的最小会话（文件顶层，嵌套类可直接引用） */
private fun conversation() = Conversation(
    id = "c-1",
    agentId = "a-1",
    agent = AgentBrief("a-1", "助手", null),
    title = "测试会话",
    pinned = false,
    archived = false,
    lastMessageAt = null,
    createdAt = "2026-01-01T00:00:00Z",
    updatedAt = "2026-01-01T00:00:00Z",
)
