package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.Serializable

/** 登录请求：设备名 + 平台由服务端用于创建设备记录 */
@Serializable
data class LoginRequest(
    val email: String,
    val password: String,
    @kotlinx.serialization.SerialName("device_name") val deviceName: String,
    val platform: String,
)

/** 刷新令牌请求：刷新令牌只走请求体，不走 Cookie */
@Serializable
data class RefreshTokenRequest(
    @kotlinx.serialization.SerialName("refresh_token") val refreshToken: String,
)

/** 登出请求：整体可省略；all_devices 为 true 时撤销全部设备 */
@Serializable
data class LogoutRequest(
    @kotlinx.serialization.SerialName("all_devices") val allDevices: Boolean = false,
)

/** 令牌对：每次刷新都轮换，旧刷新令牌立即作废 */
@Serializable
data class TokenPairDto(
    @kotlinx.serialization.SerialName("access_token") val accessToken: String,
    @kotlinx.serialization.SerialName("refresh_token") val refreshToken: String,
    @kotlinx.serialization.SerialName("token_type") val tokenType: String,
    @kotlinx.serialization.SerialName("access_token_expires_in") val accessTokenExpiresIn: Long,
    @kotlinx.serialization.SerialName("refresh_token_expires_in") val refreshTokenExpiresIn: Long,
)

/** 登录结果：令牌对 + 用户信息 */
@Serializable
data class AuthSessionDto(
    val token: TokenPairDto,
    val user: UserDto,
)

/** 用户 */
@Serializable
data class UserDto(
    val id: String,
    val email: String,
    val nickname: String,
    @kotlinx.serialization.SerialName("avatar_file_id") val avatarFileId: String? = null,
    val role: String,
    val status: String,
    /** 为 true 时登录后必须先改密码：除四个放行接口外全部 403/11109（契约必带，默认 false 兼容缺失） */
    @kotlinx.serialization.SerialName("must_change_password") val mustChangePassword: Boolean = false,
    @kotlinx.serialization.SerialName("created_at") val createdAt: String,
)

/** 登录设备：一个设备对应一个刷新令牌 */
@Serializable
data class DeviceDto(
    val id: String,
    @kotlinx.serialization.SerialName("device_name") val deviceName: String,
    val platform: String,
    @kotlinx.serialization.SerialName("is_current") val isCurrent: Boolean,
    @kotlinx.serialization.SerialName("last_active_at") val lastActiveAt: String? = null,
    @kotlinx.serialization.SerialName("expires_at") val expiresAt: String,
    @kotlinx.serialization.SerialName("created_at") val createdAt: String,
)

/** 设备分页数据 */
typealias DevicePage = PageData<DeviceDto>

/** 修改当前用户资料：至少提供一项；avatar_file_id 传 null 表示清除头像 */
@Serializable
data class UpdateUserRequest(
    val nickname: String? = null,
    @kotlinx.serialization.SerialName("avatar_file_id") val avatarFileId: String? = null,
)

/** 修改密码请求（契约已改名：old_password → current_password） */
@Serializable
data class ChangePasswordRequest(
    @kotlinx.serialization.SerialName("current_password") val currentPassword: String,
    @kotlinx.serialization.SerialName("new_password") val newPassword: String,
)

/**
 * 个人偏好（GET/PUT auth/preferences 的 data）：可扩展键值结构；后续新增的
 * 键客户端按未知键忽略的口径解析（ignoreUnknownKeys）。
 * tone 为契约 ReplyTone wire 值，未设置过 / 未知取值由领域层按 auto 兜底；
 * tone 非 custom 时服务端把 tone_custom 归一为空串。
 * debug_mode 缺省解码为 false；PUT 是整体提交，保存时三个键都必须带
 * （只回传部分键会把缺省的键重置为默认值）。
 */
@Serializable
data class UserPreferencesDto(
    val tone: String? = null,
    @kotlinx.serialization.SerialName("tone_custom") val toneCustom: String = "",
    @kotlinx.serialization.SerialName("debug_mode") val debugMode: Boolean = false,
)
