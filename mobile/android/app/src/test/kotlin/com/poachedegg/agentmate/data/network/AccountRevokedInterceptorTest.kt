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
 * 403/15201（账号已注销）哨兵拦截器单测：命中业务码 15201 时置位全局信号，
 * 其余 403（11110 停用、11109 强制改密）与正常响应不触发；错误体照常透传。
 */
class AccountRevokedInterceptorTest {

    private fun errorBody(code: Int, message: String) =
        """{"code":$code,"message":"$message","data":null}"""

    private fun client(signal: AccountRevokedSignal): OkHttpClient =
        OkHttpClient.Builder()
            .addInterceptor(AccountRevokedInterceptor(signal, TestRetrofit.json))
            .build()

    private fun executeOnce(client: OkHttpClient, url: okhttp3.HttpUrl) = runBlocking {
        client.newCall(Request.Builder().url(url).build()).execute().close()
    }

    @Test
    fun `403 且业务码 15201 时置位注销信号`() {
        val server = MockWebServer()
        val errorBody = errorBody(15201, "账号已注销")
        server.enqueue(
            MockResponse.Builder().code(403).body(errorBody).build(),
        )
        server.start()
        val signal = AccountRevokedSignal()

        val response = runBlocking {
            client(signal).newCall(
                Request.Builder().url(server.url("/api/v1/conversations")).build(),
            ).execute()
        }
        val deliveredBody = response.body?.string()

        assertEquals("错误体照常透传给调用方", 403, response.code)
        assertEquals("透传的响应体应与后端返回一致", errorBody, deliveredBody)
        assertTrue("403/15201 应置位注销信号", signal.triggered.value)
        server.close()
    }

    @Test
    fun `其余403业务码与正常响应不触发`() {
        val server = MockWebServer()
        server.enqueue(MockResponse.Builder().code(403).body(errorBody(11110, "账号已被停用，请联系管理员")).build())
        server.enqueue(MockResponse.Builder().code(403).body(errorBody(11109, "请先设置新密码后再使用")).build())
        server.enqueue(MockResponse.Builder().code(200).body("""{"code":0,"message":"成功","data":null}""").build())
        server.start()
        val signal = AccountRevokedSignal()
        val call = client(signal)
        val url = server.url("/api/v1/conversations")

        executeOnce(call, url)
        executeOnce(call, url)
        executeOnce(call, url)

        assertFalse("普通 403 与强制改密不应触发注销信号", signal.triggered.value)
        server.close()
    }

    @Test
    fun `403 加非JSON错误体不触发`() {
        val server = MockWebServer()
        server.enqueue(MockResponse.Builder().code(403).body("<html>forbidden</html>").build())
        server.start()
        val signal = AccountRevokedSignal()

        executeOnce(client(signal), server.url("/api/v1/conversations"))

        assertFalse("解析不出业务码不应触发", signal.triggered.value)
        server.close()
    }
}
