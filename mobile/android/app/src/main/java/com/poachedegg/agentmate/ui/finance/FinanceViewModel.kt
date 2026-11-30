package com.poachedegg.agentmate.ui.finance

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.remote.dto.Budget
import com.poachedegg.agentmate.data.remote.dto.Expense
import com.poachedegg.agentmate.data.remote.dto.ExpenseDirection
import com.poachedegg.agentmate.data.remote.dto.ExpensePatch
import com.poachedegg.agentmate.data.remote.dto.FinanceStats
import com.poachedegg.agentmate.data.repository.FinanceRepository
import dagger.hilt.android.lifecycle.HiltViewModel
import java.time.ZoneId
import javax.inject.Inject
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** 每页条数（与其他列表页一致） */
private const val PAGE_SIZE = 20

/** 快速记账 / 编辑流水的表单（金额是「元」的十进制文本，见 FinanceFormLogic） */
data class QuickFormState(
    val form: ExpenseFormState = emptyExpenseForm(),
    val saving: Boolean = false,
    /** 提交失败的说明（后端中文原样透传） */
    val error: String? = null,
)

/** 预算新建 / 修改表单（金额是「元」的十进制文本） */
data class BudgetFormState(
    /** 非 null 表示在修改这条预算 */
    val editingId: String? = null,
    /** 范围：null = 总预算；创建后不可改（契约只允许改额度 / 档位 / 启用） */
    val category: String? = null,
    val amount: String = "",
    val enabled: Boolean = true,
    val saving: Boolean = false,
    val error: String? = null,
)

/** 记账页状态：快速记账、流水（月份筛选 + 按天分组）、统计与预算三个分区 */
data class FinanceUiState(
    /** 当前月份键 YYYY-MM（设备本地时区），流水与统计共用 */
    val month: String = "",
    // 快速记账
    val quick: QuickFormState = QuickFormState(),
    val parseInput: String = "",
    val parseRunning: Boolean = false,
    val parseError: String? = null,
    val parseInputEmpty: Boolean = false,
    // 流水
    val listLoading: Boolean = true,
    val listLoadingMore: Boolean = false,
    val items: List<Expense> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    /** 当月（筛选条件下）支出 / 收入合计（分），来自接口的 sum */
    val monthExpenseMinor: Long = 0,
    val monthIncomeMinor: Long = 0,
    val listError: String? = null,
    /** 行内操作失败提示，Snackbar 展示后清除 */
    val actionError: String? = null,
    /** 非 null 表示编辑流水表单打开 */
    val editForm: ExpenseFormState? = null,
    val editFormSaving: Boolean = false,
    val editError: String? = null,
    /** 待确认删除的流水 */
    val deleteExpenseTarget: Expense? = null,
    // 统计与预算
    val stats: FinanceStats? = null,
    val budgets: List<Budget> = emptyList(),
    val statsLoading: Boolean = true,
    val statsError: String? = null,
    /** 非 null 表示预算表单打开 */
    val budgetForm: BudgetFormState? = null,
    /** 待确认删除的预算 */
    val deleteBudgetTarget: Budget? = null,
)

/**
 * 记账页 ViewModel（规划书 P1–P4 手机侧）：一句话解析预填、快速记账、
 * 按月流水分页、月度统计与预算增删改。月份按设备本地时区（与网站端口径一致）。
 */
