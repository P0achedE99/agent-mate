package com.poachedegg.agentmate.notifications

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/** 系统通知深链 extras → 跳转目的地的解析（纯函数） */
class DeepLinkParseTest {

    @Test
    fun `带会话id优先进会话`() {
        assertEquals(
            NotificationDestination.Conversation("conv-1"),
            parseDeepLinkExtras(
                mapOf(
                    DeepLinkExtras.NOTIFICATION_TYPE to NotificationType.REMINDER_DUE,
                    DeepLinkExtras.TASK_ID to "task-1",
                    DeepLinkExtras.CONVERSATION_ID to "conv-1",
                ),
            ),
        )
    }

    @Test
    fun `提醒类型带任务id进待办`() {
        assertEquals(
            NotificationDestination.TodoTask("task-1"),
            parseDeepLinkExtras(
                mapOf(
                    DeepLinkExtras.NOTIFICATION_TYPE to NotificationType.REMINDER_DUE,
                    DeepLinkExtras.TASK_ID to "task-1",
                ),
            ),
        )
    }

    @Test
    fun `自动化与预算类型进对应页`() {
        assertEquals(
            NotificationDestination.Automation,
            parseDeepLinkExtras(mapOf(DeepLinkExtras.NOTIFICATION_TYPE to NotificationType.AUTOMATION_FINISHED)),
        )
        assertEquals(
            NotificationDestination.Finance,
            parseDeepLinkExtras(mapOf(DeepLinkExtras.NOTIFICATION_TYPE to NotificationType.BUDGET_ALERT)),
        )
    }

    @Test
    fun `未知类型与空extras回对话页`() {
        assertEquals(NotificationDestination.Chat, parseDeepLinkExtras(mapOf(DeepLinkExtras.NOTIFICATION_TYPE to "x")))
        assertEquals(NotificationDestination.Chat, parseDeepLinkExtras(emptyMap()))
    }

    @Test
    fun `没有类型但带任务id（提醒闹钟）进待办`() {
        assertEquals(
            NotificationDestination.TodoTask("task-9"),
            parseDeepLinkExtras(mapOf(DeepLinkExtras.TASK_ID to "task-9")),
        )
    }
}
