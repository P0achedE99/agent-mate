package com.poachedegg.agentmate.notifications

import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow

/**
 * 通知相关抽象的 JVM 测试桩（无 Android 依赖）：系统通知器记录调用，
 * 权限与快照存储用内存状态流模拟 DataStore。
 */

/** 记录调用的假系统通知器 */
open class FakeSystemNotifier : SystemNotifier {
    val shown = mutableListOf<SystemNotificationRequest>()
    val reminders = mutableListOf<SystemNotificationRequest>()

    override fun show(request: SystemNotificationRequest) {
        shown += request
    }

    override fun showReminder(request: SystemNotificationRequest) {
        reminders += request
    }
}

/** 内存版权限引导存储 */
class FakeGateStore : NotificationGateStore {
    private val _declined = MutableStateFlow(false)
    override val permissionDeclined: Flow<Boolean> = _declined

    override suspend fun markPermissionDeclined() {
        _declined.value = true
    }
}

/** 内存版提醒快照存储（seed 造「有待时间的待办」场景） */
class FakeSnapshotStore : ReminderSnapshotStore {
    private val _snapshot = MutableStateFlow<List<ReminderSnapshotItem>>(emptyList())
    override val snapshot: Flow<List<ReminderSnapshotItem>> = _snapshot

    override suspend fun replace(items: List<ReminderSnapshotItem>) {
        _snapshot.value = items
    }

    fun seed(count: Int) {
        _snapshot.value = (1..count).map {
            ReminderSnapshotItem(
                taskId = "task-$it",
                title = "任务$it",
                notes = "",
                remindAtEpochMs = 4_000_000_000_000L,
            )
        }
    }
}

/** 固定精确闹钟能力的桩 */
class FakeExactAlarm(private val can: Boolean) : ExactAlarmCapability {
    override fun canScheduleExactAlarms(): Boolean = can
}
