package com.poachedegg.agentmate.data.network

import kotlinx.coroutines.runBlocking
import mockwebserver3.Dispatcher
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import okhttp3.OkHttpClient
import okhttp3.Request
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Before
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

/**
 * 令牌刷新与重放：
 * 1. 401 后用刷新令牌续期并重放原请求；
 * 2. 并发多个 401 时刷新接口只被调用一次。
 */
class TokenRefreshAndReplayTest {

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

    /** 旧令牌一律 401，新令牌 200；便于断言重放行为 */
    private fun tokenAwareDispatcher(staleToken: String) = object : Dispatcher() {
        override fun dispatch(request: RecordedRequest): MockResponse {
            val auth = request.headers["Authorization"]
            return if (auth == "Bearer $staleToken") {
                MockResponse.Builder().code(401).build()
            } else {
                MockResponse.Builder().code(200).body("ok").build()
            }
        }
    }

    private fun client(store: TokenStore, refresh: suspend (String) -> RefreshOutcome): OkHttpClient =
        OkHttpClient.Builder()
            .addInterceptor(AuthInterceptor(store))
            .authenticator(TokenAuthenticator(store, TokenRefresher(store), refresh))
            .build()

    @Test
    fun `401 触发刷新并重放原请求`() {
        val stale = TokenPair("stale-token", "refresh-1")
        val store = InMemoryTokenStore(stale)
        val refreshCount = AtomicInteger(0)
        server.dispatcher = tokenAwareDispatcher("stale-token")

        val refreshed = TokenPair("fresh-token", "refresh-2")
        val ok = client(store) {
            refreshCount.incrementAndGet()
            RefreshOutcome.Success(refreshed)
        }

        val response = ok.newCall(
            Request.Builder().url(server.url("/data")).build(),
        ).execute()

        assertEquals(200, response.code)
        assertEquals(1, refreshCount.get())
        assertEquals("fresh-token", runBlocking { store.read() }?.accessToken)

        // 两次请求：初次带旧令牌，重放带新令牌
        val first = server.takeRequest(1, TimeUnit.SECONDS)
        val second = server.takeRequest(1, TimeUnit.SECONDS)
        assertNotNull(first)
        assertNotNull(second)
        assertEquals("Bearer stale-token", first!!.headers["Authorization"])
        assertEquals("Bearer fresh-token", second!!.headers["Authorization"])
    }

    @Test
    fun `并发多个 401 只刷新一次`() {
        val stale = TokenPair("stale-token", "refresh-1")
        val store = InMemoryTokenStore(stale)
        val refreshCount = AtomicInteger(0)
        server.dispatcher = tokenAwareDispatcher("stale-token")

        val refreshed = TokenPair("fresh-token", "refresh-2")
        val ok = client(store) {
            refreshCount.incrementAndGet()
            RefreshOutcome.Success(refreshed)
        }

        val threads = 4
        val latch = CountDownLatch(threads)
        val pool = Executors.newFixedThreadPool(threads)
        val codes = java.util.Collections.synchronizedList(mutableListOf<Int>())
        repeat(threads) {
            pool.execute {
                try {
                    codes.add(
                        ok.newCall(Request.Builder().url(server.url("/data")).build())
                            .execute().code,
                    )
                } finally {
                    latch.countDown()
                }
            }
        }
        pool.shutdown()
        latch.await(20, TimeUnit.SECONDS)

        assertEquals(threads, codes.size)
        assertEquals(threads, codes.count { it == 200 })
        assertEquals("刷新接口只应被调用一次", 1, refreshCount.get())

        // 4 个初始请求 + 4 个重放
        assertEquals(threads * 2, server.requestCount)
    }

    @Test
    fun `刷新接口明确401时清空令牌`() {
        val store = InMemoryTokenStore(TokenPair("stale-token", "refresh-1"))
        server.dispatcher = tokenAwareDispatcher("stale-token")

        val ok = client(store) { RefreshOutcome.Invalid }

        val response = ok.newCall(
            Request.Builder().url(server.url("/data")).build(),
        ).execute()

        assertEquals(401, response.code)
        assertEquals(null, runBlocking { store.read() })
    }

    @Test
    fun `续期网络异常不清令牌_恢复后重试成功`() {
        val store = InMemoryTokenStore(TokenPair("stale-token", "refresh-1"))
        server.dispatcher = tokenAwareDispatcher("stale-token")
        // 可拨动的时钟：瞬时失败后有 2s 冷却，测试把窗口拨过再验证恢复路径
        var now = 0L
        val refresher = TokenRefresher(store).apply { nowMillis = { now } }

        // 第一轮：续期按瞬时故障处理（IOException/5xx/429 在网络层映射为 Transient）
        var outcome: RefreshOutcome = RefreshOutcome.Transient
        val ok = OkHttpClient.Builder()
            .addInterceptor(AuthInterceptor(store))
            .authenticator(TokenAuthenticator(store, refresher, refresh = { outcome }))
            .build()

        val first = ok.newCall(
            Request.Builder().url(server.url("/data")).build(),
        ).execute()

        assertEquals("瞬时故障只让本次请求失败", 401, first.code)
        assertNotNull("令牌必须保留", runBlocking { store.read() })

        // 第二轮：把冷却窗口拨过去（模拟稍后重试），网络恢复，续期成功并重放
        now += TokenRefresher.TRANSIENT_COOLDOWN_MS + 1
        outcome = RefreshOutcome.Success(TokenPair("fresh-token", "refresh-2"))
        val second = ok.newCall(
            Request.Builder().url(server.url("/data")).build(),
        ).execute()

        assertEquals(200, second.code)
        assertEquals("fresh-token", runBlocking { store.read() }?.accessToken)
        // 请求序：初次(stale) → 重试初次(stale) → 重放(fresh)
        server.takeRequest(1, TimeUnit.SECONDS)
        val retried = server.takeRequest(1, TimeUnit.SECONDS)
        val replayed = server.takeRequest(1, TimeUnit.SECONDS)
        assertEquals("Bearer stale-token", retried!!.headers["Authorization"])
        assertEquals("Bearer fresh-token", replayed!!.headers["Authorization"])
    }
}
