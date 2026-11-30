package com.poachedegg.agentmate.widgets

import android.appwidget.AppWidgetManager
import android.content.Context
import android.content.Intent
import android.view.View
import android.widget.RemoteViews
import android.widget.RemoteViewsService
import com.poachedegg.agentmate.R
import dagger.hilt.android.AndroidEntryPoint
import javax.inject.Inject

/**
 * 待办小组件的列表数据源：只读本地快照逐行渲染（网络刷新由刷新器负责），
 * 并按对应小组件实例的实际高度截取可视条数（超出的条数由底部「还有 N 项」承接）。
 * 行内两个点击目标都走行模板 + fillIn，由 [WidgetTodoActionActivity] 承接。
 * 登录态只影响 Provider 的正文形态（列表整体隐藏），这里始终按快照出数据。
 */
@AndroidEntryPoint
class WidgetTodoListService : RemoteViewsService() {

    @Inject
    lateinit var snapshotStore: WidgetTodoSnapshotStore

    override fun onGetViewFactory(intent: Intent): RemoteViewsFactory {
        val appWidgetId = intent.getIntExtra(
            AppWidgetManager.EXTRA_APPWIDGET_ID,
            AppWidgetManager.INVALID_APPWIDGET_ID,
        )
        return TodoWidgetFactory(applicationContext, snapshotStore, appWidgetId)
    }
}

/** 行工厂：快照 → 行 RemoteViews；空快照返回 0 行（空态由 Provider 的整块视图呈现） */
private class TodoWidgetFactory(
    private val context: Context,
    private val snapshotStore: WidgetTodoSnapshotStore,
    private val appWidgetId: Int,
) : RemoteViewsService.RemoteViewsFactory {

    private var entries: List<WidgetTodoEntry> = emptyList()
    private var showTimeColumn: Boolean = true

    override fun onCreate() = refreshEntries()

    override fun onDataSetChanged() = refreshEntries()

    override fun onDestroy() = Unit

    override fun getCount(): Int = entries.size

    override fun getViewAt(position: Int): RemoteViews {
        val entry = entries.getOrNull(position) ?: return RemoteViews(
            context.packageName,
            R.layout.widget_todo_item,
        )
        val views = RemoteViews(context.packageName, R.layout.widget_todo_item)
        views.setTextViewText(R.id.widget_todo_item_open_target, entry.title)
        // 生效时间（提醒时间 ?: 截止时间）小字；两者皆无或小组件宽度偏窄时隐藏（避免挤掉标题）
        if (!showTimeColumn || entry.timeText == null) {
            views.setViewVisibility(R.id.widget_todo_item_time, View.GONE)
        } else {
            views.setViewVisibility(R.id.widget_todo_item_time, View.VISIBLE)
            views.setTextViewText(R.id.widget_todo_item_time, entry.timeText)
        }
        // 乐观完成中的行本地置灰（失败由刷新器回滚重绘）
        views.setViewVisibility(R.id.widget_todo_item_check_off, if (entry.done) View.GONE else View.VISIBLE)
        views.setViewVisibility(R.id.widget_todo_item_check_on, if (entry.done) View.VISIBLE else View.GONE)
        views.setInt(
            R.id.widget_todo_item_open_target,
            "setTextColor",
            context.getColor(if (entry.done) R.color.widget_on_surface_disabled else R.color.widget_on_surface),
        )
        // 勾选框的无障碍描述随状态变（置灰后仍能读出「已完成」）
        views.setContentDescription(
            R.id.widget_todo_item_check_target,
            context.getString(
                if (entry.done) R.string.widget_todo_item_check_done_cd else R.string.widget_todo_item_check_cd,
            ),
        )
        // 勾选框：fillIn 补动词与任务 id，经行模板（中转 Activity）执行乐观
        // 状态机——集合条目上不能用 setOnClickPendingIntent（框架硬规则）
        views.setOnClickFillInIntent(
            R.id.widget_todo_item_check_target,
            Intent().apply {
                putExtra(WidgetTodoRefresher.EXTRA_ROW_VERB, WidgetTodoRefresher.VERB_COMPLETE)
                putExtra(WidgetTodoRefresher.EXTRA_TASK_ID, entry.id)
            },
        )
        // 条目文字：activity 模板必须配合每个条目视图的 fillIn 才生效（B2）——
        // fillIn 带动词与任务 id，与模板里的 nonce / 落点合并后由 MainActivity
        // 按 APP_ENTRY 统一口径进待办页（标题本身交给读屏朗读）
        views.setOnClickFillInIntent(
            R.id.widget_todo_item_open_target,
            Intent().apply {
                putExtra(WidgetTodoRefresher.EXTRA_ROW_VERB, WidgetTodoRefresher.VERB_OPEN)
                putExtra(WidgetTodoRefresher.EXTRA_TASK_ID, entry.id)
            },
        )
        return views
    }

    override fun getLoadingView(): RemoteViews? = null

    override fun getViewTypeCount(): Int = 1

    override fun getItemId(position: Int): Long =
        entries.getOrNull(position)?.id?.hashCode()?.toLong() ?: position.toLong()

    override fun hasStableIds(): Boolean = true

    private fun refreshEntries() {
        // 登录态只在 Provider 的正文形态里判（未登录时列表整体隐藏）；
        // 这里照常出数据，避免登录态瞬变时列表闪空；按当前小组件宽高截断可视条数与时间列
        val all = snapshotStore.readSync().entries
        if (appWidgetId == AppWidgetManager.INVALID_APPWIDGET_ID) {
            showTimeColumn = true
            entries = all
        } else {
            val options = AppWidgetManager.getInstance(context)?.getAppWidgetOptions(appWidgetId)
            val (widthDp, heightDp) = if (options != null) widgetSizeDp(context, options) else (0 to 0)
            showTimeColumn = todoRowShowsTime(widthDp)
            val budget = todoLayoutBudget(heightDp, all.size)
            entries = all.take(budget.visibleRows)
        }
    }
}
