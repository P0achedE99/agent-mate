package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.InboxActRequest
import com.poachedegg.agentmate.data.remote.dto.InboxArchiveAllRequest
import com.poachedegg.agentmate.data.remote.dto.InboxItemDto
import com.poachedegg.agentmate.data.remote.dto.InboxListDto
import com.poachedegg.agentmate.data.remote.dto.InboxSummaryDto
import com.poachedegg.agentmate.data.remote.dto.InboxAction
import com.poachedegg.agentmate.data.remote.dto.InboxKind
import com.poachedegg.agentmate.data.remote.dto.InboxResolution
import com.poachedegg.agentmate.data.remote.dto.InboxState
import com.poachedegg.agentmate.data.remote.dto.toDomain
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 收件箱 DTO 与请求体的线格式（契约 inbox 组）：样例解码（null 字段与未知
 * 枚举兜底）、动作 / 批量归档请求体的序列化形状（省略 null 字段）。
 */
class InboxDtoMappingTest {

    private val json = TestRetrofit.json

    @Test
    fun `契约样例解码_resolution与时间为null`() {
        val text = """
            {"id":"i-1","type":"reminder_due","kind":"reminder","state":"open",
             "resolution":null,"title":"到点提醒","body":"该做这件事了",
             "data":{"task_id":"t-1"},
             "read_at":null,"resolved_at":null,"archived_at":null,
             "created_at":"2026-11-28T09:00:00+08:00",
             "actions":["complete","snooze"]}
        """.trimIndent()
        val domain = json.decodeFromString(InboxItemDto.serializer(), text).toDomain()
        assertEquals("i-1", domain.id)
        assertEquals(InboxKind.REMINDER, domain.kind)
        assertEquals(InboxState.OPEN, domain.state)
        assertNull(domain.resolution)
        assertNull(domain.readAt)
        assertNull(domain.resolvedAt)
        assertNull(domain.archivedAt)
        assertEquals("t-1", domain.data["task_id"])
        assertEquals(listOf(InboxAction.COMPLETE, InboxAction.SNOOZE), domain.actions)
        assertTrue(!domain.isRead)
    }

    @Test
    fun `未知枚举按契约兜底_kind落notice_state落open动作丢弃`() {
        val text = """
            {"id":"i-2","type":"brand_new","kind":"brand_new_kind","state":"weird",
             "resolution":"brand_new_resolution","title":"t","body":"",
             "created_at":"2026-11-28T09:00:00+08:00",
             "actions":["complete","mystery_action"]}
        """.trimIndent()
        val domain = json.decodeFromString(InboxItemDto.serializer(), text).toDomain()
        assertEquals(InboxKind.NOTICE, domain.kind)
        assertEquals(InboxState.OPEN, domain.state)
        assertNull(domain.resolution)
        assertEquals(listOf(InboxAction.COMPLETE), domain.actions)
    }

    @Test
    fun `已知resolution解码到枚举_actions同值去重`() {
        val text = """
            {"id":"i-3","type":"reminder_due","kind":"reminder","state":"resolved",
             "resolution":"done","title":"t","body":"",
             "read_at":"2026-11-28T10:00:00+08:00",
             "resolved_at":"2026-11-28T10:00:00+08:00",
             "created_at":"2026-11-28T09:00:00+08:00",
             "actions":["complete","complete"]}
        """.trimIndent()
        val domain = json.decodeFromString(InboxItemDto.serializer(), text).toDomain()
        assertEquals(InboxResolution.DONE, domain.resolution)
        assertTrue(domain.isRead)
        assertEquals(listOf(InboxAction.COMPLETE), domain.actions)
    }

    @Test
    fun `列表DTO解码带unread_count`() {
        val text = """
            {"code":0,"message":"ok","data":{"list":[],"total":0,"page":1,
             "page_size":20,"unread_count":9}}
        """.trimIndent()
        val envelope = json.decodeFromString(ApiEnvelope.serializer(InboxListDto.serializer()), text)
        val page = envelope.data!!.toDomain()
        assertEquals(9, page.unreadCount)
        assertEquals(0, page.total)
        assertEquals(20, page.pageSize)
    }

    @Test
    fun `摘要DTO解码_by_kind是开放对象缺省为空map`() {
        val text = """
            {"unread":3,"open_total":2,"open_confirms":1,"open_reminders":1,
             "by_kind":{"reminder":1,"confirm":1,"notice":1}}
        """.trimIndent()
        val domain = json.decodeFromString(InboxSummaryDto.serializer(), text).toDomain()
        assertEquals(3, domain.unread)
        assertEquals(2, domain.openTotal)
        assertEquals(mapOf("reminder" to 1, "confirm" to 1, "notice" to 1), domain.byKind)

        // by_kind 字段整体缺省：领域侧兜底为空 map（页签全 0）
        val without = """
            {"unread":0,"open_total":0,"open_confirms":0,"open_reminders":0}
        """.trimIndent()
        val emptyKind = json.decodeFromString(InboxSummaryDto.serializer(), without).toDomain()
        assertEquals(emptyMap<String, Int>(), emptyKind.byKind)
    }

    @Test
    fun `动作请求体_snooze带分钟_complete省略分钟`() {
        assertEquals(
            """{"action":"snooze","snooze_minutes":60}""",
            json.encodeToString(InboxActRequest.serializer(), InboxActRequest(action = "snooze", snoozeMinutes = 60)),
        )
        assertEquals(
            """{"action":"complete"}""",
            json.encodeToString(InboxActRequest.serializer(), InboxActRequest(action = "complete", snoozeMinutes = null)),
        )
    }

    @Test
    fun `批量归档请求体_全空序列化为空对象`() {
        assertEquals("{}", json.encodeToString(InboxArchiveAllRequest.serializer(), InboxArchiveAllRequest()))
        assertEquals(
            """{"kind":"reminder","state":"open"}""",
            json.encodeToString(
                InboxArchiveAllRequest.serializer(),
                InboxArchiveAllRequest(kind = "reminder", state = "open"),
            ),
        )
    }
}
