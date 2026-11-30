package com.poachedegg.agentmate.data.remote.dto

import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.AttachmentTextStatus
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.MessageUsage
import com.poachedegg.agentmate.model.ToolCallRecord
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

/**
 * 会话与消息的传输对象，字段与 server/api/openapi.yaml 一一对应。
 * DTO 到领域模型的换算也集中在本文件，仓库与同步通道共用。
 */

/** 智能体摘要（会话携带） */
@Serializable
data class AgentBriefDto(
    val id: String,
    val name: String,
    @SerialName("avatar_file_id") val avatarFileId: String? = null,
    /** 头像的预签名临时展示地址（约 10 分钟有效），重新拉取即可刷新 */
    @SerialName("avatar_url") val avatarUrl: String? = null,
    /**
     * 主题色（#rrggbb 小写、带井号），跟随头像由服务端提取；无头像或提取
     * 失败时为 null。键必带、值可空，缺键（旧缓存载荷）按 null 解码。
     */
    @SerialName("theme_color") val themeColor: String? = null,
)

/** 会话。folder_id 为契约扩展（E3），等 openapi.yaml 收录后以契约为准 */
@Serializable
data class ConversationDto(
    val id: String,
    @SerialName("agent_id") val agentId: String,
    val agent: AgentBriefDto,
    val title: String,
    val pinned: Boolean,
    val archived: Boolean,
    @SerialName("last_message_at") val lastMessageAt: String? = null,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
    @SerialName("folder_id") val folderId: String? = null,
    /** 提示词变量取值（变量名到值，值 ≤ 500 字符）；没有变量时为空对象 */
    val variables: Map<String, String> = emptyMap(),
    /** 本对话是否使用记忆（会话级开关，契约缺省为 true） */
    @SerialName("memory_enabled") val memoryEnabled: Boolean = true,
    /** 是否为主对话（T1 主对话，契约缺省 false） */
    @SerialName("is_main") val isMain: Boolean = false,
)

/** 新建会话请求：标题可省略，由后台首次对话后自动命名 */
@Serializable
data class ConversationCreateRequest(
    @SerialName("agent_id") val agentId: String,
    val title: String? = null,
    /** 提示词变量初值（可选）；键须是智能体 variables 里声明的变量名 */
    val variables: Map<String, String>? = null,
)

/**
 * 修改会话请求：至少提供一项；null 字段序列化时省略（explicitNulls=false）。
 * agent_id 为契约扩展 E4（会话内切换智能体）；folder_id 为契约扩展 E3
 * （传 null 表示移出文件夹——显式传 null 需要靠 JsonNull，仓库层单独处理）。
 */
@Serializable
data class ConversationUpdateRequest(
    val title: String? = null,
    val pinned: Boolean? = null,
    val archived: Boolean? = null,
    @SerialName("agent_id") val agentId: String? = null,
    @SerialName("folder_id") val folderId: String? = null,
    /**
     * 整体替换提示词变量：没传（null）不修改；传对象（包括空对象）整体替换。
     * explicitNulls=false 下传空 map 会序列化为 {}，语义正确。
     */
    val variables: Map<String, String>? = null,
    /** 本对话是否使用记忆；没传（null）表示不修改 */
    @SerialName("memory_enabled") val memoryEnabled: Boolean? = null,
)

/** 一条工具调用记录 */
@Serializable
data class ToolCallRecordDto(
    @SerialName("call_id") val callId: String,
    @SerialName("tool_name") val toolName: String,
    /** 工具入参 JSON，保持原样 */
    val arguments: JsonElement,
    val success: Boolean? = null,
    @SerialName("result_summary") val resultSummary: String? = null,
)

/** 一条消息的用量 */
@Serializable
data class MessageUsageDto(
    @SerialName("input_tokens") val inputTokens: Long,
    @SerialName("output_tokens") val outputTokens: Long,
    val cost: String? = null,
)

