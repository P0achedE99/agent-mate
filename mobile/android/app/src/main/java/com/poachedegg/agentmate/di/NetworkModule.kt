package com.poachedegg.agentmate.di

import com.poachedegg.agentmate.BuildConfig
import com.poachedegg.agentmate.data.network.AccountRevokedInterceptor
import com.poachedegg.agentmate.data.network.AuthInterceptor
import com.poachedegg.agentmate.data.network.BareTokenRefresh
import com.poachedegg.agentmate.data.network.MustChangePasswordInterceptor
import com.poachedegg.agentmate.data.network.RefreshTokenCall
import com.poachedegg.agentmate.data.network.TokenAuthenticator
import com.poachedegg.agentmate.data.network.TokenRefresher
import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.data.remote.AccountApi
import com.poachedegg.agentmate.data.remote.AgentApi
import com.poachedegg.agentmate.data.remote.AutomationApi
import com.poachedegg.agentmate.data.remote.AuthApi
import com.poachedegg.agentmate.data.remote.ChatApi
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.FinanceApi
import com.poachedegg.agentmate.data.remote.KnowledgeBaseApi
import com.poachedegg.agentmate.data.remote.MemoryApi
import com.poachedegg.agentmate.data.remote.McpServerApi
import com.poachedegg.agentmate.data.remote.SkillApi
import com.poachedegg.agentmate.data.remote.ToolApi
import com.poachedegg.agentmate.data.remote.TodoApi
import com.poachedegg.agentmate.data.remote.ProviderApi
import com.poachedegg.agentmate.data.remote.UsageApi
import com.poachedegg.agentmate.data.remote.SseClient
import com.poachedegg.agentmate.data.remote.UserApi
import com.poachedegg.agentmate.data.sync.SessionGate
import com.poachedegg.agentmate.data.sync.SyncScope
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.logging.HttpLoggingInterceptor
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory
import java.util.concurrent.TimeUnit
import javax.inject.Named
import javax.inject.Singleton

/**
 * 网络层装配。
 * bare 客户端没有任何拦截器，只用于登录与刷新本身，避免刷新请求再次触发
 * 刷新形成循环；登出与设备管理需要携带访问令牌，走 authed 客户端；
 * base 客户端带令牌拦截器与 401 刷新重放，供业务接口使用。
 */
@Module
@InstallIn(SingletonComponent::class)
object NetworkModule {

    @Provides
    @Singleton
    fun provideJson(): Json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    /** 裸客户端：登录、刷新令牌专用（不带 Authorization，也不带刷新重放） */
    @Provides
    @Singleton
    @Named("bare")
    fun provideBareClient(): OkHttpClient =
        OkHttpClient.Builder()
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(30, TimeUnit.SECONDS)
            .build()

    /** 续期单飞：恢复会话与 Authenticator 两条路径的刷新都收敛到这里 */
    @Provides
    @Singleton
    fun provideTokenRefresher(tokenStore: TokenStore): TokenRefresher = TokenRefresher(tokenStore)

    /** 401 刷新器：复用裸客户端按契约刷新（auth/token/refresh），刷新失败返回失效 */
    @Provides
    @Singleton
    fun provideTokenAuthenticator(
        tokenStore: TokenStore,
        refresher: TokenRefresher,
        bareRefresh: BareTokenRefresh,
    ): TokenAuthenticator = TokenAuthenticator(
        tokenStore = tokenStore,
        refresher = refresher,
        refresh = { refreshToken -> bareRefresh.refresh(refreshToken) },
    )

