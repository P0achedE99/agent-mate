package com.poachedegg.agentmate.ui.voicenote

import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesUpdateRequest
import com.poachedegg.agentmate.model.VoiceNoteMinutes
import com.poachedegg.agentmate.model.VoiceNoteMinutesActionItem
import com.poachedegg.agentmate.model.VoiceNoteMinutesSource
import com.poachedegg.agentmate.model.VoiceNoteMinutesTodoItemResult
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 会议纪要纯逻辑单测：纪要 ↔ 可编辑草稿互转（含 due_date / todo_id 透传）、
 * 保存体构造与本地校验、建待办请求体（勾选与省略口径）、勾选集合切换、
 * 逐条结果汇总、文案映射。
 */
class MinutesLogicTest {

    private fun minutes(
        title: String = "周会",
        summary: String = "讨论了排期",
        topics: List<String> = listOf("排期讨论", "风险同步"),
        decisions: List<String> = listOf("下周一上线"),
        items: List<VoiceNoteMinutesActionItem> = listOf(
            VoiceNoteMinutesActionItem(id = "i-1", title = "写周报", owner = "小明", dueDate = "2026-11-30T18:00:00+08:00", todoId = null),
            VoiceNoteMinutesActionItem(id = "i-2", title = "订会议室", owner = null, dueDate = null, todoId = "todo-9"),
        ),
        source: VoiceNoteMinutesSource = VoiceNoteMinutesSource.AUTO,
    ) = VoiceNoteMinutes(
        noteId = "note-1",
        title = title,
        summary = summary,
        topics = topics,
        decisions = decisions,
        actionItems = items,
        source = source,
        createdAt = "2026-11-28T09:00:00+08:00",
        updatedAt = "2026-11-28T09:00:00+08:00",
    )

    // ---- 互转 ----

    @Test
    fun `纪要转草稿保留全部内容`() {
        val draft = minutesToDraft(minutes())
        assertEquals("周会", draft.title)
        assertEquals("讨论了排期", draft.summary)
        assertEquals("排期讨论\n风险同步", draft.topicsText)
        assertEquals("下周一上线", draft.decisionsText)
        assertEquals(2, draft.items.size)
        assertEquals("小明", draft.items[0].owner)
        assertEquals("2026-11-30T18:00:00+08:00", draft.items[0].dueDate)
        assertNull(draft.items[0].todoId)
        assertEquals("todo-9", draft.items[1].todoId)
    }

    @Test
    fun `草稿转保存体整份提交且透传id与todo_id`() {
        val draft = minutesToDraft(minutes())
        val (body, error) = draftToMinutesUpdate(draft)
        assertNull(error)
        body!!
        assertEquals("周会", body.title)
        assertEquals("讨论了排期", body.summary)
        assertEquals(listOf("排期讨论", "风险同步"), body.topics)
        assertEquals(2, body.actionItems?.size)
        val first = body.actionItems!![0]
        assertEquals("i-1", first.id)
        assertEquals("写周报", first.title)
        assertEquals("小明", first.owner)
        // due_date 原样透传，保存不会抹掉截止时间
        assertEquals("2026-11-30T18:00:00+08:00", first.dueDate)
        assertNull(first.todoId)
        assertEquals("todo-9", body.actionItems!![1].todoId)
    }

    @Test
    fun `多行文本往返一致`() {
        val lines = listOf("第一条", "第二条", "第三条")
        assertEquals(lines, splitLines(joinLines(lines)))
    }

    @Test
    fun `多行文本切分忽略空白行并去掉两端空白`() {
        assertEquals(listOf("甲", "乙"), splitLines("  甲 \n\n \n乙\n"))
        assertTrue(splitLines("   \n \n").isEmpty())
    }

    // ---- 本地校验 ----

    @Test
    fun `标题为空或超长拒绝保存`() {
        val blank = minutesToDraft(minutes(title = "   "))
        assertEquals(MinutesDraftError.TITLE_INVALID, draftToMinutesUpdate(blank).second)
        val tooLong = minutesToDraft(minutes(title = "标".repeat(MINUTES_TITLE_MAX + 1)))
        assertEquals(MinutesDraftError.TITLE_INVALID, draftToMinutesUpdate(tooLong).second)
    }

    @Test
    fun `摘要超长拒绝保存`() {
        val draft = minutesToDraft(minutes(summary = "字".repeat(MINUTES_SUMMARY_MAX + 1)))
        assertEquals(MinutesDraftError.SUMMARY_TOO_LONG, draftToMinutesUpdate(draft).second)
    }

    @Test
    fun `要点条数或单条超长拒绝保存`() {
        val tooMany = minutesToDraft(minutes(topics = (1..MINUTES_LINES_MAX + 1).map { "第$it 条" }))
        assertEquals(MinutesDraftError.LINES_INVALID, draftToMinutesUpdate(tooMany).second)
        val tooLongLine = minutesToDraft(minutes(topics = listOf("长".repeat(MINUTES_LINE_MAX + 1))))
        assertEquals(MinutesDraftError.LINES_INVALID, draftToMinutesUpdate(tooLongLine).second)
    }

