package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ConversationDto
import com.poachedegg.agentmate.data.remote.dto.toDomain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/**
 * 会话摘要（AgentBrief）新增的可空主题色 theme_color（#rrggbb，契约必带键、
 * 值可空）的解码：有值 / 显式 null / 键缺失三种都要成立——键缺失出现在
 * 旧版本写入的离线缓存载荷里，按 null 解码且不影响会话其余字段。
 */
class AgentBriefThemeColorDecodeTest {

    /** 与 NetworkModule 提供的 Json 配置一致（ignoreUnknownKeys + explicitNulls=false） */
    private val json = TestRetrofit.json

    private fun decodeConversation(payload: String): ConversationDto =
        json.decodeFromString(ConversationDto.serializer(), payload)

    /** 服务端会话响应的形状：agent 里 theme_color 可有可无 */
    private fun payload(agentJson: String): String = """
        {
          "id": "c-1",
          "agent_id": "a-1",
          "agent": $agentJson,
          "title": "会话",
          "pinned": false,
          "archived": false,
          "created_at": "2026-01-01T00:00:00Z",
          "updated_at": "2026-01-01T00:00:00Z"
        }
    """.trimIndent()

    @Test
    fun `theme_color 有值时解码进摘要并映射领域模型`() {
        val dto = decodeConversation(payload("""{"id":"a-1","name":"通用助手","theme_color":"#fdd450"}"""))
        assertEquals("#fdd450", dto.agent.themeColor)
        assertEquals("#fdd450", dto.agent.toDomain().themeColor)
    }

    @Test
    fun `theme_color 显式为 null 时解码为 null`() {
        val dto = decodeConversation(payload("""{"id":"a-1","name":"通用助手","theme_color":null}"""))
        assertNull(dto.agent.themeColor)
        assertNull(dto.agent.toDomain().themeColor)
    }

    @Test
    fun `theme_color 键缺失时按 null 解码且会话照常读出`() {
        // 旧版本写入的缓存载荷 / 老后端响应都没有这个键
        val dto = decodeConversation(payload("""{"id":"a-1","name":"通用助手"}"""))
        assertNull(dto.agent.themeColor)
        assertEquals("通用助手", dto.agent.name)
        val conversation = dto.toDomain()
        assertEquals("会话", conversation.title)
        assertNull(conversation.agent.themeColor)
    }

    @Test
    fun `写回线格式时主题色原样往返`() {
        // 缓存写入走领域模型 → DTO 序列化，主题色不能在往返里丢
        val original = decodeConversation(payload("""{"id":"a-1","name":"通用助手","theme_color":"#88aaff"}"""))
        val encoded = json.encodeToString(ConversationDto.serializer(), original)
        assertEquals("#88aaff", decodeConversation(encoded).agent.themeColor)
    }
}
