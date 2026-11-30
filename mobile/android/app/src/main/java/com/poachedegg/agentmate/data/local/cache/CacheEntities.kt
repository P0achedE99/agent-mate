package com.poachedegg.agentmate.data.local.cache

import androidx.room.ColumnInfo
import androidx.room.Entity
import androidx.room.Index
import androidx.room.PrimaryKey

/**
 * 离线缓存的会话行。列是领域字段的查询友好投影（列表分区、离线筛选、淘汰
 * 排序都要用到）；完整形状存 [payloadJson]（服务端 ConversationDto 的序列化
 * 原文），读取时反序列化回现有领域模型，不另建一套会话模型。
 */
@Entity(
    tableName = "cached_conversations",
    indices = [Index("user_id"), Index("last_access_at_ms")],
)
data class CachedConversationEntity(
    /** 会话 ID（服务端 UUID，字符串形式） */
    @PrimaryKey val id: String,
    /** 所属用户 ID：多账号防御（登出会整库清空，这里是纵深防御） */
    @ColumnInfo(name = "user_id")
    val userId: String,
    @ColumnInfo(name = "title")
    val title: String,
    @ColumnInfo(name = "agent_id")
    val agentId: String,
    /** 智能体名称（离线列表展示用，avatar 的预签名地址会过期故不入库） */
    @ColumnInfo(name = "agent_name")
    val agentName: String,
    /** 是否主对话（T1）：抽屉置顶区第一行 */
    @ColumnInfo(name = "is_main")
    val isMain: Boolean,
    @ColumnInfo(name = "pinned")
    val pinned: Boolean,
    @ColumnInfo(name = "archived")
    val archived: Boolean,
    /** 契约扩展 E3：所属文件夹，未归类为 null */
    @ColumnInfo(name = "folder_id")
    val folderId: String?,
    /** 最近一条消息的时间（ISO-8601 原文），尚无消息时为 null */
    @ColumnInfo(name = "last_message_at")
    val lastMessageAt: String?,
    /** 最后一条消息摘要（截断的正文，写消息缓存时回填；离线列表不展示、留给后续用） */
    @ColumnInfo(name = "last_message_summary")
    val lastMessageSummary: String?,
    /** 服务端更新时间（ISO-8601 原文） */
    @ColumnInfo(name = "updated_at")
    val updatedAt: String,
    /** 最近访问时间（毫秒）：淘汰按它保留最近访问的 30 个 */
    @ColumnInfo(name = "last_access_at_ms")
    val lastAccessAtMs: Long,
    /** 服务端 ConversationDto 序列化原文，读取时反序列化重建领域模型 */
    @ColumnInfo(name = "payload_json")
    val payloadJson: String,
)

/**
 * 离线缓存的账号资料行（每用户一行，user_id 即主键）：抽屉底部账号行、设置页
 * 与资料页的头部在断网时用它渲染昵称与头像。头像只存最后一次换取的预签名
 * 地址（离线换不了新地址，Coil 按地址命中磁盘缓存出图）；avatarFileId 参与写
 * 入合并，换头像后旧地址不沿用。随整个缓存库一起被备份规则排除。
 */
@Entity(tableName = "cached_profile")
data class CachedProfileEntity(
    /** 所属用户 ID（服务端 UUID，字符串形式）：登录态清空时整表删除，这里是纵深防御 */
    @PrimaryKey
    @ColumnInfo(name = "user_id")
    val userId: String,
    @ColumnInfo(name = "email")
    val email: String,
    @ColumnInfo(name = "nickname")
    val nickname: String,
    @ColumnInfo(name = "avatar_file_id")
    val avatarFileId: String?,
    /** 最后一次换取的头像预签名地址（约 1 小时有效，仅服务 Coil 磁盘缓存命中） */
    @ColumnInfo(name = "avatar_url")
    val avatarUrl: String?,
)

/**
 * 离线缓存的消息行。结构化列满足排序 / 淘汰 / 按会话查询；完整形状存
 * [payloadJson]（服务端 MessageDto 序列化原文，内含推理过程、工具调用记录、
 * 卡片、引用与用量），读取时反序列化回现有领域模型，不另建一套消息模型。
 */
@Entity(
    tableName = "cached_messages",
    indices = [Index("user_id"), Index(value = ["conversation_id", "created_at_ms"])],
)
data class CachedMessageEntity(
    /** 消息 ID */
    @PrimaryKey val id: String,
    /** 所属会话 ID */
    @ColumnInfo(name = "conversation_id")
    val conversationId: String,
    /** 所属用户 ID：多账号防御 */
    @ColumnInfo(name = "user_id")
    val userId: String,
    /** 角色（契约 wire 值：user / assistant） */
    @ColumnInfo(name = "role")
    val role: String,
    /** 正文 */
    @ColumnInfo(name = "content")
    val content: String,
    /** 状态（契约 wire 值：generating / completed / stopped / failed） */
    @ColumnInfo(name = "status")
    val status: String,
    /** 创建时间（ISO-8601 原文，回退重建时用） */
    @ColumnInfo(name = "created_at")
    val createdAt: String,
    /** 创建时间的毫秒值：排序键（ISO 字符串带毫秒片段时字典序不可靠，故单独存数值） */
    @ColumnInfo(name = "created_at_ms")
    val createdAtMs: Long,
    /** 父消息 ID（消息树），根消息为 null */
    @ColumnInfo(name = "parent_message_id")
    val parentMessageId: String?,
    /** 附件数组的原始 JSON（AttachmentDto 列表原文），无附件时为 null */
    @ColumnInfo(name = "attachments_json")
    val attachmentsJson: String?,
    /** 服务端 MessageDto 序列化原文（含过程记录与卡片的原始 JSON） */
    @ColumnInfo(name = "payload_json")
    val payloadJson: String,
    /** 写缓存的时间（毫秒）：同一毫秒内消息次序的兜底排序键 */
    @ColumnInfo(name = "cached_at_ms")
    val cachedAtMs: Long,
)
