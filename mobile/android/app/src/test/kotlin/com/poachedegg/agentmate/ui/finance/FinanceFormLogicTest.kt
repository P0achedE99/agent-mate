package com.poachedegg.agentmate.ui.finance

import com.poachedegg.agentmate.data.remote.dto.ExpenseDirection
import com.poachedegg.agentmate.data.remote.dto.ExpenseInput
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.ZoneId
import java.time.ZoneOffset
import java.time.OffsetDateTime
import java.util.TimeZone
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Before
import org.junit.Test

/**
 * 记账表单纯逻辑单测：金额的元 ↔ 分换算（十进制文本，不经浮点）、
 * 前置校验、月份键与区间、按天分组与修改 patch 的最小字段。
 */
class FinanceFormLogicTest {

    private val zone = ZoneId.of("Asia/Shanghai")
    private var previousTimeZone: TimeZone? = null

    // 回填表单与生成 patch 走的是设备时区，而期望值都按东八区写死；CI 运行器的
    // 默认时区是 UTC，不钉住的话「12:30+08:00」会回填成本地的 04:30。用完恢复原时区。
    @Before
    fun pinDeviceTimeZone() {
        previousTimeZone = TimeZone.getDefault()
        TimeZone.setDefault(TimeZone.getTimeZone("Asia/Shanghai"))
    }

    @After
    fun restoreTimeZone() {
        TimeZone.setDefault(previousTimeZone)
    }

    // ---- 金额换算 ----

    @Test
    fun `35点5 换算成 3550 分`() {
        assertEquals(3550L, yuanTextToMinor("35.5"))
    }

    @Test
    fun `常见金额格式换算`() {
        assertEquals(3500L, yuanTextToMinor("35"))
        assertEquals(5L, yuanTextToMinor("0.05"))
        assertEquals(1234L, yuanTextToMinor("12.34"))
        // 首尾空白先去掉再换算
        assertEquals(700L, yuanTextToMinor(" 7 "))
    }

    @Test
    fun `0点1 加 0点2 不出现浮点误差`() {
        val minor = yuanTextToMinor("0.1")!! + yuanTextToMinor("0.2")!!
        assertEquals(30L, minor)
        assertEquals("0.30", minorToYuanText(minor))
    }

    @Test
    fun `非法输入一律返回 null`() {
        // 空串、非数字、负号、逗号、算式、三位小数、全零都不是合法金额
        listOf("", " ", "abc", "-5", "1,234", "1+2", "1.234", ".5", "5.", "0", "0.00").forEach {
            assertNull("期望 \"$it\" 被拒绝", yuanTextToMinor(it))
        }
    }

    @Test
    fun `超出契约上限返回 null`() {
        // 恰好 100 亿分（= 1 亿元）是允许的上限
        assertEquals(MAX_AMOUNT_MINOR, yuanTextToMinor("100000000"))
        assertNull(yuanTextToMinor("100000000.01"))
        assertNull(yuanTextToMinor("999999999999"))
    }

    @Test
    fun `分换回元文本固定两位小数`() {
        assertEquals("35.50", minorToYuanText(3550))
        assertEquals("0.05", minorToYuanText(5))
        assertEquals("0.30", minorToYuanText(30))
        assertEquals("100000000.00", minorToYuanText(MAX_AMOUNT_MINOR))
    }

    // ---- 前置校验 ----

    @Test
    fun `表单前置校验逐项拦截`() {
        assertEquals(
            FinanceFormError.AMOUNT_REQUIRED,
            validateExpenseForm(ExpenseFormState(amount = "")),
        )
        assertEquals(
            FinanceFormError.AMOUNT_INVALID,
            validateExpenseForm(ExpenseFormState(amount = "abc")),
        )
        assertEquals(
            FinanceFormError.AMOUNT_INVALID,
            validateExpenseForm(ExpenseFormState(amount = "1.234")),
        )
        assertEquals(
            FinanceFormError.AMOUNT_INVALID,
            validateExpenseForm(ExpenseFormState(amount = "0")),
        )
        assertEquals(
            FinanceFormError.AMOUNT_TOO_LARGE,
            validateExpenseForm(ExpenseFormState(amount = "100000000.01")),
        )
        assertEquals(
            FinanceFormError.NOTE_TOO_LONG,
            validateExpenseForm(ExpenseFormState(amount = "12", note = "长".repeat(501))),
        )
        assertNull(validateExpenseForm(ExpenseFormState(amount = " 35.50 ", note = "午饭")))
    }

    @Test
    fun `方向切换时非法分类落回 other`() {
        val switched = switchDirection(ExpenseFormState(category = "food"), ExpenseDirection.INCOME)
        assertEquals("other", switched.category)
        // 原分类在新方向合法时保留
        val kept = switchDirection(ExpenseFormState(category = "salary"), ExpenseDirection.INCOME)
        assertEquals("salary", kept.category)
    }

