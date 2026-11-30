package com.poachedegg.agentmate.data.network

import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.repository.UserRepository
import com.poachedegg.agentmate.data.sync.SyncScope
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.launchIn
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.onEach
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.launch
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 服务器不可达的全局信号：网络层（unwrap / 同步通道）的网络类失败经它通知
 * OfflineMode 重新进入恢复态。静态注册点——数据层没有 DI 上下文，
 * 与 FallbackText 同一模式；由 ConversationOfflineMode 在构造时注册。
 */
object ServerReachabilitySignal {
    @Volatile
    var onUnreachable: (() -> Unit)? = null
}

/**
 * 离线模式的单一事实来源：所有页面的离线表现（提示条、输入禁用、读缓存）
 * 都从这里出发，而不是各自在请求失败处判断——只在失败处判断会漏掉「页面
 * 已存活、根本没发请求」的场景。
 *
 * 生效条件 = 真断网 或 启动恢复因服务器不可达而失败（恢复态）。
 * 解除路径有三条：网络断开 → 恢复；恢复态下任意一次拿到 HTTP 响应（服务器
 * 可达，由 OkHttp 拦截器通知）→ 解除；恢复态且有网时前台每 15 秒的探针请求
 * 成功 → 解除。解除后各页面经 [active] 翻转自动刷新回在线。
 */
interface OfflineMode {

    /** 离线模式是否生效（真断网 或 恢复态） */
    val active: StateFlow<Boolean>

    /**
     * 真断网（网络不可用）。只有它才允许「直接读缓存、不发请求」的快速路径；
     * 恢复态（有网但服务器暂不可达）必须先试网络（短超时），否则永远等不到
     * 解除恢复态的那次成功响应。
     */
    val networkLost: StateFlow<Boolean>

    /**
     * 冷启动恢复因服务器不可达失败时尝试进入离线模式：本地有令牌且缓存里有
     * 该用户的会话才进入（返回是否进入）。业务类失败（401/403）不走这里，
     * 照原逻辑回登录。
     */
    suspend fun enterRecoveryIfCacheUsable(): Boolean

    /** 恢复成功 / 登出 / 设备吊销 / 服务器恢复可达时解除恢复态 */
    fun exitRecovery()

    /**
     * 在线时发生网络类失败（服务器暂不可达）→ 重新进入恢复态：所有页面统一
     * 转「连不上服务器」离线态、探针开始跑，拿到任何响应即解除。这是堵住
     * 「恢复位被 isOnline 翻转清掉后，页面刷新失败就永远卡在离线文案」的口子
     * （unwrap / 同步通道失败路径统一调用）。缓存不可用时为 no-op——无缓存的
     * 页面保持失败重试态，与冷启动门槛一致。
     */
    fun markServerUnreachable()
}

/** 恒在线的固定实现：既有单测的手工构造默认值（离线路径另有专属测试） */
object AlwaysOnlineOfflineMode : OfflineMode {
    private val _active = MutableStateFlow(false)
    override val active: StateFlow<Boolean> = _active
    private val _networkLost = MutableStateFlow(false)
    override val networkLost: StateFlow<Boolean> = _networkLost
    override suspend fun enterRecoveryIfCacheUsable(): Boolean = false
    override fun exitRecovery() = Unit
    override fun markServerUnreachable() = Unit
}

@Singleton
class ConversationOfflineMode @Inject constructor(
    private val networkStatus: NetworkStatus,
    private val cacheStore: ConversationCacheStore,
    // 前台探针用的轻量请求：任意 HTTP 响应都会经拦截器解除恢复态，这里再
    // 显式解除一次作为双保险
    private val userRepository: UserRepository,
    private val foregroundTracker: com.poachedegg.agentmate.notifications.ForegroundTracker,
    @SyncScope private val scope: CoroutineScope,
) : OfflineMode {

    companion object {
        /** 恢复态下的探针间隔（固定间隔，应用在前台才发） */
        const val PROBE_INTERVAL_MS = 15_000L
    }

    /** 启动恢复因服务器不可达失败而暂离线的标记 */
    private val recovery = MutableStateFlow(false)

    override val active: StateFlow<Boolean> =
        combine(networkStatus.isOnline, recovery) { online, recoveryFailed -> !online || recoveryFailed }
            .stateIn(scope, SharingStarted.Eagerly, !networkStatus.isOnline.value)

    override val networkLost: StateFlow<Boolean> =
        networkStatus.isOnline.map { online -> !online }
            .stateIn(scope, SharingStarted.Eagerly, !networkStatus.isOnline.value)

    init {
        // 网络从断开恢复时解除恢复态（恢复态若在断网期间置上，靠这一跳解除）
        networkStatus.isOnline
            .onEach { online -> if (online) recovery.value = false }
            .launchIn(scope)
        // 网络类失败（unwrap / 同步通道）统一进入恢复态：堵住「恢复位被
        // isOnline 翻转清掉后，页面刷新失败就永远停在离线文案」的缺口
        ServerReachabilitySignal.onUnreachable = { markServerUnreachable() }
        // 恢复态且有网时前台定时探针：服务器恢复可达后的兜底自动解除路径，
        // 保证应用在 30 秒内自己回到在线（多数情况拦截器会更早解除）
        scope.launch {
            while (true) {
                kotlinx.coroutines.delay(PROBE_INTERVAL_MS)
                if (recovery.value && networkStatus.isOnline.value && foregroundTracker.isForeground) {
                    // 拿到任何响应（含 401）都说明服务器可达：拦截器会解除恢复态；
                    // 这里成功时再显式解除一次作双保险（探针不依赖拦截器也存在）
                    val reachable = runCatching { userRepository.getCurrentUser().isSuccess }.getOrDefault(false)
                    if (reachable) exitRecovery()
                    if (!recovery.value) break
                }
            }
        }
    }

    override suspend fun enterRecoveryIfCacheUsable(): Boolean {
        val usable = cacheStore.hasCachedContent()
        if (usable) recovery.value = true
        return usable
    }

    override fun exitRecovery() {
        recovery.value = false
    }

    override fun markServerUnreachable() {
        // 缓存可用才进入恢复态（与冷启动门槛一致）。真断网时 active 已由
        // !isOnline 表达，恢复位照常置上无害：断网恢复后若服务器仍不可达，
        // 探针已在跑，页面不会掉出离线文案
        scope.launch {
            if (cacheStore.hasCachedContent()) recovery.value = true
        }
    }
}
