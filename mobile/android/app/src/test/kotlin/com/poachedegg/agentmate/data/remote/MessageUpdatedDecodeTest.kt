package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * `message.updated`（已有消息整条更新，附件可能后到）的解码：
 * SSE 帧 → SyncEvent.MessageUpdated；载荷形状目前按预计写死
 * （conversation_id + message，与 message.appended 同构），契约落地后复核。
 */
class MessageUpdatedDecodeTest {

    /** 与 NetworkModule 提供的 Json 配置一致（ignoreUnknownKeys + explicitNulls=false） */
    private val json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    private fun decode(event: String, data: String): SyncEvent? =
        SseEventDecoder.decodeSync(json, SseParser.Frame(id = "1", event = event, data = data))

    @Test
    fun `解码 message_updated 带会话ID与整条消息`() {
        val event = decode(
            "message.updated",
            """
            {"conversation_id":"c-1","message":{
                "id":"m-1","conversation_id":"c-1","role":"assistant",
                "content":"这是结果","status":"completed",
                "attachments":[{"file_id":"f-1","file_name":"demo.mp4",
                                "mime_type":"video/mp4","size_bytes":1024}],
                "created_at":"2026-01-01T20:00:00+08:00"
            }}
            """.trimIndent(),
        )
        assertTrue(event is SyncEvent.MessageUpdated)
        val updated = event as SyncEvent.MessageUpdated
        assertEquals("c-1", updated.conversationId)
        assertEquals("m-1", updated.message.id)
        assertEquals(MessageRole.ASSISTANT, updated.message.role)
        assertEquals("这是结果", updated.message.content)
        // 附件可能后到：更新后的消息带上视频附件
        assertEquals(1, updated.message.attachments.size)
        assertEquals("f-1", updated.message.attachments[0].fileId)
        assertEquals("video/mp4", updated.message.attachments[0].mimeType)
    }

    @Test
    fun `未知事件名与坏帧忽略`() {
        // 契约落地前的防御：事件名不在同步名单里时整帧忽略
        assertNull(decode("message.updated.unknown", "{}"))
        // 非法 JSON → 忽略整帧
        assertNull(decode("message.updated", "{not json"))
    }

    @Test
    fun `缺 message 字段的帧忽略`() {
        // 形状不符（缺 message 对象）→ 解析失败按忽略处理，不炸通道
        assertNull(decode("message.updated", """{"conversation_id":"c-1"}"""))
    }
}
