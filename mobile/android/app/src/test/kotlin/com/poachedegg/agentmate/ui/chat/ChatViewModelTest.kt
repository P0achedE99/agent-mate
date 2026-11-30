package com.poachedegg.agentmate.ui.chat

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ChatStreamOutcome
import com.poachedegg.agentmate.data.repository.ChatStreamRequest
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.repository.VoiceOption
import com.poachedegg.agentmate.data.repository.VoiceRepository
import com.poachedegg.agentmate.data.repository.VoiceSettingsRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.media.CallAudioRouter
import com.poachedegg.agentmate.media.CallError
import com.poachedegg.agentmate.media.CallPhase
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
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.AttachmentStatusUpdate
import com.poachedegg.agentmate.model.AttachmentTextStatus
import com.poachedegg.agentmate.model.BatchDeleteResult
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.FinishReason
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.Folder
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.ReplyTone
import com.poachedegg.agentmate.model.SyncEvent
import com.poachedegg.agentmate.model.ToolCallConfirmStatus
import java.io.ByteArrayInputStream
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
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
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 对话页重新接入进行中回答的单测：进入会话发现 generating 的助手消息后，
 * 用 Attach 请求接到那条回答上从头补发并尾随到 message.done；
 * 接入失败（如消息流不可用）不打断浏览，消息保持服务端落库状态。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class ChatViewModelTest {

    /**
     * 统一入口：Main 调度器与 runTest 同源，且装卸包住整个 runTest——
     * ViewModel 的常驻协程（stateIn/collect）在收尾 drain 时还会派发到 Main，
     * 在 runTest 体内 resetMain 会让 drain 撞上「Main 已卸载」异常。
     */
    private fun chatTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    private class FakeConversationRepository : ConversationRepository {
        // 导出 Word（S15）：本测试不覆盖导出流程，桩实现直接不可用
        override suspend fun exportConversationWord(
            conversationId: String,
            exportDir: java.io.File,
            fallbackTitle: String?,
        ): Result<java.io.File> = Result.failure(UnsupportedOperationException())

        val pages = ArrayDeque<MessagePage>()
        val attachRequests = mutableListOf<ChatStreamRequest.Attach>()

        /** updateConversation 记到的 memory_enabled 参数与可脚本化的返回 */
        val updateMemoryEnabledCalls = mutableListOf<Boolean>()
        var updateResult: Result<Conversation> = Result.failure(UnsupportedOperationException())

        /** 打开流时执行：发事件并返回消费结果；可挂起以便模拟进行中的流 */
        var onStream: (suspend (ChatStreamRequest, (ChatEvent) -> Unit) -> ChatStreamOutcome)? = null

        override suspend fun listConversations(
            page: Int,
            pageSize: Int,
            search: String?,
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
        ): Result<ConversationPage> = Result.failure(UnsupportedOperationException())

        override suspend fun getConversation(conversationId: String): Result<Conversation> = Result.success(testConversation())

        override suspend fun getMainConversation(): Result<Conversation> =
            Result.failure(UnsupportedOperationException())

        /** 费用汇总：可脚本化的返回与调用记录（B 费用行用例） */
        val usageSummaryCalls = mutableListOf<String>()
        var usageSummaryResult: Result<com.poachedegg.agentmate.model.ConversationUsageSummary> =
            Result.failure(UnsupportedOperationException())

        override suspend fun usageSummary(conversationId: String): Result<com.poachedegg.agentmate.model.ConversationUsageSummary> {
            usageSummaryCalls += conversationId
            return usageSummaryResult
        }

        override suspend fun createConversation(agentId: String, title: String?, variables: Map<String, String>?): Result<Conversation> =
            Result.failure(UnsupportedOperationException())

        override suspend fun updateConversation(
            conversationId: String,
            title: String?,
            pinned: Boolean?,
            archived: Boolean?,
            agentId: String?,
            variables: Map<String, String>?,
            memoryEnabled: Boolean?,
        ): Result<Conversation> {
            if (memoryEnabled != null) updateMemoryEnabledCalls += memoryEnabled
            return updateResult
        }

        override suspend fun deleteConversation(conversationId: String): Result<Unit> =
            Result.failure(UnsupportedOperationException())

        override suspend fun listMessages(conversationId: String, beforeId: String?, limit: Int): Result<MessagePage> =
            Result.success(pages.removeFirstOrNull() ?: pages.last())

        override suspend fun stopGeneration(conversationId: String): Result<Unit> = Result.success(Unit)

        /** F6：可脚本化的确认回答结果与调用记录（confirmGate 非空时挂起，供防连点用例） */
        val confirmCalls = mutableListOf<Pair<String, Boolean>>()
        var confirmGate: CompletableDeferred<Unit>? = null
        var confirmResult: Result<Unit> = Result.success(Unit)

        override suspend fun confirmToolCall(conversationId: String, callId: String, approve: Boolean): Result<Unit> {
            confirmCalls += callId to approve
            confirmGate?.await()
            return confirmResult
        }

        override suspend fun rateMessage(messageId: String, rating: FeedbackRating): Result<Unit> =
            Result.failure(UnsupportedOperationException())

        override suspend fun deleteMessage(messageId: String): Result<Unit> =
            Result.failure(UnsupportedOperationException())

        /** 运行轨迹：可脚本化的返回与调用记录（轨迹弹层用例） */
        val traceCalls = mutableListOf<Pair<String, String>>()
        var traceResult: Result<com.poachedegg.agentmate.data.remote.dto.MessageTraceDto> =
            Result.failure(UnsupportedOperationException())

        override suspend fun messageTrace(
            conversationId: String,
            messageId: String,
        ): Result<com.poachedegg.agentmate.data.remote.dto.MessageTraceDto> {
            traceCalls += conversationId to messageId
            return traceResult
        }

        override suspend fun batchDeleteConversations(ids: List<String>): Result<BatchDeleteResult> =
            Result.failure(UnsupportedOperationException())

        override suspend fun listFolders(): Result<List<Folder>> = Result.failure(UnsupportedOperationException())

        override suspend fun createFolder(name: String): Result<Folder> =
            Result.failure(UnsupportedOperationException())

        override suspend fun renameFolder(folderId: String, name: String): Result<Folder> =
            Result.failure(UnsupportedOperationException())

        override suspend fun deleteFolder(folderId: String): Result<Unit> =
            Result.failure(UnsupportedOperationException())

        override suspend fun moveConversationToFolder(conversationId: String, folderId: String?): Result<Conversation> =
            Result.failure(UnsupportedOperationException())

        override suspend fun uploadImage(bytes: ByteArray, fileName: String, mimeType: String): Result<String> =
            Result.failure(UnsupportedOperationException())

        /** 可脚本化的文档上传结果与调用记录（文档附件用例用） */
        val documentUploadCalls = mutableListOf<Pair<String, ByteArray>>()
        var documentUploadResult: Result<String> = Result.failure(UnsupportedOperationException())

        override suspend fun uploadDocument(bytes: ByteArray, fileName: String, mimeType: String): Result<String> {
            documentUploadCalls += fileName to bytes
            return documentUploadResult
        }

        override suspend fun presignedUrl(fileId: String): Result<String> =
            Result.failure(UnsupportedOperationException())

        override suspend fun openChatStream(
            request: ChatStreamRequest,
            lastEventId: String?,
            onEvent: (ChatEvent) -> Unit,
        ): ChatStreamOutcome {
            (request as? ChatStreamRequest.Attach)?.let { attachRequests += it }
            return onStream?.invoke(request, onEvent) ?: ChatStreamOutcome(reachedEnd = false, lastEventId = null)
        }
    }

    private class FakeAgentRepository : AgentRepository {
        /** agent.updated 用例脚本的事件后最新智能体；id 不符或未脚本时按失败处理 */
        var latestOnGet: Agent? = null

        override suspend fun listAgents(): Result<List<Agent>> = Result.success(emptyList())
        override suspend fun getAgent(agentId: String): Result<Agent> =
            latestOnGet?.takeIf { it.id == agentId }?.let { Result.success(it) }
                ?: Result.failure(UnsupportedOperationException())
        override suspend fun createAgent(form: AgentForm): Result<Agent> = Result.failure(UnsupportedOperationException())
        override suspend fun updateAgent(agentId: String, form: AgentForm): Result<Agent> =
            Result.failure(UnsupportedOperationException())
        override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> =
            Result.failure(UnsupportedOperationException())
        override suspend fun cloneAgent(agentId: String, name: String?): Result<Agent> =
            Result.failure(UnsupportedOperationException())
        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String): Result<String> =
            Result.failure(UnsupportedOperationException())
        override suspend fun generateAvatar(agentId: String, prompt: String): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
            Result.failure(UnsupportedOperationException())

    }

    /** 提醒卡片动作的桩：记录 complete / snooze 调用，结果可脚本化 */
    private class FakeTodoRepository : com.poachedegg.agentmate.data.repository.TodoRepository {
        val completeCalls = mutableListOf<String>()
        val snoozeCalls = mutableListOf<Pair<String, Int>>()
        var completeResult: Result<com.poachedegg.agentmate.data.remote.dto.Task> =
            Result.failure(UnsupportedOperationException())
        var snoozeResult: Result<com.poachedegg.agentmate.data.remote.dto.Task> =
            Result.failure(UnsupportedOperationException())

        override suspend fun list(status: String, page: Int, pageSize: Int): Result<com.poachedegg.agentmate.data.remote.dto.TaskPage> =
            Result.failure(UnsupportedOperationException())

        override suspend fun create(form: com.poachedegg.agentmate.data.remote.dto.TaskFormInput): Result<com.poachedegg.agentmate.data.remote.dto.Task> =
            Result.failure(UnsupportedOperationException())

        override suspend fun update(taskId: String, form: com.poachedegg.agentmate.data.remote.dto.TaskFormInput): Result<com.poachedegg.agentmate.data.remote.dto.Task> =
            Result.failure(UnsupportedOperationException())

        override suspend fun delete(taskId: String): Result<Unit> =
            Result.failure(UnsupportedOperationException())

        override suspend fun complete(taskId: String): Result<com.poachedegg.agentmate.data.remote.dto.Task> {
            completeCalls += taskId
            return completeResult
        }

        override suspend fun reopen(taskId: String): Result<com.poachedegg.agentmate.data.remote.dto.Task> =
            Result.failure(UnsupportedOperationException())

        override suspend fun snooze(taskId: String, minutes: Int): Result<com.poachedegg.agentmate.data.remote.dto.Task> {
            snoozeCalls += taskId to minutes
            return snoozeResult
        }

        override suspend fun parse(text: String): Result<com.poachedegg.agentmate.data.remote.dto.TaskDraft> =
            Result.failure(UnsupportedOperationException())
    }

    private class FakeSyncEventSource : SyncEventSource {
        private val flow = MutableSharedFlow<SyncEvent>(extraBufferCapacity = 4)
        override val events: SharedFlow<SyncEvent> = flow

        /** 测试注入同步事件（用户消息落库等） */
        fun emit(event: SyncEvent) {
            flow.tryEmit(event)
        }
    }

    /** 统一入口：装配被测 ViewModel（语音相关依赖默认用假实现，用例可覆写） */
    private fun TestScope.newViewModel(
        repo: FakeConversationRepository,
        sync: FakeSyncEventSource = FakeSyncEventSource(),
        agentRepo: FakeAgentRepository = FakeAgentRepository(),
        voiceRepo: FakeVoiceRepository = FakeVoiceRepository(),
        settings: FakeVoiceSettings = FakeVoiceSettings(),
        callSettings: FakeCallSettings = FakeCallSettings(),
        recorder: FakeVoiceRecorder = FakeVoiceRecorder(),
        callAudioRouter: FakeCallAudioRouter = FakeCallAudioRouter(),
        focus: SpeechFocusController? = null,
        todoRepo: FakeTodoRepository = FakeTodoRepository(),
        visibleConversation: com.poachedegg.agentmate.notifications.VisibleConversationHolder =
            com.poachedegg.agentmate.notifications.VisibleConversationHolder(),
        sessionId: String = "c-1",
        mainConversationCache: com.poachedegg.agentmate.ui.main.MainConversationCache =
            com.poachedegg.agentmate.ui.main.MainConversationCache(),
        shareInbound: com.poachedegg.agentmate.entrypoints.ShareInboundBus =
            com.poachedegg.agentmate.entrypoints.ShareInboundBus(),
        draftMemory: ChatDraftMemory = ChatDraftMemory(),
        offline: com.poachedegg.agentmate.data.repository.OfflineConversationRepository? = null,
        offlineMode: com.poachedegg.agentmate.data.network.OfflineMode =
            com.poachedegg.agentmate.data.network.AlwaysOnlineOfflineMode,
        userPreferences: com.poachedegg.agentmate.data.repository.UserPreferenceRepository =
            com.poachedegg.agentmate.data.repository.NoUserPreferenceRepository,
    ): ChatViewModel {
        // 朗读播放器的 worker 挂在测试调度器上（Unconfined 保证合成调用在入队后同步可见）
        val dispatcher = UnconfinedTestDispatcher(testScheduler)
        val player = SpeechPlayer(
            synthesizer = { text -> voiceRepo.synthesizeSpeech(text, settings.voiceState.value).getOrThrow() },
            scope = CoroutineScope(dispatcher),
            sinkFactory = { FakeSink() },
            dispatcher = dispatcher,
            focus = focus,
        )
        return ChatViewModel(
            savedStateHandle = SavedStateHandle(mapOf("sessionId" to sessionId)),
            conversationRepository = repo,
            agentRepository = agentRepo,
            syncEventSource = sync,
            voiceRepository = voiceRepo,
            voiceSettings = settings,
            callSettings = callSettings,
            speechPlayer = player,
            recorder = recorder,
            callAudioRouter = callAudioRouter,
            todoRepository = todoRepo,
            visibleConversation = visibleConversation,
            appearanceRepository = StubAppearanceRepository(),
            shareInbound = shareInbound,
            mainConversationCache = mainConversationCache,
            draftMemory = draftMemory,
            widgetSuggestionCache = com.poachedegg.agentmate.widgets.WidgetSuggestionCache.NONE,
            chatInputFocus = com.poachedegg.agentmate.entrypoints.ChatInputFocusBus(),
            offlineConversations = offline
                ?: com.poachedegg.agentmate.data.repository.PassthroughOfflineConversationRepository(repo),
            offlineMode = offlineMode,
            userPreferences = userPreferences,
        )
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

    /** 语音用例入口：把桩一并带出来供断言 */
    private fun TestScope.newVoiceViewModel(
        repo: FakeConversationRepository,
    ): Pair<ChatViewModel, Triple<FakeVoiceRepository, FakeVoiceSettings, FakeVoiceRecorder>> {
        val voiceRepo = FakeVoiceRepository()
        val settings = FakeVoiceSettings()
        val recorder = FakeVoiceRecorder()
        val vm = newViewModel(repo, voiceRepo = voiceRepo, settings = settings, recorder = recorder)
        return vm to Triple(voiceRepo, settings, recorder)
    }

    // ---- 语音输入与朗读（G3/G4/N6 前半）的测试桩 ----

    /** 可脚本化的录音器：start/stop 与 recording 状态翻转全部同步可见 */
    private class FakeVoiceRecorder : VoiceRecorder {
        val recordingFlow = MutableStateFlow(false)
        val levelFlow = MutableStateFlow(0f)
        val durationFlow = MutableStateFlow(0L)
        val segmentCountFlow = MutableStateFlow(0)
        val autoFinishedFlow = MutableSharedFlow<RecorderAutoFinish>(extraBufferCapacity = 1)
        var startCalls = 0
        var stopCalls = 0
        var releaseCalls = 0
        var resultSegments: List<RecordedSegment> = emptyList()

        override val recording: StateFlow<Boolean> = recordingFlow
        override val level: StateFlow<Float> = levelFlow
        override val totalDurationMs: StateFlow<Long> = durationFlow
        override val segmentCount: StateFlow<Int> = segmentCountFlow
        override val autoFinished: SharedFlow<RecorderAutoFinish> = autoFinishedFlow

        override fun start() {
            // 对齐真实录音器：已在录时 start 是空操作
            if (recordingFlow.value) return
            startCalls += 1
            recordingFlow.value = true
        }

        override fun requestStop() {
            stopCalls += 1
            recordingFlow.value = false
        }

        override suspend fun awaitResult(): List<RecordedSegment> = resultSegments

        override fun release() {
            releaseCalls += 1
            recordingFlow.value = false
        }
    }

    /** 可脚本化的语音仓库：记录识别/合成请求；synthGate 非空时合成挂起等待放行 */
    private class FakeVoiceRepository : VoiceRepository {
        val transcribeCalls = mutableListOf<ByteArray>()
        var transcribeResult: Result<String> = Result.success("识别文字")
        val synthesizeCalls = mutableListOf<String>()
        var synthesizeResult: Result<SpeechAudioStream> = Result.success(
            SpeechAudioStream(ByteArrayInputStream(byteArrayOf(0, 0, 0, 0)), "audio/pcm"),
        )
        var synthGate: CompletableDeferred<Unit>? = null

        override suspend fun transcribe(wav: ByteArray, fileName: String): Result<String> {
            transcribeCalls += wav
            return transcribeResult
        }

        override suspend fun synthesizeSpeech(text: String, voice: String?): Result<SpeechAudioStream> {
            synthesizeCalls += text
            synthGate?.await()
            return synthesizeResult
        }

        override suspend fun listVoices(): Result<List<VoiceOption>> =
            Result.failure(UnsupportedOperationException())
    }

    /** 可脚本化的语音偏好：开关与音色保存在内存里；null = 跟随渠道默认音色 */
    private class FakeVoiceSettings : VoiceSettingsRepository {
        val voiceState = MutableStateFlow<String?>("stella")
        val autoReadState = MutableStateFlow(false)

        override val ttsVoice: Flow<String?> = voiceState
        override val autoReadEnabled: Flow<Boolean> = autoReadState

        override suspend fun setTtsVoice(id: String?) {
            voiceState.value = id
        }

        override suspend fun setAutoReadEnabled(enabled: Boolean) {
            autoReadState.value = enabled
        }
    }

    /** 记录写块次数的最小输出桩 */
    private class FakeSink : SpeechAudioSink {
        val writes = mutableListOf<ByteArray>()
        override fun start(sampleRate: Int) = Unit
        override fun write(pcm: ByteArray) {
            writes += pcm
        }
        override suspend fun drain() = Unit
        override fun pause() = Unit
        override fun resume() = Unit
        override fun release() = Unit
    }

    /** 记录激活/还原调用的通话音频路由桩 */
    private class FakeCallAudioRouter : CallAudioRouter {
        var activations = 0
        var deactivations = 0
        override var speakerOn: Boolean = true

        override fun activate(startOnSpeaker: Boolean) {
            activations += 1
            speakerOn = startOnSpeaker
        }

        override fun setSpeaker(on: Boolean) {
            speakerOn = on
        }

        override fun deactivate() {
            deactivations += 1
        }
    }

    /** 可脚本化的通话灵敏度偏好（内存态） */
    private class FakeCallSettings : CallSettingsRepository {
        val sensitivityState = MutableStateFlow(MicSensitivity.MEDIUM)

        override val micSensitivity: Flow<MicSensitivity> = sensitivityState

        override suspend fun setMicSensitivity(value: MicSensitivity) {
            sensitivityState.value = value
        }
    }

    /** 可脚本化的音频焦点：granted=false 模拟拿不到焦点，loseFocus 模拟来电抢焦点 */
    private class FakeFocusController : SpeechFocusController {
        var granted = true
        var releaseCalls = 0
        private var onLoss: (() -> Unit)? = null

        override fun acquire(onLoss: () -> Unit): Boolean {
            this.onLoss = onLoss
            return granted
        }

        override fun release() {
            releaseCalls += 1
        }

        fun loseFocus() {
            onLoss?.invoke()
        }
    }

    // ---- 系统分享带入（P1）：草稿只由「主对话页」取走，普通会话页永远不抢 ----

    /** 分享用例的空仓库：种子一页空消息，供 init 的 refresh 消费 */
    private fun seededRepo(): FakeConversationRepository =
        FakeConversationRepository().also { it.pages.addLast(MessagePage(emptyList(), hasMore = false)) }

    @Test
    fun `主对话页取走分享草稿并推进带入序号`() = chatTest {
        val cache = com.poachedegg.agentmate.ui.main.MainConversationCache().apply { conversationId = "c-1" }
        val bus = com.poachedegg.agentmate.entrypoints.ShareInboundBus()
        val vm = newViewModel(seededRepo(), mainConversationCache = cache, shareInbound = bus)
        bus.post("分享的内容")

        vm.consumePendingShare()

        assertEquals("分享的内容", vm.uiState.value.draft)
        assertEquals(1, vm.uiState.value.prefillSeq)
        // 带入即清空暂存
        assertNull(bus.pending.value)
    }

    @Test
    fun `非主对话页不取分享草稿`() = chatTest {
        val cache = com.poachedegg.agentmate.ui.main.MainConversationCache().apply { conversationId = "c-main" }
        val bus = com.poachedegg.agentmate.entrypoints.ShareInboundBus()
        val vm = newViewModel(
            seededRepo(),
            sessionId = "c-other",
            mainConversationCache = cache,
            shareInbound = bus,
        )
        bus.post("分享的内容")

        vm.consumePendingShare()

        assertEquals("", vm.uiState.value.draft)
        assertEquals(0, vm.uiState.value.prefillSeq)
        // 草稿留在暂存里，等主对话页可见时取
        assertEquals("分享的内容", bus.pending.value?.draft)
    }

    @Test
    fun `带入时空一行追加不覆盖正在输入的草稿`() = chatTest {
        val cache = com.poachedegg.agentmate.ui.main.MainConversationCache().apply { conversationId = "c-1" }
        val bus = com.poachedegg.agentmate.entrypoints.ShareInboundBus()
        val vm = newViewModel(seededRepo(), mainConversationCache = cache, shareInbound = bus)
        vm.setDraft("正在写的")
        bus.post("分享的内容")

        vm.consumePendingShare()

        assertEquals("正在写的\n\n分享的内容", vm.uiState.value.draft)
    }

    @Test
    fun `编辑态下带入先取消编辑不再变成编辑重发`() = chatTest {
        val cache = com.poachedegg.agentmate.ui.main.MainConversationCache().apply { conversationId = "c-1" }
        val bus = com.poachedegg.agentmate.entrypoints.ShareInboundBus()
        val repo = FakeConversationRepository().also {
            it.pages.addLast(
                MessagePage(listOf(testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "原消息")), hasMore = false),
            )
        }
        val vm = newViewModel(repo, mainConversationCache = cache, shareInbound = bus)
        runCurrent()
        vm.startEdit("m-u1")
        assertEquals("m-u1", vm.uiState.value.editingMessageId)

        bus.post("分享的内容")
        vm.consumePendingShare()

        // 编辑态被取消：发送不会再被当成编辑重发替换原消息
        assertNull(vm.uiState.value.editingMessageId)
        assertEquals("分享的内容", vm.uiState.value.draft)
        assertEquals(1, vm.uiState.value.prefillSeq)
    }

    @Test
    fun `主对话缓存为空时不带入草稿留在暂存`() = chatTest {
        // 未登录 / 引导未完成：缓存为空 → 不是主对话页，永不取
        val cache = com.poachedegg.agentmate.ui.main.MainConversationCache()
        val bus = com.poachedegg.agentmate.entrypoints.ShareInboundBus()
        val vm = newViewModel(seededRepo(), mainConversationCache = cache, shareInbound = bus)
        bus.post("分享的内容")

        vm.consumePendingShare()

        assertEquals("", vm.uiState.value.draft)
        assertEquals(0, vm.uiState.value.prefillSeq)
        assertEquals("分享的内容", bus.pending.value?.draft)
    }

    @Test
    fun `主对话页销毁未取走的草稿留给重建后的页面`() = chatTest {
        val cache = com.poachedegg.agentmate.ui.main.MainConversationCache().apply { conversationId = "c-1" }
        val bus = com.poachedegg.agentmate.entrypoints.ShareInboundBus()
        bus.post("分享的内容")
        // 上一页在不可见时被销毁、没取走；重建出的主对话页照常取到
        val recreated = newViewModel(seededRepo(), mainConversationCache = cache, shareInbound = bus)

        recreated.consumePendingShare()

        assertEquals("分享的内容", recreated.uiState.value.draft)
        assertEquals(1, recreated.uiState.value.prefillSeq)
    }

    @Test
    fun `主对话页销毁后重建恢复未发送草稿`() = chatTest {
        // P2-2b：顶级页切换 / 入口导航清栈会销毁主对话页（popUpTo MAIN），
        // 未发送草稿经 ChatDraftMemory 在重建的页面上恢复
        val memory = ChatDraftMemory()
        val cache = com.poachedegg.agentmate.ui.main.MainConversationCache().apply { conversationId = "c-1" }
        val first = newViewModel(seededRepo(), mainConversationCache = cache, draftMemory = memory)
        first.setDraft("未发送的草稿")

        val recreated = newViewModel(seededRepo(), mainConversationCache = cache, draftMemory = memory)

        assertEquals("未发送的草稿", recreated.uiState.value.draft)
    }

    @Test
    fun `离开主对话分享后回来草稿仍在且分享空一行追加`() = chatTest {
        val memory = ChatDraftMemory()
        val cache = com.poachedegg.agentmate.ui.main.MainConversationCache().apply { conversationId = "c-1" }
        val bus = com.poachedegg.agentmate.entrypoints.ShareInboundBus()
        val first = newViewModel(seededRepo(), mainConversationCache = cache, shareInbound = bus, draftMemory = memory)
        first.setDraft("未发送的草稿")
        bus.post("分享的内容")

        // 旧页面被销毁；重建出的主对话页先恢复草稿，再带入分享
        val recreated = newViewModel(seededRepo(), mainConversationCache = cache, shareInbound = bus, draftMemory = memory)
        assertEquals("未发送的草稿", recreated.uiState.value.draft)

        recreated.consumePendingShare()

        assertEquals("未发送的草稿\n\n分享的内容", recreated.uiState.value.draft)
        assertEquals(1, recreated.uiState.value.prefillSeq)
        assertNull(bus.pending.value)
    }

    @Test
    fun `发送成功后草稿缓存清空重建不再复活旧草稿`() = chatTest {
        val memory = ChatDraftMemory()
        val cache = com.poachedegg.agentmate.ui.main.MainConversationCache().apply { conversationId = "c-1" }
        val repo = seededRepo()
        // 流收尾后会再对账拉一次历史，补一页供其消费
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        // 脚本化一次成功收尾的流，避免失败回滚把草稿写回
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "1")
        }
        val vm = newViewModel(repo, mainConversationCache = cache, draftMemory = memory)
        runCurrent()

        vm.setDraft("要说的话")
        vm.send()
        runCurrent()

        assertEquals("", vm.uiState.value.draft)
        assertEquals("", memory.read("c-1"))
    }

    @Test
    fun `重新进入会话接入进行中的回答直到结束`() = chatTest {
            val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "帮我数数")
            val generating = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.GENERATING, "", parent = "m-u1")
            // 对账时服务端已是完成态：模拟生成结束后再拉历史
            val done = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.COMPLETED, "1、2、3", parent = "m-u1")
            val repo = FakeConversationRepository()
            repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
            repo.pages.addLast(MessagePage(listOf(done, userMsg), hasMore = false))
            repo.onStream = { request, onEvent ->
                check(request is ChatStreamRequest.Attach && request.messageId == "m-a1")
                onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
                onEvent(ChatEvent.MessageDelta("1、2"))
                onEvent(ChatEvent.MessageDelta("、3"))
                onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
                ChatStreamOutcome(reachedEnd = true, lastEventId = "4")
            }

            val vm = newViewModel(repo)
            runCurrent()

            // 接入完成：叶子是补发完整的那条助手消息，状态与父链都来自服务端
            assertFalse(vm.uiState.value.isStreaming)
            val leaf = vm.uiState.value.path.last()
            assertEquals("m-a1", leaf.id)
            assertEquals("1、2、3", leaf.content)
            assertEquals(MessageStatus.COMPLETED, leaf.status)
            assertEquals("m-u1", leaf.parentMessageId)
            assertEquals(1, repo.attachRequests.size)
    }

    @Test
    fun `接入失败不打断浏览且不再重复接入`() = chatTest {
            val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "帮我数数")
            val generating = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.GENERATING, "", parent = "m-u1")
            val repo = FakeConversationRepository()
            repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
            repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
            repo.onStream = { _, _ ->
                throw com.poachedegg.agentmate.data.remote.ApiException(
                    businessCode = 404,
                    message = "消息不存在",
                    httpStatus = 404,
                )
            }

            val vm = newViewModel(repo)
            runCurrent()

            // 页面保持可用：消息仍是服务端落库状态，流式态已结束
            assertFalse(vm.uiState.value.isStreaming)
            assertEquals(
                MessageStatus.GENERATING,
                vm.uiState.value.path.last().status,
            )
            assertEquals(1, repo.attachRequests.size)
    }

    @Test
    fun `没有生成中的消息时不发起接入`() = chatTest {
            val userMsg = testMessage("m-u2", MessageRole.USER, MessageStatus.COMPLETED, "已完成的问题")
            val assistant = testMessage("m-a2", MessageRole.ASSISTANT, MessageStatus.COMPLETED, "答案", parent = "m-u2")
            val repo = FakeConversationRepository()
            repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))
            repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))

            val vm = newViewModel(repo)
            runCurrent()

            assertTrue(repo.attachRequests.isEmpty())
            assertFalse(vm.uiState.value.isStreaming)
    }

    @Test
    fun `切换会话级记忆开关调用修改接口并更新会话`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.updateResult = Result.success(testConversation().copy(memoryEnabled = false))
        val vm = newViewModel(repo)
        runCurrent()

        vm.setMemoryEnabled(false)
        runCurrent()

        assertEquals(listOf(false), repo.updateMemoryEnabledCalls)
        assertFalse(vm.uiState.value.conversation!!.memoryEnabled)
    }

    @Test
    fun `切换会话级记忆开关失败时回滚并提示`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.updateResult = Result.failure(IllegalStateException("修改失败"))
        val vm = newViewModel(repo)
        runCurrent()
        assertTrue(vm.uiState.value.conversation!!.memoryEnabled)

        vm.setMemoryEnabled(false)
        runCurrent()

        // 乐观置为 false 后失败回滚到 true，错误说明交给 Snackbar
        assertTrue(vm.uiState.value.conversation!!.memoryEnabled)
        assertNotNull(vm.uiState.value.actionError)
    }

    @Test
    fun `流式引用草稿不覆盖落库引用_收尾以落库为准`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val generating = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.GENERATING, "", parent = "m-u1")
        // 落库定稿：知识库引用在前、联网在后（服务端已按 chunk_id 去重）
        val persistedCitations = listOf(
            Citation(
                title = "落库文档",
                url = null,
                snippet = "落库片段",
                knowledgeBaseId = "kb-1",
                chunkId = "chunk-1",
                pageNumber = 2,
            ),
            Citation(title = "网页", url = "https://a.example/1", snippet = null),
        )
        val done = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.COMPLETED, "回答", parent = "m-u1")
            .copy(citations = persistedCitations)
        val repo = FakeConversationRepository()
        // 第一次拉历史（进入会话）用 generating 快照；流结束对账用落库版
        repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(done, userMsg), hasMore = false))
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            // 流式草稿与落库不同：若草稿覆盖落库，断言会失败
            onEvent(
                ChatEvent.KnowledgeHit(
                    listOf(
                        Citation(
                            title = "草稿文档",
                            url = null,
                            snippet = "草稿片段",
                            knowledgeBaseId = "kb-draft",
                            chunkId = "chunk-draft",
                            pageNumber = 9,
                        ),
                    ),
                ),
            )
            onEvent(ChatEvent.MessageDelta("回答"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "4")
        }

        val vm = newViewModel(repo)
        runCurrent()

        val leaf = vm.uiState.value.path.last()
        assertEquals("m-a1", leaf.id)
        assertEquals(persistedCitations, leaf.citations)
    }

    // ---- 文档附件（N2）：本地预判、上传、attachment.status 状态应用 ----

    /** 带文档附件的用户消息工厂：文件卡片断言共用 */
    private fun docAttachment(
        fileId: String,
        textStatus: AttachmentTextStatus? = null,
        pageCount: Int? = null,
    ) = MessageAttachment(
        fileId = fileId,
        fileName = "手册.pdf",
        mimeType = "application/pdf",
        sizeBytes = 1000,
        textStatus = textStatus,
        pageCount = pageCount,
    )

    @Test
    fun `发送文档后 attachment_status 先到先暂存_对账落地后补挂`() = chatTest {
        val repo = FakeConversationRepository()
        // 第一次拉历史（进入会话）为空；收尾对账拉到落库用户消息（真实 ID）
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(
            MessagePage(
                listOf(
                    testMessage("m-real", MessageRole.USER, MessageStatus.COMPLETED, "帮我读")
                        .copy(attachments = listOf(docAttachment("f-1"))),
                ),
                hasMore = false,
            ),
        )
        repo.documentUploadResult = Result.success("f-1")
        var sentRequest: ChatStreamRequest? = null
        // attachment.status 携带真实消息 ID，但此刻本地只有乐观临时消息 → 暂存，
        // 等对账把临时消息换成真实 ID 后补挂
        repo.onStream = { request, onEvent ->
            sentRequest = request
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(
                ChatEvent.AttachmentStatus(
                    "m-real",
                    listOf(AttachmentStatusUpdate("f-1", AttachmentTextStatus.READY, pageCount = 3, charCount = 1200)),
                ),
            )
            onEvent(ChatEvent.MessageDelta("回答"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "5")
        }

        val vm = newViewModel(repo)
        runCurrent()
        val localId = vm.onDocumentPicked("手册.pdf", 1000)
        assertNotNull(localId)
        vm.onDocumentBytesReady(localId!!, byteArrayOf(1))
        runCurrent()
        assertEquals(listOf("手册.pdf"), repo.documentUploadCalls.map { it.first })

        vm.setDraft("帮我读")
        vm.send()
        runCurrent()

        // 发送请求带文档的文件 ID
        val send = sentRequest as ChatStreamRequest.Send
        assertEquals(listOf("f-1"), send.attachmentIds)
        // 待发送区已清空，用户消息（真实 ID）的文件卡片带提取状态
        assertTrue(vm.uiState.value.pendingDocuments.isEmpty())
        val userLeaf = vm.uiState.value.path.last { it.role == MessageRole.USER }
        assertEquals("m-real", userLeaf.id)
        assertEquals(AttachmentTextStatus.READY, userLeaf.attachments.single().textStatus)
        assertEquals(3, userLeaf.attachments.single().pageCount)
    }

    @Test
    fun `attachment_status 命中已落地的消息直接生效`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.documentUploadResult = Result.success("f-1")
        val sync = FakeSyncEventSource()
        val vm = newViewModel(repo, sync = sync)
        val localId = vm.onDocumentPicked("手册.pdf", 1000)
        vm.onDocumentBytesReady(localId!!, byteArrayOf(1))
        runCurrent()
        repo.onStream = { _, onEvent ->
            // 用户消息先落库（同步事件换回真实 ID），随后 attachment.status 带真实 ID 到达
            sync.emit(
                SyncEvent.MessageCreated(
                    testMessage("m-real", MessageRole.USER, MessageStatus.COMPLETED, "帮我读")
                        .copy(attachments = listOf(docAttachment("f-1"))),
                ),
            )
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(
                ChatEvent.AttachmentStatus(
                    "m-real",
                    listOf(AttachmentStatusUpdate("f-1", AttachmentTextStatus.READY, pageCount = 2, charCount = 100)),
                ),
            )
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "4")
        }

        vm.setDraft("帮我读")
        vm.send()
        runCurrent()

        val userLeaf = vm.uiState.value.path.last { it.role == MessageRole.USER }
        assertEquals("m-real", userLeaf.id)
        assertEquals(AttachmentTextStatus.READY, userLeaf.attachments.single().textStatus)
        assertEquals(2, userLeaf.attachments.single().pageCount)
    }

    @Test
    fun `收尾以落库消息为准_文件卡片状态来自落库快照`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        // 落库快照已带提取状态（服务端在 attachment.status 之外把状态写回了消息）
        val persisted = testMessage("m-real", MessageRole.USER, MessageStatus.COMPLETED, "帮我读")
            .copy(attachments = listOf(docAttachment("f-1", AttachmentTextStatus.READY, pageCount = 7)))
        repo.pages.addLast(MessagePage(listOf(persisted), hasMore = false))
        repo.documentUploadResult = Result.success("f-1")
        // 全程不发 attachment.status：状态完全来自收尾对账的落库消息
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDelta("回答"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "3")
        }

        val vm = newViewModel(repo)
        runCurrent()
        val localId = vm.onDocumentPicked("手册.pdf", 1000)
        vm.onDocumentBytesReady(localId!!, byteArrayOf(1))
        runCurrent()

        vm.setDraft("帮我读")
        vm.send()
        runCurrent()

        val userLeaf = vm.uiState.value.path.last { it.role == MessageRole.USER }
        assertEquals("m-real", userLeaf.id)
        assertEquals(AttachmentTextStatus.READY, userLeaf.attachments.single().textStatus)
        assertEquals(7, userLeaf.attachments.single().pageCount)
    }

    @Test
    fun `文档预判_超限与类型不符不登记不发请求`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val vm = newViewModel(repo)
        runCurrent()

        // 前 3 个正常登记（等待字节，不发上传）
        repeat(3) { assertNotNull(vm.onDocumentPicked("第${it + 1}个.pdf", 100)) }
        assertEquals(3, vm.uiState.value.pendingDocuments.size)
        // 第 4 个：数量超限（11519 口径）
        assertNull(vm.onDocumentPicked("第4个.pdf", 100))
        assertEquals(ChatUiError.TooManyDocuments, vm.uiState.value.actionError)
        // 超 20 MB（11518 口径）：本地拒绝，不读内容不发请求
        vm.removePendingDocument(vm.uiState.value.pendingDocuments[0].localId)
        assertNull(vm.onDocumentPicked("超大.pdf", MAX_DOCUMENT_BYTES + 1))
        assertEquals(ChatUiError.DocumentTooLarge, vm.uiState.value.actionError)
        // 旧版 Office 扩展名（11517 口径）
        assertNull(vm.onDocumentPicked("老文档.doc", 100))
        assertEquals(ChatUiError.UnsupportedDocument, vm.uiState.value.actionError)

        // 预判只看元数据：全程没有任何上传发生
        assertTrue(repo.documentUploadCalls.isEmpty())
        assertEquals(2, vm.uiState.value.pendingDocuments.size)
    }

    @Test
    fun `文档上传失败可重试`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.documentUploadResult = Result.failure(IllegalStateException("网络错误"))
        val vm = newViewModel(repo)
        runCurrent()

        val localId = vm.onDocumentPicked("手册.pdf", 1000)!!
        vm.onDocumentBytesReady(localId, byteArrayOf(1))
        runCurrent()

        // 失败：chip 置为失败可重试，不移除
        val failed = vm.uiState.value.pendingDocuments.single()
        assertEquals(localId, failed.localId)
        assertTrue(failed.uploadFailed)
        assertNull(failed.fileId)

        // 重试成功：fileId 回填，失败态清除
        repo.documentUploadResult = Result.success("f-1")
        vm.retryDocumentUpload(localId)
        runCurrent()
        val retried = vm.uiState.value.pendingDocuments.single()
        assertEquals("f-1", retried.fileId)
        assertFalse(retried.uploadFailed)
        assertEquals(2, repo.documentUploadCalls.size)
    }

    // ---- 语音输入（G3）----

    @Test
    fun `语音输入松开上传识别并追加进草稿`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val (vm, deps) = newVoiceViewModel(repo)
        val (voiceRepo, _, recorder) = deps
        runCurrent()

        vm.startVoiceInput()
        runCurrent()
        assertEquals(1, recorder.startCalls)
        assertTrue(vm.voiceInput.value.recording)

        // 松开（或点按模式再点一下）：recording 翻 false 触发收尾 → 识别 → 追加
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1, 2, 3), 1_000))
        recorder.requestStop()
        runCurrent()

        assertEquals(1, voiceRepo.transcribeCalls.size)
        assertEquals("识别文字", vm.uiState.value.draft)
        assertFalse(vm.voiceInput.value.recognizing)
        assertFalse(vm.voiceInput.value.recognizeError)
    }

    @Test
    fun `识别失败保留录音可重试且成功后清错`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val voiceRepo = FakeVoiceRepository().apply {
            transcribeResult = Result.failure(ApiException(13200, "识别失败", httpStatus = 422))
        }
        val recorder = FakeVoiceRecorder()
        val vm = newViewModel(repo, voiceRepo = voiceRepo, recorder = recorder)
        runCurrent()

        vm.startVoiceInput()
        runCurrent()
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        recorder.requestStop()
        runCurrent()

        // 失败：行内错误态，录音保留待重试，草稿不动
        assertTrue(vm.voiceInput.value.recognizeError)
        assertEquals("", vm.uiState.value.draft)

        voiceRepo.transcribeResult = Result.success("重试后的文字")
        vm.retryVoiceRecognition()
        runCurrent()

        assertEquals("重试后的文字", vm.uiState.value.draft)
        assertFalse(vm.voiceInput.value.recognizeError)
        assertEquals(2, voiceRepo.transcribeCalls.size)
    }

    @Test
    fun `录音到 120 秒自动请求停止`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val (_, _, recorder) = newVoiceViewModel(repo).second
        runCurrent()

        // 录音进行中才检查时长上限
        recorder.start()
        runCurrent()

        recorder.durationFlow.value = 119_999
        runCurrent()
        assertEquals("未到上限不停止", 0, recorder.stopCalls)

        recorder.durationFlow.value = 120_000
        runCurrent()
        assertEquals("到上限自动收尾", 1, recorder.stopCalls)
    }

    @Test
    fun `识别文字追加进草稿时空格衔接`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val vm = newViewModel(repo)
        runCurrent()

        vm.appendDraft("新文字")
        assertEquals("新文字", vm.uiState.value.draft)
        vm.appendDraft("  更多  ")
        // 已有内容且不以空白结尾时补一个空格，识别文字两端空白剥掉
        assertEquals("新文字 更多", vm.uiState.value.draft)
        vm.appendDraft("")
        assertEquals("空白识别结果不追加", "新文字 更多", vm.uiState.value.draft)
    }

    // ---- 边生成边朗读（N6 前半）----

    @Test
    fun `边生成边朗读只在开关打开时跟随合成`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val repo = FakeConversationRepository()
        // 进页拉一次 + 两轮流结束各对账一次
        repo.pages.addLast(MessagePage(listOf(userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(userMsg), hasMore = false))
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDelta("第一句。"))
            onEvent(ChatEvent.MessageDelta("第二句！"))
            onEvent(ChatEvent.MessageDelta("第三句还没结束"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "5")
        }

        val (vm, deps) = newVoiceViewModel(repo)
        val (voiceRepo, settings, _) = deps
        runCurrent()

        // 开关关闭：正文照常流式，但不送合成
        vm.setDraft("问题")
        vm.send()
        runCurrent()
        assertEquals(0, voiceRepo.synthesizeCalls.size)
        assertEquals("第一句。第二句！第三句还没结束", vm.uiState.value.path.last().content)

        // 打开开关再发一轮：完整句子按序送合成，生成结束后 flush 读完剩余尾巴
        vm.setAutoReadEnabled(true)
        runCurrent()
        assertTrue(settings.autoReadState.value)
        vm.setDraft("再问一次")
        vm.send()
        runCurrent()

        assertEquals(
            listOf("第一句。", "第二句！", "第三句还没结束"),
            voiceRepo.synthesizeCalls,
        )
    }

    @Test
    fun `生成结束后把剩余文字读完`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(userMsg), hasMore = false))
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDelta("第一句。"))
            onEvent(ChatEvent.MessageDelta("剩余的尾巴"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "4")
        }

        val (vm, deps) = newVoiceViewModel(repo)
        val (voiceRepo, _, _) = deps
        vm.setAutoReadEnabled(true)
        runCurrent()

        vm.setDraft("问题")
        vm.send()
        advanceUntilIdle()

        // 未带终止标点的尾巴在流结束后 flush 朗读
        assertEquals(listOf("第一句。", "剩余的尾巴"), voiceRepo.synthesizeCalls)
    }

    @Test
    fun `停止生成同时停止朗读`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(userMsg), hasMore = false))
        // 流挂在半路（等停止），尾巴的句子一直没送到终止标点
        val stopGate = CompletableDeferred<Unit>()
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDelta("第一句。"))
            onEvent(ChatEvent.MessageDelta("第二句还在生成"))
            stopGate.await()
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.CANCELLED))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "3")
        }

        val (vm, deps) = newVoiceViewModel(repo)
        val (voiceRepo, _, _) = deps
        vm.setAutoReadEnabled(true)
        runCurrent()

        vm.setDraft("问题")
        vm.send()
        runCurrent()
        assertEquals(listOf("第一句。"), voiceRepo.synthesizeCalls)
        assertTrue(vm.speech.value.active)

        vm.stop()
        runCurrent()

        // 点停止生成：朗读立即终止，剩余尾巴不读；流随后以 cancelled 收尾
        assertFalse(vm.speech.value.active)
        stopGate.complete(Unit)
        runCurrent()
        assertFalse(vm.uiState.value.isStreaming)
        assertEquals("停止后不再追加朗读", listOf("第一句。"), voiceRepo.synthesizeCalls)
    }

    // ---- 语音通话（G5/N6 通话部分）：真实 ViewModel 接线下的轮替 ----

    /**
     * 说完一句的喂样口径：480ms 出声 + 800ms 静音（与真实录音器同粒度）。
     * 开麦暖机跳过前 100ms，出声计数 400ms 恰好过「太短」线
     */
    private fun FakeVoiceRecorder.speakThenPause() {
        repeat(12) { levelFlow.value = 0.5f; durationFlow.value += 40 }
        repeat(20) { levelFlow.value = 0f; durationFlow.value += 40 }
    }

    @Test
    fun `通话发言走既有发送管线并强制跟随朗读`() = chatTest {
        val repo = FakeConversationRepository()
        // 进页拉一次 + 流结束对账一次
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        var sendRequest: ChatStreamRequest.Send? = null
        repo.onStream = { request, onEvent ->
            sendRequest = request as ChatStreamRequest.Send
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDelta("第一句。"))
            onEvent(ChatEvent.MessageDelta("第二句！"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "4")
        }

        val (vm, deps) = newVoiceViewModel(repo)
        val (voiceRepo, settings, _) = deps
        // 合成挂起：让播报保持进行中，便于断言播报态
        voiceRepo.synthGate = CompletableDeferred()
        runCurrent()
        assertTrue("开关默认关", voiceRepo.synthesizeCalls.isEmpty())

        val callRecorder = FakeVoiceRecorder()
        callRecorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        vm.startCall(callRecorder)
        runCurrent()
        val session = vm.callSession.value!!
        try {
            assertEquals(CallPhase.LISTENING, session.state.value.phase)
            assertFalse("设置未被持久改动", settings.autoReadState.value)

            callRecorder.speakThenPause()

            // 识别文字走与打字完全相同的 send() 管线；强制跟随朗读生效
            // （首句合成已发起并挂起，第二句已入队等待，播报保持进行中）
            assertEquals("识别文字", sendRequest?.content)
            assertEquals(CallPhase.SPEAKING, session.state.value.phase)
            assertEquals("第一句。第二句！", session.state.value.assistantText)
            assertEquals(listOf("第一句。"), voiceRepo.synthesizeCalls)
            assertFalse("通话结束后设置仍是关", settings.autoReadState.value)

            // 朗读落定 → 播报收尾 → 回聆听并重开录音
            voiceRepo.synthGate?.complete(Unit)
            runCurrent()
            assertEquals(listOf("第一句。", "第二句！"), voiceRepo.synthesizeCalls)
            assertEquals(CallPhase.LISTENING, session.state.value.phase)
            assertEquals(2, callRecorder.startCalls)
        } finally {
            // 断言失败也必须结束通话：否则计时协程遗留在共享调度器上，
            // runTest 收尾推进虚拟时间时无限空转
            session.end()
        }

        // 结束通话：释放通话录音器；摘除引用后覆盖层关闭
        assertEquals(1, callRecorder.releaseCalls)
        vm.dismissCall()
        assertNull(vm.callSession.value)
    }

    @Test
    fun `通话播报中打断停止生成并回聆听`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val stopGate = CompletableDeferred<Unit>()
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDelta("第一句。"))
            onEvent(ChatEvent.MessageDelta("第二句还在生成"))
            stopGate.await()
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.CANCELLED))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "3")
        }

        val (vm, deps) = newVoiceViewModel(repo)
        val (voiceRepo, _, _) = deps
        voiceRepo.synthGate = CompletableDeferred()
        runCurrent()

        val callRecorder = FakeVoiceRecorder()
        callRecorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        vm.startCall(callRecorder)
        runCurrent()
        val session = vm.callSession.value!!
        try {
            callRecorder.speakThenPause()
            assertEquals(CallPhase.SPEAKING, session.state.value.phase)

            // 点击屏幕打断：朗读立即终止、回到聆听；停止生成随流收尾落定
            session.interrupt()
            assertFalse(vm.speech.value.active)
            assertEquals(CallPhase.LISTENING, session.state.value.phase)
            stopGate.complete(Unit)
            runCurrent()
            assertEquals("打断后回聆听不被收尾信号扰动", CallPhase.LISTENING, session.state.value.phase)
            assertEquals("打断不重发上一句", 1, voiceRepo.transcribeCalls.size)
        } finally {
            session.end()
        }
        assertEquals(1, callRecorder.releaseCalls)
    }

    @Test
    fun `通话发言等上一轮流收尾后补发不再被判忙`() = chatTest {
        val repo = FakeConversationRepository()
        // 进页拉一次 + 两轮流各对账一次（末页被消费后仍要能复用最后一页）
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val sendRequests = mutableListOf<ChatStreamRequest.Send>()
        val firstRoundGate = CompletableDeferred<Unit>()
        repo.onStream = { request, onEvent ->
            request as ChatStreamRequest.Send
            sendRequests += request
            if (sendRequests.size == 1) {
                onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
                onEvent(ChatEvent.MessageDelta("上一轮还在生成"))
                firstRoundGate.await()
                onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            } else {
                onEvent(ChatEvent.MessageStart("m-a2", "test-model"))
                onEvent(ChatEvent.MessageDelta("新回答。"))
                onEvent(ChatEvent.MessageDone("m-a2", FinishReason.STOP))
            }
            ChatStreamOutcome(reachedEnd = true, lastEventId = "9")
        }

        val (vm, deps) = newVoiceViewModel(repo)
        val (voiceRepo, _, _) = deps
        voiceRepo.synthGate = CompletableDeferred()
        runCurrent()

        // 打字先发起第一轮流：流式进行中
        vm.setDraft("打字问题")
        vm.send()
        runCurrent()
        assertTrue(vm.uiState.value.isStreaming)

        // 进入通话并在上一轮流未收尾时说话：识别文字被挂起（忙）
        val callRecorder = FakeVoiceRecorder()
        callRecorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        vm.startCall(callRecorder)
        runCurrent()
        val session = vm.callSession.value!!
        try {
            callRecorder.speakThenPause()
            assertEquals("还在等第一轮流：只发过一条", 1, sendRequests.size)
            assertEquals(CallPhase.THINKING, session.state.value.phase)

            // 上一轮流收尾：挂起的通话发言必须补发成功（修复前收尾先发信号后清
            // isStreaming，补发再次撞忙判定，通话永远卡在「思考中」）
            firstRoundGate.complete(Unit)
            runCurrent()
            assertEquals(2, sendRequests.size)
            assertEquals("识别文字", sendRequests[1].content)
            assertEquals("识别文字", session.state.value.userText)

            // 第二轮流由通话拥有：播报落定后回到聆听
            voiceRepo.synthGate?.complete(Unit)
            runCurrent()
            assertEquals(CallPhase.LISTENING, session.state.value.phase)
        } finally {
            session.end()
        }
    }

    @Test
    fun `通话发言不碰草稿_待发附件与编辑态`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "旧消息")
        val assistant = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.COMPLETED, "旧回答", parent = "m-u1")
        val repo = FakeConversationRepository()
        // 进页拉一次 + 流结束对账一次（末页复用需要还有剩余页）
        repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))
        repo.documentUploadResult = Result.success("f-1")
        var sendRequest: ChatStreamRequest.Send? = null
        repo.onStream = { request, onEvent ->
            sendRequest = request as ChatStreamRequest.Send
            onEvent(ChatEvent.MessageStart("m-a2", "test-model"))
            onEvent(ChatEvent.MessageDelta("新回答。"))
            onEvent(ChatEvent.MessageDone("m-a2", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "9")
        }

        val vm = newViewModel(repo)
        runCurrent()

        // 用户的三个「现场」：编辑态、待发附件（已拿到 fileId）、输入中的草稿。
        // 注意 startEdit 会按设计清空待发附件，所以先入编辑态再选附件
        vm.startEdit("m-u1")
        val docId = vm.onDocumentPicked("手册.pdf", 1_000)
        vm.onDocumentBytesReady(docId!!, byteArrayOf(1))
        runCurrent()
        vm.setDraft("我打了一半的话")

        val callRecorder = FakeVoiceRecorder()
        callRecorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        vm.startCall(callRecorder)
        runCurrent()
        val session = vm.callSession.value!!
        try {
            callRecorder.speakThenPause()
            runCurrent()

            // 发的是识别文字、不带附件、不是编辑重发（通话走专用入口）
            assertEquals("识别文字", sendRequest?.content)
            assertNull(sendRequest?.attachmentIds)
            assertNull(sendRequest?.editOf)
            // 三样现场原样保留（修复前通话借道输入框草稿，三样全被冲掉）
            assertEquals("我打了一半的话", vm.uiState.value.draft)
            assertEquals(1, vm.uiState.value.pendingDocuments.size)
            assertEquals("m-u1", vm.uiState.value.editingMessageId)
        } finally {
            session.end()
        }
    }

    @Test
    fun `通话发送失败回滚不写回草稿且可重试上一句`() = chatTest {
        val repo = FakeConversationRepository()
        // 进页拉一次 + 失败收尾与重试收尾各对账一次
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val sendRequests = mutableListOf<ChatStreamRequest.Send>()
        repo.onStream = { request, onEvent ->
            request as ChatStreamRequest.Send
            sendRequests += request
            if (sendRequests.size == 1) {
                throw com.poachedegg.agentmate.data.remote.ApiException(
                    businessCode = 409,
                    message = "会话正忙",
                    httpStatus = 409,
                )
            }
            onEvent(ChatEvent.MessageStart("m-a2", "test-model"))
            onEvent(ChatEvent.MessageDelta("回答。"))
            onEvent(ChatEvent.MessageDone("m-a2", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "9")
        }

        val (vm, deps) = newVoiceViewModel(repo)
        val (_, _, _) = deps
        runCurrent()
        vm.setDraft("我打了一半的话")

        val callRecorder = FakeVoiceRecorder()
        callRecorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        vm.startCall(callRecorder)
        runCurrent()
        val session = vm.callSession.value!!
        try {
            callRecorder.speakThenPause()
            runCurrent()

            // 发送失败：乐观消息回滚，但识别文字交还给通话的「重试上一句」，
            // 不写回输入框（草稿保持用户正在输入的内容）
            assertEquals("我打了一半的话", vm.uiState.value.draft)
            assertEquals(CallError.SEND, session.state.value.error)
            assertTrue(session.state.value.canRetry)

            session.retryLastRound()
            runCurrent()
            assertEquals(2, sendRequests.size)
            assertEquals("识别文字", sendRequests[1].content)
            assertEquals("重试成功后草稿仍不被碰", "我打了一半的话", vm.uiState.value.draft)
        } finally {
            session.end()
        }
    }

    @Test
    fun `通话播报被音频焦点暂停视为打断回聆听`() = chatTest {
        val repo = FakeConversationRepository()
        // 进页拉一次 + 流结束对账一次
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val stopGate = CompletableDeferred<Unit>()
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDelta("第一句。"))
            onEvent(ChatEvent.MessageDelta("第二句还在生成"))
            stopGate.await()
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.CANCELLED))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "3")
        }

        val voiceRepo = FakeVoiceRepository().apply { synthGate = CompletableDeferred() }
        val focus = FakeFocusController()
        val vm = newViewModel(repo, voiceRepo = voiceRepo, focus = focus)
        runCurrent()

        val callRecorder = FakeVoiceRecorder()
        callRecorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        vm.startCall(callRecorder)
        runCurrent()
        val session = vm.callSession.value!!
        try {
            callRecorder.speakThenPause()
            assertEquals(CallPhase.SPEAKING, session.state.value.phase)

            // 来电抢音频焦点：播放器暂停。通话没有「继续播报」的入口，
            // 按打断处理回聆听，不卡在「正在播报」
            focus.loseFocus()
            runCurrent()
            assertEquals(CallPhase.LISTENING, session.state.value.phase)
            assertFalse(vm.speech.value.active)

            stopGate.complete(Unit)
            runCurrent()
            assertEquals("打断后回聆听不被收尾信号扰动", CallPhase.LISTENING, session.state.value.phase)
        } finally {
            session.end()
        }
    }

    @Test
    fun `通话聆听中开始的流不触发跟随朗读`() = chatTest {
        val repo = FakeConversationRepository()
        // 进页拉一次 + 流结束对账一次
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDelta("不属于通话的回答。"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "3")
        }

        val (vm, deps) = newVoiceViewModel(repo)
        val (voiceRepo, _, _) = deps
        runCurrent()

        val callRecorder = FakeVoiceRecorder()
        vm.startCall(callRecorder)
        runCurrent()
        val session = vm.callSession.value!!
        try {
            // 通话还在聆听（没有本轮播报）时来了一条流（他端发起/旧流重开）：
            // 不属于本轮，不得触发朗读（修复前只要在通话中就跟随）
            vm.setDraft("打字")
            vm.send()
            runCurrent()
            assertTrue("非本轮流不朗读", voiceRepo.synthesizeCalls.isEmpty())
        } finally {
            session.end()
        }
    }

    @Test
    fun `进入通话停止进行中的消息朗读`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val assistant = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.COMPLETED, "旧回答第一句。", parent = "m-u1")
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))
        val voiceRepo = FakeVoiceRepository().apply { synthGate = CompletableDeferred() }
        val vm = newViewModel(repo, voiceRepo = voiceRepo)
        runCurrent()

        vm.toggleSpeech("m-a1")
        runCurrent()
        assertTrue(vm.speech.value.active)

        val callRecorder = FakeVoiceRecorder()
        vm.startCall(callRecorder)
        assertFalse("进入通话先停掉消息朗读", vm.speech.value.active)
        vm.callSession.value?.end()
    }

    @Test
    fun `通话灵敏度切换立即生效并持久化`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val callSettings = FakeCallSettings()
        val vm = newViewModel(repo, callSettings = callSettings)
        runCurrent()
        assertEquals(MicSensitivity.MEDIUM, vm.callSensitivity.value)

        vm.startCall(FakeVoiceRecorder())
        runCurrent()
        val session = vm.callSession.value!!
        try {
            vm.setCallSensitivity(MicSensitivity.LOW)
            runCurrent()
            assertEquals("偏好已落盘", MicSensitivity.LOW, callSettings.sensitivityState.value)
            assertEquals("界面状态同步", MicSensitivity.LOW, vm.callSensitivity.value)
        } finally {
            session.end()
        }
    }

    @Test
    fun `重新生成时停止正在进行的朗读`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val assistant = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.COMPLETED, "旧回答第一句。", parent = "m-u1")
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))

        // 合成挂起让朗读保持在进行中
        val voiceRepo = FakeVoiceRepository().apply { synthGate = CompletableDeferred() }
        val vm = newViewModel(repo, voiceRepo = voiceRepo)
        runCurrent()

        vm.toggleSpeech("m-a1")
        runCurrent()
        assertTrue(vm.speech.value.active)
        assertEquals(listOf("旧回答第一句。"), voiceRepo.synthesizeCalls)

        vm.regenerate("m-a1")
        runCurrent()

        // 重新生成同一条消息：朗读立即停止
        assertFalse(vm.speech.value.active)
        voiceRepo.synthGate?.complete(Unit)
    }

    @Test
    fun `消息级朗读按句送合成且代码块跳过`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val assistant = testMessage(
            "m-a1",
            MessageRole.ASSISTANT,
            MessageStatus.COMPLETED,
            "第一句。\n```kotlin\nval x = 1\n```\n第二句！",
            parent = "m-u1",
        )
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))

        val voiceRepo = FakeVoiceRepository()
        val vm = newViewModel(repo, voiceRepo = voiceRepo)
        runCurrent()

        // 朗读：代码块跳过，两句送合成
        vm.toggleSpeech("m-a1")
        runCurrent()
        assertEquals(listOf("第一句。", "第二句！"), voiceRepo.synthesizeCalls)
    }

    @Test
    fun `朗读进行中再次点击同一消息停止`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val assistant = testMessage(
            "m-a1",
            MessageRole.ASSISTANT,
            MessageStatus.COMPLETED,
            "第一句。第二句！",
            parent = "m-u1",
        )
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(assistant, userMsg), hasMore = false))

        val voiceRepo = FakeVoiceRepository().apply { synthGate = CompletableDeferred() }
        val vm = newViewModel(repo, voiceRepo = voiceRepo)
        runCurrent()

        vm.toggleSpeech("m-a1")
        runCurrent()
        assertTrue(vm.speech.value.active)
        assertEquals(listOf("第一句。"), voiceRepo.synthesizeCalls)

        // 再点同一消息的朗读 = 停止：当前句取消、未读句丢弃
        vm.toggleSpeech("m-a1")
        runCurrent()
        assertFalse(vm.speech.value.active)
        voiceRepo.synthGate?.complete(Unit)
        runCurrent()
        assertEquals("停止后第二句不再送合成", listOf("第一句。"), voiceRepo.synthesizeCalls)
    }

    /** 与 ChatViewModel.appendDraft 同口径的纯拼接（供文案衔接用例断言） */
    private fun joinDraft(current: String, text: String): String = when {
        current.isEmpty() -> text.trim()
        current.endsWith("\n") || current.endsWith(" ") -> current + text.trim()
        else -> "$current ${text.trim()}"
    }

    // ---- 敏感操作确认卡（F6 / confirm.required）----

    /** 当前展示路径上助手消息里 callId 对应的确认态（没有登记时为 null） */
    private fun ChatViewModel.confirmOf(callId: String): com.poachedegg.agentmate.model.ToolCallConfirmState? =
        uiState.value.path.last().toolCalls.firstOrNull { it.callId == callId }?.confirm

    /** 发送一轮被确认卡挂住的流：MessageStart + ConfirmRequired 后停在返回的 gate */
    private fun holdOnConfirm(repo: FakeConversationRepository, callId: String = "c-1"): CompletableDeferred<Unit> {
        val gate = CompletableDeferred<Unit>()
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.ConfirmRequired(callId, "delete_todo", "{\"id\":\"42\"}"))
            gate.await()
            onEvent(ChatEvent.ToolResult(callId, true, "已执行"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "4")
        }
        return gate
    }

    /** 进入会话并发出一条正等确认的消息（流停在 gate 上） */
    private fun TestScope.sendAwaitingConfirm(repo: FakeConversationRepository): ChatViewModel {
        val vm = newViewModel(repo)
        runCurrent()
        vm.setDraft("帮我删掉待办")
        vm.send()
        runCurrent()
        return vm
    }

    @Test
    fun `confirm_required 登记可答卡_允许后调接口并显示已允许`() = chatTest {
        val repo = FakeConversationRepository()
        // 进页拉一次 + 流收尾对账一次
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val streamGate = holdOnConfirm(repo)
        val vm = sendAwaitingConfirm(repo)

        // 卡片待确认可答（倒计时起点为到达时刻）
        val confirm = vm.confirmOf("c-1")!!
        assertEquals(ToolCallConfirmStatus.PENDING, confirm.status)
        assertFalse(confirm.readonly)

        vm.answerConfirm("c-1", approve = true)
        runCurrent()
        assertEquals("回答恰好调一次接口", listOf("c-1" to true), repo.confirmCalls)
        val answered = vm.confirmOf("c-1")!!
        assertEquals(ToolCallConfirmStatus.ANSWERED, answered.status)
        assertEquals(true, answered.approved)
        assertNull(answered.error)

        // 随后 tool.result 到达：确认态清除，卡片收起成普通过程行
        streamGate.complete(Unit)
        runCurrent()
        assertNull(vm.confirmOf("c-1"))
    }

    @Test
    fun `提交在途时再点被忽略_防连点`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val streamGate = holdOnConfirm(repo)
        val vm = sendAwaitingConfirm(repo)

        // 仓库挂住回答请求：提交停在在途
        repo.confirmGate = CompletableDeferred()
        vm.answerConfirm("c-1", approve = true)
        runCurrent()
        assertTrue(vm.confirmOf("c-1")!!.submitting)

        // 在途时再点（无论允许还是拒绝）都被忽略
        vm.answerConfirm("c-1", approve = false)
        assertEquals(1, repo.confirmCalls.size)

        repo.confirmGate?.complete(Unit)
        runCurrent()
        assertEquals(ToolCallConfirmStatus.ANSWERED, vm.confirmOf("c-1")?.status)
        assertEquals(true, vm.confirmOf("c-1")?.approved)
        assertEquals(1, repo.confirmCalls.size)
        streamGate.complete(Unit)
        runCurrent()
    }

    @Test
    fun `拒绝后调接口并显示已拒绝`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val streamGate = holdOnConfirm(repo)
        val vm = sendAwaitingConfirm(repo)

        vm.answerConfirm("c-1", approve = false)
        runCurrent()

        assertEquals(listOf("c-1" to false), repo.confirmCalls)
        val confirm = vm.confirmOf("c-1")!!
        assertEquals(ToolCallConfirmStatus.ANSWERED, confirm.status)
        assertEquals(false, confirm.approved)
        streamGate.complete(Unit)
        runCurrent()
    }

    @Test
    fun `409 或 404 后按已失效展示且不可再答`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val gate = CompletableDeferred<Unit>()
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.ConfirmRequired("c-1", "delete_todo", "{}"))
            onEvent(ChatEvent.ConfirmRequired("c-2", "delete_todo", "{}"))
            gate.await()
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "3")
        }
        val vm = newViewModel(repo)
        runCurrent()
        vm.setDraft("帮我删掉待办")
        vm.send()
        runCurrent()

        // c-1 回 409（已回答过）、c-2 回 404（已超时）：统一按已失效收起按钮
        repo.confirmResult = Result.failure(ApiException(11520, "该确认已回答过，不能重复回答", httpStatus = 409))
        vm.answerConfirm("c-1", approve = true)
        repo.confirmResult = Result.failure(ApiException(11521, "该确认已失效", httpStatus = 404))
        vm.answerConfirm("c-2", approve = true)
        runCurrent()

        assertEquals(ToolCallConfirmStatus.INVALID, vm.confirmOf("c-1")?.status)
        assertEquals(ToolCallConfirmStatus.INVALID, vm.confirmOf("c-2")?.status)
        // 失效后重复点击不再发请求
        vm.answerConfirm("c-1", approve = true)
        vm.answerConfirm("c-2", approve = true)
        assertEquals(2, repo.confirmCalls.size)
        gate.complete(Unit)
        runCurrent()
    }

    @Test
    fun `其它错误写后端说明且保留可重试_成功后状态正确`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val streamGate = holdOnConfirm(repo)
        val vm = sendAwaitingConfirm(repo)

        // 非 409/404 的业务失败：保持待确认可答，错误说明回写确认态
        repo.confirmResult = Result.failure(ApiException(500, "服务暂时不可用，请稍后再试", httpStatus = 500))
        vm.answerConfirm("c-1", approve = true)
        runCurrent()
        val failed = vm.confirmOf("c-1")!!
        assertEquals(ToolCallConfirmStatus.PENDING, failed.status)
        assertEquals("服务暂时不可用，请稍后再试", failed.error)
        assertFalse(failed.submitting)

        // 重试成功：状态落为已允许，错误说明清空
        repo.confirmResult = Result.success(Unit)
        vm.answerConfirm("c-1", approve = true)
        runCurrent()
        val retried = vm.confirmOf("c-1")!!
        assertEquals(ToolCallConfirmStatus.ANSWERED, retried.status)
        assertEquals(true, retried.approved)
        assertNull(retried.error)
        assertEquals(2, repo.confirmCalls.size)
        streamGate.complete(Unit)
        runCurrent()
    }

    @Test
    fun `停止生成后在途确认置为已停止`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        // 停止后的流以 cancelled 的 message.done 收尾（被拒的确认不再有 tool.result）
        val gate = CompletableDeferred<Unit>()
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.ConfirmRequired("c-1", "delete_todo", "{}"))
            gate.await()
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.CANCELLED))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "3")
        }
        val vm = sendAwaitingConfirm(repo)
        assertEquals(ToolCallConfirmStatus.PENDING, vm.confirmOf("c-1")?.status)

        vm.stop()
        runCurrent()

        // 停止即收起按钮：服务端语义是在途确认一律按拒绝
        val stopped = vm.confirmOf("c-1")!!
        assertEquals(ToolCallConfirmStatus.STOPPED, stopped.status)
        // 停止后点击不再发请求
        vm.answerConfirm("c-1", approve = true)
        assertEquals(0, repo.confirmCalls.size)
        gate.complete(Unit)
        runCurrent()
        assertEquals("流收尾不翻掉已停止的卡", ToolCallConfirmStatus.STOPPED, vm.confirmOf("c-1")?.status)
    }

    @Test
    fun `流异常收尾在途确认置为已停止不留可答的卡`() = chatTest {
        val repo = FakeConversationRepository()
        // 只有进页一次拉历史（异常收尾不对账）
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        // 确认事件派发落地后再抛业务异常：模拟「确认已在途时流断了」
        val drained = CompletableDeferred<Unit>()
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.ConfirmRequired("c-1", "delete_todo", "{}"))
            drained.await()
            throw ApiException(500, "模型服务错误", httpStatus = 500)
        }
        val vm = newViewModel(repo)
        runCurrent()
        vm.setDraft("帮我删掉待办")
        vm.send()
        runCurrent()
        assertEquals(ToolCallConfirmStatus.PENDING, vm.confirmOf("c-1")?.status)

        drained.complete(Unit)
        runCurrent()

        assertEquals(ToolCallConfirmStatus.STOPPED, vm.confirmOf("c-1")?.status)
        vm.answerConfirm("c-1", approve = true)
        assertEquals(0, repo.confirmCalls.size)
    }

    @Test
    fun `续传耗尽的异常收尾同样置为已停止`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        var attempts = 0
        repo.onStream = { _, onEvent ->
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.ConfirmRequired("c-1", "delete_todo", "{}"))
            attempts++
            throw java.io.IOException("connection reset")
        }
        val vm = newViewModel(repo)
        runCurrent()
        vm.setDraft("帮我删掉待办")
        vm.send()
        // 断线重试要真等退避（attempts 秒），推进虚拟时间直到流放弃
        advanceUntilIdle()

        assertEquals("重试 3 次后放弃，共尝试 4 次", 4, attempts)
        assertEquals(ToolCallConfirmStatus.STOPPED, vm.confirmOf("c-1")?.status)
    }

    @Test
    fun `只读接入的确认卡没有回答入口`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "帮我删掉待办")
        val generating = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.GENERATING, "", parent = "m-u1")
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
        val gate = CompletableDeferred<Unit>()
        repo.onStream = { request, onEvent ->
            check(request is ChatStreamRequest.Attach && request.messageId == "m-a1")
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.ConfirmRequired("c-1", "delete_todo", "{}"))
            gate.await()
            onEvent(ChatEvent.ToolResult("c-1", true, "已执行"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "4")
        }
        val vm = newViewModel(repo)
        runCurrent()

        // 旁观接入：确认登记为只读，回答被忽略、不发请求
        val confirm = vm.confirmOf("c-1")!!
        assertTrue(confirm.readonly)
        assertEquals(ToolCallConfirmStatus.PENDING, confirm.status)
        vm.answerConfirm("c-1", approve = true)
        runCurrent()
        assertEquals(0, repo.confirmCalls.size)

        gate.complete(Unit)
        runCurrent()
    }

    @Test
    fun `历史消息的 tool_calls 不出确认卡`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "帮我删掉待办")
        val done = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.COMPLETED, "已删除", parent = "m-u1")
            .copy(
                toolCalls = listOf(
                    com.poachedegg.agentmate.model.ToolCallRecord(
                        callId = "c-1",
                        toolName = "delete_todo",
                        argumentsJson = "{\"id\":\"42\"}",
                        success = true,
                        resultSummary = "已执行",
                    ),
                ),
            )
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(done, userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(done, userMsg), hasMore = false))

        val vm = newViewModel(repo)
        runCurrent()

        // 落库的 tool_calls 没有确认态：历史消息不出卡
        assertNull(vm.uiState.value.path.last().toolCalls.single().confirm)
    }

