package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.AppNotification
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 通知的路由与展示判定（纯函数，N7 重点用例）：类型 → 渠道、类型 → 跳转
 * （data.conversation_id 优先）、通知 id 的稳定哈希、角标文案、前台 / 后台分支。
 */
class NotificationRoutingTest {

    private fun notification(
        type: String,
        data: Map<String, String> = emptyMap(),
        readAt: String? = null,
    ) = AppNotification(
        id = "n-$type",
        type = type,
        title = "标题",
        body = "正文",
        data = data,
        readAt = readAt,
        createdAt = "2026-11-28T09:00:00+08:00",
    )

    // ---- 类型 → 渠道 ----

    @Test
    fun `提醒到点走提醒渠道`() {
        assertEquals(NotificationChannelKind.REMINDERS, channelKindFor(NotificationType.REMINDER_DUE))
        assertEquals(NotificationChannels.REMINDERS, channelIdOf(channelKindFor(NotificationType.REMINDER_DUE)))
    }

    @Test
    fun `自动化结果与子agent汇报走消息渠道`() {
        assertEquals(NotificationChannelKind.MESSAGES, channelKindFor(NotificationType.AUTOMATION_FINISHED))
        assertEquals(NotificationChannelKind.MESSAGES, channelKindFor(NotificationType.SUBAGENT_REPORT))
        assertEquals(NotificationChannels.MESSAGES, channelIdOf(NotificationChannelKind.MESSAGES))
    }

    @Test
    fun `预算告警_系统与未知类型走通用渠道`() {
        assertEquals(NotificationChannelKind.GENERAL, channelKindFor(NotificationType.BUDGET_ALERT))
        assertEquals(NotificationChannelKind.GENERAL, channelKindFor(NotificationType.SYSTEM))
        assertEquals(NotificationChannelKind.GENERAL, channelKindFor(NotificationType.CONFIRM_REQUIRED))
        assertEquals(NotificationChannelKind.GENERAL, channelKindFor("unknown_type"))
        assertEquals(NotificationChannels.GENERAL, channelIdOf(NotificationChannelKind.GENERAL))
    }

    // ---- 类型 → 跳转 ----

    @Test
    fun `提醒到点跳待办任务`() {
        val destination = destinationFor(
            notification(NotificationType.REMINDER_DUE, data = mapOf(NotificationDataKeys.TASK_ID to "task-1")),
        )
        assertEquals(NotificationDestination.TodoTask("task-1"), destination)
    }

    @Test
    fun `提醒到点没有任务id时跳待办页`() {
        assertEquals(NotificationDestination.TodoTask(null), destinationFor(notification(NotificationType.REMINDER_DUE)))
    }

    @Test
    fun `自动化结果跳自动化页`() {
        assertEquals(NotificationDestination.Automation, destinationFor(notification(NotificationType.AUTOMATION_FINISHED)))
    }

    @Test
    fun `预算告警跳记账页`() {
        assertEquals(NotificationDestination.Finance, destinationFor(notification(NotificationType.BUDGET_ALERT)))
    }

    @Test
    fun `其余类型跳对话页`() {
        assertEquals(NotificationDestination.Chat, destinationFor(notification(NotificationType.SYSTEM)))
        assertEquals(NotificationDestination.Chat, destinationFor(notification("unknown")))
    }

    @Test
    fun `data里的conversation_id优先于一切类型规则`() {
        val withConversation = notification(
            NotificationType.REMINDER_DUE,
            data = mapOf(
                NotificationDataKeys.TASK_ID to "task-1",
                NotificationDataKeys.CONVERSATION_ID to "conv-9",
            ),
        )
        assertEquals(NotificationDestination.Conversation("conv-9"), destinationFor(withConversation))

        val automationWithConversation = notification(
            NotificationType.AUTOMATION_FINISHED,
            data = mapOf(NotificationDataKeys.CONVERSATION_ID to "conv-9"),
        )
        assertEquals(NotificationDestination.Conversation("conv-9"), destinationFor(automationWithConversation))
    }

