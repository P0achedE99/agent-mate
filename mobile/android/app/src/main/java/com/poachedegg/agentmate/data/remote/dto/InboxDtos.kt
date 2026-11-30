package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonObject

/**
 * 收件箱（契约 inbox 组）的传输对象：收件箱 = 未归档的通知，每条在通知的
 * 基础上带 kind（分类）、state（三态）、resolution（处理结论）与 actions
 * （当前可执行的动作清单）。枚举字段以字符串承载，换算集中在本文件；
 * 未知取值兜底见各枚举的 fromWire，不让脏数据崩掉列表。
 */

/** 收件箱一条（契约 InboxItem） */
@Serializable
data class InboxItemDto(
    val id: String,
    val type: String = "",
    val kind: String,
    val state: String,
    val resolution: String? = null,
    val title: String,
    val body: String? = null,
    val data: JsonObject? = null,
    @SerialName("read_at") val readAt: String? = null,
    @SerialName("resolved_at") val resolvedAt: String? = null,
    @SerialName("archived_at") val archivedAt: String? = null,
    @SerialName("created_at") val createdAt: String,
    val actions: List<String> = emptyList(),
)

/** 收件箱分页数据；unread_count 是全部通知（含已归档）的未读数，与筛选无关 */
@Serializable
data class InboxListDto(
    val list: List<InboxItemDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
    @SerialName("unread_count") val unreadCount: Int,
)

/** 收件箱计数摘要（契约 InboxSummary） */
@Serializable
data class InboxSummaryDto(
    val unread: Int,
    @SerialName("open_total") val openTotal: Int,
    @SerialName("open_confirms") val openConfirms: Int,
    @SerialName("open_reminders") val openReminders: Int,
    @SerialName("by_kind") val byKind: Map<String, Int> = emptyMap(),
)

/** 执行动作的请求体；snooze_minutes 仅 snooze 用（缺省 60，最大 1440） */
@Serializable
data class InboxActRequest(
    val action: String,
    @SerialName("snooze_minutes") val snoozeMinutes: Int? = null,
)

/** 批量归档的筛选条件（与列表接口同名同义）；可整体省略，未处理的提醒与待确认后端会保护 */
@Serializable
data class InboxArchiveAllRequest(
    val kind: String? = null,
    val state: String? = null,
    val type: String? = null,
)

/** 批量归档的返回数据 */
@Serializable
data class InboxArchiveAllDto(
    @SerialName("archived_count") val archivedCount: Int,
)

// ---- 分类 / 状态 / 结论 / 动作（契约枚举） ----

/** 收件箱分类（由 type 映射，不落库） */
enum class InboxKind(val wire: String) {
    REMINDER("reminder"),
    CONFIRM("confirm"),
    AUTOMATION("automation"),
    FEED("feed"),
    NOTICE("notice");

    companion object {
        /** 未知取值兜底为 notice：契约口径「未知类型一律按 notice 展示」 */
        fun fromWire(wire: String?): InboxKind =
            entries.firstOrNull { it.wire == wire } ?: NOTICE
    }
}

/** 收件箱三态：open 未处理未归档、resolved 已处理未归档、archived 已归档 */
enum class InboxState(val wire: String) {
    OPEN("open"),
    RESOLVED("resolved"),
    ARCHIVED("archived");

    companion object {
        /** 未知取值兜底为 open，缺数据的条目按「待处理」处理 */
        fun fromWire(wire: String?): InboxState =
            entries.firstOrNull { it.wire == wire } ?: OPEN
    }
}

/** 处理结论；未处理为 null */
enum class InboxResolution(val wire: String) {
    DONE("done"),
    DISMISSED("dismissed"),
    APPROVED("approved"),
    REJECTED("rejected"),
    EXPIRED("expired");

    companion object {
        /** 未知取值返回 null（不渲染结论徽标），不猜 */
        fun fromWire(wire: String?): InboxResolution? =
            entries.firstOrNull { it.wire == wire }
    }
}

/** 可执行的动作（契约 actions）；approve / reject 属对话通道，客户端不给入口 */
enum class InboxAction(val wire: String) {
    COMPLETE("complete"),
    SNOOZE("snooze"),
    APPROVE("approve"),
    REJECT("reject");

    companion object {
        /** 未知取值丢弃：动作清单宁缺毋滥，不渲染没见过的按钮 */
        fun fromWire(wire: String?): InboxAction? =
            entries.firstOrNull { it.wire == wire }
    }
}

// ---- DTO → 领域模型换算 ----

/** 领域侧的一条收件箱项；data 拍平成字符串映射，只保留跳转需要的标量值 */
data class InboxItem(
    val id: String,
    val type: String,
    val kind: InboxKind,
    val state: InboxState,
    /** 处理结论；未处理为 null */
    val resolution: InboxResolution?,
    val title: String,
    val body: String,
    val data: Map<String, String>,
    val readAt: String?,
    val resolvedAt: String?,
    val archivedAt: String?,
    val createdAt: String,
    /** 当前可执行的动作清单（未知取值已丢弃） */
    val actions: List<InboxAction>,
) {
    val isRead: Boolean get() = readAt != null
}

/** 领域侧的收件箱分页 */
data class InboxPage(
    val items: List<InboxItem>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
    /** 全部通知（含已归档）的未读数，与筛选无关 */
    val unreadCount: Int,
)

/** 领域侧的收件箱摘要（角标与页签计数的数据源） */
data class InboxSummary(
    /** 收件箱内（未归档）未读条数 */
    val unread: Int,
    /** 未处理且未归档的条数 */
    val openTotal: Int,
    val openConfirms: Int,
    val openReminders: Int,
    /** 未归档通知按分类的条数（含已处理）；没有通知的分类不出现 */
    val byKind: Map<String, Int>,
)

fun InboxItemDto.toDomain() = InboxItem(
    id = id,
    type = type,
    kind = InboxKind.fromWire(kind),
    state = InboxState.fromWire(state),
    resolution = InboxResolution.fromWire(resolution),
    title = title,
    body = body.orEmpty(),
    data = flattenData(data),
    readAt = readAt,
    resolvedAt = resolvedAt,
    archivedAt = archivedAt,
    createdAt = createdAt,
    actions = actions.mapNotNull { InboxAction.fromWire(it) }.distinct(),
)

fun InboxListDto.toDomain() = InboxPage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
    unreadCount = unreadCount,
)

fun InboxSummaryDto.toDomain() = InboxSummary(
    unread = unread,
    openTotal = openTotal,
    openConfirms = openConfirms,
    openReminders = openReminders,
    byKind = byKind,
)
