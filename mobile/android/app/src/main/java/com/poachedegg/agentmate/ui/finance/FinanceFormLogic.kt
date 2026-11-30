package com.poachedegg.agentmate.ui.finance

import com.poachedegg.agentmate.data.remote.dto.Expense
import com.poachedegg.agentmate.data.remote.dto.ExpenseDirection
import com.poachedegg.agentmate.data.remote.dto.ExpenseInput
import com.poachedegg.agentmate.data.remote.dto.ExpensePatch
import com.poachedegg.agentmate.ui.components.parseApiDateTime
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.LocalTime
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter

/**
 * 记账表单的纯逻辑（无 Android 依赖，JVM 单测覆盖）。金额口径与后端一致：
 * 库里是整数「分」，界面输入输出是「元」的十进制文本（最多两位小数），
 * 换算全程走字符串 / 整数运算，不经浮点——0.1 + 0.2 这类误差在源头就不会出现。
 */

/** 契约上限：单笔金额 100 亿分（= 1 亿元） */
const val MAX_AMOUNT_MINOR = 10_000_000_000L

/** 支出分类固定清单（与契约 ExpenseCategory 一致） */
val EXPENSE_CATEGORIES = listOf(
    "food", "transport", "shopping", "housing", "entertainment",
    "medical", "education", "social", "other",
)

/** 收入分类固定清单（与契约 IncomeCategory 一致） */
val INCOME_CATEGORIES = listOf("salary", "bonus", "investment", "other")

/** 分类是否属于该方向的固定清单（后端对不匹配的组合返回 422，客户端先拦） */
fun categoriesOf(direction: ExpenseDirection): List<String> = when (direction) {
    ExpenseDirection.EXPENSE -> EXPENSE_CATEGORIES
    ExpenseDirection.INCOME -> INCOME_CATEGORIES
}

fun categoryIsValid(direction: ExpenseDirection, category: String): Boolean =
    categoriesOf(direction).contains(category)

/**
 * 元的十进制文本 → 分。只接受「整数部分（≤12 位）+ 至多两位小数」的纯数字串；
 * 金额为 0 或超出契约上限返回 null（负号、逗号、算式等一律不收）。
 */
fun yuanTextToMinor(text: String): Long? {
    val match = Regex("^(\\d{1,12})(?:\\.(\\d{1,2}))?$").matchEntire(text.trim()) ?: return null
    val whole = match.groupValues[1].toLong()
    val fracText = match.groupValues[2]
    val frac = if (fracText.isEmpty()) 0L else fracText.padEnd(2, '0').toLong()
    val minor = whole * 100 + frac
    if (minor == 0L || minor > MAX_AMOUNT_MINOR) return null
    return minor
}

/** 分 → 元的十进制文本（固定两位小数）；金额恒为正，不考虑负数 */
fun minorToYuanText(minor: Long): String {
    val whole = minor / 100
    val frac = minor % 100
    return "$whole.${frac.toString().padStart(2, '0')}"
}

/** 表单校验错误（逐项短路，第一条错误即返回） */
enum class FinanceFormError {
    AMOUNT_REQUIRED,
    AMOUNT_INVALID,
    AMOUNT_TOO_LARGE,
    NOTE_TOO_LONG,
}

/** 表单状态：金额存「元」的文本，发生时间是本地墙上时间（null = 按现在） */
data class ExpenseFormState(
    /** 非 null 表示在编辑这笔流水 */
    val editingId: String? = null,
    val amount: String = "",
    val direction: ExpenseDirection = ExpenseDirection.EXPENSE,
    /** 分类键；只放当前方向清单里的值 */
    val category: String = "other",
    val occurredAt: LocalDateTime? = null,
    val note: String = "",
)

/** 新建空表单：支出 / 其他分类，发生时间留空按现在 */
fun emptyExpenseForm(): ExpenseFormState = ExpenseFormState()

/** 切换收支方向；原分类不属于新方向的清单时落回 other */
fun switchDirection(form: ExpenseFormState, direction: ExpenseDirection): ExpenseFormState =
    form.copy(
        direction = direction,
        category = if (categoryIsValid(direction, form.category)) form.category else "other",
    )

/** 一句话解析结果回填表单；金额换回元的文本，非法分类落回 other */
fun formFromExpenseInput(input: ExpenseInput): ExpenseFormState {
    val direction = input.direction
    return ExpenseFormState(
        amount = minorToYuanText(input.amountMinor),
        direction = direction,
        category = if (categoryIsValid(direction, input.category)) input.category else "other",
        occurredAt = input.occurredAt?.let { parseApiDateTime(it, ZoneId.systemDefault()) },
        note = input.note.orEmpty(),
    )
}

/** 已有流水回填表单（编辑） */
fun formFromExpense(item: Expense): ExpenseFormState = ExpenseFormState(
    editingId = item.id,
    amount = minorToYuanText(item.amountMinor),
    direction = item.direction,
    category = if (categoryIsValid(item.direction, item.category)) item.category else "other",
    occurredAt = parseApiDateTime(item.occurredAt, ZoneId.systemDefault()),
    note = item.note,
)

