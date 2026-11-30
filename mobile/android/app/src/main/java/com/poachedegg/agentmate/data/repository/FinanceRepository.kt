package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.FinanceApi
import com.poachedegg.agentmate.data.remote.dto.BudgetCreateRequest
import com.poachedegg.agentmate.data.remote.dto.BudgetUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.ExpenseCreateRequest
import com.poachedegg.agentmate.data.remote.dto.ExpenseInput
import com.poachedegg.agentmate.data.remote.dto.ExpensePatch
import com.poachedegg.agentmate.data.remote.dto.ExpenseParseRequest
import com.poachedegg.agentmate.data.remote.dto.ExpenseUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.Budget
import com.poachedegg.agentmate.data.remote.dto.Expense
import com.poachedegg.agentmate.data.remote.dto.ExpenseDirection
import com.poachedegg.agentmate.data.remote.dto.ExpensePage
import com.poachedegg.agentmate.data.remote.dto.FinanceStats
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import retrofit2.Response
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 记账仓库（规划书 P1–P4）：流水列表（月份区间分页 + 筛选合计）、记一笔、
 * 修改、删除、一句话解析、月度统计与预算的增删改查。
 */
interface FinanceRepository {

    /** [from]/[to] 是带时区的 ISO-8601 时刻（口径 from ≤ occurred_at ≤ to），null 表示不限定 */
    suspend fun listExpenses(
        from: String? = null,
        to: String? = null,
        page: Int,
        pageSize: Int,
    ): Result<ExpensePage>

    suspend fun createExpense(input: ExpenseInput): Result<Expense>

    /** 只带变化的字段（空 patch 后端会 422，调用方保证至少一项） */
    suspend fun updateExpense(expenseId: String, patch: ExpensePatch): Result<Expense>

    suspend fun deleteExpense(expenseId: String): Result<Unit>

    /** 一句话解析成创建入参（不落库） */
    suspend fun parseExpense(text: String): Result<ExpenseInput>

    /** 月度统计；[month] 为 YYYY-MM（月份归属按 UTC+8） */
    suspend fun monthStats(month: String): Result<FinanceStats>

    /** 全部预算（含停用），spent / usage 为当前周期实时值 */
    suspend fun budgets(): Result<List<Budget>>

    /** 创建月度预算；[category] 为 null 表示总预算 */
    suspend fun createBudget(category: String?, limitMinor: Long): Result<Budget>

    suspend fun updateBudget(budgetId: String, limitMinor: Long?, enabled: Boolean?): Result<Budget>

    suspend fun deleteBudget(budgetId: String): Result<Unit>
}

@Singleton
class FinanceRepositoryImpl @Inject constructor(
    private val financeApi: FinanceApi,
    private val json: Json,
) : FinanceRepository {

    override suspend fun listExpenses(
        from: String?,
        to: String?,
        page: Int,
        pageSize: Int,
    ): Result<ExpensePage> = runCatching {
        unwrap(json) {
            financeApi.listExpenses(from = from, to = to, page = page, pageSize = pageSize)
        }.toDomain()
    }

    override suspend fun createExpense(input: ExpenseInput): Result<Expense> = runCatching {
        // 契约要求金额必填且 > 0；非法入参是上游 bug，在客户端先拦住
        check(input.amountMinor > 0) { "记账金额必须为正整数分" }
        unwrap(json) {
            financeApi.createExpense(
                ExpenseCreateRequest(
                    amountMinor = input.amountMinor,
                    direction = input.direction.wire,
                    category = input.category,
                    occurredAt = input.occurredAt,
                    note = input.note?.takeIf { it.isNotEmpty() },
                ),
            )
        }.toDomain()
    }

    override suspend fun updateExpense(expenseId: String, patch: ExpensePatch): Result<Expense> =
        runCatching {
            val body = ExpenseUpdateRequest(
                amountMinor = patch.amountMinor,
                direction = patch.direction?.wire,
                category = patch.category,
                occurredAt = patch.occurredAt,
                // 契约 note 不是可空字段：清空备注用空串而不是 null（null 序列化时省略）
                note = patch.note,
            )
            // 契约要求至少一项；全空的调用是上游 bug，在客户端先拦住
            check(body != ExpenseUpdateRequest()) { "修改流水至少要提供一项字段" }
            unwrap(json) { financeApi.updateExpense(expenseId, body) }.toDomain()
        }

    override suspend fun deleteExpense(expenseId: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            val response = financeApi.deleteExpense(expenseId)
            if (!response.isSuccessful) {
                throw deleteError(response)
            }
            Unit
        }
    }

    override suspend fun parseExpense(text: String): Result<ExpenseInput> = runCatching {
        val draft = unwrap(json) { financeApi.parseExpense(ExpenseParseRequest(text = text)) }
        ExpenseInput(
            amountMinor = draft.amountMinor ?: 0L,
            direction = draft.direction?.let { ExpenseDirection.fromWire(it) } ?: ExpenseDirection.EXPENSE,
            category = draft.category ?: "other",
            occurredAt = draft.occurredAt,
            note = draft.note,
        )
    }

    override suspend fun monthStats(month: String): Result<FinanceStats> = runCatching {
        unwrap(json) { financeApi.getFinanceStats(month = month) }.toDomain()
    }

    override suspend fun budgets(): Result<List<Budget>> = runCatching {
        unwrap(json) { financeApi.listBudgets() }.list.map { it.toDomain() }
    }

    override suspend fun createBudget(category: String?, limitMinor: Long): Result<Budget> =
        runCatching {
            unwrap(json) {
                financeApi.createBudget(
                    BudgetCreateRequest(
                        category = category,
                        limitMinor = limitMinor,
                    ),
                )
            }.toDomain()
        }

    override suspend fun updateBudget(
        budgetId: String,
        limitMinor: Long?,
        enabled: Boolean?,
    ): Result<Budget> = runCatching {
        val body = BudgetUpdateRequest(limitMinor = limitMinor, enabled = enabled)
        check(body != BudgetUpdateRequest()) { "修改预算至少要提供一项字段" }
        unwrap(json) { financeApi.updateBudget(budgetId, body) }.toDomain()
    }

    override suspend fun deleteBudget(budgetId: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            val response = financeApi.deleteBudget(budgetId)
            if (!response.isSuccessful) {
                throw deleteError(response)
            }
            Unit
        }
    }

    /** 204/非 2xx 的删除错误：错误体仍是统一错误包的形状，解析出中文说明 */
    private fun deleteError(response: Response<Unit>): ApiException {
        val parsed = runCatching {
            val text = response.errorBody()?.string()
            if (text.isNullOrBlank()) null else json.decodeFromString<ErrorEnvelope>(text)
        }.getOrNull()
        return ApiException(
            businessCode = parsed?.code ?: response.code(),
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = response.code(),
            data = parsed?.data,
        )
    }
}