/** 引用来源，也用于知识库命中分块与对话文档附件引用 */
@Serializable
data class CitationDto(
    val title: String,
    val url: String? = null,
    val snippet: String? = null,
    @SerialName("page_number") val pageNumber: Int? = null,
    @SerialName("document_id") val documentId: String? = null,
    @SerialName("chunk_id") val chunkId: String? = null,
    /** 所属知识库；联网引用为 null，是知识库引用的区分依据 */
    @SerialName("knowledge_base_id") val knowledgeBaseId: String? = null,
    /** 契约扩展（N2 附件引用）：引用来自本轮发送的文档附件时为文件 ID；openapi.yaml 收录前先按可空字段解析 */
    @SerialName("file_id") val fileId: String? = null,
)

/** 消息附件 */
@Serializable
data class AttachmentDto(
    @SerialName("file_id") val fileId: String,
    @SerialName("file_name") val fileName: String,
    @SerialName("mime_type") val mimeType: String? = null,
    @SerialName("size_bytes") val sizeBytes: Long? = null,
    /** 文档附件的文本提取状态（ready/failed）；图片附件不带 */
    @SerialName("text_status") val textStatus: String? = null,
    /** 文档附件的页数（xlsx 为工作表数）；提取失败时为 0 */
    @SerialName("page_count") val pageCount: Int? = null,
    /** 文档附件提取到的总字符数；提取失败时为 0 */
    @SerialName("char_count") val charCount: Long? = null,
    /**
     * 媒体保留期（契约：对话里的图片、视频、语音与文档附件只保留 7 天）：
     * 预计过期时刻，知识库引用的文档为 null。缺省 null 兼容尚未带此字段的
     * 服务端与旧缓存载荷。
     */
    @SerialName("expires_at") val expiresAt: String? = null,
    /** 服务端是否已过期并清理；缺省 false 兼容旧载荷 */
    @SerialName("expired") val expired: Boolean = false,
)

/** 消息 */
@Serializable
data class MessageDto(
    val id: String,
    @SerialName("conversation_id") val conversationId: String,
    @SerialName("parent_message_id") val parentMessageId: String? = null,
    val role: String,
    val content: String,
    @SerialName("reasoning_content") val reasoningContent: String? = null,
    @SerialName("tool_calls") val toolCalls: List<ToolCallRecordDto> = emptyList(),
    val citations: List<CitationDto> = emptyList(),
    val attachments: List<AttachmentDto> = emptyList(),
    val status: String,
    val usage: MessageUsageDto? = null,
    val model: String? = null,
    @SerialName("error_message") val errorMessage: String? = null,
    @SerialName("created_at") val createdAt: String,
    /** 契约扩展 E6：当前用户的反馈（none/like/dislike） */
    val rating: String? = null,
    /** 消息来源（契约 Message.origin，缺省 chat） */
    val origin: String = "chat",
    /** 操作卡片（契约 MessageCard，目前只有 reminder）；普通消息为 null */
    val card: MessageCardDto? = null,
)

/**
 * 消息的操作卡片（契约 MessageCard / ReminderCard / AgentTaskCard /
 * AgentTaskConfirmCard）：结构按 type 开放，各型字段缺省可空，未知 type 的
 * 卡片按纯文本消息降级展示。
 */
@Serializable
data class MessageCardDto(
    val type: String,
    @SerialName("task_id") val taskId: String? = null,
    val title: String? = null,
    @SerialName("due_at") val dueAt: String? = null,
    val repeat: Boolean = false,
    val missed: Boolean = false,
    val actions: List<String> = emptyList(),
    @SerialName("automation_id") val automationId: String? = null,
    @SerialName("run_id") val runId: String? = null,
    val status: String? = null,
    @SerialName("automation_name") val automationName: String? = null,
    /** task_confirm 卡：待确认调用所在的无头会话 ID（确认接口的路径参数） */
    @SerialName("conversation_id") val conversationId: String? = null,
    /** task_confirm 卡：待确认的工具调用 ID（确认接口的路径参数） */
    @SerialName("call_id") val callId: String? = null,
    /** task_confirm 卡：待确认的工具名 */
    @SerialName("tool_name") val toolName: String? = null,
    /** task_confirm 卡：待确认操作的摘要（后端截断 200 字） */
    val summary: String? = null,
    /** task_confirm 卡的确认结果回写：approved / rejected / expired；有值卡片只读 */
    val resolution: String? = null,
)

