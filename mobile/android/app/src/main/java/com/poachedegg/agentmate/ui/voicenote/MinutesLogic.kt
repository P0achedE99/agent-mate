package com.poachedegg.agentmate.ui.voicenote

import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesActionItemDto
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesUpdateRequest
import com.poachedegg.agentmate.model.VoiceNoteMinutes
import com.poachedegg.agentmate.model.VoiceNoteMinutesActionItem
import com.poachedegg.agentmate.model.VoiceNoteMinutesTodoItemResult

/**
 * 会议纪要的纯逻辑口径（单测直接覆盖）：纪要 ↔ 可编辑草稿互转、保存体构造、
 * 建待办的请求体与勾选集合、逐条结果汇总。
 * 契约口径：PUT 是整份提交（整体替换）；事项的 id / todo_id 原样回传，
 * id 缺省时由服务端生成；topics / decisions 一行一条、整组替换。
 */

/** 可编辑形态的纪要事项；dueDate / todoId 原样透传（本端不编辑时间字段） */
data class MinutesItemDraft(
    /** 服务端生成的 UUID；新增条目在保存前为空（服务端补） */
    val id: String,
    val title: String,
    val owner: String,
    /** ISO-8601 或 null：编辑态不改，保存时原样带回 */
    val dueDate: String? = null,
    val todoId: String?,
)

/** 可编辑形态的纪要；topics / decisions 用多行文本（一行一条） */
data class MinutesDraft(
    val title: String,
    val summary: String,
    val topicsText: String,
    val decisionsText: String,
    val items: List<MinutesItemDraft>,
)

/** 多行文本 → 条目数组：去两端空白行，不保留空行 */
fun splitLines(text: String): List<String> =
    text.split('\n').map { it.trim() }.filter { it.isNotEmpty() }

/** 条目数组 → 多行文本（编辑用） */
fun joinLines(lines: List<String>): String = lines.joinToString("\n")

/** 纪要 → 可编辑草稿 */
fun minutesToDraft(minutes: VoiceNoteMinutes): MinutesDraft = MinutesDraft(
    title = minutes.title,
    summary = minutes.summary,
    topicsText = joinLines(minutes.topics),
    decisionsText = joinLines(minutes.decisions),
    items = minutes.actionItems.map { item ->
        MinutesItemDraft(
            id = item.id,
            title = item.title,
            owner = item.owner.orEmpty(),
            dueDate = item.dueDate,
            todoId = item.todoId,
        )
    },
)

/** 草稿本地校验错误（契约 422/13301 的客户端前置拦截） */
enum class MinutesDraftError {
    /** 标题为空或超过 200 字 */
    TITLE_INVALID,

    /** 摘要超过 4000 字 */
    SUMMARY_TOO_LONG,

    /** 讨论要点或决议超过 30 条，或单项超过 500 字 */
    LINES_INVALID,

    /** 某条事项的标题为空或超过 200 字（后端会拒整份提交） */
    ITEM_TITLE_INVALID,

    /** 事项超过 50 条 */
    ITEMS_TOO_MANY,
}

/** 契约上限（与 openapi.yaml 一致） */
const val MINUTES_TITLE_MAX = 200
const val MINUTES_SUMMARY_MAX = 4000
const val MINUTES_LINES_MAX = 30
const val MINUTES_LINE_MAX = 500
const val MINUTES_ITEMS_MAX = 50

/** 单组多行文本的校验：条数与单条长度 */
private fun linesValid(text: String): Boolean {
    val lines = splitLines(text)
    return lines.size <= MINUTES_LINES_MAX && lines.all { it.length <= MINUTES_LINE_MAX }
}

/**
 * 草稿 → PUT 保存体（整份提交）。first 为 null 表示校验不过，second 给具体
 * 错误（调用方给本地提示）；事项标题为空的条目按错误处理而不是悄悄丢弃
 * （后端会因空标题拒整份提交，客户端提前拦住更说得清）。owner 空串归一为
 * null；id 为空的条目不带 id（服务端生成）；todoId 原样回传。
 */
