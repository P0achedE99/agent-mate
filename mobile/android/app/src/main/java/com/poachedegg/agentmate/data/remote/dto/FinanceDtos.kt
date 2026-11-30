package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 记账（契约 finance 组）的传输对象：金额一律整数「分」、时间一律带时区的
 * ISO-8601、分类是固定清单。领域模型（Expense / Budget 等）也放在本文件：
 * 本切片允许新增的目录只有 data/remote 与 data/repository，不另开 model/ 文件。
 */

/** 创建流水（也是一句话解析响应 data 的形状） */
@Serializable
data class ExpenseCreateRequest(
    @SerialName("amount_minor") val amountMinor: Long? = null,
    val currency: String? = null,
    val direction: String? = null,
    val category: String? = null,
    @SerialName("occurred_at") val occurredAt: String? = null,
    val note: String? = null,
    val source: String? = null,
)

/** 修改流水：全部字段可选，至少出现一项；null 序列化时省略（explicitNulls=false） */
@Serializable
data class ExpenseUpdateRequest(
    @SerialName("amount_minor") val amountMinor: Long? = null,
    val direction: String? = null,
    val category: String? = null,
    @SerialName("occurred_at") val occurredAt: String? = null,
    val note: String? = null,
)

/** 一句话记账解析请求体 */
@Serializable
data class ExpenseParseRequest(val text: String)

/** 一笔流水 */
@Serializable
data class ExpenseDto(
    val id: String,
    @SerialName("amount_minor") val amountMinor: Long,
    val currency: String = "CNY",
    val direction: String,
    val category: String,
    @SerialName("occurred_at") val occurredAt: String,
    val note: String = "",
    val source: String = "manual",
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** 流水分页与筛选条件下的收支合计 */
@Serializable
data class ExpensePageDto(
    val list: List<ExpenseDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
    val sum: SumDto,
)

/** 筛选条件下、不分页的收支合计（分） */
@Serializable
data class SumDto(
    @SerialName("expense_minor") val expenseMinor: Long,
    @SerialName("income_minor") val incomeMinor: Long,
)

/** 单个分类的当月合计 */
@Serializable
data class CategoryStatDto(
    val category: String,
    val direction: String,
    @SerialName("total_minor") val totalMinor: Long,
    val count: Int,
)

/** 月度统计 */
@Serializable
data class FinanceStatsDto(
    val month: String,
    @SerialName("expense_total_minor") val expenseTotalMinor: Long,
    @SerialName("income_total_minor") val incomeTotalMinor: Long,
    @SerialName("by_category") val byCategory: List<CategoryStatDto> = emptyList(),
    @SerialName("by_day") val byDay: List<DayStatDto> = emptyList(),
    val budgets: List<BudgetDto> = emptyList(),
)

/** 整月每天一条（UTC+8 日期） */
@Serializable
data class DayStatDto(
    val date: String,
    @SerialName("expense_minor") val expenseMinor: Long,
    @SerialName("income_minor") val incomeMinor: Long,
)

/** 一条预算（spent / usage 是当前周期实时值） */
@Serializable
data class BudgetDto(
    val id: String,
    val period: String,
    val category: String? = null,
    @SerialName("limit_minor") val limitMinor: Long,
    @SerialName("alert_thresholds") val alertThresholds: List<Double> = emptyList(),
    val enabled: Boolean = true,
    @SerialName("spent_minor") val spentMinor: Long,
    val usage: Double,
    @SerialName("alerted_thresholds") val alertedThresholds: List<Double> = emptyList(),
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** 创建预算；category 省略或 null 表示总预算，档位缺省 [0.8] */
@Serializable
data class BudgetCreateRequest(
    val period: String = "month",
    val category: String? = null,
    @SerialName("limit_minor") val limitMinor: Long,
    @SerialName("alert_thresholds") val alertThresholds: List<Double> = listOf(0.8),
)

/** 修改预算：全部字段可选，至少一项；null 序列化时省略 */
@Serializable
data class BudgetUpdateRequest(
    @SerialName("limit_minor") val limitMinor: Long? = null,
    val enabled: Boolean? = null,
)

/** 预算列表 */
@Serializable
data class BudgetListDto(val list: List<BudgetDto>)

// ---- 领域模型 ----

enum class ExpenseDirection(val wire: String) {
    EXPENSE("expense"),
    INCOME("income");

    companion object {
        fun fromWire(value: String): ExpenseDirection =
            entries.firstOrNull { it.wire == value } ?: EXPENSE
    }
}

/** 一笔流水（金额为分；occurredAt 为带时区 ISO-8601 原文，展示时换算本地时区） */
data class Expense(
    val id: String,
    val amountMinor: Long,
    val currency: String,
    val direction: ExpenseDirection,
    val category: String,
    val occurredAt: String,
    val note: String,
)

/** 流水分页（sum 是筛选条件下不分页的收支合计，分） */
data class ExpensePage(
    val items: List<Expense>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
    val sumExpenseMinor: Long,
    val sumIncomeMinor: Long,
)

/** 解析或表单提交共用的创建入参 */
data class ExpenseInput(
    val amountMinor: Long,
    val direction: ExpenseDirection,
    val category: String,
    /** null 表示不指定（后端按现在） */
    val occurredAt: String?,
    val note: String?,
)

/** 修改入参：null = 不改；note 清空用空串（契约 note 不可为 null） */
data class ExpensePatch(
    val amountMinor: Long? = null,
    val direction: ExpenseDirection? = null,
    val category: String? = null,
    val occurredAt: String? = null,
    val note: String? = null,
)

/** 单个分类的当月合计（分） */
data class CategoryStat(
    val category: String,
    val direction: ExpenseDirection,
    val totalMinor: Long,
    val count: Int,
)

/** 月度统计（金额均为分；budgets 为当月生效的预算，略去 by_day，手机页不画趋势） */
data class FinanceStats(
    val month: String,
    val expenseTotalMinor: Long,
    val incomeTotalMinor: Long,
    val byCategory: List<CategoryStat>,
)

/** 一条预算（金额为分；spent / usage 为当前周期实时值） */
data class Budget(
    val id: String,
    val category: String?,
    val limitMinor: Long,
    val enabled: Boolean,
    val spentMinor: Long,
    val usage: Double,
)

// ---- DTO → 领域模型换算 ----

fun ExpenseDto.toDomain() = Expense(
    id = id,
    amountMinor = amountMinor,
    currency = currency,
    direction = ExpenseDirection.fromWire(direction),
    category = category,
    occurredAt = occurredAt,
    note = note,
)

fun ExpensePageDto.toDomain() = ExpensePage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
    sumExpenseMinor = sum.expenseMinor,
    sumIncomeMinor = sum.incomeMinor,
)

fun CategoryStatDto.toDomain() = CategoryStat(
    category = category,
    direction = ExpenseDirection.fromWire(direction),
    totalMinor = totalMinor,
    count = count,
)

fun FinanceStatsDto.toDomain() = FinanceStats(
    month = month,
    expenseTotalMinor = expenseTotalMinor,
    incomeTotalMinor = incomeTotalMinor,
    byCategory = byCategory.map { it.toDomain() },
)

fun BudgetDto.toDomain() = Budget(
    id = id,
    category = category,
    limitMinor = limitMinor,
    enabled = enabled,
    spentMinor = spentMinor,
    usage = usage,
)
