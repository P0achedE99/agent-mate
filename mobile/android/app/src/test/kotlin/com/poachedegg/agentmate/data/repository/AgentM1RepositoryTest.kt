package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.remote.AgentApi
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.SseClient
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.AgentModelConfig
import kotlinx.coroutines.CoroutineName
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/** 智能体仓库单测（第二批）：variables 回显、头像提交与清除、force 删除、头像上传 */
class AgentM1RepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repo: AgentRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        repo = AgentRepositoryImpl(
            agentApi = TestRetrofit.agentApi(server.url("/api/v1/").toString()),
            agentAvatarApi = TestRetrofit.agentAvatarApi(server.url("/api/v1/").toString()),
            fileApi = TestRetrofit.retrofit(server.url("/api/v1/").toString()).create(FileApi::class.java),
            json = TestRetrofit.json,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    private val agentJson = """
        {"code":0,"message":"ok","data":{
          "id":"a-1","name":"变量助手","description":"","avatar_file_id":"file-1",
          "avatar_url":"https://minio/tmp/avatar","variables":["名字","角色"],
          "system_prompt":"你是{{名字}}，角色是{{角色}}",
          "model_config":{"provider_id":"p-1","model_id":"m-1","temperature":0.7,"top_p":1,"max_output_tokens":1024},
          "greeting":"","suggested_questions":[],"enabled_tools":["get_weather"],
          "is_builtin":false,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
    """.trimIndent()

    @Test
    fun `详情解析 variables 与 avatar_url`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(agentJson).build())
        val agent = repo.getAgent("a-1").getOrThrow()
        assertEquals(listOf("名字", "角色"), agent.variables)
        assertEquals("https://minio/tmp/avatar", agent.avatarUrl)
        assertTrue("get_weather" in agent.enabledTools)
    }

    @Test
    fun `创建智能体提交头像文件 ID`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(agentJson).build())
        repo.createAgent(
            AgentForm(
                name = "变量助手",
                description = "",
                avatarFileId = "file-1",
                systemPrompt = "你是{{名字}}",
                modelConfig = AgentModelConfig("p-1", "m-1", 0.7, 1.0, 1024),
                greeting = "",
                suggestedQuestions = emptyList(),
                enabledTools = emptyList(),
            ),
        ).getOrThrow()

        val body = TestRetrofit.json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertEquals("file-1", body["avatar_file_id"]!!.jsonPrimitive.content)
        assertEquals("你是{{名字}}", body["system_prompt"]!!.jsonPrimitive.content)
        // variables 只读，不随创建提交
        assertTrue(body["variables"] == null)
    }

    @Test
    fun `清除头像显式携带 avatar_file_id null`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(agentJson).build())
        repo.updateAgent(
            "a-1",
            AgentForm(
                name = "变量助手",
                description = "",
                clearAvatar = true,
                systemPrompt = "x",
                modelConfig = null,
                greeting = "",
                suggestedQuestions = emptyList(),
                enabledTools = emptyList(),
            ),
        ).getOrThrow()

        val recorded = server.takeRequest()
        assertEquals("PATCH", recorded.method)
        val body = TestRetrofit.json.parseToJsonElement(recorded.body!!.utf8()).jsonObject
        assertTrue("avatar_file_id 字段必须存在", body.containsKey("avatar_file_id"))
        assertTrue("应为显式 null", body["avatar_file_id"].toString() == "null")
    }

    @Test
    fun `force 删除带查询参数`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body("""{"code":0,"message":"ok","data":null}""").build())
        repo.deleteAgent("a-1", force = true).getOrThrow()
        assertEquals("/api/v1/agents/a-1?force=true", server.takeRequest().target)
    }

    @Test
    fun `头像上传走 avatar 用途`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201).body(
                """{"code":0,"message":"ok","data":{"id":"file-9","file_name":"a.jpg","mime_type":"image/jpeg",
                   "size_bytes":10,"purpose":"avatar","created_at":"2026-01-01T00:00:00Z"}}""",
            ).build(),
        )
        val fileId = repo.uploadAvatar(byteArrayOf(1), "a.jpg", "image/jpeg").getOrThrow()
        assertEquals("file-9", fileId)
        val recorded = server.takeRequest()
        val text = recorded.body!!.utf8()
        assertTrue("multipart 应带 purpose=avatar", text.contains("avatar"))
        assertEquals("/api/v1/files", recorded.target)
    }

    /** 删除 409 冲突：data 里的 conversation_count 可解析（第三批 UI 桩测的数据通路） */
    @Test
    fun `删除冲突的 409 错误包带会话数`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(409).body(
                """{"code":12100,"message":"还有会话在使用这个智能体","data":{"conversation_count":3}}""",
            ).build(),
        )
        // deleteAgent 返回 Result，不抛异常；从 Result 里取失败原因
        val error = repo.deleteAgent("a-1").exceptionOrNull()
        val apiError = error as? ApiException ?: throw AssertionError("应为 ApiException")
        assertEquals(409, apiError.httpStatus)
        val count = (apiError.data as? kotlinx.serialization.json.JsonObject)
            ?.get("conversation_count")?.jsonPrimitive?.content
        assertEquals("3", count)
    }

    /** 同步通道与真实网络栈组装的冒烟（与 ChatViewModel/HomeViewModel 测试共用装配形状） */
    @Test
    fun `同步通道管理器可由桩依赖构造`() {
        val manager = SyncChannelManager(
            sseClient = SseClient(OkHttpClient()),
            tokenStore = InMemoryTokenStore(),
            json = TestRetrofit.json,
            baseUrl = server.url("/api/v1/").toString(),
            sessionGate = com.poachedegg.agentmate.data.sync.SessionGate(),
                ioDispatcher = Dispatchers.IO,
            scope = CoroutineScope(SupervisorJob() + Dispatchers.IO + CoroutineName("test")),
        )
        manager.stop()
    }
}
