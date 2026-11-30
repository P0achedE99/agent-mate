package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentUpdatedEventData
import com.poachedegg.agentmate.data.remote.dto.AutomationCompletedEventData
import com.poachedegg.agentmate.data.remote.dto.AttachmentStatusEventData
import com.poachedegg.agentmate.data.remote.dto.ConversationDto
import com.poachedegg.agentmate.data.remote.dto.ConversationUpdatedEventData
import com.poachedegg.agentmate.data.remote.dto.DeviceRevokedEventData
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.ErrorEventData
import com.poachedegg.agentmate.data.remote.dto.KnowledgeHitEventData
import com.poachedegg.agentmate.data.remote.dto.MessageAppendedEventData
import com.poachedegg.agentmate.data.remote.dto.MessageCreatedEventData
import com.poachedegg.agentmate.data.remote.dto.MessageUpdatedEventData
import com.poachedegg.agentmate.data.remote.dto.MessageDoneEventData
import com.poachedegg.agentmate.data.remote.dto.MessageStartEventData
import com.poachedegg.agentmate.data.remote.dto.NotificationReceivedEventData
import com.poachedegg.agentmate.data.remote.dto.TaskUpdateEventData
import com.poachedegg.agentmate.data.remote.dto.TextDeltaEventData
import com.poachedegg.agentmate.data.remote.dto.ToolCallEventData
import com.poachedegg.agentmate.data.remote.dto.ToolResultEventData
import com.poachedegg.agentmate.data.remote.dto.UsageEventData
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.data.remote.dto.toDomainStep
import com.poachedegg.agentmate.model.AttachmentStatusUpdate
import com.poachedegg.agentmate.model.AttachmentTextStatus
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.serialization.json.Json

/**
 * SSE 事件解码：把一帧 (event, data) 解成领域事件。
 * 未知事件名与解析失败一律忽略（兼容忽略 M1 用不到的事件与未来新增事件）。
 */
object SseEventDecoder {

    private val chatEventNames = setOf(
        "message.start", "thinking.delta", "message.delta", "knowledge.hit",
        "attachment.status", "tool.call", "confirm.required", "tool.result", "task.update",
        "usage", "message.done", "error", "ping",
    )

    private val syncEventNames = setOf(
        "conversation.updated", "message.created", "message.appended", "message.updated",
        "automation.completed", "agent_task.progress", "notification.received", "device.revoked",
        "agent.updated", "ping",
    )

    /** 解码对话流事件；data 可为空（ping 的 data 可省略） */
    fun decodeChat(json: Json, frame: SseParser.Frame): ChatEvent? {
        if (frame.event !in chatEventNames) return null
        val data = frame.data.trim()
        return when (frame.event) {
            "message.start" -> parse<MessageStartEventData>(json, data)?.let {
                ChatEvent.MessageStart(messageId = it.messageId, model = it.model)
            }
            "thinking.delta" -> parse<TextDeltaEventData>(json, data)?.let {
                ChatEvent.ThinkingDelta(delta = it.delta)
            }
            "message.delta" -> parse<TextDeltaEventData>(json, data)?.let {
                ChatEvent.MessageDelta(delta = it.delta)
            }
            "knowledge.hit" -> parse<KnowledgeHitEventData>(json, data)?.let {
                ChatEvent.KnowledgeHit(chunks = it.chunks.map { chunk -> chunk.toDomain() })
            }
            "attachment.status" -> parse<AttachmentStatusEventData>(json, data)?.let { evt ->
                ChatEvent.AttachmentStatus(
                    messageId = evt.messageId,
                    // 未知取值的 text_status 丢弃该条目（不猜状态），不让脏数据炸掉整帧
                    statuses = evt.attachments.mapNotNull { att ->
                        val status = AttachmentTextStatus.fromWire(att.textStatus)
                            ?: return@mapNotNull null
                        AttachmentStatusUpdate(
                            fileId = att.fileId,
                            textStatus = status,
                            pageCount = att.pageCount,
                            charCount = att.charCount,
                        )
                    },
                )
            }
            "tool.call" -> parse<ToolCallEventData>(json, data)?.let {
                ChatEvent.ToolCall(callId = it.callId, toolName = it.toolName, argumentsJson = it.arguments.toString())
            }
            "confirm.required" -> parse<ToolCallEventData>(json, data)?.let {
                ChatEvent.ConfirmRequired(callId = it.callId, toolName = it.toolName, argumentsJson = it.arguments.toString())
            }
            "tool.result" -> parse<ToolResultEventData>(json, data)?.let {
                ChatEvent.ToolResult(callId = it.callId, success = it.success, summary = it.summary)
            }
            "task.update" -> parse<TaskUpdateEventData>(json, data)?.let {
                ChatEvent.TaskUpdate(taskId = it.taskId, status = it.status)
            }
            "usage" -> parse<UsageEventData>(json, data)?.let {
                ChatEvent.Usage(inputTokens = it.inputTokens, outputTokens = it.outputTokens, cost = it.cost)
            }
            "message.done" -> parse<MessageDoneEventData>(json, data)?.let {
                ChatEvent.MessageDone(messageId = it.messageId, finishReason = it.finishReason)
            }
            "error" -> parse<ErrorEventData>(json, data)?.let {
                ChatEvent.ErrorEvent(code = it.code, message = it.message)
            }
            "ping" -> ChatEvent.Ping
            else -> null
        }
    }

