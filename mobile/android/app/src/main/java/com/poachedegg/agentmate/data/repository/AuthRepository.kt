package com.poachedegg.agentmate.data.repository

import android.os.Build
import com.poachedegg.agentmate.data.local.EncryptedTokenStore
import com.poachedegg.agentmate.data.network.MustChangePasswordSignal
import com.poachedegg.agentmate.data.network.RefreshOutcome
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.network.TokenRefresher
import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.data.network.refreshOutcomeOf
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.AuthApi
import com.poachedegg.agentmate.data.remote.UserApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.unwrapUnit
import com.poachedegg.agentmate.data.remote.dto.DeviceDto
import com.poachedegg.agentmate.data.remote.dto.LoginRequest
import com.poachedegg.agentmate.data.remote.dto.LogoutRequest
import com.poachedegg.agentmate.data.remote.dto.RefreshTokenRequest
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.model.Device
import com.poachedegg.agentmate.model.User
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import javax.inject.Inject
import javax.inject.Named
import javax.inject.Singleton

/** 启动恢复的三种结果：决定回登录页、留在重连态还是正常进入 */
sealed interface SessionRestore {
    /** 令牌有效，正常进入 */
    data object Restored : SessionRestore

    /** 刷新接口明确 401（无效/过期/吊销/重放检测）：已清令牌，应回登录页 */
    data object Invalid : SessionRestore

    /**
     * 网络故障（IOException/超时/5xx/429）：令牌保留、不清加密存储，
     * 界面应进入「正在重新连接」并自动/手动重试。
     */
    data class Unreachable(val message: String?) : SessionRestore
}

/**
 * 认证仓库：登录、启动恢复、登出、设备管理（账号由管理员开户，没有自助注册）。
 * 界面层只依赖本接口；令牌保存与 401 续期分别在 TokenStore 与 TokenAuthenticator。
 * 网络约束：登录、刷新走裸客户端（无 Authorization、无刷新重放）；
 * 登出与设备管理携带访问令牌，走带拦截器的基础客户端。
 * 续期统一走 [TokenRefresher] 单飞入口，与 Authenticator 路径互斥。
 */
interface AuthRepository {

    /** 登录；成功后令牌已写入加密存储并返回用户信息 */
    suspend fun login(email: String, password: String): Result<User>

    /**
     * 启动恢复登录态：有刷新令牌就先刷新再取当前用户。
     * 只有刷新/取用户明确返回 401 才清令牌并判为 [SessionRestore.Invalid]；
     * 网络故障、5xx、429 等一律保留令牌并返回 [SessionRestore.Unreachable]。
     */
    suspend fun restoreSession(): SessionRestore

    /** 登出：调用登出接口（吊销刷新令牌）后清理本地状态；接口失败也照常清理 */
    suspend fun logout()

    /** 设备列表（最近活跃倒序由服务端保证） */
    suspend fun listDevices(): Result<List<Device>>

    /** 把某个设备下线；不能对当前设备调用（应走登出） */
    suspend fun revokeDevice(deviceId: String): Result<Unit>
}

