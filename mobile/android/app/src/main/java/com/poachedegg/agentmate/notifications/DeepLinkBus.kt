package com.poachedegg.agentmate.notifications

import android.os.Bundle
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/** 系统通知点开后的待消费深链：MainActivity 收到 intent 时入队，导航根消费后清空 */
data class PendingDeepLink(
    val destination: NotificationDestination,
    /** 自增序号：同一目的地连续点开两次也要触发两次导航 */
    val seq: Long,
)

/** intent extras → 目的地（纯函数，重点单测：conversation_id 优先） */
fun parseDeepLinkExtras(extras: Map<String, String>): NotificationDestination? {
    val conversationId = extras[DeepLinkExtras.CONVERSATION_ID]
    if (!conversationId.isNullOrBlank()) return NotificationDestination.Conversation(conversationId)
    return when (extras[DeepLinkExtras.NOTIFICATION_TYPE]) {
        NotificationType.REMINDER_DUE ->
            NotificationDestination.TodoTask(extras[DeepLinkExtras.TASK_ID]?.takeIf { it.isNotBlank() })
        NotificationType.AUTOMATION_FINISHED -> NotificationDestination.Automation
        NotificationType.BUDGET_ALERT -> NotificationDestination.Finance
        NotificationType.CONFIRM_REQUIRED, NotificationType.SUBAGENT_REPORT, NotificationType.SYSTEM -> NotificationDestination.Chat
        // 没带类型（如直接从提醒闹钟来）：带任务 id 进待办页，否则回对话页
        null -> extras[DeepLinkExtras.TASK_ID]?.takeIf { it.isNotBlank() }?.let { NotificationDestination.TodoTask(it) }
            ?: NotificationDestination.Chat
        else -> NotificationDestination.Chat
    }
}

/** Bundle → extras 映射（把 Android 类型挡在导航层之外） */
fun deepLinkExtrasOf(bundle: Bundle?): Map<String, String> {
    if (bundle == null) return emptyMap()
    val map = mutableMapOf<String, String>()
    for (key in listOf(
        DeepLinkExtras.NOTIFICATION_ID,
        DeepLinkExtras.NOTIFICATION_TYPE,
        DeepLinkExtras.TASK_ID,
        DeepLinkExtras.AUTOMATION_ID,
        DeepLinkExtras.CONVERSATION_ID,
    )) {
        bundle.getString(key)?.let { map[key] = it }
    }
    return map
}

@Singleton
class DeepLinkBus @Inject constructor() {
    private val _pending = MutableStateFlow<PendingDeepLink?>(null)
    val pending: StateFlow<PendingDeepLink?> = _pending.asStateFlow()

    private var seq = 0L

    fun post(extras: Map<String, String>) {
        val destination = parseDeepLinkExtras(extras) ?: return
        _pending.value = PendingDeepLink(destination, ++seq)
    }

    fun consume() {
        _pending.value = null
    }
}
