package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 运行轨迹（调试模式）纯逻辑：入口显隐各条件逐一、结束原因 / 汇总状态 /
 * 工具状态的文案映射、耗时与分段占比的展示折算、工具入参 JSON 的展示文本。
 */
class MessageTraceLogicTest {

    private fun message(
        role: MessageRole = MessageRole.ASSISTANT,
        origin: MessageOrigin = MessageOrigin.CHAT,
        status: MessageStatus = MessageStatus.COMPLETED,
        id: String = "m-1",
    ) = ChatMessage(
        id = id,
        conversationId = "c-1",
        role = role,
        content = "回答",
        reasoningContent = null,
        toolCalls = emptyList(),
        citations = emptyList(),
        attachments = emptyList(),
        status = status,
        usage = null,
        model = null,
        errorMessage = null,
        parentMessageId = null,
        createdAt = "2026-01-01T00:00:00Z",
        origin = origin,
    )

    // ---- 入口显隐 ----

    @Test
    fun `入口显隐_各条件逐一`() {
        // 基准：调试打开 + 在线 + 普通对话的助手消息 + 已完成 + 有服务端 ID
        assertTrue(traceEntryVisible(true, false, message(), isStreamingMessage = false))

        // 调试关闭：没有入口
        assertFalse(traceEntryVisible(false, false, message(), false))
        // 离线：没有入口（不发请求）
        assertFalse(traceEntryVisible(true, true, message(), false))
        // 用户消息：没有入口
        assertFalse(traceEntryVisible(true, false, message(role = MessageRole.USER), false))
        // 生成中：没有入口
        assertFalse(traceEntryVisible(true, false, message(), isStreamingMessage = true))
        assertFalse(
            traceEntryVisible(true, false, message(status = MessageStatus.GENERATING), false),
        )
        // 没有服务端 ID（乐观本地消息）：没有入口
        assertFalse(traceEntryVisible(true, false, message(id = ""), false))
        assertFalse(traceEntryVisible(true, false, message(id = "local-abc"), false))
    }

    @Test
    fun `入口显隐_系统投递来源与终态状态`() {
        // 提醒 / 自动化 / 任务汇报等系统投递：没有入口
        MessageOrigin.entries
            .filter { it != MessageOrigin.CHAT }
            .forEach { origin ->
                assertFalse(
                    "来源 $origin 不应有运行轨迹入口",
                    traceEntryVisible(true, false, message(origin = origin), false),
                )
            }
        // 已完成 / 已停止 / 已失败都有入口
        assertTrue(traceEntryVisible(true, false, message(status = MessageStatus.COMPLETED), false))
        assertTrue(traceEntryVisible(true, false, message(status = MessageStatus.STOPPED), false))
        assertTrue(traceEntryVisible(true, false, message(status = MessageStatus.FAILED), false))
    }

    // ---- 文案映射 ----

    @Test
    fun `结束原因映射_枚举外的取值原样展示`() {
        assertEquals(R.string.chat_trace_finish_tool_calls, traceFinishReasonLabelRes("tool_calls"))
        assertEquals(R.string.chat_trace_finish_stop, traceFinishReasonLabelRes("stop"))
        assertEquals(R.string.chat_trace_finish_length, traceFinishReasonLabelRes("length"))
        assertEquals(R.string.chat_trace_finish_stopped, traceFinishReasonLabelRes("stopped"))
        assertEquals(R.string.chat_trace_finish_error, traceFinishReasonLabelRes("error"))
        // 契约枚举外（如 content_filter）：返回 null，调用方原样展示
        assertNull(traceFinishReasonLabelRes("content_filter"))
        assertNull(traceFinishReasonLabelRes(""))
    }

    @Test
    fun `汇总状态徽标映射`() {
        assertEquals(R.string.chat_trace_status_completed, traceFinalStatusLabelRes("completed"))
        assertEquals(R.string.chat_trace_status_stopped, traceFinalStatusLabelRes("stopped"))
        assertEquals(R.string.chat_trace_status_failed, traceFinalStatusLabelRes("failed"))
        assertNull(traceFinalStatusLabelRes("other"))
        assertNull(traceFinalStatusLabelRes(""))
    }

    @Test
    fun `工具状态_未执行优先于成败`() {
        // 跳过的调用 success 无意义：一律「未执行」
        assertEquals(R.string.chat_trace_tool_skipped, traceToolStatusLabelRes(skipped = true, success = true))
        assertEquals(R.string.chat_trace_tool_skipped, traceToolStatusLabelRes(skipped = true, success = false))
        assertEquals(R.string.chat_trace_tool_success, traceToolStatusLabelRes(skipped = false, success = true))
        assertEquals(R.string.chat_trace_tool_failed, traceToolStatusLabelRes(skipped = false, success = false))
    }

    // ---- 展示折算 ----

    @Test
    fun `耗时按秒展示_一位小数_超二十秒取整`() {
        // 真实样例：4017 ms → 4.0 秒
        assertEquals("4.0", formatTraceSeconds(4017L))
        assertEquals("0.0", formatTraceSeconds(0L))
        // 20 秒以内保留一位小数（与网站端 toFixed(1) 同一四舍五入口径）
        assertEquals("19.9", formatTraceSeconds(19900L))
        assertEquals("20.0", formatTraceSeconds(19990L))
        // 20 秒及以上取整
        assertEquals("20", formatTraceSeconds(20000L))
        assertEquals("402", formatTraceSeconds(401740L))
    }

    @Test
    fun `分段占比按字符数比例_长尾给最小可见宽度`() {
        // 120 / 208 ≈ 57.7% → 58%
        assertEquals(58, traceSegmentWidthPercent(120, 208))
        // 全部字符
        assertEquals(100, traceSegmentWidthPercent(88, 88))
        // 长尾分段：不足 1% 也给一条可见的最小宽度
        assertEquals(1, traceSegmentWidthPercent(1, 10000))
        // 总字符非正（无分段）返回 0
        assertEquals(0, traceSegmentWidthPercent(120, 0))
        assertEquals(0, traceSegmentWidthPercent(0, 0))
    }

    @Test
    fun `工具入参 JSON 美化缩进_非对象原样`() {
        // 对象：美化成多行缩进
        val pretty = formatTraceArguments(
            JsonObject(mapOf("timezone" to JsonPrimitive("Asia/Shanghai"))),
        )
        assertTrue("入参应美化成多行：$pretty", pretty.contains("\n"))
        assertTrue(pretty.contains("\"timezone\""))
        // 空对象
        assertEquals("{}", formatTraceArguments(JsonObject(emptyMap())))
        // 非对象（防御）原样输出
        assertEquals("null", formatTraceArguments(JsonNull))
        assertEquals("\"x\"", formatTraceArguments(JsonPrimitive("x")))
    }

    @Test
    fun `美化后的入参仍是合法 JSON`() {
        val arguments = Json.parseToJsonElement(
            """{"timezone":"Asia/Shanghai","nested":{"a":1}}""",
        ).jsonObject
        val pretty = formatTraceArguments(arguments)
        // 美化前后的语义一致（解析回来内容相同）
        val reparsed = Json.parseToJsonElement(pretty)
        assertEquals(arguments, reparsed)
    }
}
