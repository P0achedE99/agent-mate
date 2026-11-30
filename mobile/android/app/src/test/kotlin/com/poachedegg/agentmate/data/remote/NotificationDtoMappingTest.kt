package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.NotificationDto
import com.poachedegg.agentmate.data.remote.dto.NotificationListDto
import com.poachedegg.agentmate.data.remote.dto.notificationDataOf
import com.poachedegg.agentmate.data.remote.dto.toDomain
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 通知 DTO 与领域模型的换算（契约 notifications 组）：`data` 字段（早期占位
 * 契约的 `extra` 已废弃）原样透传并拍平成字符串映射；unread_count 透传。
 */
class NotificationDtoMappingTest {

    private val json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    @Test
    fun `契约样例解码_data字段与已读时间`() {
        val text = """
            {"id":"n-1","type":"reminder_due","title":"提醒","body":"交报告",
             "data":{"task_id":"t-1","conversation_id":"c-1"},
             "read_at":null,"created_at":"2026-11-28T09:00:00+08:00"}
        """.trimIndent()
        val dto = json.decodeFromString(NotificationDto.serializer(), text)
        assertEquals("n-1", dto.id)
        assertEquals("reminder_due", dto.type)
        assertEquals("t-1", dto.data?.get("task_id")?.jsonPrimitive?.content)
        assertTrue(dto.readAt == null)
    }

    @Test
    fun `未知字段被忽略未知类型原样保留`() {
        val text = """
            {"id":"n-2","type":"brand_new_type","title":"t","body":"","data":null,
             "resolved_at":"2026-11-28T10:00:00+08:00","archived_at":null,
             "created_at":"2026-11-28T09:00:00+08:00"}
        """.trimIndent()
        val dto = json.decodeFromString(NotificationDto.serializer(), text)
        assertEquals("brand_new_type", dto.type)
        val domain = dto.toDomain()
        assertEquals("brand_new_type", domain.type)
        assertTrue(domain.data.isEmpty())
        assertTrue(domain.body.isEmpty())
    }

    @Test
    fun `data对象拍平成字符串映射标量取内容`() {
        val dto = NotificationDto(
            id = "n-3",
            type = "automation_finished",
            title = "自动化",
            body = "完成",
            data = notificationDataOf("automation_id" to "a-1", "count" to "3"),
            createdAt = "2026-11-28T09:00:00+08:00",
        )
        val domain = dto.toDomain()
        assertEquals("a-1", domain.data["automation_id"])
        assertEquals("3", domain.data["count"])
    }

    @Test
    fun `列表DTO换算保留unread_count`() {
        val listDto = NotificationListDto(
            list = listOf(
                NotificationDto(
                    id = "n-1", type = "system", title = "t", body = "",
                    data = kotlinx.serialization.json.JsonObject(mapOf("k" to JsonPrimitive("v"))),
                    createdAt = "2026-11-28T09:00:00+08:00",
                ),
            ),
            total = 1,
            page = 1,
            pageSize = 20,
            unreadCount = 4,
        )
        val domain = listDto.toDomain()
        assertEquals(1, domain.items.size)
        assertEquals("v", domain.items[0].data["k"])
        assertEquals(4, domain.unreadCount)
    }

    @Test
    fun `已读时间非空即视为已读`() {
        val unread = NotificationDto(id = "a", type = "system", title = "t", createdAt = "c").toDomain()
        assertTrue(!unread.isRead)
        val read = NotificationDto(id = "b", type = "system", title = "t", readAt = "r", createdAt = "c").toDomain()
        assertTrue(read.isRead)
    }
}
