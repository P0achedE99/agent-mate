package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/** 三个高危账号操作（导出 / 清空对话 / 注销）共用的请求体：当前登录密码 */
@Serializable
data class AccountPasswordRequest(
    val password: String,
)

/** 清空全部对话的结果 */
@Serializable
data class AccountClearConversationsResult(
    @SerialName("deleted_conversations") val deletedConversations: Int,
)

/** 注销账号的受理结果 */
@Serializable
data class AccountDeleteResult(
    val deleted: Boolean,
    val message: String,
)

/** 存储概览里单个类别的小计（契约 AccountStorageBucket） */
@Serializable
data class AccountStorageBucketDto(
    val bytes: Long,
    val count: Long,
)

/** 存储概览（契约 AccountStorageSummary）：总额度、已用与四类别小计 */
@Serializable
data class AccountStorageSummaryDto(
    @SerialName("limit_bytes") val limitBytes: Long,
    @SerialName("used_bytes") val usedBytes: Long,
    /** 键恒为 conversation / voice / knowledge_base / avatar；缺键按 0 处理 */
    val categories: Map<String, AccountStorageBucketDto> = emptyMap(),
)

/** 一键清除对话文件与语音的请求体：当前登录密码（类别省略 = 默认对话文件 + 语音） */
@Serializable
data class AccountStorageClearRequest(
    val password: String,
    val categories: List<String>? = null,
)

/** 一键清除的结果（幂等，可重复调用直到清完） */
@Serializable
data class AccountStorageClearResult(
    @SerialName("released_bytes") val releasedBytes: Long,
    @SerialName("released_count") val releasedCount: Long,
    /** 尚未清除的剩余件数；大于 0 时可再次调用 */
    val remaining: Long,
)