    /** 解码同步通道事件 */
    fun decodeSync(json: Json, frame: SseParser.Frame): SyncEvent? {
        if (frame.event !in syncEventNames) return null
        val data = frame.data.trim()
        return when (frame.event) {
            "conversation.updated" -> parse<ConversationUpdatedEventData>(json, data)?.let {
                SyncEvent.ConversationUpdated(
                    conversationId = it.conversationId,
                    action = it.action,
                    conversation = it.conversation?.toDomain(),
                )
            }
            "message.created" -> parse<MessageCreatedEventData>(json, data)?.let {
                SyncEvent.MessageCreated(message = it.message.toDomain())
            }
            "message.appended" -> parse<MessageAppendedEventData>(json, data)?.let {
                SyncEvent.MessageAppended(conversationId = it.conversationId, message = it.message.toDomain())
            }
            // message.updated 的契约后端任务还在提交中：按预计形状（conversation_id
            // + message，与 message.appended 同构）解码，落地后复核字段名
            "message.updated" -> parse<MessageUpdatedEventData>(json, data)?.let {
                SyncEvent.MessageUpdated(conversationId = it.conversationId, message = it.message.toDomain())
            }
            "automation.completed" -> parse<AutomationCompletedEventData>(json, data)?.let {
                SyncEvent.AutomationCompleted(automationId = it.automationId, runId = it.runId, status = it.status)
            }
            "agent_task.progress" -> parse<TaskUpdateEventData>(json, data)?.let {
                SyncEvent.AgentTaskProgress(
                    taskId = it.taskId,
                    status = it.status,
                    steps = it.steps.map { step -> step.toDomainStep() },
                )
            }
            "notification.received" -> parse<NotificationReceivedEventData>(json, data)?.let {
                SyncEvent.NotificationReceived(notification = it.notification.toDomain())
            }
            "device.revoked" -> parse<DeviceRevokedEventData>(json, data)?.let {
                SyncEvent.DeviceRevoked(deviceId = it.deviceId, revokedAt = it.revokedAt)
            }
            "agent.updated" -> parse<AgentUpdatedEventData>(json, data)?.let {
                SyncEvent.AgentUpdated(agentId = it.agentId)
            }
            "ping" -> SyncEvent.Ping
            else -> null
        }
    }

    /**
     * 把非 2xx 的错误响应体解析成业务异常：中文说明原样抛给界面层。
     * 解析不出包体时退化为业务码 = HTTP 状态码。
     */
    fun httpError(json: Json, statusCode: Int, bodyText: String?): ApiException {
        val parsed = bodyText?.let {
            runCatching { json.decodeFromString<ErrorEnvelope>(it) }.getOrNull()
        }
        return ApiException(
            businessCode = parsed?.code ?: statusCode,
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = statusCode,
        )
    }

    private inline fun <reified T> parse(json: Json, data: String): T? =
        if (data.isEmpty()) {
            null
        } else {
            runCatching { json.decodeFromString<T>(data) }.getOrNull()
        }

}
