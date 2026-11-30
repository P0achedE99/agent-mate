package com.poachedegg.agentmate.widgets

import android.app.PendingIntent
import android.appwidget.AppWidgetManager
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.util.Log
import android.view.View
import android.widget.RemoteViews
import com.poachedegg.agentmate.MainActivity
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.di.IoDispatcher
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ACTION
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_ID
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_NONCE
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ID_TODO
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ID_TODO_CREATE
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineExceptionHandler
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeout
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 待办小组件的 Android 壳：重绘（RemoteViews）、令牌流观察与入口绑定。
 * 编排逻辑都在 [WidgetTodoCoordinator]（无 Android 依赖，JVM 单测覆盖）。
 *
 * - 令牌流观察：构造后先真读一次磁盘令牌作为基线——state 的初始 null 只说明
 *   「还没人读过」，不能当成已登出（M1）；基线为 null（真未登录）顺手清掉
 *   上一账号残留快照。登出清快照并重绘、登录立即后台刷新、轮换清失效提示。
 * - 重绘串行化：渲染请求进单消费者通道（CONFLATED，最新者胜、按序执行），
 *   「缓存先出图」与「网络后重绘」不会乱序互相覆盖。
 * - 渲染与后台任务自吞异常（密钥库损坏等环境异常不崩进程），失败只打一条
 *   不含敏感信息的日志。
 */