/** 消息游标分页：按时间倒序（最新在前） */
@Serializable
data class MessagePageDto(
    val list: List<MessageDto>,
    @SerialName("has_more") val hasMore: Boolean,
)

/**
 * 发送消息请求。edit_of 为契约扩展（E5 编辑后重发）：值是被编辑的用户消息 ID，
 * 服务端把新消息挂到它的父节点下成为同级分支；与 parent_message_id 互斥。
 * 省略 attachment_ids 时沿用原消息的附件，带了就用新的。
 */
@Serializable
data class SendMessageRequest(
    val content: String,
    @SerialName("attachment_ids") val attachmentIds: List<String>? = null,
    @SerialName("parent_message_id") val parentMessageId: String? = null,
    @SerialName("edit_of") val editOf: String? = null,
)

/** 停止生成请求：message_id 可省略（缺省停止该会话当前生成） */
@Serializable
data class StopGenerationRequest(
    @SerialName("message_id") val messageId: String? = null,
)

/** 敏感操作确认的请求体（回答流式事件 confirm.required，F6） */
@Serializable
data class ToolCallConfirmRequest(
    val approve: Boolean,
)

/** 消息反馈请求 */
@Serializable
data class MessageFeedbackRequest(
    val rating: String,
)

// ---- 运行轨迹（调试模式，GET conversations/{id}/messages/{id}/trace 的 data）----
// 形状与 openapi.yaml 的 MessageTrace 一族一一对应；字段口径见契约注释。
// 轨迹只在弹层里展示，不再换算领域模型，界面直接消费 DTO。

/** 一条助手消息的运行轨迹：所属消息 + 轨迹本体 + 落库时间 */
@Serializable
data class MessageTraceDto(
    @SerialName("message_id") val messageId: String,
    @SerialName("conversation_id") val conversationId: String,
    val trace: MessageTracePayloadDto,
    @SerialName("created_at") val createdAt: String,
)

/** 一次生成的轨迹本体：上下文组装快照 + 逐轮模型调用 + 汇总 */
@Serializable
data class MessageTracePayloadDto(
    val context: MessageTraceContextDto,
    val rounds: List<MessageTraceRoundDto> = emptyList(),
    val totals: MessageTraceTotalsDto,
)

/** 上下文组装快照：生成开始时往上下文里注入了什么的完整记录 */
@Serializable
data class MessageTraceContextDto(
    @SerialName("system_prompt_segments") val systemPromptSegments: List<MessageTraceSegmentDto> = emptyList(),
    val memories: List<MessageTraceMemoryDto> = emptyList(),
    @SerialName("knowledge_chunks") val knowledgeChunks: List<MessageTraceKnowledgeChunkDto> = emptyList(),
    val skills: List<MessageTraceSkillDto> = emptyList(),
    val history: MessageTraceHistoryDto,
    @SerialName("system_prompt") val systemPrompt: String = "",
    /** 诊断事件（工具被跳过、上下文被裁剪、检索失败降级等） */
    val events: List<MessageTraceEventDto> = emptyList(),
)

/** 系统提示词的一个分段（名称 + 字符数，占比条按 chars 简单比例） */
@Serializable
data class MessageTraceSegmentDto(
    val name: String,
    val chars: Int,
)

/** 注入的一条记忆（内容预览） */
@Serializable
data class MessageTraceMemoryDto(
    val id: String,
    val type: String,
    val preview: String,
)

/** 注入的一个知识库分块（带相关性得分与内容预览） */
@Serializable
data class MessageTraceKnowledgeChunkDto(
    @SerialName("knowledge_base_id") val knowledgeBaseId: String,
    @SerialName("document_id") val documentId: String,
    @SerialName("chunk_id") val chunkId: String,
    /** 相关性得分；没有为 null */
    val score: Double? = null,
    val preview: String,
)

