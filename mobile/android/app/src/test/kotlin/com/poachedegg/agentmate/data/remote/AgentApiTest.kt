package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentCloneRequest
import com.poachedegg.agentmate.data.remote.dto.AgentCreateRequest
import com.poachedegg.agentmate.data.remote.dto.AgentModelConfigDto
import com.poachedegg.agentmate.data.remote.dto.AgentUpdateRequest
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/** 智能体接口形状测试 */
class AgentApiTest {

    private lateinit var server: MockWebServer
    private lateinit var api: AgentApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        api = TestRetrofit.agentApi(server.url("/api/v1/").toString())
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun RecordedRequest.jsonBody(): kotlinx.serialization.json.JsonObject =
        TestRetrofit.json.parseToJsonElement(body!!.utf8()).jsonObject

    private val agentJson = """
        {"code":0,"message":"ok","data":{
          "id":"a-1","name":"通用助手","description":"","avatar_file_id":null,
          "system_prompt":"你是助手","model_config":{"provider_id":"","model_id":"",
          "temperature":0.7,"top_p":1,"max_output_tokens":4096},
          "greeting":"你好","suggested_questions":["帮我写周报"],
          "enabled_tools":["web_search","fetch_url","get_current_time","calculator"],
          "is_builtin":true,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
    """.trimIndent()

    @Test
    fun `列表带分页参数并解析内置标记`() = runBlocking {
        val agentData = agentJson.substringAfter("\"data\":").substringBeforeLast("}")
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$agentData],"total":1,"page":1,"page_size":20}}""")
                .build(),
        )

        val envelope = api.listAgents(page = 1, pageSize = 20)

        val agent = envelope.data!!.list.single()
        assertTrue(agent.isBuiltin)
        assertEquals("", agent.modelConfig.providerId)
        assertEquals(4, agent.enabledTools.size)

        val recorded = server.takeRequest()
        assertEquals("/api/v1/agents?page=1&page_size=20", recorded.target)
    }

    @Test
    fun `详情走 GET 路径`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(agentJson).build())

        api.getAgent("a-1")

        val recorded = server.takeRequest()
        assertEquals("GET", recorded.method)
        assertEquals("/api/v1/agents/a-1", recorded.target)
    }

    @Test
    fun `新建智能体请求体按契约序列化`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(agentJson).build())

        api.createAgent(
            AgentCreateRequest(
                name = "我的助手",
                description = "测试",
                systemPrompt = "你是助手",
                modelConfig = AgentModelConfigDto(
                    providerId = "p-1",
                    modelId = "deepseek-chat",
                    temperature = 0.5,
                    topP = 0.9,
                    maxOutputTokens = 2048,
                ),
                greeting = null,
                suggestedQuestions = listOf("帮我写周报"),
                enabledTools = listOf("web_search", "calculator"),
            ),
        )

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/agents", recorded.target)
        val body = recorded.jsonBody()
        assertEquals("我的助手", body["name"]!!.jsonPrimitive.content)
        val config = body["model_config"]!!.jsonObject
        assertEquals("p-1", config["provider_id"]!!.jsonPrimitive.content)
        assertEquals("deepseek-chat", config["model_id"]!!.jsonPrimitive.content)
        assertEquals("0.5", config["temperature"]!!.jsonPrimitive.content)
        assertEquals("0.9", config["top_p"]!!.jsonPrimitive.content)
        assertEquals("2048", config["max_output_tokens"]!!.jsonPrimitive.content)
        assertEquals("web_search", body["enabled_tools"]!!.jsonArray[0].jsonPrimitive.content)
        // 可选字段为 null 时不应出现（explicitNulls = false）
        assertTrue(!body.containsKey("greeting"))
        assertTrue(!body.containsKey("avatar_file_id"))
    }

    @Test
    fun `修改智能体走 PATCH`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(agentJson).build())

        api.updateAgent("a-2", AgentUpdateRequest(name = "改名"))

        val recorded = server.takeRequest()
        assertEquals("PATCH", recorded.method)
        assertEquals("/api/v1/agents/a-2", recorded.target)
        assertEquals("改名", recorded.jsonBody()["name"]!!.jsonPrimitive.content)
    }

    @Test
    fun `删除智能体走 DELETE`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"成功","data":null}""")
                .build(),
        )

        api.deleteAgent("a-2")

        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/agents/a-2", recorded.target)
    }

    @Test
    fun `克隆走契约路径且可带名称`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(agentJson).build())

        api.cloneAgent("a-1", AgentCloneRequest(name = null))

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/agents/a-1/clone", recorded.target)
        // name 缺省时不携带字段（服务端默认「原名称 - 副本」）
        assertTrue(!recorded.jsonBody().containsKey("name"))
    }
}