    /** 业务客户端：自动带访问令牌，401 时续期重放；403/11109 哨兵统一捕捉强制改密态，403/15201 哨兵捕捉账号注销 */
    @Provides
    @Singleton
    fun provideBaseClient(
        authInterceptor: AuthInterceptor,
        tokenAuthenticator: TokenAuthenticator,
        mustChangePasswordInterceptor: MustChangePasswordInterceptor,
        accountRevokedInterceptor: AccountRevokedInterceptor,
        // Lazy 打破构造环（OfflineMode ← UserRepository ← Retrofit ← 本客户端）：
        // 任意一次拿到 HTTP 响应（含 401/403）都证明服务器可达，解除冷启动恢复态
        offlineMode: dagger.Lazy<com.poachedegg.agentmate.data.network.OfflineMode>,
    ): OkHttpClient =
        OkHttpClient.Builder()
            .addInterceptor(authInterceptor)
            .addInterceptor(mustChangePasswordInterceptor)
            .addInterceptor(accountRevokedInterceptor)
            .addInterceptor { chain ->
                val response = chain.proceed(chain.request())
                runCatching { offlineMode.get().exitRecovery() }
                response
            }
            .authenticator(tokenAuthenticator)
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(60, TimeUnit.SECONDS)
            .apply {
                // debug 打印请求日志，release 关闭。BASIC 级别只打请求行不打头，
                // 但 redactHeader 兜住将来有人把级别调成 HEADERS/BODY 的情况：
                // 访问令牌绝不进日志
                if (BuildConfig.DEBUG) {
                    val logging = HttpLoggingInterceptor()
                    logging.setLevel(HttpLoggingInterceptor.Level.BASIC)
                    logging.redactHeader("Authorization")
                    addInterceptor(logging)
                }
            }
            .build()

    /** 认证接口：登录、刷新走裸客户端 */
    @Provides
    @Singleton
    @Named("bare")
    fun provideBareAuthApi(@Named("bare") bareClient: OkHttpClient, json: Json): AuthApi =
        retrofit(bareClient, json).create(AuthApi::class.java)

    /** 认证接口：登出与设备管理需要访问令牌，走带拦截器的基础客户端 */
    @Provides
    @Singleton
    @Named("authed")
    fun provideAuthedAuthApi(baseClient: OkHttpClient, json: Json): AuthApi =
        retrofit(baseClient, json).create(AuthApi::class.java)

    /**
     * 待办接口（小组件专用）：裸客户端 + 手工带访问令牌（复用 AuthInterceptor）。
     * 不挂 Authenticator 与哨兵拦截器——小组件的后台刷新必须静默：401 由
     * 小组件刷新器自己决策（续期一次再重试），刷新令牌失效时只把小组件置为
     * 未登录态，绝不清令牌 / 触发登出。
     */
    @Provides
    @Singleton
    @Named("widgetTodo")
    fun provideWidgetTodoApi(
        @Named("bare") bareClient: OkHttpClient,
        authInterceptor: AuthInterceptor,
        json: Json,
    ): TodoApi {
        val client = bareClient.newBuilder().addInterceptor(authInterceptor).build()
        return retrofit(client, json).create(TodoApi::class.java)
    }

    /** 续期调用抽象的绑定：小组件网关依赖抽象，JVM 单测注入假实现 */
    @Provides
    @Singleton
    fun provideRefreshTokenCall(impl: BareTokenRefresh): RefreshTokenCall = impl

    @Provides
    @Singleton
    fun provideUserApi(baseClient: OkHttpClient, json: Json): UserApi =
        retrofit(baseClient, json).create(UserApi::class.java)

    @Provides
    @Singleton
    fun provideProviderApi(baseClient: OkHttpClient, json: Json): ProviderApi =
        retrofit(baseClient, json).create(ProviderApi::class.java)

    @Provides
    @Singleton
    fun provideAgentApi(baseClient: OkHttpClient, json: Json): AgentApi =
        retrofit(baseClient, json).create(AgentApi::class.java)

    /** 技能包接口（契约 skill 组） */
    @Provides
    @Singleton
    fun provideSkillApi(baseClient: OkHttpClient, json: Json): SkillApi =
        retrofit(baseClient, json).create(SkillApi::class.java)

    /** 账号与数据接口（契约 account 组：导出 / 清空对话 / 注销） */
    @Provides
    @Singleton
    fun provideAccountApi(baseClient: OkHttpClient, json: Json): AccountApi =
        retrofit(baseClient, json).create(AccountApi::class.java)

    @Provides
    @Singleton
    fun provideFileApi(baseClient: OkHttpClient, json: Json): FileApi =
        retrofit(baseClient, json).create(FileApi::class.java)

    @Provides
    @Singleton
    fun provideChatApi(baseClient: OkHttpClient, json: Json): ChatApi =
        retrofit(baseClient, json).create(ChatApi::class.java)

