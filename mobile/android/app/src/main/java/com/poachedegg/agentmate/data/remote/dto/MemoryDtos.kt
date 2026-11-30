package com.poachedegg.agentmate.data.remote.dto

import com.poachedegg.agentmate.model.Memory
import com.poachedegg.agentmate.model.MemoryCounts
import com.poachedegg.agentmate.model.MemoryClearResult
import com.poachedegg.agentmate.model.MemorySettings
import com.poachedegg.agentmate.model.MemorySource
import com.poachedegg.agentmate.model.MemoryStatus
import com.poachedegg.agentmate.model.MemoryType
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 长期记忆的传输对象，字段与 server/api/openapi.yaml 的 memory 组一一对应。
 * type / status 按 ChatDtos 的既有写法以字符串承载，换算到领域枚举集中在本文件。
 */

/** 一条记忆 */
@Serializable
data class MemoryDto(
    val id: String,
    val type: String,
    val content: String,
    val sensitive: Boolean,
    val explicit: Boolean,
    val pinned: Boolean,
    val status: String,
    @SerialName("source_conversation_id") val sourceConversationId: String? = null,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
    @SerialName("last_used_at") val lastUsedAt: String? = null,
)

/** 记忆分页数据 */
@Serializable
data class MemoryListDto(
    val list: List<MemoryDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

/** 手动新增记忆请求：视为明确要求保存，保存后立即生效并置顶；agentId 指定独立记忆池 */
@Serializable
data class MemoryCreateRequest(
    val type: String,
    val content: String,
    @SerialName("agent_id") val agentId: String? = null,
)

/** 修改记忆请求：全部字段可选，至少出现一项；null 序列化时省略（explicitNulls=false） */
@Serializable
data class MemoryUpdateRequest(
    val content: String? = null,
    val type: String? = null,
    val pinned: Boolean? = null,
    val status: String? = null,
)

/** 全部清空的结果 */
@Serializable
data class MemoryClearResultDto(
    val deleted: Int,
)

/** 各类型生效中的记忆条数 */
@Serializable
data class MemoryCountsDto(
    val profile: Int,
    val preference: Int,
    val ongoing: Int,
    val event: Int,
    val total: Int,
)

/** 记忆设置（无设置记录时服务端视为开启） */
@Serializable
data class MemorySettingsDto(
    val enabled: Boolean,
    val counts: MemoryCountsDto,
)

/** 修改记忆总开关的请求体 */
@Serializable
data class MemorySettingsUpdateRequest(
    val enabled: Boolean,
)

/** 记忆来源信息 */
@Serializable
data class MemorySourceDto(
    @SerialName("conversation_id") val conversationId: String,
    @SerialName("conversation_title") val conversationTitle: String,
    @SerialName("conversation_deleted") val conversationDeleted: Boolean,
    @SerialName("message_id") val messageId: String,
    val snippet: String,
)

/** 用户画像（契约 memory 组）：Markdown 纯文本，尚未生成时 content 为空串 */
@Serializable
data class UserProfileDto(
    val content: String,
    val source: String = "auto",
    @SerialName("generated_at") val generatedAt: String? = null,
    @SerialName("updated_at") val updatedAt: String? = null,
)

/** 手动修正画像的请求体 */
@Serializable
data class UserProfileUpdateRequest(
    val content: String,
)

/** 重新生成画像的请求体：source=manual 的画像需 force=true 才覆盖（否则 409/11606） */
@Serializable
data class UserProfileRegenerateRequest(
    val force: Boolean = false,
)

// ---- DTO → 领域模型换算 ----

fun MemoryDto.toDomain() = Memory(
    id = id,
    type = MemoryType.fromWire(type),
    content = content,
    sensitive = sensitive,
    explicit = explicit,
    pinned = pinned,
    status = MemoryStatus.fromWire(status),
    sourceConversationId = sourceConversationId,
    createdAt = createdAt,
    updatedAt = updatedAt,
    lastUsedAt = lastUsedAt,
)

fun MemoryListDto.toDomain() = com.poachedegg.agentmate.model.MemoryPage(
    memories = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
)

fun MemoryCountsDto.toDomain() = MemoryCounts(
    profile = profile,
    preference = preference,
    ongoing = ongoing,
    event = event,
    total = total,
)

fun MemorySettingsDto.toDomain() = MemorySettings(
    enabled = enabled,
    counts = counts.toDomain(),
)

fun MemorySourceDto.toDomain() = MemorySource(
    conversationId = conversationId,
    conversationTitle = conversationTitle,
    conversationDeleted = conversationDeleted,
    messageId = messageId,
    snippet = snippet,
)

fun MemoryClearResultDto.toDomain() = MemoryClearResult(deleted = deleted)

fun UserProfileDto.toDomain() = com.poachedegg.agentmate.model.UserProfile(
    content = content,
    source = source,
    generatedAt = generatedAt,
    updatedAt = updatedAt,
)
