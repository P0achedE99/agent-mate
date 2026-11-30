package com.poachedegg.agentmate.ui.chat

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ChatStreamRequest
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.repository.VoiceRepository
import com.poachedegg.agentmate.data.repository.VoiceSettingsRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.entrypoints.mergeSharedDraft
import com.poachedegg.agentmate.media.AudioRecorder
import com.poachedegg.agentmate.media.CallAudioRouter
import com.poachedegg.agentmate.media.CallPort
import com.poachedegg.agentmate.media.CallSendOutcome
import com.poachedegg.agentmate.media.CallSession
import com.poachedegg.agentmate.media.CallSettingsRepository
import com.poachedegg.agentmate.media.CallStreamSignal
import com.poachedegg.agentmate.media.MicSensitivity
import com.poachedegg.agentmate.media.RecordingConfig
import com.poachedegg.agentmate.media.SpeechPlayer
import com.poachedegg.agentmate.media.SpeechText
import com.poachedegg.agentmate.media.VoiceRecorder
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AttachmentStatusUpdate
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.FinishReason
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.MessageTree
import com.poachedegg.agentmate.model.SyncEvent
import com.poachedegg.agentmate.model.ReminderCardAction
import com.poachedegg.agentmate.model.ToolCallConfirmStatus
import com.poachedegg.agentmate.model.withAttachmentStatuses
import com.poachedegg.agentmate.model.withConfirmUpdated
import com.poachedegg.agentmate.ui.navigation.isMainConversation
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.io.IOException
import java.util.UUID
import javax.inject.Inject
import javax.inject.Named

/** 节点在兄弟分支中的位置：index 从 1 起，count 为兄弟总数；siblingIds 按时间升序 */
data class BranchInfo(
    val index: Int,
    val count: Int,
    val siblingIds: List<String> = emptyList(),
)

/** 待发送图片：fileId 为 null 表示还在上传 */
data class PendingImage(val localId: String, val fileId: String?)

/** 行内错误（界面据此映射成资源文案；Raw 直接展示后端中文说明） */
sealed interface ChatUiError {
    data object GenerationLock : ChatUiError
    data object UploadPending : ChatUiError
    data object TooManyImages : ChatUiError
    data object UnsupportedDocument : ChatUiError
    data object DocumentTooLarge : ChatUiError
    data object TooManyDocuments : ChatUiError
    data object StreamInterrupted : ChatUiError
    data object SpeechEmpty : ChatUiError
    data object SpeechFailed : ChatUiError

    /**
     * 上传超存储总额（413/11310）：确定性失败，原样展示服务端 message，
     * 界面给「去清理」引导（进设置「账号与数据」的存储卡片），不提供重试
     */
    data class StorageQuota(val message: String) : ChatUiError

    data class Raw(val message: String) : ChatUiError
}

/** 朗读状态（G4）：哪条消息、读到第几句（1 起，0 表示还没出声）、是否暂停 */
data class SpeechUiState(
    val messageId: String? = null,
    val sentenceIndex: Int = 0,
    val paused: Boolean = false,
) {
    val active: Boolean
        get() = messageId != null
}

/** 语音输入状态（G3）：录音中（实时音量与时长）、识别中、识别失败可重试 */
data class VoiceInputUiState(
    val recording: Boolean = false,
    val recognizing: Boolean = false,
    /** 实时归一化振幅（0–1），驱动音量条 */
    val level: Float = 0f,
    val durationMs: Long = 0L,
    /** 识别失败：录音已保留，可重试 */
    val recognizeError: Boolean = false,
)

data class ChatUiState(
    val conversation: com.poachedegg.agentmate.model.Conversation? = null,
    /** 当前展示路径（根 → 叶子），只渲染这条分支 */
    val path: List<ChatMessage> = emptyList(),
    /** 路径上各节点的分支位置（仅兄弟数 > 1 的节点） */
    val branchInfo: Map<String, BranchInfo> = emptyMap(),
    val isLoading: Boolean = true,
    val isLoadingMore: Boolean = false,
    val hasMore: Boolean = false,
    /** 本机流式进行中 */
    val isStreaming: Boolean = false,
    /** 会话里有 generating 状态的消息（服务端仍在生成，禁止切分支/重新生成） */
    val serverGenerating: Boolean = false,
    val pageError: String? = null,
    val actionError: ChatUiError? = null,
    val draft: String = "",
    /** 编辑重发目标（用户消息 ID） */
    val editingMessageId: String? = null,
    val pendingImages: List<PendingImage> = emptyList(),
    /** 待发送文档（N2）：fileId 为 null 还在上传，uploadFailed 为 true 可重试 */
    val pendingDocuments: List<PendingDocument> = emptyList(),
    /** 附件 fileId → 预签名展示地址缓存 */
    val attachmentUrls: Map<String, String> = emptyMap(),
    /** 当前智能体声明的提示词变量名（查看/修改变量对话框用） */
    val declaredVariables: List<String> = emptyList(),
    /**
     * 会话费用汇总（B 费用行）：输入栏上方展示；null = 尚未拉到 / 拉取失败（静默，整行不渲染）。
     * 进入会话拉一次、每轮生成结束 65 秒后再拉一次、回到前台拉一次。
     */
    val usageSummary: com.poachedegg.agentmate.model.ConversationUsageSummary? = null,
    /** 提醒卡片的点击状态（T1）：messageId → busy / done / error */
    val reminderCards: Map<String, ReminderCardUi> = emptyMap(),
    /**
     * task 卡片的实时状态覆盖（agent_task.progress 命中同一任务时就地覆盖
     * 卡片自带的终态快照，与网站端同口径）：taskId → 状态
     */
    val taskCardStatuses: Map<String, com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus> = emptyMap(),
    /** task_confirm 卡的本地提交状态：messageId → busy / answered / invalid / error */
    val taskConfirmCards: Map<String, com.poachedegg.agentmate.ui.chat.TaskConfirmCardUi> = emptyMap(),
    /**
     * 分享内容带入序号：每带入一次 +1。界面据此弹「可编辑后发送」提示——
     * 用状态而不是一次性事件，冷启动 / 登录后带入 / 从别的页面回到主对话
     * 三条路径都不受事件订阅时机影响。
     */
    val prefillSeq: Int = 0,
    /**
     * 输入框聚焦请求序号（桌面小组件「提问」入口）：每消费一次 +1。
     * 界面据此让输入框获得焦点并弹键盘，机制与带入序号相同（状态而非事件）。
     */
    val focusSeq: Int = 0,
    /**
     * 导出 Word 进行中（S15）：生成期间「更多」菜单里的导出项禁用，
     * 防止并发重复导出与半成品文件被分享出去。
     */
    val exporting: Boolean = false,
    /**
     * 离线只读态（离线缓存）：true 时顶部提示「显示的是最近的内容」、输入栏
     * 禁用（发消息需要网络）；重新联网后由重连刷新清掉并拉取最新数据。
     */
    val isOffline: Boolean = false,
    /** 离线原因：true=有网但连不上服务器（提示加「重试」）；false=真断网 */
    val offlineServerUnreachable: Boolean = false,
    /**
     * 服务器繁忙（限流 429 / 5xx 瞬时拒绝）：显示缓存内容 + 「服务器繁忙」
     * 提示条，并按退避间隔自动重试（1s、2s、4s……封顶），成功即自动恢复。
     * 与 [offlineServerUnreachable]（连不上服务器）区分文案口径。
     */
    val serverBusy: Boolean = false,
    /**
     * 繁忙的自动退避重试已用尽：提示条与整页说明切到「请稍后重试」口径，
     * 保留手动「重试」入口；不再让界面停在「正在自动重试」的失真文案上。
     */
    val serverBusyExhausted: Boolean = false,
    /**
     * 调试模式开关（用户偏好，经偏好仓库的进程内共享状态取得）：true 时
     * 助手消息的操作行出现「运行轨迹」入口；读取失败 / 未读到按关闭处理。
     */
    val debugMode: Boolean = false,
    /**
     * 本地媒体的渲染状态（fileId → 状态）：图片/视频优先用本地 ready 的文件，
     * 下载中给进度提示，服务端已过期且本地没有时显示占位。
     */
    val mediaFiles: Map<String, com.poachedegg.agentmate.data.media.LocalMediaState> = emptyMap(),
    /**
     * 本轮流式生成的开始时刻（发送/接入时刻）：状态行「思考中/调用工具中 · N 秒」
     * 从这里累计——从发送而不是 message.start 起算，接入（Attach）按本机接入时刻
     * 起算，不受两端时钟偏差影响（服务端的 createdAt 是服务端时钟）。0 = 当前没有
     * 进行中的生成；与 isStreaming 同置同清。
     */
    val streamStartedAtMs: Long = 0,
)

/**
 * 运行轨迹弹层状态（调试模式）：当前打开的消息 + 该消息的取数状态与结果。
 * 成功与 404 的结果按消息缓存在 ViewModel 里，收起再打开不重复请求；
 * 其余失败不缓存，可重试。
 */
data class MessageTraceUiState(
    /** 当前打开弹层的助手消息 ID；null = 弹层收起 */
    val messageId: String? = null,
    val loading: Boolean = false,
    /** 404（调试模式当时没开 / 未记录 / 消息不可见）：按「没有轨迹」呈现，不算错误 */
    val notFound: Boolean = false,
    /** 其余失败：中文说明，可重试 */
    val error: String? = null,
    val trace: com.poachedegg.agentmate.data.remote.dto.MessageTraceDto? = null,
)

/** 一次性界面事件 */
sealed interface ChatUiEvent {
    data object NavigateBack : ChatUiEvent

    /** 会话级记忆开关切换成功（界面据此提示；enabled 为切换后的值） */
    data class MemoryEnabledChanged(val enabled: Boolean) : ChatUiEvent

    /** 语音输入到 120 秒上限自动结束（界面据此提示） */
    data object VoiceAutoStopped : ChatUiEvent

    /** 提醒卡片动作成功（T1）：界面给轻提示；action 为契约动作值（complete / snooze_*） */
    data class ReminderActionSucceeded(val action: String) : ChatUiEvent

    /**
     * 导出 Word 完成（S15）：界面直接把文件交给系统分享面板；
     * 成功不另弹提示（分享面板本身就是反馈）。
     */
    data class WordExported(val file: java.io.File) : ChatUiEvent

    /** 导出 Word 失败：kind 决定就地提示文案（会话不存在 / 超时 / 其余用后端中文说明） */
    data class WordExportFailed(val kind: WordExportFailure, val message: String? = null) : ChatUiEvent

    /** 长按保存到相册的收尾：界面按结果给中文提示（成功 / 过期 / 失败） */
    data class MediaGallerySaved(
        val result: com.poachedegg.agentmate.data.media.GallerySaveResult,
    ) : ChatUiEvent
}

/** 导出 Word 的失败归类（界面按类取文案） */
enum class WordExportFailure {
    /** 404：会话不存在或不属于当前登录用户 */
    NOT_FOUND,

    /** 本地读超时（后端 30 秒生成超限走 500/11526，中文说明随消息带出） */
    TIMEOUT,

    /** 其余失败：message 是后端中文说明 */
    OTHER,
}

/**
 * 对话页 ViewModel：消息树渲染、流式对话（Last-Event-ID 续传）、停止、
 * 重新生成、编辑重发（E5）、反馈、删除消息（E1）、图片附件（N1）、
 * 引用来源（F2/F3）、会话内切换智能体（E4/N3）、同步通道联动，
 * 以及语音输入（G3：按住说话转文字）与朗读（G4/N6 前半：消息级朗读、
 * 边生成边朗读）。
 *
 * 并发约定：流式事件在 IO 线程到达，统一派发回主线程后再改状态；
 * 消息列表一律走 `messages.update {}`，避免与同步事件并发读改写丢更新。
 */
