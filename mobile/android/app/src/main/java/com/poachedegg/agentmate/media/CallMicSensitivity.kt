package com.poachedegg.agentmate.media

import android.content.Context
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.stringPreferencesKey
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
 * 麦克风灵敏度三档。阈值口径是「块峰值」：录音管线每块回传的最大归一化振幅
 * （0–1）。档位值就是聆听判定用的静音阈值——高档阈值低（安静环境更灵敏），
 * 低档阈值高（嘈杂环境更迟钝）。默认中档。
 */
enum class MicSensitivity(val peakThreshold: Float) {
    HIGH(0.012f),
    MEDIUM(0.03f),
    LOW(0.08f),
}

/** 通话偏好仓库：目前只有麦克风灵敏度档位 */
interface CallSettingsRepository {
    val micSensitivity: Flow<MicSensitivity>

    suspend fun setMicSensitivity(value: MicSensitivity)
}

/** 进程级 DataStore 单例（独立文件，不与 data/local 及语音偏好仓库共用文件） */
private val Context.callDataStore by preferencesDataStore(name = "agentmate_call_prefs")

@Singleton
class CallSettingsRepositoryImpl @Inject constructor(
    @ApplicationContext private val context: Context,
) : CallSettingsRepository {

    private object Keys {
        val micSensitivity = stringPreferencesKey("call_mic_sensitivity")
    }

    override val micSensitivity: Flow<MicSensitivity> =
        context.callDataStore.data.map { prefs ->
            MicSensitivity.entries.firstOrNull { it.name == prefs[Keys.micSensitivity] }
                ?: MicSensitivity.MEDIUM
        }

    override suspend fun setMicSensitivity(value: MicSensitivity) {
        context.callDataStore.edit { it[Keys.micSensitivity] = value.name }
    }
}

/** Hilt 绑定：随本文件自带注册（与 VoiceDataModule 同一先例） */
@Module
@InstallIn(SingletonComponent::class)
abstract class CallSettingsModule {

    @Binds
    abstract fun bindCallSettingsRepository(impl: CallSettingsRepositoryImpl): CallSettingsRepository
}
