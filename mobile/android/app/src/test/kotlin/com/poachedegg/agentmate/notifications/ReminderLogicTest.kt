package com.poachedegg.agentmate.notifications

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 提醒闹钟的本地对账（N7 重点用例）：新增 / 变更 / 取消 / 已过期 / 开机重排，
 * 以及快照序列化的往返与坏数据兜底。
 */
class ReminderLogicTest {

    private val NOW = 1_000_000L

    private fun reminder(
        taskId: String,
        triggerAt: Long,
        title: String = "任务$taskId",
        notes: String = "",
    ) = PlannedReminder(
        taskId = taskId,
        title = title,
        notes = notes,
        remindAtEpochMs = triggerAt,
    )

    // ---- 对账 diff ----

    @Test
    fun `新增提醒排上`() {
        val changes = reconcileReminders(
            desired = listOf(reminder("t1", NOW + 60_000)),
            scheduled = emptyMap(),
            nowMs = NOW,
            canScheduleExact = true,
        )
        assertEquals(listOf(AlarmChange.Schedule(reminder("t1", NOW + 60_000))), changes)
    }

    @Test
    fun `变更触发时间重排且不产生取消`() {
        val changes = reconcileReminders(
            desired = listOf(reminder("t1", NOW + 120_000)),
            scheduled = mapOf("t1" to NOW + 60_000),
            nowMs = NOW,
            canScheduleExact = true,
        )
        assertEquals(listOf(AlarmChange.Schedule(reminder("t1", NOW + 120_000))), changes)
    }

    @Test
    fun `触发时间没变不重复排`() {
        val changes = reconcileReminders(
            desired = listOf(reminder("t1", NOW + 60_000)),
            scheduled = mapOf("t1" to NOW + 60_000),
            nowMs = NOW,
            canScheduleExact = true,
        )
        assertTrue(changes.isEmpty())
    }

    @Test
    fun `完成或删除的取消闹钟`() {
        val changes = reconcileReminders(
            desired = emptyList(),
            scheduled = mapOf("t1" to NOW + 60_000, "t2" to NOW + 120_000),
            nowMs = NOW,
            canScheduleExact = true,
        )
        assertEquals(
            setOf(AlarmChange.Cancel("t1"), AlarmChange.Cancel("t2")),
            changes.toSet(),
        )
    }

    @Test
    fun `提醒被推迟清空后取消闹钟`() {
        // 任务还在但 remind_at 被清掉：desired 里不再有它；t2 是另一条新提醒
        val changes = reconcileReminders(
            desired = listOf(reminder("t2", NOW + 60_000)),
            scheduled = mapOf("t1" to NOW + 30_000),
            nowMs = NOW,
            canScheduleExact = true,
        )
        assertEquals(
            setOf(AlarmChange.Schedule(reminder("t2", NOW + 60_000)), AlarmChange.Cancel("t1")),
            changes.toSet(),
        )
    }

    @Test
    fun `期望里已过期的提醒不排`() {
        val changes = reconcileReminders(
            desired = listOf(reminder("t1", NOW - 1)),
            scheduled = emptyMap(),
            nowMs = NOW,
            canScheduleExact = true,
        )
        assertTrue(changes.isEmpty())
    }

    @Test
    fun `本地排着但已过期的取消`() {
        val changes = reconcileReminders(
            desired = emptyList(),
            scheduled = mapOf("t1" to NOW - 1),
            nowMs = NOW,
            canScheduleExact = true,
        )
        assertEquals(listOf(AlarmChange.Cancel("t1")), changes)
    }

    @Test
    fun `对账与精确闹钟权限无关`() {
        val desired = listOf(reminder("t1", NOW + 60_000))
        val withExact = reconcileReminders(desired, emptyMap(), NOW, canScheduleExact = true)
        val withoutExact = reconcileReminders(desired, emptyMap(), NOW, canScheduleExact = false)
        assertEquals(withExact, withoutExact)
    }

    // ---- 开机重排 ----

    @Test
    fun `开机重排保留未来的剔除已过期的`() {
        val snapshot = listOf(
            ReminderSnapshotItem("t1", "一", "", NOW + 60_000),
            ReminderSnapshotItem("t2", "二", "", NOW - 60_000),
        )
        val rescheduled = remindersToRescheduleAfterBoot(snapshot, NOW)
        assertEquals(listOf(ReminderSnapshotItem("t1", "一", "", NOW + 60_000)), rescheduled)
    }

    // ---- 快照序列化 ----

    @Test
    fun `快照序列化往返`() {
        val items = listOf(
            ReminderSnapshotItem("t1", "交报告", "记得附上附录", NOW + 60_000, conversationId = "conv-1"),
            ReminderSnapshotItem("t2", "开会", "", NOW + 120_000),
        )
        val restored = deserializeReminderSnapshot(serializeReminderSnapshot(items))
        assertEquals(items, restored)
    }

    @Test
    fun `空快照序列化往返`() {
        assertEquals(emptyList<ReminderSnapshotItem>(), deserializeReminderSnapshot(serializeReminderSnapshot(emptyList())))
    }

    @Test
    fun `坏数据解析回空集不抛错`() {
        assertEquals(emptyList<ReminderSnapshotItem>(), deserializeReminderSnapshot("not-json"))
        assertEquals(emptyList<ReminderSnapshotItem>(), deserializeReminderSnapshot(""))
    }

    @Test
    fun `快照只含任务字段不含其它用户数据`() {
        val json = serializeReminderSnapshot(
            listOf(ReminderSnapshotItem("t1", "标题", "备注", 42L)),
        )
        assertTrue(json.contains("t1"))
        assertTrue(json.contains("标题"))
        assertTrue(!json.contains("status"))
        assertTrue(!json.contains("user"))
    }

    // ---- 时间解析 ----

    @Test
    fun `ISO带时区时间解析为毫秒`() {
        assertEquals(0L, parseIsoToEpochMs("1970-01-01T08:00:00+08:00"))
        val parsed = parseIsoToEpochMs("2026-01-02T09:30:00+08:00")
        assertTrue(parsed != null && parsed > 0)
    }

    @Test
    fun `空或坏时间返回null`() {
        assertNull(parseIsoToEpochMs(null))
        assertNull(parseIsoToEpochMs(""))
        assertNull(parseIsoToEpochMs("not-a-time"))
    }

    // ---- 任务 → 期望提醒 ----

    @Test
    fun `未完成且有提醒时间的任务产生提醒`() {
        val planned = plannedReminderOf(
            taskId = "t1",
            title = "交报告",
            notes = "备注",
            remindAtIso = "2026-01-02T09:30:00+08:00",
            status = "pending",
        )
        assertTrue(planned != null)
        assertEquals("t1", planned!!.taskId)
        assertEquals("交报告", planned.title)
    }

    @Test
    fun `已完成或无提醒时间的任务不产生提醒`() {
        assertNull(plannedReminderOf("t1", "标题", "", "2026-01-02T09:30:00+08:00", status = "done"))
        assertNull(plannedReminderOf("t2", "标题", "", remindAtIso = null, status = "pending"))
        assertNull(plannedReminderOf("t3", "标题", "", "bad-time", status = "pending"))
    }
}