    @Test
    fun `空串的conversation_id不算带会话`() {
        val destination = destinationFor(
            notification(
                NotificationType.REMINDER_DUE,
                data = mapOf(NotificationDataKeys.CONVERSATION_ID to "", NotificationDataKeys.TASK_ID to "task-1"),
            ),
        )
        assertEquals(NotificationDestination.TodoTask("task-1"), destination)
    }

    // ---- 稳定哈希（通知 id → 系统通知请求 id，重复到达不重复弹） ----

    @Test
    fun `稳定哈希同一输入结果一致`() {
        assertEquals(stableNotificationId("abc"), stableNotificationId("abc"))
        assertEquals(stableRequestCode("task-42"), stableRequestCode("task-42"))
    }

    @Test
    fun `稳定哈希不同输入结果不同且为正`() {
        val ids = listOf("a", "b", "c", "reminder-1", "reminder-2")
        val hashes = ids.map { stableNotificationId(it) }
        assertEquals(hashes.size, hashes.toSet().size)
        hashes.forEach { assertTrue("哈希应为正: $it", it > 0) }
    }

    // ---- 角标文案 ----

    @Test
    fun `角标1到99显示数字`() {
        assertEquals("1", badgeText(1))
        assertEquals("99", badgeText(99))
    }

    @Test
    fun `角标超99显示99加`() {
        assertEquals("99+", badgeText(100))
        assertEquals("99+", badgeText(1000))
    }

    @Test
    fun `角标0隐藏`() {
        assertFalse(badgeVisible(0))
        assertTrue(badgeVisible(1))
    }

    // ---- 前台 / 后台分支 ----

    @Test
    fun `前台弹横幅不发系统通知`() {
        val decision = decideNotificationDisplay(isAppForeground = true)
        assertTrue(decision.showInAppBanner)
        assertFalse(decision.showSystemNotification)
    }

    @Test
    fun `后台发系统通知不弹横幅`() {
        val decision = decideNotificationDisplay(isAppForeground = false)
        assertFalse(decision.showInAppBanner)
        assertTrue(decision.showSystemNotification)
    }

    // ---- 权限请求时机 ----

    @Test
    fun `没权限且没被拒过才请求`() {
        assertTrue(shouldRequestNotificationPermission(granted = false, declinedBefore = false))
        assertFalse(shouldRequestNotificationPermission(granted = true, declinedBefore = false))
        assertFalse(shouldRequestNotificationPermission(granted = false, declinedBefore = true))
        assertFalse(shouldRequestNotificationPermission(granted = true, declinedBefore = true))
    }

    // ---- 系统通知请求的构造 ----

    @Test
    fun `系统通知请求携带渠道标题与深链参数`() {
        val request = systemRequestOf(
            notification(
                NotificationType.REMINDER_DUE,
                data = mapOf(NotificationDataKeys.TASK_ID to "task-7"),
            ),
        )
        assertEquals(NotificationChannelKind.REMINDERS, request.channelKind)
        assertEquals("标题", request.title)
        assertEquals("正文", request.body)
        assertEquals("task-7", request.deepLinkExtras[DeepLinkExtras.TASK_ID])
        assertEquals(NotificationType.REMINDER_DUE, request.deepLinkExtras[DeepLinkExtras.NOTIFICATION_TYPE])
    }

    @Test
    fun `会话深链的系统通知带会话id`() {
        val request = systemRequestOf(
            notification("x", data = mapOf(NotificationDataKeys.CONVERSATION_ID to "conv-3")),
        )
        assertEquals("conv-3", request.deepLinkExtras[DeepLinkExtras.CONVERSATION_ID])
        assertNull(request.deepLinkExtras[DeepLinkExtras.TASK_ID])
    }
}
