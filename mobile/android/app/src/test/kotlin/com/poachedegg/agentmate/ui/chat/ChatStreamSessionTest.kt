package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.FinishReason
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.ToolCallConfirmStatus
import com.poachedegg.agentmate.model.withConfirmUpdated
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** 生成折算器单测：事件序列 → 消息最终状态（正文顺序、思考、工具记录、用量、结束原因） */
class ChatStreamSessionTest {

    @Test
    fun `完整事件序列折算出正确的最终消息`() {
        val session = ChatStreamSession()
        listOf(
            ChatEvent.MessageStart("m-1", "deepseek-chat"),
            ChatEvent.ThinkingDelta("让我"),
            ChatEvent.ThinkingDelta("想想"),
            ChatEvent.MessageDelta("今天"),
            ChatEvent.MessageDelta("天气"),
            ChatEvent.MessageDelta("不错"),
            ChatEvent.ToolCall("c-1", "web_search", "{\"query\":\"天气\"}"),
            ChatEvent.ToolResult("c-1", true, "已获取搜索结果"),
            ChatEvent.ToolCall("c-2", "calculator", "{\"expr\":\"1+1\"}"),
            ChatEvent.ToolResult("c-2", false, "表达式不合法"),
            ChatEvent.Usage(812, 326, "0.0021"),
            ChatEvent.MessageDone("m-1", FinishReason.STOP),
        ).forEach(session::apply)

        val snap = session.snapshot("conv-1")
        assertEquals("m-1", snap.id)
        assertEquals("deepseek-chat", snap.model)
        assertEquals("让我想想", snap.reasoningContent)
        // 正文增量按到达顺序拼接
        assertEquals("今天天气不错", snap.content)
        assertEquals(2, snap.toolCalls.size)
        assertEquals("web_search", snap.toolCalls[0].toolName)
        assertEquals("{\"query\":\"天气\"}", snap.toolCalls[0].argumentsJson)
        assertTrue(snap.toolCalls[0].success == true)
        assertEquals("已获取搜索结果", snap.toolCalls[0].resultSummary)
        assertFalse(snap.toolCalls[1].success == true)
        assertEquals("表达式不合法", snap.toolCalls[1].resultSummary)
        assertEquals(812L, snap.usage?.inputTokens)
        assertEquals(326L, snap.usage?.outputTokens)
        assertEquals("0.0021", snap.usage?.cost)
        assertEquals(MessageStatus.COMPLETED, snap.status)
        assertTrue(session.reachedEnd)
        assertNull(snap.errorMessage)
    }

    @Test
    fun `error 事件把消息置为失败并带中文说明`() {
        val session = ChatStreamSession()
        session.apply(ChatEvent.MessageStart("m-2", "deepseek-chat"))
        session.apply(ChatEvent.MessageDelta("写到一半"))
        session.apply(ChatEvent.ErrorEvent(11510, "模型服务错误"))

        val snap = session.snapshot("conv-1")
        assertEquals(MessageStatus.FAILED, snap.status)
        assertEquals("模型服务错误", snap.errorMessage)
        assertEquals("写到一半", snap.content)
        assertTrue(session.reachedEnd)
    }

    @Test
    fun `cancelled 结束原因置为已停止`() {
        val session = ChatStreamSession()
        session.apply(ChatEvent.MessageStart("m-3", "deepseek-chat"))
        session.apply(ChatEvent.MessageDelta("部分内容"))
        session.apply(ChatEvent.MessageDone("m-3", FinishReason.CANCELLED))

        val snap = session.snapshot("conv-1")
        assertEquals(MessageStatus.STOPPED, snap.status)
        assertEquals("部分内容", snap.content)
    }

    @Test
    fun `兼容忽略的事件不影响状态`() {
        val session = ChatStreamSession()
        session.apply(ChatEvent.MessageStart("m-4", "deepseek-chat"))
        session.apply(ChatEvent.TaskUpdate("t-1", "running"))
        session.apply(ChatEvent.Ping)
        session.apply(ChatEvent.MessageDelta("正文"))
        session.apply(ChatEvent.MessageDone("m-4", FinishReason.STOP))

        val snap = session.snapshot("conv-1")
        assertEquals(0, snap.toolCalls.size)
        assertEquals("正文", snap.content)
        assertEquals(MessageStatus.COMPLETED, snap.status)
    }

