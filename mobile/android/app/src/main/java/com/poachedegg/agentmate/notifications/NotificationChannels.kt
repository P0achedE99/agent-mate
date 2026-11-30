package com.poachedegg.agentmate.notifications

import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import com.poachedegg.agentmate.R

/**
 * 通知渠道（规划书 5.3：通知渠道是系统入口之一）。启动时创建，幂等；
 * 渠道一旦创建由系统管理，应用不再改重要性（重要性只在新建时生效）。
 * 渠道 id 常量与渠道选择（NotificationChannelKind）的映射见 NotificationRouting。
 */
object NotificationChannels {
    const val REMINDERS = "reminders"
    const val MESSAGES = "messages"
    const val GENERAL = "general"

    fun ensureCreated(context: Context) {
        val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        manager.createNotificationChannels(
            listOf(
                channel(
                    context,
                    id = NotificationChannels.REMINDERS,
                    nameRes = R.string.notif_channel_reminders,
                    descRes = R.string.notif_channel_reminders_desc,
                    importance = NotificationManager.IMPORTANCE_HIGH,
                ),
                channel(
                    context,
                    id = NotificationChannels.MESSAGES,
                    nameRes = R.string.notif_channel_messages,
                    descRes = R.string.notif_channel_messages_desc,
                    importance = NotificationManager.IMPORTANCE_HIGH,
                ),
                channel(
                    context,
                    id = NotificationChannels.GENERAL,
                    nameRes = R.string.notif_channel_general,
                    descRes = R.string.notif_channel_general_desc,
                    importance = NotificationManager.IMPORTANCE_DEFAULT,
                ),
            ),
        )
    }

    private fun channel(
        context: Context,
        id: String,
        nameRes: Int,
        descRes: Int,
        importance: Int,
    ): NotificationChannel = NotificationChannel(id, context.getString(nameRes), importance).apply {
        description = context.getString(descRes)
        // 提醒渠道要横幅 + 震动；横幅由 IMPORTANCE_HIGH 自带，震动显式打开
        if (id == NotificationChannels.REMINDERS) {
            enableVibration(true)
        }
    }
}
