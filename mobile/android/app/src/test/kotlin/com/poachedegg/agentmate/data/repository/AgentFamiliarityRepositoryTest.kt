package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.model.FamiliarityLevel
import com.poachedegg.agentmate.model.FamiliarityTip
import kotlinx.coroutines.runBlocking
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/** 熟悉度仓库测试：请求路径、snake_case 字段映射、契约外取值的兜底与错误传播 */
class AgentFamiliarityRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repository: AgentFamiliarityRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        repository = AgentFamiliarityRepositoryImpl(
            agentApi = TestRetrofit.agentApi(server.url("/api/v1/").toString()),
            json = TestRetrofit.json,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    @Test
    fun `请求熟悉度接口并完成字段映射`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"ok","data":{
                        "score":82,"level":"close",
                        "metrics":{"memories_own":3,"memories_shared":9,"profile_ready":true,
                          "conversations":20,"messages":56,
                          "first_chatted_at":"2026-06-01T10:00:00Z","last_active_at":"2026-11-28T21:00:00Z"},
                        "tips":["build_profile"]}}""",
                )
                .build(),
        )

        val result = repository.getFamiliarity("a-1")

        val data = result.getOrThrow()
        assertEquals(82, data.score)
        assertEquals(FamiliarityLevel.CLOSE, data.level)
        assertEquals(3L, data.metrics.memoriesOwn)
        assertEquals(9L, data.metrics.memoriesShared)
        assertEquals(true, data.metrics.profileReady)
        assertEquals(20L, data.metrics.conversations)
        assertEquals(56L, data.metrics.messages)
        assertEquals("2026-06-01T10:00:00Z", data.metrics.firstChattedAt)
        assertEquals("2026-11-28T21:00:00Z", data.metrics.lastActiveAt)
        assertEquals(listOf(FamiliarityTip.BUILD_PROFILE), data.tips)
        assertEquals("/api/v1/agents/a-1/familiarity", server.takeRequest().target)
    }

    @Test
    fun `契约外的建议取值跳过不进领域层`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"score":5,"level":"stranger",
                    "metrics":{"memories_own":0,"memories_shared":0,"profile_ready":false,
                    "conversations":0,"messages":0,"first_chatted_at":null,"last_active_at":null},
                    "tips":["chat_more","future_tip","enable_memory"]}}""")
                .build(),
        )

        val data = repository.getFamiliarity("a-1").getOrThrow()

        // 未知取值被过滤，未知位置的合法取值保留
        assertEquals(listOf(FamiliarityTip.CHAT_MORE, FamiliarityTip.ENABLE_MEMORY), data.tips)
    }

    @Test
    fun `未知等级兜底为初识不猜高档`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"score":99,"level":"soulmate",
                    "metrics":{"memories_own":0,"memories_shared":0,"profile_ready":false,
                    "conversations":0,"messages":0,"first_chatted_at":null,"last_active_at":null},
                    "tips":[]}}""")
                .build(),
        )

        val data = repository.getFamiliarity("a-1").getOrThrow()

        assertEquals(FamiliarityLevel.STRANGER, data.level)
    }

    @Test
    fun `别人的智能体 404 时返回失败结果`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(404)
                .body("""{"code":10001,"message":"资源不存在","data":null}""")
                .build(),
        )

        val result = repository.getFamiliarity("not-mine")

        assertTrue(result.isFailure)
        val error = result.exceptionOrNull()
        assertTrue(error is ApiException)
        assertEquals(404, (error as ApiException).httpStatus)
        assertEquals("资源不存在", error.message)
    }
}
