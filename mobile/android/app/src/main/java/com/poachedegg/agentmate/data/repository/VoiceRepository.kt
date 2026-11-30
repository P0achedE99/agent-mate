package com.poachedegg.agentmate.data.repository

import android.content.Context
import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.VoiceApi
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.SpeechSynthesisRequestDto
import com.poachedegg.agentmate.data.remote.dto.VoiceOptionDto
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.media.AudioFocusController
import com.poachedegg.agentmate.media.SpeechAudioStream
import com.poachedegg.agentmate.media.SpeechFocusController
import com.poachedegg.agentmate.media.SpeechPlayer
import com.poachedegg.agentmate.media.SpeechSynthesizer
import com.poachedegg.agentmate.media.VoiceRecorder
import com.poachedegg.agentmate.media.AudioRecorder
import com.poachedegg.agentmate.media.RecordingConfig
import dagger.Binds
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.android.qualifiers.ApplicationContext
import dagger.hilt.components.SingletonComponent
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.RequestBody.Companion.toRequestBody
import javax.inject.Inject
import javax.inject.Named
import javax.inject.Singleton

/** 朗读用的音色选项（领域模型：界面只需要 id 与显示名） */
data class VoiceOption(
    val id: String,
    val name: String,
    val description: String? = null,
)

/**
 * 语音仓库（规划书 G3/G4/N6 前半，客户端驱动方案）：识别把 WAV 字节按
 * multipart 上传取回文字；合成请求 PCM 格式并返回流式音频；音色清单。
 */
interface VoiceRepository {

    /** 语音识别：上传一段 16 位 PCM WAV（单段 ≤ 120 秒），返回识别文字 */
    suspend fun transcribe(wav: ByteArray, fileName: String): Result<String>

    /**
     * 语音合成：返回 PCM 音频流，调用方边读边播；读完或中断关闭即取消合成。
     * [voice] 为 null 表示「未指定，跟随渠道默认音色」：请求体不带 voice 字段，
     * 由服务端用渠道配置的默认音色（渠道也未配置时用内置 stella）。
     */
    suspend fun synthesizeSpeech(text: String, voice: String?): Result<SpeechAudioStream>

    /** 音色清单（当前固定两种：stella「星遥」、tide「潮汐」） */
    suspend fun listVoices(): Result<List<VoiceOption>>
}

@Singleton
class VoiceRepositoryImpl @Inject constructor(
    private val voiceApi: VoiceApi,
    private val json: Json,
) : VoiceRepository {

    override suspend fun transcribe(wav: ByteArray, fileName: String): Result<String> =
        withContext(Dispatchers.IO) {
            runCatching {
                // multipart 组装与速记音频段同构：file 部件，服务端按文件头嗅探格式
                unwrap(json) {
                    voiceApi.createTranscription(
                        file = MultipartBody.Part.createFormData(
                            "file",
                            fileName,
                            wav.toRequestBody(WAV_MIME.toMediaType()),
                        ),
                        language = null,
                    )
                }.text
            }
        }

    override suspend fun synthesizeSpeech(text: String, voice: String?): Result<SpeechAudioStream> =
        withContext(Dispatchers.IO) {
            runCatching {
                // 朗读统一请求 PCM：AudioTrack 直接播放，不需要另引 Opus 解码；
                // voice 为 null/空白时规整为 null，explicitNulls=false 下请求体不带 voice 字段
                val response = voiceApi.synthesizeSpeech(
                    SpeechSynthesisRequestDto(
                        text = text,
                        voice = voice?.takeIf { it.isNotBlank() },
                        format = PCM_FORMAT,
                    ),
                )
                if (!response.isSuccessful) throw speechError(response)
                val body = response.body() ?: throw ApiException(0, FallbackText.requestFailed)
                SpeechAudioStream(body.byteStream(), body.contentType()?.toString())
            }
        }

    override suspend fun listVoices(): Result<List<VoiceOption>> = runCatching {
        unwrap(json) { voiceApi.listVoices() }.voices.map { it.toDomain() }
    }

    /** 非成功响应：错误体仍是统一错误包形状，解析出中文说明（429 限流等） */
    private fun speechError(response: retrofit2.Response<okhttp3.ResponseBody>): ApiException {
        val parsed = runCatching {
            val text = response.errorBody()?.string()
            if (text.isNullOrBlank()) null else json.decodeFromString<ErrorEnvelope>(text)
        }.getOrNull()
        return ApiException(
            businessCode = parsed?.code ?: response.code(),
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = response.code(),
            data = parsed?.data,
        )
    }

    private fun VoiceOptionDto.toDomain() = VoiceOption(id = id, name = name, description = description)

    private companion object {
        const val WAV_MIME = "audio/wav"
        const val PCM_FORMAT = "pcm"
    }
}