/** 表单前置校验：null 表示通过。口径与契约一致：金额 > 0、至多两位小数、备注 ≤ 500 */
fun validateExpenseForm(form: ExpenseFormState): FinanceFormError? {
    val text = form.amount.trim()
    if (text.isEmpty()) return FinanceFormError.AMOUNT_REQUIRED
    // 整数位数不限：位数超限的先过格式关，由下面的上限判定给出「超上限」，
    // 而不是误报成「格式错误」。分类由按方向过滤的清单给出，构造上必然合法
    val formatOk = Regex("^\\d+(?:\\.\\d{1,2})?$").matches(text)
    val isZero = Regex("^0+(?:\\.0+)?$").matches(text)
    if (!formatOk || isZero) return FinanceFormError.AMOUNT_INVALID
    if (yuanTextToMinor(text) == null) return FinanceFormError.AMOUNT_TOO_LARGE
    if (form.note.length > 500) return FinanceFormError.NOTE_TOO_LONG
    return null
}

/** 校验通过后组装创建入参；金额换算按十进制完成，未填时间 / 备注按省略提交 */
fun formToInput(form: ExpenseFormState): ExpenseInput = ExpenseInput(
    amountMinor = yuanTextToMinor(form.amount.trim()) ?: 0L,
    direction = form.direction,
    category = form.category,
    occurredAt = form.occurredAt?.atZone(ZoneId.systemDefault())?.format(DateTimeFormatter.ISO_OFFSET_DATE_TIME),
    note = form.note.trim().takeIf { it.isNotEmpty() },
)

/**
 * 表单 → 修改入参：只带相对原流水有变化的字段（空 patch 后端会 422）。
 * datetime 选择只有分钟精度，回填时原值的秒被丢掉，所以拿表单文本与
 * 「原值的分钟精度文本」比较，原值带秒且表单未改动时不发 occurred_at。
 */
fun formToPatch(form: ExpenseFormState, original: Expense): ExpensePatch {
    val minor = yuanTextToMinor(form.amount.trim())
    val formMinuteText = form.occurredAt?.format(MINUTE_FORMAT)
    val originalMinuteText = parseApiDateTime(original.occurredAt, ZoneId.systemDefault())?.format(MINUTE_FORMAT)
    val note = form.note.trim()
    val occurredChanged = formMinuteText != null && formMinuteText != originalMinuteText
    return ExpensePatch(
        amountMinor = minor?.takeIf { it != original.amountMinor },
        direction = form.direction.takeIf { it != original.direction },
        category = form.category.takeIf { it != original.category },
        occurredAt = if (occurredChanged) {
            form.occurredAt
                ?.atZone(ZoneId.systemDefault())
                ?.format(DateTimeFormatter.ISO_OFFSET_DATE_TIME)
        } else {
            null
        },
        note = note.takeIf { it != original.note },
    )
}

// ---- 月份与分组 ----

/** 月份键（本地时区）YYYY-MM */
fun monthKeyOf(date: LocalDate): String = "%04d-%02d".format(date.year, date.monthValue)

fun currentMonthKey(zone: ZoneId): String = monthKeyOf(LocalDate.now(zone))

/** 月份键加减 N 个月（跨年进退位）；入参须是本模块产出的 YYYY-MM */
fun addMonths(monthKey: String, delta: Int): String {
    val (year, month) = monthKey.split("-").map { it.toInt() }
    val total = year * 12 + (month - 1) + delta
    return "%04d-%02d".format(total / 12, total % 12 + 1)
}

/** 月份键 → 年、月（界面拼月份标题用） */
fun monthKeyParts(monthKey: String): Pair<Int, Int> {
    val (year, month) = monthKey.split("-").map { it.toInt() }
    return year to month
}

/** 列表查询的月份区间（口径 from ≤ occurred_at ≤ to，含两端） */
data class MonthRange(val from: OffsetDateTime, val to: OffsetDateTime)

/**
 * 月份键 → 列表查询的 from / to（带时区 ISO-8601）。按设备本地时区取整月；
 * 后端统计的月份归属口径是 UTC+8，边界日可能差一两条，这是两端约定的已知口径
 * （不在客户端擅自换算时区）。
 */
fun monthRange(monthKey: String, zone: ZoneId): MonthRange {
    val (year, month) = monthKey.split("-").map { it.toInt() }
    val first = LocalDate.of(year, month, 1)
    val from = LocalDateTime.of(first, LocalTime.MIN).atZone(zone).toOffsetDateTime()
    val lastDay = first.plusMonths(1).minusDays(1)
    val to = LocalDateTime.of(lastDay, LocalTime.of(23, 59, 59, 999_000_000))
        .atZone(zone).toOffsetDateTime()
    return MonthRange(from = from, to = to)
}

/** 按天分组的流水（服务端按发生时间倒序给出，保持顺序、相邻同日合组） */
data class ExpenseDayGroup(
    val date: LocalDate,
    val items: List<Expense>,
) {
    val expenseMinor: Long get() = items.filter { it.direction == ExpenseDirection.EXPENSE }
        .sumOf { it.amountMinor }

    val incomeMinor: Long get() = items.filter { it.direction == ExpenseDirection.INCOME }
        .sumOf { it.amountMinor }
}

/** 把流水按本地日期分组（解析失败的条目自成一组挂在当天日期不明处，不丢数据） */
fun groupByDay(items: List<Expense>, zone: ZoneId): List<ExpenseDayGroup> {
    val groups = mutableListOf<ExpenseDayGroup>()
    items.forEach { item ->
        val date = parseApiDateTime(item.occurredAt, zone)?.toLocalDate() ?: LocalDate.now(zone)
        val last = groups.lastOrNull()
        if (last != null && last.date == date) {
            groups[groups.size - 1] = last.copy(items = last.items + item)
        } else {
            groups += ExpenseDayGroup(date = date, items = listOf(item))
        }
    }
    return groups
}

private val MINUTE_FORMAT: DateTimeFormatter = DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm")