@Singleton
class WidgetTodoRefresher @Inject constructor(
    @ApplicationContext private val context: Context,
    private val coordinator: WidgetTodoCoordinator,
    private val tokenStore: TokenStore,
    private val voiceNoteCache: WidgetVoiceNoteCache,
    @IoDispatcher io: CoroutineDispatcher,
) {
    private val scope = CoroutineScope(
        SupervisorJob() + io + CoroutineExceptionHandler { _, e ->
            Log.w(TAG, "widget background task failed", e)
        },
    )

    /** 重绘请求通道：单消费者按序执行（CONFLATED 合并中间态，最新者胜） */
    private val renderRequests = Channel<Int>(capacity = Channel.CONFLATED)

    init {
        scope.launch {
            // 渲染消费者：按提交顺序串行重绘
            for (request in renderRequests) renderInternal()
        }
        scope.launch {
            // 基线：真读一次磁盘令牌（M1）
            val baseline = runCatching { tokenStore.read() }.getOrNull()
            if (baseline == null) {
                coordinator.onSignedOut()
                voiceNoteCache.clear()
            }
            var previous: String? = baseline?.refreshToken
            tokenStore.state
                .map { it?.refreshToken }
                .collect { token ->
                    when {
                        token == null && previous != null -> {
                            coordinator.onSignedOut()
                            voiceNoteCache.clear()
                            render()
                        }
                        token != null && previous == null -> {
                            // 登录成功：立即后台刷新一次（不等 30 分钟周期）
                            coordinator.onSessionTokensChanged()
                            refreshInBackground()
                        }
                        else -> {
                            // 同会话轮换 / 基线重放：旧失效提示不再适用
                            coordinator.onSessionTokensChanged()
                            render()
                        }
                    }
                    previous = token
                }
        }
    }

    /** 应用回到前台（MainActivity.onResume）：先用缓存出图，再后台拉新数据 */
    fun onAppResumed() {
        render()
        refreshInBackground()
    }

    /** 应用内待办变化 / 周期 Worker / 登录事件的入口：后台刷新并重绘 */
    fun refreshInBackground() {
        scope.launch {
            runCatching { coordinator.refreshNow() }
                .onFailure { Log.w(TAG, "todo widget refresh failed", it) }
            render()
        }
    }

    /** 一次性刷新（Worker 直接 await），完成后重绘 */
    suspend fun refreshNow() {
        runCatching { coordinator.refreshNow() }
            .onFailure { Log.w(TAG, "todo widget refresh failed", it) }
        render()
    }

    /** 完整链路的后台续跑（广播窗口超时后的交接）：置灰/完成 + 重拉 + 重绘 */
    fun completeInBackground(taskId: String) {
        scope.launch {
            runCatching { coordinator.complete(taskId) }
                .onFailure { Log.w(TAG, "todo widget complete failed", it) }
            render()
            refreshInBackground()
        }
    }

    /**
     * 勾选广播窗口内的执行（P2-2）：乐观置灰 + 完成请求限时完成，**重拉不放
     * 在窗口里**（窗口外统一后台刷新）。超时把完整链路交给刷新器自己的作用域
     * 续跑（幂等：已置灰的条目不重复置灰，网络请求照常发起），避免广播超时
     * 杀进程后行一直停在置灰态。
     */
    suspend fun completeInBroadcastWindow(taskId: String) {
        try {
            withTimeout(BROADCAST_COMPLETE_TIMEOUT_MS) { coordinator.complete(taskId) }
        } catch (e: CancellationException) {
            if (e !is kotlinx.coroutines.TimeoutCancellationException) throw e
            Log.w(TAG, "complete timed out in broadcast window, hand off to background")
            completeInBackground(taskId)
            return
        }
        render()
        refreshInBackground()
    }

    /** 提交一次重绘请求（串行按序执行；无小组件时渲染内部直接返回） */
    fun render() {
        renderRequests.trySend(0)
    }

    /** 渲染时的登录态：本地令牌存在且没有「这一会话已失效」的提示 */
    private fun loggedInNow(): Boolean {
        val tokens = runCatching {
            kotlinx.coroutines.runBlocking { tokenStore.read() }
        }.getOrNull() ?: return false
        return runCatching { !coordinator.loggedOutHintMatches(tokens.refreshToken) }.getOrDefault(true)
    }

    private fun renderInternal() {
        val manager = AppWidgetManager.getInstance(context) ?: return
        val ids = manager.getAppWidgetIds(ComponentName(context, WidgetTodoProvider::class.java))
        if (ids.isEmpty()) return
        val loggedIn = loggedInNow()
        val snapshot = coordinator.snapshot()
        val body = widgetTodoBody(loggedIn, snapshot)
        val pendingCount = if (loggedIn) pendingTodoCount(snapshot) else 0
        ids.forEach { id ->
            val (_, heightDp) = widgetSizeDp(context, manager.getAppWidgetOptions(id))
            val budget = todoLayoutBudget(heightDp, snapshot.entries.size)
            manager.updateAppWidget(
                id,
                buildRemoteViews(context, id, body, pendingCount, budget),
            )
        }
        // 列表数据与可视行数变了要让 RemoteViewsService 重查快照
        manager.notifyAppWidgetViewDataChanged(ids, R.id.widget_todo_list)
    }

    private fun buildRemoteViews(
        context: Context,
        appWidgetId: Int,
        body: WidgetTodoBody,
        pendingCount: Int,
        budget: TodoWidgetLayoutBudget,
    ): RemoteViews {
        val views = RemoteViews(context.packageName, R.layout.widget_todo)
        // 初始布局里的占位文案只在首次渲染前可见；渲染后由三态接管
        views.setViewVisibility(R.id.widget_todo_placeholder, View.GONE)
        views.setViewVisibility(R.id.widget_todo_list, if (body == WidgetTodoBody.ITEMS) View.VISIBLE else View.GONE)
        views.setViewVisibility(R.id.widget_todo_empty, if (body == WidgetTodoBody.EMPTY) View.VISIBLE else View.GONE)
        views.setViewVisibility(R.id.widget_todo_logged_out, if (body == WidgetTodoBody.LOGGED_OUT) View.VISIBLE else View.GONE)
        // 顶栏「新建」常驻所有尺寸与状态；未完成数量点与主色角标在有未完成条目时显示
        views.setViewVisibility(R.id.widget_todo_new, View.VISIBLE)
        val showCount = body == WidgetTodoBody.ITEMS && pendingCount > 0
        views.setViewVisibility(R.id.widget_todo_dot, if (showCount) View.VISIBLE else View.GONE)
        views.setViewVisibility(R.id.widget_todo_badge, if (showCount) View.VISIBLE else View.GONE)
        if (showCount) {
            views.setTextViewText(
                R.id.widget_todo_badge,
                if (pendingCount > 99) "99+" else pendingCount.toString(),
            )
        }
        // 放不下且高度足以预留底栏时显示「还有 N 项」，点击进待办页；
        // 矮高度只够一行时不放底栏（把完整行高留给条目，避免列表被压扁）
        val showMore = body == WidgetTodoBody.ITEMS && budget.showFooter && budget.overflowCount > 0
        views.setViewVisibility(R.id.widget_todo_more, if (showMore) View.VISIBLE else View.GONE)
        if (showMore) {
            views.setTextViewText(
                R.id.widget_todo_more,
                context.getString(R.string.widget_todo_more, budget.overflowCount),
            )
        }
        val openTodoIntent = entryPendingIntent(context, APP_ENTRY_ID_TODO, REQUEST_CODE_PLACEHOLDER)
        views.setOnClickPendingIntent(R.id.widget_todo_header_open, openTodoIntent)
        views.setOnClickPendingIntent(R.id.widget_todo_placeholder, openTodoIntent)
        views.setOnClickPendingIntent(R.id.widget_todo_empty, openTodoIntent)
        views.setOnClickPendingIntent(R.id.widget_todo_logged_out, openTodoIntent)
        views.setOnClickPendingIntent(R.id.widget_todo_more, openTodoIntent)
        // 顶栏「新建」进待办页并直接开新建表单（小组件专用落点，带入口防伪 nonce）
        views.setOnClickPendingIntent(
            R.id.widget_todo_new,
            entryPendingIntent(context, APP_ENTRY_ID_TODO_CREATE, REQUEST_CODE_NEW),
        )
        // 行点击共用一个 activity 模板（勾选与打开都走行 fillIn，见 ListService）
        views.setPendingIntentTemplate(R.id.widget_todo_list, rowTemplate(context))
        // 用唯一 data URI 区分每个小组件实例：RemoteViewsService 按 filterEquals 缓存工厂，
        // 不同尺寸的两个待办小组件各自按自己的高度截取可视条数
        val adapterIntent = Intent(context, WidgetTodoListService::class.java).apply {
            putExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, appWidgetId)
            data = Uri.parse("agentmate://widget/todo/$appWidgetId")
        }
        views.setRemoteAdapter(R.id.widget_todo_list, adapterIntent)
        return views
    }

    /** 待办页 / 新建表单的入口 PendingIntent（APP_ENTRY 统一口径，顶级页切换） */
    internal fun entryPendingIntent(context: Context, entryId: String, requestCode: Int): PendingIntent {
        val intent = Intent(context, MainActivity::class.java).apply {
            action = APP_ENTRY_ACTION
            putExtra(APP_ENTRY_EXTRA_ID, entryId)
            putExtra(APP_ENTRY_EXTRA_NONCE, WidgetEntryGuard.nonce(context))
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        return PendingIntent.getActivity(
            context,
            requestCode,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }

    /**
     * 列表行点击模板（P2-6/B1 收口）：集合条目视图不支持独立 PendingIntent，
     * 「打开」与「勾选完成」都由模板 + 行内 fillIn 承载，落点是不显示界面的
     * 中转 Activity（透明、不进栈，open 转 MainActivity、complete 转刷新器）。
     * fillIn 要合并 extras，模板必须 FLAG_MUTABLE；base intent 带防伪 nonce。
     */
    private fun rowTemplate(context: Context): PendingIntent {
        val intent = Intent(context, WidgetTodoActionActivity::class.java).apply {
            putExtra(APP_ENTRY_EXTRA_NONCE, WidgetEntryGuard.nonce(context))
        }
        return PendingIntent.getActivity(
            context,
            REQUEST_CODE_ROW,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_MUTABLE,
        )
    }

    companion object {
        private const val TAG = "WidgetTodo"
        private const val REQUEST_CODE_NEW = 2101
        private const val REQUEST_CODE_ROW = 2102
        private const val REQUEST_CODE_PLACEHOLDER = 2103

        /** 勾选广播窗口的限时：置灰 + 完成请求必须在此内完成，超时转后台续跑 */
        private const val BROADCAST_COMPLETE_TIMEOUT_MS = 10_000L

        /** 行内两个动作的 fillIn extras（勾选完成 / 打开待办页） */
        const val EXTRA_ROW_VERB = "com.poachedegg.agentmate.extra.WIDGET_TODO_ROW_VERB"
        const val VERB_OPEN = "open"
        const val VERB_COMPLETE = "complete"
        const val EXTRA_TASK_ID = "com.poachedegg.agentmate.extra.WIDGET_TODO_TASK_ID"
    }
}
