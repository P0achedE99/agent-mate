package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.data.local.PreferencesDataSource
import kotlinx.coroutines.flow.Flow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 通知权限引导的本地状态：POST_NOTIFICATIONS 被明确拒绝过一次后不再反复弹
 * 系统对话框，改为通知中心 / 待办页顶部的可点击引导。
 */
interface NotificationGateStore {
    val permissionDeclined: Flow<Boolean>

    suspend fun markPermissionDeclined()
}

@Singleton
class PreferencesNotificationGateStore @Inject constructor(
    private val preferences: PreferencesDataSource,
) : NotificationGateStore {
    override val permissionDeclined: Flow<Boolean> = preferences.notificationPermissionDeclined

    override suspend fun markPermissionDeclined() {
        preferences.setNotificationPermissionDeclined()
    }
}