/** 顶层小工厂：供测试类与嵌套桩共用（嵌套类访问不到外部类成员） */
    // ---- 离线缓存：离线只读态、重连恢复、业务错误不触发离线 ----

    /** 可脚本化的离线感知仓库：按用例控制每个方法的返回 */
    private class ScriptedOfflineRepository : com.poachedegg.agentmate.data.repository.OfflineConversationRepository {
        var conversation: com.poachedegg.agentmate.data.repository.ConversationData<Conversation> =
            com.poachedegg.agentmate.data.repository.ConversationData.Online(testConversation())
        var messages: com.poachedegg.agentmate.data.repository.ConversationData<MessagePage> =
            com.poachedegg.agentmate.data.repository.ConversationData.Online(MessagePage(emptyList(), hasMore = false))
        val messagesCalls = mutableListOf<String>()

        /** 纯缓存读取的脚本（OfflineMode 快速路径用） */
        var cachedConversation: Conversation? = null
        var cachedMessages: MessagePage? = null

        override suspend fun getConversationData(
            conversationId: String,
        ): com.poachedegg.agentmate.data.repository.ConversationData<Conversation> = conversation

        override suspend fun getMainConversationData(): com.poachedegg.agentmate.data.repository.ConversationData<Conversation> =
            conversation

        override suspend fun listConversationsData(
            page: Int,
            pageSize: Int,
            search: String?,
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
        ): com.poachedegg.agentmate.data.repository.ConversationData<ConversationPage> =
            com.poachedegg.agentmate.data.repository.ConversationData.Online(ConversationPage(emptyList(), 0, false))

        override suspend fun listMessagesData(
            conversationId: String,
            beforeId: String?,
            limit: Int,
        ): com.poachedegg.agentmate.data.repository.ConversationData<MessagePage> {
            messagesCalls += conversationId
            return messages
        }

        override suspend fun readCachedConversation(conversationId: String): Conversation? = cachedConversation

        override suspend fun readCachedEntryConversation(): Conversation? =
            cachedConversation?.takeIf { it.isMain } ?: cachedConversation

        override suspend fun readCachedConversations(
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
            search: String?,
        ): ConversationPage? = null

        override suspend fun readCachedMessages(conversationId: String): MessagePage? = cachedMessages
    }

    /** 离线模式假实现：测试直接翻转 active（networkLost 跟随：active 但有网即恢复态） */
    private class FakeOfflineMode(initial: Boolean, initialNetworkLost: Boolean = initial) :
        com.poachedegg.agentmate.data.network.OfflineMode {
        val flow = MutableStateFlow(initial)
        val networkLostFlow = MutableStateFlow(initialNetworkLost)
        override val active: StateFlow<Boolean> = flow
        override val networkLost: StateFlow<Boolean> = networkLostFlow
        override suspend fun enterRecoveryIfCacheUsable(): Boolean = flow.value
        override fun exitRecovery() {
            flow.value = false
        }
        override fun markServerUnreachable() {
            flow.value = true
        }
    }

    @Test
    fun `离线时显示缓存消息并进入只读态`() = chatTest {
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.cachedMessages = MessagePage(
            listOf(testMessage("m-1", MessageRole.USER, MessageStatus.COMPLETED, "缓存的消息")),
            hasMore = false,
        )
        val offlineMode = FakeOfflineMode(initial = true)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()

        assertTrue(vm.uiState.value.isOffline)
        assertNull(vm.uiState.value.pageError)
        // 缓存消息在展示路径上
        assertEquals(listOf("m-1"), vm.uiState.value.path.map { it.id })
    }

    @Test
    fun `离线空态仍进入离线态（输入禁用）`() = chatTest {
        // P2-b 的回归用例：缓存里没有该会话的消息（离线空态），同样要禁用输入
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.cachedConversation = testConversation()
        val offlineMode = FakeOfflineMode(initial = true)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()

        assertNotNull(vm.uiState.value.pageError)
        assertTrue(vm.uiState.value.isOffline)

        // 空态下输入同样被拦截
        vm.setDraft("offlinetest3")
        vm.send()
        assertEquals("offlinetest3", vm.uiState.value.draft)
    }

    @Test
    fun `离线空态恢复在线后自动刷新`() = chatTest {
        // P2-c 的回归用例：从离线空态恢复在线，不需要手点「重试」就重新加载
        val offlineRepo = ScriptedOfflineRepository()
        val offlineMode = FakeOfflineMode(initial = true)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()
        assertTrue(vm.uiState.value.isOffline)
        assertNotNull(vm.uiState.value.pageError)
        val callsBefore = offlineRepo.messagesCalls.size

        // 网络恢复（OfflineMode 翻转）：自动刷新并清掉提示
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Online(
            MessagePage(
                listOf(testMessage("m-1", MessageRole.USER, MessageStatus.COMPLETED, "联网后拉到的消息")),
                hasMore = false,
            ),
        )
        // 与生产时序一致：网络先恢复（networkLost 翻 false），恢复态随后解除
        // （active 翻 false 触发本页刷新，此时必须走在线路径而非缓存快速路径）
        offlineMode.networkLostFlow.value = false
        offlineMode.flow.value = false
        runCurrent()

        assertFalse(vm.uiState.value.isOffline)
        assertNull(vm.uiState.value.pageError)
        assertTrue(offlineRepo.messagesCalls.size > callsBefore)
        assertEquals(listOf("m-1"), vm.uiState.value.path.map { it.id })
    }

    @Test
    fun `重新联网后清掉离线态并重新拉取`() = chatTest {
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.cachedMessages = MessagePage(
            listOf(testMessage("m-1", MessageRole.USER, MessageStatus.COMPLETED, "缓存")),
            hasMore = false,
        )
        val offlineMode = FakeOfflineMode(initial = true)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()
        assertTrue(vm.uiState.value.isOffline)
        val callsBefore = offlineRepo.messagesCalls.size

        // 从不在线变为在线：清提示、重新拉取（Offline 换成 Online）
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Online(
            MessagePage(
                listOf(
                    testMessage("m-1", MessageRole.USER, MessageStatus.COMPLETED, "缓存"),
                    testMessage("m-2", MessageRole.ASSISTANT, MessageStatus.COMPLETED, "新回复", parent = "m-1"),
                ),
                hasMore = false,
            ),
        )
        // 与生产时序一致：网络先恢复（networkLost 翻 false），恢复态随后解除
        // （active 翻 false 触发本页刷新，此时必须走在线路径而非缓存快速路径）
        offlineMode.networkLostFlow.value = false
        println("DEBUG A offline=${vm.uiState.value.isOffline} netLost=${offlineMode.networkLostFlow.value} calls=${offlineRepo.messagesCalls.size}")
        offlineMode.flow.value = false
        println("DEBUG B offline=${vm.uiState.value.isOffline} calls=${offlineRepo.messagesCalls.size} active=${offlineMode.active.value}")
        runCurrent()
        println("DEBUG C offline=${vm.uiState.value.isOffline} calls=${offlineRepo.messagesCalls.size} err=${vm.uiState.value.pageError}")

        assertFalse(vm.uiState.value.isOffline)
        // 重新拉取确实发生了：消息数据源被再次请求且换成了在线结果
        assertTrue(offlineRepo.messagesCalls.size > callsBefore)
    }

    @Test
    fun `业务错误不触发离线态`() = chatTest {
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Failure(
            ApiException(401, "登录已过期", httpStatus = 401),
        )
        val offlineMode = FakeOfflineMode(initial = false)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()

        assertFalse(vm.uiState.value.isOffline)
        assertNotNull(vm.uiState.value.pageError)
    }

    @Test
    fun `限流退缓存展示缓存内容并自动重试成功恢复`() = chatTest {
        // P2 症状的回归用例：冷启动 /messages 撞上 429 时不再整页报错卡死，
        // 而是显示缓存内容 + 繁忙提示条，并在页面可见期间自动退避重试
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.cachedMessages = MessagePage(
            listOf(testMessage("m-cache", MessageRole.USER, MessageStatus.COMPLETED, "限流前的缓存消息")),
            hasMore = false,
        )
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Offline(
            offlineRepo.cachedMessages,
            serverBusy = true,
        )
        val offlineMode = FakeOfflineMode(initial = false)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()

        // 限流不整页报错：缓存内容照常渲染，标记繁忙态等自动重试
        assertNull(vm.uiState.value.pageError)
        assertTrue(vm.uiState.value.isOffline)
        assertTrue(vm.uiState.value.serverBusy)
        assertEquals(listOf("m-cache"), vm.uiState.value.path.map { it.id })
        val callsAfterFirstLoad = offlineRepo.messagesCalls.size

        // 服务器缓过来：首个退避重试（1s 后）自动恢复在线内容，无需手点重试
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Online(
            MessagePage(
                listOf(testMessage("m-live", MessageRole.USER, MessageStatus.COMPLETED, "重试拉到的消息")),
                hasMore = false,
            ),
        )
        advanceUntilIdle()

        assertFalse(vm.uiState.value.isOffline)
        assertFalse(vm.uiState.value.serverBusy)
        assertNull(vm.uiState.value.pageError)
        assertEquals(listOf("m-live"), vm.uiState.value.path.map { it.id })
        assertTrue(offlineRepo.messagesCalls.size > callsAfterFirstLoad)
    }

    @Test
    fun `限流且无缓存时整页说明但退避重试成功后自动恢复`() = chatTest {
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Offline(
            null,
            serverBusy = true,
        )
        val offlineMode = FakeOfflineMode(initial = false)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()

        // 无缓存可展示：先给整页说明（繁忙口径而非离线口径），后台仍在退避重试
        assertNotNull(vm.uiState.value.pageError)
        assertTrue(vm.uiState.value.isOffline)
        assertTrue(vm.uiState.value.serverBusy)

        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Online(
            MessagePage(
                listOf(testMessage("m-1", MessageRole.USER, MessageStatus.COMPLETED, "重试成功拉到的消息")),
                hasMore = false,
            ),
        )
        advanceUntilIdle()

        assertFalse(vm.uiState.value.isOffline)
        assertFalse(vm.uiState.value.serverBusy)
        assertNull(vm.uiState.value.pageError)
        assertEquals(listOf("m-1"), vm.uiState.value.path.map { it.id })
    }

    @Test
    fun `限流自动重试有封顶次数不无限高频`() = chatTest {
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.cachedMessages = MessagePage(
            listOf(testMessage("m-cache", MessageRole.USER, MessageStatus.COMPLETED, "缓存")),
            hasMore = false,
        )
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Offline(
            offlineRepo.cachedMessages,
            serverBusy = true,
        )
        val offlineMode = FakeOfflineMode(initial = false)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()

        // 虚拟时间跑到底：退避重试按 1s/2s/4s/8s/16s/30s 最多 6 次后停止调度
        advanceUntilIdle()

        assertEquals(1 + 6, offlineRepo.messagesCalls.size)
        assertTrue(vm.uiState.value.isOffline)
        assertTrue(vm.uiState.value.serverBusy)
        assertNull(vm.uiState.value.pageError)
        // 用尽后进入「已用尽」态：不再谎称「正在自动重试」（有缓存时文案在横幅上）
        assertTrue(vm.uiState.value.serverBusyExhausted)

        // 用户手动重试：成功即恢复，已用尽态一并清掉
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Online(
            MessagePage(
                listOf(testMessage("m-live", MessageRole.USER, MessageStatus.COMPLETED, "手动重试拉到的消息")),
                hasMore = false,
            ),
        )
        vm.retry()
        runCurrent()

        assertFalse(vm.uiState.value.isOffline)
        assertFalse(vm.uiState.value.serverBusy)
        assertFalse(vm.uiState.value.serverBusyExhausted)
        assertNull(vm.uiState.value.pageError)
        assertEquals(listOf("m-live"), vm.uiState.value.path.map { it.id })
    }

    @Test
    fun `重试用尽后整页说明切到请稍后重试口径`() = chatTest {
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Offline(
            null,
            serverBusy = true,
        )
        val offlineMode = FakeOfflineMode(initial = false)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()

        // 自动重试进行中：整页说明是「正在自动重试」口径
        assertEquals("服务器繁忙，正在自动重试，请稍候", vm.uiState.value.pageError)

        // 重试用尽：整页说明切到「请稍后重试」（ErrorView 自带「重试」入口）
        advanceUntilIdle()

        assertTrue(vm.uiState.value.serverBusyExhausted)
        assertEquals("服务器繁忙，请稍后重试", vm.uiState.value.pageError)
    }

    @Test
    fun `确定性错误整页报错且不自动重试`() = chatTest {
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Failure(
            ApiException(404, "会话不存在或已删除", httpStatus = 404),
        )
        val offlineMode = FakeOfflineMode(initial = false)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()

        // 404 是确定性拒绝：整页错误视图，绝不自动重发
        assertNotNull(vm.uiState.value.pageError)
        assertFalse(vm.uiState.value.serverBusy)

        advanceUntilIdle()

        assertEquals(1, offlineRepo.messagesCalls.size)
        assertNotNull(vm.uiState.value.pageError)
    }

    @Test
    fun `离线时发送被拦截不触发流`() = chatTest {
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.cachedMessages = MessagePage(
            listOf(testMessage("m-1", MessageRole.USER, MessageStatus.COMPLETED, "缓存")),
            hasMore = false,
        )
        val repo = FakeConversationRepository()
        var streamStarted = false
        repo.onStream = { _, _ ->
            streamStarted = true
            ChatStreamOutcome(reachedEnd = true, lastEventId = null)
        }
        val offlineMode = FakeOfflineMode(initial = true)
        val vm = newViewModel(repo, offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()
        assertTrue(vm.uiState.value.isOffline)

        vm.setDraft("离线想发的话")
        vm.send()

        assertFalse(streamStarted)
        // 草稿不被消费：输入栏只读的语义在 VM 层同样成立
        assertEquals("离线想发的话", vm.uiState.value.draft)
    }

    @Test
    fun `已打开后断网时存活的页面进入离线态`() = chatTest {
        // P2-1 的回归用例：页面已存活（在线时加载完成），断网不会触发任何请求，
        // 但页面必须挂离线提示并禁用输入——不能只靠「请求失败」兜底
        val offlineRepo = ScriptedOfflineRepository()
        val onlinePage = MessagePage(
            listOf(testMessage("m-1", MessageRole.USER, MessageStatus.COMPLETED, "在线时加载的消息")),
            hasMore = false,
        )
        offlineRepo.messages = com.poachedegg.agentmate.data.repository.ConversationData.Online(onlinePage)
        offlineRepo.cachedMessages = onlinePage
        val offlineMode = FakeOfflineMode(initial = false)
        val vm = newViewModel(FakeConversationRepository(), offline = offlineRepo, offlineMode = offlineMode)
        runCurrent()
        assertFalse(vm.uiState.value.isOffline)

        // 断网（OfflineMode 翻转）：不重新请求也进入离线态，已有内容保留
        offlineMode.networkLostFlow.value = true
        offlineMode.flow.value = true
        runCurrent()

        assertTrue(vm.uiState.value.isOffline)
        assertNull(vm.uiState.value.pageError)
        assertEquals(listOf("m-1"), vm.uiState.value.path.map { it.id })

        // 离线态下输入被拦截
        vm.setDraft("offlinetest")
        vm.send()
        assertEquals("offlinetest", vm.uiState.value.draft)
    }

    // ---- 运行轨迹（调试模式）：调试开关联动、点开才请求、404 / 失败呈现、按消息缓存 ----

    /** 可脚本化的偏好仓库：共享快照由用例预置（非空时不触发仓库补拉） */
    private class FakePreferenceRepository(
        initial: com.poachedegg.agentmate.data.repository.UserPreferences?,
    ) : com.poachedegg.agentmate.data.repository.UserPreferenceRepository {
        private val flow = MutableStateFlow(initial)
        override val preferences: StateFlow<com.poachedegg.agentmate.data.repository.UserPreferences?> = flow
        var getCalls = 0

        /** 拉取结果脚本：设置后 getPreferences 返回它并在成功时更新共享快照 */
        var fetchResult: Result<com.poachedegg.agentmate.data.repository.UserPreferences>? = null

        override suspend fun getPreferences(): Result<com.poachedegg.agentmate.data.repository.UserPreferences> {
            getCalls += 1
            fetchResult?.let { r ->
                if (r.isSuccess) flow.value = r.getOrNull()
                return r
            }
            return flow.value?.let { Result.success(it) } ?: Result.failure(UnsupportedOperationException())
        }

        override suspend fun updatePreferences(
            tone: ReplyTone,
            toneCustom: String,
            debugMode: Boolean,
        ): Result<com.poachedegg.agentmate.data.repository.UserPreferences> =
            Result.failure(UnsupportedOperationException())

        fun set(prefs: com.poachedegg.agentmate.data.repository.UserPreferences) {
            flow.value = prefs
        }
    }

    @Test
    fun `调试开关从共享偏好状态进入对话页`() = chatTest {
        val prefs = FakePreferenceRepository(
            com.poachedegg.agentmate.data.repository.UserPreferences(
                com.poachedegg.agentmate.model.ReplyTone.AUTO, "", debugMode = true,
            ),
        )
        val vm = newViewModel(FakeConversationRepository(), userPreferences = prefs)
        runCurrent()

        assertTrue(vm.uiState.value.debugMode)

        // 偏好页（或另一处）把开关关掉：共享快照更新后本页同步看到
        prefs.set(
            com.poachedegg.agentmate.data.repository.UserPreferences(
                com.poachedegg.agentmate.model.ReplyTone.AUTO, "", debugMode = false,
            ),
        )
        runCurrent()
        assertFalse(vm.uiState.value.debugMode)
    }

    @Test
    fun `调试关闭时打开轨迹不发请求`() = chatTest {
        val prefs = FakePreferenceRepository(
            com.poachedegg.agentmate.data.repository.UserPreferences(
                com.poachedegg.agentmate.model.ReplyTone.AUTO, "", debugMode = false,
            ),
        )
        val repo = FakeConversationRepository()
        repo.traceResult = Result.success(testTrace("m-a1"))
        val vm = newViewModel(repo, userPreferences = prefs)
        runCurrent()
        assertFalse(vm.uiState.value.debugMode)

        vm.openTrace("m-a1")
        runCurrent()

        // 入口本就隐藏，误触也不发请求
        assertTrue(repo.traceCalls.isEmpty())
        assertNull(vm.traceState.value.messageId)
    }

    @Test
    fun `离线时打开轨迹不发请求`() = chatTest {
        val prefs = FakePreferenceRepository(
            com.poachedegg.agentmate.data.repository.UserPreferences(
                com.poachedegg.agentmate.model.ReplyTone.AUTO, "", debugMode = true,
            ),
        )
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.cachedMessages = MessagePage(
            listOf(testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.COMPLETED, "缓存")),
            hasMore = false,
        )
        val repo = FakeConversationRepository()
        repo.traceResult = Result.success(testTrace("m-a1"))
        val offlineMode = FakeOfflineMode(initial = true)
        val vm = newViewModel(repo, offline = offlineRepo, offlineMode = offlineMode, userPreferences = prefs)
        runCurrent()
        assertTrue(vm.uiState.value.isOffline)

        vm.openTrace("m-a1")
        runCurrent()

        assertTrue(repo.traceCalls.isEmpty())
        assertNull(vm.traceState.value.messageId)
    }

    @Test
    fun `打开轨迹点开才请求并呈现`() = chatTest {
        val prefs = FakePreferenceRepository(
            com.poachedegg.agentmate.data.repository.UserPreferences(
                com.poachedegg.agentmate.model.ReplyTone.AUTO, "", debugMode = true,
            ),
        )
        val repo = FakeConversationRepository()
        repo.traceResult = Result.success(testTrace("m-a1"))
        val vm = newViewModel(repo, userPreferences = prefs)
        runCurrent()
        assertTrue(vm.uiState.value.debugMode)

        vm.openTrace("m-a1")
        runCurrent()

        // 请求按消息发出，结果呈现
        assertEquals(listOf("c-1" to "m-a1"), repo.traceCalls)
        val state = vm.traceState.value
        assertEquals("m-a1", state.messageId)
        assertFalse(state.loading)
        assertFalse(state.notFound)
        assertNull(state.error)
        assertNotNull(state.trace)
        assertEquals(2, state.trace!!.trace.totals.rounds)
    }

    @Test
    fun `轨迹 404 按没有轨迹呈现并缓存结论`() = chatTest {
        val prefs = FakePreferenceRepository(
            com.poachedegg.agentmate.data.repository.UserPreferences(
                com.poachedegg.agentmate.model.ReplyTone.AUTO, "", debugMode = true,
            ),
        )
        val repo = FakeConversationRepository()
        repo.traceResult = Result.failure(ApiException(10004, "资源不存在", httpStatus = 404))
        val vm = newViewModel(repo, userPreferences = prefs)
        runCurrent()

        vm.openTrace("m-a1")
        runCurrent()

        // 404（生成时调试没开 / 未记录）不算错误：按「没有轨迹」呈现
        val state = vm.traceState.value
        assertTrue(state.notFound)
        assertNull(state.trace)
        assertNull(state.error)
        assertFalse(state.loading)

        // 收起再打开：结论已缓存，不重复请求
        vm.dismissTrace()
        vm.openTrace("m-a1")
        runCurrent()
        assertEquals(1, repo.traceCalls.size)
        assertTrue(vm.traceState.value.notFound)
    }

    @Test
    fun `轨迹失败给出错误可重试`() = chatTest {
        val prefs = FakePreferenceRepository(
            com.poachedegg.agentmate.data.repository.UserPreferences(
                com.poachedegg.agentmate.model.ReplyTone.AUTO, "", debugMode = true,
            ),
        )
        val repo = FakeConversationRepository()
        repo.traceResult = Result.failure(ApiException(500, "服务器开小差了", httpStatus = 500))
        val vm = newViewModel(repo, userPreferences = prefs)
        runCurrent()

        vm.openTrace("m-a1")
        runCurrent()

        // 其余失败：中文说明 + 可重试
        assertEquals("服务器开小差了", vm.traceState.value.error)
        assertFalse(vm.traceState.value.notFound)

        // 重试成功后呈现
        repo.traceResult = Result.success(testTrace("m-a1"))
        vm.retryTrace()
        runCurrent()
        assertNull(vm.traceState.value.error)
        assertNotNull(vm.traceState.value.trace)
        assertEquals(2, repo.traceCalls.size)
    }

    @Test
    fun `收起再打开同一消息不重复请求`() = chatTest {
        val prefs = FakePreferenceRepository(
            com.poachedegg.agentmate.data.repository.UserPreferences(
                com.poachedegg.agentmate.model.ReplyTone.AUTO, "", debugMode = true,
            ),
        )
        val repo = FakeConversationRepository()
        repo.traceResult = Result.success(testTrace("m-a1"))
        val vm = newViewModel(repo, userPreferences = prefs)
        runCurrent()

        vm.openTrace("m-a1")
        runCurrent()
        assertEquals(1, repo.traceCalls.size)
        vm.dismissTrace()
        assertNull(vm.traceState.value.messageId)

        // 收起再打开：结果按消息缓存，直接呈现不再请求
        vm.openTrace("m-a1")
        runCurrent()
        assertEquals(1, repo.traceCalls.size)
        assertNotNull(vm.traceState.value.trace)
        assertEquals("m-a1", vm.traceState.value.messageId)
    }

    @Test
    fun `恢复在线后补拉偏好调试入口及时出现`() = chatTest {
        // 快照为空：模拟冷启动即离线，进入页面时的偏好拉取会失败
        val prefs = FakePreferenceRepository(initial = null)
        val offlineRepo = ScriptedOfflineRepository()
        offlineRepo.cachedMessages = MessagePage(
            listOf(testMessage("m-1", MessageRole.USER, MessageStatus.COMPLETED, "缓存")),
            hasMore = false,
        )
        val offlineMode = FakeOfflineMode(initial = true)
        val vm = newViewModel(
            FakeConversationRepository(),
            offline = offlineRepo,
            offlineMode = offlineMode,
            userPreferences = prefs,
        )
        runCurrent()

        // 离线态：偏好拉取失败静默按关闭处理（进入页面时尝试过一次）
        assertTrue(vm.uiState.value.isOffline)
        assertFalse(vm.uiState.value.debugMode)
        assertEquals(1, prefs.getCalls)
        assertNull(prefs.preferences.value)

        // 服务端恢复可达后能拉到调试打开的偏好
        prefs.fetchResult = Result.success(
            com.poachedegg.agentmate.data.repository.UserPreferences(
                com.poachedegg.agentmate.model.ReplyTone.AUTO, "", debugMode = true,
            ),
        )
        // 与生产时序一致：网络先恢复（networkLost 翻 false），恢复态随后解除，
        // 离线联动清提示、刷新数据并补拉偏好
        offlineMode.networkLostFlow.value = false
        offlineMode.flow.value = false
        runCurrent()

        assertFalse(vm.uiState.value.isOffline)
        // 补拉确实发生：偏好快照读到，调试开关及时进入对话页状态
        assertEquals(2, prefs.getCalls)
        assertTrue(vm.uiState.value.debugMode)

        // 快照已有时（再翻一次离线→在线）不重复补拉
        prefs.fetchResult = null
        offlineMode.networkLostFlow.value = true
        offlineMode.flow.value = true
        runCurrent()
        offlineMode.networkLostFlow.value = false
        offlineMode.flow.value = false
        runCurrent()
        assertEquals(2, prefs.getCalls)
        assertTrue(vm.uiState.value.debugMode)
    }

    @Test
    fun `agent_updated 重拉后主题色与头像就地更新`() = chatTest {
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val sync = FakeSyncEventSource()
        val agentRepo = FakeAgentRepository()
        val vm = newViewModel(repo, sync = sync, agentRepo = agentRepo)
        runCurrent()

        // 初始：会话摘要没有主题色（老形态）
        assertNull(vm.uiState.value.conversation?.agent?.themeColor)

        // agent.updated 到达：重拉的智能体带上了主题色（服务端提取完成）
        agentRepo.latestOnGet = Agent(
            id = "a-1",
            name = "助手",
            description = "",
            avatarUrl = "https://cdn/a-1.png",
            themeColor = "#fdd450",
            systemPrompt = "",
            modelConfig = AgentModelConfig("p", "m", 0.7, 1.0, 512),
            greeting = "",
            suggestedQuestions = emptyList(),
            enabledTools = emptyList(),
            isBuiltin = false,
        )
        sync.emit(SyncEvent.AgentUpdated("a-1"))
        runCurrent()

        assertEquals("#fdd450", vm.uiState.value.conversation?.agent?.themeColor)
        assertEquals("https://cdn/a-1.png", vm.uiState.value.conversation?.agent?.avatarUrl)
    }

    @Test
    fun `发送后状态行计时开始_message_start 前就有开始时刻`() = chatTest {
        val repo = seededRepo()
        // 流收尾后会再对账拉一次历史，补一页供其消费
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        // 流挂在收尾前：观察 message.start 前后的计时状态
        val gate = CompletableDeferred<Unit>()
        repo.onStream = { _, onEvent ->
            gate.await()
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "2")
        }
        val vm = newViewModel(repo)
        runCurrent()

        val beforeSend = System.currentTimeMillis()
        vm.setDraft("问题")
        vm.send()
        runCurrent()

        // message.start 还没到（助手行未插入），但状态行的起算时刻已经定下：
        // 发送→首事件的空窗也显示「思考中 · N 秒」，秒数从发送时刻累计
        assertTrue(vm.uiState.value.isStreaming)
        assertTrue(vm.uiState.value.streamStartedAtMs >= beforeSend)
        assertEquals(MessageRole.USER, vm.uiState.value.path.last().role)
        val startedAt = vm.uiState.value.streamStartedAtMs

        gate.complete(Unit)
        runCurrent()

        // 收尾清零：isStreaming 与起算时刻同置同清
        assertFalse(vm.uiState.value.isStreaming)
        assertEquals(0L, vm.uiState.value.streamStartedAtMs)
        assertTrue(startedAt > 0)
    }

    @Test
    fun `接入进行中的回答时状态行计时按本机接入时刻起算`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val generating = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.GENERATING, "", parent = "m-u1")
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
        val gate = CompletableDeferred<Unit>()
        repo.onStream = { request, onEvent ->
            check(request is ChatStreamRequest.Attach)
            gate.await()
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "2")
        }
        val vm = newViewModel(repo)
        runCurrent()

        // 接入即开始计时：服务端的生成起点拿不到，本机接入时刻才是用户看到的等待起点
        assertTrue(vm.uiState.value.isStreaming)
        assertTrue(vm.uiState.value.streamStartedAtMs > 0)
        assertEquals(MessageStatus.GENERATING, vm.uiState.value.path.last().status)

        gate.complete(Unit)
        runCurrent()

        assertFalse(vm.uiState.value.isStreaming)
        assertEquals(0L, vm.uiState.value.streamStartedAtMs)
    }

    @Test
    fun `发送失败后状态行计时清零`() = chatTest {
        val repo = seededRepo()
        repo.onStream = { _, _ ->
            throw ApiException(businessCode = 409, message = "会话正在生成", httpStatus = 409)
        }
        val vm = newViewModel(repo)
        runCurrent()
        vm.setDraft("问题")
        vm.send()
        runCurrent()

        // 业务失败收尾：流式态结束、计时清零（不留一个不走动的假状态行），草稿回滚
        assertFalse(vm.uiState.value.isStreaming)
        assertEquals(0L, vm.uiState.value.streamStartedAtMs)
        assertEquals("问题", vm.uiState.value.draft)
    }

    @Test
    fun `停止生成后状态行计时清零`() = chatTest {
        val repo = seededRepo()
        // 流收尾后会再对账拉一次历史，补一页供其消费
        repo.pages.addLast(MessagePage(emptyList(), hasMore = false))
        val gate = CompletableDeferred<Unit>()
        repo.onStream = { _, onEvent ->
            gate.await()
            onEvent(ChatEvent.MessageStart("m-a1", "test-model"))
            onEvent(ChatEvent.MessageDone("m-a1", FinishReason.CANCELLED))
            ChatStreamOutcome(reachedEnd = true, lastEventId = "2")
        }
        val vm = newViewModel(repo)
        runCurrent()
        vm.setDraft("问题")
        vm.send()
        runCurrent()
        assertTrue(vm.uiState.value.streamStartedAtMs > 0)

        vm.stop()
        gate.complete(Unit)
        runCurrent()

        // 停止收尾（cancelled 的 message.done）：状态行计时同样清零
        assertFalse(vm.uiState.value.isStreaming)
        assertEquals(0L, vm.uiState.value.streamStartedAtMs)
        assertEquals(MessageStatus.STOPPED, vm.uiState.value.path.last().status)
    }

    @Test
    fun `接入失败后状态行计时清零`() = chatTest {
        val userMsg = testMessage("m-u1", MessageRole.USER, MessageStatus.COMPLETED, "问题")
        val generating = testMessage("m-a1", MessageRole.ASSISTANT, MessageStatus.GENERATING, "", parent = "m-u1")
        val repo = FakeConversationRepository()
        repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
        repo.pages.addLast(MessagePage(listOf(generating, userMsg), hasMore = false))
        repo.onStream = { _, _ ->
            throw ApiException(businessCode = 404, message = "消息不存在", httpStatus = 404)
        }
        val vm = newViewModel(repo)
        runCurrent()

        // 接入失败不打断浏览：消息保持服务端落库状态，计时清零不留假状态行
        assertFalse(vm.uiState.value.isStreaming)
        assertEquals(0L, vm.uiState.value.streamStartedAtMs)
        assertEquals(MessageStatus.GENERATING, vm.uiState.value.path.last().status)
    }

}
private fun testConversation() = Conversation(
    id = "c-1",
    agentId = "a-1",
    agent = AgentBrief(id = "a-1", name = "助手", avatarFileId = null),
    title = "测试会话",
    pinned = false,
    archived = false,
    lastMessageAt = null,
    createdAt = "2026-01-01T00:00:00Z",
    updatedAt = "2026-01-01T00:00:00Z",
)

