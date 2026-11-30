package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 主动消息（`message.appended`）的展示分支、渠道映射与数据装配（纯函数）。
 */
class AppendedMessageLogicTest {

    @Test
    fun `正在看该会话时既不弹横幅也不发系统通知`() {
        MessageOrigin.entries.forEach { origin ->
            val decision = decideAppendedDisplay(isViewing = true, origin = origin)
            assertFalse("来源 $origin 正在浏览时不应弹横幅", decision.showBanner)
            assertFalse("来源 $origin 正在浏览时不应发系统通知", decision.showSystemNotification)
        }
    }

    @Test
    fun `别的页面时 reminder 来源弹横幅并发系统通知`() {
        val decision = decideAppendedDisplay(isViewing = false, origin = MessageOrigin.REMINDER)
        assertTrue(decision.showBanner)
        assertTrue(decision.showSystemNotification)
    }

    @Test
    fun `别的页面时非 reminder 来源只弹横幅`() {
        listOf(MessageOrigin.CHAT, MessageOrigin.AUTOMATION, MessageOrigin.TASK_REPORT, MessageOrigin.SYSTEM)
            .forEach { origin ->
                val decision = decideAppendedDisplay(isViewing = false, origin = origin)
                assertTrue("来源 $origin 应弹横幅", decision.showBanner)
                assertFalse("来源 $origin 不应发系统通知", decision.showSystemNotification)
            }
    }

    @Test
    fun `渠道映射_主动消息走 messages_系统插行走 general`() {
        assertEquals(NotificationChannelKind.MESSAGES, appendedChannelKind(MessageOrigin.REMINDER))
        assertEquals(NotificationChannelKind.MESSAGES, appendedChannelKind(MessageOrigin.AUTOMATION))
        assertEquals(NotificationChannelKind.MESSAGES, appendedChannelKind(MessageOrigin.TASK_REPORT))
        assertEquals(NotificationChannelKind.GENERAL, appendedChannelKind(MessageOrigin.SYSTEM))
        assertEquals(NotificationChannelKind.MESSAGES, appendedChannelKind(MessageOrigin.CHAT))
    }

    @Test
    fun `横幅数据装配带会话跳转与来源标题`() {
        val message = ChatMessage(
            id = "m-1",
            conversationId = "c-1",
            role = MessageRole.ASSISTANT,
            content = "明天早上 7 点提醒你去上课\n第二行",
            reasoningContent = null,
            toolCalls = emptyList(),
            citations = emptyList(),
            attachments = emptyList(),
            status = MessageStatus.COMPLETED,
            usage = null,
            model = null,
            errorMessage = null,
            parentMessageId = null,
            createdAt = "2026-11-28T07:00:00+08:00",
            origin = MessageOrigin.REMINDER,
            card = null,
        )
        val notification = appendedNotification("c-1", message, title = "提醒")

        assertEquals("appended-m-1", notification.id)
        assertEquals("提醒", notification.title)
        assertEquals("明天早上 7 点提醒你去上课", notification.body)
        assertEquals("c-1", notification.data[NotificationDataKeys.CONVERSATION_ID])
        assertTrue(notification.isRead.not())
        // 跳转规则：data 带 conversation_id → 优先进入那个会话
        assertTrue(destinationFor(notification) is NotificationDestination.Conversation)
    }

    @Test
    fun `横幅正文取首行并截断到 80 字`() {
        fun msg(content: String) = ChatMessage(
            id = "m-1",
            conversationId = "c-1",
            role = MessageRole.ASSISTANT,
            content = content,
            reasoningContent = null,
            toolCalls = emptyList(),
            citations = emptyList(),
            attachments = emptyList(),
            status = MessageStatus.COMPLETED,
            usage = null,
            model = null,
            errorMessage = null,
            parentMessageId = null,
            createdAt = null,
            origin = MessageOrigin.AUTOMATION,
            card = null,
        )
        assertEquals("第一行", appendedNotification("c-1", msg("第一行\n第二行"), "自动化").body)
        val long = "长".repeat(120)
        assertEquals(80, appendedNotification("c-1", msg(long), "自动化").body.length)
    }

    @Test
    fun `标题文案资源按来源映射_任务来源按卡片类型细分`() {
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_reminder,
            appendedTitleRes(MessageOrigin.REMINDER, null),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_automation,
            appendedTitleRes(MessageOrigin.AUTOMATION, null),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_task_report,
            appendedTitleRes(MessageOrigin.TASK_REPORT, null),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_system,
            appendedTitleRes(MessageOrigin.SYSTEM, null),
        )
        // origin=task 与来源小标同一套判定：task_confirm 卡 →「任务确认」，其余 →「任务汇报」
        val confirmCard = com.poachedegg.agentmate.model.MessageCard(
            type = "task_confirm",
            taskId = "t-1",
            conversationId = "conv-head",
            callId = "call-1",
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_task_confirm,
            appendedTitleRes(MessageOrigin.TASK, confirmCard),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_task_report,
            appendedTitleRes(MessageOrigin.TASK, null),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_task_report,
            appendedTitleRes(MessageOrigin.TASK, com.poachedegg.agentmate.model.MessageCard(type = "task", taskId = "t-1", status = "completed")),
        )
    }
}
