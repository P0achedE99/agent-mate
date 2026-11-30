package com.poachedegg.agentmate.ui.notifications

import com.poachedegg.agentmate.data.remote.dto.AppNotification
import com.poachedegg.agentmate.data.remote.dto.InboxAction
import com.poachedegg.agentmate.data.remote.dto.InboxItem
import com.poachedegg.agentmate.data.remote.dto.InboxKind
import com.poachedegg.agentmate.data.remote.dto.InboxResolution
import com.poachedegg.agentmate.data.remote.dto.InboxState
import com.poachedegg.agentmate.data.remote.dto.InboxSummary
import com.poachedegg.agentmate.notifications.NotificationType

/**
 * 收件箱页的纯逻辑口径（单测直接覆盖）：分类页签与计数、状态筛选、
 * 列表筛选匹配、实时通知 → 收件箱项的本地换算、动作清单 → 行内按钮、
 * 业务码 → 提示口径。
 */

/** 分类页签：notice 不设独立页签，落在「全部」里（与网站一致） */
enum class InboxTab(val kind: InboxKind?) {
    ALL(null),
    REMINDER(InboxKind.REMINDER),
    CONFIRM(InboxKind.CONFIRM),
    AUTOMATION(InboxKind.AUTOMATION),
    FEED(InboxKind.FEED),
}

/** 页签展示计数：该分类未归档条数（含已处理）；「全部」是各分类之和 */
data class InboxTabCount(val tab: InboxTab, val count: Int)

/**
 * 摘要的 by_kind → 页签计数：摘要只含「有通知的分类」，缺的分类补 0；
 * 「全部」的计数是各分类之和（by_kind 就是未归档的全集，notice 也在其中）。
 */
fun inboxTabs(byKind: Map<String, Int>): List<InboxTabCount> {
    val all = byKind.values.sum()
    return listOf(InboxTabCount(InboxTab.ALL, all)) + listOf(
        InboxTab.REMINDER,
        InboxTab.CONFIRM,
        InboxTab.AUTOMATION,
        InboxTab.FEED,
    ).map { InboxTabCount(it, byKind[it.kind?.wire].orZero()) }
}

private fun Int?.orZero(): Int = this ?: 0

/** 页签 → 列表筛选的分类；ALL 传 null（不筛） */
fun InboxTab.kindFilter(): InboxKind? = this.kind

/** 状态筛选默认「待处理」：收件箱是待办视图，进来先看要办的 */
val INBOX_STATES: List<InboxState> =
    listOf(InboxState.OPEN, InboxState.RESOLVED, InboxState.ARCHIVED)

/** 条目是否匹配当前筛选（本地移除 / 就地替换时的判断口径） */
fun matchesInboxFilter(item: InboxItem, tab: InboxTab, state: InboxState): Boolean {
    if (item.state != state) return false
    val kind = tab.kind ?: return true
    return item.kind == kind
}

/** 原始通知类型 → 分类（与后端 type→kind 的映射口径一致） */
fun inboxKindFromType(type: String): InboxKind = when (type) {
    NotificationType.REMINDER_DUE -> InboxKind.REMINDER
    NotificationType.CONFIRM_REQUIRED -> InboxKind.CONFIRM
    NotificationType.AUTOMATION_FINISHED -> InboxKind.AUTOMATION
    NotificationType.SUBAGENT_REPORT -> InboxKind.FEED
    else -> InboxKind.NOTICE
}

/**
 * 实时到达的通知 → 收件箱项的本地换算（免一次整页重拉）：新通知未处理、
 * 未归档、未读；动作清单按未处理的提醒 / 待确认的契约口径给。
 */
fun inboxItemFromNotification(notification: AppNotification): InboxItem {
    val kind = inboxKindFromType(notification.type)
    val actions = when (kind) {
        InboxKind.REMINDER -> listOf(InboxAction.COMPLETE, InboxAction.SNOOZE)
        InboxKind.CONFIRM -> listOf(InboxAction.APPROVE, InboxAction.REJECT)
        else -> emptyList()
    }
    return InboxItem(
        id = notification.id,
        type = notification.type,
        kind = kind,
        state = InboxState.OPEN,
        resolution = null,
        title = notification.title,
        body = notification.body,
        data = notification.data,
        readAt = notification.readAt,
        resolvedAt = null,
        archivedAt = null,
        createdAt = notification.createdAt,
        actions = actions,
    )
}

