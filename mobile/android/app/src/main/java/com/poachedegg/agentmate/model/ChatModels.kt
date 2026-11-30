package com.poachedegg.agentmate.model

/**
 * 会话与消息的领域模型。建模原则：一条助手消息 = 推理过程 + 正文 +
 * 工具调用记录 + 引用 + 附件，为后续里程碑的附件、知识库命中、子任务进度留好字段。
 */

/** 智能体摘要（会话列表与对话页展示用） */
data class AgentBrief(
    val id: String,
    val name: String,
    val avatarFileId: String?,
    /** 头像的预签名临时展示地址（约 10 分钟有效），过期重新拉取会话即可刷新 */
    val avatarUrl: String? = null,
    /**
     * 主题色（#rrggbb，带井号）：跟随头像由服务端提取，头像描边 / 空心圆环用；
     * 无头像或提取失败时为 null（与完整智能体的 themeColor 同口径）
     */
    val themeColor: String? = null,
)

/** 会话 */
data class Conversation(
    val id: String,
    val agentId: String,
    val agent: AgentBrief,
    val title: String,
    val pinned: Boolean,
    val archived: Boolean,
    /** 最近一条消息的时间（ISO-8601 字符串），尚无消息时为 null */
    val lastMessageAt: String?,
    val createdAt: String,
    val updatedAt: String,
    /** 契约扩展（E3）：所属文件夹 ID，未归类为 null；等 openapi.yaml 收录后以契约为准 */
    val folderId: String? = null,
    /** 提示词变量取值（变量名到值）；没有变量时为空对象 */
    val variables: Map<String, String> = emptyMap(),
    /** 本对话是否使用记忆（会话级开关）；关闭后不参与抽取、不注入召回 */
    val memoryEnabled: Boolean = true,
    /** 是否为主对话（T1 主对话）：恒排列表第一，改标题/归档/移动/删除被服务端拒绝（422/11522） */
    val isMain: Boolean = false,
)

/** 文件夹（契约扩展 E3）：等 openapi.yaml 收录后以契约为准 */
data class Folder(
    val id: String,
    val name: String,
    val conversationCount: Int,
    val createdAt: String,
    val updatedAt: String,
)

/** 批量删除会话的结果（契约扩展 E2） */
data class BatchDeleteResult(
    val deleted: Int,
)

/** 消息角色 */
enum class MessageRole(val wire: String) {
    USER("user"),
    ASSISTANT("assistant");

    companion object {
        /** 未知取值兜底为助手（用户消息一定有 wire 值，防御脏数据） */
        fun fromWire(wire: String?): MessageRole =
            entries.firstOrNull { it.wire == wire } ?: ASSISTANT
    }
}

/** 消息状态 */
enum class MessageStatus(val wire: String) {
    GENERATING("generating"),
    COMPLETED("completed"),
    STOPPED("stopped"),
    FAILED("failed");

    companion object {
        /** 未知取值兜底为已完成，避免界面把历史消息误判成生成中 */
        fun fromWire(wire: String?): MessageStatus =
            entries.firstOrNull { it.wire == wire } ?: COMPLETED
    }
}

/** 一条工具调用记录；arguments 保留原始 JSON 串供展开查看 */
data class ToolCallRecord(
    val callId: String,
    val toolName: String,
    /** 工具入参 JSON 原文 */
    val argumentsJson: String,
    /** 是否成功；尚未返回时为 null（进行中） */
    val success: Boolean?,
    val resultSummary: String?,
    /**
     * 敏感操作确认态（F6）：confirm.required 登记后挂在调用记录上，
     * 回答/停止/收尾都改这同一份状态，tool.result 到达即清除、卡片收起成过程行。
     * 历史落库的 tool_calls 没有确认态（恒为 null），确认卡只出现在本机接收的流里。
     */
    val confirm: ToolCallConfirmState? = null,
)

/** 敏感操作确认的等待窗口：与服务端「最长等 5 分钟，超时按拒绝」对齐 */
const val CONFIRM_WINDOW_MS: Long = 5 * 60 * 1000

/** 敏感操作确认状态（规划书 F6） */
enum class ToolCallConfirmStatus {
    /** 等待用户回答（可答卡）；倒计时到 0 只收起按钮，状态本身由后端超时按拒绝收口 */
    PENDING,

    /** 已回答（approved 区分允许/拒绝） */
    ANSWERED,

