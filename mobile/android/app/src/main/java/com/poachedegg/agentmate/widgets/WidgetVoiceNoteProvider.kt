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
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_ID
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_NONCE
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_VOICE_NOTE_ID
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ID_VOICE_NOTE_AUTO
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ID_VOICE_NOTE_DETAIL
import java.time.LocalDateTime
import java.time.ZoneId

/**
 * 「口述速记」桌面小组件：1×1 到 2×2 横纵可调，默认 2×1，按实际尺寸切换排版
 * （[voiceNoteTier]）：
 * - 1×1（ICON）：居中 52dp 圆形麦克风按钮；
 * - 2×1（BAR，默认）：左 52dp 圆形按钮 + 右两行「口述速记 / 点一下开始录音」；
 * - 2×2（CARD）：64dp 大按钮 + 标题 + 「最近一条速记」（点击打开该条详情，无则展示说明）。
 *
 * 录音按钮恒发「已授权」落点（voice_note_auto）：麦克风权限的有无不在小组件里
 * 固化进 extras——录音页自己按当前权限把关（有权限自动开始，无权限停在授权引导），
 * 这里从不申请权限。
 */
class WidgetVoiceNoteProvider : AppWidgetProvider() {

    override fun onUpdate(context: Context, manager: AppWidgetManager, appWidgetIds: IntArray) {
        renderFor(context, manager, appWidgetIds)
    }

    override fun onAppWidgetOptionsChanged(
        context: Context,
        manager: AppWidgetManager,
        appWidgetId: Int,
        newOptions: Bundle,
    ) {
        // 拖拽改尺寸后按新尺寸重选排版档位
        renderFor(context, manager, intArrayOf(appWidgetId))
    }

    private fun renderFor(context: Context, manager: AppWidgetManager, appWidgetIds: IntArray) {
        val lastNote = WidgetVoiceNoteStore(context).readSync()
        appWidgetIds.forEach { id ->
            val (widthDp, heightDp) = widgetSizeDp(context, manager.getAppWidgetOptions(id))
            manager.updateAppWidget(
                id,
                voiceNoteRemoteViews(
                    context = context,
                    lastNote = lastNote,
                    widthDp = widthDp,
                    heightDp = heightDp,
                ),
            )
        }
    }
}

/** 速记小组件的 RemoteViews 组装（Provider onUpdate 与缓存更新共用） */
internal fun voiceNoteRemoteViews(
    context: Context,
    lastNote: WidgetLastVoiceNote?,
    widthDp: Int,
    heightDp: Int,
): RemoteViews = when (voiceNoteTier(widthDp, heightDp)) {
    VoiceNoteTier.ICON -> voiceNoteIconViews(context)
    VoiceNoteTier.BAR -> voiceNoteBarViews(context, widthDp)
    VoiceNoteTier.CARD -> voiceNoteCardViews(context, lastNote)
}

/** 1×1 档位：居中 52dp 圆钮，整卡可点 */
private fun voiceNoteIconViews(context: Context): RemoteViews {
    val views = RemoteViews(context.packageName, R.layout.widget_voice_note_icon)
    val recordIntent = recordPendingIntent(context)
    views.setOnClickPendingIntent(R.id.widget_voice_root, recordIntent)
    views.setOnClickPendingIntent(R.id.widget_voice_button, recordIntent)
    return views
}

/** 2×1 条形档位：左 52dp 圆钮 + 右标题/副标题，宽度偏窄时隐藏副标题保标题完整；整卡可点 */
private fun voiceNoteBarViews(context: Context, widthDp: Int): RemoteViews {
    val views = RemoteViews(context.packageName, R.layout.widget_voice_note)
    val recordIntent = recordPendingIntent(context)
    views.setOnClickPendingIntent(R.id.widget_voice_root, recordIntent)
    views.setOnClickPendingIntent(R.id.widget_voice_button, recordIntent)
    views.setViewVisibility(
        R.id.widget_voice_subtitle,
        if (voiceNoteShowsSubtitle(widthDp)) View.VISIBLE else View.GONE,
    )
    return views
}

