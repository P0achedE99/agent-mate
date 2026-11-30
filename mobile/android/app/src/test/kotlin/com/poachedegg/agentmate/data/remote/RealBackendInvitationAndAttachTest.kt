package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.network.AuthInterceptor
import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.RefreshOutcome
import com.poachedegg.agentmate.data.network.refreshOutcomeOf
import com.poachedegg.agentmate.data.network.TokenAuthenticator
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.ChangePasswordRequest
import com.poachedegg.agentmate.data.remote.dto.RefreshTokenRequest
import com.poachedegg.agentmate.data.remote.dto.UserDto
import com.poachedegg.agentmate.data.repository.AgentRepositoryImpl
import com.poachedegg.agentmate.data.repository.AuthRepositoryImpl
import com.poachedegg.agentmate.data.repository.ChatStreamOutcome
import com.poachedegg.agentmate.data.repository.ChatStreamRequest
import com.poachedegg.agentmate.data.repository.ConversationRepositoryImpl
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.model.ChatEvent
import kotlinx.coroutines.CoroutineName
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelChildren
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assume
import org.junit.Test
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory
import retrofit2.http.Body
import retrofit2.http.PATCH
import retrofit2.http.POST
import retrofit2.http.Path
import java.util.Queue
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.TimeUnit

/**
 * 真实后端联调（邀请制安卓部分 + 接入进行中的回答）。
 *
 * 只在设置 AGENTMATE_REAL_BASE_URL / AGENTMATE_REAL_EMAIL / AGENTMATE_REAL_PASSWORD
 * 时运行，凭据只经环境变量传入，不写进任何文件、夹具或日志。
 *
 * 邀请制用例用管理员账号临时创建一次性用户（昵称带 android- 前缀），
 * 用完停用；改密后的密码只活在本次测试进程里，不落在任何文件上。
 */

/** 管理员建号请求（契约 AdminUserCreateRequest：仅 email 必填） */
@Serializable
data class AdminUserCreateRequest(
    val email: String,
    val nickname: String? = null,
)

/** 管理员改用户请求（契约 AdminUserUpdateRequest：至少一项；停用走 status） */
@Serializable
data class AdminUserUpdateRequest(
    val nickname: String? = null,
    val role: String? = null,
    val status: String? = null,
)

/** 建号响应 data：新用户 + 只出现一次的初始密码 */
@Serializable
data class AdminUserCreateData(
    val user: UserDto,
    @kotlinx.serialization.SerialName("initial_password") val initialPassword: String,
)

/** 管理员接口（仅测试用）：建号与停用 */
interface AdminTestApi {
    @POST("admin/users")
    suspend fun createUser(@Body body: AdminUserCreateRequest): ApiEnvelope<AdminUserCreateData>

    @PATCH("admin/users/{userId}")
    suspend fun updateUser(
        @Path("userId") userId: String,
        @Body body: AdminUserUpdateRequest,
    ): ApiEnvelope<UserDto>
}

class RealBackendInvitationAndAttachTest {

    private val baseUrl: String? = System.getenv("AGENTMATE_REAL_BASE_URL")
    private val email: String? = System.getenv("AGENTMATE_REAL_EMAIL")
    private val password: String? = System.getenv("AGENTMATE_REAL_PASSWORD")

    /** 测试中创建、结束后要清理的资源 */
    private val conversationIdsToClean = mutableListOf<String>()
    private var createdUserId: String? = null

    /** 组网结果：真实网络栈 + 真实仓库层（与 RealBackendChatSmokeTest 相同的装配） */
    private class Stack(
        val repo: ConversationRepositoryImpl,
        val agentRepo: AgentRepositoryImpl,
        val authRepo: AuthRepositoryImpl,
        val adminApi: AdminTestApi,
        val userApi: com.poachedegg.agentmate.data.remote.UserApi,
        val store: InMemoryTokenStore,
        val scope: CoroutineScope,
    )