@HiltViewModel
class ChatViewModel @Inject constructor(
    savedStateHandle: SavedStateHandle,
    private val conversationRepository: ConversationRepository,
    private val agentRepository: AgentRepository,
    private val syncEventSource: SyncEventSource,
    private val voiceRepository: VoiceRepository,
    private val voiceSettings: VoiceSettingsRepository,
    // 通话的麦克风灵敏度偏好（持久化；通话界面可即时切换）
    private val callSettings: CallSettingsRepository,
    private val speechPlayer: SpeechPlayer,
    // 对话页语音输入用单段封顶的录音器（区别于速记页的默认配置）
    @Named("chatVoiceRecorder") private val recorder: VoiceRecorder,
    // 通话的听筒/扬声器与通话音量流路由（依赖系统服务，经 Hilt 注入）
    private val callAudioRouter: CallAudioRouter,
    // 提醒卡片的完成 / 推迟动作走待办接口（T1 主对话）
    private val todoRepository: com.poachedegg.agentmate.data.repository.TodoRepository,
    // 当前正在浏览的会话登记：别的页面收到 message.appended 才弹横幅 / 发通知
    private val visibleConversation: com.poachedegg.agentmate.notifications.VisibleConversationHolder,
    // 个性化：聊天背景图偏好（只存本地），消息区背景图层用
    appearanceRepository: com.poachedegg.agentmate.data.repository.AppearanceRepository,
    // 系统分享暂存：草稿只由「主对话页 + 界面可见」时经 consumePendingShare 取走
    private val shareInbound: com.poachedegg.agentmate.entrypoints.ShareInboundBus,
    // 主对话会话 id 缓存：判断本页是否主对话（非主对话页永远不取分享草稿）
    private val mainConversationCache: com.poachedegg.agentmate.ui.main.MainConversationCache,
    // 会话草稿缓存：页面被顶级页切换销毁重建后，init 在此恢复未发送的草稿
    private val draftMemory: ChatDraftMemory,
    // 小组件的推荐问题缓存：主对话页拿到智能体后写入（桌面小组件刷新时读取）
    private val widgetSuggestionCache: com.poachedegg.agentmate.widgets.WidgetSuggestionCache,
    // 小组件「提问」入口的聚焦请求暂存：主对话页可见时取走并置入 focusSeq
    private val chatInputFocus: com.poachedegg.agentmate.entrypoints.ChatInputFocusBus,
    // 离线感知读取（生产注入仓库自身；手工构造默认直通适配器，既有单测不感知缓存）
    private val offlineConversations: com.poachedegg.agentmate.data.repository.OfflineConversationRepository =
        com.poachedegg.agentmate.data.repository.PassthroughOfflineConversationRepository(conversationRepository),
    // 离线模式的单一事实来源（手工构造默认恒在线）：断网/恢复的页面表现都从它出发
    private val offlineMode: com.poachedegg.agentmate.data.network.OfflineMode =
        com.poachedegg.agentmate.data.network.AlwaysOnlineOfflineMode,
    // 用户偏好的进程内共享状态（手工构造默认空实现）：调试开关决定「运行轨迹」入口显隐
    private val userPreferences: com.poachedegg.agentmate.data.repository.UserPreferenceRepository =
        com.poachedegg.agentmate.data.repository.NoUserPreferenceRepository,
    // 本地媒体仓库（手工构造默认空实现，既有单测不感知）：消息列表加载完成时
    // 登记图片/视频下载；渲染优先用本地 ready 的文件，不再走服务器流量
    private val mediaRepository: com.poachedegg.agentmate.data.media.MediaRepository =
        com.poachedegg.agentmate.data.media.NoopMediaRepository,
    // 长按保存到相册的编排（手工构造默认空实现，既有单测不感知）
    private val gallerySaver: com.poachedegg.agentmate.data.media.MediaGallerySaver =
        com.poachedegg.agentmate.data.media.NoopMediaGallerySaver,
) : ViewModel() {

    private val conversationId: String = savedStateHandle.get<String>("sessionId").orEmpty()

    private val _uiState = MutableStateFlow(ChatUiState())
    val uiState: StateFlow<ChatUiState> = _uiState.asStateFlow()

    /** 聊天背景图偏好；未设置时为 null，消息区不画背景 */
    val chatBackground: StateFlow<com.poachedegg.agentmate.data.repository.ChatBackgroundPrefs?> =
        appearanceRepository.personalization
            .map { it.chatBackground }
            .stateIn(viewModelScope, SharingStarted.WhileSubscribed(5000), null)

    private val _events = MutableSharedFlow<ChatUiEvent>(extraBufferCapacity = 4)
    val events: SharedFlow<ChatUiEvent> = _events.asSharedFlow()

    /** 全量消息（含所有分支的扁平集合） */
    private val messages = MutableStateFlow<List<ChatMessage>>(emptyList())

    /** 智能体切换/新建选择用的候选列表 */
    private val _agents = MutableStateFlow<List<Agent>>(emptyList())
    val agents: StateFlow<List<Agent>> = _agents.asStateFlow()

    private var oldestLoadedId: String? = null
    private var hasMoreHistory = false
    private var loadingEarlier = false

    /** 乐观插入的本地用户消息 tempId，等同步事件或对账换回真实 ID */
    private var pendingUserTempId: String? = null

    private var lastFlushAt = 0L
    private var flushScheduled = false

    /** 当前流式助手消息的父节点 ID（实时值：临时 ID 被换回真实 ID 时同步改写） */
    @Volatile
    private var currentStreamParentId: String? = null

    /** 当前流式助手消息 ID（叶子跟随它；流结束置空） */
    @Volatile
    private var currentStreamingAssistantId: String? = null

    /** 本轮发送的草稿文本：失败回滚时放回输入框 */
    private var pendingDraftText: String? = null

    /** 待发送文档的字节缓存：上传失败重试时不再让界面重读文件 */
    private val pendingDocumentBytes = mutableMapOf<String, ByteArray>()

    /** attachment.status 先于消息落地到达时的暂存：messageId → 提取结果 */
    private val pendingAttachmentStatuses = mutableMapOf<String, List<AttachmentStatusUpdate>>()

    /** 费用汇总请求序号：慢的旧响应不得覆盖新请求的结果 */
    private var usageSummarySeq = 0

    private var streamJob: Job? = null

    /**
     * 本轮流的状态折算器：回答敏感操作确认（F6）要在流式协程之外改工具调用
     * 的确认态并 flush，停止/收尾的在途确认清理也读它。流事件统一派发回主
     * 线程后才 apply，这里的访问同样都在主线程，无并发问题。
     */
    private var currentSession: ChatStreamSession? = null

    /** 「边生成边朗读」开关；Eagerly 让发消息前就能读到已保存的取值 */
    val autoReadEnabled: StateFlow<Boolean> = voiceSettings.autoReadEnabled
        .stateIn(viewModelScope, SharingStarted.Eagerly, false)

    private val _speech = MutableStateFlow(SpeechUiState())
    val speech: StateFlow<SpeechUiState> = _speech.asStateFlow()

    private val _voiceInput = MutableStateFlow(VoiceInputUiState())
    val voiceInput: StateFlow<VoiceInputUiState> = _voiceInput.asStateFlow()

    /** 运行轨迹弹层状态（调试模式）：打开哪条消息与该消息的取数状态 */
    private val _traceState = MutableStateFlow(MessageTraceUiState())
    val traceState: StateFlow<MessageTraceUiState> = _traceState.asStateFlow()

    /** 已取到的轨迹按消息缓存：成功存数据、404 存 null（「没有」也是结论）；失败不缓存可重试 */
    private val traceCache = mutableMapOf<String, com.poachedegg.agentmate.data.remote.dto.MessageTraceDto?>()

    /** 识别失败待重试的录音（WAV 字节）；成功或放弃后清空 */
    private var pendingVoiceWav: ByteArray? = null

    /** recorder.recording 的上一帧值：true→false 边沿触发收尾（手动与自动共用） */
    private var wasRecording = false

    /** 边生成边朗读的跟随会话：只读正文增量文本，不影响既有折算逻辑 */
    private var followFeeder: SpeechText.Feeder? = null
    private var followMessageId: String? = null

    // ---- 语音通话（G5/N6 通话部分）的接线状态：必须在 init 之前初始化 ----
    // refresh() 可能在构造期就接入生成中的回答并发流事件，通话属性声明在
    // init 之后会读到未初始化的空值，流协程直接死掉

    /** 通话流式信号缓冲：正文增量与流结束，从既有事件处理器转发给状态机 */
    private val _callSignals = MutableSharedFlow<CallStreamSignal>(extraBufferCapacity = 32)

    private val _callSession = MutableStateFlow<CallSession?>(null)

    /** 当前通话（null = 不在通话中）；界面据此挂载全屏覆盖层 */
    val callSession: StateFlow<CallSession?> = _callSession.asStateFlow()

    /** 朗读进行中：与「边生成边朗读」同一状态源，播报收尾判定用 */
    private val callSpeechActive: StateFlow<Boolean> = _speech
        .map { it.active }
        .stateIn(viewModelScope, SharingStarted.Eagerly, false)

    /** 通话麦克风灵敏度：偏好持久化，进通话即读到上次选择 */
    val callSensitivity: StateFlow<MicSensitivity> = callSettings.micSensitivity
        .stateIn(viewModelScope, SharingStarted.Eagerly, MicSensitivity.MEDIUM)

    /**
     * send() 期间是否有流收尾：send() 可能把整条流同步跑完（测试调度器/
     * 极快回包），此时 send 后 isStreaming 已翻 false，单看它会误判被拒
     */
    private var streamEndedDuringSend = false

    private val callPort = object : CallPort {
        override fun sendUserText(text: String): CallSendOutcome {
            if (_uiState.value.isStreaming) return CallSendOutcome.BUSY
            streamEndedDuringSend = false
            // 仍在流式 = 已开流；流同步跑完也视为已发送；只有本地拦截
            // （附件未就绪等）不开流也不收尾，才对通话按失败处理
            return if (sendForCall(text) || streamEndedDuringSend) {
                CallSendOutcome.ACCEPTED
            } else {
                CallSendOutcome.REJECTED
            }
        }

        override fun stopGeneration() = this@ChatViewModel.stop()

        override fun stopSpeech() = this@ChatViewModel.stopSpeech()

        override val streamSignals: SharedFlow<CallStreamSignal> = _callSignals

        override val speechActive: StateFlow<Boolean> = callSpeechActive

        override fun isSpeechActive(): Boolean = _speech.value.active

        override fun speechSentenceIndex(): Int = _speech.value.sentenceIndex

        override val speechFailures: SharedFlow<Throwable> = speechPlayer.failures

        override fun speakSentences(sentences: List<String>) {
            if (sentences.isEmpty()) return
            // 哨兵消息 ID 不匹配任何消息气泡，只为让 active 反映播报进行中
            _speech.value = SpeechUiState(messageId = CALL_RETRY_SPEECH_ID)
            sentences.forEach(speechPlayer::enqueue)
        }
    }

    init {
        visibleConversation.currentId = conversationId
        // 页面重建（顶级页切换 / 入口导航清栈）后恢复未发送的草稿
        val restoredDraft = draftMemory.read(conversationId)
        if (restoredDraft.isNotEmpty()) {
            _uiState.update { it.copy(draft = restoredDraft) }
        }
        refresh()
        observeSync()
        observeSpeech()
        observeRecorder()
        observeOfflineMode()
        observeDebugMode()
        observeMediaFiles()
    }

    /**
     * 本地媒体登记表的全表观察：下载完成（或标记过期）时对话页的图片/视频
     * 自动从网络地址切到本地文件（或占位），不需要手动刷新。
     */
    private fun observeMediaFiles() {
        viewModelScope.launch {
            mediaRepository.observeAll().collect { rows ->
                val states = rows.mapNotNull { row ->
                    com.poachedegg.agentmate.data.media.LocalMediaState.of(row)?.let { row.fileId to it }
                }.toMap()
                _uiState.update { it.copy(mediaFiles = states) }
            }
        }
    }

    /** 渲染本地文件即算一次访问：回填最近访问时间，容量淘汰保住最近在用的 */
    fun touchMedia(fileId: String) {
        viewModelScope.launch { runCatching { mediaRepository.markAccessed(fileId) } }
    }

    /** 正在保存到相册的文件 ID：同一文件只允许一个在途（长按菜单连点防重） */
    private val savingGalleryFileIds = mutableSetOf<String>()

    /**
     * 长按「保存到相册」：本地有直接写，没有先临时下载（进行中提示由界面按
     * 「本地没有」预判给），过期 / 失败 / 成功经一次性事件给中文提示。写相册的
     * 是独立副本，之后清空缓存不影响。
     */
    fun saveAttachmentToGallery(
        fileId: String,
        kind: com.poachedegg.agentmate.data.media.MediaKind,
        mime: String?,
        fileName: String?,
    ) {
        if (!savingGalleryFileIds.add(fileId)) return
        viewModelScope.launch {
            val result = try {
                gallerySaver.saveToGallery(fileId, kind, mime, fileName)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                com.poachedegg.agentmate.data.media.GallerySaveResult.Failed()
            }
            savingGalleryFileIds.remove(fileId)
            _events.tryEmit(ChatUiEvent.MediaGallerySaved(result))
        }
    }

    /**
     * 收到即存：从这批消息里提取图片/视频登记下载（去重与状态流转在仓库里收口）。
     * 离线只读态不登记——WorkManager 的网络约束本来就拦住下载，这里连登记行
     * 也不建，恢复在线后下一次列表加载 / 同步事件会再登记。
     * [retryFailed] 为 true 时 failed 行允许重开一轮：只给用户进入会话的刷新
     * 与向上翻页用；流结束对账与同步事件路径不重试（避免 failed 被无限重置）。
     */
    private fun registerMedia(newMessages: List<ChatMessage>, retryFailed: Boolean) {
        if (newMessages.isEmpty() || _uiState.value.isOffline) return
        viewModelScope.launch {
            runCatching {
                mediaRepository.register(
                    com.poachedegg.agentmate.data.media.MediaReferenceExtractor.mediaReferencesOf(newMessages),
                    retryFailed = retryFailed,
                )
            }
        }
    }

    /**
     * 调试开关联动：取自偏好仓库的进程内共享状态（偏好页与本页同源）。
     * 进程里还没成功读过偏好时拉一次；读取失败静默按关闭处理，不打扰对话页。
     */
    private fun observeDebugMode() {
        maybeFetchPreferences()
        viewModelScope.launch {
            userPreferences.preferences.collect { prefs ->
                _uiState.update { it.copy(debugMode = prefs?.debugMode ?: false) }
            }
        }
    }

    /**
     * 偏好快照还没成功读到（如冷启动即离线，读取失败静默按关闭）：恢复在线后
     * 补拉一次——调试开关与「运行轨迹」入口依赖这份快照，不补拉要等重新进入
     * 页面才会出现。快照已有时是空操作，不重复发请求。
     */
    private fun maybeFetchPreferences() {
        if (userPreferences.preferences.value == null) {
            viewModelScope.launch { runCatching { userPreferences.getPreferences() } }
        }
    }

    /**
     * 离线模式联动：页面存活期间断网（含已打开后断网再回到本页）也要进离线
     * 只读态，不能只靠请求失败兜底——页面存活时往往根本没有发请求。恢复在线
     * 时清掉离线提示并重新拉取。drop(1) 跳过初值：冷启动的离线态由 refresh()
     * 的快速路径处理，这里只响应「变化」。
     */
    private fun observeOfflineMode() {
        viewModelScope.launch {
            offlineMode.active.drop(1).collect { offline ->
                if (offline) {
                    // 流式进行中不动消息（流拥有内容），只挂离线提示
                    if (_uiState.value.isStreaming) {
                        _uiState.update {
                            it.copy(isOffline = true, offlineServerUnreachable = !offlineMode.networkLost.value)
                        }
                    } else {
                        loadOffline()
                    }
                } else if (_uiState.value.isOffline) {
                    _uiState.update { it.copy(isOffline = false, offlineServerUnreachable = false) }
                    refresh()
                    // 偏好快照还没读到（冷启动即离线等）：恢复在线后补拉，调试入口及时出现
                    maybeFetchPreferences()
                }
            }
        }
    }

    /**
     * 离线加载：数据一律取缓存。已有内存内容（本会话在线时已加载）保持不动，
     * 只挂离线态；内存为空（冷启动离线 / 首次进入）用缓存填充。
     */
    private fun loadOffline() {
        viewModelScope.launch {
            val cachedConversation = offlineConversations.readCachedConversation(conversationId)
            val cachedPage = offlineConversations.readCachedMessages(conversationId)
            val serverUnreachable = !offlineMode.networkLost.value
            if (messages.value.isEmpty()) {
                if (cachedPage == null || cachedPage.messages.isEmpty()) {
                    // 离线空态：没有可显示的缓存内容。仍是离线态——输入禁用、顶部
                    // 挂提示；恢复在线时由 OfflineMode 联动自动刷新（P2-c），不用手点重试
                    cachedConversation?.let { c -> _uiState.update { it.copy(conversation = c) } }
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            pageError = OFFLINE_NO_CACHE_MESSAGE,
                            isOffline = true,
                            offlineServerUnreachable = serverUnreachable,
                            serverBusy = false,
                            serverBusyExhausted = false,
                        )
                    }
                    return@launch
                }
                messages.update { cachedPage.messages }
                oldestLoadedId = cachedPage.messages.lastOrNull()?.id
                hasMoreHistory = false
                rebuild()
            }
            cachedConversation?.let { c -> _uiState.update { it.copy(conversation = c) } }
            _uiState.update {
                it.copy(
                    isLoading = false,
                    pageError = null,
                    hasMore = false,
                    isOffline = true,
                    offlineServerUnreachable = serverUnreachable,
                    // 真断网的快速路径：繁忙口径（限流/5xx 的自动重试）不适用
                    serverBusy = false,
                    serverBusyExhausted = false,
                    serverGenerating = computeServerGenerating(),
                )
            }
        }
    }

    // ---- 历史加载 ----

    fun retry() = refresh(userInitiated = true)

    /**
     * 刷新会话详情与消息首页。[userInitiated] 为 true 时（进页 / 手动重试 /
     * 重连联动）取消在途的自动重试并重置退避、显示装载态；自动退避重试走
     * silent 路径——不闪装载态，缓存内容保持可见，成功即无缝恢复。
     */
    private fun refresh(userInitiated: Boolean = true) {
        viewModelScope.launch {
            if (userInitiated) cancelTransientRetry()
            if (offlineMode.networkLost.value) {
                // 真断网：直接读缓存，不发注定失败的请求。
                // 恢复态（有网但服务器暂不可达）不快速路径——先试网络才有机会解除
                loadOffline()
                return@launch
            }
            if (userInitiated) _uiState.update { it.copy(isLoading = true, pageError = null) }
            var failure: String? = null
            var offlineCached = false
            // 失败来自「离线/繁忙且无缓存」（而非业务错误）：同样是空态口径
            var offlineSeen = false
            var serverBusySeen = false
            when (val data = offlineConversations.getConversationData(conversationId)) {
                is com.poachedegg.agentmate.data.repository.ConversationData.Online ->
                    _uiState.update { it.copy(conversation = data.value) }
                is com.poachedegg.agentmate.data.repository.ConversationData.Offline -> {
                    offlineCached = data.cached != null
                    offlineSeen = offlineSeen || !offlineCached
                    serverBusySeen = serverBusySeen || data.serverBusy
                    data.cached?.let { c -> _uiState.update { it.copy(conversation = c) } }
                }
                is com.poachedegg.agentmate.data.repository.ConversationData.Failure ->
                    failure = data.error.message
            }
            when (val data = offlineConversations.listMessagesData(conversationId, null, PAGE_SIZE)) {
                is com.poachedegg.agentmate.data.repository.ConversationData.Online -> {
                    // 从离线态走在线成功恢复（如「重试」）：补拉偏好快照，
                    // 冷启动即离线时没读到的调试开关在这里补上
                    val wasOffline = _uiState.value.isOffline
                    offlineCached = false
                    messages.update { data.value.messages }
                    // 进入会话 / 下拉刷新的消息列表加载完成：登记其中的图片/视频
                    // 下载（failed 行在这里允许重开一轮）
                    registerMedia(data.value.messages, retryFailed = true)
                    oldestLoadedId = data.value.messages.lastOrNull()?.id
                    hasMoreHistory = data.value.hasMore
                    rebuild()
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            pageError = null,
                            hasMore = data.value.hasMore,
                            serverGenerating = computeServerGenerating(),
                            isOffline = false,
                            offlineServerUnreachable = false,
                            serverBusy = false,
                            serverBusyExhausted = false,
                        )
                    }
                    // 在线成功即收摊：退避重试调度作废、次数归零
                    cancelTransientRetry()
                    if (wasOffline) maybeFetchPreferences()
                    // 进入（或重进）会话：费用行拉一次
                    refreshUsageSummary()
                    // 重新进入会话时若服务端仍在生成（切后台/断网重连/从他端发起），
                    // 接入那条回答继续流式显示
                    attachToGeneratingMessage()
                }
                is com.poachedegg.agentmate.data.repository.ConversationData.Offline -> {
                    val page = data.cached
                    serverBusySeen = serverBusySeen || data.serverBusy
                    if (page == null || page.messages.isEmpty()) {
                        // 从未缓存过：没有可显示的内容（空态口径见收尾分支）；
                        // 服务器繁忙（限流/5xx）时文案换成繁忙口径——不是断网
                        failure = failure ?: if (data.serverBusy) SERVER_BUSY_RETRYING_MESSAGE else OFFLINE_NO_CACHE_MESSAGE
                        offlineSeen = true
                    } else {
                        offlineCached = true
                        messages.update { page.messages }
                        oldestLoadedId = page.messages.lastOrNull()?.id
                        // 缓存整页给全且不再向上翻页（离线）
                        hasMoreHistory = false
                        rebuild()
                        _uiState.update {
                            it.copy(
                                isLoading = false,
                                pageError = null,
                                hasMore = false,
                                serverGenerating = computeServerGenerating(),
                                isOffline = true,
                                offlineServerUnreachable = !offlineMode.networkLost.value,
                                serverBusy = data.serverBusy,
                                serverBusyExhausted = !data.serverBusy,
                            )
                        }
                    }
                }
                is com.poachedegg.agentmate.data.repository.ConversationData.Failure ->
                    failure = data.error.message
            }
            if (failure != null && !offlineCached) {
                // 业务失败：清离线态，走既有错误表现；离线/繁忙空态（offlineSeen）
                // 保持离线态——输入禁用 + 顶部提示，恢复在线时由 OfflineMode 联动
                // 自动刷新；繁忙（限流/5xx）另起退避重试，成功后自动恢复
                _uiState.update {
                    it.copy(
                        isLoading = false,
                        pageError = failure,
                        isOffline = offlineSeen,
                        offlineServerUnreachable = offlineSeen && !offlineMode.networkLost.value,
                        serverBusy = serverBusySeen,
                        serverBusyExhausted = !serverBusySeen,
                    )
                }
                if (serverBusySeen) scheduleTransientRetry()
            } else if (offlineCached) {
                // 会话详情离线但消息有缓存（少见）：进只读态，顶部提示条兜住说明
                _uiState.update {
                    it.copy(
                        isLoading = false,
                        pageError = null,
                        isOffline = true,
                        offlineServerUnreachable = !offlineMode.networkLost.value,
                        serverBusy = serverBusySeen,
                        serverBusyExhausted = !serverBusySeen,
                    )
                }
                if (serverBusySeen) scheduleTransientRetry()
            }
        }
    }

    // ---- 服务器繁忙（限流 429 / 5xx）的自动退避重试 ----

    /** 在途的退避重试任务；null = 没有排中的重试 */
    private var transientRetryJob: kotlinx.coroutines.Job? = null

    /** 已排过的退避重试次数（决定下一个间隔） */
    private var transientRetryAttempt = 0

    /**
     * 退避重试：1s、2s、4s……30s 封顶，最多 [TRANSIENT_RETRY_MAX_ATTEMPTS] 次
     * 后进入「已用尽」态（文案改「请稍后重试」、保留「重试」动作，不再让界面
     * 停在「正在自动重试」的失真口径上）。间隔指数增长是为了不给刚从限流里
     * 缓过来的服务器再补一刀；排中的重试在用户手动刷新或加载成功时作废。
     */
    private fun scheduleTransientRetry() {
        if (transientRetryAttempt >= TRANSIENT_RETRY_MAX_ATTEMPTS) {
            markTransientRetryExhausted()
            return
        }
        val delayMs = (TRANSIENT_RETRY_BASE_DELAY_MS shl transientRetryAttempt)
            .coerceAtMost(TRANSIENT_RETRY_MAX_DELAY_MS)
        transientRetryAttempt += 1
        launchTransientRetry(delayMs)
    }

    private fun launchTransientRetry(delayMs: Long) {
        transientRetryJob?.cancel()
        transientRetryJob = viewModelScope.launch {
            kotlinx.coroutines.delay(delayMs)
            // 到点时正在流式：内容归流管，本轮顺延（不消耗退避次数），「正在
            // 自动重试」的口径仍然成立——直接放弃会让横幅永远停在失真文案上
            if (_uiState.value.isStreaming) {
                launchTransientRetry(delayMs)
                return@launch
            }
            if (offlineMode.networkLost.value) {
                // 真断网：繁忙口径不再成立（服务器根本不可达），交给离线口径
                _uiState.update { it.copy(serverBusy = false, serverBusyExhausted = false) }
                return@launch
            }
            refresh(userInitiated = false)
        }
    }

    /** 自动重试用尽：繁忙提示切到「请稍后重试」，保留手动「重试」入口 */
    private fun markTransientRetryExhausted() {
        _uiState.update {
            it.copy(
                serverBusyExhausted = true,
                // 整页说明若还在「正在自动重试」口径上，一并换成已用尽口径
                pageError = if (it.pageError == SERVER_BUSY_RETRYING_MESSAGE) {
                    SERVER_BUSY_STALLED_MESSAGE
                } else {
                    it.pageError
                },
            )
        }
    }

    private fun cancelTransientRetry() {
        transientRetryJob?.cancel()
        transientRetryJob = null
        transientRetryAttempt = 0
    }

    /** 向上加载更早的历史消息 */
    fun loadEarlier() {
        if (!hasMoreHistory || loadingEarlier || _uiState.value.isLoading) return
        // 离线只读（离线缓存）：缓存已整页给全，不再向上翻页
        if (_uiState.value.isOffline) return
        loadingEarlier = true
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            conversationRepository.listMessages(conversationId, oldestLoadedId, PAGE_SIZE)
                .onSuccess { page ->
                    val known = messages.value.map { it.id }.toSet()
                    val fresh = page.messages.filterNot { it.id in known }
                    messages.update { it + fresh }
                    // 向上翻页拉到的更早消息同样登记（服务端只留 7 天，尽力多存）
                    registerMedia(fresh, retryFailed = true)
                    oldestLoadedId = page.messages.lastOrNull()?.id ?: oldestLoadedId
                    hasMoreHistory = page.hasMore
                    rebuild()
                    _uiState.update { it.copy(hasMore = page.hasMore) }
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = ChatUiError.Raw(e.message.orEmpty())) } }
            _uiState.update { it.copy(isLoadingMore = false) }
            loadingEarlier = false
        }
    }

    // ---- 树与路径 ----

    /** 由全量消息重建树；叶子取当前流式助手消息，其次保持原叶子，都没有走默认路径（最新分支） */
    private fun rebuild(targetLeafId: String? = null) {
        val tree = MessageTree.build(messages.value)
        val streamingLeaf = currentStreamingAssistantId?.takeIf { tree.byId.containsKey(it) }
        val currentLeaf = targetLeafId
            ?: streamingLeaf
            ?: _uiState.value.path.lastOrNull()?.id?.takeIf { tree.byId.containsKey(it) }
        val path = if (currentLeaf != null) {
            MessageTree.pathToLeaf(tree, currentLeaf)
        } else {
            MessageTree.defaultPath(tree)
        }
        val branchInfo = buildBranchInfo(tree, path)
        _uiState.update {
            it.copy(path = path, branchInfo = branchInfo, serverGenerating = computeServerGenerating())
        }
    }

    private fun buildBranchInfo(
        tree: MessageTree.Tree,
        path: List<ChatMessage>,
    ): Map<String, BranchInfo> = path.mapNotNull { node ->
        val siblings = MessageTree.siblingsOf(tree, node)
        if (siblings.size > 1) {
            node.id to BranchInfo(
                index = siblings.indexOfFirst { it.id == node.id } + 1,
                count = siblings.size,
                siblingIds = siblings.map { it.id },
            )
        } else {
            null
        }
    }.toMap()

    private fun computeServerGenerating(): Boolean =
        messages.value.any { it.status == MessageStatus.GENERATING }

    private fun treeOf(): MessageTree.Tree = MessageTree.build(messages.value)

    /** 切换到某条兄弟分支，并沿其最新后代下钻到叶子（生成中禁止切换） */
    fun switchBranch(messageId: String) {
        val s = _uiState.value
        if (s.isStreaming || s.serverGenerating) {
            _uiState.update { it.copy(actionError = ChatUiError.GenerationLock) }
            return
        }
        val leaf = MessageTree.latestDescendantLeaf(treeOf(), messageId)?.id
        rebuild(targetLeafId = leaf)
    }

    // ---- 发送 / 编辑重发 ----

    /** 草稿的唯一写入口：界面状态与会话草稿缓存同步，页面重建后可原样恢复 */
    private fun updateDraft(text: String) {
        _uiState.update { it.copy(draft = text) }
        draftMemory.write(conversationId, text)
    }

    fun setDraft(text: String) {
        updateDraft(text)
    }

    /**
     * 待带入的分享草稿流：界面只在自身可见（lifecycle ≥ STARTED）时收集并触发
     * [consumePendingShare]。返回栈深处的对话页不收集，也不会抢走草稿。
     */
    val pendingShare: StateFlow<com.poachedegg.agentmate.entrypoints.PendingShareDraft?>
        get() = shareInbound.pending

    /**
     * 取走暂存的分享草稿写进输入框（不自动发送）。P1 收口：
     * - 只由「主对话页」取：本页会话 id 必须等于主对话缓存，普通会话页直接忽略；
     * - 只在「界面可见时」被调用：取走时机由界面的生命周期感知收集触发；
     * - 带入前先取消编辑态（否则发送会被当成编辑重发替换原消息）；
     * - 原草稿非空时空一行追加，不覆盖用户正在输入的内容。
     */
    fun consumePendingShare() {
        if (!isMainConversation(conversationId, mainConversationCache.conversationId)) return
        val draft = shareInbound.take() ?: return
        if (_uiState.value.editingMessageId != null) cancelEdit()
        val merged = mergeSharedDraft(_uiState.value.draft, draft)
        _uiState.update { it.copy(draft = merged, prefillSeq = it.prefillSeq + 1) }
        draftMemory.write(conversationId, merged)
    }

    /**
     * 待消费的输入框聚焦请求（桌面小组件「提问」入口）：界面只在自身可见时
     * 收集并触发 [consumePendingInputFocus]。机制与分享带入相同（状态流 +
     * 取走即清空），返回栈深处的对话页不收集。
     */
    val pendingInputFocus: StateFlow<Long?>
        get() = chatInputFocus.pending

    /**
     * 取走聚焦请求并把状态序号 +1（界面据此聚焦输入框、弹键盘）。P1 收口与
     * 分享带入一致：只由「主对话页」取，普通会话页不抢焦点；取走即清空，
     * 之后回到主对话不会无故再聚焦。
     */
    fun consumePendingInputFocus() {
        if (!isMainConversation(conversationId, mainConversationCache.conversationId)) return
        chatInputFocus.take() ?: return
        _uiState.update { it.copy(focusSeq = it.focusSeq + 1) }
    }

    /** 进入编辑模式：草稿填原消息内容；附件沿用原消息（E5：不带 attachment_ids 即沿用） */
    fun startEdit(messageId: String) {
        val target = messages.value.firstOrNull { it.id == messageId } ?: return
        if (_uiState.value.isStreaming || _uiState.value.serverGenerating) {
            _uiState.update { it.copy(actionError = ChatUiError.GenerationLock) }
            return
        }
        _uiState.update {
            it.copy(
                editingMessageId = messageId,
                draft = target.content,
                pendingImages = emptyList(),
                pendingDocuments = emptyList(),
            )
        }
        draftMemory.write(conversationId, target.content)
    }

    fun cancelEdit() {
        _uiState.update { it.copy(editingMessageId = null, draft = "") }
        draftMemory.write(conversationId, "")
    }

    /** 发送：正文与附件（图片 + 文档）至少有一项（契约：content 与 attachment_ids 至少一项） */
    fun send() {
        val s = _uiState.value
        if (s.isStreaming) return
        // 离线只读（离线缓存）：输入栏已禁用，这里兜底拦截（含桌面小组件等旁路入口）
        if (s.isOffline) return
        val text = s.draft.trim()
        // 有 chip 还没拿到 fileId（上传中或失败）都不能发：契约上发的是文件 ID
        if (s.pendingImages.any { it.fileId == null } || s.pendingDocuments.any { it.fileId == null }) {
            _uiState.update { it.copy(actionError = ChatUiError.UploadPending) }
            return
        }
        val attachmentIds = s.pendingImages.mapNotNull { it.fileId } + s.pendingDocuments.mapNotNull { it.fileId }
        if (text.isEmpty() && attachmentIds.isEmpty()) return

        val editing = s.editingMessageId
        if (editing != null) {
            sendEdit(text, attachmentIds, editing)
        } else {
            sendNew(text, attachmentIds)
        }
    }

    private fun sendNew(text: String, attachmentIds: List<String>) {
        val s = _uiState.value
        val parent = s.path.lastOrNull()?.id
        val tempId = newLocalId()
        insertOptimisticUserMessage(tempId, text, parent, optimisticAttachments(s))
        _uiState.update { it.copy(draft = "", pendingImages = emptyList(), pendingDocuments = emptyList()) }
        draftMemory.write(conversationId, "")
        pendingDocumentBytes.clear()
        pendingUserTempId = tempId
        pendingDraftText = text
        startStream(
            ChatStreamRequest.Send(
                conversationId = conversationId,
                content = text,
                attachmentIds = attachmentIds.takeIf { it.isNotEmpty() },
                parentMessageId = parent,
            ),
            expectedParentId = tempId,
        )
    }

    /** 编辑重发（E5）：以 edit_of 标记目标消息，服务端把它挂成同级分支 */
    private fun sendEdit(text: String, attachmentIds: List<String>, targetId: String) {
        val target = messages.value.firstOrNull { it.id == targetId } ?: return
        val parent = target.parentMessageId
        val tempId = newLocalId()
        // 带了新附件就用新的；没带传 null 沿用原消息附件
        val attachments = if (attachmentIds.isNotEmpty()) {
            optimisticAttachments(_uiState.value)
        } else {
            target.attachments
        }
        insertOptimisticUserMessage(tempId, text, parent, attachments)
        _uiState.update {
            it.copy(editingMessageId = null, draft = "", pendingImages = emptyList(), pendingDocuments = emptyList())
        }
        draftMemory.write(conversationId, "")
        pendingDocumentBytes.clear()
        pendingUserTempId = tempId
        startStream(
            ChatStreamRequest.Send(
                conversationId = conversationId,
                content = text,
                attachmentIds = attachmentIds.takeIf { it.isNotEmpty() },
                editOf = targetId,
            ),
            expectedParentId = parent,
        )
    }

    /**
     * 通话专用发送：直接走「发一条新消息」的底层管线，不碰输入框草稿、
     * 编辑目标与待发附件——通话发言不能冲掉用户正在输入的内容。失败回滚
     * （rollbackOptimisticUserMessage）时 pendingDraftText 为 null，文字不会
     * 写回输入框，而是留在通话的「重试上一句」里。
     * 返回是否成功开流。
     */
    private fun sendForCall(text: String): Boolean {
        if (_uiState.value.isStreaming) return false
        // 离线只读（离线缓存）：通话发言也需要网络，直接拒绝（通话界面对 REJECTED 有提示）
        if (_uiState.value.isOffline) return false
        val parent = _uiState.value.path.lastOrNull()?.id
        val tempId = newLocalId()
        insertOptimisticUserMessage(tempId, text, parent, emptyList())
        pendingUserTempId = tempId
        pendingDraftText = null
        streamEndedDuringSend = false
        startStream(
            ChatStreamRequest.Send(
                conversationId = conversationId,
                content = text,
                attachmentIds = null,
                parentMessageId = parent,
            ),
            expectedParentId = tempId,
        )
        return _uiState.value.isStreaming
    }

    /**
     * 待发送附件折算成乐观消息里的附件。图片沿用旧口径（文件名即文件 ID）；
     * 文档卡片要用真实的文件名/大小/MIME，取选择器登记的元数据。
     */
    private fun optimisticAttachments(s: ChatUiState): List<MessageAttachment> =
        s.pendingImages.map {
            MessageAttachment(fileId = it.fileId!!, fileName = it.fileId!!, mimeType = "image/jpeg", sizeBytes = null)
        } + s.pendingDocuments.map {
            MessageAttachment(
                fileId = it.fileId!!,
                fileName = it.fileName,
                mimeType = documentMimeType(it.fileName),
                sizeBytes = it.sizeBytes,
            )
        }

    private fun insertOptimisticUserMessage(
        tempId: String,
        text: String,
        parent: String?,
        attachments: List<MessageAttachment>,
    ) {
        val optimistic = ChatMessage(
            id = tempId,
            conversationId = conversationId,
            role = MessageRole.USER,
            content = text,
            reasoningContent = null,
            toolCalls = emptyList(),
            citations = emptyList(),
            attachments = attachments,
            status = MessageStatus.COMPLETED,
            usage = null,
            model = null,
            errorMessage = null,
            parentMessageId = parent,
            createdAt = null,
        )
        messages.update { it + optimistic }
        rebuild(targetLeafId = tempId)
    }

    /** 失败回滚：移除乐观用户消息并把文本放回草稿（消息像没发过一样） */
    private fun rollbackOptimisticUserMessage() {
        val tempId = pendingUserTempId ?: return
        val text = pendingDraftText
        pendingUserTempId = null
        pendingDraftText = null
        val parentAfter = messages.value.firstOrNull { it.id == tempId }?.parentMessageId
        messages.update { list -> list.filterNot { it.id == tempId } }
        // 乐观消息尚未被流式助手消息引用，无需重指子节点；叶子回退到其父
        rebuild(targetLeafId = parentAfter)
        if (text != null) {
            _uiState.update { it.copy(draft = text) }
            draftMemory.write(conversationId, text)
        }
    }

    // ---- 流式 ----

    private fun startStream(request: ChatStreamRequest, expectedParentId: String?) {
        if (_uiState.value.isStreaming) return
        currentStreamParentId = expectedParentId
        currentStreamingAssistantId = null
        currentSession = null
        // 状态行秒数从发送时刻起算：message.start 前的空窗也要计入等待
        _uiState.update {
            it.copy(isStreaming = true, actionError = null, streamStartedAtMs = System.currentTimeMillis())
        }

        streamJob = viewModelScope.launch {
            val session = ChatStreamSession()
            currentSession = session
            var lastEventId: String? = null
            var attempts = 0
            while (isActive) {
                try {
                    val outcome = conversationRepository.openChatStream(request, lastEventId) { event ->
                        // 流事件在 IO 线程到达：派发回主线程后再改状态，与同步事件串行化
                        viewModelScope.launch(Dispatchers.Main.immediate) {
                            handleStreamEvent(event, session, expectedParentId)
                        }
                    }
                    if (outcome.reachedEnd) break
                    // 流断在半路：按契约带 Last-Event-ID 续传
                    lastEventId = outcome.lastEventId ?: break
                } catch (e: CancellationException) {
                    throw e
                } catch (e: ApiException) {
                    // 业务错误（409 会话锁等）：中文说明原样上屏
                    session.markFailed(e.message)
                    // 流异常收尾：在途确认置为已停止，不留可答的卡
                    session.markPendingConfirmsStopped()
                    endFollowSpeech(cancelled = true)
                    flushNow(session)
                    // 发送/生成失败的信号（乐观用户消息已在下方回滚）
                    streamEndedDuringSend = true
                    // 先清流式态再发信号：Main.immediate 上 launch 内联执行，
                    // 通话的挂起补发在信号到达时就发起，先清才不会再次撞上忙判定
                    _uiState.update {
                        it.copy(actionError = ChatUiError.Raw(e.message), isStreaming = false, streamStartedAtMs = 0)
                    }
                    viewModelScope.launch { emitStreamFinished(failed = true) }
                    scheduleUsageRefreshAfterGeneration()
                    if (request is ChatStreamRequest.Send) rollbackOptimisticUserMessage()
                    rebuild()
                    return@launch
                } catch (e: IOException) {
                    attempts++
                    if (attempts > MAX_STREAM_RESUME) {
                        session.markFailed(STREAM_INTERRUPTED_KEY)
                        // 续传耗尽按流异常收尾：在途确认置为已停止，不留可答的卡
                        session.markPendingConfirmsStopped()
                        endFollowSpeech(cancelled = true)
                        flushNow(session)
                        // 续传放弃按流失败收尾
                        streamEndedDuringSend = true
                        // 先清流式态再发信号（理由同上：挂起补发不能撞忙判定）
                        _uiState.update {
                            it.copy(actionError = ChatUiError.StreamInterrupted, isStreaming = false, streamStartedAtMs = 0)
                        }
                        viewModelScope.launch { emitStreamFinished(failed = true) }
                        scheduleUsageRefreshAfterGeneration()
                        // 放弃续传且没拿到助手消息 ID：回滚乐观消息
                        if (session.messageId == null && request is ChatStreamRequest.Send) {
                            rollbackOptimisticUserMessage()
                        }
                        rebuild()
                        return@launch
                    }
                    delay(attempts * 1_000L)
                }
            }
            finishStream(session)
        }
    }

    /**
     * 接入进行中的回答（重新进入会话/断网重连后）：历史里已有这条助手消息
     * （状态 generating），父节点沿用落库值；失败不打断浏览，消息保持服务端状态。
     * 接入路径重放出的 confirm.required 登记成只读确认态：另一台设备可能已经
     * 回答，本机只展示提示、不重复弹确认（F6 旁观口径）。
     */
    private fun attachToGeneratingMessage() {
        if (_uiState.value.isStreaming) return
        val generating = messages.value.firstOrNull {
            it.role == MessageRole.ASSISTANT && it.status == MessageStatus.GENERATING
        } ?: return
        currentStreamParentId = generating.parentMessageId
        currentStreamingAssistantId = null
        currentSession = null
        // 接入路径的状态行秒数按本机接入时刻起算，不受两端时钟偏差影响
        _uiState.update { it.copy(isStreaming = true, streamStartedAtMs = System.currentTimeMillis()) }

        streamJob = viewModelScope.launch {
            val session = ChatStreamSession(confirmReadonly = true)
            currentSession = session
            var lastEventId: String? = null
            var attempts = 0
            while (isActive) {
                try {
                    val outcome = conversationRepository.openChatStream(
                        ChatStreamRequest.Attach(conversationId, generating.id),
                        lastEventId,
                    ) { event ->
                        viewModelScope.launch(Dispatchers.Main.immediate) {
                            handleStreamEvent(event, session, expectedParentId = null)
                        }
                    }
                    if (outcome.reachedEnd) break
                    lastEventId = outcome.lastEventId ?: break
                } catch (e: CancellationException) {
                    throw e
                } catch (e: ApiException) {
                    // 接入失败（如消息流不可用）：不弹错误，保留服务端落库状态，
                    // 生成结束会经同步事件或下次刷新对账
                    // 流异常收尾：在途的只读确认也置为终态，不留可答的卡
                    session.markPendingConfirmsStopped()
                    endFollowSpeech(cancelled = true)
                    // 接入流收尾也要发流结束信号：通话里可能正挂着等收尾的补发，
                    // 不发就会永远等不到（先清流式态，理由同 finishStream）
                    _uiState.update { it.copy(isStreaming = false, streamStartedAtMs = 0) }
                    viewModelScope.launch { emitStreamFinished(failed = true) }
                    scheduleUsageRefreshAfterGeneration()
                    flushNow(session)
                    rebuild()
                    return@launch
                } catch (e: IOException) {
                    attempts++
                    if (attempts > MAX_STREAM_RESUME) {
                        // 续传耗尽按流异常收尾：在途的只读确认也置为终态，不留可答的卡
                        session.markPendingConfirmsStopped()
                        endFollowSpeech(cancelled = true)
                        // 续传耗尽同样要给通话补流结束信号（理由同上）
                        _uiState.update { it.copy(isStreaming = false, streamStartedAtMs = 0) }
                        viewModelScope.launch { emitStreamFinished(failed = true) }
                        scheduleUsageRefreshAfterGeneration()
                        flushNow(session)
                        rebuild()
                        return@launch
                    }
                    delay(attempts * 1_000L)
                }
            }
            finishStream(session)
        }
    }

    private fun handleStreamEvent(event: ChatEvent, session: ChatStreamSession, expectedParentId: String?) {
        when (event) {
            is ChatEvent.MessageStart -> {
                session.apply(event)
                currentStreamingAssistantId = event.messageId
                // 父节点一律取实时值：临时 ID 可能已被同步事件换成真实 ID（P0），
                // 不能用过期的捕获参数覆盖；接入场景消息可能已在历史里，去重合并
                messages.update { list ->
                    val snap = session.snapshot(conversationId).copy(parentMessageId = currentStreamParentId)
                    if (list.any { it.id == snap.id }) {
                        list.map { if (it.id == snap.id) snap else it }
                    } else {
                        list + snap
                    }
                }
                rebuild(targetLeafId = event.messageId)
                // 通话接线：回合开始的信号（CallSession 据此确认增量归属本轮）
                _callSignals.tryEmit(CallStreamSignal.ReplyStarted)
                // 边生成边朗读（N6 前半）：只读正文增量，折算逻辑不动；
                // 通话期间以通话为准强制跟随，但仅当通话确认这条流归属本轮
                // （打断后晚到的 MessageStart 不得再触发朗读），设置本身不改
                if (autoReadEnabled.value || _callSession.value?.followSpeechExpected == true) {
                    beginFollowSpeech(event.messageId)
                }
            }
            is ChatEvent.ThinkingDelta -> {
                session.apply(event)
                scheduleFlush(session)
            }
            is ChatEvent.MessageDelta -> {
                session.apply(event)
                // 通话接线：正文增量转发给通话状态机（字幕与思考→播报轮替）
                _callSignals.tryEmit(CallStreamSignal.ReplyDelta(event.delta))
                // 工具调用期间没有正文增量，天然不朗读（N6：停顿不朗读）
                feedFollowSpeech(event.delta)
                scheduleFlush(session)
            }
            is ChatEvent.MessageDone, is ChatEvent.ErrorEvent,
            is ChatEvent.Usage, is ChatEvent.ToolCall, is ChatEvent.ToolResult,
            is ChatEvent.ConfirmRequired,
            is ChatEvent.KnowledgeHit,
            -> {
                session.apply(event)
                flushNow(session)
            }
            // attachment.status 针对的是携带附件的用户消息，不走助手草稿折算器
            is ChatEvent.AttachmentStatus -> applyAttachmentStatus(event)
            else -> session.apply(event)
        }
    }

    /** 增量节流：短时间多次 delta 合并为一次状态重组，长回答不卡顿、不闪烁 */
    private fun scheduleFlush(session: ChatStreamSession) {
        val now = System.currentTimeMillis()
        if (now - lastFlushAt >= FLUSH_INTERVAL_MS) {
            flushNow(session)
        } else if (!flushScheduled) {
            flushScheduled = true
            viewModelScope.launch {
                delay(FLUSH_INTERVAL_MS - (System.currentTimeMillis() - lastFlushAt).coerceAtLeast(0))
                flushScheduled = false
                if (_uiState.value.isStreaming) flushNow(session)
            }
        }
    }

    private fun flushNow(session: ChatStreamSession) {
        lastFlushAt = System.currentTimeMillis()
        val snap = session.snapshot(conversationId)
        if (snap.id.isEmpty()) return
        val parent = currentStreamParentId
        messages.update { list ->
            list.map { if (it.id == snap.id) snap.copy(parentMessageId = parent) else it }
        }
        _uiState.update { st ->
            st.copy(path = st.path.map { if (it.id == snap.id) snap.copy(parentMessageId = parent) else it })
        }
    }

    // ---- attachment.status：文档附件提取结果写回用户消息 ----

    /**
     * 按 message_id 找到本地用户消息就地更新文件卡片的读取状态；消息尚未落地
     * （乐观消息还挂着临时 ID）时暂存，等同步事件/对账换回真实 ID 后补挂。
     */
    private fun applyAttachmentStatus(event: ChatEvent.AttachmentStatus) {
        if (messages.value.none { it.id == event.messageId }) {
            pendingAttachmentStatuses[event.messageId] = event.statuses
            return
        }
        pendingAttachmentStatuses.remove(event.messageId)
        updateMessageAttachments(event.messageId, event.statuses)
    }

    /** 消息落地后补挂暂存的附件提取状态（attachment.status 先到、消息后到的兜底） */
    private fun consumePendingAttachmentStatus(messageId: String) {
        val pending = pendingAttachmentStatuses.remove(messageId) ?: return
        updateMessageAttachments(messageId, pending)
    }

    /** 就地更新一条消息的附件（按 file_id 覆盖），消息列表与当前展示路径同步改 */
    private fun updateMessageAttachments(messageId: String, updates: List<AttachmentStatusUpdate>) {
        messages.update { list ->
            list.map { if (it.id == messageId) it.withAttachmentStatuses(updates) else it }
        }
        _uiState.update { st ->
            st.copy(path = st.path.map { if (it.id == messageId) it.withAttachmentStatuses(updates) else it })
        }
    }

    /** 通话接线：流收尾信号（通话状态机据此判定本轮思考/播报结束） */
    private fun emitStreamFinished(failed: Boolean) {
        _callSignals.tryEmit(CallStreamSignal.ReplyFinished(failed = failed))
    }

    private fun finishStream(session: ChatStreamSession) {
        val failed = session.status == MessageStatus.FAILED
        // send() 同步跑完整条流时（测试调度器/极快回包），send 后据此判断已发送
        streamEndedDuringSend = true
        currentStreamingAssistantId = null
        // 流收尾（含停止后的 cancelled）把在途确认置为已停止：不留可答的卡
        session.markPendingConfirmsStopped()
        // 先清流式态再发流收尾信号：Main.immediate 上 launch 内联执行，信号会在
        // 本函数返回前就到通话状态机；通话可能正挂着等收尾补发的文字，先清
        // isStreaming 才能让补发绕过 send() 的忙判定，否则永远卡在「思考中」
        _uiState.update { it.copy(isStreaming = false, streamStartedAtMs = 0) }
        // 通话接线：流收尾信号必须排在已排队的事件处理器之后，否则 ReplyFinished
        // 会先于正文增量到达，通话状态机会把空字幕当播报完成
        viewModelScope.launch { emitStreamFinished(failed = failed) }
        // 每轮生成结束（含接入的生成）：65 秒后刷新费用行（对账周期后回填金额）
        scheduleUsageRefreshAfterGeneration()
        // 生成结束：正常结束把剩余文字读完；被停止/失败则不再读。
        // 事件处理器与本收尾都排在 Main 队列里（事件先入队），顺延一格保证
        // 读到的 session 状态与跟随缓冲已经是全部增量处理完的样子
        viewModelScope.launch {
            endFollowSpeech(
                cancelled = session.status == MessageStatus.FAILED ||
                    session.finishReason == FinishReason.CANCELLED,
            )
        }
        flushNow(session)
        rebuild()
        // 失败态不能被对账覆盖（服务端此刻可能是 generating 快照）；成功才对账
        if (!failed) reconcileAfterStream()
    }

    /**
     * 流结束后与服务端对账：把乐观用户消息换成服务端真实 ID（并重指其子节点），
     * 补齐缺失的消息。本地已终止（失败/停止）的消息不被服务端 generating 快照覆盖。
     */
    private fun reconcileAfterStream() {
        viewModelScope.launch {
            val page = conversationRepository.listMessages(conversationId, null, PAGE_SIZE).getOrNull() ?: return@launch
            var list = messages.value
            for (m in page.messages) {
                val existing = list.firstOrNull { it.id == m.id }
                list = if (existing == null) {
                    val temp = pendingUserTempId
                    val tempMsg = temp?.let { id -> list.firstOrNull { it.id == id } }
                    if (tempMsg != null && tempMsg.content == m.content) {
                        pendingUserTempId = null
                        list.map {
                            when {
                                it.id == tempMsg.id -> m
                                it.parentMessageId == tempMsg.id -> it.copy(parentMessageId = m.id)
                                else -> it
                            }
                        } + m
                    } else {
                        list + m
                    }
                } else {
                    // 失败/停止的本地状态保持不动
                    if (existing.status == MessageStatus.FAILED || existing.status == MessageStatus.STOPPED) list
                    else list.map { if (it.id == m.id) m else it }
                }
            }
            messages.update { list }
            rebuild()
            // 本轮生成的成片（生图/生视频挂回附件）随对账消息一起登记下载
            // （对账是同步路径：failed 行不重试）
            registerMedia(page.messages, retryFailed = false)
            // 收尾兜底：对账把乐观消息换成真实 ID 后，补挂 attachment.status 暂存结果；
            // 正常情况下落库消息已带状态，这里只是幂等覆盖
            val ids = list.mapTo(mutableSetOf()) { it.id }
            for (id in pendingAttachmentStatuses.keys.toList()) {
                if (id in ids) consumePendingAttachmentStatus(id)
            }
        }
    }

    // ---- 停止 / 重新生成 / 反馈 / 删除 ----

    fun stop() {
        // 点「停止生成」同时停止朗读（N6）
        endFollowSpeech(cancelled = true)
        // 在途的敏感操作确认先置为已停止（服务端语义是按拒绝收口）：不等流的
        // cancelled 尾巴，卡片立即收起按钮
        currentSession?.let { session ->
            session.markPendingConfirmsStopped()
            flushNow(session)
        }
        viewModelScope.launch {
            conversationRepository.stopGeneration(conversationId)
                .onFailure { e -> _uiState.update { it.copy(actionError = ChatUiError.Raw(e.message.orEmpty())) } }
            // 停止后事件流会以 cancelled 的 message.done 收尾，UI 状态由流处理
        }
    }

    /**
     * F6：回答敏感操作确认。回答结果回写该工具调用的确认态（不只是组件本地），
     * 停止生成、流收尾看到的才是同一份状态。409（已回答过）/404（已超时或
     * 生成已结束）按「已失效」收起按钮；其余失败写后端中文说明、保持可重试。
     */
    fun answerConfirm(callId: String, approve: Boolean) {
        val session = currentSession ?: return
        val confirm = session.findToolCall(callId)?.confirm ?: return
        // 只对待确认的可回答卡生效：在途提交、已回答、已失效、已停止与只读卡
        // （旁观接入）的点击一律忽略，天然防连点
        if (confirm.status != ToolCallConfirmStatus.PENDING || confirm.readonly || confirm.submitting) return
        session.updateToolCall(callId) { it.withConfirmUpdated { st -> st.copy(submitting = true, error = null) } }
        flushNow(session)
        viewModelScope.launch {
            conversationRepository.confirmToolCall(conversationId, callId, approve)
                .onSuccess {
                    session.updateToolCall(callId) {
                        it.withConfirmUpdated { st ->
                            st.copy(
                                status = ToolCallConfirmStatus.ANSWERED,
                                approved = approve,
                                submitting = false,
                                error = null,
                            )
                        }
                    }
                    flushNow(session)
                }
                .onFailure { e ->
                    if (e is ApiException && (e.httpStatus == 409 || e.httpStatus == 404)) {
                        // 重复回答或确认已超时/生成已结束：统一按失效展示，不再可答
                        session.updateToolCall(callId) {
                            it.withConfirmUpdated { st ->
                                st.copy(status = ToolCallConfirmStatus.INVALID, submitting = false, error = null)
                            }
                        }
                    } else {
                        // 其余失败不改回答状态：错误说明回写确认态，按钮保留可重试
                        val detail = (e as? ApiException)?.message ?: FallbackText.requestFailed
                        session.updateToolCall(callId) {
                            it.withConfirmUpdated { st -> st.copy(submitting = false, error = detail) }
                        }
                    }
                    flushNow(session)
                }
        }
    }

    /**
     * 子 agent 任务的敏感操作确认卡（task_confirm）：批准 / 拒绝调对话模块既有
     * 的确认接口——路径里的会话 ID 用**卡片里的 conversation_id**（待确认调用
     * 所在的无头会话，不是消息所在的发起对话）。请求期间按钮禁用；成功后本地
     * 置已回答（只读），随后服务端回写卡片并广播 message.updated，整条替换后
     * 以消息为准。按业务码区分失败：409/11520 已被回答、409/11524 已超时、
     * 404 已失效——三种都变只读；其余失败显示后端中文说明、按钮保留可重试。
     */
    fun answerTaskConfirm(messageId: String, card: com.poachedegg.agentmate.model.MessageCard, approve: Boolean) {
        // 只对待确认的可答卡生效：只读态与在途提交的点击一律忽略，天然防连点
        if (isTaskConfirmReadonly(card, _uiState.value.taskConfirmCards[messageId])) return
        val ui = _uiState.value.taskConfirmCards[messageId]
        if (ui?.busy == true) return
        val confirmConversationId = card.conversationId ?: return
        val callId = card.callId ?: return
        _uiState.update {
            it.copy(taskConfirmCards = it.taskConfirmCards + (messageId to TaskConfirmCardUi(busy = true)))
        }
        viewModelScope.launch {
            conversationRepository.confirmToolCall(confirmConversationId, callId, approve)
                .onSuccess {
                    _uiState.update {
                        it.copy(
                            taskConfirmCards =
                            it.taskConfirmCards + (messageId to TaskConfirmCardUi(answered = approve)),
                        )
                    }
                }
                .onFailure { e ->
                    val apiException = e as? ApiException
                    val invalid = apiException?.let { taskConfirmInvalidOnFailure(it.businessCode, it.httpStatus) }
                    if (invalid != null) {
                        _uiState.update {
                            it.copy(
                                taskConfirmCards =
                                it.taskConfirmCards + (messageId to TaskConfirmCardUi(invalid = invalid)),
                            )
                        }
                    } else {
                        val detail = apiException?.message ?: FallbackText.requestFailed
                        _uiState.update {
                            it.copy(
                                taskConfirmCards =
                                it.taskConfirmCards + (messageId to TaskConfirmCardUi(error = detail)),
                            )
                        }
                    }
                }
        }
    }

    /** 重新生成：新建同父兄弟分支并自动切换（生成中禁止） */
    fun regenerate(messageId: String) {
        val s = _uiState.value
        if (s.isStreaming) return
        // 离线只读（离线缓存）：重新生成需要网络，离线时入口拦下
        if (s.isOffline) return
        if (s.serverGenerating) {
            _uiState.update { it.copy(actionError = ChatUiError.GenerationLock) }
            return
        }
        // 消息被重新生成时停止朗读（验收项）；开关开着的话新一轮会重新跟随
        if (_speech.value.messageId == messageId) stopSpeech()
        val target = messages.value.firstOrNull { it.id == messageId } ?: return
        startStream(
            ChatStreamRequest.Regenerate(conversationId = conversationId, messageId = messageId),
            expectedParentId = target.parentMessageId,
        )
    }

    /** 点赞/点踩；再点一次撤销（rating=none） */
    fun rate(messageId: String, rating: FeedbackRating) {
        val target = messages.value.firstOrNull { it.id == messageId } ?: return
        val newRating = if (target.rating == rating) FeedbackRating.NONE else rating
        viewModelScope.launch {
            conversationRepository.rateMessage(messageId, newRating)
                .onSuccess {
                    messages.update { list ->
                        list.map { if (it.id == messageId) it.copy(rating = newRating) else it }
                    }
                    _uiState.update { st ->
                        st.copy(path = st.path.map { m -> if (m.id == messageId) m.copy(rating = newRating) else m })
                    }
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = ChatUiError.Raw(e.message.orEmpty())) } }
        }
    }

    /** E1：删除消息及其全部后代 */
    fun deleteMessage(messageId: String) {
        viewModelScope.launch {
            conversationRepository.deleteMessage(messageId)
                .onSuccess {
                    val tree = treeOf()
                    val removed = MessageTree.collectSubtree(tree, messageId)
                    // 消息被删除时停止朗读（验收项）
                    if (_speech.value.messageId in removed) stopSpeech()
                    messages.update { list -> list.filterNot { it.id in removed } }
                    rebuild()
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = ChatUiError.Raw(e.message.orEmpty())) } }
        }
    }

    // ---- 运行轨迹弹层（调试模式）：点开才请求，按消息缓存，收起再开不重复请求 ----

    /** 打开一条消息的运行轨迹；离线只读与调试关闭时是空操作（入口也不显示） */
    fun openTrace(messageId: String) {
        val s = _uiState.value
        // 离线只读（离线缓存）：轨迹接口需要网络，离线时不发请求也不打开弹层
        if (s.isOffline) return
        // 双保险：调试关闭时入口本就隐藏，误触也不发请求
        if (!s.debugMode) return
        if (_traceState.value.messageId == messageId) return
        if (traceCache.containsKey(messageId)) {
            // 缓存命中（含 404 缓存成 null）：直接呈现，不发请求
            val cached = traceCache[messageId]
            _traceState.value = MessageTraceUiState(
                messageId = messageId,
                trace = cached,
                notFound = cached == null,
            )
        } else {
            _traceState.value = MessageTraceUiState(messageId = messageId)
            fetchTrace(messageId)
        }
    }

    /** 收起弹层（缓存保留，再次打开同一消息不重复请求） */
    fun dismissTrace() {
        _traceState.value = MessageTraceUiState()
    }

    /** 失败重试（404 按「没有轨迹」呈现，不提供重试） */
    fun retryTrace() {
        val messageId = _traceState.value.messageId ?: return
        if (_traceState.value.loading) return
        if (_uiState.value.isOffline) return
        fetchTrace(messageId)
    }

    private fun fetchTrace(messageId: String) {
        _traceState.update { it.copy(loading = true, notFound = false, error = null, trace = null) }
        viewModelScope.launch {
            conversationRepository.messageTrace(conversationId, messageId)
                .onSuccess { dto ->
                    traceCache[messageId] = dto
                    if (_traceState.value.messageId == messageId) {
                        _traceState.update {
                            it.copy(loading = false, notFound = false, error = null, trace = dto)
                        }
                    }
                }
                .onFailure { e ->
                    // 404（调试模式当时没开 / 未记录 / 消息不可见）按「没有轨迹」呈现并缓存结论
                    val notFound = e is ApiException && e.httpStatus == 404
                    if (notFound) traceCache[messageId] = null
                    if (_traceState.value.messageId == messageId) {
                        _traceState.update {
                            if (notFound) {
                                it.copy(loading = false, notFound = true, error = null)
                            } else {
                                it.copy(loading = false, error = e.message.orEmpty())
                            }
                        }
                    }
                }
        }
    }

    /**
     * 导出会话为 Word（S15）：仓库层负责下载落盘与文件名解析，这里只做
     * 状态翻转（生成期间禁用菜单项）与结果事件（成功交系统分享面板，
     * 失败按类就地提示；成功不弹提示——分享面板本身就是反馈）。
     * 主对话与普通会话都走本入口。
     */
    fun exportWord(exportDir: java.io.File) {
        if (_uiState.value.exporting || _uiState.value.isStreaming) return
        val title = _uiState.value.conversation?.title
        _uiState.update { it.copy(exporting = true) }
        viewModelScope.launch {
            try {
                conversationRepository.exportConversationWord(conversationId, exportDir, title)
                    .onSuccess { file -> _events.tryEmit(ChatUiEvent.WordExported(file)) }
                    .onFailure { e -> emitExportFailure(e) }
            } finally {
                _uiState.update { it.copy(exporting = false) }
            }
        }
    }

    /** 导出失败的归类：404 与本地读超时有专属文案，其余透传后端中文说明 */
    private fun emitExportFailure(e: Throwable) {
        if (e is kotlinx.coroutines.CancellationException) throw e
        val kind = when {
            e is ApiException && e.httpStatus == 404 -> WordExportFailure.NOT_FOUND
            e is java.net.SocketTimeoutException -> WordExportFailure.TIMEOUT
            else -> WordExportFailure.OTHER
        }
        _events.tryEmit(ChatUiEvent.WordExportFailed(kind, e.message))
    }

    // ---- 图片附件（N1）：字节已由界面层压缩，这里只负责上传与待发列表 ----

    /**
     * 界面压缩完成后回调：登记待发送图片并上传。
     * [mime] 是字节的真实类型（选图经压缩固定是 JPEG，手绘白板导出的是 PNG）：
     * 服务端会嗅探文件内容并与声明的类型比对，声明不符会被拒绝。
     */
    fun onImageBytesReady(bytes: ByteArray, mime: String = "image/jpeg") {
        if (bytes.size > MAX_IMAGE_BYTES) {
            _uiState.update { it.copy(actionError = ChatUiError.TooManyImages) }
            return
        }
        val ext = if (mime == "image/png") "png" else "jpg"
        val key = "img-" + UUID.randomUUID()
        _uiState.update { it.copy(pendingImages = it.pendingImages + PendingImage(key, null)) }
        viewModelScope.launch {
            conversationRepository.uploadImage(bytes, "image_${System.currentTimeMillis()}.$ext", mime)
                .onSuccess { fileId ->
                    _uiState.update { st ->
                        st.copy(pendingImages = st.pendingImages.map {
                            if (it.localId == key) it.copy(fileId = fileId) else it
                        })
                    }
                }
                .onFailure { e ->
                    removePending(key)
                    _uiState.update { it.copy(actionError = uploadActionErrorOf(e)) }
                }
        }
    }

    fun removePendingImage(localId: String) {
        removePending(localId)
    }

    private fun removePending(localId: String) {
        _uiState.update { st -> st.copy(pendingImages = st.pendingImages.filterNot { it.localId == localId }) }
    }

    // ---- 文档附件（N2）：数量/大小/类型预判在本地做，超限不发请求 ----

    /**
     * 选择器返回后按文件元数据预判（11517/11518/11519 的本地口径）：
     * 拒绝时置行内错误并返回 null，界面据此不读文件内容；
     * 接受时登记待发送 chip（上传中态）并返回 localId 供界面回传字节。
     */
    fun onDocumentPicked(fileName: String, sizeBytes: Long): String? {
        val reason = when {
            isDocumentCountExceeded(_uiState.value.pendingDocuments.size) -> ChatUiError.TooManyDocuments
            isDocumentTooLarge(sizeBytes) -> ChatUiError.DocumentTooLarge
            // 选择器可能不认 text/markdown：选中后再按扩展名兜底校验一次
            !isSupportedDocument(fileName) -> ChatUiError.UnsupportedDocument
            else -> null
        }
        if (reason != null) {
            _uiState.update { it.copy(actionError = reason) }
            return null
        }
        val key = "doc-" + UUID.randomUUID()
        _uiState.update {
            it.copy(pendingDocuments = it.pendingDocuments + PendingDocument(key, fileName, sizeBytes))
        }
        return key
    }

    /** 界面读完文件字节后回调：开始上传；读取失败把 chip 置为失败可重试 */
    fun onDocumentBytesReady(localId: String, bytes: ByteArray?) {
        if (bytes == null) {
            markDocumentUploadFailed(localId)
            return
        }
        pendingDocumentBytes[localId] = bytes
        uploadDocument(localId)
    }

    /** 上传失败后的重试入口：字节缓存还在，不必重选文件 */
    fun retryDocumentUpload(localId: String) {
        uploadDocument(localId)
    }

    private fun uploadDocument(localId: String) {
        val doc = _uiState.value.pendingDocuments.firstOrNull { it.localId == localId } ?: return
        val bytes = pendingDocumentBytes[localId] ?: return
        viewModelScope.launch {
            conversationRepository.uploadDocument(bytes, doc.fileName, documentMimeType(doc.fileName))
                .onSuccess { fileId ->
                    _uiState.update { st ->
                        st.copy(pendingDocuments = st.pendingDocuments.map {
                            if (it.localId == localId) it.copy(fileId = fileId, uploadFailed = false) else it
                        })
                    }
                }
                .onFailure { e ->
                    if ((e as? ApiException)?.isStorageQuotaExceeded() == true) {
                        // 存储超限是确定性失败：待发送 chip 直接移除（不置可重试态），引导去清理
                        removePendingDocument(localId)
                    } else {
                        markDocumentUploadFailed(localId)
                    }
                    _uiState.update { it.copy(actionError = uploadActionErrorOf(e)) }
                }
        }
    }

    /** 上传失败的行内错误归类：存储超限单独成类（界面带「去清理」引导），其余原样透传 */
    private fun uploadActionErrorOf(e: Throwable): ChatUiError {
        if (e is ApiException && e.isStorageQuotaExceeded()) {
            return ChatUiError.StorageQuota(e.message)
        }
        return ChatUiError.Raw(e.message.orEmpty())
    }

    fun removePendingDocument(localId: String) {
        pendingDocumentBytes.remove(localId)
        _uiState.update { st -> st.copy(pendingDocuments = st.pendingDocuments.filterNot { it.localId == localId }) }
    }

    private fun markDocumentUploadFailed(localId: String) {
        _uiState.update { st ->
            st.copy(pendingDocuments = st.pendingDocuments.map {
                if (it.localId == localId) it.copy(uploadFailed = true) else it
            })
        }
    }

    /** 历史附件的预签名地址（Coil 直接用它加载） */
    fun ensureAttachmentUrl(fileId: String) {
        if (_uiState.value.attachmentUrls.containsKey(fileId)) return
        viewModelScope.launch {
            conversationRepository.presignedUrl(fileId).onSuccess { url ->
                _uiState.update { it.copy(attachmentUrls = it.attachmentUrls + (fileId to url)) }
            }
        }
    }

    // ---- 智能体切换（E4 / N3） ----

    fun ensureAgentsLoaded() {
        if (_agents.value.isNotEmpty()) return
        viewModelScope.launch {
            agentRepository.listAgents().onSuccess { agents ->
                _agents.value = agents
                cacheWidgetSuggestions()
            }
        }
    }

    /**
     * 把主对话智能体的推荐问题写进小组件缓存（桌面「问智能体」小组件刷新时
     * 读取）。只在本页是主对话时写；拿不到（非主对话 / 智能体不在列表里）
     * 不动缓存——小组件保留上次内容。
     */
    private fun cacheWidgetSuggestions() {
        val conversation = _uiState.value.conversation ?: return
        if (!isMainConversation(conversationId, mainConversationCache.conversationId)) return
        val agent = _agents.value.firstOrNull { it.id == conversation.agentId } ?: return
        viewModelScope.launch {
            widgetSuggestionCache.write(
                com.poachedegg.agentmate.widgets.selectWidgetSuggestions(agent.suggestedQuestions),
            )
        }
    }

    /** 会话内切换智能体；生成中由服务端 409 拒绝，说明原样上屏 */
    fun switchAgent(agentId: String) {
        viewModelScope.launch {
            conversationRepository.updateConversation(conversationId, agentId = agentId)
                .onSuccess { c ->
                    _uiState.update { it.copy(conversation = c, declaredVariables = emptyList()) }
                    ensureAgentVariables()
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = ChatUiError.Raw(e.message.orEmpty())) } }
        }
    }

    // ---- 提示词变量（C2） ----

    /** 打开变量对话框前取智能体声明的变量名 */
    fun ensureAgentVariables() {
        if (_uiState.value.declaredVariables.isNotEmpty()) return
        val agentId = _uiState.value.conversation?.agentId ?: return
        viewModelScope.launch {
            agentRepository.getAgent(agentId).onSuccess { agent ->
                _uiState.update { it.copy(declaredVariables = agent.variables) }
            }
        }
    }

    /** 整体替换会话提示词变量（含空对象 = 全部清空） */
    fun updateVariables(values: Map<String, String>) {
        viewModelScope.launch {
            conversationRepository.updateConversation(conversationId, variables = values)
                .onSuccess { c -> _uiState.update { it.copy(conversation = c) } }
                .onFailure { e -> _uiState.update { it.copy(actionError = ChatUiError.Raw(e.message.orEmpty())) } }
        }
    }

    // ---- 会话费用汇总（B 费用行） ----

    /**
     * 拉取会话费用汇总：进入会话、每轮生成结束 65 秒后、回到前台各拉一次。
     * 失败静默（保留上次值 / 维持 null），序号防旧响应覆盖新请求。
     */
    fun refreshUsageSummary() {
        if (conversationId.isEmpty()) return
        // 离线（OfflineMode 或本页离线态）不发用量请求：离线时界面用「-」占位，
        // 不让失败把上一轮数值冲成 0
        if (offlineMode.active.value || _uiState.value.isOffline) return
        val seq = ++usageSummarySeq
        viewModelScope.launch {
            conversationRepository.usageSummary(conversationId)
                .onSuccess { summary ->
                    if (seq == usageSummarySeq) {
                        _uiState.update { it.copy(usageSummary = summary) }
                    }
                }
                // 拉取失败静默：不打扰对话（对账周期 60 秒后下次刷新自会回填）
                .onFailure { }
        }
    }

    /** 生成结束后延迟刷新：对账周期（60 秒）过后回填真实金额 */
    private fun scheduleUsageRefreshAfterGeneration() {
        viewModelScope.launch {
            delay(USAGE_REFRESH_DELAY_MS)
            refreshUsageSummary()
        }
    }

    // ---- 提醒卡片（T1 主对话）：完成 / 推迟走待办接口 ----

    /**
     * 提醒卡片的按钮动作。action 为契约值：complete → 完成待办；snooze_1h →
     * 推迟 60 分钟；snooze_tomorrow → 推迟到明天同一时刻（minutes 按设备时钟计算）。
     * 成功后卡片置灰并给轻提示；失败把后端中文说明透出。
     */
    fun onReminderAction(message: ChatMessage, action: String) {
        val card = message.card ?: return
        val taskId = card.taskId
        if (taskId.isNullOrBlank()) return
        val current = _uiState.value.reminderCards[message.id]
        if (current?.busy == true || current?.done == true) return
        _uiState.update {
            it.copy(reminderCards = it.reminderCards + (message.id to ReminderCardUi(busy = true)))
        }
        viewModelScope.launch {
            val result = when (action) {
                ReminderCardAction.COMPLETE -> todoRepository.complete(taskId).map { }
                ReminderCardAction.SNOOZE_1H -> todoRepository.snooze(taskId, SNOOZE_1H_MINUTES).map { }
                ReminderCardAction.SNOOZE_TOMORROW ->
                    todoRepository.snooze(taskId, minutesToTomorrowSameTime(java.time.LocalDateTime.now())).map { }
                else -> Result.success(Unit)
            }
            result.fold(
                onSuccess = {
                    _uiState.update {
                        it.copy(reminderCards = it.reminderCards + (message.id to ReminderCardUi(done = true)))
                    }
                    _events.tryEmit(ChatUiEvent.ReminderActionSucceeded(action))
                },
                onFailure = { e ->
                    _uiState.update {
                        it.copy(
                            reminderCards =
                                it.reminderCards + (message.id to ReminderCardUi(error = e.message.orEmpty())),
                        )
                    }
                },
            )
        }
    }

    /** 失败提示消失后清掉错误，按钮恢复可点（保持可重试） */
    fun clearReminderError(messageId: String) {
        val current = _uiState.value.reminderCards[messageId] ?: return
        if (current.error == null) return
        _uiState.update {
            it.copy(reminderCards = it.reminderCards + (messageId to current.copy(error = null)))
        }
    }

    // ---- 会话级记忆开关 ----

    /**
     * 切换「在本对话中使用记忆」：乐观更新立即生效，失败时回滚并把后端
     * 中文说明交给 Snackbar；成功发事件供界面提示。
     */
    fun setMemoryEnabled(enabled: Boolean) {
        val current = _uiState.value.conversation ?: return
        if (current.memoryEnabled == enabled) return
        _uiState.update { it.copy(conversation = current.copy(memoryEnabled = enabled)) }
        viewModelScope.launch {
            conversationRepository.updateConversation(conversationId, memoryEnabled = enabled)
                .onSuccess { c ->
                    _uiState.update { it.copy(conversation = c) }
                    _events.tryEmit(ChatUiEvent.MemoryEnabledChanged(enabled))
                }
                .onFailure { e ->
                    _uiState.update {
                        it.copy(
                            conversation = _uiState.value.conversation?.copy(memoryEnabled = current.memoryEnabled),
                            actionError = ChatUiError.Raw(e.message.orEmpty()),
                        )
                    }
                }
        }
    }

    // ---- 语音输入（G3）：按住说话，松开上传识别，文字追加进输入框 ----

    fun startVoiceInput() {
        if (_voiceInput.value.recording || _voiceInput.value.recognizing) return
        // 离线只读（离线缓存）：语音输入的结果是继续对话，离线时不可发起
        if (_uiState.value.isOffline) return
        pendingVoiceWav = null
        _voiceInput.value = VoiceInputUiState(recording = true)
        recorder.start()
    }

    /** 松开（或点按模式再点一下）结束录音并识别 */
    fun stopVoiceInput() {
        if (!_voiceInput.value.recording) return
        recorder.requestStop()
    }

    /** 识别失败后的重试：录音字节还在缓存里，不必重录 */
    fun retryVoiceRecognition() {
        val wav = pendingVoiceWav ?: return
        _voiceInput.update { it.copy(recognizeError = false) }
        transcribeVoice(wav)
    }

    /** 放弃失败的识别结果（清掉行内错误条） */
    fun dismissVoiceError() {
        pendingVoiceWav = null
        _voiceInput.update { it.copy(recognizeError = false) }
    }

    /** 把识别文字追加进输入框；已有内容且不以空白结尾时补一个空格 */
    fun appendDraft(text: String) {
        val trimmed = text.trim()
        if (trimmed.isEmpty()) return
        val current = _uiState.value.draft
        val joined = when {
            current.isEmpty() -> trimmed
            current.endsWith("\n") || current.endsWith(" ") -> current + trimmed
            else -> "$current $trimmed"
        }
        updateDraft(joined)
    }

    /** 录音结束（手动松开与 120 秒自动停止都走 recording 的 true→false 边沿） */
    private fun finalizeVoiceRecording() {
        viewModelScope.launch {
            _voiceInput.update { it.copy(recording = false, recognizing = true, level = 0f) }
            if (_voiceInput.value.durationMs >= CHAT_VOICE_MAX_DURATION_MS) {
                _events.tryEmit(ChatUiEvent.VoiceAutoStopped)
            }
            val segments = recorder.awaitResult()
            val wav = segments.firstOrNull()?.wav
            if (wav == null) {
                _voiceInput.update { it.copy(recognizing = false) }
                return@launch
            }
            pendingVoiceWav = wav
            transcribeVoice(wav)
        }
    }

    private fun transcribeVoice(wav: ByteArray) {
        _voiceInput.update { it.copy(recognizing = true, recognizeError = false) }
        viewModelScope.launch {
            voiceRepository.transcribe(wav, VOICE_INPUT_FILE_NAME).fold(
                onSuccess = { text ->
                    pendingVoiceWav = null
                    _voiceInput.update { it.copy(recognizing = false, recognizeError = false) }
                    appendDraft(text)
                },
                onFailure = { e ->
                    // 录音保留：行内错误条给重试入口，说明走后端中文消息
                    _voiceInput.update { it.copy(recognizing = false, recognizeError = true) }
                    _uiState.update { st -> st.copy(actionError = ChatUiError.Raw(e.message.orEmpty())) }
                },
            )
        }
    }

    /** 录音器与播放器的常驻收集：只改语音相关状态，不碰消息树 */
    private fun observeRecorder() {
        viewModelScope.launch {
            recorder.recording.collect { rec ->
                val finished = wasRecording && !rec
                wasRecording = rec
                if (finished) finalizeVoiceRecording()
            }
        }
        viewModelScope.launch {
            recorder.level.collect { level -> _voiceInput.update { it.copy(level = level) } }
        }
        viewModelScope.launch {
            recorder.totalDurationMs.collect { ms ->
                _voiceInput.update { it.copy(durationMs = ms) }
                // 双保险：maxSegments=1 的切段已兜底，这里按总时长再拦一次
                if (ms >= CHAT_VOICE_MAX_DURATION_MS && recorder.recording.value) recorder.requestStop()
            }
        }
    }

    // ---- 朗读（G4/N6 前半）：消息级朗读 + 边生成边朗读 ----

    /** 消息级朗读开关：正在读这条消息时再点是停止，否则从头读这条消息 */
    fun toggleSpeech(messageId: String) {
        if (_speech.value.messageId == messageId && speechPlayer.isActive) {
            stopSpeech()
            return
        }
        startSpeech(messageId)
    }

    fun pauseSpeech() = speechPlayer.pause()

    fun resumeSpeech() = speechPlayer.resume()

    fun stopSpeech() {
        followFeeder = null
        followMessageId = null
        speechPlayer.stop()
        _speech.value = SpeechUiState()
    }

    /** 切换「边生成边朗读」；关闭时顺带停掉进行中的跟随朗读，手动朗读不受影响 */
    fun setAutoReadEnabled(enabled: Boolean) {
        viewModelScope.launch { voiceSettings.setAutoReadEnabled(enabled) }
        if (!enabled) {
            val mid = followMessageId
            followFeeder = null
            followMessageId = null
            if (mid != null && _speech.value.messageId == mid) stopSpeech()
        }
    }

    private fun startSpeech(messageId: String) {
        speechPlayer.stop()
        followFeeder = null
        followMessageId = null
        val message = messages.value.firstOrNull { it.id == messageId } ?: return
        val sentences = SpeechText.splitIntoSentences(message.content)
        if (sentences.isEmpty()) {
            _uiState.update { it.copy(actionError = ChatUiError.SpeechEmpty) }
            return
        }
        _speech.value = SpeechUiState(messageId = messageId)
        sentences.forEach(speechPlayer::enqueue)
    }

    private fun beginFollowSpeech(messageId: String) {
        followFeeder = SpeechText.Feeder()
        followMessageId = messageId
        _speech.value = SpeechUiState(messageId = messageId)
    }

    private fun feedFollowSpeech(delta: String) {
        val feeder = followFeeder ?: return
        feeder.feed(delta).forEach(speechPlayer::enqueue)
    }

    /** 生成结束：正常结束把剩余文字读完；被停止/失败则终止朗读 */
    private fun endFollowSpeech(cancelled: Boolean) {
        val feeder = followFeeder ?: return
        followFeeder = null
        followMessageId = null
        if (cancelled) {
            stopSpeech()
            return
        }
        val rest = feeder.flush()
        if (rest.isEmpty() && !speechPlayer.isActive) {
            // 回复恰好在句界收尾且播放器已空闲：不会再有播放器状态事件来清
            // 「正在朗读」，不主动清状态这条会永远挂着；通话的播报收尾判定
            // 也依赖这个状态落定
            _speech.value = SpeechUiState()
        } else {
            rest.forEach(speechPlayer::enqueue)
        }
    }

    /** 播放器状态映射进界面状态；空闲且无跟随会话时清掉目标消息 */
    private fun observeSpeech() {
        viewModelScope.launch {
            speechPlayer.state.collect { st ->
                _speech.update { cur ->
                    when (st) {
                        is SpeechPlayer.State.Idle ->
                            // 句间间隙也是 Idle：句号保持不动，避免「第 N 句」闪烁
                            cur.copy(paused = false, messageId = cur.messageId.takeIf { followFeeder != null })
                        is SpeechPlayer.State.Speaking ->
                            cur.copy(sentenceIndex = st.sentenceIndex, paused = false)
                        is SpeechPlayer.State.Paused ->
                            cur.copy(sentenceIndex = st.sentenceIndex, paused = true)
                    }
                }
                // 通话中被暂停只有「音频焦点被抢」（来电/闹钟）一种来源：覆盖层
                // 没有暂停入口，等焦点回来续播会让助手长时间占着音频、与对话
                // 节奏脱节——按打断处理回聆听，不卡在「正在播报」
                if (st is SpeechPlayer.State.Paused) _callSession.value?.interrupt()
            }
        }
        viewModelScope.launch {
            speechPlayer.failures.collect { t ->
                // 合成失败（429/网络）不打断生成：给一条提示
                val error = if (t is ApiException) {
                    ChatUiError.Raw(t.message)
                } else {
                    ChatUiError.SpeechFailed
                }
                _uiState.update { it.copy(actionError = error) }
            }
        }
    }

    // ---- 语音通话（G5/N6 通话部分）：状态机在 media/CallSession，这里只接线 ----

    /**
     * 切换通话麦克风灵敏度：立即对通话的后续音频块生效，偏好异步落盘
     */
    fun setCallSensitivity(value: MicSensitivity) {
        _callSession.value?.setSensitivity(value)
        viewModelScope.launch { callSettings.setMicSensitivity(value) }
    }

    /**
     * 进入语音通话（麦克风权限由界面先申请）。通话期间「边生成边朗读」以
     * 通话为准强制跟随，设置本身不改，结束后自然还原。
     */
    fun startCall(callRecorder: VoiceRecorder = AudioRecorder(config = RecordingConfig(maxSegments = 1))) {
        if (_callSession.value != null) return
        // 进入通话先停掉进行中的消息朗读：外放的朗读声与录音同开，助手的声音
        // 会被当成用户发言送识别，也会盖过通话播报
        stopSpeech()
        val session = CallSession(
            parentScope = viewModelScope,
            port = callPort,
            transcriber = { wav ->
                voiceRepository.transcribe(wav, CALL_AUDIO_FILE_NAME).fold(
                    onSuccess = { Result.success(it) },
                    onFailure = { e ->
                        // 只有后端业务错误有可读的中文说明，透传给通话字幕；
                        // 网络等本地错误给空消息，界面回退到「没听清」的笼统文案
                        val detail = (e as? ApiException)?.message.orEmpty()
                        Result.failure(ApiException(businessCode = 0, message = detail, httpStatus = 0))
                    },
                )
            },
            recorder = callRecorder,
            router = callAudioRouter,
            sensitivity = callSensitivity.value,
        )
        _callSession.value = session
        session.start()
    }

    /** 通话已 end() 后摘掉引用，全屏覆盖层随之关闭 */
    fun dismissCall() {
        _callSession.value = null
    }

    override fun onCleared() {
        // 离开会话页：朗读停止、录音彻底释放（验收项）；通话还在则自动结束，
        // 停生成/朗读并还原通话音频路由（切换会话与离开页面同路）
        if (visibleConversation.currentId == conversationId) visibleConversation.currentId = null
        _callSession.value?.end()
        stopSpeech()
        recorder.release()
        super.onCleared()
    }

    // ---- 同步通道 ----

    private fun observeSync() {
        viewModelScope.launch {
            syncEventSource.events.collect { event ->
                when (event) {
                    is SyncEvent.ConversationUpdated -> {
                        if (event.conversationId != conversationId) return@collect
                        if (event.action == DELETED_ACTION) {
                            _events.tryEmit(ChatUiEvent.NavigateBack)
                        } else {
                            event.conversation?.let { c -> _uiState.update { it.copy(conversation = c) } }
                        }
                    }
                    is SyncEvent.MessageCreated -> {
                        if (event.message.conversationId == conversationId) integrateMessage(event.message)
                    }
                    // 系统追加的主动消息（T1）：正在看这个会话时把消息追加进消息流
                    // （按 parent_message_id 接在正确位置，流式生成中也能插入）；
                    // 横幅 / 系统通知由 AppViewModel 按会话可见性另行处理
                    is SyncEvent.MessageAppended -> {
                        if (event.message.conversationId == conversationId) integrateMessage(event.message)
                    }
                    // 已有消息被整条更新（生图 / 生视频完成挂回附件、task_confirm 卡
                    // 回写 resolution 置空 actions）：当前会话里就整条替换；不是当前
                    // 会话不打扰（列表刷新由会话列表层做）。整条替换后确认卡以消息为准，
                    // 本地提交的过渡态让位
                    is SyncEvent.MessageUpdated -> {
                        if (event.message.conversationId == conversationId) replaceUpdatedMessage(event.message)
                    }
                    // 子 agent 任务进度：task 卡的实时状态覆盖（快照 → 现状），整页事件
                    // 里带的步骤由任务详情页消费，这里只关心状态
                    is SyncEvent.AgentTaskProgress -> {
                        val status = com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus.fromWire(event.status)
                        _uiState.update { it.copy(taskCardStatuses = it.taskCardStatuses + (event.taskId to status)) }
                    }
                    // 智能体形象变更（agent.updated，载荷只有 agent_id）：本会话挂的
                    // 恰是这个智能体时重新拉取，就地换上头像地址与主题色（顶部智能体行用）
                    is SyncEvent.AgentUpdated -> {
                        val current = _uiState.value.conversation
                        if (current?.agent?.id == event.agentId) {
                            agentRepository.getAgent(event.agentId).onSuccess { agent ->
                                _uiState.update { st ->
                                    st.conversation
                                        ?.takeIf { it.agent.id == event.agentId }
                                        ?.let { c ->
                                            st.copy(
                                                conversation = c.copy(
                                                    agent = com.poachedegg.agentmate.model.AgentBrief(
                                                        id = agent.id,
                                                        name = agent.name,
                                                        avatarFileId = agent.avatarFileId,
                                                        avatarUrl = agent.avatarUrl,
                                                        themeColor = agent.themeColor,
                                                    ),
                                                ),
                                            )
                                        } ?: st
                                }
                            }
                        }
                    }
                    else -> Unit
                }
            }
        }
    }

    /** 收到其他设备/后台产生的消息：去重合并；是当前叶子的孩子时跟随延展 */
    private fun integrateMessage(msg: ChatMessage) {
        integrateMessageInternal(msg)
        // 消息落地（含乐观消息换真实 ID）后补挂先到的附件提取状态
        consumePendingAttachmentStatus(msg.id)
    }

    private fun integrateMessageInternal(msg: ChatMessage) {
        val exists = messages.value.any { it.id == msg.id }
        if (exists) {
            messages.update { list -> list.map { if (it.id == msg.id) msg else it } }
            rebuild()
            return
        }
        val temp = pendingUserTempId
        val tempMsg = temp?.let { id -> messages.value.firstOrNull { it.id == id } }
        if (msg.role == MessageRole.USER && tempMsg != null && tempMsg.content == msg.content) {
            // 本机乐观消息换成服务端真实 ID，子节点一并重指；
            // 流式助手的父节点捕获值同步改写（P0：否则助手消息会挂到已不存在的临时 ID 上）
            pendingUserTempId = null
            messages.update { list ->
                list.map {
                    when {
                        it.id == tempMsg.id -> msg
                        it.parentMessageId == tempMsg.id -> it.copy(parentMessageId = msg.id)
                        else -> it
                    }
                }
            }
            if (currentStreamParentId == tempMsg.id) currentStreamParentId = msg.id
            rebuild(targetLeafId = currentStreamingAssistantId ?: msg.id)
            return
        }
        messages.update { it + msg }
        val leaf = _uiState.value.path.lastOrNull()?.id
        rebuild(targetLeafId = if (msg.parentMessageId == leaf) msg.id else null)
    }

    /**
     * message.updated：树里已有的那条才整条替换（附件可能后到，服务端挂回
     * 生图 / 生视频产物）；没有这条消息就不动（新增走 created / appended），
     * 正在流式生成的那条也不动（流内增量拥有它，避免旧快照覆盖）。
     */
    private fun replaceUpdatedMessage(msg: ChatMessage) {
        if (msg.id == currentStreamingAssistantId) return
        if (messages.value.none { it.id == msg.id }) return
        messages.update { list -> list.map { if (it.id == msg.id) msg else it } }
        rebuild()
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    private fun newLocalId() = "local-" + UUID.randomUUID().toString()

    private companion object {
        const val PAGE_SIZE = 20

        /** 离线且无缓存时的失败说明（ErrorView 直接展示） */
        const val OFFLINE_NO_CACHE_MESSAGE = "当前离线，且没有可显示的缓存内容"

        /** 服务器繁忙（限流 / 5xx）且无缓存、自动重试进行中的失败说明（ErrorView 直接展示） */
        const val SERVER_BUSY_RETRYING_MESSAGE = "服务器繁忙，正在自动重试，请稍候"

        /** 自动重试用尽后的失败说明（ErrorView 直接展示，自带「重试」入口） */
        const val SERVER_BUSY_STALLED_MESSAGE = "服务器繁忙，请稍后重试"

        /** 服务器繁忙时的退避重试参数：1s 起、翻倍、30s 封顶、最多 6 次 */
        const val TRANSIENT_RETRY_BASE_DELAY_MS = 1000L
        const val TRANSIENT_RETRY_MAX_DELAY_MS = 30_000L
        const val TRANSIENT_RETRY_MAX_ATTEMPTS = 6
        const val MAX_IMAGES = 9
        const val MAX_IMAGE_BYTES = 4L * 1024 * 1024
        const val FLUSH_INTERVAL_MS = 80L
        const val MAX_STREAM_RESUME = 3
        const val DELETED_ACTION = "deleted"

        /** 与界面文案 chat_error_stream_interrupted 对应的稳定键 */
        const val STREAM_INTERRUPTED_KEY = "stream_interrupted"

        /** 语音识别接口的单段时长上限：对话语音输入到点自动收尾 */
        const val CHAT_VOICE_MAX_DURATION_MS = 120_000L

        /** 上传识别的音频文件名（WAV，服务端按文件头嗅探格式） */
        const val VOICE_INPUT_FILE_NAME = "voice-input.wav"

        /** 通话上传识别的音频文件名（WAV） */
        const val CALL_AUDIO_FILE_NAME = "voice-call.wav"

        /** 通话重试播报的朗读哨兵消息 ID：不匹配任何真实消息气泡 */
        const val CALL_RETRY_SPEECH_ID = "call-retry-speech"

        /** 每轮生成结束后延迟刷新费用行的间隔：对账周期 60 秒 + 缓冲（与网站端一致） */
        const val USAGE_REFRESH_DELAY_MS = 65_000L

        /** 「推迟 1 小时」的 minutes */
        const val SNOOZE_1H_MINUTES = 60
    }
}
