package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ChangePasswordRequest
import com.poachedegg.agentmate.data.remote.dto.UpdateUserRequest
import com.poachedegg.agentmate.data.remote.dto.UserPreferencesDto
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Before
import org.junit.Test

/** 用户接口形状测试：当前用户、修改资料、修改密码、个人偏好 */
class UserApiTest {

    private lateinit var server: MockWebServer
    private lateinit var api: UserApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        api = TestRetrofit.userApi(server.url("/api/v1/").toString())
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun RecordedRequest.jsonBody(): kotlinx.serialization.json.JsonObject =
        TestRetrofit.json.parseToJsonElement(body!!.utf8()).jsonObject

    @Test
    fun `当前用户命中契约路径并解析`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{"id":"u-1","email":"uitest@agentmate.local",
                     "nickname":"界面测试","avatar_file_id":null,"role":"user","status":"active",
                     "created_at":"2026-01-01T00:00:00Z"}}
                    """.trimIndent(),
                )
                .build(),
        )

        val envelope = api.getCurrentUser()

        assertEquals("u-1", envelope.data!!.id)
        assertEquals("界面测试", envelope.data!!.nickname)
        assertNull(envelope.data!!.avatarFileId)

        val recorded = server.takeRequest()
        assertEquals("GET", recorded.method)
        assertEquals("/api/v1/users/me", recorded.target)
    }

    @Test
    fun `修改资料走 PATCH 且 snake_case 字段`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{"id":"u-1","email":"uitest@agentmate.local",
                     "nickname":"新昵称","avatar_file_id":null,"role":"user","status":"active",
                     "created_at":"2026-01-01T00:00:00Z"}}
                    """.trimIndent(),
                )
                .build(),
        )

        api.updateCurrentUser(UpdateUserRequest(nickname = "新昵称", avatarFileId = null))

        val recorded = server.takeRequest()
        assertEquals("PATCH", recorded.method)
        assertEquals("/api/v1/users/me", recorded.target)
        assertEquals("新昵称", recorded.jsonBody()["nickname"]!!.jsonPrimitive.content)
    }

    @Test
    fun `修改密码走 PUT 且请求体为 old 与 new`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"成功","data":null}""")
                .build(),
        )

        api.changePassword(ChangePasswordRequest(currentPassword = "old-pass-1", newPassword = "new-pass-2"))

        val recorded = server.takeRequest()
        assertEquals("PUT", recorded.method)
        assertEquals("/api/v1/users/me/password", recorded.target)
        val body = recorded.jsonBody()
        assertEquals("old-pass-1", body["current_password"]!!.jsonPrimitive.content)
        assertEquals("new-pass-2", body["new_password"]!!.jsonPrimitive.content)
    }

    @Test
    fun `读取偏好命中契约路径并解析 snake_case`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"warm","tone_custom":"像朋友一样"}}""")
                .build(),
        )

        val envelope = api.getPreferences()

        assertEquals("warm", envelope.data!!.tone)
        assertEquals("像朋友一样", envelope.data!!.toneCustom)

        val recorded = server.takeRequest()
        assertEquals("GET", recorded.method)
        assertEquals("/api/v1/auth/preferences", recorded.target)
    }

    @Test
    fun `读取偏好缺省 tone 时解析为 null`() = runBlocking {
        // 偏好从未设置过：data 只有空键值结构，tone 缺省
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{}}""")
                .build(),
        )

        val envelope = api.getPreferences()

        assertNull(envelope.data!!.tone)
        assertEquals("", envelope.data!!.toneCustom)
    }

    @Test
    fun `读取偏好缺省 debug_mode 时解码为 false`() = runBlocking {
        // 老服务端 / 从未设置过：data 不带 debug_mode，缺省解码为 false
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"auto","tone_custom":""}}""")
                .build(),
        )

        val envelope = api.getPreferences()

        assertEquals(false, envelope.data!!.debugMode)
    }

    @Test
    fun `读取偏好解析 debug_mode`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"auto","tone_custom":"","debug_mode":true}}""")
                .build(),
        )

        val envelope = api.getPreferences()

        assertEquals(true, envelope.data!!.debugMode)
    }

    @Test
    fun `保存偏好走 PUT 且整体携带全部三个键`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"custom","tone_custom":"像朋友","debug_mode":true}}""")
                .build(),
        )

        api.updatePreferences(UserPreferencesDto(tone = "custom", toneCustom = "像朋友", debugMode = true))

        val recorded = server.takeRequest()
        assertEquals("PUT", recorded.method)
        assertEquals("/api/v1/auth/preferences", recorded.target)
        // PUT 是整体提交：三个键必须全带，缺省的键会被服务端重置为默认值
        val body = recorded.jsonBody()
        assertEquals("custom", body["tone"]!!.jsonPrimitive.content)
        assertEquals("像朋友", body["tone_custom"]!!.jsonPrimitive.content)
        assertEquals(true, body["debug_mode"]!!.jsonPrimitive.boolean)
    }

    @Test
    fun `保存非自定义偏好时描述携带空串`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"tone":"auto","tone_custom":""}}""")
                .build(),
        )

        api.updatePreferences(UserPreferencesDto(tone = "auto", toneCustom = ""))

        val body = server.takeRequest().jsonBody()
        assertEquals("auto", body["tone"]!!.jsonPrimitive.content)
        assertEquals("", body["tone_custom"]!!.jsonPrimitive.content)
    }
}
