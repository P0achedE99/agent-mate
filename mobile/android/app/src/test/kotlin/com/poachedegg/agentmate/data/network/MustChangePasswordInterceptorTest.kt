package com.poachedegg.agentmate.data.network

import com.poachedegg.agentmate.data.remote.TestRetrofit
import kotlinx.coroutines.runBlocking
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.OkHttpClient
import okhttp3.Request
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 403/11109 哨兵拦截器单测：命中业务码 11109 时置位全局信号，
 * 其余 403（11110 停用、11111 非管理员）与正常响应不触发；
 * 错误体本身照常透传给调用方。
 */
class MustChangePasswordInterceptorTest {

    private fun errorBody(code: Int, message: String) =
        """{"code":$code,"message":"$message","data":null}"""

    private fun client(signal: MustChangePasswordSignal): OkHttpClient =
        OkHttpClient.Builder()
            .addInterceptor(MustChangePasswordInterceptor(signal, TestRetrofit.json))
            .build()

    @Test
    fun `403 且业务码 11109 时置位信号`() {
        val server = MockWebServer()
        server.enqueue(
            MockResponse.Builder().code(403).body(errorBody(11109, "请先设置新密码后再使用")).build(),
        )
        server.start()
        val signal = MustChangePasswordSignal()

        val response = runBlocking {
            client(signal).newCall(
                Request.Builder().url(server.url("/api/v1/conversations")).build(),
            ).execute()
        }

        assertEquals(403, response.code)
        assertTrue("403/11109 应置位强制改密信号", signal.triggered.value)
        server.close()
    }

    @Test
    fun `其余 403 业务码不触发信号`() {
        val server = MockWebServer()
        server.enqueue(
            MockResponse.Builder().code(403).body(errorBody(11110, "账号已被停用，请联系管理员")).build(),
        )
        server.enqueue(
            MockResponse.Builder().code(403).body(errorBody(11111, "需要管理员权限")).build(),
        )
        server.start()
        val signal = MustChangePasswordSignal()
        val call = client(signal)

        runBlocking {
            call.newCall(Request.Builder().url(server.url("/api/v1/conversations")).build()).execute().close()
            call.newCall(Request.Builder().url(server.url("/api/v1/admin/users")).build()).execute().close()
        }

        assertFalse("403/11110 不应触发", signal.triggered.value)
        server.close()
    }

    @Test
    fun `正常响应与非 JSON 错误体不触发信号`() {
        val server = MockWebServer()
        server.enqueue(
            MockResponse.Builder().code(200).body("""{"code":0,"message":"成功","data":{}}""").build(),
        )
        server.enqueue(MockResponse.Builder().code(502).body("<html>bad gateway</html>").build())
        server.start()
        val signal = MustChangePasswordSignal()
        val call = client(signal)

        runBlocking {
            call.newCall(Request.Builder().url(server.url("/api/v1/conversations")).build()).execute().close()
            call.newCall(Request.Builder().url(server.url("/api/v1/conversations")).build()).execute().close()
        }

        assertFalse("正常响应不应触发", signal.triggered.value)
        server.close()
    }
}
