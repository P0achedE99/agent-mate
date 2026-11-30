package com.poachedegg.agentmate.notifications

import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.time.OffsetDateTime

/**
 * 提醒闹钟（规划书 3.5「提醒的可靠性」+ N7）的本地对账纯逻辑：
 * 期望的提醒集合（服务端未完成且 remind_at 在未来的任务）与本地已排的闹钟
 * （快照镜像，见 ReminderSnapshotStore）做差，得出需要新排 / 改期 / 取消的清单。
 */

/** 一条要排的提醒（从待办任务换算而来） */
data class PlannedReminder(
    val taskId: String,
    val title: String,
    val notes: String,
    /** remind_at 的毫秒时间戳（UTC epoch） */
    val remindAtEpochMs: Long,
    /** 契约后续版本可能带出的关联会话；本地快照同样只存这几个字段 */
    val conversationId: String? = null,
)

/** 本地快照里的一条提醒（开机重排的依据；不存其它用户数据） */
@Serializable
data class ReminderSnapshotItem(
    val taskId: String,
    val title: String,
    val notes: String,
    val remindAtEpochMs: Long,
    val conversationId: String? = null,
)

/** 对账产出的一条变更 */
sealed interface AlarmChange {
    /** 新排或改期（同一任务触发时间变化时先 cancel 再 schedule 由实现处理） */
    data class Schedule(val reminder: PlannedReminder) : AlarmChange

    /** 取消（任务完成 / 删除 / 提醒被清掉 / 时间已过） */
    data class Cancel(val taskId: String) : AlarmChange
}

/**
 * 闹钟对账：
 * - 期望里新增（本地没排）→ Schedule
 * - 同一任务触发时间变了 → Schedule（实现层按任务 id 覆盖）
 * - 本地排了但期望里没有（完成 / 删除 / 推迟后不再满足）→ Cancel
 * - 触发时间已过（<= now）的既不在期望也不继续排；本地还排着的补一条 Cancel
 * - [canScheduleExact] 只决定实现层用精确还是非精确闹钟，不影响 diff 结果
 */
fun reconcileReminders(
    desired: List<PlannedReminder>,
    scheduled: Map<String, Long>,
    nowMs: Long,
    canScheduleExact: Boolean,
): List<AlarmChange> {
    val changes = mutableListOf<AlarmChange>()
    val desiredById = desired.associateBy { it.taskId }
    for (reminder in desired) {
        // 服务端给的未来提醒才排；已过期的交给服务端补投（标记「错过」）
        if (reminder.remindAtEpochMs > nowMs && scheduled[reminder.taskId] != reminder.remindAtEpochMs) {
            changes += AlarmChange.Schedule(reminder)
        }
    }
    for ((taskId, triggerAt) in scheduled) {
        val stillWanted = desiredById[taskId]?.remindAtEpochMs == triggerAt && triggerAt > nowMs
        // 改期的任务已经产出 Schedule（按请求码覆盖），不能再补 Cancel 把刚排上的闹钟撤掉
        val rescheduled = changes.any { it is AlarmChange.Schedule && it.reminder.taskId == taskId }
        if (!stillWanted && !rescheduled) changes += AlarmChange.Cancel(taskId)
    }
    return changes
}

/** 开机重排：快照里未来的提醒原样排回，已过期的剔除（返回仍有效的快照项） */
fun remindersToRescheduleAfterBoot(
    snapshot: List<ReminderSnapshotItem>,
    nowMs: Long,
): List<ReminderSnapshotItem> = snapshot.filter { it.remindAtEpochMs > nowMs }

// ---- 快照序列化（DataStore 里存一段 JSON 数组） ----

private val snapshotJson = Json { ignoreUnknownKeys = true }

fun serializeReminderSnapshot(items: List<ReminderSnapshotItem>): String =
    snapshotJson.encodeToString(kotlinx.serialization.builtins.ListSerializer(ReminderSnapshotItem.serializer()), items)

fun deserializeReminderSnapshot(text: String): List<ReminderSnapshotItem> =
    runCatching {
        snapshotJson.decodeFromString(
            kotlinx.serialization.builtins.ListSerializer(ReminderSnapshotItem.serializer()),
            text,
        )
    }.getOrDefault(emptyList())

/** ISO-8601 带时区时间（契约 date-time）→ 毫秒；解析失败返回 null（不排闹钟） */
fun parseIsoToEpochMs(iso: String?): Long? {
    if (iso.isNullOrBlank()) return null
    return runCatching { OffsetDateTime.parse(iso).toInstant().toEpochMilli() }.getOrNull()
}

/** 待办任务 → 期望提醒（无 remind_at、已完成的任务不产生提醒） */
fun plannedReminderOf(
    taskId: String,
    title: String,
    notes: String,
    remindAtIso: String?,
    status: String,
    conversationId: String? = null,
): PlannedReminder? {
    if (status != "pending") return null
    val epochMs = parseIsoToEpochMs(remindAtIso) ?: return null
    return PlannedReminder(
        taskId = taskId,
        title = title,
        notes = notes,
        remindAtEpochMs = epochMs,
        conversationId = conversationId,
    )
}
