package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentSkillsMountDto
import com.poachedegg.agentmate.data.remote.dto.SkillCreateRequest
import com.poachedegg.agentmate.data.remote.dto.SkillUpdateRequest
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/** 技能包接口形状测试：创建省略可选字段走自动生成、整份更新、挂载清单整体替换 */
class SkillApiTest {

    private lateinit var server: MockWebServer
    private lateinit var api: SkillApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        api = TestRetrofit.skillApi(server.url("/api/v1/").toString())
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun RecordedRequest.jsonBody(): kotlinx.serialization.json.JsonObject =
        TestRetrofit.json.parseToJsonElement(body!!.utf8()).jsonObject

    private val skillJson = """
        {"code":0,"message":"ok","data":{
          "id":"s-1","name":"路由器配置","description":"家里路由器的配置步骤",
          "content":"# 步骤","triggers":["路由器","wifi"],"enabled":true,
          "metadata_generated":true,
          "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}
    """.trimIndent()

    @Test
    fun `列表带关键词与分页参数`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[],"total":0,"page":1,"page_size":100}}""")
                .build(),
        )

        api.listSkills(q = "路由", page = 1, pageSize = 100)

        val recorded = server.takeRequest()
        assertEquals("/api/v1/skills?q=%E8%B7%AF%E7%94%B1&page=1&page_size=100", recorded.target)
    }

    @Test
    fun `创建时空描述与空触发词按契约省略由服务端自动生成`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(skillJson).build())

        api.createSkill(SkillCreateRequest(name = "路由器配置", content = "# 步骤"))

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/skills", recorded.target)
        val body = recorded.jsonBody()
        assertEquals("路由器配置", body["name"]!!.jsonPrimitive.content)
        // explicitNulls=false：null 字段不出现 → 服务端据此走自动生成
        assertFalse(body.containsKey("description"))
        assertFalse(body.containsKey("triggers"))
    }

    @Test
    fun `创建时给出描述与触发词按契约携带`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(skillJson).build())

        api.createSkill(
            SkillCreateRequest(name = "x", content = "y", description = "d", triggers = listOf("t1")),
        )

        val body = server.takeRequest().jsonBody()
        assertEquals("d", body["description"]!!.jsonPrimitive.content)
        assertEquals("t1", body["triggers"]!!.jsonArray[0].jsonPrimitive.content)
    }

    @Test
    fun `整份更新走PUT且enabled可省略`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(skillJson).build())

        api.updateSkill("s-1", SkillUpdateRequest(name = "改名", content = "新正文", description = "", triggers = emptyList()))

        val recorded = server.takeRequest()
        assertEquals("PUT", recorded.method)
        assertEquals("/api/v1/skills/s-1", recorded.target)
        val body = recorded.jsonBody()
        // 空串 / 空数组按契约出现：即清空描述与触发词；启停开关走 null 缺省保持原值
        assertEquals("", body["description"]!!.jsonPrimitive.content)
        assertEquals(0, body["triggers"]!!.jsonArray.size)
        assertFalse(body.containsKey("enabled"))
    }

    @Test
    fun `启停请求描述与触发词缺省不出现`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(skillJson).build())

        api.updateSkill(
            "s-1",
            SkillUpdateRequest(name = "路由器配置", content = "# 步骤", description = null, triggers = null, enabled = false),
        )

        val body = server.takeRequest().jsonBody()
        // explicitNulls=false：null 字段不出现 → 服务端保持原值（含 metadata_generated 标记）
        assertFalse(body.containsKey("description"))
        assertFalse(body.containsKey("triggers"))
        assertEquals("false", body["enabled"]!!.jsonPrimitive.content)
    }

    @Test
    fun `删除走DELETE路径且204无响应体`() = runBlocking {
        // 契约是 204 无响应体：Response<Unit> 能正常接住（ApiEnvelope 会在空体上抛错）
        server.enqueue(MockResponse.Builder().code(204).build())

        val response = api.deleteSkill("s-1")

        assertTrue(response.isSuccessful)
        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/skills/s-1", recorded.target)
    }

    @Test
    fun `挂载清单GET返回skill_ids`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"skill_ids":["s-2","s-1"]}}""")
                .build(),
        )

        val mounted = api.listAgentSkills("a-1")

        assertEquals(listOf("s-2", "s-1"), mounted.data!!.skillIds)
        assertEquals("/api/v1/agents/a-1/skills", server.takeRequest().target)
    }

    @Test
    fun `挂载清单PUT整体替换`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"skill_ids":["s-1"]}}""")
                .build(),
        )

        api.replaceAgentSkills("a-1", AgentSkillsMountDto(skillIds = listOf("s-1", "s-2")))

        val recorded = server.takeRequest()
        assertEquals("PUT", recorded.method)
        assertEquals("/api/v1/agents/a-1/skills", recorded.target)
        val body = recorded.jsonBody()
        assertEquals("s-1", body["skill_ids"]!!.jsonArray[0].jsonPrimitive.content)
        assertEquals("s-2", body["skill_ids"]!!.jsonArray[1].jsonPrimitive.content)
    }

    @Test
    fun `metadata_generated解析为布尔`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201)
                .body(skillJson.replace("\"metadata_generated\":true", "\"metadata_generated\":false"))
                .build(),
        )

        val created = api.createSkill(SkillCreateRequest(name = "x", content = "y"))

        assertTrue("metadata_generated=false 应解析为 false", created.data!!.metadataGenerated.not())
    }
}
