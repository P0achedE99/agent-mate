package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.TestRetrofit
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
import java.time.ZoneId

/** 技能包仓库单测：元数据回退映射、挂载清单读写（MockWebServer，不连真实后端） */
class SkillRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repo: SkillRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        repo = SkillRepositoryImpl(
            skillApi = TestRetrofit.skillApi(server.url("/api/v1/").toString()),
            json = TestRetrofit.json,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun skillJson(id: String, metadataGenerated: Boolean) = """
        {"id":"$id","name":"路由器配置","description":"配置步骤","content":"# 步骤",
         "triggers":["路由器"],"enabled":true,"metadata_generated":$metadataGenerated,
         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
    """.trimIndent()

    @Test
    fun `创建映射元数据回退标记`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201)
                .body("""{"code":0,"message":"ok","data":${skillJson("s-9", metadataGenerated = false)}}""")
                .build(),
        )

        val skill = repo.createSkill("路由器配置", "# 步骤", null, null).getOrThrow()

        assertTrue("metadata_generated=false 应映射到领域模型", !skill.metadataGenerated)
    }

    @Test
    fun `列表映射字段`() = runBlocking {
        val item = skillJson("s-1", metadataGenerated = true)
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$item],"total":1,"page":1,"page_size":100}}""")
                .build(),
        )

        val skills = repo.listSkills().getOrThrow()

        assertEquals(1, skills.size)
        assertEquals("s-1", skills.first().id)
        assertEquals("配置步骤", skills.first().description)
        assertEquals(listOf("路由器"), skills.first().triggers)
        assertTrue(skills.first().enabled)
    }

    @Test
    fun `挂载清单读取与整体替换`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"skill_ids":["s-2","s-1"]}}""")
                .build(),
        )
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"skill_ids":["s-2"]}}""")
                .build(),
        )

        assertEquals(listOf("s-2", "s-1"), repo.listAgentSkills("a-1").getOrThrow())
        assertEquals(listOf("s-2"), repo.replaceAgentSkills("a-1", listOf("s-2")).getOrThrow())

        val put = server.takeRequest()
        assertEquals("/api/v1/agents/a-1/skills", put.target)
    }

    @Test
    fun `后端业务码错误原样透出中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(422)
                .body("""{"code":15100,"message":"请求参数不合法","data":null}""")
                .build(),
        )

        val error = repo.createSkill("", "", null, null).exceptionOrNull()

        assertTrue(error is ApiException)
        assertEquals(15100, (error as ApiException).businessCode)
        assertEquals("请求参数不合法", error.message)
    }

    @Test
    fun `删除按契约204无响应体成功`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(204).build())

        repo.deleteSkill("s-1").getOrThrow()

        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/skills/s-1", recorded.target)
    }

    @Test
    fun `启停请求只带name_content_enabled`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":${skillJson("s-1", metadataGenerated = true)}}""")
                .build(),
        )

        // 启停开关路径：描述与触发词传 null（字段缺省保持原值）
        repo.updateSkill("s-1", "路由器配置", "# 步骤", null, null, enabled = false).getOrThrow()

        val body = server.takeRequest().jsonBody()
        assertEquals("false", body["enabled"]!!.jsonPrimitive.content)
        assertEquals("描述缺省不应出现在请求体", null, body["description"])
        assertEquals("触发词缺省不应出现在请求体", null, body["triggers"])
    }

    private fun RecordedRequest.jsonBody(): kotlinx.serialization.json.JsonObject =
        TestRetrofit.json.parseToJsonElement(body!!.utf8()).jsonObject
}