/** 2×2 档位：整卡与大按钮进录音页（与 1×1 / 2×1 口径一致），下方「最近一条速记」点击打开该条详情 */
private fun voiceNoteCardViews(context: Context, lastNote: WidgetLastVoiceNote?): RemoteViews {
    val views = RemoteViews(context.packageName, R.layout.widget_voice_note_large)
    val recordIntent = recordPendingIntent(context)
    views.setOnClickPendingIntent(R.id.widget_voice_root, recordIntent)
    views.setOnClickPendingIntent(R.id.widget_voice_button, recordIntent)
    if (lastNote == null) {
        views.setViewVisibility(R.id.widget_voice_recent, View.GONE)
        views.setViewVisibility(R.id.widget_voice_recent_empty, View.VISIBLE)
        return views
    }
    views.setViewVisibility(R.id.widget_voice_recent, View.VISIBLE)
    views.setViewVisibility(R.id.widget_voice_recent_empty, View.GONE)
    val displayTitle = lastNote.title.trim().ifEmpty {
        context.getString(R.string.widget_voice_note_untitled)
    }
    views.setTextViewText(R.id.widget_voice_recent_title, displayTitle)
    val zone = ZoneId.systemDefault()
    val relative = relativeTimeOf(lastNote.createdAt, LocalDateTime.now(zone), zone)
    val timeText = relative?.let { formatRelativeTime(context, it) }
    if (timeText.isNullOrBlank()) {
        views.setViewVisibility(R.id.widget_voice_recent_time, View.GONE)
    } else {
        views.setViewVisibility(R.id.widget_voice_recent_time, View.VISIBLE)
        views.setTextViewText(R.id.widget_voice_recent_time, timeText)
    }
    views.setOnClickPendingIntent(
        R.id.widget_voice_recent,
        openVoiceNoteDetailPendingIntent(context, lastNote.id),
    )
    return views
}

private fun formatRelativeTime(context: Context, relative: WidgetRelativeTime): String =
    when (relative) {
        WidgetRelativeTime.JustNow -> context.getString(R.string.widget_voice_note_time_just_now)
        is WidgetRelativeTime.MinutesAgo ->
            context.getString(R.string.widget_voice_note_time_minutes_ago, relative.minutes)
        is WidgetRelativeTime.HoursAgo ->
            context.getString(R.string.widget_voice_note_time_hours_ago, relative.hours)
        WidgetRelativeTime.Yesterday -> context.getString(R.string.widget_voice_note_time_yesterday)
        is WidgetRelativeTime.DaysAgo ->
            context.getString(R.string.widget_voice_note_time_days_ago, relative.days)
        is WidgetRelativeTime.DateText -> relative.formatted
    }

private fun recordPendingIntent(context: Context): PendingIntent {
    val intent = Intent(context, MainActivity::class.java).apply {
        action = APP_ENTRY_ACTION
        putExtra(APP_ENTRY_EXTRA_ID, APP_ENTRY_ID_VOICE_NOTE_AUTO)
        // 自动录音是带动作入口：必须携带防伪 nonce（MainActivity 校验）
        putExtra(APP_ENTRY_EXTRA_NONCE, WidgetEntryGuard.nonce(context))
        addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
    }
    return PendingIntent.getActivity(
        context,
        REQUEST_CODE_RECORD,
        intent,
        PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
    )
}

private fun openVoiceNoteDetailPendingIntent(context: Context, noteId: String): PendingIntent {
    val intent = Intent(context, MainActivity::class.java).apply {
        action = APP_ENTRY_ACTION
        putExtra(APP_ENTRY_EXTRA_ID, APP_ENTRY_ID_VOICE_NOTE_DETAIL)
        putExtra(APP_ENTRY_EXTRA_VOICE_NOTE_ID, noteId)
        // 指定详情页是小组件私有入口：携带防伪 nonce（MainActivity 校验）
        putExtra(APP_ENTRY_EXTRA_NONCE, WidgetEntryGuard.nonce(context))
        addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
    }
    return PendingIntent.getActivity(
        context,
        REQUEST_CODE_OPEN_LAST,
        intent,
        PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
    )
}

/** 应用侧更新「最近一条速记」缓存后重绘全部速记小组件（无组件时直接返回） */
fun updateVoiceNoteWidgets(context: Context) {
    val manager = AppWidgetManager.getInstance(context) ?: return
    val ids = manager.getAppWidgetIds(ComponentName(context, WidgetVoiceNoteProvider::class.java))
    if (ids.isEmpty()) return
    val lastNote = WidgetVoiceNoteStore(context).readSync()
    ids.forEach { id ->
        val (widthDp, heightDp) = widgetSizeDp(context, manager.getAppWidgetOptions(id))
        manager.updateAppWidget(
            id,
            voiceNoteRemoteViews(
                context = context,
                lastNote = lastNote,
                widthDp = widthDp,
                heightDp = heightDp,
            ),
        )
    }
}

private const val REQUEST_CODE_RECORD = 2301
private const val REQUEST_CODE_OPEN_LAST = 2302
