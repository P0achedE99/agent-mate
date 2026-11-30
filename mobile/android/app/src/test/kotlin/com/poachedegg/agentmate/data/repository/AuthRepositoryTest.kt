package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.remote.AuthApi
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.data.remote.UserApi
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.runBlocking
import retrofit2.converter.kotlinx.serialization.asConverterFactory
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 认证流程测试：登录成功与失败、启动恢复成功与失效、登出。
 * 401 后的令牌续期与重放另有 TokenRefreshAndReplayTest。
 */
class AuthRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var store: InMemoryTokenStore
    private lateinit var repository: AuthRepository
    /** 注销信号句柄：断言登录成功后上一账号的信号被复位 */
    private lateinit var revokedSignal: com.poachedegg.agentmate.data.network.AccountRevokedSignal
    /** 离线缓存归属句柄：断言登录 / 恢复成功后归属被回填 */
    private lateinit var userIdProvider: RecordingCacheUserIdProvider

    /** 记录回填的归属解析器桩 */
    private class RecordingCacheUserIdProvider : com.poachedegg.agentmate.data.local.cache.CacheUserIdProvider {
        val announced = mutableListOf<String>()
        private var memo: String? = null
        private var resolved = false
        override suspend fun currentUserId(): String? {
            if (resolved) return memo
            return null
        }

        override suspend fun announce(userId: String) {
            announced += userId
            memo = userId
            resolved = true
        }

        override suspend fun noteFromWriteThrough(userId: String) = Unit

        override suspend fun invalidate() {
            memo = null
            resolved = false
        }
    }

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        store = InMemoryTokenStore()
        // authed 客户端带拦截器，登出/设备接口据此携带访问令牌
        val authedClient = OkHttpClient.Builder()
            .addInterceptor { chain ->
                val token = runBlocking { store.read() }?.accessToken
                chain.proceed(
                    if (token != null) {
                        chain.request().newBuilder().header("Authorization", "Bearer $token").build()
                    } else {
                        chain.request()
                    },
                )
            }
            .build()
        val authedRetrofit = retrofit2.Retrofit.Builder()
            .baseUrl(server.url("/api/v1/").toString())
            .client(authedClient)
            .addConverterFactory(
                TestRetrofit.json.asConverterFactory("application/json".toMediaType()),
            )
            .build()
        revokedSignal = com.poachedegg.agentmate.data.network.AccountRevokedSignal()
        userIdProvider = RecordingCacheUserIdProvider()
        repository = AuthRepositoryImpl(
            tokenStore = store,
            authApi = TestRetrofit.authApi(server.url("/api/v1/").toString()),
            authedAuthApi = authedRetrofit.create(com.poachedegg.agentmate.data.remote.AuthApi::class.java),
            userApi = TestRetrofit.userApi(server.url("/api/v1/").toString()),
            json = TestRetrofit.json,
            tokenRefresher = com.poachedegg.agentmate.data.network.TokenRefresher(store),
            syncChannelManager = SyncChannelManager(
                sseClient = com.poachedegg.agentmate.data.remote.SseClient(OkHttpClient()),
                tokenStore = store,
                json = TestRetrofit.json,
                baseUrl = server.url("/api/v1/").toString(),
                sessionGate = com.poachedegg.agentmate.data.sync.SessionGate(),
                ioDispatcher = Dispatchers.IO,
                scope = kotlinx.coroutines.CoroutineScope(kotlinx.coroutines.CoroutineName("test")),
            ),
            mustChangePasswordSignal = com.poachedegg.agentmate.data.network.MustChangePasswordSignal(),
            accountRevokedSignal = revokedSignal,
            cacheUserIdProvider = userIdProvider,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun loginOkBody() = """
        {"code":0,"message":"ok","data":{
          "token":{"access_token":"access-1","refresh_token":"refresh-1","token_type":"Bearer",
          "access_token_expires_in":7200,"refresh_token_expires_in":2592000},
          "user":{"id":"u-1","email":"uitest@agentmate.local","nickname":"界面测试",
          "avatar_file_id":null,"role":"user","status":"active",
          "created_at":"2026-01-01T00:00:00Z"}}}
    """.trimIndent()

    @Test
    fun `登录成功后令牌落库并返回用户`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(loginOkBody()).build())

        val result = repository.login("uitest@agentmate.local", "secret-123")

        assertTrue(result.isSuccess)
        assertEquals("uitest@agentmate.local", result.getOrThrow().email)
        val pair = store.read()
        assertEquals("access-1", pair!!.accessToken)
        assertEquals("refresh-1", pair.refreshToken)
        // 登录响应自带当前用户：离线缓存归属随之回填（后续缓存写穿不再解析归属）
        assertEquals(listOf("u-1"), userIdProvider.announced)
    }

    @Test
    fun `登录成功复位上一账号的注销信号`() = runBlocking {
        // 换账号登录前信号被 15201 置位：不复位会把新账号立刻登出
        revokedSignal.trigger()
        server.enqueue(MockResponse.Builder().code(200).body(loginOkBody()).build())

        repository.login("uitest@agentmate.local", "secret-123")

        assertTrue("登录成功应复位注销信号", revokedSignal.triggered.value.not())
    }

    @Test
    fun `登录失败时后端中文说明原样上抛`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(401)
                .body("""{"code":11103,"message":"邮箱或密码错误","data":null}""")
                .build(),
        )

        val result = repository.login("uitest@agentmate.local", "wrong")

        assertTrue(result.isFailure)
        val error = result.exceptionOrNull() as ApiException
        assertEquals("邮箱或密码错误", error.message)
        // 失败不得写入令牌
        assertNull(store.read())
    }

    @Test
    fun `启动恢复成功_先刷新再取当前用户`() = runBlocking {
        store.save(TokenPair("stale-access", "refresh-1"))
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{"access_token":"access-2",
                    "refresh_token":"refresh-2","token_type":"Bearer",
                    "access_token_expires_in":7200,"refresh_token_expires_in":2592000}}
                    """.trimIndent(),
                )
                .build(),
        )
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

        val restored = repository.restoreSession()

        assertTrue(restored is SessionRestore.Restored)
        // 刷新产生的新令牌已轮换落库
        assertEquals("access-2", store.read()!!.accessToken)
        assertEquals("refresh-2", store.read()!!.refreshToken)
        // 冷启动恢复拿到当前用户：离线缓存归属随之回填（之后主界面的缓存
        // 读写只查记忆与持久化，不再反查网络）
        assertEquals(listOf("u-1"), userIdProvider.announced)
        // 第一个请求是刷新，第二个是当前用户
        assertEquals("/api/v1/auth/token/refresh", server.takeRequest().target)
        assertEquals("/api/v1/users/me", server.takeRequest().target)
    }

    @Test
    fun `刷新接口401_清令牌并判定登录失效`() = runBlocking {
        store.save(TokenPair("stale-access", "expired-refresh"))
        server.enqueue(
            MockResponse.Builder().code(401)
                .body("""{"code":11105,"message":"登录已过期，请重新登录","data":null}""")
                .build(),
        )

        val restored = repository.restoreSession()

        assertTrue(restored is SessionRestore.Invalid)
        assertNull("明确401必须清理令牌", store.read())
    }

    @Test
    fun `刷新接口500与429_令牌保留并报告不可达`() = runBlocking {
        store.save(TokenPair("access-1", "refresh-1"))
        server.enqueue(MockResponse.Builder().code(500).body("""{"code":500,"message":"服务器开小差","data":null}""").build())
        val on500 = repository.restoreSession()
        assertTrue(on500 is SessionRestore.Unreachable)
        assertNotNull("500 不应清令牌", store.read())

        server.enqueue(MockResponse.Builder().code(429).body("""{"code":429,"message":"请求过快","data":null}""").build())
        val on429 = repository.restoreSession()
        assertTrue(on429 is SessionRestore.Unreachable)
        assertNotNull("429 不应清令牌", store.read())
    }

    @Test
    fun `网络故障_令牌保留并报告不可达`() = runBlocking {
        store.save(TokenPair("access-1", "refresh-1"))
        server.close() // 连接拒绝 → IOException

        val restored = repository.restoreSession()

        assertTrue(restored is SessionRestore.Unreachable)
        assertNotNull("网络故障不应清令牌", store.read())
    }

    @Test
    fun `登出与设备接口携带访问令牌`() = runBlocking {
        store.save(TokenPair("access-9", "refresh-9"))
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"list":[],"total":0,"page":1,"page_size":100}}""",
            ).build(),
        )
        server.enqueue(MockResponse.Builder().code(200).body("""{"code":0,"message":"ok","data":null}""").build())

        repository.listDevices().getOrThrow()
        repository.logout()

        // 登出走 authed 客户端：必须带 Authorization；设备列表同理
        val devicesReq = server.takeRequest()
        assertEquals("Bearer access-9", devicesReq.headers["Authorization"])
        val logoutReq = server.takeRequest()
        assertEquals("Bearer access-9", logoutReq.headers["Authorization"])
    }

    @Test
    fun `无刷新令牌时直接判定未登录`() = runBlocking {
        assertTrue(repository.restoreSession() is SessionRestore.Invalid)
        assertEquals(0, server.requestCount)
    }

    @Test
    fun `登出调用接口后清理本地令牌`() = runBlocking {
        store.save(TokenPair("access-1", "refresh-1"))
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"成功","data":null}""")
                .build(),
        )

        repository.logout()

        assertNull(store.read())
        assertEquals("/api/v1/auth/logout", server.takeRequest().target)
    }

    @Test
    fun `登出接口失败也照常清理本地令牌`() = runBlocking {
        store.save(TokenPair("access-1", "refresh-1"))
        // 连接在开始时被掐断，模拟网络不可用
        server.enqueue(
            MockResponse.Builder()
                .onRequestStart(mockwebserver3.SocketEffect.CloseSocket())
                .build(),
        )

        repository.logout()

        assertNull(store.read())
    }
}
