package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.MemoryCreateRequest
import com.poachedegg.agentmate.data.remote.dto.MemorySettingsUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.MemoryUpdateRequest
import kotlinx.coroutines.runBlocking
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

/**
 * 记忆接口形状测试（契约 memory 组）：路径、查询参数、请求体、响应解码与错误包。
 * 422 的「内容像是对助手的指令」等业务错误按统一错误包解析，message 原样透出。
 */
class MemoryApiTest {

    private lateinit var server: MockWebServer
    private lateinit var api: MemoryApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        api = TestRetrofit.memoryApi(server.url("/api/v1/").toString())
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun RecordedRequest.jsonBody(): kotlinx.serialization.json.JsonObject =
        TestRetrofit.json.parseToJsonElement(body!!.utf8()).jsonObject

    private val memoryJson = """
        {"id":"m-1","type":"preference","content":"回答先给结论，再给细节","sensitive":false,
         "explicit":true,"pinned":true,"status":"active","source_conversation_id":"c-1",
         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-11-27T08:56:21+08:00",
         "last_used_at":null}
    """.trimIndent()

    @Test
    fun `列表携带筛选与分页参数并解析分页数据`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$memoryJson],"total":1,"page":1,"page_size":20}}""")
                .build(),
        )

        val envelope = api.listMemories(
            type = "preference",
            status = "active",
            q = "结论",
            pinned = true,
            page = 2,
            pageSize = 20,
        )

        val memory = envelope.data!!.list.single()
        assertEquals("preference", memory.type)
        assertEquals("回答先给结论，再给细节", memory.content)
        assertTrue(memory.pinned)
        assertEquals("c-1", memory.sourceConversationId)
        assertEquals("2026-11-27T08:56:21+08:00", memory.updatedAt)

        val recorded = server.takeRequest()
        assertEquals(
            "/api/v1/memories?type=preference&status=active&q=%E7%BB%93%E8%AE%BA&pinned=true&page=2&page_size=20",
            recorded.target,
        )
    }

    @Test
    fun `新建记忆请求体按契约序列化`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201).body("""{"code":0,"message":"ok","data":$memoryJson}""").build(),
        )

        api.createMemory(MemoryCreateRequest(type = "preference", content = "回答先给结论"))

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/memories", recorded.target)
        val body = recorded.jsonBody()
        assertEquals("preference", body["type"]!!.jsonPrimitive.content)
        assertEquals("回答先给结论", body["content"]!!.jsonPrimitive.content)
    }

    @Test
    fun `修改记忆走 PATCH 且 null 字段省略`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body("""{"code":0,"message":"ok","data":$memoryJson}""").build(),
        )

        api.updateMemory("m-1", MemoryUpdateRequest(pinned = false))

        val recorded = server.takeRequest()
        assertEquals("PATCH", recorded.method)
        assertEquals("/api/v1/memories/m-1", recorded.target)
        val body = recorded.jsonBody()
        assertEquals("false", body["pinned"]!!.jsonPrimitive.content)
        // explicitNulls = false：只传的字段出现，其余省略（契约要求至少一项）
        assertTrue(!body.containsKey("content"))
        assertTrue(!body.containsKey("status"))
    }

    @Test
    fun `修改记忆的业务错误包带出中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(422)
                .body("""{"code":11603,"message":"内容像是对助手的指令","data":null}""")
                .build(),
        )

        val error = runCatching { unwrap(TestRetrofit.json) { api.updateMemory("m-1", MemoryUpdateRequest(content = "帮我写周报")) } }
            .exceptionOrNull() as ApiException

        assertEquals(11603, error.businessCode)
        assertEquals("内容像是对助手的指令", error.message)
        assertEquals(422, error.httpStatus)
    }

    @Test
    fun `删除记忆走 DELETE`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body("""{"code":0,"message":"成功","data":null}""").build())

        api.deleteMemory("m-1")

        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/memories/m-1", recorded.target)
    }

    @Test
    fun `全部清空解析删除条数`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body("""{"code":0,"message":"成功","data":{"deleted":42}}""").build(),
        )

        val envelope = api.clearMemories()

        assertEquals(42, envelope.data!!.deleted)
        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/memories/clear", recorded.target)
    }

    @Test
    fun `来源接口走查询路径并解析来源字段`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"ok","data":{"conversation_id":"c-1","conversation_title":"学日语",
                     "conversation_deleted":false,"message_id":"msg-1","snippet":"请记住：我在学日语"}}""",
                )
                .build(),
        )

        val envelope = api.getMemorySource("m-1")

        val source = envelope.data!!
        assertEquals("c-1", source.conversationId)
        assertEquals("学日语", source.conversationTitle)
        assertTrue(!source.conversationDeleted)
        assertEquals("请记住：我在学日语", source.snippet)
        assertEquals("/api/v1/memories/m-1/source", server.takeRequest().target)
    }

    @Test
    fun `总开关读取与修改按契约路径与请求体`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"ok","data":{"enabled":false,"counts":{"profile":1,
                     "preference":2,"ongoing":0,"event":0,"total":3}}}""",
                )
                .build(),
        )

        val got = api.getMemorySettings()
        assertTrue(!got.data!!.enabled)
        assertEquals(3, got.data!!.counts.total)
        val getRequest = server.takeRequest()
        assertEquals("GET", getRequest.method)
        assertEquals("/api/v1/memory/settings", getRequest.target)

        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"ok","data":{"enabled":false,"counts":{"profile":1,
                     "preference":2,"ongoing":0,"event":0,"total":3}}}""",
                )
                .build(),
        )

        api.updateMemorySettings(MemorySettingsUpdateRequest(enabled = false))

        val recorded = server.takeRequest()
        assertEquals("PUT", recorded.method)
        assertEquals("/api/v1/memory/settings", recorded.target)
        assertEquals("false", recorded.jsonBody()["enabled"]!!.jsonPrimitive.content)
    }

    @Test
    fun `导出走文件下载路径且非统一响应包`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"exported_at":"2026-11-27T00:00:00Z","memories":[$memoryJson]}""")
                .build(),
        )

        val response = api.exportMemories()

        assertTrue(response.isSuccessful)
        val text = response.body()!!.string()
        assertTrue(text.contains("\"exported_at\""))
        assertTrue(!text.contains("\"code\""))
        assertEquals("/api/v1/memories/export", server.takeRequest().target)
    }
}
