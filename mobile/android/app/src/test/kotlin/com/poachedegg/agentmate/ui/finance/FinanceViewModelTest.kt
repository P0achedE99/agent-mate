package com.poachedegg.agentmate.ui.finance

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.Budget
import com.poachedegg.agentmate.data.remote.dto.Expense
import com.poachedegg.agentmate.data.remote.dto.ExpenseDirection
import com.poachedegg.agentmate.data.remote.dto.ExpenseInput
import com.poachedegg.agentmate.data.remote.dto.ExpensePage
import com.poachedegg.agentmate.data.remote.dto.ExpensePatch
import com.poachedegg.agentmate.data.remote.dto.FinanceStats
import com.poachedegg.agentmate.data.repository.FinanceRepository
import java.time.ZoneId
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 记账页 ViewModel 单测（假仓库，不连真实服务）：月份筛选的查询区间、
 * 快速记账的金额换算与前置校验、一句话解析的成功与失败、流水编辑 /
 * 删除的最小 patch、预算增删。
 */
/** 假仓库与用例共用的构造（顶层：嵌套的 FakeRepository 看不到外部类成员） */
private fun expense(id: String, minor: Long) = Expense(
    id = id,
    amountMinor = minor,
    currency = "CNY",
    direction = ExpenseDirection.EXPENSE,
    category = "food",
    occurredAt = "2026-02-08T12:00:00+08:00",
    note = "午饭",
)

private fun budget(id: String, category: String? = null) = Budget(
    id = id,
    category = category,
    limitMinor = 150_000,
    enabled = true,
    spentMinor = 20_000,
    usage = 0.1333,
)

@OptIn(ExperimentalCoroutinesApi::class)
class FinanceViewModelTest {

    private fun listTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    private class FakeRepository : FinanceRepository {
        val listCalls = mutableListOf<Triple<String?, String?, Int>>() // from, to, page
        val listResults = ArrayDeque<Result<ExpensePage>>()
        val statsMonths = mutableListOf<String>()
        val statsResults = ArrayDeque<Result<FinanceStats>>()
        val budgetListCalls = mutableListOf<Int>()
        val budgetListResults = ArrayDeque<Result<List<Budget>>>()
        val createdBudgets = mutableListOf<Pair<String?, Long>>()
        val createBudgetResults = ArrayDeque<Result<Budget>>()
        val updatedBudgets = mutableListOf<Triple<String, Long?, Boolean?>>()
        val updateBudgetResults = ArrayDeque<Result<Budget>>()
        val deletedBudgetIds = mutableListOf<String>()
        val deleteBudgetResults = ArrayDeque<Result<Unit>>()
        val createdExpenses = mutableListOf<ExpenseInput>()
        val createResults = ArrayDeque<Result<Expense>>()
        val parseInputs = mutableListOf<String>()
        val parseResults = ArrayDeque<Result<ExpenseInput>>()
        val updatedExpenses = mutableListOf<Pair<String, ExpensePatch>>()
        val updateResults = ArrayDeque<Result<Expense>>()
        val deletedExpenseIds = mutableListOf<String>()
        val deleteResults = ArrayDeque<Result<Unit>>()

        override suspend fun listExpenses(
            from: String?,
            to: String?,
            page: Int,
            pageSize: Int,
        ): Result<ExpensePage> {
            listCalls += Triple(from, to, page)
            return listResults.removeFirstOrNull()
                ?: Result.success(ExpensePage(emptyList(), 0, page, pageSize, 0, 0))
        }

        override suspend fun createExpense(input: ExpenseInput): Result<Expense> {
            createdExpenses += input
            return createResults.removeFirstOrNull() ?: Result.success(expense("new", 100))
        }

        override suspend fun updateExpense(expenseId: String, patch: ExpensePatch): Result<Expense> {
            updatedExpenses += expenseId to patch
            return updateResults.removeFirstOrNull() ?: Result.success(expense(expenseId, 100))
        }

        override suspend fun deleteExpense(expenseId: String): Result<Unit> {
            deletedExpenseIds += expenseId
            return deleteResults.removeFirstOrNull() ?: Result.success(Unit)
        }

        override suspend fun parseExpense(text: String): Result<ExpenseInput> {
            parseInputs += text
            return parseResults.removeFirstOrNull() ?: Result.failure(IllegalStateException("未配置解析结果"))
        }

        override suspend fun monthStats(month: String): Result<FinanceStats> {
            statsMonths += month
            return statsResults.removeFirstOrNull()
                ?: Result.success(FinanceStats(month, 0, 0, emptyList()))
        }

        override suspend fun budgets(): Result<List<Budget>> {
            budgetListCalls += budgetListCalls.size
            return budgetListResults.removeFirstOrNull() ?: Result.success(emptyList())
        }

        override suspend fun createBudget(category: String?, limitMinor: Long): Result<Budget> {
            createdBudgets += category to limitMinor
            return createBudgetResults.removeFirstOrNull() ?: Result.success(budget("b1"))
        }

        override suspend fun updateBudget(
            budgetId: String,
            limitMinor: Long?,
            enabled: Boolean?,
        ): Result<Budget> {
            updatedBudgets += Triple(budgetId, limitMinor, enabled)
            return updateBudgetResults.removeFirstOrNull() ?: Result.success(budget(budgetId))
        }

        override suspend fun deleteBudget(budgetId: String): Result<Unit> {
            deletedBudgetIds += budgetId
            return deleteBudgetResults.removeFirstOrNull() ?: Result.success(Unit)
        }
    }

