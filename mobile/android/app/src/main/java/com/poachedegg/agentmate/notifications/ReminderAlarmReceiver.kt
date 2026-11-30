package com.poachedegg.agentmate.notifications

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import com.poachedegg.agentmate.R
import dagger.hilt.android.AndroidEntryPoint
import javax.inject.Inject

/**
 * 提醒闹钟到点（规划书 3.5「提醒的可靠性」+ N7）：直接发本地系统通知，
 * 不需要联网——服务端的消息稍后经后台补拉补上（这里同时触发一次补拉加急）。
 */
@AndroidEntryPoint
class ReminderAlarmReceiver : BroadcastReceiver() {

    @Inject
    lateinit var systemNotifier: SystemNotifier

    @Inject
    lateinit var backgroundSyncController: BackgroundSyncController

    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != ACTION_REMINDER_ALARM) return
        val taskId = intent.getStringExtra(EXTRA_TASK_ID) ?: return
        val title = intent.getStringExtra(EXTRA_TITLE) ?: return
        val notes = intent.getStringExtra(EXTRA_NOTES).orEmpty()
        val conversationId = intent.getStringExtra(EXTRA_CONVERSATION_ID)

        val deepLink = mutableMapOf(DeepLinkExtras.TASK_ID to taskId)
        if (conversationId != null) deepLink[DeepLinkExtras.CONVERSATION_ID] = conversationId
        systemNotifier.showReminder(
            SystemNotificationRequest(
                sourceId = taskId,
                channelKind = NotificationChannelKind.REMINDERS,
                // 标题「提醒：{任务标题}」，正文取备注；句子在资源里带占位符，不在代码里拼
                title = context.getString(R.string.notif_reminder_title, title),
                body = notes,
                deepLinkExtras = deepLink,
            ),
        )
        // 让服务端的提醒消息尽快补上（会话里的提醒卡片）
        backgroundSyncController.kickOnce()
    }

    companion object {
        const val ACTION_REMINDER_ALARM = "com.poachedegg.agentmate.action.REMINDER_ALARM"
        const val EXTRA_TASK_ID = "task_id"
        const val EXTRA_TITLE = "title"
        const val EXTRA_NOTES = "notes"
        const val EXTRA_CONVERSATION_ID = "conversation_id"
    }
}
