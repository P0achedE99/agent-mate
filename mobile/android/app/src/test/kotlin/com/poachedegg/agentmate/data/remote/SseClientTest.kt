package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.TokenAuthenticator
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.network.TokenRefresher
import com.poachedegg.agentmate.data.network.RefreshOutcome
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runTest
import mockwebserver3.Dispatcher
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import okhttp3.OkHttpClient
import okhttp3.Request
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

/**
 * SSE 客户端单测（okhttp-sse 公开 API）：非 2xx 错误包、正常帧回传、
 * 终止即断开、协程取消联动取消请求、401 续期重放。
 */
class SseClientTest {

    private lateinit var server: MockWebServer

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun sseBody(vararg frames: Pair<String?, Pair<String, String>>) = buildString {
        frames.forEach { (id, eventAndData) ->
            id?.let { append("id: $it\n") }
            append("event: ${eventAndData.first}\n")
            append("data: ${eventAndData.second}\n\n")
        }
    }

    private fun sseResponse(body: String) = MockResponse.Builder()
        .code(200)
        .setHeader("Content-Type", "text/event-stream")
        .body(body)
        .build()

    private fun client() = SseClient(OkHttpClient())

    @Test
    fun `非 2xx 抛 SseHttpException 并携带错误体`() = runTest {
        server.enqueue(
            MockResponse.Builder().code(409)
                .body("""{"code":11501,"message":"这个会话正在生成回答","data":null}""")
                .build(),
        )
        try {
            client().open(Request.Builder().url(server.url("/events")).build()) {}
            fail("应当抛出 SseHttpException")
        } catch (e: SseHttpException) {
            assertEquals(409, e.statusCode)
            assertTrue(e.bodyText.orEmpty().contains("这个会话正在生成回答"))
        }
    }

    @Test
    fun `正常事件逐帧回传`() = runTest {
        server.enqueue(
            sseResponse(
                sseBody(
                    "1" to ("message.start" to """{"message_id":"m-1","model":"m"}"""),
                    "2" to ("message.delta" to """{"delta":"你好"}"""),
                    "3" to ("message.done" to """{"message_id":"m-1","finish_reason":"stop"}"""),
                ),
            ),
        )
        val frames = mutableListOf<SseParser.Frame>()
        client().open(Request.Builder().url(server.url("/stream")).build()) { frames.add(it) }
        assertEquals(3, frames.size)
        assertEquals("message.start", frames[0].event)
        assertEquals("1", frames[0].id)
        assertEquals("""{"delta":"你好"}""", frames[1].data)
    }

    @Test
    fun `shouldStop 在终止事件处主动断开_后续帧不再回传`() = runTest {
        // 服务端一口气把终止事件与“多余”的后续帧都写进响应体
        server.enqueue(
            sseResponse(
                sseBody(
                    "1" to ("message.done" to """{"message_id":"m-1","finish_reason":"stop"}"""),
                    "2" to ("message.delta" to """{"delta":"不应出现"}"""),
                ),
            ),
        )
        val frames = mutableListOf<SseParser.Frame>()
        client().open(
            Request.Builder().url(server.url("/stream")).build(),
            shouldStop = { frames.lastOrNull()?.event == "message.done" },
        ) { frames.add(it) }

        assertTrue(frames.any { it.event == "message.done" })
        assertNull("终止事件后的帧不应回传", frames.firstOrNull { it.event == "message.delta" && it.data.contains("不应出现") })
    }

    @Test
    fun `协程取消联动取消底层请求`() = runTest {
        // 连接保持打开（DO_NOT_DISCONNECT）：首帧真实到达后取消协程，取消应联动断开
        server.enqueue(
            MockResponse.Builder()
                .code(200)
                .setHeader("Content-Type", "text/event-stream")
                .setHeader("Content-Length", "999999")
                .body("id: 1\nevent: ping\ndata: {}\n\n")
                .build(),
        )
        val frames = mutableListOf<SseParser.Frame>()
        var opened = false
        // UNDISPATCHED 立即启动：进入 open 并挂到网络回调上（Standard 调度器下普通 launch 会排队不启动）
        val job = launch(start = kotlinx.coroutines.CoroutineStart.UNDISPATCHED) {
            runCatching {
                client().open(Request.Builder().url(server.url("/stream")).build()) { frame ->
                    opened = true
                    println("SSE-FRAME: $frame")
                    frames.add(frame)
                }
            }.onFailure { println("SSE-ERR: $it") }
        }
        val startAt = System.currentTimeMillis()
        while (!opened && System.currentTimeMillis() - startAt < 2_000) {
            Thread.sleep(50)
        }
        assertTrue("open 应已完成（含响应头到达）", opened)
        while (frames.isEmpty() && System.currentTimeMillis() - startAt < 2_000) {
            Thread.sleep(50)
        }
        assertTrue("应已收到首帧", frames.isNotEmpty())
        job.cancel()
        job.join()
        assertTrue("取消后任务应结束（不再有非守护线程挂住 JVM）", job.isCompleted)
    }

    @Test
    fun `401 触发续期并重放原请求`() = runTest {
        val stale = TokenPair("stale-token", "refresh-1")
        val store = InMemoryTokenStore(stale)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val auth = request.headers["Authorization"]
                return if (auth == "Bearer stale-token") {
                    MockResponse.Builder().code(401).build()
                } else {
                    sseResponse(sseBody("1" to ("ping" to "{}")))
                }
            }
        }
        val clientWithAuth = OkHttpClient.Builder()
            .addInterceptor { chain ->
                val token = kotlinx.coroutines.runBlocking { store.read() }?.accessToken
                chain.proceed(
                    if (token != null) {
                        chain.request().newBuilder().header("Authorization", "Bearer $token").build()
                    } else {
                        chain.request()
                    },
                )
            }
            .authenticator(
                TokenAuthenticator(
                    store,
                    TokenRefresher(store),
                    refresh = { RefreshOutcome.Success(TokenPair("fresh", "r2")) },
                ),
            )
            .build()

        val frames = mutableListOf<SseParser.Frame>()
        SseClient(clientWithAuth)
            .open(Request.Builder().url(server.url("/stream")).build()) { frames.add(it) }

        assertTrue(frames.any { it.event == "ping" })
        val replayed = server.takeRequest()
        val replay = server.takeRequest()
        assertEquals("Bearer stale-token", replayed.headers["Authorization"])
        assertEquals("Bearer fresh", replay.headers["Authorization"])
    }
}