@HiltViewModel
class FinanceViewModel @Inject constructor(
    private val repository: FinanceRepository,
    private val zone: ZoneId,
) : ViewModel() {

    private val _uiState = MutableStateFlow(FinanceUiState(month = currentMonthKey(zone)))
    val uiState: StateFlow<FinanceUiState> = _uiState.asStateFlow()

    private var loadedPages = 0

    /** 数据纪元序号：换月份时自增，使在途翻页 / 旧月结果失效 */
    private var requestSeq = 0

    init {
        refreshAll()
    }

    /** 月份切换：流水与统计分区都回到第一页重拉 */
    fun setMonth(monthKey: String) {
        if (_uiState.value.month == monthKey) return
        _uiState.update { it.copy(month = monthKey) }
        refreshAll()
    }

    fun previousMonth() = setMonth(addMonths(_uiState.value.month, -1))

    fun nextMonth() = setMonth(addMonths(_uiState.value.month, 1))

    /** 首屏 / 出错重试：流水与统计都回到第一页 */
    fun refreshAll() {
        refreshList()
        refreshStats()
    }

    private fun refreshList() {
        val seq = ++requestSeq
        val range = monthRange(_uiState.value.month, zone)
        viewModelScope.launch {
            _uiState.update { it.copy(listLoading = true, listError = null) }
            val result = repository.listExpenses(
                from = range.from.format(java.time.format.DateTimeFormatter.ISO_OFFSET_DATE_TIME),
                to = range.to.format(java.time.format.DateTimeFormatter.ISO_OFFSET_DATE_TIME),
                page = 1,
                pageSize = PAGE_SIZE,
            )
            if (seq != requestSeq) return@launch
            result.fold(
                onSuccess = { page ->
                    loadedPages = 1
                    _uiState.update {
                        it.copy(
                            listLoading = false,
                            items = page.items,
                            total = page.total,
                            hasMore = page.total > page.items.size,
                            monthExpenseMinor = page.sumExpenseMinor,
                            monthIncomeMinor = page.sumIncomeMinor,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(listLoading = false, listError = e.message ?: "") }
                },
            )
        }
    }

    private fun refreshStats() {
        val month = _uiState.value.month
        viewModelScope.launch {
            _uiState.update { it.copy(statsLoading = true, statsError = null) }
            val statsResult = repository.monthStats(month)
            val budgetsResult = repository.budgets()
            // 两个请求都成功才整体就绪；任一失败进失败态（重试会两个都重拉）
            if (statsResult.isSuccess && budgetsResult.isSuccess) {
                _uiState.update {
                    it.copy(
                        statsLoading = false,
                        statsError = null,
                        stats = statsResult.getOrThrow(),
                        budgets = budgetsResult.getOrThrow(),
                    )
                }
            } else {
                val message = (statsResult.exceptionOrNull() ?: budgetsResult.exceptionOrNull())
                    ?.message.orEmpty()
                _uiState.update { it.copy(statsLoading = false, statsError = message) }
            }
        }
    }

    /** 流水「加载更多」 */
    fun loadMore() {
        val s = _uiState.value
        if (!s.hasMore || s.listLoadingMore || s.listLoading) return
        val seq = requestSeq
        val range = monthRange(s.month, zone)
        _uiState.update { it.copy(listLoadingMore = true) }
        viewModelScope.launch {
            val result = repository.listExpenses(
                from = range.from.format(java.time.format.DateTimeFormatter.ISO_OFFSET_DATE_TIME),
                to = range.to.format(java.time.format.DateTimeFormatter.ISO_OFFSET_DATE_TIME),
                page = loadedPages + 1,
                pageSize = PAGE_SIZE,
            )
            if (seq != requestSeq) {
                _uiState.update { it.copy(listLoadingMore = false) }
                return@launch
            }
            result.fold(
                onSuccess = { page ->
                    loadedPages += 1
                    _uiState.update {
                        val known = it.items.mapTo(HashSet()) { expense -> expense.id }
                        val fresh = page.items.filterNot { expense -> expense.id in known }
                        it.copy(
                            items = it.items + fresh,
                            total = page.total,
                            hasMore = it.items.size + fresh.size < page.total,
                            listLoadingMore = false,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(listLoadingMore = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    // ---- 一句话解析 ----

    fun onParseInputChanged(text: String) {
        _uiState.update { it.copy(parseInput = text) }
    }

    /** 帮我填好：解析当前输入预填快速记账卡片；失败保留原文给「重试 / 手动填写」 */
    fun parse() {
        if (_uiState.value.parseRunning) return
        val text = _uiState.value.parseInput.trim()
        if (text.isEmpty()) {
            _uiState.update { it.copy(parseInputEmpty = true) }
            return
        }
        _uiState.update { it.copy(parseRunning = true, parseError = null, parseInputEmpty = false) }
        viewModelScope.launch {
            repository.parseExpense(text).fold(
                onSuccess = { input ->
                    _uiState.update {
                        it.copy(
                            parseRunning = false,
                            parseError = null,
                            quick = it.quick.copy(form = formFromExpenseInput(input), error = null),
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(parseRunning = false, parseError = e.message ?: "") }
                },
            )
        }
    }

    /** 解析失败后的手动填写：清掉错误并开一张空表单 */
    fun manualFill() {
        _uiState.update {
            it.copy(
                parseError = null,
                parseInputEmpty = false,
                quick = it.quick.copy(form = emptyExpenseForm(), error = null),
            )
        }
    }

    fun clearParseError() {
        _uiState.update { it.copy(parseError = null, parseInputEmpty = false) }
    }

    // ---- 快速记账 ----

    fun updateQuickForm(transform: (ExpenseFormState) -> ExpenseFormState) {
        _uiState.update { it.copy(quick = it.quick.copy(form = transform(it.quick.form), error = null)) }
    }

    /** 支出 / 收入切换：原分类不属于新方向清单时落回 other */
    fun switchQuickDirection(direction: ExpenseDirection) {
        updateQuickForm { switchDirection(it, direction) }
    }

    /** 记一笔：先前置校验，通过后提交；成功后清空表单并刷新流水与统计 */
    fun saveQuick() {
        val quick = _uiState.value.quick
        if (quick.saving) return
        val validationError = validateExpenseForm(quick.form)
        if (validationError != null) {
            _uiState.update { it.copy(quick = it.quick.copy(error = validationErrorMessage(validationError))) }
            return
        }
        val input = formToInput(quick.form)
        _uiState.update { it.copy(quick = it.quick.copy(saving = true, error = null)) }
        viewModelScope.launch {
            repository.createExpense(input).fold(
                onSuccess = { _ ->
                    _uiState.update {
                        it.copy(
                            quick = QuickFormState(form = emptyExpenseForm()),
                        )
                    }
                    refreshAll()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(quick = it.quick.copy(saving = false, error = e.message ?: "")) }
                },
            )
        }
    }

    /**
     * 前置校验错误 → 提示文本键名。ViewModel 层没有资源访问能力，
     * 界面按这个键名映射 strings.xml；保持纯字符串便于单测断言。
     */
    private fun validationErrorMessage(error: FinanceFormError): String = when (error) {
        FinanceFormError.AMOUNT_REQUIRED -> "finance:error_amount_required"
        FinanceFormError.AMOUNT_INVALID -> "finance:error_amount_invalid"
        FinanceFormError.AMOUNT_TOO_LARGE -> "finance:error_amount_too_large"
        FinanceFormError.NOTE_TOO_LONG -> "finance:error_note_too_long"
    }

    // ---- 流水编辑与删除 ----

    fun openEdit(expense: Expense) {
        _uiState.update { it.copy(editForm = formFromExpense(expense), editError = null) }
    }

    fun dismissEdit() {
        val form = _uiState.value.editForm ?: return
        if (form.editingId != null && _uiState.value.editError != null) return
        _uiState.update { it.copy(editForm = null, editError = null) }
    }

    fun updateEditForm(transform: (ExpenseFormState) -> ExpenseFormState) {
        _uiState.update { state ->
            val form = state.editForm ?: return@update state
            state.copy(editForm = transform(form), editError = null)
        }
    }

    fun switchEditDirection(direction: ExpenseDirection) {
        updateEditForm { switchDirection(it, direction) }
    }

    /** 保存修改：只提交相对原流水有变化的字段；成功后关表单并刷新 */
    fun saveEdit() {
        val state = _uiState.value
        val form = state.editForm ?: return
        val editingId = form.editingId ?: return
        if (state.editFormSaving) return
        val original = state.items.firstOrNull { it.id == editingId } ?: return
        val validationError = validateExpenseForm(form)
        if (validationError != null) {
            _uiState.update { it.copy(editError = validationErrorMessage(validationError)) }
            return
        }
        val patch = formToPatch(form, original)
        if (patch == ExpensePatch()) {
            // 没有任何变化就不发请求（空 patch 后端会 422）
            _uiState.update { it.copy(editForm = null, editError = null) }
            return
        }
        _uiState.update { it.copy(editFormSaving = true, editError = null) }
        viewModelScope.launch {
            repository.updateExpense(editingId, patch).fold(
                onSuccess = { _ ->
                    _uiState.update { it.copy(editFormSaving = false, editForm = null, editError = null) }
                    refreshAll()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(editFormSaving = false, editError = e.message ?: "") }
                },
            )
        }
    }

    fun requestDeleteExpense(expense: Expense) {
        _uiState.update { it.copy(deleteExpenseTarget = expense) }
    }

    fun dismissDeleteExpense() {
        _uiState.update { it.copy(deleteExpenseTarget = null) }
    }

    fun confirmDeleteExpense() {
        val target = _uiState.value.deleteExpenseTarget ?: return
        _uiState.update { it.copy(deleteExpenseTarget = null) }
        viewModelScope.launch {
            repository.deleteExpense(target.id).fold(
                onSuccess = {
                    _uiState.update { state ->
                        state.copy(items = state.items.filterNot { it.id == target.id })
                    }
                    // 合计来自接口的筛选口径 sum，删除后重拉对齐
                    refreshAll()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(actionError = e.message ?: "") }
                },
            )
        }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    // ---- 预算 ----

    fun openBudgetCreate() {
        _uiState.update { it.copy(budgetForm = BudgetFormState()) }
    }

    fun openBudgetEdit(budget: Budget) {
        _uiState.update {
            it.copy(
                budgetForm = BudgetFormState(
                    editingId = budget.id,
                    category = budget.category,
                    amount = minorToYuanText(budget.limitMinor),
                    enabled = budget.enabled,
                ),
            )
        }
    }

    fun dismissBudgetForm() {
        val form = _uiState.value.budgetForm ?: return
        if (form.saving) return
        _uiState.update { it.copy(budgetForm = null) }
    }

    fun updateBudgetForm(transform: (BudgetFormState) -> BudgetFormState) {
        _uiState.update { state ->
            val form = state.budgetForm ?: return@update state
            state.copy(budgetForm = transform(form))
        }
    }

    /** 保存预算（新建 / 修改额度与启用）；金额按十进制换算成分 */
    fun saveBudget() {
        val state = _uiState.value
        val form = state.budgetForm ?: return
        if (form.saving) return
        val minor = yuanTextToMinor(form.amount)
        if (minor == null) {
            _uiState.update { it.copy(budgetForm = form.copy(error = "finance:error_amount_invalid")) }
            return
        }
        _uiState.update { it.copy(budgetForm = form.copy(saving = true, error = null)) }
        viewModelScope.launch {
            val result = if (form.editingId == null) {
                repository.createBudget(category = form.category, limitMinor = minor)
            } else {
                repository.updateBudget(
                    budgetId = form.editingId,
                    limitMinor = minor,
                    enabled = form.enabled,
                )
            }
            result.fold(
                onSuccess = { _ ->
                    _uiState.update { it.copy(budgetForm = null) }
                    refreshStats()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(budgetForm = form.copy(saving = false, error = e.message ?: "")) }
                },
            )
        }
    }

    fun requestDeleteBudget(budget: Budget) {
        _uiState.update { it.copy(deleteBudgetTarget = budget) }
    }

    fun dismissDeleteBudget() {
        _uiState.update { it.copy(deleteBudgetTarget = null) }
    }

    fun confirmDeleteBudget() {
        val target = _uiState.value.deleteBudgetTarget ?: return
        _uiState.update { it.copy(deleteBudgetTarget = null) }
        viewModelScope.launch {
            repository.deleteBudget(target.id).fold(
                onSuccess = { refreshStats() },
                onFailure = { e ->
                    _uiState.update { it.copy(actionError = e.message ?: "") }
                },
            )
        }
    }
}
