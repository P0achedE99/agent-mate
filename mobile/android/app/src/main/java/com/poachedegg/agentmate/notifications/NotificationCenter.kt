package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.data.remote.dto.AppNotification
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 通知中心枢纽：未读角标的单一事实来源 + 实时到达的通知流（应用内横幅 / 列表实时更新）。
 * 同步通道的 notification.received（经 AppViewModel）、通知中心页与后台补拉 Worker
 * 都汇到这里；界面只读它。
 */
@Singleton
class NotificationCenter @Inject constructor(
    private val systemNotifier: SystemNotifier,
    private val foregroundTracker: ForegroundTracker,
) {
    private val _unreadCount = MutableStateFlow(0)
    val unreadCount: StateFlow<Int> = _unreadCount.asStateFlow()

    private val _liveNotifications = MutableSharedFlow<AppNotification>(
        extraBufferCapacity = 16,
        onBufferOverflow = BufferOverflow.DROP_OLDEST,
    )
    val liveNotifications: SharedFlow<AppNotification> = _liveNotifications.asSharedFlow()

    /**
     * 同步通道实时到达一条通知：先更新角标与实时流，再按前台 / 后台分支决定
     * 横幅还是系统通知（分支判定是纯函数 decideNotificationDisplay）。
     */
    fun onReceived(notification: AppNotification) {
        if (!notification.isRead) addUnread(1)
        _liveNotifications.tryEmit(notification)
        val decision = decideNotificationDisplay(foregroundTracker.isForeground)
        if (decision.showSystemNotification) {
            systemNotifier.show(systemRequestOf(notification))
        }
    }

    /** 服务端口径的全量未读数（通知中心 / 后台补拉拉到列表后回填） */
    fun setUnreadCount(count: Int) {
        _unreadCount.value = count.coerceAtLeast(0)
    }

    /** 本地把 n 条通知置为已读后的角标递减（服务端口径随后由 setUnreadCount 校正） */
    fun addUnread(delta: Int) {
        _unreadCount.value = (_unreadCount.value + delta).coerceAtLeast(0)
    }

    /** 登出后清零（角标是登录态内的口径） */
    fun reset() {
        _unreadCount.value = 0
    }
}