@Singleton
class AuthRepositoryImpl @Inject constructor(
    private val tokenStore: TokenStore,
    @Named("bare") private val authApi: AuthApi,
    /** 登出与设备管理：需要携带访问令牌 */
    @Named("authed") private val authedAuthApi: AuthApi,
    private val userApi: UserApi,
    private val json: Json,
    private val tokenRefresher: TokenRefresher,
    private val syncChannelManager: SyncChannelManager,
    private val mustChangePasswordSignal: MustChangePasswordSignal,
    /** 新会话不复用上一账号的注销信号：登录成功即复位（与 11109 信号同口径） */
    private val accountRevokedSignal: com.poachedegg.agentmate.data.network.AccountRevokedSignal,
    // 离线缓存的归属回填：登录 / 启动恢复拿到当前用户就回填，后续所有缓存
    // 读写不再为归属发起任何网络解析（归属解析绝不联网，见 CacheUserIdProvider）
    private val cacheUserIdProvider: com.poachedegg.agentmate.data.local.cache.CacheUserIdProvider,
) : AuthRepository {

    override suspend fun login(email: String, password: String): Result<User> = runCatching {
        val session = unwrap(json) {
            authApi.login(LoginRequest(email = email, password = password, deviceName = deviceName(), platform = PLATFORM))
        }
        // 新会话的强制改密态与注销信号都以本次登录响应为准：清掉上一会话可能
        // 残留的 11109 / 15201 信号，避免普通账号登录后被误劫持或误登出
        mustChangePasswordSignal.clear()
        accountRevokedSignal.clear()
        tokenStore.save(TokenPair(session.token.accessToken, session.token.refreshToken))
        // 登录响应自带当前用户：回填离线缓存归属（之后的写穿直接命中归属）
        cacheUserIdProvider.announce(session.user.id)
        session.user.toDomain()
    }

    override suspend fun restoreSession(): SessionRestore = withContext(Dispatchers.IO) {
        val stored = tokenStore.read() ?: return@withContext SessionRestore.Invalid
        when (val outcome = performRefresh(stored.refreshToken)) {
            is RefreshOutcome.Success -> {
                // 新令牌已由 TokenRefresher 在其互斥临界区内落盘（本方法不再重复
                // 保存）：等锁的并发路径进来时读到的已是新令牌，不会拿同一枚旧
                // 刷新令牌发第二次刷新触发服务端重放检测
                // 再取当前用户：401 且令牌仍在，多半是续期瞬时失败（如新令牌尚未生效），
                // 保留令牌走重连，不判失效；只有令牌已被清空才判 Invalid
                runCatching { unwrap(json) { userApi.getCurrentUser() } }.fold(
                    onSuccess = { user ->
                        // 冷启动恢复即回填离线缓存归属：主界面随后的缓存写穿直接命中
                        cacheUserIdProvider.announce(user.id)
                        SessionRestore.Restored
                    },
                    onFailure = { e ->
                        val invalid = e is ApiException && e.httpStatus == 401 && tokenStore.read() == null
                        if (invalid) {
                            tokenStore.clear()
                            SessionRestore.Invalid
                        } else {
                            SessionRestore.Unreachable(e?.message)
                        }
                    },
                )
            }
            // 刷新令牌被服务端明确拒绝：清令牌回登录页
            RefreshOutcome.Invalid -> {
                tokenStore.clear()
                SessionRestore.Invalid
            }
            // 网络类失败：令牌保留，界面进入重连态
            RefreshOutcome.Transient -> SessionRestore.Unreachable(null)
        }
    }

    /**
     * 续期统一走单飞入口：恢复会话与 Authenticator 两条路径互斥。
     * HTTP 200 但业务码非 0 归为瞬时失败（服务端明确 401 才是失效）。
     */
    private suspend fun performRefresh(refreshToken: String): RefreshOutcome =
        tokenRefresher.refresh(refreshToken) { token ->
            runCatching {
                val envelope = authApi.refresh(RefreshTokenRequest(token))
                if (envelope.code == 0 && envelope.data != null) {
                    RefreshOutcome.Success(TokenPair(envelope.data.accessToken, envelope.data.refreshToken))
                } else {
                    RefreshOutcome.Transient
                }
            }.getOrElse(::refreshOutcomeOf)
        }

    override suspend fun logout() {
        // 登出接口尽力而为：吊销失败（如网络不可用）不影响本地清理；
        // 接口需要访问令牌，走带拦截器的 authed 客户端
        runCatching {
            unwrapUnit(json) { authedAuthApi.logout(LogoutRequest(allDevices = false)) }
        }
        // 先关同步通道再清令牌，避免连接拿着已失效令牌重连
        syncChannelManager.stop()
        tokenStore.clear()
    }

    override suspend fun listDevices(): Result<List<Device>> = runCatching {
        // 设备列表需要访问令牌（裸客户端会 401）
        val page = unwrap(json) { authedAuthApi.listDevices(page = FIRST_PAGE, pageSize = PAGE_SIZE_MAX) }
        page.list.map { it.toDomain() }
    }

    override suspend fun revokeDevice(deviceId: String): Result<Unit> = runCatching {
        unwrapUnit(json) { authedAuthApi.revokeDevice(deviceId) }
    }

    /** 设备名按契约：「Android · 设备型号」，平台固定 android */
    private fun deviceName(): String = "Android · ${Build.MODEL ?: FALLBACK_DEVICE_NAME}"

    private fun DeviceDto.toDomain() = Device(
        id = id,
        deviceName = deviceName,
        platform = platform,
        isCurrent = isCurrent,
        lastActiveAt = lastActiveAt,
        expiresAt = expiresAt,
        createdAt = createdAt,
    )

    private fun com.poachedegg.agentmate.data.remote.dto.UserDto.toDomain() =
        com.poachedegg.agentmate.model.User(
            id = id,
            email = email,
            nickname = nickname,
            avatarFileId = avatarFileId,
            role = role,
            mustChangePassword = mustChangePassword,
        )

    private companion object {
        const val PLATFORM = "android"
        const val FIRST_PAGE = 1
        const val PAGE_SIZE_MAX = 100
        const val FALLBACK_DEVICE_NAME = "Android"
    }
}
