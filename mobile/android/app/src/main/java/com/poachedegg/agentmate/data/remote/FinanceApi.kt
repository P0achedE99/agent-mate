package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.BudgetCreateRequest
import com.poachedegg.agentmate.data.remote.dto.BudgetDto
import com.poachedegg.agentmate.data.remote.dto.BudgetListDto
import com.poachedegg.agentmate.data.remote.dto.BudgetUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.ExpenseCreateRequest
import com.poachedegg.agentmate.data.remote.dto.ExpenseDto
import com.poachedegg.agentmate.data.remote.dto.ExpensePageDto
import com.poachedegg.agentmate.data.remote.dto.ExpenseParseRequest
import com.poachedegg.agentmate.data.remote.dto.ExpenseUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.FinanceStatsDto
import retrofit2.Response
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.PATCH
import retrofit2.http.POST
import retrofit2.http.Path
import retrofit2.http.Query

/**
 * 记账接口（契约 finance 组）：流水、一句话解析、月度统计与预算。
 * 删除类接口返回 204 无响应体，用 Response<Unit> 接。
 */
interface FinanceApi {

    @GET("expenses")
    suspend fun listExpenses(
        @Query("from") from: String? = null,
        @Query("to") to: String? = null,
        @Query("direction") direction: String? = null,
        @Query("category") category: String? = null,
        @Query("q") q: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<ExpensePageDto>

    @POST("expenses")
    suspend fun createExpense(@Body body: ExpenseCreateRequest): ApiEnvelope<ExpenseDto>

    @GET("expenses/{expenseId}")
    suspend fun getExpense(@Path("expenseId") expenseId: String): ApiEnvelope<ExpenseDto>

    @PATCH("expenses/{expenseId}")
    suspend fun updateExpense(
        @Path("expenseId") expenseId: String,
        @Body body: ExpenseUpdateRequest,
    ): ApiEnvelope<ExpenseDto>

    @DELETE("expenses/{expenseId}")
    suspend fun deleteExpense(@Path("expenseId") expenseId: String): Response<Unit>

    @POST("expenses/parse")
    suspend fun parseExpense(@Body body: ExpenseParseRequest): ApiEnvelope<ExpenseCreateRequest>

    @GET("finance/stats")
    suspend fun getFinanceStats(@Query("month") month: String? = null): ApiEnvelope<FinanceStatsDto>

    @GET("budgets")
    suspend fun listBudgets(): ApiEnvelope<BudgetListDto>

    @POST("budgets")
    suspend fun createBudget(@Body body: BudgetCreateRequest): ApiEnvelope<BudgetDto>

    @PATCH("budgets/{budgetId}")
    suspend fun updateBudget(
        @Path("budgetId") budgetId: String,
        @Body body: BudgetUpdateRequest,
    ): ApiEnvelope<BudgetDto>

    @DELETE("budgets/{budgetId}")
    suspend fun deleteBudget(@Path("budgetId") budgetId: String): Response<Unit>
}
