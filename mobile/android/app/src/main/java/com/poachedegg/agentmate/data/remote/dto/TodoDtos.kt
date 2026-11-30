package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 待办（契约 todo 组）的传输对象，字段与 server/api/openapi.yaml 一一对应。
 * status / delivery_status / repeat_rule.freq 以字符串承载，换算到领域枚举集中在本文件。
 * 领域模型（Task / RepeatRule 等）也放在本文件：本切片允许新增的目录只有
 * data/remote 与 data/repository，不另开 model/ 文件。
 */

/** 重复提醒规则；until 与 count 至多给一个 */
@Serializable
data class RepeatRuleDto(
    val freq: String,
    val interval: Int = 1,
    val until: String? = null,
    val count: Int? = null,
)

/** 一条待办任务 */
@Serializable
data class TaskDto(
    val id: String,
    val title: String,
    val notes: String = "",
    @SerialName("due_at") val dueAt: String? = null,
    @SerialName("remind_at") val remindAt: String? = null,
    @SerialName("repeat_rule") val repeatRule: RepeatRuleDto? = null,
    val status: String,
    @SerialName("completed_at") val completedAt: String? = null,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** 任务分页数据 */
@Serializable
data class TaskListDto(
    val list: List<TaskDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

/**
 * 一句话解析（/tasks/parse）响应里的草稿，形状与契约 TaskCreateRequest 相同，
 * 但字段允许缺省（解析不出的字段为 null 原样返回）。
 */
@Serializable
data class TaskDraftDto(
    val title: String? = null,
    val notes: String? = null,
    @SerialName("due_at") val dueAt: String? = null,
    @SerialName("remind_at") val remindAt: String? = null,
    @SerialName("repeat_rule") val repeatRule: RepeatRuleDto? = null,
)

/** 一句话解析请求体（1–500 字） */
@Serializable
data class TaskParseRequest(val text: String)

/** 推迟提醒请求体 */
@Serializable
data class TaskSnoozeRequest(val minutes: Int)

// ---- 领域模型 ----

enum class TaskStatus(val wire: String) {
    PENDING("pending"),
    DONE("done"),
    CANCELLED("cancelled");

    companion object {
        fun fromWire(value: String): TaskStatus =
            entries.firstOrNull { it.wire == value } ?: PENDING
    }
}

enum class RepeatFreq(val wire: String) {
    DAILY("daily"),
    WEEKLY("weekly"),
    MONTHLY("monthly"),
    YEARLY("yearly");

    companion object {
        fun fromWire(value: String): RepeatFreq =
            entries.firstOrNull { it.wire == value } ?: DAILY
    }
}

/** 领域侧的重复规则（until 与 count 至多一个非空） */
data class RepeatRule(
    val freq: RepeatFreq,
    val interval: Int = 1,
    val until: String? = null,
    val count: Int? = null,
)

/** 一条待办（时间均为带时区 ISO-8601 原文，展示时换算本地时区） */
data class Task(
    val id: String,
    val title: String,
    val notes: String,
    val dueAt: String?,
    val remindAt: String?,
    val repeatRule: RepeatRule?,
    val status: TaskStatus,
    val completedAt: String?,
    val createdAt: String,
)

/** 任务分页 */
data class TaskPage(
    val items: List<Task>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
)

/** 一句话解析出的草稿（未落库，回填新建表单用） */
data class TaskDraft(
    val title: String?,
    val notes: String?,
    val dueAt: String?,
    val remindAt: String?,
    val repeatRule: RepeatRule?,
)

/**
 * 新建 / 编辑表单提交的领域入参。时间字段为 null 表示「明确没有」：
 * 契约上创建时 remind_at 省略等于 due_at、显式 null 才是不提醒，所以
 * 请求体必须能区分「没填」与「明确清空」——仓库层据此用显式 JSON null。
 */
data class TaskFormInput(
    val title: String,
    val notes: String?,
    val dueAt: String?,
    val remindAt: String?,
    val repeatRule: RepeatRule?,
)

// ---- DTO → 领域模型换算 ----

fun RepeatRuleDto.toDomain() = RepeatRule(
    freq = RepeatFreq.fromWire(freq),
    interval = interval,
    until = until,
    count = count,
)

fun TaskDto.toDomain() = Task(
    id = id,
    title = title,
    notes = notes,
    dueAt = dueAt,
    remindAt = remindAt,
    repeatRule = repeatRule?.toDomain(),
    status = TaskStatus.fromWire(status),
    completedAt = completedAt,
    createdAt = createdAt,
)

fun TaskListDto.toDomain() = TaskPage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
)

fun TaskDraftDto.toDomain() = TaskDraft(
    title = title,
    notes = notes,
    dueAt = dueAt,
    remindAt = remindAt,
    repeatRule = repeatRule?.toDomain(),
)
