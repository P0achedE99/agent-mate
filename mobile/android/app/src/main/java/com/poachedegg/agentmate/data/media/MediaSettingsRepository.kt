package com.poachedegg.agentmate.data.media

import android.content.Context
import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.longPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import dagger.Binds
import dagger.Module
import dagger.hilt.InstallIn
import dagger.hilt.android.qualifiers.ApplicationContext
import dagger.hilt.components.SingletonComponent
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.map
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 媒体自动保存的偏好：视频是否只在不计费网络（Wi-Fi）下保存、本地媒体总量
 * 的上限（字节，0 = 不设上限）。设置页「图片与视频」与长按「保存到相册」
 * 的开关 / 上限读写都从这里走；仓库与下载 Worker 也从这里取值做决策。
 */
interface MediaSettingsRepository {

    /** 视频只在 Wi-Fi 下自动保存；默认 false（任何网络都保存）。图片不受它影响 */
    val videoUnmeteredOnly: Flow<Boolean>

    /** 本地媒体总量上限（字节）；默认 0 = 不设上限 */
    val mediaCapBytes: Flow<Long>

    suspend fun setVideoUnmeteredOnly(enabled: Boolean)

    /** [capBytes] <= 0 表示取消上限（回到默认不限） */
    suspend fun setMediaCapBytes(capBytes: Long)
}

/** 偏好快照（纯数据，测试直接构造） */
data class MediaPrefs(
    val videoUnmeteredOnly: Boolean = false,
    val mediaCapBytes: Long = 0L,
)

/** Preferences → 偏好快照的纯映射（默认口径在这里固化，JVM 单测覆盖） */
fun mediaPrefsOf(prefs: Preferences): MediaPrefs = MediaPrefs(
    videoUnmeteredOnly = prefs[MediaPrefKeys.videoUnmeteredOnly] ?: false,
    mediaCapBytes = prefs[MediaPrefKeys.mediaCapBytes] ?: 0L,
)

private object MediaPrefKeys {
    val videoUnmeteredOnly = booleanPreferencesKey("video_unmetered_only")
    val mediaCapBytes = longPreferencesKey("media_cap_bytes")
}

/** 进程级 DataStore 单例（独立文件，与语音偏好同一先例，避免同文件键冲突） */
private val Context.mediaDataStore by preferencesDataStore(name = "agentmate_media_prefs")

@Singleton
class MediaSettingsRepositoryImpl internal constructor(
    private val dataStore: DataStore<Preferences>,
) : MediaSettingsRepository {

    @Inject
    constructor(@ApplicationContext context: Context) : this(context.mediaDataStore)

    override val videoUnmeteredOnly: Flow<Boolean> =
        dataStore.data.map { mediaPrefsOf(it).videoUnmeteredOnly }

    override val mediaCapBytes: Flow<Long> =
        dataStore.data.map { mediaPrefsOf(it).mediaCapBytes }

    override suspend fun setVideoUnmeteredOnly(enabled: Boolean) {
        dataStore.edit { it[MediaPrefKeys.videoUnmeteredOnly] = enabled }
    }

    override suspend fun setMediaCapBytes(capBytes: Long) {
        dataStore.edit { prefs ->
            if (capBytes <= 0L) {
                prefs.remove(MediaPrefKeys.mediaCapBytes)
            } else {
                prefs[MediaPrefKeys.mediaCapBytes] = capBytes
            }
        }
    }
}

/** Hilt 装配：随本文件自带注册（与 VoiceDataModule 同一先例，不动既有装配文件） */
@Module
@InstallIn(SingletonComponent::class)
abstract class MediaSettingsModule {

    @Binds
    abstract fun bindMediaSettingsRepository(impl: MediaSettingsRepositoryImpl): MediaSettingsRepository
}
