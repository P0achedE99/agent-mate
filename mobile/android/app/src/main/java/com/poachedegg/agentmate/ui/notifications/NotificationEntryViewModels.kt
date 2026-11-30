package com.poachedegg.agentmate.ui.notifications

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.InboxRepository
import com.poachedegg.agentmate.notifications.NotificationCenter
import dagger.hilt.android.lifecycle.HiltViewModel
import javax.inject.Inject
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch


/**
 * 对话页顶栏铃铛的角标：未读数来自 NotificationCenter（实时事件 / 收件箱 /
 * 后台补拉共同维护，统一按收件箱摘要的未读口径），打开对话页时再拉一次
 * 服务端口径校正。
 */
@HiltViewModel
class NotificationBadgeViewModel @Inject constructor(
    private val inboxRepository: InboxRepository,
    private val notificationCenter: NotificationCenter,
) : ViewModel() {

    val unreadCount: StateFlow<Int> = notificationCenter.unreadCount

    private val _fetching = MutableStateFlow(false)
    val fetching: StateFlow<Boolean> = _fetching.asStateFlow()

    /** 打开对话页时校正一次角标（收件箱摘要的 unread = 收件箱内未归档未读） */
    fun refreshBadge() {
        if (_fetching.value) return
        _fetching.value = true
        viewModelScope.launch {
            inboxRepository.summary().fold(
                onSuccess = { summary -> notificationCenter.setUnreadCount(summary.unread) },
                onFailure = { /* 拉不到就维持本地口径，不打扰 */ },
            )
            _fetching.value = false
        }
    }
}

/**
 * 通知权限的入口状态：POST_NOTIFICATIONS 只在「没权限且没被拒过」时弹系统对话框；
 * 被拒绝过就不再反复弹。待办页（首次建带提醒的待办）与通知中心（首次打开）共用。
 */
@HiltViewModel
class NotificationGateViewModel @Inject constructor(
    private val gateStore: com.poachedegg.agentmate.notifications.NotificationGateStore,
) : ViewModel() {

    private val _declined = MutableStateFlow<Boolean?>(null)

    init {
        viewModelScope.launch {
            gateStore.permissionDeclined.collect { _declined.value = it }
        }
    }

    /** 是否应该此刻弹系统权限对话框（没权限且历史没被拒过） */
    fun shouldRequest(granted: Boolean): Boolean =
        com.poachedegg.agentmate.notifications.shouldRequestNotificationPermission(granted, _declined.value == true)

    /** 持久化的拒绝标记（首次值读存储，后续跟状态流） */
    suspend fun isDeclinedNow(): Boolean =
        _declined.value ?: gateStore.permissionDeclined.first()

    /** 权限被拒：记录下来，此后只显示引导 */
    fun markDeclined() {
        viewModelScope.launch { gateStore.markPermissionDeclined() }
    }
}