/** 注入正文的一条技能包（对话链路按名称命中，id 恒为 null） */
@Serializable
data class MessageTraceSkillDto(
    val id: String? = null,
    val name: String,
)

/** 历史回放统计 */
@Serializable
data class MessageTraceHistoryDto(
    @SerialName("replayed_messages") val replayedMessages: Int,
    @SerialName("estimated_tokens") val estimatedTokens: Long,
    @SerialName("trimmed_messages") val trimmedMessages: Int,
    @SerialName("summary_used") val summaryUsed: Boolean,
)

/** 一条诊断事件（名称 + 一句中文说明，说明原样展示） */
@Serializable
data class MessageTraceEventDto(
    val name: String,
    val detail: String,
)

/** 一轮模型调用及其工具执行 */
@Serializable
data class MessageTraceRoundDto(
    val round: Int,
    val model: String,
    @SerialName("input_tokens") val inputTokens: Long,
    @SerialName("output_tokens") val outputTokens: Long,
    /** 本轮费用；生成时无法计算，恒为 null */
    val cost: String? = null,
    @SerialName("duration_ms") val durationMs: Long,
    /** 本轮结束口径：tool_calls / stop / length / stopped / error 等 */
    @SerialName("finish_reason") val finishReason: String,
    @SerialName("tool_calls") val toolCalls: List<MessageTraceToolCallDto> = emptyList(),
)

/** 一次工具调用的全文记录（结果截断到 4 KB） */
@Serializable
data class MessageTraceToolCallDto(
    @SerialName("call_id") val callId: String,
    @SerialName("tool_name") val toolName: String,
    /** 工具入参 JSON 原文（对象） */
    val arguments: JsonElement,
    val success: Boolean,
    /** 回填给模型的结果全文；被跳过的调用为跳过说明 */
    val result: String,
    @SerialName("result_truncated") val resultTruncated: Boolean,
    @SerialName("duration_ms") val durationMs: Long,
    /** 是否被跳过（未执行）；契约缺省 false */
    val skipped: Boolean = false,
)

/** 整次生成的汇总 */
@Serializable
data class MessageTraceTotalsDto(
    val rounds: Int,
    @SerialName("max_rounds") val maxRounds: Int,
    @SerialName("input_tokens") val inputTokens: Long,
    @SerialName("output_tokens") val outputTokens: Long,
    /** 总费用；生成时无法计算，恒为 null */
    val cost: String? = null,
    @SerialName("duration_ms") val durationMs: Long,
    /** 最终消息状态：completed / stopped / failed */
    @SerialName("final_status") val finalStatus: String,
    /** 失败原因（final_status 为 failed 时的中文说明，其余为 null） */
    val error: String? = null,
)

// ---- 对话流式事件 data（规划书 3.4 节）----

/** `message.start` 的 data */
@Serializable
data class MessageStartEventData(
    @SerialName("message_id") val messageId: String,
    val model: String,
)

/** `thinking.delta` 与 `message.delta` 的 data */
@Serializable
data class TextDeltaEventData(
    val delta: String,
)

/** `knowledge.hit` 的 data */
@Serializable
data class KnowledgeHitEventData(
    val chunks: List<CitationDto> = emptyList(),
)

/** `attachment.status` 的 data 里单个文档附件的提取结果 */
@Serializable
data class AttachmentStatusItemDto(
    @SerialName("file_id") val fileId: String,
    @SerialName("text_status") val textStatus: String,
    @SerialName("page_count") val pageCount: Int? = null,
    @SerialName("char_count") val charCount: Long? = null,
)

/** `attachment.status` 的 data：message_id 是携带附件的用户消息 */
@Serializable
data class AttachmentStatusEventData(
    @SerialName("message_id") val messageId: String,
    val attachments: List<AttachmentStatusItemDto> = emptyList(),
)

/** `tool.call` 与 `confirm.required` 的 data */
@Serializable
data class ToolCallEventData(
    @SerialName("call_id") val callId: String,
    @SerialName("tool_name") val toolName: String,
    val arguments: JsonElement,
)

