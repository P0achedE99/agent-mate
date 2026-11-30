package com.poachedegg.agentmate.data.remote.dto

import com.poachedegg.agentmate.model.BatchDeleteResult
import com.poachedegg.agentmate.model.Folder
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 契约扩展：E1 删除消息、E2 批量删除会话、E3 文件夹、E4 会话内切换智能体。
 * 等 `openapi.yaml` 收录后以契约为准；E4 的 agent_id/folder_id 字段
 * 直接加在 ConversationUpdateRequest 与 listConversations 查询参数上。
 */

/** E2：批量删除会话请求，1 到 50 个 ID */
@Serializable
data class BatchDeleteConversationsRequest(
    val ids: List<String>,
)

/** E2：批量删除会话响应 data */
@Serializable
data class BatchDeleteResultDto(
    val deleted: Int,
)

/** E3：文件夹 */
@Serializable
data class FolderDto(
    val id: String,
    val name: String,
    @SerialName("conversation_count") val conversationCount: Int,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** E3：新建文件夹请求，1 到 50 字符 */
@Serializable
data class FolderCreateRequest(
    val name: String,
)

/** E3：重命名文件夹请求 */
@Serializable
data class FolderUpdateRequest(
    val name: String,
)

/** E3：文件夹列表（不分页，按创建时间正序） */
@Serializable
data class FolderListData(
    val list: List<FolderDto>,
)

fun FolderDto.toDomain() = Folder(
    id = id,
    name = name,
    conversationCount = conversationCount,
    createdAt = createdAt,
    updatedAt = updatedAt,
)

fun BatchDeleteResultDto.toDomain() = BatchDeleteResult(deleted = deleted)