    /** 已失效：接口回 409（重复回答）或 404（超时、生成已结束） */
    INVALID,

    /** 流被停止或异常收尾，本机不再可答 */
    STOPPED,
}

/**
 * 一次敏感操作确认的客户端状态。[requestedAtMs] 是 confirm.required 到达时刻
 * （倒计时起点，续传重放不覆盖）。[readonly] 为旁观接入（Attach 路径）：另一台
 * 设备可能已经回答，只展示提示不在本机重复弹确认。
 */
data class ToolCallConfirmState(
    val status: ToolCallConfirmStatus = ToolCallConfirmStatus.PENDING,
    /** ANSWERED 时的用户决定；其余状态为 null */
    val approved: Boolean? = null,
    val requestedAtMs: Long,
    val readonly: Boolean = false,
    /** 提交失败可重试的后端中文说明；成功或失效后清空 */
    val error: String? = null,
    /** 回答提交在途：界面据此禁用按钮防连点 */
    val submitting: Boolean = false,
)

/**
 * 登记待确认态：已有确认态（任何状态）不覆盖——断线续传会重放未答复的
 * confirm.required，重置起点会让倒计时偏长，重复事件也不应翻掉已落定的状态。
 */
fun ToolCallRecord.withConfirmRequested(requestedAtMs: Long, readonly: Boolean): ToolCallRecord =
    if (confirm != null) {
        this
    } else {
        copy(confirm = ToolCallConfirmState(requestedAtMs = requestedAtMs, readonly = readonly))
    }

/** 就地改写确认态（登记过才有得改；没有确认态的调用原样返回） */
fun ToolCallRecord.withConfirmUpdated(transform: (ToolCallConfirmState) -> ToolCallConfirmState): ToolCallRecord =
    confirm?.let { copy(confirm = transform(it)) } ?: this

/** 清除确认态：tool.result 到达，卡片收起成普通过程行 */
fun ToolCallRecord.withoutConfirm(): ToolCallRecord = copy(confirm = null)

/** 在途（待确认）的确认一律置为已停止：停止生成、通话打断与流异常收尾共用 */
fun List<ToolCallRecord>.stopPendingConfirms(): List<ToolCallRecord> = map { call ->
    if (call.confirm?.status == ToolCallConfirmStatus.PENDING) {
        call.withConfirmUpdated {
            it.copy(status = ToolCallConfirmStatus.STOPPED, submitting = false, error = null)
        }
    } else {
        call
    }
}

/** 引用来源（联网搜索/网页抓取/知识库命中分块/对话文档附件）。各类引用按定位字段区分 */
data class Citation(
    val title: String,
    val url: String?,
    val snippet: String?,
    /** 所属知识库 ID；联网引用为 null，是知识库引用的区分依据 */
    val knowledgeBaseId: String? = null,
    val documentId: String? = null,
    /** 分块 ID：流式 knowledge.hit 去重键（为空按 url 去重） */
    val chunkId: String? = null,
    /** 文档页码；整篇文档或联网引用没有页码 */
    val pageNumber: Int? = null,
    /** 对话文档附件引用的文件 ID；非空表示该引用来自本轮发送的文档附件 */
    val fileId: String? = null,
)

/** 文档附件的文本提取状态（契约 Attachment.text_status） */
enum class AttachmentTextStatus(val wire: String) {
    READY("ready"),
    FAILED("failed");

    companion object {
        /** 未知取值兜底为 null（按「还没有结果」处理，界面显示读取中） */
        fun fromWire(wire: String?): AttachmentTextStatus? =
            entries.firstOrNull { it.wire == wire }
    }
}

/** 消息附件。文档附件带提取状态与页数/字符数，图片附件三者皆为 null */
data class MessageAttachment(
    val fileId: String,
    val fileName: String,
    val mimeType: String?,
    val sizeBytes: Long?,
    val textStatus: AttachmentTextStatus? = null,
    val pageCount: Int? = null,
    val charCount: Long? = null,
    /**
     * 媒体保留期（契约：对话里的图片、视频、语音与文档附件只保留 7 天）：
     * 预计过期时刻。缺省 null 表示服务端尚未带此字段（旧载荷）或文件长期
     * 保留（知识库引用的文档），按「没有过期信息」处理，界面与本地保存照常。
     */
    val expiresAt: String? = null,
    /** 服务端是否已过期并清理；缺省 false 兼容旧载荷 */
    val expired: Boolean = false,
)

