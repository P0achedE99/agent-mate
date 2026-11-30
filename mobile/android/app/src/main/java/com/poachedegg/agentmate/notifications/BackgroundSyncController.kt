package com.poachedegg.agentmate.notifications

import android.content.Context
import androidx.work.Constraints
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import dagger.hilt.android.qualifiers.ApplicationContext
import java.util.concurrent.TimeUnit
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 后台补拉的控制面（接口隔离：ViewModel / 接收器依赖抽象，JVM 测试注入桩）：
 * - 登录（含启动恢复成功）后登记周期任务：联网时每 15 分钟一次（系统最小间隔）
 * - 提醒闹钟到点后 kickOnce 加急一次，让服务端消息尽快补上
 * - 退出登录 / 设备被下线时取消
 */
interface BackgroundSyncController {
    fun ensurePeriodic()

    fun kickOnce()

    fun cancel()
}

@Singleton
class WorkManagerBackgroundSync @Inject constructor(
    @ApplicationContext private val context: Context,
) : BackgroundSyncController {

    override fun ensurePeriodic() {
        workManager().enqueueUniquePeriodicWork(
            PERIODIC_WORK_NAME,
            ExistingPeriodicWorkPolicy.KEEP,
            PeriodicWorkRequestBuilder<NotificationPullWorker>(PERIOD_INTERVAL_MINUTES, TimeUnit.MINUTES)
                .setConstraints(
                    Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build(),
                )
                .build(),
        )
    }

    override fun kickOnce() {
        workManager().enqueueUniqueWork(
            ONCE_WORK_NAME,
            ExistingWorkPolicy.REPLACE,
            OneTimeWorkRequestBuilder<NotificationPullWorker>()
                .setConstraints(
                    Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build(),
                )
                .build(),
        )
    }

    override fun cancel() {
        workManager().cancelUniqueWork(PERIODIC_WORK_NAME)
        workManager().cancelUniqueWork(ONCE_WORK_NAME)
    }

    private fun workManager(): WorkManager = WorkManager.getInstance(context)

    private companion object {
        const val PERIODIC_WORK_NAME = "agentmate.notification_pull"
        const val ONCE_WORK_NAME = "agentmate.notification_pull_once"
        const val PERIOD_INTERVAL_MINUTES = 15L
    }
}
