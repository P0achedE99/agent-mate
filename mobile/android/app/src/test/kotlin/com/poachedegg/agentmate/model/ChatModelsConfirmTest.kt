package com.poachedegg.agentmate.model

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

/** 敏感操作确认态（F6）的纯模型口径：登记不覆盖、就地改写、清除与统一置停 */
class ChatModelsConfirmTest {

    private fun call(confirm: ToolCallConfirmState? = null) = ToolCallRecord(
        callId = "c-1",
        toolName = "delete_todo",
        argumentsJson = "{\"id\":\"42\"}",
        success = null,
        resultSummary = null,
        confirm = confirm,
    )

    @Test
    fun `登记待确认态带到达时刻与只读标记`() {
        val registered = call().withConfirmRequested(requestedAtMs = 1_000L, readonly = false)
        val confirm = registered.confirm!!
        assertEquals(ToolCallConfirmStatus.PENDING, confirm.status)
        assertEquals(1_000L, confirm.requestedAtMs)
        assertFalse(confirm.readonly)
        assertNull(confirm.approved)
    }

    @Test
    fun `重复登记不覆盖已有确认态`() {
        val existing = ToolCallConfirmState(
            status = ToolCallConfirmStatus.ANSWERED,
            approved = true,
            requestedAtMs = 1_000L,
        )
        val after = call(existing).withConfirmRequested(requestedAtMs = 9_999L, readonly = true)
        // 断线续传重放 confirm.required 时到达时刻与已落定的状态不被翻掉
        assertSame(existing, after.confirm)
    }

    @Test
    fun `没有确认态的调用就地改写原样返回`() {
        val plain = call()
        assertSame(plain, plain.withConfirmUpdated { it.copy(status = ToolCallConfirmStatus.INVALID) })
    }

    @Test
    fun `清除确认态后回归普通过程行`() {
        val cleared = call(ToolCallConfirmState(requestedAtMs = 1_000L)).withoutConfirm()
        assertNull(cleared.confirm)
    }

    @Test
    fun `统一置停只动待确认的卡`() {
        val pending = ToolCallConfirmState(requestedAtMs = 1_000L)
        val answered = ToolCallConfirmState(
            status = ToolCallConfirmStatus.ANSWERED,
            approved = false,
            requestedAtMs = 1_000L,
        )
        val invalid = ToolCallConfirmState(status = ToolCallConfirmStatus.INVALID, requestedAtMs = 1_000L)
        val calls = listOf(
            call(pending),
            call(answered),
            call(invalid),
            call(), // 普通过程行没有确认态
        ).stopPendingConfirms()

        assertEquals(ToolCallConfirmStatus.STOPPED, calls[0].confirm?.status)
        assertFalse(calls[0].confirm?.submitting ?: true)
        assertNull(calls[0].confirm?.error)
        // 已回答、已失效与无确认态的保持原样
        assertSame(answered, calls[1].confirm)
        assertSame(invalid, calls[2].confirm)
        assertNull(calls[3].confirm)
    }

    @Test
    fun `确认窗口与服务端五分钟对齐`() {
        assertEquals(5 * 60 * 1000L, CONFIRM_WINDOW_MS)
    }
}
