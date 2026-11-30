package com.poachedegg.agentmate.widgets

import android.content.Context
import androidx.hilt.work.HiltWorker
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.NetworkType
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import dagger.assisted.Assisted
import dagger.assisted.AssistedInject
import dagger.hilt.android.qualifiers.ApplicationContext
import java.util.concurrent.TimeUnit
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 待办小组件的周期后台刷新：沿用工程的 WorkManager 后台调度框架，
 * 联网时每 30 分钟一次（≥30 分钟，尊重系统省电策略）。
 * 未登录时 Worker 不发请求，只把小组件置为未登录态（幂等、无网络开销）；
 * 令牌失效（401/403-15201）在网关里静默处理，绝不触发登出逻辑。
 */
@HiltWorker
class WidgetTodoRefreshWorker @AssistedInject constructor(
    @Assisted appContext: Context,
    @Assisted params: WorkerParameters,
    private val refresher: WidgetTodoRefresher,
) : CoroutineWorker(appContext, params) {

    override suspend fun doWork(): Result {
        refresher.refreshNow()
        return Result.success()
    }
}

/** 周期任务的登记入口：登录态建立后登记（幂等 KEEP），与通知补拉同一套模式 */
@Singleton
class WidgetTodoScheduler @Inject constructor(
    @ApplicationContext private val context: Context,
) {
    fun ensurePeriodic() {
        WorkManager.getInstance(context).enqueueUniquePeriodicWork(
            PERIODIC_WORK_NAME,
            ExistingPeriodicWorkPolicy.KEEP,
            PeriodicWorkRequestBuilder<WidgetTodoRefreshWorker>(PERIOD_INTERVAL_MINUTES, TimeUnit.MINUTES)
                .setConstraints(
                    Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build(),
                )
                .build(),
        )
    }

    /** 取消周期刷新（最后一个待办小组件被移除 / 登出） */
    fun cancel() {
        WorkManager.getInstance(context).cancelUniqueWork(PERIODIC_WORK_NAME)
    }

    private companion object {
        const val PERIODIC_WORK_NAME = "agentmate.todo_widget_refresh"
        const val PERIOD_INTERVAL_MINUTES = 30L
    }
}

/**
 * 应用内待办变化 → 小组件刷新信号（接口隔离：TodoViewModel 依赖抽象，
 * 单测注入空实现）。
 */
interface TodoWidgetChangeSignal {
    fun notifyTodoChanged()

    companion object {
        /** 测试与无需刷新的场合用 */
        val NONE: TodoWidgetChangeSignal = object : TodoWidgetChangeSignal {
            override fun notifyTodoChanged() = Unit
        }
    }
}

/** 生产实现：直接驱动刷新器后台拉取重绘（应用在前台发生增删改完成时必然存活） */
@Singleton
class DirectTodoWidgetChangeSignal @Inject constructor(
    private val refresher: WidgetTodoRefresher,
) : TodoWidgetChangeSignal {
    override fun notifyTodoChanged() = refresher.refreshInBackground()
}
