package com.poachedegg.agentmate.data.local

import android.content.Context
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.intPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.map
import javax.inject.Inject
import javax.inject.Singleton

/** 进程级 DataStore 单例 */
private val Context.agentmateDataStore by preferencesDataStore(name = "agentmate_prefs")

/**
 * 偏好数据源：个性化（配色方式/自定义主副色/界面大小/聊天背景参数）
 * + 动态取色旧键（仅用于迁移读取）+ 通知权限引导状态。
 * 全部只存本地；聊天背景图本体在 ChatBackgroundStore 管理的应用私有目录。
 */
@Singleton
class PreferencesDataSource @Inject constructor(
    @ApplicationContext private val context: Context,
) {
    private object Keys {
        /** 旧「动态取色」开关：保留键名读旧值做配色方式迁移，新写入走 colorMode */
        val dynamicColor = booleanPreferencesKey("dynamic_color_enabled")
        val colorMode = stringPreferencesKey("personalization_color_mode")
        val customPrimary = intPreferencesKey("personalization_custom_primary")
        val customSecondary = intPreferencesKey("personalization_custom_secondary")
        val uiSize = stringPreferencesKey("personalization_ui_size")
        val chatBackgroundImported = booleanPreferencesKey("chat_background_imported")
        val chatBackgroundBrightness = intPreferencesKey("chat_background_brightness")
        val chatBackgroundBlurDp = intPreferencesKey("chat_background_blur_dp")
        val chatBackgroundDimPercent = intPreferencesKey("chat_background_dim_percent")
        val notificationPermissionDeclined = booleanPreferencesKey("notification_permission_declined")
    }

    /** 旧动态取色开关（迁移读取用）；从未设置过返回 null */
    val legacyDynamicColor: Flow<Boolean?> =
        context.agentmateDataStore.data.map { it[Keys.dynamicColor] }

    /** 配色方式 raw（wallpaper/brand/custom），从未设置返回 null */
    val colorModeRaw: Flow<String?> =
        context.agentmateDataStore.data.map { it[Keys.colorMode] }

    /** 自定义主/副色（ARGB），从未设置返回 null */
    val customPrimary: Flow<Int?> = context.agentmateDataStore.data.map { it[Keys.customPrimary] }
    val customSecondary: Flow<Int?> = context.agentmateDataStore.data.map { it[Keys.customSecondary] }

    suspend fun setCustomColors(primary: Int, secondary: Int) {
        context.agentmateDataStore.edit {
            it[Keys.customPrimary] = primary
            it[Keys.customSecondary] = secondary
        }
    }

    /** 界面大小 raw（small/medium/large），从未设置返回 null */
    val uiSizeRaw: Flow<String?> = context.agentmateDataStore.data.map { it[Keys.uiSize] }

    suspend fun setColorMode(raw: String) {
        context.agentmateDataStore.edit {
            it[Keys.colorMode] = raw
            // 旧开关退役：写入新键的同时清掉旧键，避免下次迁移又把它翻出来
            it.remove(Keys.dynamicColor)
        }
    }

    suspend fun setUiSize(raw: String) {
        context.agentmateDataStore.edit { it[Keys.uiSize] = raw }
    }

    /** 聊天背景是否已导入（图片本体存在应用私有目录），从未设置返回 false */
    val chatBackgroundImported: Flow<Boolean> =
        context.agentmateDataStore.data.map { it[Keys.chatBackgroundImported] ?: false }

    val chatBackgroundBrightness: Flow<Int> =
        context.agentmateDataStore.data.map { it[Keys.chatBackgroundBrightness] ?: 0 }

    val chatBackgroundBlurDp: Flow<Int> =
        context.agentmateDataStore.data.map { it[Keys.chatBackgroundBlurDp] ?: 0 }

    val chatBackgroundDimPercent: Flow<Int> =
        context.agentmateDataStore.data.map { it[Keys.chatBackgroundDimPercent] ?: DEFAULT_DIM_PERCENT }

    suspend fun setChatBackgroundImported() {
        context.agentmateDataStore.edit { it[Keys.chatBackgroundImported] = true }
    }

    suspend fun setChatBackgroundParams(brightness: Int, blurDp: Int, dimPercent: Int) {
        context.agentmateDataStore.edit {
            it[Keys.chatBackgroundBrightness] = brightness
            it[Keys.chatBackgroundBlurDp] = blurDp
            it[Keys.chatBackgroundDimPercent] = dimPercent
        }
    }

    /** 恢复默认：清背景标记与三个参数 */
    suspend fun clearChatBackground() {
        context.agentmateDataStore.edit {
            it.remove(Keys.chatBackgroundImported)
            it[Keys.chatBackgroundBrightness] = 0
            it[Keys.chatBackgroundBlurDp] = 0
            it[Keys.chatBackgroundDimPercent] = DEFAULT_DIM_PERCENT
        }
    }

    /** POST_NOTIFICATIONS 是否被用户明确拒绝过（拒绝后不再反复弹，改为页面引导） */
    val notificationPermissionDeclined: Flow<Boolean> =
        context.agentmateDataStore.data.map { it[Keys.notificationPermissionDeclined] ?: false }

    suspend fun setNotificationPermissionDeclined() {
        context.agentmateDataStore.edit { it[Keys.notificationPermissionDeclined] = true }
    }

    private companion object {
        /** 暗化遮罩默认值：一半左右，任何图上文字都读得清 */
        const val DEFAULT_DIM_PERCENT = 50
    }
}