/** 一条消息的用量 */
data class MessageUsage(
    val inputTokens: Long,
    val outputTokens: Long,
    val cost: String?,
)

/** 消息来源（契约 Message.origin）：chat 是普通对话，其余是系统主动插入的消息 */
enum class MessageOrigin(val wire: String) {
    CHAT("chat"),
    REMINDER("reminder"),
    AUTOMATION("automation"),
    /** 子 agent 任务事件（敏感确认询问与完成汇报的助手消息，带 task / task_confirm 卡片） */
    TASK("task"),
    TASK_REPORT("task_report"),
    SYSTEM("system");

    companion object {
        /** 普通对话是绝大多数消息，未知取值兜底为 chat，不让脏数据炸掉界面 */
        fun fromWire(wire: String?): MessageOrigin =
            entries.firstOrNull { it.wire == wire } ?: CHAT
    }
}

/**
 * 消息的操作卡片（契约 MessageCard / ReminderCard / AgentTaskCard /
 * AgentTaskConfirmCard）：结构按 type 开放，未知 type 由界面降级为纯文本消息。
 */
data class MessageCard(
    val type: String,
    /** reminder / task / task_confirm 卡：关联的任务 ID（task 卡的详情跳转目标） */
    val taskId: String? = null,
    /** task 卡：任务目标的前 20 字 */
    val title: String? = null,
    /** 任务截止时间（ISO-8601）；未设置为 null */
    val dueAt: String? = null,
    val repeat: Boolean = false,
    /** 错过的提醒（超过 10 分钟才补发） */
    val missed: Boolean = false,
    /** reminder / task_confirm 卡的建议按钮：complete / snooze_* 或 approve / reject */
    val actions: List<String> = emptyList(),
    /** automation_run 卡：自动化 ID（「查看运行记录」的跳转目标） */
    val automationId: String? = null,
    /** automation_run 卡：本次运行的记录 ID */
    val runId: String? = null,
    /** automation_run / task 卡：运行 / 任务状态（开放字符串） */
    val status: String? = null,
    /** automation_run 卡：自动化名称（展示用） */
    val automationName: String? = null,
    /**
     * task_confirm 卡：待确认调用所在的无头会话 ID——确认接口的路径参数用它，
     * 不是这条卡片消息所在的发起对话
     */
    val conversationId: String? = null,
    /** task_confirm 卡：待确认的工具调用 ID（确认接口的路径参数） */
    val callId: String? = null,
    /** task_confirm 卡：待确认的工具名 */
    val toolName: String? = null,
    /** task_confirm 卡：待确认操作的摘要（后端截断 200 字）；没有为 null */
    val summary: String? = null,
    /**
     * task_confirm 卡的确认结果回写：approved / rejected / expired。有值（或
     * actions 为空数组）时卡片只读；未回答的确认没有此字段
     */
    val resolution: String? = null,
)

/** reminder 卡的建议按钮取值（契约 ReminderCard.actions） */
object ReminderCardAction {
    /** 卡片类型取值（契约 MessageCard.type） */
    const val TYPE_REMINDER = "reminder"

    const val COMPLETE = "complete"
    const val SNOOZE_1H = "snooze_1h"
    const val SNOOZE_TOMORROW = "snooze_tomorrow"
}

/** 子 agent 任务卡片（契约 AgentTaskCard / AgentTaskConfirmCard）的类型与有效性 */
object TaskCardAction {
    /** 任务汇报卡片（随终态汇报消息出现） */
    const val TYPE_TASK = "task"

    /** 子 agent 敏感操作确认卡片（任务等待确认时出现在发起对话里） */
    const val TYPE_TASK_CONFIRM = "task_confirm"

    /** task 卡主键齐全才算有效：缺 task_id / status 降级为纯文本（与网站端同口径） */
    fun isTaskRenderable(card: MessageCard): Boolean =
        card.type == TYPE_TASK && !card.taskId.isNullOrEmpty() && !card.status.isNullOrEmpty()

    /** task_confirm 卡主键齐全才算有效：会话 / 调用 ID 是确认接口的路径参数，缺一不可 */
    fun isTaskConfirmRenderable(card: MessageCard): Boolean =
        card.type == TYPE_TASK_CONFIRM &&
            !card.taskId.isNullOrEmpty() &&
            !card.conversationId.isNullOrEmpty() &&
            !card.callId.isNullOrEmpty()
}