private fun testMessage(
    id: String,
    role: MessageRole,
    status: MessageStatus,
    content: String,
    parent: String? = null,
) = ChatMessage(
    id = id,
    conversationId = "c-1",
    role = role,
    content = content,
    reasoningContent = null,
    toolCalls = emptyList(),
    citations = emptyList(),
    attachments = emptyList(),
    status = status,
    usage = null,
    model = null,
    errorMessage = null,
    parentMessageId = parent,
    createdAt = "2026-01-01T00:00:00Z",
)

/** 运行轨迹样例（调试模式真实样例的形状）：2 轮，第 1 轮带一次工具调用 */
private fun testTrace(messageId: String = "m-a1") =
    com.poachedegg.agentmate.data.remote.dto.MessageTraceDto(
        messageId = messageId,
        conversationId = "c-1",
        createdAt = "2026-01-01T00:00:00Z",
        trace = com.poachedegg.agentmate.data.remote.dto.MessageTracePayloadDto(
            context = com.poachedegg.agentmate.data.remote.dto.MessageTraceContextDto(
                systemPromptSegments = listOf(
                    com.poachedegg.agentmate.data.remote.dto.MessageTraceSegmentDto("智能体人设", 120),
                ),
                history = com.poachedegg.agentmate.data.remote.dto.MessageTraceHistoryDto(
                    replayedMessages = 12,
                    estimatedTokens = 900,
                    trimmedMessages = 2,
                    summaryUsed = false,
                ),
                systemPrompt = "最终系统提示词全文",
            ),
            rounds = listOf(
                com.poachedegg.agentmate.data.remote.dto.MessageTraceRoundDto(
                    round = 1,
                    model = "gpt-test",
                    inputTokens = 1800,
                    outputTokens = 42,
                    cost = null,
                    durationMs = 2100,
                    finishReason = "tool_calls",
                    toolCalls = listOf(
                        com.poachedegg.agentmate.data.remote.dto.MessageTraceToolCallDto(
                            callId = "call-1",
                            toolName = "get_current_time",
                            arguments = kotlinx.serialization.json.buildJsonObject {
                                put("timezone", kotlinx.serialization.json.JsonPrimitive("Asia/Shanghai"))
                            },
                            success = true,
                            result = "当前时间：2026-11-29T11:43:00+08:00",
                            resultTruncated = false,
                            durationMs = 35,
                        ),
                    ),
                ),
                com.poachedegg.agentmate.data.remote.dto.MessageTraceRoundDto(
                    round = 2,
                    model = "gpt-test",
                    inputTokens = 1759,
                    outputTokens = 27,
                    cost = null,
                    durationMs = 1900,
                    finishReason = "stop",
                ),
            ),
            totals = com.poachedegg.agentmate.data.remote.dto.MessageTraceTotalsDto(
                rounds = 2,
                maxRounds = 8,
                inputTokens = 3559,
                outputTokens = 69,
                cost = null,
                durationMs = 4017,
                finalStatus = "completed",
                error = null,
            ),
        ),
    )