    @Test
    fun `解析结果回填表单`() {
        val form = formFromExpenseInput(
            ExpenseInput(
                amountMinor = 2350,
                direction = ExpenseDirection.INCOME,
                category = "food", // 收入方向的非法分类，落回 other
                occurredAt = "2026-11-27T12:30:00+08:00",
                note = "工资外快",
            ),
        )
        assertEquals("23.50", form.amount)
        assertEquals(ExpenseDirection.INCOME, form.direction)
        assertEquals("other", form.category)
        assertEquals(LocalDateTime.of(2026, 11, 27, 12, 30), form.occurredAt)
        assertEquals("工资外快", form.note)
    }

    // ---- 月份 ----

    @Test
    fun `月份键生成与加减月跨年进退位`() {
        assertEquals("2026-02", monthKeyOf(LocalDate.of(2026, 2, 8)))
        assertEquals("2025-12", addMonths("2026-01", -1))
        assertEquals("2026-02", addMonths("2025-12", 2))
        assertEquals("2027-01", addMonths("2026-11", 2))
    }

    @Test
    fun `月份区间覆盖整月且带本机时区偏移`() {
        val range = monthRange("2026-02", zone)
        assertEquals(
            OffsetDateTime.of(2026, 2, 1, 0, 0, 0, 0, ZoneOffset.of("+08:00")),
            range.from,
        )
        assertEquals(
            OffsetDateTime.of(2026, 2, 28, 23, 59, 59, 999_000_000, ZoneOffset.of("+08:00")),
            range.to,
        )
    }

    // ---- 分组与修改 patch ----

    private fun expense(id: String, minor: Long, direction: ExpenseDirection, occurredAt: String) =
        com.poachedegg.agentmate.data.remote.dto.Expense(
            id = id,
            amountMinor = minor,
            currency = "CNY",
            direction = direction,
            category = "food",
            occurredAt = occurredAt,
            note = "",
        )

    @Test
    fun `按天分组保持顺序并算出当天收支`() {
        val groups = groupByDay(
            listOf(
                expense("a", 1000, ExpenseDirection.EXPENSE, "2026-11-27T09:00:00+08:00"),
                expense("b", 500, ExpenseDirection.EXPENSE, "2026-11-27T01:00:00Z"), // 同日（东八区 09:00）
                expense("c", 2000, ExpenseDirection.INCOME, "2026-11-26T23:00:00+08:00"),
            ),
            zone,
        )
        assertEquals(2, groups.size)
        assertEquals(LocalDate.of(2026, 11, 27), groups[0].date)
        assertEquals(listOf("a", "b"), groups[0].items.map { it.id })
        assertEquals(1500L, groups[0].expenseMinor)
        assertEquals(0L, groups[0].incomeMinor)
        assertEquals(LocalDate.of(2026, 11, 26), groups[1].date)
        assertEquals(2000L, groups[1].incomeMinor)
    }

    @Test
    fun `修改只提交变化的字段`() {
        val original = expense(
            id = "e1",
            minor = 3550,
            direction = ExpenseDirection.EXPENSE,
            occurredAt = "2026-03-01T12:30:45+08:00", // 带秒
        )
        // 表单回填后时间只有分钟精度，未改动时不发 occurred_at（避免把秒悄悄截成 0）
        val unchangedTime = formFromExpense(original)
        val patch = formToPatch(unchangedTime.copy(amount = "50"), original)
        assertEquals(5000L, patch.amountMinor)
        assertNull(patch.direction)
        assertNull(patch.category)
        assertNull(patch.occurredAt)
        assertNull(patch.note)

        // 只补了首尾空格的备注不算变化
        val noteOnly = formToPatch(formFromExpense(original).copy(note = "  "), original)
        assertNull(noteOnly.amountMinor)
    }

    @Test
    fun `修改时间或方向时对应字段进 patch`() {
        val original = expense(
            id = "e2",
            minor = 1000,
            direction = ExpenseDirection.EXPENSE,
            occurredAt = "2026-03-01T12:30:00+08:00",
        )
        val form = formFromExpense(original)
        val timeChanged = formToPatch(
            form.copy(occurredAt = LocalDateTime.of(2026, 3, 2, 8, 0)),
            original,
        )
        assertEquals("2026-03-02T08:00:00+08:00", timeChanged.occurredAt)

        val directionChanged = formToPatch(form.copy(direction = ExpenseDirection.INCOME, category = "salary"), original)
        assertEquals(ExpenseDirection.INCOME, directionChanged.direction)
        assertEquals("salary", directionChanged.category)
    }
}
