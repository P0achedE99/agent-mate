package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.UserApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.UserPreferencesDto
import com.poachedegg.agentmate.model.ReplyTone
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.serialization.json.Json
import javax.inject.Inject
import javax.inject.Singleton

/** 用户级对话偏好（存服务端，不落本地 DataStore）：回复语气与调试模式开关 */
data class UserPreferences(
    /** 回复语气；tone 未设置过 / 未知取值按 AUTO（自适应）兜底 */
    val tone: ReplyTone,
    /** tone 为 CUSTOM 时的语气描述（服务端清洗后 ≤ 100 字），其余为空串 */
    val toneCustom: String,
    /** 调试模式开关（生成时记录运行轨迹用）；缺省解码为 false */
    val debugMode: Boolean = false,
)

/** 个人偏好仓库：读回与保存，服务端是唯一事实来源 */
interface UserPreferenceRepository {

    /**
     * 进程内共享的偏好快照：本仓库（单例）每次成功读 / 写后更新，对话页等
     * 不经过偏好页的调用方从这里取调试开关；null 表示本进程还没成功读过，
     * 一律按默认值（调试关闭）处理。
     */
    val preferences: StateFlow<UserPreferences?>

    suspend fun getPreferences(): Result<UserPreferences>

    /**
     * 整体保存偏好：契约上 PUT 是整体提交，三个键（tone、tone_custom、
     * debug_mode）必须全带，缺省的键会被服务端重置为默认值——所以保存语气
     * 必须把调试开关原样带上，反之亦然。返回服务端归一后的结果（非 custom
     * 语气 tone_custom 被清成空串），调用方用返回值回填表单。
     */
    suspend fun updatePreferences(
        tone: ReplyTone,
        toneCustom: String,
        debugMode: Boolean,
    ): Result<UserPreferences>
}

@Singleton
class UserPreferenceRepositoryImpl @Inject constructor(
    private val userApi: UserApi,
    private val json: Json,
) : UserPreferenceRepository {

    private val _preferences = MutableStateFlow<UserPreferences?>(null)
    override val preferences: StateFlow<UserPreferences?> = _preferences.asStateFlow()

    override suspend fun getPreferences(): Result<UserPreferences> = runCatching {
        unwrap(json) { userApi.getPreferences() }.toDomain()
    }.onSuccess { _preferences.value = it }

    override suspend fun updatePreferences(
        tone: ReplyTone,
        toneCustom: String,
        debugMode: Boolean,
    ): Result<UserPreferences> = runCatching {
        // 三个键全量回传（整体提交）；tone 非 custom 时描述传空串（服务端归一为空串，不报错）
        val body = UserPreferencesDto(
            tone = tone.wire,
            toneCustom = if (tone == ReplyTone.CUSTOM) toneCustom.trim() else "",
            debugMode = debugMode,
        )
        unwrap(json) { userApi.updatePreferences(body) }.toDomain()
    }.onSuccess { _preferences.value = it }

    private fun UserPreferencesDto.toDomain() = UserPreferences(
        tone = ReplyTone.fromWire(tone) ?: ReplyTone.AUTO,
        toneCustom = toneCustom,
        debugMode = debugMode,
    )
}

/**
 * 无共享偏好的空实现（手工构造的 ViewModel 与既有单测的默认依赖）：调试开关
 * 恒关闭、读写不可用。生产路径由 Hilt 注入仓库自身，不经过这里。
 */
object NoUserPreferenceRepository : UserPreferenceRepository {
    private val none = MutableStateFlow<UserPreferences?>(null)
    override val preferences: StateFlow<UserPreferences?> = none.asStateFlow()

    override suspend fun getPreferences(): Result<UserPreferences> =
        Result.failure(UnsupportedOperationException())

    override suspend fun updatePreferences(
        tone: ReplyTone,
        toneCustom: String,
        debugMode: Boolean,
    ): Result<UserPreferences> = Result.failure(UnsupportedOperationException())
}