/**
 * 语音偏好仓库：「边生成边朗读」开关与朗读音色。偏好数据源按切片简报固定
 * 的改动清单不能扩进 data/local 的既有文件，所以随本文件自带一个独立
 * DataStore（沿用项目里已有的 DataStore preferences 存储方式）。
 */
interface VoiceSettingsRepository {
    /**
     * 朗读音色 ID；null = 未设置（「跟随渠道」：合成请求不带 voice，
     * 由服务端用渠道默认音色）。存过 stella / tide 的老用户继续生效。
     */
    val ttsVoice: Flow<String?>

    /** 「边生成边朗读」开关，默认关 */
    val autoReadEnabled: Flow<Boolean>

    /** [id] 传 null 表示回到「跟随渠道」（清除已存音色） */
    suspend fun setTtsVoice(id: String?)
    suspend fun setAutoReadEnabled(enabled: Boolean)
}

/** 进程级 DataStore 单例（独立文件，避免与 data/local 的偏好仓库同文件冲突） */
private val Context.voiceDataStore by preferencesDataStore(name = "agentmate_voice_prefs")

@Singleton
class VoiceSettingsRepositoryImpl internal constructor(
    private val dataStore: DataStore<Preferences>,
) : VoiceSettingsRepository {

    @Inject
    constructor(@ApplicationContext context: Context) : this(context.voiceDataStore)

    private object Keys {
        val ttsVoice = stringPreferencesKey("tts_voice")
        val autoReadEnabled = booleanPreferencesKey("auto_read_enabled")
    }

    override val ttsVoice: Flow<String?> =
        // 键不存在 = 未设置过 = 跟随渠道默认音色（历史上从没存过音色的老用户即为该语义）
        dataStore.data.map { it[Keys.ttsVoice]?.takeIf { v -> v.isNotBlank() } }

    override val autoReadEnabled: Flow<Boolean> =
        dataStore.data.map { it[Keys.autoReadEnabled] ?: false }

    override suspend fun setTtsVoice(id: String?) {
        dataStore.edit { prefs ->
            val normalized = id?.takeIf { it.isNotBlank() }
            if (normalized == null) {
                prefs.remove(Keys.ttsVoice)
            } else {
                prefs[Keys.ttsVoice] = normalized
            }
        }
    }

    override suspend fun setAutoReadEnabled(enabled: Boolean) {
        dataStore.edit { it[Keys.autoReadEnabled] = enabled }
    }
}

/**
 * 语音相关的 Hilt 绑定与生产装配。切片简报固定了改动文件清单（不含 di/
 * 下的既有装配文件），所以绑定随本文件自带注册（与 VoiceNoteDataModule
 * 同一先例）。
 */
@Module
@InstallIn(SingletonComponent::class)
abstract class VoiceDataModule {

    @Binds
    abstract fun bindVoiceRepository(impl: VoiceRepositoryImpl): VoiceRepository

    @Binds
    abstract fun bindVoiceSettingsRepository(impl: VoiceSettingsRepositoryImpl): VoiceSettingsRepository

    @Binds
    abstract fun bindSpeechFocusController(impl: AudioFocusController): SpeechFocusController
}

@Module
@InstallIn(SingletonComponent::class)
object VoiceProvidedModule {

    /**
     * 对话页语音输入的录音器（Named 区别于速记页 VoiceRecorderModule 的
     * 默认配置）：单段封顶（到 120 秒自动切段收尾）。每次注入新实例——
     * AudioRecorder 释放后作用域不可复用，绑定不能是 Singleton。
     */
    @Provides
    @Named("chatVoiceRecorder")
    fun provideChatVoiceRecorder(): VoiceRecorder = AudioRecorder(
        config = RecordingConfig(maxSegments = 1),
    )

    /**
     * 朗读播放器：合成走仓库、音色取自偏好。不设 Singleton——每个对话页
     * 实例各持一个，离开页面（onCleared 停止朗读）后随对话页一起废弃，
     * 状态与失败缓存不跨会话串味。
     */
    @Provides
    fun provideSpeechPlayer(
        voiceRepository: VoiceRepository,
        voiceSettings: VoiceSettingsRepository,
        focus: SpeechFocusController,
    ): SpeechPlayer = SpeechPlayer(
        synthesizer = SpeechSynthesizer { text ->
            val voice = voiceSettings.ttsVoice.first()
            voiceRepository.synthesizeSpeech(text, voice).getOrThrow()
        },
        scope = CoroutineScope(SupervisorJob() + Dispatchers.IO),
        focus = focus,
    )
}
