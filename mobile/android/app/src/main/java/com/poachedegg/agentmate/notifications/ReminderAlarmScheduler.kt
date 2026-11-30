package com.poachedegg.agentmate.notifications

import android.app.AlarmManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.os.Build
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.flow.first
import javax.inject.Inject
import javax.inject.Singleton

/** 精确闹钟能力（接口隔离：JVM 单测注入桩，不构造真实 AlarmManager） */
interface ExactAlarmCapability {
    /** Android 12+ 需 SCHEDULE_EXACT_ALARM 授权；未授权时退回非精确闹钟（可能延迟几分钟） */
    fun canScheduleExactAlarms(): Boolean
}

@Singleton
class AndroidExactAlarmCapability @Inject constructor(
    @ApplicationContext private val context: Context,
) : ExactAlarmCapability {
    override fun canScheduleExactAlarms(): Boolean {
        val manager = context.getSystemService(Context.ALARM_SERVICE) as? AlarmManager ?: return false
        return Build.VERSION.SDK_INT < Build.VERSION_CODES.S || manager.canScheduleExactAlarms()
    }
}

/** 提醒闹钟的排 / 取抽象（接口隔离，便于单测记录调用） */
interface ReminderAlarmScheduler {
    fun schedule(reminder: PlannedReminder)

    fun cancel(taskId: String)
}

/**
 * AlarmManager 实现：setExactAndAllowWhileIdle（RTC_WAKEUP）保证到点一定弹；
 * 没有精确闹钟权限时退回 setAndAllowWhileIdle（非精确，可能延迟几分钟）。
 * 请求码用任务 id 的稳定哈希，同一任务的改期天然覆盖。
 */
@Singleton
class AndroidReminderAlarmScheduler @Inject constructor(
    @ApplicationContext private val context: Context,
    private val exactAlarmCapability: ExactAlarmCapability,
) : ReminderAlarmScheduler {

    override fun schedule(reminder: PlannedReminder) {
        val manager = alarmManager() ?: return
        val pendingIntent = alarmPendingIntent(reminder)
        val triggerAtMs = reminder.remindAtEpochMs
        if (exactAlarmCapability.canScheduleExactAlarms()) {
            manager.setExactAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, triggerAtMs, pendingIntent)
        } else {
            manager.setAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, triggerAtMs, pendingIntent)
        }
    }

    override fun cancel(taskId: String) {
        val manager = alarmManager() ?: return
        manager.cancel(alarmPendingIntent(taskId = taskId))
    }

    private fun alarmManager(): AlarmManager? =
        context.getSystemService(Context.ALARM_SERVICE) as? AlarmManager

    private fun alarmPendingIntent(reminder: PlannedReminder? = null, taskId: String? = null): PendingIntent {
        val intent = Intent(context, ReminderAlarmReceiver::class.java).apply {
            action = ReminderAlarmReceiver.ACTION_REMINDER_ALARM
            if (reminder != null) {
                putExtra(ReminderAlarmReceiver.EXTRA_TASK_ID, reminder.taskId)
                putExtra(ReminderAlarmReceiver.EXTRA_TITLE, reminder.title)
                putExtra(ReminderAlarmReceiver.EXTRA_NOTES, reminder.notes)
                reminder.conversationId?.let { putExtra(ReminderAlarmReceiver.EXTRA_CONVERSATION_ID, it) }
            } else {
                // 取消只需要请求码对得上；带上任务 id 保持 extras 一致
                putExtra(ReminderAlarmReceiver.EXTRA_TASK_ID, taskId)
            }
        }
        val requestCode = stableRequestCode(reminder?.taskId ?: taskId.orEmpty())
        return PendingIntent.getBroadcast(
            context,
            requestCode,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }
}

/** 闹钟对账协调器：diff 出变更并落到调度器与快照（快照是本地已排闹钟的持久镜像） */
@Singleton
class ReminderAlarmCoordinator @Inject constructor(
    private val scheduler: ReminderAlarmScheduler,
    private val snapshotStore: ReminderSnapshotStore,
    private val exactAlarmCapability: ExactAlarmCapability,
) {
    /** 用期望集合对账：新排 / 改期 / 取消，然后快照整体替换为有效集合 */
    suspend fun reconcile(desired: List<PlannedReminder>, nowMs: Long) {
        val scheduled = snapshotStore.snapshot.first().associate { it.taskId to it.remindAtEpochMs }
        val canExact = exactAlarmCapability.canScheduleExactAlarms()
        val effective = desired.filter { it.remindAtEpochMs > nowMs }
        for (change in reconcileReminders(effective, scheduled, nowMs, canExact)) {
            when (change) {
                is AlarmChange.Schedule -> scheduler.schedule(change.reminder)
                is AlarmChange.Cancel -> scheduler.cancel(change.taskId)
            }
        }
        snapshotStore.replace(effective.map { it.toSnapshotItem() })
    }

    /** 开机重排：按本地快照原样排回（AlarmManager 的闹钟不跨重启），已过期的剔除 */
    suspend fun rescheduleAfterBoot(nowMs: Long) {
        val stillValid = remindersToRescheduleAfterBoot(snapshotStore.snapshot.first(), nowMs)
        stillValid.forEach { scheduler.schedule(it.toPlannedReminder()) }
        snapshotStore.replace(stillValid)
    }

    /** 登出清理：撤销全部本地闹钟与快照（快照不含用户数据，但也不该跨账号复用） */
    suspend fun clearAll() {
        snapshotStore.snapshot.first().forEach { scheduler.cancel(it.taskId) }
        snapshotStore.replace(emptyList())
    }

    private fun PlannedReminder.toSnapshotItem() = ReminderSnapshotItem(
        taskId = taskId,
        title = title,
        notes = notes,
        remindAtEpochMs = remindAtEpochMs,
        conversationId = conversationId,
    )

    private fun ReminderSnapshotItem.toPlannedReminder() = PlannedReminder(
        taskId = taskId,
        title = title,
        notes = notes,
        remindAtEpochMs = remindAtEpochMs,
        conversationId = conversationId,
    )
}
