package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonPrimitive

/**
 * 站内通知（契约 notifications 组）的传输对象，字段与 server/api/openapi.yaml
 * 的 Notification 一一对应。`data` 是附加数据 JSON 对象，原样透传；
 * 早期占位契约里的 `extra` 字段已废弃，客户端一律以 `data` 为准。
 * type / resolution 等未枚举字段以字符串承载；unknown 字段被 Json 配置忽略。
 */
@Serializable
data class NotificationDto(
    val id: String,
    val type: String = "",
    val title: String,
    val body: String? = null,
    val data: JsonObject? = null,
    @SerialName("read_at") val readAt: String? = null,
    @SerialName("created_at") val createdAt: String,
)

/** 通知分页数据；unread_count 是该用户的全部未读数（不受筛选影响） */
@Serializable
data class NotificationListDto(
    val list: List<NotificationDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
    @SerialName("unread_count") val unreadCount: Int,
)

// ---- 领域模型 ----

/** 领域侧的一条通知；data 拍平成字符串映射，只保留跳转需要的标量值 */
data class AppNotification(
    val id: String,
    val type: String,
    val title: String,
    val body: String,
    val data: Map<String, String>,
    val readAt: String?,
    val createdAt: String,
) {
    val isRead: Boolean get() = readAt != null
}

/** 通知分页（角标口径：unreadCount 不受 unread_only 筛选影响） */
data class AppNotificationPage(
    val items: List<AppNotification>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
    val unreadCount: Int,
)

// ---- DTO → 领域模型换算 ----

fun NotificationDto.toDomain() = AppNotification(
    id = id,
    type = type,
    title = title,
    body = body.orEmpty(),
    data = flattenData(data),
    readAt = readAt,
    createdAt = createdAt,
)

fun NotificationListDto.toDomain() = AppNotificationPage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
    unreadCount = unreadCount,
)

/** data 对象拍平：标量取内容，嵌套结构保留 JSON 原文，取不到的键丢弃（通知与收件箱共用） */
internal fun flattenData(data: JsonObject?): Map<String, String> =
    data?.mapValues { (_, v) ->
        runCatching { v.jsonPrimitive.content }.getOrElse { v.toString() }
    }.orEmpty()

/** data 里放标量值时的便捷构造（测试与仓库层共用） */
fun notificationDataOf(vararg pairs: Pair<String, String>): JsonObject =
    JsonObject(pairs.associate { it.first to JsonPrimitive(it.second) })