    private fun buildStack(base: String, json: Json): Stack {
        val store = InMemoryTokenStore()
        val refreshApi = plainRetrofit(base, json, OkHttpClient()).create(AuthApi::class.java)
        val authenticator = TokenAuthenticator(
            tokenStore = store,
            refresher = com.poachedegg.agentmate.data.network.TokenRefresher(store),
            refresh = { refreshToken ->
                runCatching {
                    val envelope = refreshApi.refresh(RefreshTokenRequest(refreshToken))
                    if (envelope.code == 0 && envelope.data != null) {
                        RefreshOutcome.Success(TokenPair(envelope.data.accessToken, envelope.data.refreshToken))
                    } else {
                        RefreshOutcome.Invalid
                    }
                }.getOrElse(::refreshOutcomeOf)
            },
        )
        val client = OkHttpClient.Builder()
            .addInterceptor(AuthInterceptor(store))
            .authenticator(authenticator)
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(60, TimeUnit.SECONDS)
            .build()
        val sse = SseClient(client.newBuilder().readTimeout(90, TimeUnit.SECONDS).build())
        val authedRetrofit = plainRetrofit(base, json, client)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO + CoroutineName("invite-smoke-sync"))
        return Stack(
            repo = ConversationRepositoryImpl(
                chatApi = authedRetrofit.create(ChatApi::class.java),
                fileApi = authedRetrofit.create(FileApi::class.java),
                sseClient = sse,
                json = json,
                baseUrl = base,
            ),
            agentRepo = AgentRepositoryImpl(
                agentApi = authedRetrofit.create(AgentApi::class.java),
                agentAvatarApi = authedRetrofit.create(com.poachedegg.agentmate.data.remote.AgentAvatarApi::class.java),
                fileApi = authedRetrofit.create(FileApi::class.java),
                json = json,
            ),
            authRepo = AuthRepositoryImpl(
                tokenStore = store,
                authApi = TestRetrofit.authApi(base),
                authedAuthApi = authedRetrofit.create(AuthApi::class.java),
                userApi = authedRetrofit.create(com.poachedegg.agentmate.data.remote.UserApi::class.java),
                json = json,
                tokenRefresher = com.poachedegg.agentmate.data.network.TokenRefresher(store),
                syncChannelManager = SyncChannelManager(
                    sseClient = sse,
                    tokenStore = store,
                    json = json,
                    baseUrl = base,
                    sessionGate = com.poachedegg.agentmate.data.sync.SessionGate(),
                    ioDispatcher = Dispatchers.IO,
                    scope = scope,
                ),
                mustChangePasswordSignal = com.poachedegg.agentmate.data.network.MustChangePasswordSignal(),
            accountRevokedSignal = com.poachedegg.agentmate.data.network.AccountRevokedSignal(),
            cacheUserIdProvider = com.poachedegg.agentmate.data.local.cache.UserCacheUserIdProvider(
                persisted = com.poachedegg.agentmate.data.local.cache.InMemoryCacheUserIdPersistedStore(),
            ),
            ),
            adminApi = authedRetrofit.create(AdminTestApi::class.java),
            userApi = authedRetrofit.create(com.poachedegg.agentmate.data.remote.UserApi::class.java),
            store = store,
            scope = scope,
        )
    }

    private fun plainRetrofit(base: String, json: Json, client: OkHttpClient): Retrofit =
        Retrofit.Builder()
            .baseUrl(base)
            .client(client)
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()

    /**
     * 邀请制安卓部分：管理员建号 → 待改密码账号登录成功但被 11109 拦住 →
     * 改密 → 接口放行 → 用新密码可重登。全链路等价于界面上的
     * 「登录落在强制改密页（不可跳过）→ 改密成功 → 进入主界面」。
     */
    @Test
    fun `真实后端_待改密码账号登录被拦后改密成功`() = runBlocking {
        Assume.assumeNotNull(baseUrl, email, password)
        val base = baseUrl!!
        val admin = buildStack(base, TestRetrofit.json)
        val suffix = System.currentTimeMillis()
        val oneOffEmail = "android-oneoff-$suffix@agentmate.local"
        val oneOffNickname = "android-oneoff-$suffix"
        // 改密后的新密码只存在于测试进程内存，不落在任何文件
        val newPassword = "One0ff-Android-2026"

        try {
            val adminLogin = admin.authRepo.login(email!!, password!!)
            assertTrue("管理员登录失败: ${adminLogin.exceptionOrNull()?.message}", adminLogin.isSuccess)

            // ---- 0. 管理员建一次性账号 ----
            val created = admin.adminApi.createUser(
                AdminUserCreateRequest(email = oneOffEmail, nickname = oneOffNickname),
            )
            assertEquals(0, created.code)
            val createdUser = created.data ?: error("建号响应缺少 data")
            createdUserId = createdUser.user.id
            val initialPassword = createdUser.initialPassword
            assertTrue("新账号的 must_change_password 应为真", createdUser.user.mustChangePassword)

            // ---- 1. 待改密码账号登录：登录本身放行，用户对象带标记 ----
            val user = buildStack(base, TestRetrofit.json)
            val login = user.authRepo.login(oneOffEmail, initialPassword)
            assertTrue("待改密码账号应能登录: ${login.exceptionOrNull()?.message}", login.isSuccess)
            assertTrue("登录响应应带 must_change_password=true", login.getOrThrow().mustChangePassword)

            // ---- 2. 登录后被拦：除四个放行接口外全部 403/11109（界面无法跳过） ----
            val blocked = user.repo.listConversations(page = 1, pageSize = 20)
            val error = blocked.exceptionOrNull()
            assertTrue("受保护接口应被拦: $error", error is ApiException)
            assertEquals(11109, (error as ApiException).businessCode)
            assertEquals(403, error.httpStatus)

            // ---- 3. 改密（契约 PUT users/me/password，current_password 字段名） ----
            val changed = user.userApi.changePassword(
                ChangePasswordRequest(currentPassword = initialPassword, newPassword = newPassword),
            )
            assertEquals(0, changed.code)

            // ---- 4. 改密后：标记解除、接口放行 ----
            val me = user.userApi.getCurrentUser()
            assertEquals("改密后 must_change_password 应为 false", false, me.data!!.mustChangePassword)
            user.repo.listConversations(page = 1, pageSize = 20).getOrThrow()

            // ---- 5. 新密码可重登，且不再带强制改密标记 ----
            val relogin = buildStack(base, TestRetrofit.json)
            val reloginResult = relogin.authRepo.login(oneOffEmail, newPassword)
            assertTrue("新密码应能重登: ${reloginResult.exceptionOrNull()?.message}", reloginResult.isSuccess)
            assertTrue(reloginResult.getOrThrow().mustChangePassword.not())
            relogin.scope.cancel()
            user.scope.cancel()
        } finally {
            // ---- 清理：一次性账号停用（按联调约定，用完即停） ----
            runCatching {
                createdUserId?.let {
                    admin.adminApi.updateUser(it, AdminUserUpdateRequest(status = "disabled"))
                }
            }
            admin.scope.cancel()
        }
        Unit
    }

    /**
     * 接入进行中的回答（契约 E7）：第一条连接生成中，第二条连接用
     * GET .../messages/{id}/stream 中途接入，以 message.start 开始补发，
     * 随后持续收到增量直到终止事件；两条流以同一结束原因收尾，且收到的
     * 增量序列全量一致（服务端补发丢增量的缺陷已修复，见提交 6878cef）。
     */
    @Test
    fun `真实后端_第二连接中途接入同一条回答直到结束`() = runBlocking {
        Assume.assumeNotNull(baseUrl, email, password)
        val base = baseUrl!!
        val stack = buildStack(base, TestRetrofit.json)
        val repo = stack.repo
        try {
            val login = stack.authRepo.login(email!!, password!!)
            assertTrue("登录失败: ${login.exceptionOrNull()?.message}", login.isSuccess)

            val agents = stack.agentRepo.listAgents().getOrThrow()
            val agent = agents.firstOrNull { it.isBuiltin } ?: error("没有可用的内置智能体")
            val conv = repo.createConversation(agent.id).getOrThrow()
            conversationIdsToClean += conv.id

            // ---- 第一条连接：发起生成 ----
            val firstEvents = ConcurrentLinkedQueue<ChatEvent>()
            var firstOutcome: ChatStreamOutcome? = null
            val firstJob = launch {
                firstOutcome = runCatching {
                    repo.openChatStream(ChatStreamRequest.Send(conv.id, STOP_PROMPT), null) { firstEvents.add(it) }
                }.getOrNull()
            }
            withTimeoutOrNull(45_000) {
                while (firstEvents.none { it is ChatEvent.MessageDelta }) delay(100)
            } ?: error("[中途接入] 45s 内未收到正文增量")
            val assistantId = (firstEvents.firstOrNull { it is ChatEvent.MessageStart }
                as? ChatEvent.MessageStart)?.messageId ?: error("[中途接入] 缺少 message.start")
            assertNotNull(assistantId)

            // ---- 第二条连接：中途接入同一条回答（只读接口，不占用生成锁） ----
            val secondEvents = ConcurrentLinkedQueue<ChatEvent>()
            var secondOutcome: ChatStreamOutcome? = null
            val secondJob = launch {
                secondOutcome = runCatching {
                    repo.openChatStream(
                        ChatStreamRequest.Attach(conversationId = conv.id, messageId = assistantId),
                        lastEventId = null,
                    ) { secondEvents.add(it) }
                }.getOrNull()
            }
            withTimeoutOrNull(30_000) {
                while (secondEvents.none { it is ChatEvent.MessageDelta }) delay(100)
            } ?: error("[中途接入] 接入流 30s 内未收到补发增量")

            // 接入流以 message.start 开始补发，接入时点已拿到一段已生成内容
            val secondStart = secondEvents.firstOrNull() as? ChatEvent.MessageStart
            assertEquals("接入流应以 message.start 开始", assistantId, secondStart?.messageId)
            fun Queue<ChatEvent>.deltas() = filterIsInstance<ChatEvent.MessageDelta>().map { it.delta }
            val attachTimeDeltaCount = secondEvents.deltas().size
            assertTrue("接入流应补发已生成内容", attachTimeDeltaCount > 0)

            // 等接入流实际跟到新产生的增量再停：生成中接入的应有新内容跟进
            withTimeoutOrNull(30_000) {
                while (secondEvents.deltas().size <= attachTimeDeltaCount) delay(100)
            } ?: error("[中途接入] 接入流 30s 内未收到补发之后的后续增量")

            // ---- 停止生成：两条连接都以 message.done 收尾 ----
            repo.stopGeneration(conv.id).getOrThrow()
            withTimeoutOrNull(60_000) { firstJob.join() } ?: error("[中途接入] 首条连接 60s 未结束")
            withTimeoutOrNull(60_000) { secondJob.join() } ?: error("[中途接入] 接入流 60s 未结束")

            val firstDeltas = firstEvents.deltas()
            val secondDeltas = secondEvents.deltas()
            val firstDone = firstEvents.lastOrNull { it is ChatEvent.MessageDone } as? ChatEvent.MessageDone
                ?: error("首条连接应以 message.done 结束")
            val secondDone = secondEvents.lastOrNull { it is ChatEvent.MessageDone } as? ChatEvent.MessageDone
                ?: error("接入流应以 message.done 结束")
            assertEquals("两条连接应得到同一结束原因", firstDone.finishReason, secondDone.finishReason)
            assertTrue("接入流应读到终止事件", secondOutcome?.reachedEnd == true)

            // 接入后持续收到后续增量直到结束（上面已等到过增长，结束时必然更多）
            assertTrue(
                "接入后应持续收到后续增量：attach 时 ${attachTimeDeltaCount} 条，结束时 ${secondDeltas.size} 条",
                secondDeltas.size > attachTimeDeltaCount,
            )

            // 全量一致：服务端补发丢增量的缺陷已修复（提交 6878cef），接入流
            // 重放的增量序列必须与首条连接收到的完全相同（逐条一致，不仅是拼接文本）
            assertEquals(
                "两条连接收到的增量序列应完全一致",
                firstDeltas,
                secondDeltas,
            )
        } finally {
            conversationIdsToClean.toList().forEach { runCatching { stack.repo.deleteConversation(it) } }
            stack.scope.coroutineContext.cancelChildren()
            stack.scope.cancel()
        }
        Unit
    }

    private companion object {
        // 数数类提示词：正文增量立刻开始且持续生成，保证中途接入时生成仍在进行
        const val STOP_PROMPT = "请从 1 数到 300，用顿号分隔，不要添加任何解释，不要提前结束。"
    }
}