/** automation_run 卡（契约扩展，随 origin=automation 的 message.appended 出现） */
object AutomationRunCardAction {
    /** 卡片类型取值 */
    const val TYPE_AUTOMATION_RUN = "automation_run"

    /** 主键齐全才算有效卡片：缺 automation_id / run_id 由界面降级为纯文本（与网站端同口径） */
    fun isRenderable(card: MessageCard): Boolean =
        card.type == TYPE_AUTOMATION_RUN && !card.automationId.isNullOrEmpty() && !card.runId.isNullOrEmpty()
}

/** 消息反馈取值 */
enum class FeedbackRating(val wire: String) {
    LIKE("like"),
    DISLIKE("dislike"),
    NONE("none");

    companion object {
        fun fromWire(wire: String): FeedbackRating =
            entries.firstOrNull { it.wire == wire } ?: NONE
    }
}

/**
 * 对话页消息。用户消息只有正文；助手消息按「推理 + 正文 + 工具记录 +
 * 引用 + 附件」完整建模，流式生成中的消息 status 为 GENERATING。
 */
data class ChatMessage(
    val id: String,
    val conversationId: String,
    val role: MessageRole,
    val content: String,
    val reasoningContent: String?,
    val toolCalls: List<ToolCallRecord>,
    val citations: List<Citation>,
    val attachments: List<MessageAttachment>,
    val status: MessageStatus,
    val usage: MessageUsage?,
    val model: String?,
    val errorMessage: String?,
    val parentMessageId: String?,
    /** 创建时间（ISO-8601 字符串）；乐观插入的本地消息为 null */
    val createdAt: String?,
    /** 契约扩展 E6：当前用户对这条消息的反馈（用户消息恒为 NONE）；等 openapi.yaml 收录后以契约为准 */
    val rating: FeedbackRating = FeedbackRating.NONE,
    /** 消息来源：chat 是普通对话，其余为系统主动插入（界面据此显示来源小标并裁剪操作条） */
    val origin: MessageOrigin = MessageOrigin.CHAT,
    /** 操作卡片（目前只有 reminder）；普通消息为 null */
    val card: MessageCard? = null,
)

/** 消息游标分页：list 按时间倒序（最新在前），hasMore 为 true 时用最旧一条的 ID 取下一页 */
data class MessagePage(
    val messages: List<ChatMessage>,
    val hasMore: Boolean,
)

/** attachment.status 事件里单个文档附件的提取结果 */
data class AttachmentStatusUpdate(
    val fileId: String,
    val textStatus: AttachmentTextStatus,
    val pageCount: Int? = null,
    val charCount: Long? = null,
)

/**
 * 把 attachment.status 的提取结果合并进一条消息的附件列表：按 file_id 就地覆盖，
 * 图片条目与原有顺序不动；事件里没有的条目（如本条消息只发了图片）保持原样。
 */
fun ChatMessage.withAttachmentStatuses(updates: List<AttachmentStatusUpdate>): ChatMessage {
    if (updates.isEmpty() || attachments.isEmpty()) return this
    val byFileId = updates.associateBy { it.fileId }
    return copy(
        attachments = attachments.map { att ->
            byFileId[att.fileId]?.let {
                att.copy(
                    textStatus = it.textStatus,
                    pageCount = it.pageCount,
                    charCount = it.charCount,
                )
            } ?: att
        },
    )
}

/** 会话分页 */
data class ConversationPage(
    val conversations: List<Conversation>,
    val total: Int,
    val hasMore: Boolean,
)

/** 会话费用汇总（契约 usage-billing）：cost 为十进制字符串，全部未对上实际金额时为 null */
data class ConversationUsageSummary(
    val inputTokens: Long,
    val outputTokens: Long,
    val cost: String?,
    val billedCalls: Int,
    val unbilledCalls: Int,
)

/** 对话流式事件的领域模型（事件名点号分隔，与契约一致） */
sealed interface ChatEvent {
    /** 开始生成，携带本轮助手消息 ID 与模型 */
    data class MessageStart(val messageId: String, val model: String) : ChatEvent

    /** 推理过程增量 */
    data class ThinkingDelta(val delta: String) : ChatEvent

    /** 正文增量 */
    data class MessageDelta(val delta: String) : ChatEvent

    /** 命中知识库：分块并入草稿引用（按 chunk_id/url 去重），供引用卡片流式展示 */
    data class KnowledgeHit(val chunks: List<Citation>) : ChatEvent

