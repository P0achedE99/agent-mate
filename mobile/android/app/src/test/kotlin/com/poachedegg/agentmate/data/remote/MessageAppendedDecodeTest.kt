package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.ReminderCardAction
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * `message.appended`（T1 主动消息）的解码：SSE 帧 → SyncEvent.MessageAppended，
 * 消息的 origin 与 reminder 卡片一并落到领域模型；坏帧忽略不炸。
 */
class MessageAppendedDecodeTest {

    /** 与 NetworkModule 提供的 Json 配置一致（ignoreUnknownKeys + explicitNulls=false） */
    private val json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    private fun decode(event: String, data: String): SyncEvent? =
        SseEventDecoder.decodeSync(json, SseParser.Frame(id = "1", event = event, data = data))

    @Test
    fun `解码 message_appended 带会话ID与提醒卡片`() {
        val event = decode(
            "message.appended",
            """
            {"conversation_id":"c-1","message":{
                "id":"m-1","conversation_id":"c-1","role":"assistant",
                "content":"明天早上 7 点提醒你去上课","status":"completed",
                "origin":"reminder",
                "card":{"type":"reminder","task_id":"t-1","title":"去上课",
                        "due_at":"2026-01-02T07:00:00+08:00","repeat":false,
                        "missed":true,"actions":["complete","snooze_1h","snooze_tomorrow"]},
                "created_at":"2026-01-01T20:00:00+08:00"
            }}
            """.trimIndent(),
        )
        assertTrue(event is SyncEvent.MessageAppended)
        val appended = event as SyncEvent.MessageAppended
        assertEquals("c-1", appended.conversationId)
        assertEquals("m-1", appended.message.id)
        assertEquals(MessageOrigin.REMINDER, appended.message.origin)
        val card = appended.message.card
        assertTrue(card != null)
        assertEquals(ReminderCardAction.TYPE_REMINDER, card!!.type)
        assertEquals("t-1", card.taskId)
        assertEquals("去上课", card.title)
        assertTrue(card.missed)
        assertEquals(
            listOf(ReminderCardAction.COMPLETE, ReminderCardAction.SNOOZE_1H, ReminderCardAction.SNOOZE_TOMORROW),
            card.actions,
        )
    }

    @Test
    fun `解码 automation_run 卡片落到领域模型`() {
        val event = decode(
            "message.appended",
            """
            {"conversation_id":"c-1","message":{
                "id":"m-4","conversation_id":"c-1","role":"assistant",
                "content":"自动化跑完了","status":"completed",
                "origin":"automation",
                "card":{"type":"automation_run","automation_id":"a-1","run_id":"r-1",
                        "status":"failed","automation_name":"每天邮件摘要"},
                "created_at":"2026-01-01T20:00:00+08:00"
            }}
            """.trimIndent(),
        )
        val appended = event as SyncEvent.MessageAppended
        assertEquals(MessageOrigin.AUTOMATION, appended.message.origin)
        val card = appended.message.card
        assertTrue(card != null)
        assertEquals("automation_run", card!!.type)
        assertEquals("a-1", card.automationId)
        assertEquals("r-1", card.runId)
        assertEquals("failed", card.status)
        assertEquals("每天邮件摘要", card.automationName)
    }

    @Test
    fun `普通来源缺省按 chat 兜底_卡片缺省为 null`() {
        val event = decode(
            "message.appended",
            """
            {"conversation_id":"c-1","message":{
                "id":"m-2","conversation_id":"c-1","role":"assistant",
                "content":"自动化跑完了","status":"completed",
                "origin":"automation","created_at":"2026-01-01T20:00:00+08:00"
            }}
            """.trimIndent(),
        )
        val appended = event as SyncEvent.MessageAppended
        assertEquals(MessageOrigin.AUTOMATION, appended.message.origin)
        assertNull(appended.message.card)
    }

    @Test
    fun `未知来源与坏帧兜底`() {
        // 未知 origin 兜底为 chat（不让脏数据炸掉界面）
        val fallback = decode(
            "message.appended",
            """
            {"conversation_id":"c-1","message":{
                "id":"m-3","conversation_id":"c-1","role":"assistant",
                "content":"x","status":"completed","origin":"mystery",
                "created_at":"2026-01-01T20:00:00+08:00"
            }}
            """.trimIndent(),
        )
        assertEquals(MessageOrigin.CHAT, (fallback as SyncEvent.MessageAppended).message.origin)

        // 非法 JSON → 忽略整帧
        assertNull(decode("message.appended", "{not json"))
        // 未知事件名 → 忽略
        assertNull(decode("message.appended.unknown", "{}"))
    }
}
