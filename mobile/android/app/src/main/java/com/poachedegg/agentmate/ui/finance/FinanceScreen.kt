package com.poachedegg.agentmate.ui.finance

import androidx.compose.foundation.background
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.AccountBalanceWallet
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.ArrowBack
import androidx.compose.material.icons.outlined.ArrowForward
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.Budget
import com.poachedegg.agentmate.data.remote.dto.Expense
import com.poachedegg.agentmate.data.remote.dto.ExpenseDirection
import com.poachedegg.agentmate.ui.components.DateTimeField
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.DrawerMenuButton
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.ZoneId

/**
 * 记账页（规划书 P1–P4 手机侧）：一句话解析 + 快速记账卡片、按月流水分页
 * （按天分组）、月度统计与预算。金额输入输出都是「元」的两位小数文本，
 * 提交前按十进制换算成分。
 */
@Composable
fun FinanceScreen(
    snackbar: androidx.compose.material3.SnackbarHostState,
    /** 顶级入口（抽屉「全部功能」/「＋」面板 / 通知深链进入）：页头左侧汉堡按钮 */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    viewModel: FinanceViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    // 流水按本地时区日期分组；月份区间同理（与后端 UTC+8 口径在边界日可能差一两条）
    val zone = remember { ZoneId.systemDefault() }
    val groups = remember(state.items, zone) { groupByDay(state.items, zone) }

    LaunchedEffect(state.actionError) {
        state.actionError?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .statusBarsPadding(),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .height(64.dp)
                .padding(horizontal = Spacing.xl),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            if (topLevel) {
                // 常驻侧栏（展开宽度）下抽屉已在左侧，汉堡自动隐藏
                DrawerMenuButton(onOpenDrawer, modifier = Modifier.padding(end = Spacing.xs))
            }
            Text(
                text = stringResource(R.string.finance_title),
                style = MaterialTheme.typography.headlineSmall,
                modifier = Modifier.weight(1f),
            )
        }

        LazyColumn(
            modifier = Modifier.fillMaxSize(),
            contentPadding = androidx.compose.foundation.layout.PaddingValues(
                horizontal = Spacing.xl,
                vertical = Spacing.xs,
            ),
            verticalArrangement = Arrangement.spacedBy(Spacing.xs),
        ) {
            // 一句话解析 + 快速记账卡片
            item(key = "quick") {
                ParseBar(state = state, viewModel = viewModel)
                Spacer(Modifier.height(Spacing.xs))
                QuickAddCard(state = state, viewModel = viewModel)
            }

            // 月份切换 + 当月合计
            item(key = "month") {
                MonthBar(state = state, viewModel = viewModel)
            }

            when {
                state.listLoading -> item(key = "flow-state") {
                    LoadingBlock()
                }
                state.listError != null -> item(key = "flow-state") {
                    ErrorView(
                        message = state.listError.orEmpty(),
                        modifier = Modifier.height(160.dp),
                        onRetry = viewModel::refreshAll,
                    )
                }
                state.items.isEmpty() -> item(key = "flow-state") {
                    EmptyView(
                        text = stringResource(R.string.finance_empty_flow),
                        icon = Icons.Outlined.AccountBalanceWallet,
                        modifier = Modifier.height(160.dp),
                    )
                }
                else -> {
                    groups.forEach { group ->
                        item(key = "day-${group.date}") {
                            DayHeader(group = group)
                        }
                        group.items.forEach { expense ->
                            item(key = "expense-${expense.id}") {
                                ExpenseRow(
                                    expense = expense,
                                    onClick = { viewModel.openEdit(expense) },
                                    onDelete = { viewModel.requestDeleteExpense(expense) },
                                )
                            }
                        }
                    }
                    if (state.hasMore) {
                        item(key = "load-more") {
                            OutlinedButton(
                                onClick = viewModel::loadMore,
                                enabled = !state.listLoadingMore,
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .padding(vertical = Spacing.sm),
                            ) {
                                Text(
                                    stringResource(
                                        if (state.listLoadingMore) {
                                            R.string.finance_loading_more
                                        } else {
                                            R.string.finance_load_more
                                        },
                                    ),
                                )
                            }
                        }
                    }
                }
            }

            // 统计与预算分区
            item(key = "stats") {
                StatsSection(state = state, viewModel = viewModel)
            }
        }
    }

    state.editForm?.let { form ->
        ExpenseEditSheet(
            form = form,
            error = state.editError,
            saving = state.editFormSaving,
            viewModel = viewModel,
        )
    }

    state.deleteExpenseTarget?.let { target ->
        AlertDialog(
            onDismissRequest = viewModel::dismissDeleteExpense,
            title = { Text(stringResource(R.string.finance_delete_confirm_title)) },
            text = { Text(stringResource(R.string.finance_delete_confirm_text)) },
            confirmButton = {
                TextButton(onClick = viewModel::confirmDeleteExpense) {
                    Text(
                        stringResource(R.string.common_delete),
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            },
            dismissButton = {
                TextButton(onClick = viewModel::dismissDeleteExpense) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    state.budgetForm?.let { form ->
        BudgetFormSheet(form = form, viewModel = viewModel)
    }

    state.deleteBudgetTarget?.let { target ->
        AlertDialog(
            onDismissRequest = viewModel::dismissDeleteBudget,
            title = { Text(stringResource(R.string.finance_budget_delete_confirm_title)) },
            text = { Text(stringResource(R.string.finance_budget_delete_confirm_text)) },
            confirmButton = {
                TextButton(onClick = viewModel::confirmDeleteBudget) {
                    Text(
                        stringResource(R.string.common_delete),
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            },
            dismissButton = {
                TextButton(onClick = viewModel::dismissDeleteBudget) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/** 流水分区的加载态：不占满整屏，避免把统计分区顶出视口 */
@Composable
private fun LoadingBlock() {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .height(160.dp),
        horizontalArrangement = Arrangement.Center,
        verticalAlignment = Alignment.CenterVertically,
    ) {
        CircularProgressIndicator(modifier = Modifier.size(28.dp), strokeWidth = 3.dp)
    }
}

/** 一句话解析条：失败保留原文并给「重试 / 手动填写」 */
@Composable
private fun ParseBar(
    state: FinanceUiState,
    viewModel: FinanceViewModel,
) {
    Column(modifier = Modifier.fillMaxWidth()) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            OutlinedTextField(
                value = state.parseInput,
                onValueChange = viewModel::onParseInputChanged,
                placeholder = { Text(stringResource(R.string.finance_parse_hint)) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.weight(1f),
            )
            Spacer(Modifier.width(Spacing.xs))
            if (state.parseRunning) {
                CircularProgressIndicator(modifier = Modifier.size(24.dp), strokeWidth = 2.dp)
            } else {
                Button(
                    onClick = viewModel::parse,
                    // 输入为空时禁用（与网站一致），避免点了只得到一句「请先输入」
                    enabled = state.parseInput.isNotBlank(),
                    shape = RoundedCornerShape(Radii.control),
                ) {
                    Text(stringResource(R.string.finance_parse_submit))
                }
            }
        }
        if (state.parseError != null || state.parseInputEmpty) {
            Text(
                text = state.parseError ?: stringResource(R.string.finance_parse_empty),
                style = MaterialTheme.typography.labelLarge,
                color = MaterialTheme.colorScheme.error,
                modifier = Modifier.padding(top = Spacing.xs),
            )
            Row {
                TextButton(onClick = viewModel::parse) {
                    Text(stringResource(R.string.common_retry))
                }
                TextButton(onClick = viewModel::manualFill) {
                    Text(stringResource(R.string.finance_parse_manual))
                }
            }
        }
    }
}

/** 快速记账卡片：金额（元）、支出 / 收入、分类、发生时间、备注与提交 */
@Composable
private fun QuickAddCard(
    state: FinanceUiState,
    viewModel: FinanceViewModel,
) {
    val form = state.quick.form
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.padding(Spacing.sm), verticalArrangement = Arrangement.spacedBy(Spacing.xs)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                FilterChip(
                    selected = form.direction == ExpenseDirection.EXPENSE,
                    onClick = { viewModel.switchQuickDirection(ExpenseDirection.EXPENSE) },
                    label = { Text(stringResource(R.string.finance_direction_expense)) },
                )
                Spacer(Modifier.width(Spacing.xs))
                FilterChip(
                    selected = form.direction == ExpenseDirection.INCOME,
                    onClick = { viewModel.switchQuickDirection(ExpenseDirection.INCOME) },
                    label = { Text(stringResource(R.string.finance_direction_income)) },
                )
            }
            OutlinedTextField(
                value = form.amount,
                onValueChange = { value -> viewModel.updateQuickForm { it.copy(amount = value) } },
                label = { Text(stringResource(R.string.finance_quick_amount)) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
            // 分类：按方向过滤的固定清单，显示中文名
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
            ) {
                categoriesOf(form.direction).forEach { category ->
                    FilterChip(
                        selected = form.category == category,
                        onClick = { viewModel.updateQuickForm { it.copy(category = category) } },
                        label = { Text(categoryLabel(category)) },
                    )
                }
            }
            DateTimeField(
                label = stringResource(R.string.finance_occurred),
                value = form.occurredAt,
                onValueChange = { value -> viewModel.updateQuickForm { it.copy(occurredAt = value) } },
                emptyHint = stringResource(R.string.finance_occurred_now),
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = form.note,
                onValueChange = { value -> viewModel.updateQuickForm { it.copy(note = value) } },
                label = { Text(stringResource(R.string.finance_note)) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
            state.quick.error?.let { error ->
                Text(
                    text = financeErrorText(error),
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.error,
                )
            }
            Button(
                onClick = viewModel::saveQuick,
                enabled = !state.quick.saving,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(stringResource(R.string.finance_add))
            }
        }
    }
}

/** 月份切换行：上个月 / 标题 / 下个月 */
@Composable
private fun MonthBar(
    state: FinanceUiState,
    viewModel: FinanceViewModel,
) {
    val (year, month) = remember(state.month) { monthKeyParts(state.month) }
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .fillMaxWidth()
            .padding(top = Spacing.xs),
    ) {
        IconButton(onClick = viewModel::previousMonth) {
            Icon(
                Icons.Outlined.ArrowBack,
                contentDescription = stringResource(R.string.finance_prev_month),
            )
        }
        Text(
            text = stringResource(R.string.finance_month_format, year, month),
            style = MaterialTheme.typography.titleMedium,
            modifier = Modifier.weight(1f),
            textAlign = androidx.compose.ui.text.style.TextAlign.Center,
        )
        IconButton(onClick = viewModel::nextMonth) {
            Icon(
                Icons.Outlined.ArrowForward,
                contentDescription = stringResource(R.string.finance_next_month),
            )
        }
    }
    // 当月合计（接口按筛选条件不分页统计的口径）
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(vertical = Spacing.xs),
        horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
    ) {
        Text(
            text = stringResource(
                R.string.finance_sum_expense,
                minorToYuanText(state.monthExpenseMinor),
            ),
            style = MaterialTheme.typography.labelLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Text(
            text = stringResource(
                R.string.finance_sum_income,
                minorToYuanText(state.monthIncomeMinor),
            ),
            style = MaterialTheme.typography.labelLarge,
            color = MaterialTheme.colorScheme.primary,
        )
    }
}

/** 按天的分组头：日期 + 当天支出 / 收入 */
@Composable
private fun DayHeader(group: ExpenseDayGroup) {
    Text(
        text = stringResource(R.string.finance_day_format, group.date.monthValue, group.date.dayOfMonth),
        style = MaterialTheme.typography.labelLarge,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.padding(top = Spacing.sm),
    )
}

/** 单笔流水行：分类名 + 备注、金额；整行点开编辑，尾部删除按钮 */
@Composable
private fun ExpenseRow(
    expense: Expense,
    onClick: () -> Unit,
    onDelete: () -> Unit,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
        onClick = onClick,
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(start = Spacing.sm, top = Spacing.sm, bottom = Spacing.sm, end = Spacing.xs),
        ) {
            Column(Modifier.weight(1f)) {
                Text(
                    text = categoryLabel(expense.category),
                    style = MaterialTheme.typography.titleSmall,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (expense.note.isNotBlank()) {
                    Text(
                        text = expense.note,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            Text(
                text = stringResource(R.string.finance_amount_yuan, minorToYuanText(expense.amountMinor)),
                style = MaterialTheme.typography.titleSmall,
                color = if (expense.direction == ExpenseDirection.INCOME) {
                    MaterialTheme.colorScheme.primary
                } else {
                    MaterialTheme.colorScheme.onSurface
                },
                modifier = Modifier.padding(horizontal = Spacing.sm),
            )
            IconButton(onClick = onDelete) {
                Icon(
                    Icons.Outlined.Delete,
                    contentDescription = stringResource(R.string.cd_finance_delete),
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

/** 统计与预算分区：收支结余、分类合计条形、预算列表与新建入口 */
@Composable
private fun StatsSection(
    state: FinanceUiState,
    viewModel: FinanceViewModel,
) {
    Text(
        text = stringResource(R.string.finance_stats_title),
        style = MaterialTheme.typography.titleMedium,
        modifier = Modifier.padding(top = Spacing.sm),
    )
    when {
        state.statsLoading -> Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(vertical = Spacing.md),
            horizontalArrangement = Arrangement.Center,
        ) {
            CircularProgressIndicator(modifier = Modifier.size(24.dp), strokeWidth = 2.dp)
        }
        state.statsError != null -> Column(modifier = Modifier.fillMaxWidth()) {
            Text(
                text = state.statsError.orEmpty(),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            TextButton(onClick = viewModel::refreshAll) {
                Text(stringResource(R.string.common_retry))
            }
        }
        else -> {
            val stats = state.stats
            if (stats != null) {
                val balance = stats.incomeTotalMinor - stats.expenseTotalMinor
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(vertical = Spacing.xs),
                    horizontalArrangement = Arrangement.spacedBy(Spacing.md),
                ) {
                    Text(
                        text = stringResource(R.string.finance_stats_expense, minorToYuanText(stats.expenseTotalMinor)),
                        style = MaterialTheme.typography.bodyMedium,
                    )
                    Text(
                        text = stringResource(R.string.finance_stats_income, minorToYuanText(stats.incomeTotalMinor)),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.primary,
                    )
                    Text(
                        text = stringResource(R.string.finance_stats_balance, minorToYuanText(balance)),
                        style = MaterialTheme.typography.bodyMedium,
                        color = if (balance < 0) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurface,
                    )
                }
                CategoryBars(state = state)
            }
            BudgetList(state = state, viewModel = viewModel)
        }
    }
}

/** 分类合计条形：按金额占比画简单色条（不引图表库） */
@Composable
private fun CategoryBars(state: FinanceUiState) {
    val stats = state.stats ?: return
    val maxTotal = stats.byCategory.maxOfOrNull { it.totalMinor } ?: return
    if (maxTotal <= 0) return
    Column(modifier = Modifier.padding(top = Spacing.sm), verticalArrangement = Arrangement.spacedBy(Spacing.xs)) {
        stats.byCategory.forEach { stat ->
            val fraction = (stat.totalMinor.toDouble() / maxTotal.toDouble()).toFloat()
            Column {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(
                        text = categoryLabel(stat.category),
                        style = MaterialTheme.typography.labelMedium,
                        modifier = Modifier.weight(1f),
                    )
                    Text(
                        text = stringResource(R.string.finance_amount_yuan, minorToYuanText(stat.totalMinor)),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = Spacing.xs / 2),
                ) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth(fraction)
                            .height(6.dp)
                            .background(MaterialTheme.colorScheme.primary, RoundedCornerShape(3.dp)),
                    )
                }
            }
        }
    }
}

/** 预算列表：总额度 / 已用 / 剩余（超出标记）+ 修改 / 删除 */
@Composable
private fun BudgetList(
    state: FinanceUiState,
    viewModel: FinanceViewModel,
) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier.padding(top = Spacing.sm),
    ) {
        Text(
            text = stringResource(R.string.finance_budget_title),
            style = MaterialTheme.typography.titleMedium,
            modifier = Modifier.weight(1f),
        )
        IconButton(onClick = viewModel::openBudgetCreate) {
            Icon(Icons.Outlined.Add, contentDescription = stringResource(R.string.finance_budget_add))
        }
    }
    if (state.budgets.isEmpty()) {
        Text(
            text = stringResource(R.string.finance_budget_empty),
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        return
    }
    Column(verticalArrangement = Arrangement.spacedBy(Spacing.xs)) {
        state.budgets.forEach { budget ->
            BudgetRow(
                budget = budget,
                onEdit = { viewModel.openBudgetEdit(budget) },
                onDelete = { viewModel.requestDeleteBudget(budget) },
            )
        }
    }
}

@Composable
private fun BudgetRow(
    budget: Budget,
    onEdit: () -> Unit,
    onDelete: () -> Unit,
) {
    val remaining = budget.limitMinor - budget.spentMinor
    val over = remaining < 0
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
        onClick = onEdit,
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(start = Spacing.sm, top = Spacing.sm, bottom = Spacing.sm, end = Spacing.xs),
        ) {
            Column(Modifier.weight(1f)) {
                Text(
                    text = budget.scopeLabel(),
                    style = MaterialTheme.typography.titleSmall,
                )
                Text(
                    text = stringResource(
                        R.string.finance_budget_line,
                        minorToYuanText(budget.spentMinor),
                        minorToYuanText(budget.limitMinor),
                        minorToYuanText(remaining),
                    ),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            if (over) {
                Text(
                    text = stringResource(R.string.finance_budget_over),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(end = Spacing.xs),
                )
            }
            if (!budget.enabled) {
                Text(
                    text = stringResource(R.string.finance_budget_disabled),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(end = Spacing.xs),
                )
            }
            IconButton(onClick = onEdit) {
                Icon(
                    Icons.Outlined.Edit,
                    contentDescription = stringResource(R.string.finance_budget_edit),
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            IconButton(onClick = onDelete) {
                Icon(
                    Icons.Outlined.Delete,
                    contentDescription = stringResource(R.string.cd_finance_delete),
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

/** 预算范围名：总预算或支出分类名 */
@Composable
private fun Budget.scopeLabel(): String = category
    ?.let { categoryLabel(it) }
    ?: stringResource(R.string.finance_budget_overall)

/** 编辑流水底部表单（字段与快速记账一致，提交只带变化字段） */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ExpenseEditSheet(
    form: ExpenseFormState,
    error: String?,
    saving: Boolean,
    viewModel: FinanceViewModel,
) {
    ModalBottomSheet(onDismissRequest = viewModel::dismissEdit) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl),
        ) {
            Text(
                text = stringResource(R.string.finance_edit_title),
                style = MaterialTheme.typography.titleLarge,
            )
            Spacer(Modifier.height(Spacing.sm))
            Row(verticalAlignment = Alignment.CenterVertically) {
                FilterChip(
                    selected = form.direction == ExpenseDirection.EXPENSE,
                    onClick = { viewModel.switchEditDirection(ExpenseDirection.EXPENSE) },
                    label = { Text(stringResource(R.string.finance_direction_expense)) },
                )
                Spacer(Modifier.width(Spacing.xs))
                FilterChip(
                    selected = form.direction == ExpenseDirection.INCOME,
                    onClick = { viewModel.switchEditDirection(ExpenseDirection.INCOME) },
                    label = { Text(stringResource(R.string.finance_direction_income)) },
                )
            }
            OutlinedTextField(
                value = form.amount,
                onValueChange = { value -> viewModel.updateEditForm { it.copy(amount = value) } },
                label = { Text(stringResource(R.string.finance_quick_amount)) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
            ) {
                categoriesOf(form.direction).forEach { category ->
                    FilterChip(
                        selected = form.category == category,
                        onClick = { viewModel.updateEditForm { it.copy(category = category) } },
                        label = { Text(categoryLabel(category)) },
                    )
                }
            }
            DateTimeField(
                label = stringResource(R.string.finance_occurred),
                value = form.occurredAt,
                onValueChange = { value -> viewModel.updateEditForm { it.copy(occurredAt = value) } },
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = form.note,
                onValueChange = { value -> viewModel.updateEditForm { it.copy(note = value) } },
                label = { Text(stringResource(R.string.finance_note)) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
            error?.let {
                Text(
                    text = financeErrorText(it),
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(vertical = Spacing.xs),
                )
            }
            Button(
                onClick = viewModel::saveEdit,
                enabled = !saving,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = Spacing.sm, horizontal = Spacing.xl),
            ) {
                Text(stringResource(R.string.common_save))
            }
            Spacer(Modifier.height(Spacing.lg))
        }
    }
}

/** 预算新建 / 修改底部表单：范围（仅新建可选）、额度、启用开关 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun BudgetFormSheet(
    form: BudgetFormState,
    viewModel: FinanceViewModel,
) {
    ModalBottomSheet(onDismissRequest = viewModel::dismissBudgetForm) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl),
        ) {
            Text(
                text = stringResource(
                    if (form.editingId == null) R.string.finance_budget_add else R.string.finance_budget_edit,
                ),
                style = MaterialTheme.typography.titleLarge,
            )
            Spacer(Modifier.height(Spacing.sm))
            if (form.editingId == null) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    FilterChip(
                        selected = form.category == null,
                        onClick = { viewModel.updateBudgetForm { it.copy(category = null) } },
                        label = { Text(stringResource(R.string.finance_budget_overall)) },
                    )
                    Spacer(Modifier.width(Spacing.xs))
                }
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .horizontalScroll(rememberScrollState()),
                    horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
                ) {
                    EXPENSE_CATEGORIES.forEach { category ->
                        FilterChip(
                            selected = form.category == category,
                            onClick = { viewModel.updateBudgetForm { it.copy(category = category) } },
                            label = { Text(categoryLabel(category)) },
                        )
                    }
                }
            } else {
                // 创建后范围不可改（契约只允许改额度 / 档位 / 启用），展示当前范围
                val scopeText = form.category?.let { categoryLabel(it) }
                    ?: stringResource(R.string.finance_budget_overall)
                Text(
                    text = stringResource(R.string.finance_budget_scope_fixed, scopeText),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            OutlinedTextField(
                value = form.amount,
                onValueChange = { value -> viewModel.updateBudgetForm { it.copy(amount = value) } },
                label = { Text(stringResource(R.string.finance_budget_limit_input)) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.xs),
            )
            Row(
                verticalAlignment = Alignment.CenterVertically,
                // 整行是唯一可点目标（带 Switch 语义），Switch 自身不重复响应
                modifier = Modifier
                    .fillMaxWidth()
                    .toggleable(
                        value = form.enabled,
                        role = Role.Switch,
                        onValueChange = { checked ->
                            viewModel.updateBudgetForm { it.copy(enabled = checked) }
                        },
                    ),
            ) {
                Text(
                    text = stringResource(R.string.finance_budget_enabled),
                    style = MaterialTheme.typography.bodyMedium,
                    modifier = Modifier.weight(1f),
                )
                Switch(checked = form.enabled, onCheckedChange = null)
            }
            form.error?.let {
                Text(
                    text = financeErrorText(it),
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.error,
                )
            }
            Button(
                onClick = viewModel::saveBudget,
                enabled = !form.saving,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = Spacing.sm, horizontal = Spacing.xl),
            ) {
                Text(stringResource(R.string.common_save))
            }
            Spacer(Modifier.height(Spacing.lg))
        }
    }
}

/** 前端校验 / 后端错误 → 界面文案：带 finance: 前缀的是前端校验键名 */
@Composable
internal fun financeErrorText(error: String): String = when (error) {
    "finance:error_amount_required" -> stringResource(R.string.finance_error_amount_required)
    "finance:error_amount_invalid" -> stringResource(R.string.finance_error_amount_invalid)
    "finance:error_amount_too_large" -> stringResource(R.string.finance_error_amount_too_large)
    "finance:error_note_too_long" -> stringResource(R.string.finance_error_note_too_long)
    else -> error
}

/** 分类键 → 中文名；未知键原样显示（如后端将来新增分类） */
@Composable
internal fun categoryLabel(category: String): String = stringResource(categoryNameRes(category))

/** 分类键 → 文案资源 */
internal fun categoryNameRes(category: String): Int = when (category) {
    "food" -> R.string.finance_cat_food
    "transport" -> R.string.finance_cat_transport
    "shopping" -> R.string.finance_cat_shopping
    "housing" -> R.string.finance_cat_housing
    "entertainment" -> R.string.finance_cat_entertainment
    "medical" -> R.string.finance_cat_medical
    "education" -> R.string.finance_cat_education
    "social" -> R.string.finance_cat_social
    "salary" -> R.string.finance_cat_salary
    "bonus" -> R.string.finance_cat_bonus
    "investment" -> R.string.finance_cat_investment
    else -> R.string.finance_cat_other
}