    @Test
    fun `事项标题为空拒绝保存`() {
        val draft = minutesToDraft(minutes(items = listOf(VoiceNoteMinutesActionItem(id = "i", title = "  ", owner = null, dueDate = null, todoId = null))))
        assertEquals(MinutesDraftError.ITEM_TITLE_INVALID, draftToMinutesUpdate(draft).second)
    }

    @Test
    fun `事项超数拒绝保存`() {
        val items = (1..MINUTES_ITEMS_MAX + 1).map {
            VoiceNoteMinutesActionItem(id = "i$it", title = "事项$it", owner = null, dueDate = null, todoId = null)
        }
        val draft = minutesToDraft(minutes(items = items))
        assertEquals(MinutesDraftError.ITEMS_TOO_MANY, draftToMinutesUpdate(draft).second)
    }

    @Test
    fun `负责人空串归一为null`() {
        val draft = minutesToDraft(minutes()).let {
            it.copy(items = it.items.mapIndexed { i, item -> if (i == 1) item.copy(owner = "  ") else item })
        }
        val (body, _) = draftToMinutesUpdate(draft)
        assertNull(body!!.actionItems!![1].owner)
    }

    // ---- 建待办 ----

    @Test
    fun `建待办请求体按勾选且跳过已建条目`() {
        val items = minutes().actionItems
        val body = buildMinutesTodosBody(items, selectedIds = setOf("i-1", "i-2"))
        // i-2 已建成待办：勾了也不进请求体
        assertEquals(listOf("i-1"), body)
    }

    @Test
    fun `没勾选返回null表示请求体省略即全部未建`() {
        assertNull(buildMinutesTodosBody(minutes().actionItems, selectedIds = emptySet()))
    }

    @Test
    fun `只勾已建条目得到空列表_调用方不发请求`() {
        // 空列表 ≠ null：绝不能升格成省略（省略=全部未建），必须按「没有要建的」跳过
        val body = buildMinutesTodosBody(minutes().actionItems, selectedIds = setOf("i-2"))
        assertTrue(body!!.isEmpty())
    }

    @Test
    fun `勾选集合切换`() {
        var selected = emptySet<String>()
        selected = toggleSelection(selected, "a")
        assertEquals(setOf("a"), selected)
        selected = toggleSelection(selected, "b")
        assertEquals(setOf("a", "b"), selected)
        selected = toggleSelection(selected, "a")
        assertEquals(setOf("b"), selected)
    }

    @Test
    fun `建待办结果汇总`() {
        val outcome = summarizeTodosResults(
            listOf(
                VoiceNoteMinutesTodoItemResult(itemId = "i-1", ok = true, todoId = "t-1", reason = null),
                VoiceNoteMinutesTodoItemResult(itemId = "i-2", ok = true, todoId = "t-2", reason = null),
                VoiceNoteMinutesTodoItemResult(itemId = "i-3", ok = false, todoId = null, reason = "标题为空"),
            ),
        )
        assertEquals(2, outcome.okCount)
        assertEquals(listOf("i-3" to "标题为空"), outcome.failures)
    }

    @Test
    fun `已建成待办标记跟todo_id走`() {
        assertTrue(minutes().actionItems[1].isBuilt)
        assertTrue(!minutes().actionItems[0].isBuilt)
    }

    // ---- 文案映射 ----

    @Test
    fun `文案映射覆盖来源与全部校验错误`() {
        assertEquals(
            com.poachedegg.agentmate.R.string.voicenote_minutes_source_auto,
            minutesSourceLabelRes(VoiceNoteMinutesSource.AUTO),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.voicenote_minutes_source_manual,
            minutesSourceLabelRes(VoiceNoteMinutesSource.MANUAL),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.voicenote_minutes_error_title,
            minutesDraftErrorRes(MinutesDraftError.TITLE_INVALID),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.voicenote_minutes_error_summary,
            minutesDraftErrorRes(MinutesDraftError.SUMMARY_TOO_LONG),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.voicenote_minutes_error_lines,
            minutesDraftErrorRes(MinutesDraftError.LINES_INVALID),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.voicenote_minutes_error_items_count,
            minutesDraftErrorRes(MinutesDraftError.ITEMS_TOO_MANY),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.voicenote_minutes_error_item_title,
            minutesDraftErrorRes(MinutesDraftError.ITEM_TITLE_INVALID),
        )
    }

    @Test
    fun `来源未知取值兜底为auto`() {
        assertEquals(VoiceNoteMinutesSource.AUTO, VoiceNoteMinutesSource.fromWire("weird"))
        assertEquals(VoiceNoteMinutesSource.MANUAL, VoiceNoteMinutesSource.fromWire("manual"))
    }

    /** 保存体在本地校验通过时一定是完整请求（整份提交） */
    @Test
    fun `保存体是整份提交`() {
        val draft = MinutesDraft(
            title = "新标题",
            summary = "",
            topicsText = "",
            decisionsText = "",
            items = emptyList(),
        )
        val (body, _) = draftToMinutesUpdate(draft)
        assertTrue(body is VoiceNoteMinutesUpdateRequest)
        assertEquals("新标题", body!!.title)
        assertEquals("", body.summary)
        assertTrue(body.topics!!.isEmpty())
        assertTrue(body.actionItems!!.isEmpty())
    }
}
