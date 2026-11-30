package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.ReplyTone
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/** 智能体仓库测试：分页聚合、表单序列化、克隆与删除的错误传播 */
class AgentRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repository: AgentRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        repository = AgentRepositoryImpl(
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

    private fun agentJson(id: String, builtin: Boolean) = """
        {"code":0,"message":"ok","data":{
          "id":"$id","name":"助手 $id","description":"","avatar_file_id":null,
          "system_prompt":"","model_config":{"provider_id":"","model_id":"",
          "temperature":0.7,"top_p":1,"max_output_tokens":4096},
          "greeting":"","suggested_questions":[],"enabled_tools":[],
          "is_builtin":$builtin,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
    """.trimIndent()

    @Test
    fun `列表跨页聚合直到取满 total`() = runBlocking {
        // 第一页 1 条（total 2），第二页 1 条（total 2）
        val a = agentJson("a-1", builtin = true).substringAfter("\"data\":").substringBeforeLast("}")
        val b = agentJson("a-2", builtin = false).substringAfter("\"data\":").substringBeforeLast("}")
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$a],"total":2,"page":1,"page_size":1}}""")
                .build(),
        )
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$b],"total":2,"page":2,"page_size":1}}""")
                .build(),
        )

        val result = repository.listAgents()

        val agents = result.getOrThrow()
        assertEquals(2, agents.size)
        assertEquals(listOf(true, false), agents.map { it.isBuiltin })
        // 两次分页请求，第二页带 page=2
        val first = server.takeRequest()
        val second = server.takeRequest()
        assertEquals("/api/v1/agents?page=1&page_size=100", first.target)
        assertEquals("/api/v1/agents?page=2&page_size=100", second.target)
    }

    @Test
    fun `列表跨页漂移出重复id时去重`() = runBlocking {
        val a = agentJson("a-1", builtin = true).substringAfter("\"data\":").substringBeforeLast("}")
        val b = agentJson("a-2", builtin = false).substringAfter("\"data\":").substringBeforeLast("}")
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$a],"total":2,"page":1,"page_size":1}}""")
                .build(),
        )
        // 翻页期间 a-1 漂移进第二页：原始累加 3 条，去重后应剩 2 条
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$b,$a],"total":2,"page":2,"page_size":2}}""")
                .build(),
        )

        val agents = repository.listAgents().getOrThrow()

        assertEquals(listOf("a-1", "a-2"), agents.map { it.id })
    }

    @Test
    fun `详情映射内置与工具标识`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{
                      "id":"a-1","name":"通用助手","description":"什么都能聊","avatar_file_id":null,
                      "system_prompt":"你是助手","model_config":{"provider_id":"","model_id":"",
                      "temperature":0.7,"top_p":1,"max_output_tokens":4096},
                      "greeting":"你好","suggested_questions":["帮我写周报"],
                      "enabled_tools":["web_search","fetch_url","get_current_time","calculator"],
                      "is_builtin":true,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
                    """.trimIndent(),
                )
                .build(),
        )

        val agent = repository.getAgent("a-1").getOrThrow()

        assertTrue(agent.isBuiltin)
        assertEquals("通用助手", agent.name)
        assertEquals(
            setOf("web_search", "fetch_url", "get_current_time", "calculator"),
            agent.enabledTools.toSet(),
        )
    }

    @Test
    fun `新建智能体的工具按契约 wire 值序列化`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201).body(agentJson("a-9", builtin = false)).build(),
        )

        repository.createAgent(
            AgentForm(
                name = "我的助手",
                description = "",
                systemPrompt = "",
                modelConfig = AgentModelConfig(
                    providerId = "p-1",
                    modelId = "deepseek-chat",
                    temperature = 0.7,
                    topP = 1.0,
                    maxOutputTokens = 4096,
                ),
                greeting = "",
                suggestedQuestions = listOf("问题一", " ", "问题二"),
                enabledTools = listOf(
                    "web_search",
                    "calculator",
                ),
            ),
        )

        val body = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertEquals("web_search", body["enabled_tools"]!!.jsonArray[0].jsonPrimitive.content)
        assertEquals("calculator", body["enabled_tools"]!!.jsonArray[1].jsonPrimitive.content)
        // 推荐问题去掉空行
        assertEquals(2, body["suggested_questions"]!!.jsonArray.size)
    }

    @Test
    fun `详情回显知识库记忆与子agent字段`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{
                      "id":"a-1","name":"资料助手","description":"","avatar_file_id":null,
                      "system_prompt":"","model_config":{"provider_id":"p-1","model_id":"m-1",
                      "temperature":0.7,"top_p":1,"max_output_tokens":4096},
                      "greeting":"","suggested_questions":[],
                      "enabled_tools":["knowledge_search","custom:tool-1","mcp:srv-1:search"],
                      "knowledge_base_ids":["kb-1","kb-2"],
                      "memory_enabled":false,"allow_subagent":true,
                      "is_builtin":false,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
                    """.trimIndent(),
                )
                .build(),
        )

        val agent = repository.getAgent("a-1").getOrThrow()

        assertEquals(listOf("kb-1", "kb-2"), agent.knowledgeBaseIds)
        assertEquals(false, agent.memoryEnabled)
        assertEquals(true, agent.allowSubagent)
        assertEquals(
            listOf("knowledge_search", "custom:tool-1", "mcp:srv-1:search"),
            agent.enabledTools,
        )
    }

    @Test
    fun `修改请求携带知识库记忆与子agent字段`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body(agentJson("a-1", builtin = false)).build(),
        )

        repository.updateAgent(
            "a-1",
            AgentForm(
                name = "只改名字",
                description = "",
                systemPrompt = "",
                modelConfig = null,
                greeting = "",
                suggestedQuestions = emptyList(),
                enabledTools = listOf("knowledge_search", "custom:tool-1", "mcp:srv-1:search"),
                knowledgeBaseIds = listOf("kb-1"),
                memoryEnabled = false,
                allowSubagent = true,
            ),
        )

        val body = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertEquals(
            listOf("knowledge_search", "custom:tool-1", "mcp:srv-1:search"),
            body["enabled_tools"]!!.jsonArray.map { it.jsonPrimitive.content },
        )
        assertEquals(
            listOf("kb-1"),
            body["knowledge_base_ids"]!!.jsonArray.map { it.jsonPrimitive.content },
        )
        assertEquals("false", body["memory_enabled"]!!.jsonPrimitive.content)
        assertEquals("true", body["allow_subagent"]!!.jsonPrimitive.content)
    }

    // ---- 语气（跟随我的设置 / 固定语气 / 自定义） ----

    /** 带语气字段的详情响应体；tone=null 时键缺省（跟随用户偏好） */
    private fun toneAgentJson(tone: String?, custom: String) = """
        {"code":0,"message":"ok","data":{
          "id":"a-1","name":"语气助手","description":"","avatar_file_id":null,
          "system_prompt":"","model_config":{"provider_id":"","model_id":"",
          "temperature":0.7,"top_p":1,"max_output_tokens":4096},
          "greeting":"","suggested_questions":[],"enabled_tools":[],
          ${if (tone == null) "" else "\"tone\":\"$tone\","}"tone_custom":"$custom",
          "is_builtin":false,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
    """.trimIndent()

    @Test
    fun `详情回显语气_未知wire兜底为跟随`() = runBlocking {
        // tone 缺省（null，跟随用户偏好）
        server.enqueue(MockResponse.Builder().code(200).body(toneAgentJson(null, "")).build())
        // 已知固定语气
        server.enqueue(MockResponse.Builder().code(200).body(toneAgentJson("gentle", "")).build())
        // 自定义语气连描述
        server.enqueue(MockResponse.Builder().code(200).body(toneAgentJson("custom", "像朋友")).build())
        // 服务端新增的未知取值：老客户端按跟随处理
        server.enqueue(MockResponse.Builder().code(200).body(toneAgentJson("brand_new_tone", "")).build())

        val follow = repository.getAgent("a-1").getOrThrow()
        assertEquals(null, follow.tone)
        assertEquals("", follow.toneCustom)

        val gentle = repository.getAgent("a-1").getOrThrow()
        assertEquals(ReplyTone.GENTLE, gentle.tone)

        val custom = repository.getAgent("a-1").getOrThrow()
        assertEquals(ReplyTone.CUSTOM, custom.tone)
        assertEquals("像朋友", custom.toneCustom)

        val unknown = repository.getAgent("a-1").getOrThrow()
        assertEquals(null, unknown.tone)
    }

    @Test
    fun `修改请求语气_跟随显式携带null_固定语气带wire`() = runBlocking {
        // 跟随我的设置：更新接口「不传 = 不修改」，必须显式携带 null
        server.enqueue(MockResponse.Builder().code(200).body(agentJson("a-1", builtin = false)).build())
        repository.updateAgent(
            "a-1",
            AgentForm(
                name = "改回跟随",
                description = "",
                systemPrompt = "",
                modelConfig = null,
                greeting = "",
                suggestedQuestions = emptyList(),
                enabledTools = emptyList(),
                tone = null,
            ),
        ).getOrThrow()

        val follow = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertTrue("tone 字段必须存在", follow.containsKey("tone"))
        assertTrue("跟随应显式为 null", follow["tone"].toString() == "null")
        assertEquals("", follow["tone_custom"]!!.jsonPrimitive.content)

        // 固定语气：带 wire 值
        server.enqueue(MockResponse.Builder().code(200).body(agentJson("a-1", builtin = false)).build())
        repository.updateAgent(
            "a-1",
            AgentForm(
                name = "改固定语气",
                description = "",
                systemPrompt = "",
                modelConfig = null,
                greeting = "",
                suggestedQuestions = emptyList(),
                enabledTools = emptyList(),
                tone = ReplyTone.WARM,
            ),
        ).getOrThrow()

        val warm = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertEquals("warm", warm["tone"]!!.jsonPrimitive.content)
        assertEquals("", warm["tone_custom"]!!.jsonPrimitive.content)
    }

    @Test
    fun `新建请求语气custom带描述_跟随省略tone`() = runBlocking {
        // 自定义语气：带去空白描述
        server.enqueue(MockResponse.Builder().code(201).body(agentJson("a-9", builtin = false)).build())
        repository.createAgent(
            AgentForm(
                name = "自定义语气助手",
                description = "",
                systemPrompt = "",
                modelConfig = null,
                greeting = "",
                suggestedQuestions = emptyList(),
                enabledTools = emptyList(),
                tone = ReplyTone.CUSTOM,
                toneCustom = "  像一位耐心的登山向导  ",
            ),
        ).getOrThrow()

        val custom = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertEquals("custom", custom["tone"]!!.jsonPrimitive.content)
        assertEquals("像一位耐心的登山向导", custom["tone_custom"]!!.jsonPrimitive.content)

        // 跟随语气：tone 缺省即跟随（explicitNulls=false 省略 null），描述空串
        server.enqueue(MockResponse.Builder().code(201).body(agentJson("a-10", builtin = false)).build())
        repository.createAgent(
            AgentForm(
                name = "跟随语气助手",
                description = "",
                systemPrompt = "",
                modelConfig = null,
                greeting = "",
                suggestedQuestions = emptyList(),
                enabledTools = emptyList(),
            ),
        ).getOrThrow()

        val follow = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertTrue("新建跟随语气 tone 可省略", follow["tone"] == null)
        assertEquals("", follow["tone_custom"]!!.jsonPrimitive.content)
    }

    @Test
    fun `克隆没有对话渠道时错误信息原样传播`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(422)
                .body("""{"code":11403,"message":"还没有可用的对话渠道，请先在设置里添加对话渠道","data":null}""")
                .build(),
        )

        val result = repository.cloneAgent("0197b7e0-0000-7000-8000-000000000001", name = null)

        assertTrue(result.isFailure)
        assertEquals(
            "还没有可用的对话渠道，请先在设置里添加对话渠道",
            (result.exceptionOrNull() as ApiException).message,
        )
        // 克隆请求体为空对象
        val body = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertTrue(!body.containsKey("name"))
    }

    @Test
    fun `删除仍被会话引用的智能体时错误信息原样传播`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(409)
                .body("""{"code":40903,"message":"仍有会话使用该智能体，请先调整相关会话","data":null}""")
                .build(),
        )

        val result = repository.deleteAgent("a-1")

        assertTrue(result.isFailure)
        assertEquals(
            "仍有会话使用该智能体，请先调整相关会话",
            (result.exceptionOrNull() as ApiException).message,
        )
    }

    // ---- 智能体形象（主题色）与 AI 生成头像 ----

    @Test
    fun `theme_color 三态映射_null_合法与非法都不崩`() = runBlocking {
        fun themeJson(theme: String?) = """
            {"code":0,"message":"ok","data":{
              "id":"a-1","name":"画手","description":"","avatar_file_id":null,
              ${if (theme == null) "" else "\"theme_color\":\"$theme\","}
              "system_prompt":"","model_config":{"provider_id":"","model_id":"",
              "temperature":0.7,"top_p":1,"max_output_tokens":4096},
              "greeting":"","suggested_questions":[],"enabled_tools":[],
              "is_builtin":false,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
        """.trimIndent()
        // 缺省（null）
        server.enqueue(MockResponse.Builder().code(200).body(themeJson(null)).build())
        // 合法（契约形如 #fdd450）
        server.enqueue(MockResponse.Builder().code(200).body(themeJson("#fdd450")).build())
        // 服务端脏数据（非法格式）：原样带过，不崩；合法性由界面侧判定
        server.enqueue(MockResponse.Builder().code(200).body(themeJson("not-a-color")).build())

        assertEquals(null, repository.getAgent("a-1").getOrThrow().themeColor)
        assertEquals("#fdd450", repository.getAgent("a-1").getOrThrow().themeColor)
        assertEquals("not-a-color", repository.getAgent("a-1").getOrThrow().themeColor)
    }

    /** 200 的 data 是更新后的智能体（含新 avatar_url 与 theme_color） */
    @Test
    fun `生成头像_200解析为已完成并携带更新后的智能体`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body(agentJson("a-1", builtin = false)).build(),
        )

        val outcome = repository.generateAvatar("a-1", "戴圆框眼镜的橘猫").getOrThrow()

        val completed = outcome as AvatarGeneration.Completed
        assertEquals("a-1", completed.agent.id)
        // 请求体是 {prompt: …}，描述原样上送
        val body = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertEquals("戴圆框眼镜的橘猫", body["prompt"]!!.jsonPrimitive.content)
    }

    /** 202 的 data 是 {job_id, status:"pending"}：任务转后台，结果经 agent.updated 送达 */
    @Test
    fun `生成头像_202解析为已转后台`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(202)
                .body("""{"code":0,"message":"ok","data":{"job_id":"0197-abc","status":"pending"}}""")
                .build(),
        )

        val outcome = repository.generateAvatar("a-1", "山水小景").getOrThrow()

        assertEquals(AvatarGeneration.Pending, outcome)
    }

    /** 404（内置或别人的）/ 422（描述不合法）/ 429（超次）/ 502（无渠道或失败）的错误形状 */
    @Test
    fun `生成头像错误码原样透出并带HTTP状态`() = runBlocking {
        val cases = listOf(
            404 to """{"code":40401,"message":"资源不存在","data":null}""",
            422 to """{"code":11205,"message":"该能力还没有可用的服务渠道","data":null}""",
            429 to """{"code":10006,"message":"生成头像的次数已达上限（每小时 5 次），请稍后再试","data":null}""",
            502 to """{"code":50201,"message":"生图任务失败","data":null}""",
        )
        for ((status, body) in cases) {
            server.enqueue(MockResponse.Builder().code(status).body(body).build())
        }
        for ((status, body) in cases) {
            val result = repository.generateAvatar("a-1", "描述")
            val error = result.exceptionOrNull() as ApiException
            assertEquals("HTTP $status 应原样透出", status, error.httpStatus)
            val expected = TestRetrofit.json.decodeFromString<com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope>(body)
            assertEquals(expected.message, error.message)
            server.takeRequest()
        }
    }
}