fun draftToMinutesUpdate(draft: MinutesDraft): Pair<VoiceNoteMinutesUpdateRequest?, MinutesDraftError?> {
    val title = draft.title.trim()
    if (title.isEmpty() || title.length > MINUTES_TITLE_MAX) {
        return null to MinutesDraftError.TITLE_INVALID
    }
    if (draft.summary.length > MINUTES_SUMMARY_MAX) {
        return null to MinutesDraftError.SUMMARY_TOO_LONG
    }
    if (!linesValid(draft.topicsText) || !linesValid(draft.decisionsText)) {
        return null to MinutesDraftError.LINES_INVALID
    }
    if (draft.items.size > MINUTES_ITEMS_MAX) {
        return null to MinutesDraftError.ITEMS_TOO_MANY
    }
    draft.items.forEach { item ->
        val itemTitle = item.title.trim()
        if (itemTitle.isEmpty() || itemTitle.length > MINUTES_TITLE_MAX) {
            return null to MinutesDraftError.ITEM_TITLE_INVALID
        }
    }
    val body = VoiceNoteMinutesUpdateRequest(
        title = title,
        summary = draft.summary.trim(),
        topics = splitLines(draft.topicsText),
        decisions = splitLines(draft.decisionsText),
        actionItems = draft.items.map { item ->
            VoiceNoteMinutesActionItemDto(
                id = item.id.takeIf { it.isNotBlank() },
                title = item.title.trim(),
                owner = item.owner.trim().takeIf { it.isNotEmpty() },
                dueDate = item.dueDate,
                todoId = item.todoId,
            )
        },
    )
    return body to null
}

/**
 * 建待办的请求体口径：
 * - 没勾选 → null：整个请求体省略，契约语义是「全部还没有建成的事项」；
 * - 有勾选 → 只建勾选里还没建成的（id 列表）。注意可能是空列表——勾的全是
 *   已建条目时没有要建的东西，此时**不能**把空列表升格成省略（省略=全部
 *   未建，会建出一堆没勾的），调用方要按「不发请求」处理。
 */
fun buildMinutesTodosBody(items: List<VoiceNoteMinutesActionItem>, selectedIds: Set<String>): List<String>? {
    if (selectedIds.isEmpty()) return null
    return items.filter { it.id in selectedIds && !it.isBuilt }.map { it.id }
}

/** 勾选集合的切换（不可变更新，Compose 状态用） */
fun toggleSelection(selected: Set<String>, itemId: String): Set<String> =
    if (itemId in selected) selected - itemId else selected + itemId

/** 建待办结果的汇总：成功条数与失败明细（itemId → 中文原因） */
data class MinutesTodosOutcome(val okCount: Int, val failures: List<Pair<String, String>>)

fun summarizeTodosResults(results: List<VoiceNoteMinutesTodoItemResult>): MinutesTodosOutcome {
    val failures = results.filterNot { it.ok }.map { it.itemId to it.reason.orEmpty() }
    return MinutesTodosOutcome(okCount = results.count { it.ok }, failures = failures)
}

// ---- 文案映射（返回字符串资源，界面 stringResource 取值） ----

/** 纪要来源徽标：AI 生成 / 手动编辑 */
fun minutesSourceLabelRes(source: com.poachedegg.agentmate.model.VoiceNoteMinutesSource): Int =
    when (source) {
        com.poachedegg.agentmate.model.VoiceNoteMinutesSource.AUTO ->
            com.poachedegg.agentmate.R.string.voicenote_minutes_source_auto
        com.poachedegg.agentmate.model.VoiceNoteMinutesSource.MANUAL ->
            com.poachedegg.agentmate.R.string.voicenote_minutes_source_manual
    }

/** 草稿本地校验错误 → 具体字段的提示 */
fun minutesDraftErrorRes(error: MinutesDraftError): Int = when (error) {
    MinutesDraftError.TITLE_INVALID ->
        com.poachedegg.agentmate.R.string.voicenote_minutes_error_title
    MinutesDraftError.SUMMARY_TOO_LONG ->
        com.poachedegg.agentmate.R.string.voicenote_minutes_error_summary
    MinutesDraftError.LINES_INVALID ->
        com.poachedegg.agentmate.R.string.voicenote_minutes_error_lines
    MinutesDraftError.ITEMS_TOO_MANY ->
        com.poachedegg.agentmate.R.string.voicenote_minutes_error_items_count
    MinutesDraftError.ITEM_TITLE_INVALID ->
        com.poachedegg.agentmate.R.string.voicenote_minutes_error_item_title
}
