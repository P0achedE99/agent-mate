package com.poachedegg.agentmate.model

/** 当前用户（领域模型，界面层不接触 DTO） */
data class User(
    val id: String,
    val email: String,
    val nickname: String,
    val avatarFileId: String?,
    val role: String,
    /** 为 true 时登录后必须先改密码，其余接口一律 403/11109（邀请制首登流程） */
    val mustChangePassword: Boolean = false,
)

/** 登录设备 */
data class Device(
    val id: String,
    val deviceName: String,
    val platform: String,
    val isCurrent: Boolean,
    val lastActiveAt: String?,
    val expiresAt: String,
    val createdAt: String,
)