/** `tool.result` 的 data */
@Serializable
data class ToolResultEventData(
    @SerialName("call_id") val callId: String,
    val success: Boolean,
    val summary: String,
)

/**
 * 子 agent 任务的一个步骤（progress 事件的 TaskStep：与详情接口的步骤同形，
 * 但 type / 摘要 / 耗时 / created_at 均可省略）。
 */
@Serializable
data class TaskStepDto(
    val index: Int,
    val type: String? = null,
    val title: String,
    @SerialName("input_summary") val inputSummary: String? = null,
    @SerialName("output_summary") val outputSummary: String? = null,
    val status: String,
    @SerialName("duration_ms") val durationMs: Long? = null,
    @SerialName("created_at") val createdAt: String? = null,
)

/** `task.update`（及同步事件 `agent_task.progress`）的 data */
@Serializable
data class TaskUpdateEventData(
    @SerialName("task_id") val taskId: String,
    val status: String,
    val steps: List<TaskStepDto> = emptyList(),
)

/** `usage` 的 data */
@Serializable
data class UsageEventData(
    @SerialName("input_tokens") val inputTokens: Long,
    @SerialName("output_tokens") val outputTokens: Long,
    val cost: String? = null,
)

/** `message.done` 的 data */
@Serializable
data class MessageDoneEventData(
    @SerialName("message_id") val messageId: String,
    @SerialName("finish_reason") val finishReason: String,
)

/** `error` 的 data：code 为业务错误码，message 可直接展示 */
@Serializable
data class ErrorEventData(
    val code: Int,
    val message: String,
)

// ---- 同步通道事件 data（规划书 3.5 节）----

/** `conversation.updated` 的 data */
@Serializable
data class ConversationUpdatedEventData(
    @SerialName("conversation_id") val conversationId: String,
    val action: String,
    val conversation: ConversationDto? = null,
)

/** `agent.updated` 的 data（契约 AgentUpdatedEventData）：只透出智能体 ID，内容由订阅方重新拉取 */
@Serializable
data class AgentUpdatedEventData(
    @SerialName("agent_id") val agentId: String,
)

/** `message.created` 的 data */
@Serializable
data class MessageCreatedEventData(
    val message: MessageDto,
)

/** `message.appended` 的 data：系统向会话追加了一条主动消息（到期提醒、自动化结果等） */
@Serializable
data class MessageAppendedEventData(
    @SerialName("conversation_id") val conversationId: String,
    val message: MessageDto,
)

/**
 * `message.updated` 的 data：会话里一条已有消息被整条更新（生图 / 生视频
 * 完成时服务端把文件挂回消息，附件可能后到）。
 * 注意：本事件的字段形状按预计写死（conversation_id + message），契约后端
 * 任务落地后要对照 openapi.yaml 复核字段名（见 SseEventDecoder 同款注释）。
 */
@Serializable
data class MessageUpdatedEventData(
    @SerialName("conversation_id") val conversationId: String,
    val message: MessageDto,
)

/** 会话费用汇总（契约 usage-billing 组）：cost 为十进制字符串，全部未对上实际金额时为 null */
@Serializable
data class ConversationUsageSummaryDto(
    @SerialName("input_tokens") val inputTokens: Long,
    @SerialName("output_tokens") val outputTokens: Long,
    val cost: String? = null,
    @SerialName("billed_calls") val billedCalls: Int,
    @SerialName("unbilled_calls") val unbilledCalls: Int,
)

/** `automation.completed` 的 data */
@Serializable
data class AutomationCompletedEventData(
    @SerialName("automation_id") val automationId: String,
    @SerialName("run_id") val runId: String,
    val status: String,
    val summary: String? = null,
)

/** `notification.received` 的 data；通知对象本体见 NotificationDtos.kt */
@Serializable
data class NotificationReceivedEventData(
    val notification: NotificationDto,
)

/** `device.revoked` 的 data */
@Serializable
data class DeviceRevokedEventData(
    @SerialName("device_id") val deviceId: String,
    @SerialName("revoked_at") val revokedAt: String,
)

