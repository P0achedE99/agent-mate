package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ProviderCapabilityDto
import com.poachedegg.agentmate.data.remote.dto.ProviderCreateRequest
import com.poachedegg.agentmate.data.remote.dto.ProviderModelDto
import com.poachedegg.agentmate.data.remote.dto.ProviderTestRequest
import com.poachedegg.agentmate.data.remote.dto.ProviderTypeDto
import com.poachedegg.agentmate.data.remote.dto.ProviderUpdateRequest
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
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

/** 服务渠道接口形状测试 */
class ProviderApiTest {

    private lateinit var server: MockWebServer
    private lateinit var api: ProviderApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        api = TestRetrofit.providerApi(server.url("/api/v1/").toString())
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun RecordedRequest.jsonBody(): kotlinx.serialization.json.JsonObject =
        TestRetrofit.json.parseToJsonElement(body!!.utf8()).jsonObject

    private val providerJson = """
        {"code":0,"message":"ok","data":{
          "id":"p-1","name":"中转站","type":"openai_compatible",
          "base_url":"https://api.example.com/v1","api_key_masked":"aB****xZ",
          "capabilities":["chat","embedding"],
          "models":[{"model_id":"deepseek-chat","display_name":"DeepSeek-V3","capabilities":["chat"]}],
          "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
    """.trimIndent()

