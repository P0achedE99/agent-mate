package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesActionItemDto
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesDto
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesTodosRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.toDomain
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 会议纪要请求体与返回的线格式（契约 voice-notes 组的 minutes 一族）：
 * PUT 整份提交体（null 字段省略、id/todo_id 原样回传）、建待办请求体
 * （省略 = 全部未建）、纪要样例解码与领域换算。
 */
class VoiceNoteMinutesWireTest {

    private val json = TestRetrofit.json

    @Test
    fun `PUT保存体_缺省字段省略_事项原样回传`() {
        val body = VoiceNoteMinutesUpdateRequest(
            title = "周会",
            summary = "摘要",
            topics = listOf("要点一"),
            decisions = emptyList(),
            actionItems = listOf(
                VoiceNoteMinutesActionItemDto(id = "i-1", title = "写周报", owner = null, dueDate = null, todoId = "todo-9"),
                VoiceNoteMinutesActionItemDto(id = null, title = "新事项", owner = "小明", dueDate = "2026-11-30T18:00:00+08:00", todoId = null),
            ),
        )
        val text = json.encodeToString(VoiceNoteMinutesUpdateRequest.serializer(), body)
        assertTrue(text.contains("\"title\":\"周会\""))
        assertTrue(text.contains("\"todo_id\":\"todo-9\""))
        assertTrue(text.contains("\"due_date\":\"2026-11-30T18:00:00+08:00\""))
        // null 字段省略（explicitNulls=false）：无主的 id 与 owner 不出现在线上
        assertTrue(!text.contains("\"id\":null"))
        assertTrue(!text.contains("\"owner\":null"))
        assertTrue(!text.contains("\"todo_id\":null"))
    }

    @Test
    fun `建待办请求体_itemIds省略与给定的两种形状`() {
        assertEquals(
            "{}",
            json.encodeToString(VoiceNoteMinutesTodosRequest.serializer(), VoiceNoteMinutesTodosRequest(itemIds = null)),
        )
        assertEquals(
            """{"item_ids":["i-1","i-2"]}""",
            json.encodeToString(
                VoiceNoteMinutesTodosRequest.serializer(),
                VoiceNoteMinutesTodosRequest(itemIds = listOf("i-1", "i-2")),
            ),
        )
    }

    @Test
    fun `纪要样例解码_动作事项透传`() {
        val text = """
            {"note_id":"n-1","title":"周会","summary":"讨论了排期",
             "topics":["排期"],"decisions":["下周一上线"],
             "action_items":[
               {"id":"i-1","title":"写周报","owner":"小明","due_date":"2026-11-30T18:00:00+08:00","todo_id":null},
               {"id":"i-2","title":"订会议室","owner":null,"due_date":null,"todo_id":"todo-9"}
             ],
             "source":"manual","usage":null,
             "created_at":"2026-11-28T09:00:00+08:00","updated_at":"2026-11-28T09:00:00+08:00"}
        """.trimIndent()
        val minutes = json.decodeFromString(VoiceNoteMinutesDto.serializer(), text).toDomain()
        assertEquals("周会", minutes.title)
        assertEquals(listOf("排期"), minutes.topics)
        assertEquals(2, minutes.actionItems.size)
        assertEquals("小明", minutes.actionItems[0].owner)
        assertNull(minutes.actionItems[0].todoId)
        assertEquals("todo-9", minutes.actionItems[1].todoId)
        assertTrue(minutes.actionItems[1].isBuilt)
    }

    @Test
    fun `未知来源兜底为auto未知字段被忽略`() {
        val text = """
            {"note_id":"n-2","title":"t","summary":"","topics":[],"decisions":[],
             "action_items":[],"source":"brand_new_source","usage":{"total_tokens":1},
             "created_at":"2026-11-28T09:00:00+08:00","updated_at":"2026-11-28T09:00:00+08:00",
             "brand_new_field":1}
        """.trimIndent()
        val minutes = json.decodeFromString(VoiceNoteMinutesDto.serializer(), text).toDomain()
        assertEquals(com.poachedegg.agentmate.model.VoiceNoteMinutesSource.AUTO, minutes.source)
    }
}
