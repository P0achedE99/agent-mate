package com.poachedegg.agentmate.data.remote

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/** SSE 解析器单测：完整序列、多行 data、半包、注释、CRLF、id 续传游标 */
class SseParserTest {

    @Test
    fun `完整事件序列按帧解析`() {
        val parser = SseParser()
        val frames = parser.feed(
            """
            id: 1
            event: message.start
            data: {"message_id":"m-1","model":"deepseek-chat"}

            id: 2
            event: message.delta
            data: {"delta":"你好"}

            """.trimIndent() + "\n",
        )

        assertEquals(2, frames.size)
        assertEquals("1", frames[0].id)
        assertEquals("message.start", frames[0].event)
        assertEquals("""{"message_id":"m-1","model":"deepseek-chat"}""", frames[0].data)
        assertEquals("message.delta", frames[1].event)
        assertEquals("2", parser.lastEventId)
    }

    @Test
    fun `半包数据跨多次喂入只出一帧`() {
        val parser = SseParser()
        // 第一段没有换行结尾：事件不应分发
        assertEquals(0, parser.feed("event: message.delta\ndata: {\"del").size)
        // 第二段补齐
        val frames = parser.feed("ta\":\"世界\"}\n\n")
        assertEquals(1, frames.size)
        assertEquals("{\"delta\":\"世界\"}", frames[0].data)
    }

    @Test
    fun `data 被拆成多行按换行拼接`() {
        val parser = SseParser()
        val frames = parser.feed(
            "event: tool.call\n" +
                "data: {\"call_id\":\"c-1\",\n" +
                "data: \"tool_name\":\"web_search\"}\n\n",
        )
        assertEquals(1, frames.size)
        assertEquals("{\"call_id\":\"c-1\",\n\"tool_name\":\"web_search\"}", frames[0].data)
    }

    @Test
    fun `注释行与心跳帧被忽略或返回`() {
        val parser = SseParser()
        assertEquals(0, parser.feed(": keep-alive\n\n").size)
        val frames = parser.feed("event: ping\ndata: {}\n\n")
        assertEquals(1, frames.size)
        assertEquals("ping", frames[0].event)
        assertNull(frames[0].id)
    }

    @Test
    fun `CRLF 与 CR 行结束符都能解析`() {
        val parser = SseParser()
        val frames = parser.feed("event: usage\r\ndata: {\"input_tokens\":10,\"output_tokens\":5}\r\n\r\n")
        assertEquals(1, frames.size)
        assertEquals("usage", frames[0].event)

        val frames2 = parser.feed("event: ping\rdata: {}\r\r")
        assertEquals(1, frames2.size)
        assertEquals("ping", frames2[0].event)
    }

    @Test
    fun `无事件名的帧事件名为空不误报`() {
        val parser = SseParser()
        val frames = parser.feed("data: hello\n\n")
        assertEquals(1, frames.size)
        assertEquals("", frames[0].event)
    }

    @Test
    fun `drain 冲刷残留半行`() {
        val parser = SseParser()
        parser.feed("event: message.done\ndata: {\"message_id\":\"m-1\",\"finish_reason\":\"stop\"}")
        val frames = parser.drain()
        assertEquals(1, frames.size)
        assertEquals("message.done", frames[0].event)
    }

    @Test
    fun `ping 心跳可省略 data`() {
        val parser = SseParser()
        val frames = parser.feed("event: ping\n\n")
        assertEquals(1, frames.size)
        assertEquals("ping", frames[0].event)
        assertEquals("", frames[0].data)
    }
}