    @Test
    fun `列表带分页参数并解析脱敏掩码`() = runBlocking {
        val providerData = providerJson.substringAfter("\"data\":").substringBeforeLast("}")
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$providerData],"total":1,"page":1,"page_size":20}}""")
                .build(),
        )

        val envelope = api.listProviders(page = 1, pageSize = 20)

        val provider = envelope.data!!.list.single()
        assertEquals("aB****xZ", provider.apiKeyMasked)
        assertEquals(ProviderTypeDto.OPENAI_COMPATIBLE, provider.type)
        assertEquals(ProviderCapabilityDto.CHAT, provider.capabilities.first())

        val recorded = server.takeRequest()
        assertEquals("/api/v1/providers?page=1&page_size=20", recorded.target)
    }

    @Test
    fun `新建渠道请求体按契约序列化`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(providerJson).build())

        api.createProvider(
            ProviderCreateRequest(
                name = "中转站",
                type = ProviderTypeDto.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "sk-secret",
                capabilities = listOf(ProviderCapabilityDto.CHAT),
                models = listOf(ProviderModelDto("deepseek-chat", "DeepSeek-V3", listOf(ProviderCapabilityDto.CHAT))),
            ),
        )

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/providers", recorded.target)
        val body = recorded.jsonBody()
        assertEquals("中转站", body["name"]!!.jsonPrimitive.content)
        assertEquals("openai_compatible", body["type"]!!.jsonPrimitive.content)
        assertEquals("https://api.example.com/v1", body["base_url"]!!.jsonPrimitive.content)
        assertEquals("sk-secret", body["api_key"]!!.jsonPrimitive.content)
        assertEquals("chat", body["capabilities"]!!.jsonArray[0].jsonPrimitive.content)
        assertTrue(body.containsKey("models"))
    }

    @Test
    fun `修改渠道走 PATCH 且密钥留空时不携带字段`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(providerJson).build())

        api.updateProvider(
            "p-1",
            ProviderUpdateRequest(name = "新名字", apiKey = null),
        )

        val recorded = server.takeRequest()
        assertEquals("PATCH", recorded.method)
        assertEquals("/api/v1/providers/p-1", recorded.target)
        val body = recorded.jsonBody()
        assertEquals("新名字", body["name"]!!.jsonPrimitive.content)
        // api_key 未提供时保持原密钥，不应出现在请求体
        assertTrue(!body.containsKey("api_key"))
    }

    @Test
    fun `删除渠道走 DELETE`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"成功","data":null}""")
                .build(),
        )

        api.deleteProvider("p-1")

        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/providers/p-1", recorded.target)
    }

    @Test
    fun `连通性测试请求与结果解析`() = runBlocking {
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

        val envelope = api.testProvider("p-1", ProviderTestRequest(ProviderCapabilityDto.CHAT, null))

        val result = envelope.data!!
        assertEquals(false, result.success)
        assertEquals(5210, result.durationMs)
        assertEquals("上游返回 401，请检查密钥是否有效", result.errorMessage)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/providers/p-1/test", recorded.target)
        assertEquals("chat", recorded.jsonBody()["capability"]!!.jsonPrimitive.content)
    }

    @Test
    fun `speech_voice 解码覆盖有值、显式 null 与缺省`() = runBlocking {
        val listBody = """
            {"code":0,"message":"ok","data":{"list":[
              {"id":"p-1","name":"有音色","type":"openai_compatible",
               "base_url":"https://api.example.com/v1","api_key_masked":"aB****xZ",
               "capabilities":["tts"],"models":[],"speech_voice":"tide",
               "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"},
              {"id":"p-2","name":"显式空","type":"openai_compatible",
               "base_url":"https://api.example.com/v1","api_key_masked":"aB****xZ",
               "capabilities":["tts"],"models":[],"speech_voice":null,
               "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"},
              {"id":"p-3","name":"字段缺省","type":"openai_compatible",
               "base_url":"https://api.example.com/v1","api_key_masked":"aB****xZ",
               "capabilities":["chat"],"models":[],
               "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
            ],"total":3,"page":1,"page_size":20}}
        """.trimIndent()
        server.enqueue(MockResponse.Builder().code(200).body(listBody).build())

        val list = api.listProviders(page = 1, pageSize = 20).data!!.list

        assertEquals("tide", list[0].speechVoice)
        assertNull(list[1].speechVoice)
        assertNull(list[2].speechVoice)
    }

    @Test
    fun `新建渠道 speech_voice 带值与未设置编码`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(providerJson).build())
        server.enqueue(MockResponse.Builder().code(201).body(providerJson).build())

        api.createProvider(
            ProviderCreateRequest(
                name = "语音渠道",
                type = ProviderTypeDto.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "sk-secret",
                capabilities = listOf(ProviderCapabilityDto.TTS),
                speechVoice = "tide",
            ),
        )
        val withVoice = server.takeRequest().jsonBody()
        assertEquals("tide", withVoice["speech_voice"]!!.jsonPrimitive.content)

        api.createProvider(
            ProviderCreateRequest(
                name = "未设音色",
                type = ProviderTypeDto.OPENAI_COMPATIBLE,
                baseUrl = "https://api.example.com/v1",
                apiKey = "sk-secret",
                capabilities = listOf(ProviderCapabilityDto.TTS),
                speechVoice = null,
            ),
        )
        val withoutVoice = server.takeRequest().jsonBody()
        assertFalse("未设置时不应带 speech_voice 字段", withoutVoice.containsKey("speech_voice"))
    }

    @Test
    fun `修改渠道 speech_voice 区分不传、显式 null 清除与设值`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(providerJson).build())
        server.enqueue(MockResponse.Builder().code(200).body(providerJson).build())
        server.enqueue(MockResponse.Builder().code(200).body(providerJson).build())

        // Kotlin null：字段省略 = 不修改
        api.updateProvider("p-1", ProviderUpdateRequest(name = "只改名", speechVoice = null))
        val omitted = server.takeRequest().jsonBody()
        assertFalse("不改时不应携带 speech_voice", omitted.containsKey("speech_voice"))

        // JsonNull：显式 null = 清除
        api.updateProvider("p-1", ProviderUpdateRequest(speechVoice = JsonNull))
        val cleared = server.takeRequest().jsonBody()
        assertTrue("清除时必须显式携带 speech_voice", cleared.containsKey("speech_voice"))
        assertEquals(JsonNull, cleared["speech_voice"])

        // JsonPrimitive：设置新音色
        api.updateProvider("p-1", ProviderUpdateRequest(speechVoice = JsonPrimitive("stella")))
        val updated = server.takeRequest().jsonBody()
        assertEquals("stella", updated["speech_voice"]!!.jsonPrimitive.content)
    }
}
