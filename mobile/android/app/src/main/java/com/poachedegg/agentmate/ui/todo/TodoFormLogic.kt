package com.poachedegg.agentmate.ui.todo

import com.poachedegg.agentmate.data.remote.dto.RepeatFreq
import com.poachedegg.agentmate.data.remote.dto.RepeatRule
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskDraft
import com.poachedegg.agentmate.data.remote.dto.TaskFormInput
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import com.poachedegg.agentmate.ui.components.parseApiDateTime
import java.time.LocalDateTime
import java.time.format.DateTimeFormatter
import java.time.ZoneId

/**
 * 待办表单的纯逻辑（无 Android 依赖，JVM 单测覆盖）：表单状态、前置校验、
 * 提交入参组装、编辑 / 解析回填与过期判断。时间以本地 LocalDateTime 承载，
 * 提交前换算成带时区 ISO-8601；契约口径：提醒时间不能晚于截止时间、
 * 没有提醒时间不能带重复规则、重复规则的 until 与 count 至多一个。
 */

/** 重复频率（NONE = 不重复，其余与契约 RepeatRule.freq 对应） */
enum class TodoRepeatFreq(val ruleFreq: RepeatFreq?) {
    NONE(null),
    DAILY(RepeatFreq.DAILY),
    WEEKLY(RepeatFreq.WEEKLY),
    MONTHLY(RepeatFreq.MONTHLY),
    YEARLY(RepeatFreq.YEARLY),
}

/** 重复的结束方式（契约：until 与 count 至多一个） */
enum class TodoEndMode { NONE, UNTIL, COUNT }

/** 表单状态；时间字段是本地墙上时间（null = 未设置），数字字段保留原文便于报错 */
data class TodoFormState(
    /** 非 null 表示在编辑这条任务 */
    val editingId: String? = null,
    val title: String = "",
    val notes: String = "",
    val dueAt: LocalDateTime? = null,
    val remindAt: LocalDateTime? = null,
    val freq: TodoRepeatFreq = TodoRepeatFreq.NONE,
    val intervalText: String = "1",
    val endMode: TodoEndMode = TodoEndMode.NONE,
    val until: LocalDateTime? = null,
    val countText: String = "1",
)

/** 前置校验的错误类型（逐项短路，第一条错误即返回） */
enum class TodoFormError {
    TITLE_REQUIRED,
    REMIND_AFTER_DUE,
    REPEAT_WITHOUT_REMIND,
    INTERVAL_INVALID,
    COUNT_INVALID,
    UNTIL_REQUIRED,
}

/** 表单前置校验：null 表示通过 */
fun validateTodoForm(form: TodoFormState): TodoFormError? {
    if (form.title.isBlank()) return TodoFormError.TITLE_REQUIRED
    val due = form.dueAt
    val remind = form.remindAt
    if (due != null && remind != null && remind.isAfter(due)) {
        return TodoFormError.REMIND_AFTER_DUE
    }
    val interval = form.intervalText.toIntOrNull()
    if (form.freq != TodoRepeatFreq.NONE) {
        if (remind == null) return TodoFormError.REPEAT_WITHOUT_REMIND
        if (interval == null || interval < 1 || interval > 12) return TodoFormError.INTERVAL_INVALID
        when (form.endMode) {
            TodoEndMode.NONE -> Unit
            TodoEndMode.UNTIL -> if (form.until == null) return TodoFormError.UNTIL_REQUIRED
            TodoEndMode.COUNT -> {
                val count = form.countText.toIntOrNull()
                if (count == null || count < 1 || count > 365) return TodoFormError.COUNT_INVALID
            }
        }
    }
    return null
}

/**
 * 校验通过后组装提交入参。时间为 null 提交显式 null（清除语义）；重复规则
 * 只在有提醒时间时提交（提醒为空时由仓库层兜底丢弃）。
 */
