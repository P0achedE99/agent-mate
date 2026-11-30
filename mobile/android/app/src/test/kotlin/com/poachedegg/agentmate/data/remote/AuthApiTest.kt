package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.LoginRequest
import com.poachedegg.agentmate.data.remote.dto.LogoutRequest
import com.poachedegg.agentmate.data.remote.dto.RefreshTokenRequest
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 认证接口形状测试：按契约核对请求（路径、方法、请求体）与响应解析。
 */
class AuthApiTest {

    private lateinit var server: MockWebServer
    private lateinit var api: AuthApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        api = TestRetrofit.authApi(server.url("/api/v1/").toString())
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun RecordedRequest.jsonBody(): kotlinx.serialization.json.JsonObject =
        TestRetrofit.json.parseToJsonElement(body!!.utf8()).jsonObject

    @Test
    fun `登录请求按契约携带设备名与平台并解析令牌对与用户`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{
                      "token":{
                        "access_token":"access-1","refresh_token":"refresh-1","token_type":"Bearer",
                        "access_token_expires_in":7200,"refresh_token_expires_in":2592000},
                      "user":{"id":"u-1","email":"uitest@agentmate.local","nickname":"界面测试",
                        "avatar_file_id":null,"role":"user","status":"active",
                        "created_at":"2026-01-01T00:00:00Z"}
                    }}
                    """.trimIndent(),
                )
                .build(),
        )

        val envelope = api.login(
            LoginRequest(
                email = "uitest@agentmate.local",
                password = "secret-123",
                deviceName = "Android · Pixel 8",
                platform = "android",
            ),
        )

        assertEquals(0, envelope.code)
        assertEquals("access-1", envelope.data!!.token.accessToken)
        assertEquals("refresh-1", envelope.data!!.token.refreshToken)
        assertEquals("uitest@agentmate.local", envelope.data!!.user.email)
        assertNull(envelope.data!!.user.avatarFileId)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/auth/login", recorded.target)
        val body = recorded.jsonBody()
        assertEquals("uitest@agentmate.local", body["email"]!!.jsonPrimitive.content)
        assertEquals("Android · Pixel 8", body["device_name"]!!.jsonPrimitive.content)
        assertEquals("android", body["platform"]!!.jsonPrimitive.content)
    }

    @Test
    fun `刷新令牌请求体字段为 refresh_token`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{
                      "access_token":"access-2","refresh_token":"refresh-2","token_type":"Bearer",
                      "access_token_expires_in":7200,"refresh_token_expires_in":2592000}}
                    """.trimIndent(),
                )
                .build(),
        )

        val envelope = api.refresh(RefreshTokenRequest("refresh-old"))

        assertEquals("access-2", envelope.data!!.accessToken)
        assertEquals("refresh-2", envelope.data!!.refreshToken)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/auth/token/refresh", recorded.target)
        assertEquals("refresh-old", recorded.jsonBody()["refresh_token"]!!.jsonPrimitive.content)
    }

    @Test
    fun `登出请求命中契约路径`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"成功","data":null}""")
                .build(),
        )

        api.logout(LogoutRequest(allDevices = false))

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/auth/logout", recorded.target)
        assertTrue(recorded.body!!.utf8().contains("\"all_devices\":false"))
    }

    @Test
    fun `设备列表带分页参数并解析列表`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{
                      "list":[{"id":"d-1","device_name":"Android · Pixel 8","platform":"android",
                        "is_current":true,"last_active_at":"2026-01-01T00:00:00Z",
                        "expires_at":"2026-01-31T00:00:00Z","created_at":"2026-01-01T00:00:00Z"}],
                      "total":1,"page":1,"page_size":20}}
                    """.trimIndent(),
                )
                .build(),
        )

        val envelope = api.listDevices(page = 1, pageSize = 20)

        assertEquals(1, envelope.data!!.total)
        val device = envelope.data!!.list.single()
        assertEquals("Android · Pixel 8", device.deviceName)
        assertTrue(device.isCurrent)

        val recorded = server.takeRequest()
        assertEquals("/api/v1/auth/devices?page=1&page_size=20", recorded.target)
    }

    @Test
    fun `下线设备走 DELETE 路径`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"成功","data":null}""")
                .build(),
        )

        api.revokeDevice("d-2")

        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/auth/devices/d-2", recorded.target)
    }

    @Test
    fun `错误体可按统一包解析出业务码与中文说明`() {
        // 契约：错误响应与成功响应同构，message 可直接展示给用户
        val parsed = TestRetrofit.json.decodeFromString<ErrorEnvelope>(
            """{"code":40101,"message":"邮箱或密码错误","data":null}""",
        )
        assertEquals(40101, parsed.code)
        assertEquals("邮箱或密码错误", parsed.message)
    }
}