    private val zone = ZoneId.of("Asia/Shanghai")

    private fun pageOf(ids: List<String>, total: Int) = ExpensePage(
        items = ids.map { expense(it, 100) },
        total = total,
        page = 1,
        pageSize = 20,
        sumExpenseMinor = ids.size * 100L,
        sumIncomeMinor = 0,
    )

    private lateinit var repo: FakeRepository

    @Before
    fun setUp() {
        repo = FakeRepository()
    }

    @Test
    fun `月份筛选的查询区间覆盖整月`() = listTest {
        val vm = FinanceViewModel(repo, zone)
        repo.listResults += Result.success(pageOf(listOf("a"), total = 1))
        vm.setMonth("2026-02")

        val (from, to, page) = repo.listCalls.last()
        assertEquals("2026-02-01T00:00:00+08:00", from)
        assertEquals("2026-02-28T23:59:59.999+08:00", to)
        assertEquals(1, page)
        // 统计分区按同一月份键请求
        assertEquals("2026-02", repo.statsMonths.last())
    }

    @Test
    fun `流水三态与合计展示`() = listTest {
        repo.listResults += Result.failure(ApiException(500, "网络开小差了"))
        val vm = FinanceViewModel(repo, zone)
        assertFalse(vm.uiState.value.listLoading)
        assertEquals("网络开小差了", vm.uiState.value.listError)

        repo.listResults += Result.success(
            ExpensePage(listOf(expense("a", 3550)), 1, 1, 20, sumExpenseMinor = 3550, sumIncomeMinor = 0),
        )
        repo.statsResults += Result.success(FinanceStats("2026-01", 3550, 0, emptyList()))
        vm.refreshAll()

        assertNull(vm.uiState.value.listError)
        assertEquals(listOf("a"), vm.uiState.value.items.map { it.id })
        assertEquals(3550L, vm.uiState.value.monthExpenseMinor)

        // 空列表进空态
        repo.listResults += Result.success(pageOf(emptyList(), 0))
        vm.refreshAll()
        assertTrue(vm.uiState.value.items.isEmpty())
        assertFalse(vm.uiState.value.hasMore)
    }

    @Test
    fun `快速记账金额按十进制换算并刷新列表`() = listTest {
        val vm = FinanceViewModel(repo, zone)
        vm.updateQuickForm {
            it.copy(amount = "35.5", category = "food", note = "午饭")
        }
        repo.listResults += Result.success(pageOf(emptyList(), 0))
        vm.saveQuick()

        val input = repo.createdExpenses.single()
        assertEquals(3550L, input.amountMinor)
        assertEquals(ExpenseDirection.EXPENSE, input.direction)
        assertEquals("food", input.category)
        assertEquals("午饭", input.note)
        // 成功后表单清空并刷新
        assertEquals("", vm.uiState.value.quick.form.amount)
        assertFalse(vm.uiState.value.quick.saving)
    }

