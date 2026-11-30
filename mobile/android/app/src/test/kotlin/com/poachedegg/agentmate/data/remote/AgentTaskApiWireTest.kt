package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentTaskActionRequest
import com.poachedegg.agentmate.data.remote.dto.AgentTaskConstraintsDto
import com.poachedegg.agentmate.data.remote.dto.AgentTaskCreateRequest
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 自主任务接口线格式测试（MockWebServer，不连真实服务）：resume 的放宽参数
 * 只在给了值时发送（0 也发送）、delete 只打终态且 409/14104 的业务码透出、
 * 创建请求的约束（时限 + 费用上限）与详情解码（steps_total / report_status /
 * 回填的汇报消息 ID）。
 */
class AgentTaskApiWireTest {

    private lateinit var server: MockWebServer
    private lateinit var api: AgentTaskApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        api = TestRetrofit.agentTaskApi(server.url("/api/v1/").toString())
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun RecordedRequest.jsonBody(): kotlinx.serialization.json.JsonObject =
        TestRetrofit.json.parseToJsonElement(body!!.utf8()).jsonObject

    /** 与契约 AgentTaskDetailResponse 同形的最小详情包体 */
    private val detailJson = """
        {"code":0,"message":"ok","data":{
          "id":"t-1","conversation_id":"conv-1","agent_id":"a-1","goal":"整理周报",
          "constraints":{"max_rounds":20,"time_limit_minutes":60,"cost_limit":500},
          "status":"paused","pause_reason":"limit","guidance":null,
          "rounds_used":8,"steps_total":3,"interrupted_count":0,"duration_ms":null,
          "usage":null,"cost_amount":null,"result":null,"error_message":null,
          "report_status":"pending","dispatch_message_id":null,"report_message_id":null,
          "started_at":"2026-01-01T00:01:00Z","finished_at":null,
          "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:02:00Z","steps":[]}}
    """.trimIndent()

    @Test
    fun `resume的放宽参数只在给了值时发送_0也发送`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(detailJson).build())
        // 全空：请求体里不带 max_rounds / cost_limit（服务端沿用原约束）
        api.resumeAgentTask("t-1", AgentTaskActionRequest())
        var request = server.takeRequest()
        assertEquals("/api/v1/agent-tasks/t-1/resume", request.target)
        var body = request.jsonBody()
        assertFalse(body.containsKey("guidance"))
        assertFalse(body.containsKey("max_rounds"))
        assertFalse(body.containsKey("cost_limit"))

        server.enqueue(MockResponse.Builder().code(200).body(detailJson).build())
        // 显式填 0：要发送（服务端口径 = 不限制），与「留空沿用」区分
        api.resumeAgentTask("t-1", AgentTaskActionRequest(maxRounds = 20, costLimit = 0))
        request = server.takeRequest()
        body = request.jsonBody()
        assertEquals(20, body["max_rounds"]!!.jsonPrimitive.content.toInt())
        assertEquals(0, body["cost_limit"]!!.jsonPrimitive.content.toInt())
    }

    @Test
    fun `delete打终态删除路径_204经仓库层解包成功`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(204).build())
        val repository = com.poachedegg.agentmate.data.repository.AgentTaskRepositoryImpl(api, TestRetrofit.json)
        val result = repository.delete("t-1")
        assertEquals("/api/v1/agent-tasks/t-1", server.takeRequest().target)
        assertTrue(result.isSuccess)
    }

    @Test
    fun `delete非终态409经仓库层透出业务码与中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(409)
                .body("""{"code":14104,"message":"任务尚未结束，请先取消再删除","data":null}""")
                .build(),
        )
        // 走仓库层（与界面同一调用路径）：错误体按统一错误包解出业务码与中文说明
        val repository = com.poachedegg.agentmate.data.repository.AgentTaskRepositoryImpl(api, TestRetrofit.json)
        val result = repository.delete("t-1")
        val exception = result.exceptionOrNull() as ApiException
        assertEquals(14104, exception.businessCode)
        assertEquals(409, exception.httpStatus)
        assertEquals("任务尚未结束，请先取消再删除", exception.message)
    }

    @Test
    fun `创建请求带时限与费用上限约束_全空省略constraints`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(detailJson).build())
        api.createAgentTask(
            AgentTaskCreateRequest(
                agentId = "a-1",
                goal = "整理周报",
                constraints = AgentTaskConstraintsDto(timeLimitMinutes = 60, costLimit = 500),
            ),
        )
        val body = server.takeRequest().jsonBody()
        assertEquals(60, body["constraints"]!!.jsonObject["time_limit_minutes"]!!.jsonPrimitive.content.toInt())
        assertEquals(500, body["constraints"]!!.jsonObject["cost_limit"]!!.jsonPrimitive.content.toInt())

        // 没有约束：constraints 整体省略（explicitNulls=false）
        server.enqueue(MockResponse.Builder().code(200).body(detailJson).build())
        api.createAgentTask(AgentTaskCreateRequest(agentId = "a-1", goal = "目标"))
        assertFalse(server.takeRequest().jsonBody().containsKey("constraints"))
    }

    @Test
    fun `详情解码约束与回填字段`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(detailJson).build())
        val detail = unwrap(TestRetrofit.json) { api.getAgentTask("t-1") }
        assertEquals(20, detail.constraints?.maxRounds)
        assertEquals(60, detail.constraints?.timeLimitMinutes)
        assertEquals(500, detail.constraints?.costLimit)
        assertEquals("paused", detail.status)
        assertEquals("limit", detail.pauseReason)
        assertEquals(8, detail.roundsUsed)
        assertEquals(3, detail.stepsTotal)
        assertEquals("pending", detail.reportStatus)
        assertNull(detail.reportMessageId)
        assertNull(detail.dispatchMessageId)
    }

    @Test
    fun `pause带指示的请求体与路径`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(detailJson).build())
        api.pauseAgentTask("t-1", AgentTaskActionRequest(guidance = "暂停前先保存草稿"))
        val request = server.takeRequest()
        assertEquals("/api/v1/agent-tasks/t-1/pause", request.target)
        assertEquals(
            "暂停前先保存草稿",
            request.jsonBody()["guidance"]!!.jsonPrimitive.content,
        )
        // 仓库层的空 body 也以 {} 发送（请求体可省略，这里显式空对象）
        server.enqueue(MockResponse.Builder().code(200).body(detailJson).build())
        api.pauseAgentTask("t-1", AgentTaskActionRequest())
        assertTrue(server.takeRequest().jsonBody().isEmpty())
        Unit
    }
}
