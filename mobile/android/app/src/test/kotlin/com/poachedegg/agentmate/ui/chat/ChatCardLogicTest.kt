package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.AutomationRunCardAction
import com.poachedegg.agentmate.model.MessageCard
import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.ReminderCardAction
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.LocalDateTime

/**
 * 提醒卡片与来源小标的纯逻辑：来源 → 文案资源、操作条裁剪、按钮文案映射、
 * 「推迟到明天」的分钟数边界。
 */
class ChatCardLogicTest {

    @Test
    fun `普通对话不显示来源小标`() {
        assertNull(originBadgeRes(MessageOrigin.CHAT, null))
    }

    @Test
    fun `系统来源的来源小标映射`() {
        assertEquals(R.string.chat_origin_reminder, originBadgeRes(MessageOrigin.REMINDER, null))
        assertEquals(R.string.chat_origin_automation, originBadgeRes(MessageOrigin.AUTOMATION, null))
        assertEquals(R.string.chat_origin_task_report, originBadgeRes(MessageOrigin.TASK_REPORT, null))
        assertEquals(R.string.chat_origin_system, originBadgeRes(MessageOrigin.SYSTEM, null))
    }

    @Test
    fun `操作条裁剪_普通对话保留重新生成与评分`() {
        assertTrue(allowAssistantActions(MessageOrigin.CHAT))
    }

    @Test
    fun `操作条裁剪_origin 不为 chat 的消息不显示重新生成与评分`() {
        MessageOrigin.entries.filter { it != MessageOrigin.CHAT }.forEach { origin ->
            assertFalse("来源 $origin 不应保留重新生成/评分", allowAssistantActions(origin))
        }
    }

    @Test
    fun `提醒卡按钮文案映射_未知动作不渲染`() {
        assertEquals(R.string.chat_reminder_action_complete, reminderActionLabelRes(ReminderCardAction.COMPLETE))
        assertEquals(R.string.chat_reminder_action_snooze_1h, reminderActionLabelRes(ReminderCardAction.SNOOZE_1H))
        assertEquals(R.string.chat_reminder_action_snooze_tomorrow, reminderActionLabelRes(ReminderCardAction.SNOOZE_TOMORROW))
        assertNull(reminderActionLabelRes("unknown_action"))
        assertNull(reminderActionLabelRes(""))
    }

    @Test
    fun `推迟到明天等于到明天同一时刻的分钟数`() {
        // 任意时刻到明天同一时刻 = 24 小时 = 1440 分钟
        assertEquals(1440, minutesToTomorrowSameTime(LocalDateTime.of(2026, 3, 15, 7, 30)))
        assertEquals(1440, minutesToTomorrowSameTime(LocalDateTime.of(2026, 11, 28, 23, 59)))
        assertEquals(1440, minutesToTomorrowSameTime(LocalDateTime.of(2026, 1, 1, 0, 0)))
    }

    @Test
    fun `推迟到明天的分钟数恒在服务端范围内`() {
        // 遍历一天的每个半小时点：结果都应落在 1..1440（服务端上限 10080）
        val base = LocalDateTime.of(2026, 6, 10, 0, 0)
        for (i in 0 until 48) {
            val now = base.plusMinutes(30L * i)
            val minutes = minutesToTomorrowSameTime(now)
            assertTrue("时刻 $now 的 minutes 应在 1..1440，实际 $minutes", minutes in 1..1440)
        }
    }

    // ---- automation_run 卡（origin=automation 的 message.appended） ----

    private fun automationCard(
        automationId: String? = "auto-1",
        runId: String? = "run-1",
        status: String? = "success",
    ) = MessageCard(
        type = AutomationRunCardAction.TYPE_AUTOMATION_RUN,
        automationId = automationId,
        runId = runId,
        status = status,
        automationName = "每天邮件摘要",
    )

    @Test
    fun `automation_run 卡状态文案映射_契约外原样展示`() {
        assertEquals(R.string.automations_status_success, automationRunStatusLabelRes("success"))
        assertEquals(R.string.automations_status_failed, automationRunStatusLabelRes("failed"))
        assertEquals(R.string.automations_status_timeout, automationRunStatusLabelRes("timeout"))
        assertEquals(R.string.automations_status_queued, automationRunStatusLabelRes("queued"))
        assertEquals(R.string.automations_status_running, automationRunStatusLabelRes("running"))
        assertEquals(R.string.automations_status_skipped, automationRunStatusLabelRes("skipped"))
        // 契约外的开放取值返回 null，界面原样展示状态原文
        assertNull(automationRunStatusLabelRes("weird_state"))
        assertNull(automationRunStatusLabelRes(null))
        assertNull(automationRunStatusLabelRes(""))
    }

    @Test
    fun `automation_run 卡状态配色归类与自动化页同口径`() {
        assertEquals(AutomationRunCardTone.PRIMARY, automationRunCardTone("success"))
        assertEquals(AutomationRunCardTone.ERROR, automationRunCardTone("failed"))
        assertEquals(AutomationRunCardTone.ERROR, automationRunCardTone("timeout"))
        assertEquals(AutomationRunCardTone.NEUTRAL, automationRunCardTone("queued"))
        assertEquals(AutomationRunCardTone.NEUTRAL, automationRunCardTone(null))
        assertEquals(AutomationRunCardTone.NEUTRAL, automationRunCardTone("weird_state"))
    }

    @Test
    fun `automation_run 卡主键齐全才可渲染`() {
        assertTrue(AutomationRunCardAction.isRenderable(automationCard()))
        // 缺 automation_id 或 run_id 降级为纯文本（与网站端同口径）
        assertFalse(AutomationRunCardAction.isRenderable(automationCard(automationId = null)))
        assertFalse(AutomationRunCardAction.isRenderable(automationCard(runId = null)))
        assertFalse(AutomationRunCardAction.isRenderable(automationCard(automationId = "")))
        // 非 automation_run 类型（如 reminder）不按自动化卡渲染
        assertFalse(
            AutomationRunCardAction.isRenderable(
                MessageCard(type = ReminderCardAction.TYPE_REMINDER),
            ),
        )
    }
}
