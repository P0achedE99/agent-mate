package com.poachedegg.agentmate.ui.todo

import com.poachedegg.agentmate.data.remote.dto.RepeatFreq
import com.poachedegg.agentmate.data.remote.dto.RepeatRule
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskDraft
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import java.time.LocalDateTime
import java.time.ZoneId
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 待办表单纯逻辑单测：前置校验（提醒不晚于截止、提醒为空不带重复规则等）、
 * 提交入参组装（ISO 带时区、until / count 二选一）、编辑 / 解析回填与过期判断。
 */
class TodoFormLogicTest {

    private val zone = ZoneId.of("Asia/Shanghai")

    private fun validForm(): TodoFormState = TodoFormState(
        title = "交报告",
        dueAt = LocalDateTime.of(2026, 12, 1, 18, 0),
        remindAt = LocalDateTime.of(2026, 12, 1, 17, 30),
    )

    @Test
    fun `标题必填`() {
        assertEquals(TodoFormError.TITLE_REQUIRED, validateTodoForm(validForm().copy(title = "  ")))
    }

    @Test
    fun `提醒时间不能晚于截止时间`() {
        val form = validForm().copy(
            remindAt = LocalDateTime.of(2026, 12, 1, 18, 1),
        )
        assertEquals(TodoFormError.REMIND_AFTER_DUE, validateTodoForm(form))
    }

    @Test
    fun `没有提醒时间不能带重复规则`() {
        val form = validForm().copy(
            remindAt = null,
            freq = TodoRepeatFreq.DAILY,
        )
        assertEquals(TodoFormError.REPEAT_WITHOUT_REMIND, validateTodoForm(form))
    }

    @Test
    fun `间隔与次数必须在契约范围内`() {
        assertEquals(
            TodoFormError.INTERVAL_INVALID,
            validateTodoForm(validForm().copy(freq = TodoRepeatFreq.WEEKLY, intervalText = "0")),
        )
        assertEquals(
            TodoFormError.INTERVAL_INVALID,
            validateTodoForm(validForm().copy(freq = TodoRepeatFreq.WEEKLY, intervalText = "13")),
        )
        assertEquals(
            TodoFormError.INTERVAL_INVALID,
            validateTodoForm(validForm().copy(freq = TodoRepeatFreq.WEEKLY, intervalText = "abc")),
        )
        assertEquals(
            TodoFormError.COUNT_INVALID,
            validateTodoForm(
                validForm().copy(
                    freq = TodoRepeatFreq.DAILY,
                    endMode = TodoEndMode.COUNT,
                    countText = "366",
                ),
            ),
        )
        assertEquals(
            TodoFormError.UNTIL_REQUIRED,
            validateTodoForm(
                validForm().copy(freq = TodoRepeatFreq.DAILY, endMode = TodoEndMode.UNTIL, until = null),
            ),
        )
    }

    @Test
    fun `合法表单通过校验`() {
        assertNull(validateTodoForm(validForm()))
        assertNull(
            validateTodoForm(
                validForm().copy(
                    freq = TodoRepeatFreq.WEEKLY,
                    intervalText = "2",
                    endMode = TodoEndMode.COUNT,
                    countText = "10",
                ),
            ),
        )
    }

    @Test
    fun `提交入参带时区且 until 与 count 二选一`() {
        val input = toTaskFormInput(
            validForm().copy(
                notes = "  附上会议纪要  ",
                freq = TodoRepeatFreq.DAILY,
                endMode = TodoEndMode.UNTIL,
                until = LocalDateTime.of(2026, 12, 31, 9, 0),
            ),
            zone,
        )
        assertEquals("交报告", input.title)
        assertEquals("附上会议纪要", input.notes)
        assertEquals("2026-12-01T18:00:00+08:00", input.dueAt)
        assertEquals("2026-12-01T17:30:00+08:00", input.remindAt)
        assertEquals(RepeatFreq.DAILY, input.repeatRule?.freq)
        assertEquals("2026-12-31T09:00:00+08:00", input.repeatRule?.until)
        assertNull(input.repeatRule?.count)

        // 结束方式换成次数后，until 不再出现
        val countInput = toTaskFormInput(
            validForm().copy(
                freq = TodoRepeatFreq.WEEKLY,
                intervalText = "2",
                endMode = TodoEndMode.COUNT,
                countText = "6",
            ),
            zone,
        )
        assertNull(countInput.repeatRule?.until)
        assertEquals(6, countInput.repeatRule?.count)
        assertEquals(2, countInput.repeatRule?.interval)

        // 不重复时不生成规则
        assertNull(toTaskFormInput(validForm(), zone).repeatRule)
    }

    @Test
    fun `编辑回填后表单与原值对得上`() {
        val task = Task(
            id = "t1",
            title = "交报告",
            notes = "备注",
            dueAt = "2026-12-01T18:00:00+08:00",
            remindAt = "2026-12-01T17:30:00+08:00",
            repeatRule = RepeatRule(freq = RepeatFreq.WEEKLY, interval = 2, count = 6),
            status = TaskStatus.PENDING,
            completedAt = null,
            createdAt = "2026-11-27T00:00:00+08:00",
        )
        val form = formFromTask(task, zone)
        assertEquals("t1", form.editingId)
        assertEquals(LocalDateTime.of(2026, 12, 1, 18, 0), form.dueAt)
        assertEquals(LocalDateTime.of(2026, 12, 1, 17, 30), form.remindAt)
        assertEquals(TodoRepeatFreq.WEEKLY, form.freq)
        assertEquals("2", form.intervalText)
        assertEquals(TodoEndMode.COUNT, form.endMode)
        assertEquals("6", form.countText)

        // 回填后原样提交，与原值一致（同一时刻、同一规则）
        val input = toTaskFormInput(form, zone)
        assertEquals("2026-12-01T18:00:00+08:00", input.dueAt)
        assertEquals(RepeatFreq.WEEKLY, input.repeatRule?.freq)
        assertEquals(6, input.repeatRule?.count)
    }

    @Test
    fun `解析草稿回填新建表单缺省字段留空`() {
        val form = formFromDraft(
            TaskDraft(
                title = "买牛奶",
                notes = null,
                dueAt = "2026-11-28T20:00:00+08:00",
                remindAt = null,
                repeatRule = null,
            ),
            zone,
        )
        assertEquals("买牛奶", form.title)
        assertEquals("", form.notes)
        assertEquals(LocalDateTime.of(2026, 11, 28, 20, 0), form.dueAt)
        assertNull(form.remindAt)
        assertEquals(TodoRepeatFreq.NONE, form.freq)
    }

    @Test
    fun `过期判断只看待办状态与截止时间`() {
        fun taskOf(status: TaskStatus, dueAt: String?) = Task(
            id = "t",
            title = "任务",
            notes = "",
            dueAt = dueAt,
            remindAt = null,
            repeatRule = null,
            status = status,
            completedAt = null,
            createdAt = "2026-11-27T00:00:00+08:00",
        )
        val now = LocalDateTime.of(2026, 11, 28, 12, 0)
        assertTrue(isOverdue(taskOf(TaskStatus.PENDING, "2026-11-28T11:00:00+08:00"), now, zone))
        assertFalse(isOverdue(taskOf(TaskStatus.PENDING, "2026-11-28T13:00:00+08:00"), now, zone))
        assertFalse(isOverdue(taskOf(TaskStatus.DONE, "2026-11-28T11:00:00+08:00"), now, zone))
        assertFalse(isOverdue(taskOf(TaskStatus.PENDING, null), now, zone))
    }
}
