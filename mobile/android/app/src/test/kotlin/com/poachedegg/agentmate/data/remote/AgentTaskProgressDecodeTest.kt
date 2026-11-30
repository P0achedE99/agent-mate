package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentTaskStepStatus
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStepType
import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * `agent_task.progress` 同步事件与任务卡片字段的解码：SSE 帧 → 事件（步骤
 * 整页替换、缺省字段兜底不炸通道）；task / task_confirm 卡片字段的驼峰映射
 * 与未知枚举兜底。
 */
class AgentTaskProgressDecodeTest {

    /** 与 NetworkModule 提供的 Json 配置一致（ignoreUnknownKeys + explicitNulls=false） */
    private val json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    private fun decode(event: String, data: String): SyncEvent? =
        SseEventDecoder.decodeSync(json, SseParser.Frame(id = "1", event = event, data = data))

    @Test
    fun `解码progress事件带全部步骤与状态`() {
        val event = decode(
            "agent_task.progress",
            """
            {"task_id":"t-1","status":"running","steps":[
                {"index":1,"type":"think","title":"拆解目标","status":"done",
                 "input_summary":"目标原文","output_summary":"计划","duration_ms":120,
                 "created_at":"2026-01-01T00:00:00Z"},
                {"index":2,"type":"tool","title":"搜索","status":"running"},
                {"index":3,"title":"已达工具调用轮数上限，本次未执行","status":"skipped"}
            ]}
            """.trimIndent(),
        )
        assertTrue(event is SyncEvent.AgentTaskProgress)
        val progress = event as SyncEvent.AgentTaskProgress
        assertEquals("t-1", progress.taskId)
        assertEquals("running", progress.status)
        assertEquals(3, progress.steps.size)

        assertEquals(AgentTaskStepType.THINK, progress.steps[0].type)
        assertEquals("目标原文", progress.steps[0].inputSummary)
        assertEquals(120L, progress.steps[0].durationMs)
        assertEquals("2026-01-01T00:00:00Z", progress.steps[0].createdAt)

        assertEquals(AgentTaskStepType.TOOL, progress.steps[1].type)
        assertEquals(AgentTaskStepStatus.RUNNING, progress.steps[1].status)

        // 事件步骤的 type 可省略：兜底为消息，不炸通道
        assertEquals(AgentTaskStepType.MESSAGE, progress.steps[2].type)
        assertEquals(AgentTaskStepStatus.SKIPPED, progress.steps[2].status)
        assertEquals("", progress.steps[2].createdAt)
    }

    @Test
    fun `未知步骤状态与类型兜底_未知事件名忽略`() {
        val event = decode(
            "agent_task.progress",
            """{"task_id":"t-1","status":"completed","steps":[
                {"index":1,"type":"unknown-type","title":"步骤","status":"weird"}
            ]}""",
        )
        val progress = event as SyncEvent.AgentTaskProgress
        assertEquals(AgentTaskStepType.MESSAGE, progress.steps[0].type)
        // 未知状态兜底为 running（按「还没有结果」处理）
        assertEquals(AgentTaskStepStatus.RUNNING, progress.steps[0].status)
        // steps 缺省为空列表（契约 required，但解码不硬性依赖）
        val bare = decode("agent_task.progress", """{"task_id":"t-2","status":"queued","steps":[]}""")
        assertEquals(0, (bare as SyncEvent.AgentTaskProgress).steps.size)
        // 非法 JSON → 忽略整帧
        assertNull(decode("agent_task.progress", "{not json"))
    }

    @Test
    fun `task与task_confirm卡片字段映射`() {
        val event = decode(
            "message.appended",
            """
            {"conversation_id":"conv-1","message":{
                "id":"m-1","conversation_id":"conv-1","role":"assistant",
                "content":"任务完成","status":"completed","origin":"task",
                "card":{"type":"task_confirm","task_id":"t-1",
                        "conversation_id":"conv-head","call_id":"call-1",
                        "tool_name":"web_search","summary":"敏感操作",
                        "actions":["approve","reject"]},
                "created_at":"2026-01-01T20:00:00+08:00"
            }}
            """.trimIndent(),
        )
        val message = (event as SyncEvent.MessageAppended).message
        // origin=task 不再落到兜底 chat
        assertEquals(MessageOrigin.TASK, message.origin)
        assertEquals(MessageRole.ASSISTANT, message.role)
        val card = message.card!!
        assertEquals("task_confirm", card.type)
        assertEquals("t-1", card.taskId)
        // 确认接口的路径参数：卡片里的无头会话 ID 与调用 ID
        assertEquals("conv-head", card.conversationId)
        assertEquals("call-1", card.callId)
        assertEquals("web_search", card.toolName)
        assertEquals("敏感操作", card.summary)
        assertEquals(listOf("approve", "reject"), card.actions)
        assertNull(card.resolution)
    }

    @Test
    fun `回写后的卡片带resolution与空actions_历史兼容origin兜底`() {
        val event = decode(
            "message.updated",
            """
            {"conversation_id":"conv-1","message":{
                "id":"m-1","conversation_id":"conv-1","role":"assistant",
                "content":"任务完成","status":"completed","origin":"task",
                "card":{"type":"task_confirm","task_id":"t-1",
                        "conversation_id":"conv-head","call_id":"call-1",
                        "tool_name":"web_search","resolution":"approved","actions":[]},
                "created_at":"2026-01-01T20:00:00+08:00"
            }}
            """.trimIndent(),
        )
        val card = (event as SyncEvent.MessageUpdated).message.card!!
        assertEquals("approved", card.resolution)
        assertEquals(0, card.actions.size)

        // 兼容保留的 task_report 走既有映射
        val legacy = decode(
            "message.appended",
            """
            {"conversation_id":"conv-1","message":{
                "id":"m-2","conversation_id":"conv-1","role":"assistant",
                "content":"旧的汇报","status":"completed","origin":"task_report",
                "created_at":"2026-01-01T20:00:00+08:00"
            }}
            """.trimIndent(),
        )
        assertEquals(MessageOrigin.TASK_REPORT, (legacy as SyncEvent.MessageAppended).message.origin)
    }
}
