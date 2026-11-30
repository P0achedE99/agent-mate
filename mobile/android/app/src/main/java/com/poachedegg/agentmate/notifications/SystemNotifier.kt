package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.data.remote.dto.AppNotification
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 系统通知请求：标题 / 正文 / 渠道 / 点开后的深链参数。
 * 构造是纯逻辑（见 NotificationRouting.systemRequestOf），接口隔离让
 * JVM 单测不必构造真实的 NotificationManager。
 */
data class SystemNotificationRequest(
    /** 原始通知 id（实现层用它的稳定哈希作为 notify 的请求 id） */
    val sourceId: String,
    val channelKind: NotificationChannelKind,
    val title: String,
    val body: String,
    /** 深链 intent extras（键值见 DeepLinkExtras） */
    val deepLinkExtras: Map<String, String>,
)

/** 通知点开后 MainActivity 收到的 intent extras 键 */
object DeepLinkExtras {
    const val NOTIFICATION_ID = "notification_id"
    const val NOTIFICATION_TYPE = "notification_type"
    const val TASK_ID = "task_id"
    const val AUTOMATION_ID = "automation_id"
    const val CONVERSATION_ID = "conversation_id"
}

/** 由通知构造系统通知请求（纯函数） */
fun systemRequestOf(notification: AppNotification): SystemNotificationRequest {
    val destination = destinationFor(notification)
    val extras = mutableMapOf(
        DeepLinkExtras.NOTIFICATION_ID to notification.id,
        DeepLinkExtras.NOTIFICATION_TYPE to notification.type,
    )
    when (destination) {
        is NotificationDestination.TodoTask ->
            destination.taskId?.let { extras[DeepLinkExtras.TASK_ID] = it }
        is NotificationDestination.Automation ->
            notification.data[NotificationDataKeys.AUTOMATION_ID]?.let { extras[DeepLinkExtras.AUTOMATION_ID] = it }
        is NotificationDestination.Conversation ->
            extras[DeepLinkExtras.CONVERSATION_ID] = destination.conversationId
        else -> Unit
    }
    return SystemNotificationRequest(
        sourceId = notification.id,
        channelKind = channelKindFor(notification.type),
        title = notification.title,
        body = notification.body,
        deepLinkExtras = extras,
    )
}

/** 发系统通知的抽象：生产实现包 NotificationManager，测试用假实现记录调用 */
interface SystemNotifier {
    fun show(request: SystemNotificationRequest)

    /** 提醒闹钟到点的本地通知（不联网；标题按「提醒：任务标题」拼装由调用方传入） */
    fun showReminder(request: SystemNotificationRequest)
}

/** 空实现：系统通知不可用（如无通知权限且实现选择不抛错）时的兜底 */
@Singleton
class NoopSystemNotifier @Inject constructor() : SystemNotifier {
    override fun show(request: SystemNotificationRequest) = Unit
    override fun showReminder(request: SystemNotificationRequest) = Unit
}