    @Test
    fun `快速记账前置校验拦截不调仓库`() = listTest {
        val vm = FinanceViewModel(repo, zone)
        vm.updateQuickForm { it.copy(amount = "1.234") }
        vm.saveQuick()
        assertTrue(repo.createdExpenses.isEmpty())
        assertEquals("finance:error_amount_invalid", vm.uiState.value.quick.error)

        vm.updateQuickForm { it.copy(amount = "") }
        vm.saveQuick()
        assertEquals("finance:error_amount_required", vm.uiState.value.quick.error)
    }

    @Test
    fun `快速记账失败透传后端中文说明`() = listTest {
        val vm = FinanceViewModel(repo, zone)
        vm.updateQuickForm { it.copy(amount = "35.5") }
        repo.createResults += Result.failure(ApiException(13501, "方向与分类不匹配"))
        vm.saveQuick()

        assertEquals("方向与分类不匹配", vm.uiState.value.quick.error)
        assertEquals("35.5", vm.uiState.value.quick.form.amount)
        assertTrue(vm.uiState.value.quick.form.category.isNotEmpty())
    }

    @Test
    fun `一句话解析成功预填表单`() = listTest {
        val vm = FinanceViewModel(repo, zone)
        repo.parseResults += Result.success(
            ExpenseInput(
                amountMinor = 3500,
                direction = ExpenseDirection.EXPENSE,
                category = "food",
                occurredAt = "2026-11-27T12:30:00+08:00",
                note = "午饭",
            ),
        )
        vm.onParseInputChanged("午饭 35")
        vm.parse()

        assertEquals("午饭 35", repo.parseInputs.single())
        assertEquals("35.00", vm.uiState.value.quick.form.amount)
        assertEquals("food", vm.uiState.value.quick.form.category)
        assertNull(vm.uiState.value.parseError)
    }

    @Test
    fun `一句话解析失败保留原文并给出后端中文说明`() = listTest {
        val vm = FinanceViewModel(repo, zone)
        repo.parseResults += Result.failure(ApiException(13504, "没有识别到金额，请换种说法再试"))
        vm.onParseInputChanged("随便说点什么")
        vm.parse()

        assertEquals("没有识别到金额，请换种说法再试", vm.uiState.value.parseError)
        assertEquals("随便说点什么", vm.uiState.value.parseInput)
        // 原表单未被覆盖
        assertEquals("", vm.uiState.value.quick.form.amount)

        // 手动填写开空表单
        vm.manualFill()
        assertNull(vm.uiState.value.parseError)
    }

    @Test
    fun `编辑流水只提交变化的字段`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("e1"), total = 1))
        val vm = FinanceViewModel(repo, zone)

        vm.openEdit(vm.uiState.value.items.first())
        vm.updateEditForm { it.copy(amount = "50") }
        repo.updateResults += Result.success(expense("e1", 5000))
        vm.saveEdit()

        val (id, patch) = repo.updatedExpenses.single()
        assertEquals("e1", id)
        assertEquals(5000L, patch.amountMinor)
        assertNull(patch.direction)
        assertNull(patch.category)
        assertNull(patch.occurredAt)
    }

    @Test
    fun `删除流水确认后移除并刷新合计`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("e1", "e2"), total = 2))
        val vm = FinanceViewModel(repo, zone)

        // 删除成功后会整页重拉，安排重拉结果只剩 e2
        repo.listResults += Result.success(pageOf(listOf("e2"), total = 1))
        vm.requestDeleteExpense(vm.uiState.value.items.first())
        vm.confirmDeleteExpense()

        assertEquals("e1", repo.deletedExpenseIds.single())
        assertEquals(listOf("e2"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `预算新建与删除`() = listTest {
        val vm = FinanceViewModel(repo, zone)

        vm.openBudgetCreate()
        vm.updateBudgetForm { it.copy(amount = "500") }
        vm.saveBudget()
        // 总预算：category 为 null；500 元 = 50000 分
        assertEquals(null to 50_000L, repo.createdBudgets.single())

        vm.openBudgetEdit(budget("b1", category = "food"))
        vm.updateBudgetForm { it.copy(amount = "300", enabled = false) }
        vm.saveBudget()
        assertEquals(Triple("b1", 30_000L, false), repo.updatedBudgets.single())

        vm.requestDeleteBudget(budget("b1"))
        vm.confirmDeleteBudget()
        assertEquals("b1", repo.deletedBudgetIds.single())
    }
}