fun toTaskFormInput(form: TodoFormState, zone: ZoneId): TaskFormInput {
    val rule = buildRepeatRule(form, zone)
    return TaskFormInput(
        title = form.title.trim(),
        notes = form.notes.trim().takeIf { it.isNotEmpty() },
        dueAt = form.dueAt?.toIso(zone),
        remindAt = form.remindAt?.toIso(zone),
        repeatRule = rule,
    )
}

/** 重复规则组装：freq 非空才生成；until / count 按结束方式二选一 */
private fun buildRepeatRule(form: TodoFormState, zone: ZoneId): RepeatRule? {
    val freq = form.freq.ruleFreq ?: return null
    val interval = form.intervalText.toIntOrNull() ?: 1
    return when (form.endMode) {
        TodoEndMode.NONE -> RepeatRule(freq = freq, interval = interval)
        TodoEndMode.UNTIL -> RepeatRule(
            freq = freq,
            interval = interval,
            until = form.until?.toIso(zone),
        )
        TodoEndMode.COUNT -> RepeatRule(
            freq = freq,
            interval = interval,
            count = form.countText.toIntOrNull() ?: 1,
        )
    }
}

/** 已有任务回填编辑表单 */
fun formFromTask(task: Task, zone: ZoneId): TodoFormState = TodoFormState(
    editingId = task.id,
    title = task.title,
    notes = task.notes,
    dueAt = task.dueAt?.let { parseApiDateTime(it, zone) },
    remindAt = task.remindAt?.let { parseApiDateTime(it, zone) },
    freq = task.repeatRule?.let { rule ->
        TodoRepeatFreq.entries.firstOrNull { it.ruleFreq == rule.freq } ?: TodoRepeatFreq.NONE
    } ?: TodoRepeatFreq.NONE,
    intervalText = (task.repeatRule?.interval ?: 1).toString(),
    endMode = when {
        task.repeatRule == null -> TodoEndMode.NONE
        task.repeatRule.until != null -> TodoEndMode.UNTIL
        task.repeatRule.count != null -> TodoEndMode.COUNT
        else -> TodoEndMode.NONE
    },
    until = task.repeatRule?.until?.let { parseApiDateTime(it, zone) },
    countText = (task.repeatRule?.count ?: 1).toString(),
)

/** 一句话解析草稿回填新建表单（解析不出的字段留空） */
fun formFromDraft(draft: TaskDraft, zone: ZoneId): TodoFormState = TodoFormState(
    title = draft.title.orEmpty(),
    notes = draft.notes.orEmpty(),
    dueAt = draft.dueAt?.let { parseApiDateTime(it, zone) },
    remindAt = draft.remindAt?.let { parseApiDateTime(it, zone) },
    freq = draft.repeatRule?.let { rule ->
        TodoRepeatFreq.entries.firstOrNull { it.ruleFreq == rule.freq } ?: TodoRepeatFreq.NONE
    } ?: TodoRepeatFreq.NONE,
    intervalText = (draft.repeatRule?.interval ?: 1).toString(),
    endMode = when {
        draft.repeatRule == null -> TodoEndMode.NONE
        draft.repeatRule.until != null -> TodoEndMode.UNTIL
        draft.repeatRule.count != null -> TodoEndMode.COUNT
        else -> TodoEndMode.NONE
    },
    until = draft.repeatRule?.until?.let { parseApiDateTime(it, zone) },
    countText = (draft.repeatRule?.count ?: 1).toString(),
)

/** 过期未完成：待办状态且截止时间已过（无截止时间不算过期） */
fun isOverdue(task: Task, now: LocalDateTime, zone: ZoneId): Boolean {
    if (task.status != TaskStatus.PENDING) return false
    val due = task.dueAt?.let { parseApiDateTime(it, zone) } ?: return false
    return due.isBefore(now)
}

private fun LocalDateTime.toIso(zone: ZoneId): String =
    atZone(zone).format(DateTimeFormatter.ISO_OFFSET_DATE_TIME)
