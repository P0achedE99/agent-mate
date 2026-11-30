package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.model.ProviderCapability
import com.poachedegg.agentmate.model.ProviderForm
import com.poachedegg.agentmate.model.ProviderType
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/** 服务渠道仓库测试：脱敏映射、模型行解析、错误传播 */
class ProviderRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repository: ProviderRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        repository = ProviderRepositoryImpl(
            providerApi = TestRetrofit.providerApi(server.url("/api/v1/").toString()),
            json = TestRetrofit.json,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    private val providerJson = """
        {"code":0,"message":"ok","data":{
          "id":"p-1","name":"中转站","type":"openai_compatible",
          "base_url":"https://api.example.com/v1","api_key_masked":"aB****xZ",
          "capabilities":["chat","embedding"],
          "models":[{"model_id":"deepseek-chat","display_name":"DeepSeek-V3","capabilities":["chat"]}],
          "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
    """.trimIndent()

    @Test
    fun `列表映射到领域模型并保留掩码`() = runBlocking {
        val providerData = providerJson.substringAfter("\"data\":").substringBeforeLast("}")
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$providerData],"total":1,"page":1,"page_size":20}}""")
                .build(),
        )

        val result = repository.listProviders()

        val provider = result.getOrThrow().single()
        assertEquals("p-1", provider.id)
        assertEquals("aB****xZ", provider.apiKeyMasked)
        assertEquals(2, provider.capabilities.size)
        assertEquals("deepseek-chat", provider.models.single().modelId)
    }

    @Test
    fun `新建渠道的模型行按 model_id竖线显示名解析`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(providerJson).build())

        repository.createProvider(
            ProviderForm(
                name = "中转站",
                type = ProviderType.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "sk-secret",
                capabilities = listOf(ProviderCapability.CHAT),
                modelLines = listOf("deepseek-chat|DeepSeek-V3", "deepseek-reasoner", " ", ""),
            ),
        )

        val body = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        val models = body["models"]!!.jsonArray
        assertEquals("模型行去掉空行后应为 2 条", 2, models.size)
        val first = models[0].jsonObject
        assertEquals("deepseek-chat", first["model_id"]!!.jsonPrimitive.content)
        assertEquals("DeepSeek-V3", first["display_name"]!!.jsonPrimitive.content)
        // 显示名缺省取 model_id
        val second = models[1].jsonObject
        assertEquals("deepseek-reasoner", second["display_name"]!!.jsonPrimitive.content)
        // 模型能力沿用渠道能力
        assertEquals("chat", second["capabilities"]!!.jsonArray[0].jsonPrimitive.content)
    }

    @Test
    fun `编辑时密钥留空表示保持原密钥`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(providerJson).build())

        repository.updateProvider(
            "p-1",
            ProviderForm(
                name = "中转站",
                type = ProviderType.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "",
                capabilities = listOf(ProviderCapability.CHAT),
                modelLines = emptyList(),
            ),
        )

        val body = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertTrue("api_key 留空不应出现在请求体", !body.containsKey("api_key"))
    }

    @Test
    fun `删除被引用渠道时错误信息原样传播`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(409)
                .body("""{"code":40902,"message":"该渠道仍被智能体使用，请先调整相关智能体","data":null}""")
                .build(),
        )

        val result = repository.deleteProvider("p-1")

        assertTrue(result.isFailure)
        assertEquals(
            "该渠道仍被智能体使用，请先调整相关智能体",
            (result.exceptionOrNull() as ApiException).message,
        )
    }

    @Test
    fun `连通性测试失败结果原样返回含耗时与原因`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"成功","data":{"success":false,"capability":"chat",
                    "model_id":"deepseek-chat","duration_ms":5210,
                    "error_message":"上游返回 401，请检查密钥是否有效",
                    "tested_at":"2026-01-01T00:00:00Z"}}
                    """.trimIndent(),
                )
                .build(),
        )

        val result = repository.testProvider(
            "p-1",
            ProviderCapability.CHAT,
            modelId = null,
        )

        val testResult = result.getOrThrow()
        assertTrue(!testResult.success)
        assertEquals(5210, testResult.durationMs)
        assertEquals("上游返回 401，请检查密钥是否有效", testResult.errorMessage)
    }

    @Test
    fun `列表映射保留 speech_voice 字段`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{"list":[
                      {"id":"p-1","name":"语音","type":"openai_compatible",
                       "base_url":"https://api.example.com/v1","api_key_masked":"aB****xZ",
                       "capabilities":["tts"],"models":[],"speech_voice":"tide",
                       "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"},
                      {"id":"p-2","name":"默认","type":"openai_compatible",
                       "base_url":"https://api.example.com/v1","api_key_masked":"aB****xZ",
                       "capabilities":["tts"],"models":[],"speech_voice":null,
                       "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
                    ],"total":2,"page":1,"page_size":100}}
                    """.trimIndent(),
                )
                .build(),
        )

        val providers = repository.listProviders().getOrThrow()
        assertEquals("tide", providers[0].speechVoice)
        assertNull(providers[1].speechVoice)
    }

    @Test
    fun `新建渠道默认音色带值与未设置不传空串`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(providerJson).build())
        server.enqueue(MockResponse.Builder().code(201).body(providerJson).build())

        repository.createProvider(
            ProviderForm(
                name = "语音渠道",
                type = ProviderType.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "sk-secret",
                capabilities = listOf(ProviderCapability.TTS),
                modelLines = emptyList(),
                speechVoice = "tide",
            ),
        )
        val bodyWithVoice = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertEquals("tide", bodyWithVoice["speech_voice"]!!.jsonPrimitive.content)

        repository.createProvider(
            ProviderForm(
                name = "无默认音色",
                type = ProviderType.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "sk-secret",
                capabilities = listOf(ProviderCapability.TTS),
                modelLines = emptyList(),
                speechVoice = "",
            ),
        )
        val bodyUnset = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertFalse("未设置或空白不应发送 speech_voice", bodyUnset.containsKey("speech_voice"))
    }

    @Test
    fun `编辑渠道清除默认音色时显式发送 null 而不是省略或空串`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(providerJson).build())
        server.enqueue(MockResponse.Builder().code(200).body(providerJson).build())

        repository.updateProvider(
            "p-1",
            ProviderForm(
                name = "语音渠道",
                type = ProviderType.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "",
                capabilities = listOf(ProviderCapability.TTS),
                modelLines = emptyList(),
                speechVoice = "stella",
            ),
        )
        val bodySet = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertEquals("stella", bodySet["speech_voice"]!!.jsonPrimitive.content)

        repository.updateProvider(
            "p-1",
            ProviderForm(
                name = "语音渠道",
                type = ProviderType.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "",
                capabilities = listOf(ProviderCapability.TTS),
                modelLines = emptyList(),
                speechVoice = null,
            ),
        )
        val bodyClear = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertTrue("清除时必须包含 speech_voice 键", bodyClear.containsKey("speech_voice"))
        assertEquals(JsonNull, bodyClear["speech_voice"])
    }

    @Test
    fun `服务端 422 speech_voice 校验错误原样传播中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(422)
                .body("""{"code":11211,"message":"speech_voice 仅适用于具备语音合成能力的渠道","data":null}""")
                .build(),
        )

        val result = repository.updateProvider(
            "p-1",
            ProviderForm(
                name = "对话渠道",
                type = ProviderType.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "",
                capabilities = listOf(ProviderCapability.CHAT),
                modelLines = emptyList(),
                speechVoice = "tide",
            ),
        )

        assertTrue(result.isFailure)
        val err = result.exceptionOrNull() as ApiException
        assertEquals(11211, err.businessCode)
        assertEquals(422, err.httpStatus)
        assertEquals("speech_voice 仅适用于具备语音合成能力的渠道", err.message)
    }
}
