package com.poachedegg.agentmate.ui.navigation

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.network.MustChangePasswordSignal
import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.data.repository.AppearanceRepository
import com.poachedegg.agentmate.data.repository.AuthRepository
import com.poachedegg.agentmate.data.repository.SessionRestore
import com.poachedegg.agentmate.data.sync.SessionGate
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.model.SyncEvent
import com.poachedegg.agentmate.notifications.BackgroundSyncController
import com.poachedegg.agentmate.notifications.NotificationCenter
import com.poachedegg.agentmate.ui.theme.ColorMode
import com.poachedegg.agentmate.ui.theme.UiSize
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 应用级状态：决定启动页之后去登录还是主界面，以及主题偏好 */
data class AppUiState(
    val isLoading: Boolean = true,
    val isLoggedIn: Boolean = false,
    /** 配色方式；默认跟随壁纸，读取偏好后更新 */
    val colorMode: ColorMode = ColorMode.WALLPAPER,
    /** 自定义主/副色（ARGB），仅 CUSTOM 模式使用 */
    val customPrimary: Int? = null,
    val customSecondary: Int? = null,
    /** 界面大小档位 */
    val uiSize: UiSize = UiSize.MEDIUM,
    /**
     * 刷新接口暂不可达（网络故障/5xx/429）：令牌保留、不清加密存储，
     * 自动按指数退避重连；为 true 时启动页显示重连态并提供手动重试。
     */
    val reconnecting: Boolean = false,
    /**
     * 待改密码账号被 403/11109 拦住（登录首用或管理员重置密码后）：
     * 界面据此跳到强制改密页，改密成功后信号复位。
     */
    val mustChangePassword: Boolean = false,
)

/** 启动恢复阶段机 */
sealed interface RestorePhase {
    /** 首次恢复中 */
    data object Loading : RestorePhase

    /** 刷新接口暂不可达：保留令牌，退避重试 */
    data object Reconnecting : RestorePhase

    /** 恢复完成（无论成功失败） */
    data object Done : RestorePhase
}

/**
 * 应用级 ViewModel。
 *
 * 登录态的单一事实来源是令牌存储：登录写入/刷新轮换 → 令牌非空 → 已登录；
 * 运行期续期明确 401 或登出 → 令牌清空 → 回登录页。启动恢复只负责把
 * 「无令牌但有刷新机会」的情况收敛成 已登录 / 失效 / 重连中 三种结果；
 * 重连态保留令牌并按指数退避自动重试（2s 起、上限 30s），也可手动重试。
 * 同步通道收到 `device.revoked` 时清除本地令牌并回到登录页；
 * 收到 `notification.received` 时经 NotificationCenter 更新角标并发横幅 / 系统通知。
 */