/** 行内按钮：只放提醒的「完成 / 推迟」；approve / reject 属对话通道，客户端不给入口 */
fun reminderActions(item: InboxItem): List<InboxAction> =
    item.actions.filter { it == InboxAction.COMPLETE || it == InboxAction.SNOOZE }

/** 「推迟 1 小时」固定档位（契约缺省 60 分钟） */
const val INBOX_SNOOZE_MINUTES = 60

/** 收件箱动作的业务码（契约 409 族） */
const val INBOX_CODE_ALREADY_RESOLVED = 13903
const val INBOX_CODE_NO_ACTION = 13904
const val INBOX_CODE_CONFIRM_OFFLINE = 13905

/**
 * 动作失败的提示口径：13903 / 13904 后端中文说明已够用，原样透传；
 * 13905（确认通道未接）用固定文案，与网站同一句话。返回 null 表示用
 * 后端 message 即可。
 */
fun inboxActionErrorHint(businessCode: Int?): Int? = when (businessCode) {
    INBOX_CODE_CONFIRM_OFFLINE -> com.poachedegg.agentmate.R.string.inbox_confirm_offline_hint
    else -> null
}

// ---- 文案映射（返回字符串资源，界面 stringResource 取值） ----

/** 页签标题（带计数占位，如「全部（12）」）；与分类角标分开两套资源 */
fun tabLabelRes(tab: InboxTab): Int = when (tab) {
    InboxTab.ALL -> com.poachedegg.agentmate.R.string.inbox_tab_all
    InboxTab.REMINDER -> com.poachedegg.agentmate.R.string.inbox_tab_reminder
    InboxTab.CONFIRM -> com.poachedegg.agentmate.R.string.inbox_tab_confirm
    InboxTab.AUTOMATION -> com.poachedegg.agentmate.R.string.inbox_tab_automation
    InboxTab.FEED -> com.poachedegg.agentmate.R.string.inbox_tab_feed
}

/** 分类角标（notice 也可能出现：落在「全部」里的普通通知） */
fun inboxKindLabelRes(kind: InboxKind): Int = when (kind) {
    InboxKind.REMINDER -> com.poachedegg.agentmate.R.string.inbox_kind_reminder
    InboxKind.CONFIRM -> com.poachedegg.agentmate.R.string.inbox_kind_confirm
    InboxKind.AUTOMATION -> com.poachedegg.agentmate.R.string.inbox_kind_automation
    InboxKind.FEED -> com.poachedegg.agentmate.R.string.inbox_kind_feed
    InboxKind.NOTICE -> com.poachedegg.agentmate.R.string.inbox_kind_notice
}

/** 状态筛选页签 */
fun inboxStateLabelRes(state: InboxState): Int = when (state) {
    InboxState.OPEN -> com.poachedegg.agentmate.R.string.inbox_state_open
    InboxState.RESOLVED -> com.poachedegg.agentmate.R.string.inbox_state_resolved
    InboxState.ARCHIVED -> com.poachedegg.agentmate.R.string.inbox_state_archived
}

/** 处理结论徽标；未处理（null）不出徽标 */
fun inboxResolutionLabelRes(resolution: InboxResolution): Int = when (resolution) {
    InboxResolution.DONE -> com.poachedegg.agentmate.R.string.inbox_resolution_done
    InboxResolution.DISMISSED -> com.poachedegg.agentmate.R.string.inbox_resolution_dismissed
    InboxResolution.APPROVED -> com.poachedegg.agentmate.R.string.inbox_resolution_approved
    InboxResolution.REJECTED -> com.poachedegg.agentmate.R.string.inbox_resolution_rejected
    InboxResolution.EXPIRED -> com.poachedegg.agentmate.R.string.inbox_resolution_expired
}

/** 行内动作按钮文案；snooze 用固定档位的说法「推迟 1 小时」 */
fun inboxActionLabelRes(action: InboxAction): Int = when (action) {
    InboxAction.COMPLETE -> com.poachedegg.agentmate.R.string.inbox_action_complete
    InboxAction.SNOOZE -> com.poachedegg.agentmate.R.string.inbox_action_snooze_1h
    InboxAction.APPROVE, InboxAction.REJECT ->
        com.poachedegg.agentmate.R.string.inbox_kind_confirm
}
