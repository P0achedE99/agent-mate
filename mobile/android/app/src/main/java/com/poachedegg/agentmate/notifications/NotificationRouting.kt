package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.data.remote.dto.AppNotification

/**
 * 通知的路由与渠道映射（纯函数，无 Android 依赖，供 JVM 单测固化）。
 *
 * 类型 → 渠道：
 * - reminder_due            → reminders（提醒，高优先级）
 * - automation_finished / subagent_report → messages（助手主动发来的消息，高优先级）
 * - 其余（budget_alert / system / confirm_required / 未知类型）→ general
 *
 * 类型 → 跳转（data 里的 conversation_id 优先）：
 * - 带 conversation_id → 那个会话
 * - reminder_due → 待办页（data.task_id 对应的任务）
 * - automation_finished → 自动化页（data.automation_id）
 * - budget_alert → 记账页
 * - 其余 → 对话页
 */

/** 渠道的选择（纯逻辑）；渠道 id 常量见同包 NotificationChannels（含创建逻辑） */
enum class NotificationChannelKind { REMINDERS, MESSAGES, GENERAL }

/** 契约里已知的通知类型 */
object NotificationType {
    const val REMINDER_DUE = "reminder_due"
    const val CONFIRM_REQUIRED = "confirm_required"
    const val AUTOMATION_FINISHED = "automation_finished"
    const val SUBAGENT_REPORT = "subagent_report"
    const val BUDGET_ALERT = "budget_alert"
    const val SYSTEM = "system"
}

/** 通知 data 里可用的键（服务端附加数据，缺键跳转到对应页面不定位具体对象） */
object NotificationDataKeys {
    const val TASK_ID = "task_id"
    const val AUTOMATION_ID = "automation_id"
    const val CONVERSATION_ID = "conversation_id"
}

/** 通知点开后的去向（界面层换算成导航动作） */
sealed interface NotificationDestination {
    /** 待办页；taskId 非空时定位到对应任务 */
    data class TodoTask(val taskId: String?) : NotificationDestination

    /** 自动化页 */
    data object Automation : NotificationDestination

    /** 记账页 */
    data object Finance : NotificationDestination

    /** 指定会话 */
    data class Conversation(val conversationId: String) : NotificationDestination

    /** 对话页（会话列表） */
    data object Chat : NotificationDestination
}

/** 通知类型 → 渠道 */
fun channelKindFor(type: String): NotificationChannelKind = when (type) {
    NotificationType.REMINDER_DUE -> NotificationChannelKind.REMINDERS
    NotificationType.AUTOMATION_FINISHED, NotificationType.SUBAGENT_REPORT -> NotificationChannelKind.MESSAGES
    else -> NotificationChannelKind.GENERAL
}

/** 渠道枚举 → 渠道 id 字符串 */
fun channelIdOf(kind: NotificationChannelKind): String = when (kind) {
    NotificationChannelKind.REMINDERS -> NotificationChannels.REMINDERS
    NotificationChannelKind.MESSAGES -> NotificationChannels.MESSAGES
    NotificationChannelKind.GENERAL -> NotificationChannels.GENERAL
}

/**
 * 通知 → 跳转目的地。data.conversation_id 存在时一律优先进那个会话
 * （规划书 3.5：主动消息写进会话，从会话里看到完整上下文）。
 */
fun destinationFor(notification: AppNotification): NotificationDestination {
    notification.data[NotificationDataKeys.CONVERSATION_ID]
        ?.takeIf { it.isNotBlank() }
        ?.let { return NotificationDestination.Conversation(it) }
    return when (notification.type) {
        NotificationType.REMINDER_DUE ->
            NotificationDestination.TodoTask(notification.data[NotificationDataKeys.TASK_ID])
        NotificationType.AUTOMATION_FINISHED -> NotificationDestination.Automation
        NotificationType.BUDGET_ALERT -> NotificationDestination.Finance
        else -> NotificationDestination.Chat
    }
}

/**
 * 系统通知的 id：通知 id 的稳定哈希（可重复计算、跨进程一致）。
 * NotificationManager.notify 用它去重：同一通知重复到达只更新不重复弹。
 * 取绝对值避免符号位翻转后撞上系统保留的非负区间语义。
 */
fun stableNotificationId(notificationId: String): Int {
    val hash = notificationId.fold(0) { acc, c -> (acc * 31 + c.code) and 0x7FFFFFFF }
    return if (hash == 0) 1 else hash
}

/** PendingIntent 请求码：任务 / 通知 id 的稳定哈希（与 stableNotificationId 同一算法） */
fun stableRequestCode(id: String): Int = stableNotificationId(id)

/** 未读角标文案：1–99 显示数字，超过显示 99+（0 由界面隐藏角标） */
fun badgeText(unreadCount: Int): String =
    if (unreadCount > BADGE_MAX) "$BADGE_MAX+" else unreadCount.toString()

/** 角标是否显示（0 不显示） */
fun badgeVisible(unreadCount: Int): Boolean = unreadCount > 0

private const val BADGE_MAX = 99

/**
 * 前台 / 后台分支判定（纯函数）：前台弹应用内横幅，后台发系统通知。
 */
data class NotificationDisplayDecision(
    val showInAppBanner: Boolean,
    val showSystemNotification: Boolean,
)

fun decideNotificationDisplay(isAppForeground: Boolean): NotificationDisplayDecision =
    if (isAppForeground) {
        NotificationDisplayDecision(showInAppBanner = true, showSystemNotification = false)
    } else {
        NotificationDisplayDecision(showInAppBanner = false, showSystemNotification = true)
    }

/**
 * POST_NOTIFICATIONS 权限请求时机（纯函数）：只在没有权限且之前没被明确拒绝过时
 * 弹系统对话框；被拒绝过就不再反复弹，改为通知中心顶部的引导。
 */
fun shouldRequestNotificationPermission(granted: Boolean, declinedBefore: Boolean): Boolean =
    !granted && !declinedBefore
