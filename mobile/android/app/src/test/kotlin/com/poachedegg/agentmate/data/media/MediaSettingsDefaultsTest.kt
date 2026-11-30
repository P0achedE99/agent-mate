package com.poachedegg.agentmate.data.media

import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.emptyPreferences
import androidx.datastore.preferences.core.longPreferencesKey
import androidx.datastore.preferences.core.preferencesOf
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 媒体偏好（DataStore）的默认口径：默认「任何网络都自动保存视频、不设上限」；
 * 显式值覆盖默认；只写过一个键时另一个键仍取默认。Preferences → 快照的
 * 纯映射固化在这里（真实 DataStore 的落盘在 JVM 单测里不做——Windows 上
 * .tmp 原子改名不稳定，且写入路径只是 dataStore.edit 的薄封装）。
 */
class MediaSettingsDefaultsTest {

    @Test
    fun `默认值为任何网络与不限上限`() {
        val prefs = mediaPrefsOf(emptyPreferences())
        assertEquals(false, prefs.videoUnmeteredOnly)
        assertEquals(0L, prefs.mediaCapBytes)
    }

    @Test
    fun `显式值覆盖默认值`() {
        val prefs = mediaPrefsOf(
            preferencesOf(
                booleanPreferencesKey("video_unmetered_only") to true,
                longPreferencesKey("media_cap_bytes") to 500L,
            ),
        )
        assertEquals(true, prefs.videoUnmeteredOnly)
        assertEquals(500L, prefs.mediaCapBytes)
    }

    @Test
    fun `只写过一个键时另一个键取默认`() {
        val prefs = mediaPrefsOf(
            preferencesOf(booleanPreferencesKey("video_unmetered_only") to true),
        )
        assertEquals(true, prefs.videoUnmeteredOnly)
        assertEquals(0L, prefs.mediaCapBytes)
    }
}
