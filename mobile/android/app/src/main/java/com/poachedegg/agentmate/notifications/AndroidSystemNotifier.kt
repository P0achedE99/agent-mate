package com.poachedegg.agentmate.notifications

import android.Manifest
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import com.poachedegg.agentmate.MainActivity
import com.poachedegg.agentmate.R
import dagger.hilt.android.qualifiers.ApplicationContext
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 系统通知的 Android 实现：渠道按类型映射（渠道创建见 NotificationChannels，
 * 启动时已建好），点开带深链 extras 回 MainActivity，请求 id 用通知 id 的
 * 稳定哈希——同一通知重复到达只更新不重复弹。
 */
@Singleton
class AndroidSystemNotifier @Inject constructor(
    @ApplicationContext private val context: Context,
) : SystemNotifier {

    override fun show(request: SystemNotificationRequest) {
        notifyInternal(request, autoCancel = true)
    }

    /** 提醒闹钟的本地通知：与普通通知同一套去重与深链，仅渠道固定 reminders */
    override fun showReminder(request: SystemNotificationRequest) {
        notifyInternal(request.copy(channelKind = NotificationChannelKind.REMINDERS), autoCancel = true)
    }

    private fun notifyInternal(request: SystemNotificationRequest, autoCancel: Boolean) {
        // Android 13+ 未授予 POST_NOTIFICATIONS 时直接跳过（post 会被系统静默丢弃并打日志）
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) !=
            PackageManager.PERMISSION_GRANTED
        ) {
            return
        }
        NotificationChannels.ensureCreated(context)
        val manager = NotificationManagerCompat.from(context)
        val contentIntent = deepLinkIntent(request)
        val notification = NotificationCompat.Builder(context, channelIdOf(request.channelKind))
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(request.title)
            .setContentText(request.body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(request.body))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setCategory(NotificationCompat.CATEGORY_REMINDER)
            .setAutoCancel(autoCancel)
            .setContentIntent(contentIntent)
            .build()
        runCatching { manager.notify(stableNotificationId(request.sourceId), notification) }
    }

    /** 点开通知回 MainActivity，extras 交给 DeepLinkBus 换算成导航动作 */
    private fun deepLinkIntent(request: SystemNotificationRequest): PendingIntent {
        val intent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
            request.deepLinkExtras.forEach { (key, value) -> putExtra(key, value) }
        }
        return PendingIntent.getActivity(
            context,
            stableRequestCode(request.sourceId),
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }
}