    /**
     * 文档附件文本提取结果写回（attachment.status）：messageId 是携带附件的用户消息，
     * 按其上的 file_id 就地更新文件卡片的读取状态。
     */
    data class AttachmentStatus(
        val messageId: String,
        val statuses: List<AttachmentStatusUpdate>,
    ) : ChatEvent

    /** 请求调用工具 */
    data class ToolCall(val callId: String, val toolName: String, val argumentsJson: String) : ChatEvent

    /** 敏感工具等待用户确认，M1 兼容忽略（不做确认界面） */
    data class ConfirmRequired(val callId: String, val toolName: String, val argumentsJson: String) : ChatEvent

    /** 工具返回 */
    data class ToolResult(val callId: String, val success: Boolean, val summary: String) : ChatEvent

    /** 子 agent 任务进度，M1 兼容忽略 */
    data class TaskUpdate(val taskId: String, val status: String) : ChatEvent

    /** 用量 */
    data class Usage(val inputTokens: Long, val outputTokens: Long, val cost: String?) : ChatEvent

    /** 结束；finishReason 为 stop/length/tool_limit/cancelled */
    data class MessageDone(val messageId: String, val finishReason: String) : ChatEvent

    /** 出错，message 是可直接展示的中文说明 */
    data class ErrorEvent(val code: Int, val message: String) : ChatEvent

    /** 心跳 */
    data object Ping : ChatEvent
}

/** 同步通道事件（GET /api/v1/events） */
sealed interface SyncEvent {
    /** 会话更新（新建、修改、删除、置顶、归档、自动命名完成） */
    data class ConversationUpdated(
        val conversationId: String,
        /** created / updated / deleted */
        val action: String,
        val conversation: Conversation?,
    ) : SyncEvent

    /** 新消息（含其他设备发送的消息与生成完成） */
    data class MessageCreated(val message: ChatMessage) : SyncEvent

    /**
     * 系统追加的主动消息（T1 主对话）：到期提醒、自动化结果等，服务端主动投递、
     * 不伴随任何生成。正在看该会话时把消息追加进消息流，在别的页面时弹横幅
     * （reminder 来源再发一条系统通知）。
     */
    data class MessageAppended(
        val conversationId: String,
        val message: ChatMessage,
    ) : SyncEvent

    /**
     * 已有消息被整条更新（生图 / 生视频完成把文件挂回消息，附件可能后到）。
     * 正在看该会话时把消息树里的那条整条替换；不在当前会话不打扰（列表刷新
     * 由会话列表层处理）。载荷形状按预计（契约落地后以 openapi.yaml 为准）。
     */
    data class MessageUpdated(
        val conversationId: String,
        val message: ChatMessage,
    ) : SyncEvent

    /** 自动化运行完成，M1 兼容忽略 */
    data class AutomationCompleted(val automationId: String, val runId: String, val status: String) : SyncEvent

    /**
     * 子 agent 任务进度（agent_task.progress）：步骤列表整页替换（与任务详情
     * 接口的步骤同形；事件步骤不带 created_at，占位空串）。详情页就地应用，
     * 对话里的 task 卡片据此刷新状态。
     */
    data class AgentTaskProgress(
        val taskId: String,
        val status: String,
        val steps: List<com.poachedegg.agentmate.data.remote.dto.AgentTaskStep> = emptyList(),
    ) : SyncEvent

    /** 收到站内通知（N7）：对象形状与契约 Notification 一致 */
    data class NotificationReceived(val notification: com.poachedegg.agentmate.data.remote.dto.AppNotification) : SyncEvent

    /** 当前设备被下线：客户端应清除本地令牌并回到登录页 */
    data class DeviceRevoked(val deviceId: String, val revokedAt: String) : SyncEvent

    /**
     * 智能体形象变更（agent.updated）：AI 生成头像的后台任务完成时触发。
     * 契约载荷只有 agent_id，新的头像地址与主题色由订阅方重新拉取该智能体
     * 获得；刷新是幂等的重新拉取，重复事件无需去重。
     */
    data class AgentUpdated(val agentId: String) : SyncEvent

    /** 心跳 */
    data object Ping : SyncEvent
}

/** 生成结束原因（契约 message.done 的 finish_reason） */
object FinishReason {
    const val STOP = "stop"
    const val LENGTH = "length"
    const val TOOL_LIMIT = "tool_limit"
    const val CANCELLED = "cancelled"
}