// ---- DTO → 领域模型换算 ----

fun AgentBriefDto.toDomain() = AgentBrief(
    id = id,
    name = name,
    avatarFileId = avatarFileId,
    avatarUrl = avatarUrl,
    themeColor = themeColor,
)

fun ConversationDto.toDomain() = com.poachedegg.agentmate.model.Conversation(
    id = id,
    agentId = agentId,
    agent = agent.toDomain(),
    title = title,
    pinned = pinned,
    archived = archived,
    lastMessageAt = lastMessageAt,
    createdAt = createdAt,
    updatedAt = updatedAt,
    folderId = folderId,
    variables = variables,
    memoryEnabled = memoryEnabled,
    isMain = isMain,
)

/** arguments 统一保留为 JSON 对象原文，展示时直接输出 */
fun ToolCallRecordDto.toDomain() = ToolCallRecord(
    callId = callId,
    toolName = toolName,
    argumentsJson = (arguments as? JsonObject)?.toString() ?: arguments.toString(),
    success = success,
    resultSummary = resultSummary,
)

fun CitationDto.toDomain() = Citation(
    title = title,
    url = url,
    snippet = snippet,
    knowledgeBaseId = knowledgeBaseId,
    documentId = documentId,
    chunkId = chunkId,
    pageNumber = pageNumber,
    fileId = fileId,
)

fun AttachmentDto.toDomain() = MessageAttachment(
    fileId = fileId,
    fileName = fileName,
    mimeType = mimeType,
    sizeBytes = sizeBytes,
    textStatus = AttachmentTextStatus.fromWire(textStatus),
    pageCount = pageCount,
    charCount = charCount,
    expiresAt = expiresAt,
    expired = expired,
)

fun MessageUsageDto.toDomain() = MessageUsage(
    inputTokens = inputTokens,
    outputTokens = outputTokens,
    cost = cost,
)

fun MessageCardDto.toDomain() = com.poachedegg.agentmate.model.MessageCard(
    type = type,
    taskId = taskId,
    title = title,
    dueAt = dueAt,
    repeat = repeat,
    missed = missed,
    actions = actions,
    automationId = automationId,
    runId = runId,
    status = status,
    automationName = automationName,
    conversationId = conversationId,
    callId = callId,
    toolName = toolName,
    summary = summary,
    resolution = resolution,
)

/** progress 事件的步骤 → 领域模型：type 未知兜底消息、created_at 缺省占位空串 */
fun TaskStepDto.toDomainStep() = AgentTaskStep(
    index = index,
    type = AgentTaskStepType.fromWire(type),
    title = title,
    inputSummary = inputSummary,
    outputSummary = outputSummary,
    status = AgentTaskStepStatus.fromWire(status),
    durationMs = durationMs,
    createdAt = createdAt ?: "",
)

fun MessageDto.toDomain() = ChatMessage(
    id = id,
    conversationId = conversationId,
    role = MessageRole.fromWire(role),
    content = content,
    reasoningContent = reasoningContent,
    toolCalls = toolCalls.map { it.toDomain() },
    citations = citations.map { it.toDomain() },
    attachments = attachments.map { it.toDomain() },
    status = MessageStatus.fromWire(status),
    usage = usage?.toDomain(),
    model = model,
    errorMessage = errorMessage,
    parentMessageId = parentMessageId,
    createdAt = createdAt,
    rating = FeedbackRating.fromWire(rating ?: "none"),
    origin = MessageOrigin.fromWire(origin),
    card = card?.toDomain(),
)

fun FeedbackRating.Companion.fromWire(wire: String): FeedbackRating =
    FeedbackRating.entries.firstOrNull { it.wire == wire } ?: FeedbackRating.NONE

/** 工具入参 JSON 取字符串值的便捷方法（摘要展示用，仅顶层简单值） */
fun JsonObject.simpleString(key: String): String? =
    this[key]?.let {
        runCatching { it.jsonPrimitive.content }.getOrNull()
    }
