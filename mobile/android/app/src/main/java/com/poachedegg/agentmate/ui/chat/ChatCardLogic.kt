package com.poachedegg.agentmate.ui.chat

import androidx.annotation.StringRes
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.ReminderCardAction
import com.poachedegg.agentmate.model.TaskCardAction
import java.time.LocalDateTime
import java.time.temporal.ChronoUnit

/**
 * 提醒卡片与来源小标的纯逻辑（T1 主对话）：文案资源映射、按钮 → 接口参数、
 * 「推迟到明天」的分钟数计算。全部无 Android 依赖，配 ChatCardLogicTest 单测。
 */

/**
 * 来源小标文案：origin ≠ chat 时显示在气泡上方；普通对话返回 null（不显示）。
 * origin=task 按卡片类型细分——task_confirm 卡显示「任务确认」，task 卡与
 * 兼容保留的 task_report 显示「任务汇报」（与网站端同口径）。
 */
@StringRes
internal fun originBadgeRes(origin: MessageOrigin, card: com.poachedegg.agentmate.model.MessageCard?): Int? =
    when (origin) {
        MessageOrigin.CHAT -> null
        MessageOrigin.REMINDER -> R.string.chat_origin_reminder
        MessageOrigin.AUTOMATION -> R.string.chat_origin_automation
        MessageOrigin.TASK ->
            if (card?.type == TaskCardAction.TYPE_TASK_CONFIRM) {
                R.string.chat_origin_task_confirm
            } else {
                R.string.chat_origin_task_report
            }
        MessageOrigin.TASK_REPORT -> R.string.chat_origin_task_report
        MessageOrigin.SYSTEM -> R.string.chat_origin_system
    }

/**
 * 助手消息操作条是否含「重新生成 / 评分」：系统主动插入的消息（origin ≠ chat）
 * 不是模型生成的回答，重新生成与评分都没有意义，只保留复制等只读操作。
 */
internal fun allowAssistantActions(origin: MessageOrigin): Boolean = origin == MessageOrigin.CHAT

/** 提醒卡按钮文案；未知 action 不渲染按钮（契约外的值降级处理） */
@StringRes
internal fun reminderActionLabelRes(action: String): Int? = when (action) {
    ReminderCardAction.COMPLETE -> R.string.chat_reminder_action_complete
    ReminderCardAction.SNOOZE_1H -> R.string.chat_reminder_action_snooze_1h
    ReminderCardAction.SNOOZE_TOMORROW -> R.string.chat_reminder_action_snooze_tomorrow
    else -> null
}

/**
 * automation_run 卡的状态文案（与自动化页运行记录同一批文案令牌）；
 * 契约外的开放取值返回 null，调用方原样展示状态原文（与网站端同口径）。
 */
@StringRes
internal fun automationRunStatusLabelRes(status: String?): Int? = when (status) {
    "success" -> R.string.automations_status_success
    "failed" -> R.string.automations_status_failed
    "timeout" -> R.string.automations_status_timeout
    "queued" -> R.string.automations_status_queued
    "running" -> R.string.automations_status_running
    "skipped" -> R.string.automations_status_skipped
    else -> null
}

/** automation_run 卡状态的配色归类：与自动化页 runStatusColor 同口径 */
internal enum class AutomationRunCardTone { PRIMARY, ERROR, NEUTRAL }

internal fun automationRunCardTone(status: String?): AutomationRunCardTone = when (status) {
    "success" -> AutomationRunCardTone.PRIMARY
    "failed", "timeout" -> AutomationRunCardTone.ERROR
    else -> AutomationRunCardTone.NEUTRAL
}

/**
 * 「推迟到明天」的 minutes：从现在到明天同一时刻的分钟数（自然日历加减一天，
 * 不受夏令时影响的墙钟口径，与网站端一致）。范围 1–1440，服务端上限 10080。
 */
internal fun minutesToTomorrowSameTime(now: LocalDateTime): Int =
    ChronoUnit.MINUTES.between(now, now.plusDays(1)).toInt().coerceIn(1, 1440)

/** 提醒卡按钮的一次点击状态：busy 防连点，done 后按钮置灰，error 透出后端中文说明 */
data class ReminderCardUi(
    val busy: Boolean = false,
    val done: Boolean = false,
    val error: String? = null,
)
