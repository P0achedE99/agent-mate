package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.ToolCallConfirmState
import com.poachedegg.agentmate.model.ToolCallConfirmStatus
import com.poachedegg.agentmate.model.ToolCallRecord
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 对话过程反馈（状态行）的纯逻辑口径：阶段推导（思考中 / 调用工具中 /
 * 不显示）与已用秒数（整条消息累计、不足 1 秒按 0、时钟回拨兜底）。
 */
class AgentStreamStatusTest {

    /** 表驱动用的最小助手消息：正文/思考/工具/状态按用例给 */
    private fun message(
        content: String = "",
        reasoning: String? = null,
        toolCalls: List<ToolCallRecord> = emptyList(),
        status: MessageStatus = MessageStatus.GENERATING,
    ): ChatMessage = ChatMessage(
        id = "m-1",
        conversationId = "c-1",
        role = MessageRole.ASSISTANT,
        content = content,
        reasoningContent = reasoning,
        toolCalls = toolCalls,
        citations = emptyList(),
        attachments = emptyList(),
        status = status,
        usage = null,
        model = null,
        errorMessage = null,
        parentMessageId = null,
        createdAt = null,
    )

    /** 工具调用记录：success=null 表示在途（确认态必然在途） */
    private fun call(
        success: Boolean?,
        confirmStatus: ToolCallConfirmStatus? = null,
    ) = ToolCallRecord(
        callId = "t-1",
        toolName = "web_search",
        argumentsJson = "{}",
        success = success,
        resultSummary = null,
        confirm = confirmStatus?.let { ToolCallConfirmState(requestedAtMs = 0L, status = it) },
    )

    // ---- 阶段推导（表驱动：无增量、仅思考、工具在途、确认态、正文已出、结束） ----

    private data class PhaseCase(
        val description: String,
        val generating: Boolean,
        val message: ChatMessage?,
        val expected: AgentStreamPhase?,
    )

    @Test
    fun `状态推导覆盖各阶段与边界`() {
        val cases = listOf(
            PhaseCase("message.start 刚到，无任何增量 → 思考中", true, message(), AgentStreamPhase.Thinking),
            PhaseCase("只有思考增量 → 思考中", true, message(reasoning = "让我想想"), AgentStreamPhase.Thinking),
            PhaseCase("工具轮次全部返回、正文仍未出（模型再思考）→ 思考中",
                true, message(reasoning = "前一段", toolCalls = listOf(call(true), call(false))),
                AgentStreamPhase.Thinking),
            PhaseCase("工具在途（尚未返回结果）→ 调用工具中",
                true, message(toolCalls = listOf(call(success = null))), AgentStreamPhase.ToolCalling),
            PhaseCase("敏感操作确认态 → 调用工具中",
                true, message(toolCalls = listOf(call(success = null, confirmStatus = ToolCallConfirmStatus.PENDING))),
                AgentStreamPhase.ToolCalling),
            PhaseCase("确认已回答但结果未回 → 调用工具中",
                true, message(toolCalls = listOf(call(success = null, confirmStatus = ToolCallConfirmStatus.ANSWERED))),
                AgentStreamPhase.ToolCalling),
            PhaseCase("多个调用只有一个未返回 → 调用工具中",
                true, message(toolCalls = listOf(call(true), call(null))), AgentStreamPhase.ToolCalling),
            PhaseCase("正文已开始（即便还有在途调用）→ 不显示",
                true, message(content = "你好", toolCalls = listOf(call(null))), null),
            PhaseCase("正文纯空白（首个增量是换行）→ 状态行不撤",
                true, message(content = "\n\n"), AgentStreamPhase.Thinking),
            PhaseCase("正常完成 → 不显示", true, message(content = "答案", status = MessageStatus.COMPLETED), null),
            PhaseCase("被停止 → 不显示", true, message(status = MessageStatus.STOPPED), null),
            PhaseCase("失败 → 不显示", true, message(status = MessageStatus.FAILED), null),
            PhaseCase("不在生成中 → 不显示", false, message(reasoning = "思考"), null),
            PhaseCase("没有消息（message.start 未到）→ 不显示", true, null, null),
        )

        cases.forEach { case ->
            assertEquals(
                "用例「${case.description}」推导不符",
                case.expected,
                agentStreamPhase(case.generating, case.message),
            )
        }
    }

    @Test
    fun `tool_result先于tool_call_结果占位不算在途_状态行保持思考中`() {
        // 乱序（confirm.required 被停止等情形）：tool.result 先到先补占位记录，
        // tool.call 后到只补工具名与参数——该调用已有结果，不是在途调用，
        // 状态行不因它挂在「调用工具中」
        val session = ChatStreamSession()
        session.apply(ChatEvent.ToolResult("t-9", success = true, summary = "结果"))
        session.apply(ChatEvent.ToolCall("t-9", "web_search", "{}"))
        val snapshot = session.snapshot("c-1")
        assertEquals(1, snapshot.toolCalls.size)
        assertEquals("web_search", snapshot.toolCalls[0].toolName)
        assertEquals(true, snapshot.toolCalls[0].success)
        assertEquals(AgentStreamPhase.Thinking, agentStreamPhase(true, snapshot))
    }

    // ---- 已用秒数（整条消息累计口径；渲染文案为资源复数，此处只测数值口径） ----

    @Test
    fun `秒数按整秒向下累计`() {
        val startedAtMs = 1_000_000L
        assertEquals(0, streamElapsedSeconds(startedAtMs, startedAtMs)) // 刚开始不足 1 秒
        assertEquals(0, streamElapsedSeconds(startedAtMs, startedAtMs + 999L))
        assertEquals(1, streamElapsedSeconds(startedAtMs, startedAtMs + 1_000L))
        assertEquals(12, streamElapsedSeconds(startedAtMs, startedAtMs + 12_000L))
        assertEquals(12, streamElapsedSeconds(startedAtMs, startedAtMs + 12_999L))
    }

    @Test
    fun `秒数在未生成与时间异常时兜底为0`() {
        // 开始时刻无效（未在生成）
        assertEquals(0, streamElapsedSeconds(0L, 1_000L))
        assertEquals(0, streamElapsedSeconds(-1L, 1_000L))
        // 时钟回拨不出现负数
        assertEquals(0, streamElapsedSeconds(2_000L, 1_000L))
    }
}
