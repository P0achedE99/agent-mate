package com.poachedegg.agentmate.widgets

import android.app.PendingIntent
import android.appwidget.AppWidgetManager
import android.appwidget.AppWidgetProvider
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.os.Bundle
import android.view.View
import android.widget.RemoteViews
import com.poachedegg.agentmate.MainActivity
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ACTION
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_FOCUS_INPUT
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_ID
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_NONCE
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_PREFILL_TEXT
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ID_MAIN_CHAT

/**
 * 「问智能体」桌面小组件：2×1 到 4×2 横纵可调，按实际尺寸切换排版档位
 * （[askAgentTier]）：
 * - 矮条（2×1）：左标签 + 右「提问」按钮，整行可点进主对话并聚焦输入框；
 * - 默认（2×2）：顶部标签 + 「开始提问」主按钮 + 按高度显示 0–3 条推荐问题；
 * - 宽条（4×2）：左半主按钮，右半最多 3 条推荐问题。
 * 推荐问题点一条把内容带进输入框、不自动发送（与分享同口径）。推荐问题在
 * 应用前台时写入缓存（WidgetSuggestionStore，写入即重绘），无缓存只显示按钮。
 */
class WidgetAskAgentProvider : AppWidgetProvider() {

    override fun onUpdate(context: Context, manager: AppWidgetManager, appWidgetIds: IntArray) {
        renderFor(context, manager, appWidgetIds)
    }

    override fun onAppWidgetOptionsChanged(
        context: Context,
        manager: AppWidgetManager,
        appWidgetId: Int,
        newOptions: Bundle,
    ) {
        // 拖拽改尺寸后按新尺寸重选排版档位与行数
        renderFor(context, manager, intArrayOf(appWidgetId))
    }

    private fun renderFor(context: Context, manager: AppWidgetManager, appWidgetIds: IntArray) {
        val suggestions = WidgetSuggestionStore(context).readSync()
        appWidgetIds.forEach { id ->
            val (widthDp, heightDp) = widgetSizeDp(context, manager.getAppWidgetOptions(id))
            manager.updateAppWidget(
                id,
                askAgentRemoteViews(
                    context = context,
                    suggestions = suggestions,
                    widthDp = widthDp,
                    heightDp = heightDp,
                ),
            )
        }
    }
}

/** 小组件的 RemoteViews 组装（Provider onUpdate 与应用内缓存更新共用） */
internal fun askAgentRemoteViews(
    context: Context,
    suggestions: List<String>,
    widthDp: Int,
    heightDp: Int,
): RemoteViews = when (askAgentTier(widthDp, heightDp)) {
    AskAgentTier.BAR -> askAgentBarViews(context, widthDp)
    AskAgentTier.WIDE -> askAgentViews(
        context,
        suggestions,
        R.layout.widget_ask_agent_wide,
        visibleSuggestionRows(heightDp, fixedOverheadDp = ASK_WIDE_FIXED_DP),
    )
    AskAgentTier.COMPACT -> askAgentViews(
        context,
        suggestions,
        R.layout.widget_ask_agent,
        visibleSuggestionRows(heightDp),
    )
}

/** 默认档 / 宽条档共用：主按钮 + 按剩余高度显示的推荐问题胶囊 */
private fun askAgentViews(
    context: Context,
    suggestions: List<String>,
    layoutId: Int,
    rowCount: Int,
): RemoteViews {
    val views = RemoteViews(context.packageName, layoutId)
    // 「提问」：进主对话并聚焦输入框（extra 由 MainActivity 换算成聚焦请求）
    views.setOnClickPendingIntent(
        R.id.widget_ask_button,
        askAgentPendingIntent(context, focus = true, prefill = null, requestCode = REQUEST_CODE_ASK),
    )
    if (rowCount <= 0 || suggestions.isEmpty()) {
        views.setViewVisibility(R.id.widget_ask_questions, View.GONE)
        return views
    }
    views.setViewVisibility(R.id.widget_ask_questions, View.VISIBLE)
    bindQuestionChips(context, views, suggestions, rowCount)
    return views
}

