package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * `agent.updated`（智能体形象变更，生成头像换上后触发）的解码：
 * SSE 帧 → SyncEvent.AgentUpdated。契约载荷只有 agent_id，新的头像地址与
 * 主题色由订阅方重新拉取；未知事件仍被忽略。
 */
class AgentUpdatedDecodeTest {

    /** 与 NetworkModule 提供的 Json 配置一致（ignoreUnknownKeys + explicitNulls=false） */
    private val json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    private fun decode(event: String, data: String): SyncEvent? =
        SseEventDecoder.decodeSync(json, SseParser.Frame(id = "1", event = event, data = data))

    @Test
    fun `解码 agent_updated 带智能体ID`() {
        val event = decode(
            "agent.updated",
            """{"agent_id":"0197b7e0-0000-7000-8000-000000000001"}""",
        )
        assertTrue(event is SyncEvent.AgentUpdated)
        assertEquals(
            "0197b7e0-0000-7000-8000-000000000001",
            (event as SyncEvent.AgentUpdated).agentId,
        )
    }

    @Test
    fun `载荷带未知字段仍可解码`() {
        // 服务端后续加字段不应炸掉老客户端的通道
        val event = decode(
            "agent.updated",
            """{"agent_id":"a-1","theme_color":"#fdd450"}""",
        )
        assertEquals("a-1", (event as? SyncEvent.AgentUpdated)?.agentId)
    }

    @Test
    fun `缺 agent_id 字段的帧忽略`() {
        // 形状不符（旧后端 / 脏数据）→ 解析失败按忽略处理，不炸通道
        assertNull(decode("agent.updated", "{}"))
    }

    @Test
    fun `未知事件名与坏帧仍被忽略`() {
        // 事件名不在同步名单里时整帧忽略
        assertNull(decode("agent.updated.unknown", """{"agent_id":"a-1"}"""))
        // 非法 JSON → 忽略整帧
        assertNull(decode("agent.updated", "{not json"))
        // 心跳照常
        assertEquals(SyncEvent.Ping, decode("ping", ""))
    }
}
