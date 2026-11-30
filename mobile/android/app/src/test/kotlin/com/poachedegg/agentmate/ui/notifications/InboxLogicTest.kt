package com.poachedegg.agentmate.ui.notifications

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.AppNotification
import com.poachedegg.agentmate.data.remote.dto.InboxAction
import com.poachedegg.agentmate.data.remote.dto.InboxKind
import com.poachedegg.agentmate.data.remote.dto.InboxState
import com.poachedegg.agentmate.notifications.NotificationType
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 收件箱页纯逻辑单测：分类页签与计数（by_kind 缺的分类补 0）、类型 → 分类、
 * 筛选匹配、实时通知 → 收件箱项的本地换算、动作清单 → 行内按钮、
 * 业务码提示与文案映射。
 */
class InboxLogicTest {

    // ---- 页签计数 ----

    @Test
    fun `页签计数来自by_kind缺的分类补0`() {
        val tabs = inboxTabs(byKind = mapOf("reminder" to 3, "feed" to 1, "notice" to 2))
        assertEquals(
            listOf(
                InboxTabCount(InboxTab.ALL, 6),
                InboxTabCount(InboxTab.REMINDER, 3),
                InboxTabCount(InboxTab.CONFIRM, 0),
                InboxTabCount(InboxTab.AUTOMATION, 0),
                InboxTabCount(InboxTab.FEED, 1),
            ),
            tabs,
        )
    }

    @Test
    fun `空摘要全部页签为0`() {
        val tabs = inboxTabs(byKind = emptyMap())
        assertEquals(0, tabs.first().count)
        assertEquals(5, tabs.size)
    }

    @Test
    fun `页签的分类筛选ALL为null其余按枚举`() {
        assertNull(InboxTab.ALL.kindFilter())
        assertEquals(InboxKind.CONFIRM, InboxTab.CONFIRM.kindFilter())
    }

    // ---- 类型 → 分类 ----

    @Test
    fun `原始类型映射到分类未知类型落notice`() {
        assertEquals(InboxKind.REMINDER, inboxKindFromType(NotificationType.REMINDER_DUE))
        assertEquals(InboxKind.CONFIRM, inboxKindFromType(NotificationType.CONFIRM_REQUIRED))
        assertEquals(InboxKind.AUTOMATION, inboxKindFromType(NotificationType.AUTOMATION_FINISHED))
        assertEquals(InboxKind.FEED, inboxKindFromType(NotificationType.SUBAGENT_REPORT))
        assertEquals(InboxKind.NOTICE, inboxKindFromType(NotificationType.BUDGET_ALERT))
        assertEquals(InboxKind.NOTICE, inboxKindFromType("unknown_type"))
    }

    // ---- 筛选匹配 ----

    @Test
    fun `匹配筛选按状态与分类`() {
        val reminder = AppInboxTestData.item(kind = InboxKind.REMINDER, state = InboxState.OPEN)
        assertTrue(matchesInboxFilter(reminder, InboxTab.REMINDER, InboxState.OPEN))
        assertFalse(matchesInboxFilter(reminder, InboxTab.REMINDER, InboxState.RESOLVED))
        assertFalse(matchesInboxFilter(reminder, InboxTab.CONFIRM, InboxState.OPEN))
        assertTrue(matchesInboxFilter(reminder, InboxTab.ALL, InboxState.OPEN))
        // notice 没有「全部」之外的页签，但「全部」要能接住它
        val notice = AppInboxTestData.item(kind = InboxKind.NOTICE, state = InboxState.OPEN)
        assertTrue(matchesInboxFilter(notice, InboxTab.ALL, InboxState.OPEN))
    }

    // ---- 实时通知 → 收件箱项 ----