/** 矮条：整行可点进主对话并聚焦输入框，没有推荐问题；宽度偏窄时隐藏标签与圆点 */
private fun askAgentBarViews(context: Context, widthDp: Int): RemoteViews {
    val views = RemoteViews(context.packageName, R.layout.widget_ask_agent_bar)
    // 行与按钮同一落点（PendingIntent 判等含 extras，同码互覆盖无影响）
    views.setOnClickPendingIntent(
        R.id.widget_ask_root,
        askAgentPendingIntent(context, focus = true, prefill = null, requestCode = REQUEST_CODE_ASK),
    )
    views.setOnClickPendingIntent(
        R.id.widget_ask_button,
        askAgentPendingIntent(context, focus = true, prefill = null, requestCode = REQUEST_CODE_ASK),
    )
    val showLabel = askAgentBarShowsLabel(widthDp)
    views.setViewVisibility(R.id.widget_ask_dot, if (showLabel) View.VISIBLE else View.GONE)
    views.setViewVisibility(R.id.widget_ask_label, if (showLabel) View.VISIBLE else View.GONE)
    return views
}

/** 推荐问题胶囊逐条绑定：超出行数或没有数据的槽位隐藏 */
private fun bindQuestionChips(
    context: Context,
    views: RemoteViews,
    suggestions: List<String>,
    rowCount: Int,
) {
    val slots = listOf(
        R.id.widget_ask_question_1,
        R.id.widget_ask_question_2,
        R.id.widget_ask_question_3,
    )
    slots.forEachIndexed { index, viewId ->
        val question = suggestions.getOrNull(index)
        if (index >= rowCount || question == null) {
            views.setViewVisibility(viewId, View.GONE)
        } else {
            views.setViewVisibility(viewId, View.VISIBLE)
            views.setTextViewText(viewId, question)
            views.setOnClickPendingIntent(
                viewId,
                // 各占一个 requestCode：PendingIntent 的判等不含 extras，同码会互相覆盖
                askAgentPendingIntent(
                    context,
                    focus = false,
                    prefill = question,
                    requestCode = REQUEST_CODE_QUESTION_BASE + index,
                ),
            )
        }
    }
}

/**
 * 小组件点击 → MainActivity（APP_ENTRY 统一口径）。singleTop 下应用在
 * 后台时走 onNewIntent，与快捷方式 / 磁贴同一套换算。
 */
private fun askAgentPendingIntent(
    context: Context,
    focus: Boolean,
    prefill: String?,
    requestCode: Int,
): PendingIntent {
    val intent = Intent(context, MainActivity::class.java).apply {
        action = APP_ENTRY_ACTION
        putExtra(APP_ENTRY_EXTRA_ID, APP_ENTRY_ID_MAIN_CHAT)
        if (focus) putExtra(APP_ENTRY_EXTRA_FOCUS_INPUT, true)
        if (prefill != null) putExtra(APP_ENTRY_EXTRA_PREFILL_TEXT, prefill)
        // 带动作的入口必须携带防伪 nonce（MainActivity 校验，不匹配只当普通启动）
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
 * 应用侧写完推荐问题缓存后重绘全部「问智能体」小组件（按各自实际尺寸出
 * 档位与行数）；没添加过（空 id 数组）直接返回。
 */
fun updateAskAgentWidgets(context: Context) {
    val manager = AppWidgetManager.getInstance(context) ?: return
    val ids = manager.getAppWidgetIds(ComponentName(context, WidgetAskAgentProvider::class.java))
    if (ids.isEmpty()) return
    val suggestions = WidgetSuggestionStore(context).readSync()
    ids.forEach { id ->
        val (widthDp, heightDp) = widgetSizeDp(context, manager.getAppWidgetOptions(id))
        manager.updateAppWidget(
            id,
            askAgentRemoteViews(
                context = context,
                suggestions = suggestions,
                widthDp = widthDp,
                heightDp = heightDp,
            ),
        )
    }
}

private const val REQUEST_CODE_ASK = 2201
private const val REQUEST_CODE_QUESTION_BASE = 2210