@HiltViewModel
class AppViewModel @Inject constructor(
    private val authRepository: AuthRepository,
    appearanceRepository: AppearanceRepository,
    private val tokenStore: TokenStore,
    syncEventSource: SyncEventSource,
    private val sessionGate: SessionGate,
    mustChangePasswordSignal: MustChangePasswordSignal,
    /** 任意接口返回 403/15201（账号已注销）：清本地登录态回登录页，不再重试 */
    private val accountRevokedSignal: com.poachedegg.agentmate.data.network.AccountRevokedSignal,
    private val accountLocalCleanup: com.poachedegg.agentmate.data.repository.AccountLocalCleanup,
    // 离线模式的单一事实来源：冷启动恢复因网络失败时据此进入离线主界面（P1）
    private val offlineMode: com.poachedegg.agentmate.data.network.OfflineMode,
    // 设备被远端下线同样要清离线缓存库（换账号场景，不把对话留给下一个账号）
    private val conversationCacheStore: com.poachedegg.agentmate.data.local.cache.ConversationCacheStore,
    // 缓存的账号资料同库同时机清空，不把上一个账号的昵称头像留给下一个
    // （手工构造默认空实现，既有单测不感知）
    private val profileCacheStore: com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore =
        com.poachedegg.agentmate.data.local.cache.NoopAccountProfileCacheStore,
    // 本地保存的媒体（对话图片/视频）同样不跨账号：设备被下线时一并清空
    // （手工构造默认空实现，既有单测不感知）
    private val mediaRepository: com.poachedegg.agentmate.data.media.MediaRepository =
        com.poachedegg.agentmate.data.media.NoopMediaRepository,
    val notificationCenter: NotificationCenter,
    private val backgroundSyncController: BackgroundSyncController,
    /** 主动消息（T1）：别的页面弹横幅，reminder 来源发系统通知 */
    private val appendedMessageNotifier: com.poachedegg.agentmate.notifications.AppendedMessages,
) : ViewModel() {

    /** 当前设备被远端下线：登录态作废，界面据此回到登录页 */
    private val sessionInvalid = MutableStateFlow(false)

    /** 主动消息横幅（T1）：别的页面收到 reminder / 自动化结果等时从顶部弹出 */
    val appendedBanners: kotlinx.coroutines.flow.SharedFlow<com.poachedegg.agentmate.data.remote.dto.AppNotification>
        get() = appendedMessageNotifier.banners

    private val restorePhase = MutableStateFlow<RestorePhase>(RestorePhase.Loading)

    /** 首次恢复完成（任何结果）后置 true，isLoading 随之结束 */
    private val initialRestoreDone = MutableStateFlow(false)

    private var autoRetryJob: Job? = null

    init {
        viewModelScope.launch {
            try {
                attemptRestore(manual = true)
            } finally {
                // 无论结果如何都开门：同步通道此后才允许连接（避免与恢复续期并发）
                sessionGate.open()
            }
        }
        viewModelScope.launch {
            syncEventSource.events.collect { event ->
                when (event) {
                    is SyncEvent.DeviceRevoked -> {
                        // 先清令牌再置位：避免同步通道拿着失效令牌继续重连
                        tokenStore.clear()
                        // 设备被远端下线等同登出：离线缓存库一并清空（换账号场景），
                        // 缓存的账号资料一并清空；本地媒体（对话图片/视频）一并清空
                        conversationCacheStore.clearAll()
                        profileCacheStore.clear()
                        mediaRepository.clearAll()
                        offlineMode.exitRecovery()
                        sessionInvalid.value = true
                        // 登录态没了：角标清零，后台补拉一并取消
                        notificationCenter.reset()
                        backgroundSyncController.cancel()
                    }
                    is SyncEvent.NotificationReceived -> notificationCenter.onReceived(event.notification)
                    // 系统追加的主动消息：正在看的会话由对话页自己追加进消息流，
                    // 这里只在别的页面时弹横幅 / 发系统通知（分支判定在 notifier 内）
                    is SyncEvent.MessageAppended ->
                        appendedMessageNotifier.onAppended(event.conversationId, event.message)
                    else -> Unit
                }
            }
        }
        // 403/15201（账号已注销）：与设备吊销同一套本地清理（同步通道、令牌、
        // 后台任务、进程内暂存），随后回登录页。注销是终态，不做任何重试
        viewModelScope.launch {
            accountRevokedSignal.triggered.collect { triggered ->
                if (triggered) {
                    accountLocalCleanup.clearAll()
                    sessionInvalid.value = true
                    notificationCenter.reset()
                }
            }
        }
    }

    /** 手动重试：立即重做启动恢复，成功或明确失效后停止退避循环 */
    fun retryRestore() {
        autoRetryJob?.cancel()
        viewModelScope.launch { attemptRestore(manual = true) }
    }

    private suspend fun attemptRestore(manual: Boolean) {
        if (restorePhase.value is RestorePhase.Done && tokenStore.read() != null) return
        when (authRepository.restoreSession()) {
            is SessionRestore.Restored -> {
                offlineMode.exitRecovery()
                restorePhase.value = RestorePhase.Done
            }
            is SessionRestore.Invalid -> {
                offlineMode.exitRecovery()
                restorePhase.value = RestorePhase.Done
            }
            is SessionRestore.Unreachable -> {
                // 冷启动离线（P1）：本地有令牌、失败是网络类、且缓存里有该用户的
                // 会话 → 直接进离线模式的主界面（缓存只读 + 离线提示），不卡启动页、
                // 不弹登录、不清令牌；业务类失败仍走原重连/登录逻辑
                val offlineUsable = tokenStore.read() != null && offlineMode.enterRecoveryIfCacheUsable()
                if (offlineUsable) {
                    restorePhase.value = RestorePhase.Done
                } else {
                    restorePhase.value = RestorePhase.Reconnecting
                    if (manual) scheduleAutoRetry()
                }
            }
        }
        if (restorePhase.value != RestorePhase.Reconnecting) {
            initialRestoreDone.value = true
        }
    }

    /** 指数退避自动重试：2s 起、上限 30s，恢复成功或明确失效即停 */
    private fun scheduleAutoRetry() {
        if (autoRetryJob?.isActive == true) return
        autoRetryJob = viewModelScope.launch {
            var backoffMs = AUTO_RETRY_BASE_MS
            while (restorePhase.value is RestorePhase.Reconnecting) {
                delay(backoffMs)
                if (restorePhase.value !is RestorePhase.Reconnecting) break
                attemptRestore(manual = false)
                backoffMs = (backoffMs * 2).coerceAtMost(AUTO_RETRY_MAX_MS)
            }
        }
    }

    val uiState: StateFlow<AppUiState> =
        combine(
            combine(
                tokenStore.state,
                restorePhase,
                initialRestoreDone,
                sessionInvalid,
            ) { tokens, phase, restoreDone, invalid ->
                // 令牌清空且不在恢复中 = 登录态失效（运行期 401 / 登出 / 设备吊销）
                val isLoggedIn = tokens != null && !invalid
                AppUiState(
                    isLoggedIn = isLoggedIn,
                    isLoading = !restoreDone || phase is RestorePhase.Reconnecting,
                    reconnecting = phase is RestorePhase.Reconnecting,
                )
            },
            appearanceRepository.personalization,
            mustChangePasswordSignal.triggered,
        ) { state, personalization, mustChangePassword ->
            state.copy(
                colorMode = personalization.colorMode,
                customPrimary = personalization.customPrimary,
                customSecondary = personalization.customSecondary,
                uiSize = personalization.uiSize,
                mustChangePassword = mustChangePassword,
            )
        }.stateIn(
            scope = viewModelScope,
            started = SharingStarted.Eagerly,
            initialValue = AppUiState(),
        )

    private companion object {
        const val AUTO_RETRY_BASE_MS = 2_000L
        const val AUTO_RETRY_MAX_MS = 30_000L
    }
}