    @Test
    fun `实时通知换算成未处理的收件箱项`() {
        val item = inboxItemFromNotification(
            AppNotification(
                id = "n1",
                type = NotificationType.REMINDER_DUE,
                title = "到点提醒",
                body = "该做这件事了",
                data = mapOf("task_id" to "t-1"),
                readAt = null,
                createdAt = "2026-11-28T10:00:00+08:00",
            ),
        )
        assertEquals("n1", item.id)
        assertEquals(InboxKind.REMINDER, item.kind)
        assertEquals(InboxState.OPEN, item.state)
        assertNull(item.resolution)
        assertEquals(listOf(InboxAction.COMPLETE, InboxAction.SNOOZE), item.actions)
        assertEquals("t-1", item.data["task_id"])
        assertFalse(item.isRead)
    }

    @Test
    fun `实时确认类通知的动作是批准驳回`() {
        val item = inboxItemFromNotification(
            AppNotification(
                id = "n2",
                type = NotificationType.CONFIRM_REQUIRED,
                title = "需要确认",
                body = "",
                data = emptyMap(),
                readAt = null,
                createdAt = "2026-11-28T10:00:00+08:00",
            ),
        )
        assertEquals(InboxKind.CONFIRM, item.kind)
        assertEquals(listOf(InboxAction.APPROVE, InboxAction.REJECT), item.actions)
    }

    // ---- 行内按钮 ----

    @Test
    fun `行内按钮只放完成与推迟`() {
        val reminder = AppInboxTestData.item(
            kind = InboxKind.REMINDER,
            actions = listOf(InboxAction.COMPLETE, InboxAction.SNOOZE),
        )
        assertEquals(listOf(InboxAction.COMPLETE, InboxAction.SNOOZE), reminderActions(reminder))
        // approve / reject 属对话通道，不给行内入口
        val confirm = AppInboxTestData.item(
            kind = InboxKind.CONFIRM,
            actions = listOf(InboxAction.APPROVE, InboxAction.REJECT),
        )
        assertTrue(reminderActions(confirm).isEmpty())
        assertTrue(reminderActions(AppInboxTestData.item(actions = emptyList())).isEmpty())
    }

    @Test
    fun `推迟档位固定一小时`() {
        assertEquals(60, INBOX_SNOOZE_MINUTES)
    }

    // ---- 业务码与文案映射 ----

    @Test
    fun `确认未接给固定提示其余透传后端`() {
        assertEquals(R.string.inbox_confirm_offline_hint, inboxActionErrorHint(13905))
        assertNull(inboxActionErrorHint(13903))
        assertNull(inboxActionErrorHint(13904))
        assertNull(inboxActionErrorHint(null))
    }

    @Test
    fun `文案映射覆盖全部分类状态结论与动作`() {
        assertEquals(R.string.inbox_tab_all, tabLabelRes(InboxTab.ALL))
        assertEquals(R.string.inbox_tab_feed, tabLabelRes(InboxTab.FEED))
        assertEquals(R.string.inbox_kind_notice, inboxKindLabelRes(InboxKind.NOTICE))
        assertEquals(R.string.inbox_state_archived, inboxStateLabelRes(InboxState.ARCHIVED))
        assertEquals(R.string.inbox_resolution_expired, inboxResolutionLabelRes(com.poachedegg.agentmate.data.remote.dto.InboxResolution.EXPIRED))
        assertEquals(R.string.inbox_action_snooze_1h, inboxActionLabelRes(InboxAction.SNOOZE))
        assertEquals(R.string.inbox_action_complete, inboxActionLabelRes(InboxAction.COMPLETE))
    }

    /** 测试用条目构造（避免每个用例重复全字段） */
    private object AppInboxTestData {
        fun item(
            id: String = "x",
            kind: InboxKind = InboxKind.NOTICE,
            state: InboxState = InboxState.OPEN,
            actions: List<InboxAction> = emptyList(),
        ) = com.poachedegg.agentmate.data.remote.dto.InboxItem(
            id = id,
            type = "system",
            kind = kind,
            state = state,
            resolution = null,
            title = "标题$id",
            body = "",
            data = emptyMap(),
            readAt = null,
            resolvedAt = null,
            archivedAt = null,
            createdAt = "2026-11-28T09:00:00+08:00",
            actions = actions,
        )
    }
}
