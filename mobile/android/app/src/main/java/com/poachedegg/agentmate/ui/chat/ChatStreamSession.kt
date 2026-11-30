package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.model.FinishReason
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.MessageUsage
import com.poachedegg.agentmate.model.ToolCallRecord
import com.poachedegg.agentmate.model.ToolCallConfirmState
import com.poachedegg.agentmate.model.ToolCallConfirmStatus
import com.poachedegg.agentmate.model.withConfirmRequested
import com.poachedegg.agentmate.model.withConfirmUpdated
import com.poachedegg.agentmate.model.withoutConfirm

/**
 * 一次生成的状态折算器：把对话流事件按序折进同一条助手消息。
 * 纯 Kotlin、无 Android 依赖，事件处理的正确性可以直接在 JVM 上单测。
 *
 * 增量文本攒在 StringBuilder 里，界面按节流节奏取 [snapshot] 刷新，
 * 保证长回答不整段重组、不乱序。
 *
 * [confirmReadonly] 为旁观接入（Attach 路径）时置 true：重放出的
 * confirm.required 登记成只读确认态，不在本机重复弹确认。
 * [nowMs] 供测试注入时钟，倒计时按 confirm.required 到达时刻折算。
 */
class ChatStreamSession(
    private val confirmReadonly: Boolean = false,
    private val nowMs: () -> Long = System::currentTimeMillis,
) {

    private val contentBuilder = StringBuilder()
    private val reasoningBuilder = StringBuilder()
    private val tools = LinkedHashMap<String, ToolCallRecord>()

    /** 流式并入的引用（knowledge.hit），按到达顺序追加并去重 */
    private val citations = mutableListOf<Citation>()

    /** 本轮助手消息 ID（message.start 提供） */
    var messageId: String? = null
        private set

    var model: String? = null
        private set

    var usage: MessageUsage? = null
        private set

    var status: MessageStatus = MessageStatus.GENERATING
        private set

    var errorMessage: String? = null
        private set

    /** 结束原因（stop/length/tool_limit/cancelled） */
    var finishReason: String? = null
        private set

    /** 是否已收到终止事件（message.done 或 error） */
    var reachedEnd = false
        private set

    fun apply(event: ChatEvent) {
        when (event) {
            is ChatEvent.MessageStart -> {
                messageId = event.messageId
                model = event.model
            }
            is ChatEvent.ThinkingDelta -> reasoningBuilder.append(event.delta)
            is ChatEvent.MessageDelta -> contentBuilder.append(event.delta)
            is ChatEvent.ToolCall -> {
                val existing = tools[event.callId]
                tools[event.callId] = if (existing != null) {
                    // confirm.required 先到（重放/乱序）：占位记录合并工具名与参数，确认态保留
                    existing.copy(toolName = event.toolName, argumentsJson = event.argumentsJson)
                } else {
                    ToolCallRecord(
                        callId = event.callId,
                        toolName = event.toolName,
                        argumentsJson = event.argumentsJson,
                        success = null,
                        resultSummary = null,
                    )
                }
            }
            is ChatEvent.ConfirmRequired -> {
                // 敏感工具等待确认：按 call_id 找已有调用登记待确认态；找不到
                // （重放或乱序）先占位登记，等 tool.call 到了再合并工具信息
                val existing = tools[event.callId]
                tools[event.callId] = if (existing != null) {
                    existing.withConfirmRequested(nowMs(), confirmReadonly)
                } else {
                    ToolCallRecord(
                        callId = event.callId,
                        toolName = event.toolName,
                        argumentsJson = event.argumentsJson,
                        success = null,
                        resultSummary = null,
                        confirm = ToolCallConfirmState(requestedAtMs = nowMs(), readonly = confirmReadonly),
                    )
                }
            }
            is ChatEvent.ToolResult -> {
                // 结果没有登记过时补一条占位（confirm.required 的调用被停止等情形）
                val existing = tools[event.callId]
                tools[event.callId] = if (existing != null) {
                    // 确认态一并清除：卡片收起成普通过程行，显示结果摘要
                    existing.copy(success = event.success, resultSummary = event.summary).withoutConfirm()
                } else {
                    ToolCallRecord(
                        callId = event.callId,
                        toolName = "",
                        argumentsJson = "",
                        success = event.success,
                        resultSummary = event.summary,
                    )
                }
            }
            is ChatEvent.KnowledgeHit -> event.chunks.forEach(::mergeCitation)
            is ChatEvent.Usage -> usage = MessageUsage(
                inputTokens = event.inputTokens,
                outputTokens = event.outputTokens,
                cost = event.cost,
            )
            is ChatEvent.MessageDone -> {
                reachedEnd = true
                finishReason = event.finishReason
                status = if (event.finishReason == FinishReason.CANCELLED) {
                    MessageStatus.STOPPED
                } else {
                    MessageStatus.COMPLETED
                }
            }
            is ChatEvent.ErrorEvent -> {
                reachedEnd = true
                status = MessageStatus.FAILED
                errorMessage = event.message
            }
            // task.update / ping：兼容忽略。
            // attachment.status 的 message_id 是携带附件的用户消息，不属于本折算器的
            // 助手草稿——状态应用到本地用户消息由 ChatViewModel 直接处理
            is ChatEvent.TaskUpdate,
            is ChatEvent.AttachmentStatus,
            ChatEvent.Ping,
            -> Unit
        }
    }

    /** 取一条工具调用记录（回答确认时校验状态用） */
    fun findToolCall(callId: String): ToolCallRecord? = tools[callId]

    /** 就地改写一条工具调用记录（回答结果回写确认态用），改完由调用方 flush */
    fun updateToolCall(callId: String, transform: (ToolCallRecord) -> ToolCallRecord) {
        tools[callId]?.let { tools[callId] = transform(it) }
    }

    /** 在途确认一律置为已停止：停止生成、通话打断与流异常收尾共用，不留可答的卡 */
    fun markPendingConfirmsStopped() {
        for ((id, call) in tools) {
            if (call.confirm?.status == ToolCallConfirmStatus.PENDING) {
                tools[id] = call.withConfirmUpdated { st ->
                    st.copy(status = ToolCallConfirmStatus.STOPPED, submitting = false, error = null)
                }
            }
        }
    }

    /**
     * 引用按后端给出的顺序保序并入：chunk_id 非空按 chunk_id 去重（自动召回与
     * 知识库工具可能命中同一分块），chunk_id 为空按 url 去重，两者皆空保底追加。
     * 去重后序号与正文 [n] 标记才能对上。
     */
    private fun mergeCitation(chunk: Citation) {
        val duplicated = when {
            !chunk.chunkId.isNullOrEmpty() -> citations.any { it.chunkId == chunk.chunkId }
            !chunk.url.isNullOrEmpty() -> citations.any { it.url == chunk.url }
            else -> false
        }
        if (!duplicated) citations += chunk
    }

    /**
     * 放弃续传/业务失败时置失败态：不设置 reachedEnd（服务端并未发终止事件），
     * 但快照会以 FAILED 呈现，且 finishStream 的对账不会覆盖该状态。
     */
    fun markFailed(message: String) {
        if (reachedEnd) return
        status = MessageStatus.FAILED
        errorMessage = message
    }

    /** 当前消息的完整快照（含流式中的中间态） */
    fun snapshot(conversationId: String): ChatMessage = ChatMessage(
        id = messageId.orEmpty(),
        conversationId = conversationId,
        role = MessageRole.ASSISTANT,
        content = contentBuilder.toString(),
        reasoningContent = reasoningBuilder.toString().ifEmpty { null },
        toolCalls = tools.values.toList(),
        citations = citations.toList(),
        attachments = emptyList(),
        status = status,
        usage = usage,
        model = model,
        errorMessage = errorMessage,
        parentMessageId = null,
        createdAt = null,
    )
}