    @Test
    fun `confirm_required 登记待确认态_重复事件不覆盖`() {
        var now = 1_000_000L
        val session = ChatStreamSession(nowMs = { now })
        session.apply(ChatEvent.MessageStart("m-1", "deepseek-chat"))
        session.apply(ChatEvent.ConfirmRequired("c-9", "delete_todo", "{\"id\":\"1\"}"))
        now = 1_000_500L
        // 断线续传会重放同一事件：到达时刻与状态不被覆盖
        session.apply(ChatEvent.ConfirmRequired("c-9", "delete_todo", "{\"id\":\"1\"}"))

        val call = session.snapshot("conv-1").toolCalls.single()
        assertEquals("c-9", call.callId)
        assertEquals("delete_todo", call.toolName)
        val confirm = call.confirm!!
        assertEquals(ToolCallConfirmStatus.PENDING, confirm.status)
        assertEquals(1_000_000L, confirm.requestedAtMs)
        assertFalse(confirm.readonly)
    }

    @Test
    fun `confirm_required 先到时占位登记_tool_call 到达后合并且确认态保留`() {
        val session = ChatStreamSession(nowMs = { 5_000L })
        session.apply(ChatEvent.MessageStart("m-1", "deepseek-chat"))
        session.apply(ChatEvent.ConfirmRequired("c-9", "", "{}"))
        session.apply(ChatEvent.ToolCall("c-9", "expense_manage", "{\"amount\":1}"))

        val call = session.snapshot("conv-1").toolCalls.single()
        assertEquals("expense_manage", call.toolName)
        assertEquals("{\"amount\":1}", call.argumentsJson)
        assertEquals(ToolCallConfirmStatus.PENDING, call.confirm?.status)
        assertEquals(5_000L, call.confirm?.requestedAtMs)
    }

    @Test
    fun `tool_result 清除确认态收起成过程行`() {
        val session = ChatStreamSession(nowMs = { 5_000L })
        session.apply(ChatEvent.MessageStart("m-1", "deepseek-chat"))
        session.apply(ChatEvent.ConfirmRequired("c-9", "delete_todo", "{}"))
        session.apply(ChatEvent.ToolResult("c-9", true, "已执行"))

        val call = session.snapshot("conv-1").toolCalls.single()
        assertNull(call.confirm)
        assertTrue(call.success == true)
        assertEquals("已执行", call.resultSummary)
    }

    @Test
    fun `旁观接入登记只读确认态`() {
        val session = ChatStreamSession(confirmReadonly = true, nowMs = { 5_000L })
        session.apply(ChatEvent.MessageStart("m-1", "deepseek-chat"))
        session.apply(ChatEvent.ConfirmRequired("c-9", "mcp_delete", "{}"))

        val confirm = session.snapshot("conv-1").toolCalls.single().confirm!!
        assertTrue(confirm.readonly)
        assertEquals(ToolCallConfirmStatus.PENDING, confirm.status)
    }

    @Test
    fun `在途确认统一置为已停止_已回答与已失效的保持原状`() {
        val session = ChatStreamSession(nowMs = { 5_000L })
        session.apply(ChatEvent.MessageStart("m-1", "deepseek-chat"))
        session.apply(ChatEvent.ConfirmRequired("c-1", "delete_todo", "{}"))
        session.apply(ChatEvent.ConfirmRequired("c-2", "delete_todo", "{}"))
        session.apply(ChatEvent.ConfirmRequired("c-3", "delete_todo", "{}"))
        // c-2 已回答、c-3 已失效
        session.updateToolCall("c-2") {
            it.withConfirmUpdated { st -> st.copy(status = ToolCallConfirmStatus.ANSWERED, approved = true) }
        }
        session.updateToolCall("c-3") {
            it.withConfirmUpdated { st -> st.copy(status = ToolCallConfirmStatus.INVALID) }
        }
        // c-4 是普通过程行，没有确认态
        session.apply(ChatEvent.ToolCall("c-4", "web_search", "{}"))

        session.markPendingConfirmsStopped()

        val calls = session.snapshot("conv-1").toolCalls.associateBy { it.callId }
        assertEquals(ToolCallConfirmStatus.STOPPED, calls.getValue("c-1").confirm?.status)
        assertEquals(ToolCallConfirmStatus.ANSWERED, calls.getValue("c-2").confirm?.status)
        assertEquals(ToolCallConfirmStatus.INVALID, calls.getValue("c-3").confirm?.status)
        assertNull(calls.getValue("c-4").confirm)
    }

    @Test
    fun `未知 callId 的结果落地为占位记录`() {
        val session = ChatStreamSession()
        session.apply(ChatEvent.MessageStart("m-5", "deepseek-chat"))
        session.apply(ChatEvent.ToolResult("c-x", true, "摘要"))
        session.apply(ChatEvent.MessageDone("m-5", FinishReason.STOP))

        val snap = session.snapshot("conv-1")
        assertEquals(1, snap.toolCalls.size)
        assertEquals("c-x", snap.toolCalls[0].callId)
        assertTrue(snap.toolCalls[0].success == true)
    }
}
