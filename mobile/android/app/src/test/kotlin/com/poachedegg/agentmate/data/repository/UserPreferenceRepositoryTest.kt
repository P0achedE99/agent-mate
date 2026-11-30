package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.model.ReplyTone
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.boolean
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

/** 个人偏好仓库测试：读回兜底、保存载荷（整体提交三个键）与归一回填 */
class UserPreferenceRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repository: UserPreferenceRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        repository = UserPreferenceRepositoryImpl(
            userApi = TestRetrofit.userApi(server.url("/api/v1/").toString()),
            json = TestRetrofit.json,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    @Test
    fun `读回已知语气原样映射`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"gentle","tone_custom":""}}""")
                .build(),
        )

        val prefs = repository.getPreferences().getOrThrow()

        assertEquals(ReplyTone.GENTLE, prefs.tone)
        assertEquals("", prefs.toneCustom)
    }

    @Test
    fun `读回未设置与未知语气兜底为自适应`() = runBlocking {
        // tone 从未设置过
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{}}""")
                .build(),
        )
        // 服务端新增的取值，老客户端不认识
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"brand_new_tone"}}""")
                .build(),
        )

        val unset = repository.getPreferences().getOrThrow()
        assertEquals(ReplyTone.AUTO, unset.tone)

        val unknown = repository.getPreferences().getOrThrow()
        assertEquals(ReplyTone.AUTO, unknown.tone)
    }

    @Test
    fun `读回 debug_mode_缺省 false_带值原样`() = runBlocking {
        // 不带 debug_mode（老服务端 / 从未设置）：缺省 false
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"auto"}}""")
                .build(),
        )
        // 带上 true：原样读回
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"auto","debug_mode":true}}""")
                .build(),
        )

        assertFalse(repository.getPreferences().getOrThrow().debugMode)
        assertTrue(repository.getPreferences().getOrThrow().debugMode)
    }

    @Test
    fun `读回成功后更新共享偏好快照`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"warm","debug_mode":true}}""")
                .build(),
        )

        assertNull(repository.preferences.value)
        repository.getPreferences().getOrThrow()

        val snapshot = repository.preferences.value
        assertEquals(ReplyTone.WARM, snapshot?.tone)
        assertTrue(snapshot?.debugMode == true)
    }

    @Test
    fun `保存载荷整体携带三个键并原样透传`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"warm","tone_custom":"","debug_mode":true}}""")
                .build(),
        )

        repository.updatePreferences(ReplyTone.WARM, "随手填的描述", debugMode = true).getOrThrow()

        val body = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertEquals("warm", body["tone"]!!.jsonPrimitive.content)
        // tone 非 custom 时描述一律空串（与网站同一口径）
        assertEquals("", body["tone_custom"]!!.jsonPrimitive.content)
        // PUT 是整体提交：调试开关原样带上，保存语气不把它重置掉
        assertEquals(true, body["debug_mode"]!!.jsonPrimitive.boolean)
    }

    @Test
    fun `保存自定义语气带去空白描述并用归一结果回填`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"custom","tone_custom":"像朋友","debug_mode":false}}""")
                .build(),
        )

        val saved = repository.updatePreferences(ReplyTone.CUSTOM, "  像朋友  ", debugMode = false).getOrThrow()

        val body = TestRetrofit.json.parseToJsonElement(
            server.takeRequest().body!!.utf8(),
        ).jsonObject
        assertEquals("custom", body["tone"]!!.jsonPrimitive.content)
        assertEquals("像朋友", body["tone_custom"]!!.jsonPrimitive.content)
        // 返回服务端归一结果供表单回填
        assertEquals(ReplyTone.CUSTOM, saved.tone)
        assertEquals("像朋友", saved.toneCustom)
        assertFalse(saved.debugMode)
    }

    @Test
    fun `保存成功后共享快照随之更新`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"auto","tone_custom":"","debug_mode":false}}""")
                .build(),
        )

        repository.updatePreferences(ReplyTone.AUTO, "", debugMode = false).getOrThrow()

        assertFalse(repository.preferences.value?.debugMode ?: true)
    }
}
