package com.poachedegg.agentmate.widgets

import android.appwidget.AppWidgetManager
import android.appwidget.AppWidgetProvider
import android.content.ComponentName
import android.content.Context
import android.os.Bundle
import android.util.Log
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import javax.inject.Inject

/**
 * 「待办」桌面小组件（2×2 到 4×4，横纵可调）的 Provider。
 * - APPWIDGET_UPDATE（添加 / 系统重排 / 重新添加）：重新登记周期后台刷新
 *   （onDisabled 取消过，必须在这里补回），先按本地快照立即出图，再后台拉新；
 *   渲染挪到 IO、广播窗口只到出图为止，网络刷新跑在刷新器自己的协程上；
 * - 行内点击（勾选完成 / 打开待办页）不在这里处理：集合（ListView）条目视图
 *   上不支持 setOnClickPendingIntent（框架硬规则，会被丢弃并打 RemoteViews
 *   警告），两个动作都走行模板 + fillIn，由不显示界面的
 *   [WidgetTodoActionActivity] 承接。
 *
 * 注意：不要重写 onReceive——@AndroidEntryPoint 生成的基类在它的 onReceive
 * 里完成 inject() 并分发系统动作（B1：子类重写且不先调 super 会绕过注入）。
 */
@AndroidEntryPoint
class WidgetTodoProvider : AppWidgetProvider() {

    @Inject
    lateinit var refresher: WidgetTodoRefresher

    @Inject
    lateinit var scheduler: WidgetTodoScheduler

    override fun onUpdate(context: Context, manager: AppWidgetManager, appWidgetIds: IntArray) {
        // 重新添加（此前 onDisabled 取消过）也要恢复周期任务（幂等 KEEP）
        scheduler.ensurePeriodic()
        renderAsync()
        refresher.refreshInBackground()
    }

    override fun onAppWidgetOptionsChanged(
        context: Context,
        manager: AppWidgetManager,
        appWidgetId: Int,
        newOptions: Bundle,
    ) {
        // 拖拽改尺寸后按新高度重算可视行数与「还有 N 项」（不重拉网络）
        renderAsync()
    }

    private fun renderAsync() {
        val pendingResult = goAsync()
        CoroutineScope(SupervisorJob() + Dispatchers.IO).launch {
            try {
                refresher.render()
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (e: Exception) {
                // 渲染尽力而为，但不无声吞掉：留一条不含敏感信息的现场
                Log.w(TAG, "todo widget render failed", e)
            } finally {
                pendingResult.finish()
            }
        }
    }

    override fun onDisabled(context: Context) {
        // 最后一个待办小组件被移除：取消周期后台刷新，不再白跑
        scheduler.cancel()
    }

    private companion object {
        private const val TAG = "WidgetTodo"
    }
}

/** 当前添加的全部待办小组件 id（无则空数组） */
internal fun todoWidgetIds(context: Context): IntArray =
    AppWidgetManager.getInstance(context)
        ?.getAppWidgetIds(ComponentName(context, WidgetTodoProvider::class.java))
        ?: IntArray(0)