    /** 使用画像与用量汇总接口（契约 usage 组，统计页） */
    @Provides
    @Singleton
    fun provideUsageApi(baseClient: OkHttpClient, json: Json): UsageApi =
        retrofit(baseClient, json).create(UsageApi::class.java)

    @Provides
    @Singleton
    fun provideMemoryApi(baseClient: OkHttpClient, json: Json): MemoryApi =
        retrofit(baseClient, json).create(MemoryApi::class.java)

    @Provides
    @Singleton
    fun provideToolApi(baseClient: OkHttpClient, json: Json): ToolApi =
        retrofit(baseClient, json).create(ToolApi::class.java)

    @Provides
    @Singleton
    fun provideMcpServerApi(baseClient: OkHttpClient, json: Json): McpServerApi =
        retrofit(baseClient, json).create(McpServerApi::class.java)

    @Provides
    @Singleton
    fun provideKnowledgeBaseApi(baseClient: OkHttpClient, json: Json): KnowledgeBaseApi =
        retrofit(baseClient, json).create(KnowledgeBaseApi::class.java)

    @Provides
    @Singleton
    fun provideTodoApi(baseClient: OkHttpClient, json: Json): TodoApi =
        retrofit(baseClient, json).create(TodoApi::class.java)

    @Provides
    @Singleton
    fun provideFinanceApi(baseClient: OkHttpClient, json: Json): FinanceApi =
        retrofit(baseClient, json).create(FinanceApi::class.java)

    @Provides
    @Singleton
    fun provideAutomationApi(baseClient: OkHttpClient, json: Json): AutomationApi =
        retrofit(baseClient, json).create(AutomationApi::class.java)

    /** 自主任务接口（契约 agent-task 组） */
    @Provides
    @Singleton
    fun provideAgentTaskApi(baseClient: OkHttpClient, json: Json): com.poachedegg.agentmate.data.remote.AgentTaskApi =
        retrofit(baseClient, json).create(com.poachedegg.agentmate.data.remote.AgentTaskApi::class.java)

    /** 站内通知接口（契约 notifications 组，N7） */
    @Provides
    @Singleton
    fun provideNotificationApi(baseClient: OkHttpClient, json: Json): com.poachedegg.agentmate.data.remote.NotificationApi =
        retrofit(baseClient, json).create(com.poachedegg.agentmate.data.remote.NotificationApi::class.java)

    /**
     * SSE 客户端：流式接口（对话、同步通道）复用业务客户端的令牌与 401 处理，
     * 读超时放宽到 90s——心跳间隔 25s，读超时能在连接僵死时及时报错。
     */
    @Provides
    @Singleton
    fun provideSseClient(baseClient: OkHttpClient): SseClient =
        SseClient(baseClient.newBuilder().readTimeout(90, TimeUnit.SECONDS).build())

    /**
     * 生成头像接口（契约 agents/{id}/avatar/generate）：服务端同步等待约 50 秒，
     * 读超时照 SSE 的先例放宽到 90s，不让业务客户端的 60s 在服务端正常等待时
     * 把请求掐断。
     */
    @Provides
    @Singleton
    fun provideAgentAvatarApi(baseClient: OkHttpClient, json: Json): com.poachedegg.agentmate.data.remote.AgentAvatarApi =
        retrofit(baseClient.newBuilder().readTimeout(90, TimeUnit.SECONDS).build(), json)
            .create(com.poachedegg.agentmate.data.remote.AgentAvatarApi::class.java)

    /** 接口根地址：仓库与 SSE 客户端手工组请求时用 */
    @Provides
    @Singleton
    fun provideBaseUrl(): String = BuildConfig.API_BASE_URL

    /** 同步通道专用作用域：独立于界面生命周期，随 stop() 取消 */
    @Provides
    @Singleton
    @SyncScope
    fun provideSyncScope(): CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    /** 会话恢复门闩：同步通道等启动恢复完成后再连接 */
    @Provides
    @Singleton
    fun provideSessionGate(): SessionGate = SessionGate()

    private fun retrofit(client: OkHttpClient, json: Json): Retrofit =
        Retrofit.Builder()
            .baseUrl(BuildConfig.API_BASE_URL)
            .client(client)
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()
}
