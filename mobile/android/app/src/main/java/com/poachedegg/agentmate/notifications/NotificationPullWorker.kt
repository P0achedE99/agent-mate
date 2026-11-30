package com.poachedegg.agentmate.notifications

import android.content.Context
import androidx.hilt.work.HiltWorker
import androidx.work.CoroutineWorker
import androidx.work.WorkerParameters
import com.poachedegg.agentmate.data.repository.InboxRepository
import com.poachedegg.agentmate.data.repository.NotificationRepository
import com.poachedegg.agentmate.data.repository.TodoRepository
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import dagger.assisted.Assisted
import dagger.assisted.AssistedInject

/**
 * 后台补拉（N7）：联网时每 15 分钟一次（登录后登记，退出登录取消）。
 * 1. 拉一次未读通知（unread_only），本地没见过的新通知发成系统通知（前台在线时
 *    同步通道通常已弹过横幅，这里只补后台漏掉的），并回填未读角标；
 * 2. 刷新提醒闹钟的对账：拉一次未完成的待办，把「未完成且 remind_at 在未来」的
 *    任务与本地已排闹钟对账，同时更新开机重排用的快照。
 */
@HiltWorker
class NotificationPullWorker @AssistedInject constructor(
    @Assisted appContext: Context,
    @Assisted params: WorkerParameters,
    private val notificationRepository: NotificationRepository,
    private val inboxRepository: InboxRepository,
    private val todoRepository: TodoRepository,
    private val seenStore: NotificationSeenStore,
    private val systemNotifier: SystemNotifier,
    private val foregroundTracker: ForegroundTracker,
    private val notificationCenter: NotificationCenter,
    private val coordinator: ReminderAlarmCoordinator,
) : CoroutineWorker(appContext, params) {

    override suspend fun doWork(): Result {
        // 两个环节互不拖累：通知拉取失败不影响闹钟对账，反之亦然
        runCatching { pullNotifications() }
        runCatching { reconcileReminders() }
        return Result.success()
    }

    private suspend fun pullNotifications() {
        // 只拉未读：本地没见过的新通知才补发系统通知；已读的不重复打扰
        val page = notificationRepository.list(unreadOnly = true, page = 1, pageSize = PULL_PAGE_SIZE)
            .getOrNull() ?: return
        val (unseen, seenUpdate) = loadUnseenNotifications(seenStore, page.items)
        if (!foregroundTracker.isForeground) {
            unseen.forEach { systemNotifier.show(systemRequestOf(it)) }
        }
        seenStore.record(seenUpdate.ids, seenUpdate.lastCreatedAt)
        // 角标统一走收件箱摘要口径（收件箱内未归档未读），与收件箱页 / 抽屉 / 铃铛一致；
        // 拉不到摘要就维持本地口径，不打扰
        inboxRepository.summary().onSuccess { summary ->
            notificationCenter.setUnreadCount(summary.unread)
        }
    }

    private suspend fun reconcileReminders() {
        val desired = mutableListOf<PlannedReminder>()
        var page = 1
        while (page <= TASK_PAGE_LIMIT) {
            val taskPage = todoRepository.list(status = TaskStatus.PENDING.wire, page = page, pageSize = TASK_PAGE_SIZE)
                .getOrNull() ?: break
            taskPage.items.forEach { task ->
                plannedReminderOf(
                    taskId = task.id,
                    title = task.title,
                    notes = task.notes,
                    remindAtIso = task.remindAt,
                    status = task.status.wire,
                )?.let { desired.add(it) }
            }
            val loaded = page * TASK_PAGE_SIZE
            if (taskPage.items.size < TASK_PAGE_SIZE || loaded >= taskPage.total) break
            page += 1
        }
        coordinator.reconcile(desired, System.currentTimeMillis())
    }

    private companion object {
        const val PULL_PAGE_SIZE = 50
        const val TASK_PAGE_SIZE = 100
        const val TASK_PAGE_LIMIT = 3
    }
}
