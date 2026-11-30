package com.poachedegg.agentmate.ui.tasks

import androidx.annotation.StringRes
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.KeyboardArrowDown
import androidx.compose.material.icons.outlined.RocketLaunch
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.AgentTask
import com.poachedegg.agentmate.data.remote.dto.AgentTaskPauseReason
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlinx.coroutines.delay

/** 轮询间隔：后端 agent_task.progress 同步事件接通前，进行中的任务靠它刷新 */
private const val POLL_INTERVAL_MS = 5_000L

/**
 * 自主任务页（抽屉五入口之一）：状态页签（进行中 / 已暂停 / 已完成 / 已结束）、
 * 分页卡片列表、下拉刷新、新建（下达目标）。进行中的任务每 5 秒静默刷新，
 * 全部离开进行中或页面不可见即停；后端发出 agent_task.progress 同步事件后
 * 由 ViewModel 的事件入口一并驱动刷新。
 */
@Composable
fun AgentTasksScreen(
    snackbar: SnackbarHostState,
    onOpenDrawer: () -> Unit = {},
    /** 点击任务卡片进详情 */
    onOpenTask: (String) -> Unit = {},
    /** 没有可派发的智能体时，去智能体编辑页打开「允许派发」 */
    onGoAgentEditor: () -> Unit = {},
    /** paused(confirm) 的「回到发起对话」入口 */
    onOpenConversation: (String) -> Unit = {},
    /** 双栏左栏形态的选中项：对应卡片高亮；单栏整页形态恒为 null（不高亮） */
    selectedTaskId: String? = null,
    viewModel: AgentTasksViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val lifecycleOwner = LocalLifecycleOwner.current

    // 行内操作失败提示（翻页失败等），展示一次后清除
    LaunchedEffect(state.actionError) {
        state.actionError?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }

    // 页面可见性：不可见时停轮询（回到前台自动恢复）
    var visible by remember { mutableStateOf(true) }
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            visible = event == Lifecycle.Event.ON_RESUME
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    val polling = shouldPoll(hasActive = hasActiveTask(state.items), visible = visible)
    LaunchedEffect(polling) {
        if (!polling) return@LaunchedEffect
        while (true) {
            delay(POLL_INTERVAL_MS)
            viewModel.silentRefresh()
        }
    }

    // 新建成功：进详情（消费一次性 ID 防重复导航）
    LaunchedEffect(state.createdTaskId) {
        state.createdTaskId?.let { taskId ->
            viewModel.consumeCreatedTaskId()
            onOpenTask(taskId)
        }
    }

    Column(modifier = Modifier.fillMaxSize()) {
        // 顶级页：汉堡入口 + 标题 + 新建
        AppTopBar(
            title = stringResource(R.string.agent_tasks_title),
            menu = onOpenDrawer,
            actions = {
                IconButton(onClick = viewModel::openCreate) {
                    Icon(
                        Icons.Outlined.Add,
                        contentDescription = stringResource(R.string.cd_agent_task_create),
                    )
                }
            },
        )

        TaskTabRow(
            selected = state.tab,
            onSelect = viewModel::selectTab,
        )

        when {
            state.isLoading -> LoadingView(Modifier.weight(1f))
            state.error != null -> ErrorView(
                message = state.error.orEmpty(),
                modifier = Modifier.weight(1f),
                onRetry = viewModel::refresh,
            )
            state.items.isEmpty() -> EmptyView(
                text = stringResource(R.string.agent_tasks_empty),
                hint = stringResource(R.string.agent_tasks_empty_hint),
                icon = Icons.Outlined.RocketLaunch,
                modifier = Modifier.weight(1f),
            )
            else -> TaskList(
                state = state,
                viewModel = viewModel,
                onOpenTask = onOpenTask,
                onOpenConversation = onOpenConversation,
                selectedTaskId = selectedTaskId,
                modifier = Modifier.weight(1f),
            )
        }
    }

    state.form?.let {
        CreateTaskSheet(
            state = state,
            viewModel = viewModel,
            onGoAgentEditor = onGoAgentEditor,
        )
    }
}

/** 状态页签：进行中（排队 + 运行）/ 已暂停 / 已完成 / 已结束 */
@Composable
private fun TaskTabRow(
    selected: AgentTaskTab,
    onSelect: (AgentTaskTab) -> Unit,
) {
    Row(
        horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = Spacing.xl, vertical = Spacing.xs),
    ) {
        AgentTaskTab.entries.forEach { tab ->
            FilterChip(
                selected = selected == tab,
                onClick = { onSelect(tab) },
                label = { Text(stringResource(tabLabelRes(tab))) },
            )
        }
    }
}

@StringRes
internal fun tabLabelRes(tab: AgentTaskTab): Int = when (tab) {
    AgentTaskTab.ACTIVE -> R.string.agent_tasks_tab_active
    AgentTaskTab.PAUSED -> R.string.agent_tasks_tab_paused
    AgentTaskTab.COMPLETED -> R.string.agent_tasks_tab_completed
    AgentTaskTab.ENDED -> R.string.agent_tasks_tab_ended
}

/** 列表：下拉刷新 + 分页卡片 + 底部「加载更多」 */
@Composable
private fun TaskList(
    state: AgentTasksUiState,
    viewModel: AgentTasksViewModel,
    onOpenTask: (String) -> Unit,
    onOpenConversation: (String) -> Unit,
    selectedTaskId: String?,
    modifier: Modifier = Modifier,
) {
    PullToRefreshBox(
        isRefreshing = state.isRefreshing,
        onRefresh = viewModel::pullRefresh,
        modifier = modifier.fillMaxSize(),
    ) {
        LazyColumn(
            modifier = Modifier.fillMaxSize(),
            contentPadding = PaddingValues(horizontal = Spacing.xl, vertical = Spacing.xs),
            verticalArrangement = Arrangement.spacedBy(Spacing.xs),
        ) {
            items(state.items, key = { it.id }) { task ->
                TaskCard(
                    task = task,
                    agentName = state.agentNames[task.agentId],
                    stepProgress = state.stepProgress[task.id],
                    mainConversationId = state.mainConversationId,
                    selected = task.id == selectedTaskId,
                    onClick = { onOpenTask(task.id) },
                    onOpenConversation = onOpenConversation,
                )
            }
            if (state.hasMore) {
                item {
                    OutlinedButton(
                        onClick = viewModel::loadMore,
                        enabled = !state.isLoadingMore && !state.isRefreshing,
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(vertical = Spacing.sm),
                    ) {
                        Text(
                            stringResource(
                                if (state.isLoadingMore) {
                                    R.string.agent_tasks_loading_more
                                } else {
                                    R.string.agent_tasks_load_more
                                },
                            ),
                        )
                    }
                }
            }
        }
    }
}

/** 单张任务卡：目标（前两行）、状态、暂停原因、智能体、已用时长、步骤进度、费用（有值才显示）。
 * 双栏左栏形态下选中项加主色描边并染主色浅底（与智能体卡同口径） */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun TaskCard(
    task: AgentTask,
    agentName: String?,
    stepProgress: TaskStepProgress?,
    mainConversationId: String?,
    selected: Boolean,
    onClick: () -> Unit,
    onOpenConversation: (String) -> Unit,
) {
    Card(
        onClick = onClick,
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(
            containerColor = if (selected) {
                MaterialTheme.colorScheme.primary.copy(alpha = 0.10f)
            } else {
                MaterialTheme.colorScheme.surfaceContainer
            },
        ),
        border = if (selected) {
            BorderStroke(1.dp, MaterialTheme.colorScheme.primary)
        } else {
            null
        },
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.sm)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    text = task.goal,
                    style = MaterialTheme.typography.titleSmall,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = statusLabel(task.status),
                    style = MaterialTheme.typography.labelLarge,
                    color = statusColor(task.status),
                )
            }
            // 暂停原因（已暂停 / 已请求暂停的任务才有）：confirm 给回发起对话的入口
            when {
                isPauseRequested(task) -> Text(
                    text = stringResource(R.string.agent_tasks_pause_requested),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.tertiary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
                task.pauseReason != null -> {
                    Text(
                        text = stringResource(
                            R.string.agent_tasks_paused_because,
                            pauseReasonLabel(task.pauseReason),
                        ),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.tertiary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.padding(top = Spacing.xxs),
                    )
                    // 等待敏感确认：确认卡在发起对话里；无会话任务回退主对话（服务端口径）
                    if (task.pauseReason == AgentTaskPauseReason.CONFIRM) {
                        val target = task.conversationId ?: mainConversationId
                        if (target != null) {
                            TextButton(
                                onClick = { onOpenConversation(target) },
                                contentPadding = PaddingValues(horizontal = Spacing.sm),
                            ) {
                                Text(
                                    stringResource(
                                        if (task.conversationId != null) {
                                            R.string.agent_tasks_open_conversation
                                        } else {
                                            R.string.agent_tasks_go_main_confirm
                                        },
                                    ),
                                )
                            }
                        } else {
                            Text(
                                text = stringResource(R.string.agent_tasks_confirm_in_main),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.padding(top = Spacing.xxs),
                            )
                        }
                    }
                }
            }
            Row(
                horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                modifier = Modifier.padding(top = Spacing.xxs),
            ) {
                Text(
                    text = stringResource(
                        R.string.agent_tasks_agent_line,
                        agentName ?: stringResource(R.string.agent_tasks_unknown_agent),
                    ),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                elapsedMsOf(task, nowMs = System.currentTimeMillis())?.let { elapsed ->
                    taskDurationOf(elapsed)?.let { duration ->
                        Text(
                            text = stringResource(
                                R.string.agent_tasks_elapsed_line,
                                durationText(duration),
                            ),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
                Text(
                    text = stepProgress?.let {
                        stringResource(R.string.agent_tasks_steps_line, it.done, it.total)
                    } ?: stringResource(R.string.agent_tasks_steps_preparing),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                task.costCents?.let { cents ->
                    Text(
                        text = stringResource(R.string.agent_tasks_cost_line, formatCostCents(cents)),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
        }
    }
}

/** 状态 → 文案资源 */
@Composable
fun statusLabel(status: AgentTaskStatus): String = stringResource(
    when (status) {
        AgentTaskStatus.QUEUED -> R.string.agent_tasks_status_queued
        AgentTaskStatus.RUNNING -> R.string.agent_tasks_status_running
        AgentTaskStatus.PAUSED -> R.string.agent_tasks_status_paused
        AgentTaskStatus.COMPLETED -> R.string.agent_tasks_status_completed
        AgentTaskStatus.FAILED -> R.string.agent_tasks_status_failed
        AgentTaskStatus.CANCELLED -> R.string.agent_tasks_status_cancelled
        AgentTaskStatus.TIMEOUT -> R.string.agent_tasks_status_timeout
    },
)

/** 状态 → 主题语义色（运行用主色、失败用错误色、暂停与超时用第三色，其余中性） */
@Composable
fun statusColor(status: AgentTaskStatus) = when (status) {
    AgentTaskStatus.RUNNING -> MaterialTheme.colorScheme.primary
    AgentTaskStatus.FAILED -> MaterialTheme.colorScheme.error
    AgentTaskStatus.PAUSED, AgentTaskStatus.TIMEOUT -> MaterialTheme.colorScheme.tertiary
    AgentTaskStatus.QUEUED, AgentTaskStatus.COMPLETED, AgentTaskStatus.CANCELLED ->
        MaterialTheme.colorScheme.onSurfaceVariant
}

/** 暂停原因 → 文案资源 */
@Composable
fun pauseReasonLabel(reason: AgentTaskPauseReason): String = stringResource(
    when (reason) {
        AgentTaskPauseReason.USER -> R.string.agent_tasks_pause_reason_user
        AgentTaskPauseReason.CONFIRM -> R.string.agent_tasks_pause_reason_confirm
        AgentTaskPauseReason.LIMIT -> R.string.agent_tasks_pause_reason_limit
        AgentTaskPauseReason.ERROR -> R.string.agent_tasks_pause_reason_error
    },
)

/** 时长形状 → 文案 */
@Composable
fun durationText(duration: TaskDuration): String = when (duration) {
    is TaskDuration.Seconds -> stringResource(R.string.agent_tasks_duration_seconds, duration.value)
    is TaskDuration.Minutes -> stringResource(R.string.agent_tasks_duration_minutes, duration.value)
    is TaskDuration.HoursMinutes -> stringResource(
        R.string.agent_tasks_duration_hours_minutes,
        duration.hours,
        duration.minutes,
    )
}

// ---- 新建表单 ----

/**
 * 新建表单（底部抽屉）：目标（必填）、补充背景（可选）、智能体下拉（只列
 * 本人自建且「允许派发」的）、时限（分钟，缺省 90，1–480）。没有可派发的
 * 智能体时给出去编辑页的入口。
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun CreateTaskSheet(
    state: AgentTasksUiState,
    viewModel: AgentTasksViewModel,
    onGoAgentEditor: () -> Unit,
) {
    ModalBottomSheet(onDismissRequest = viewModel::dismissForm) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl),
        ) {
            val form = state.form ?: return@Column
            Text(
                text = stringResource(R.string.agent_tasks_create_title),
                style = MaterialTheme.typography.titleLarge,
            )
            Text(
                text = stringResource(R.string.agent_tasks_create_description),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xxs),
            )
            Spacer(Modifier.height(Spacing.sm))

            OutlinedTextField(
                value = form.goal,
                onValueChange = { value -> viewModel.updateForm { it.copy(goal = value) } },
                label = { Text(stringResource(R.string.agent_tasks_field_goal)) },
                placeholder = { Text(stringResource(R.string.agent_tasks_field_goal_placeholder)) },
                isError = state.formValidationError == AgentTaskFormError.GOAL_REQUIRED ||
                    state.formValidationError == AgentTaskFormError.GOAL_TOO_LONG,
                supportingText = state.formValidationError?.let { { Text(formErrorText(it)) } },
                minLines = 2,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )

            OutlinedTextField(
                value = form.context,
                onValueChange = { value -> viewModel.updateForm { it.copy(context = value) } },
                label = { Text(stringResource(R.string.agent_tasks_field_context)) },
                isError = state.formValidationError == AgentTaskFormError.CONTEXT_TOO_LONG,
                supportingText = state.formValidationError?.let { { Text(formErrorText(it)) } },
                minLines = 2,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.sm),
            )

            Text(
                text = stringResource(R.string.agent_tasks_field_agent),
                style = MaterialTheme.typography.labelLarge,
                modifier = Modifier.padding(top = Spacing.sm),
            )
            AgentDropdown(state = state, viewModel = viewModel)
            if (!state.agentsLoading && state.agents.isEmpty()) {
                // 没有可派发的智能体：提示去编辑页打开「允许派发」并给入口
                Text(
                    text = stringResource(R.string.agent_tasks_agent_empty_hint),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
                TextButton(onClick = {
                    viewModel.dismissForm()
                    onGoAgentEditor()
                }) {
                    Text(stringResource(R.string.agent_tasks_agent_empty_action))
                }
            } else if (state.formValidationError == AgentTaskFormError.AGENT_REQUIRED) {
                Text(
                    text = formErrorText(AgentTaskFormError.AGENT_REQUIRED),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }

            OutlinedTextField(
                value = form.timeLimit,
                onValueChange = { value -> viewModel.updateForm { it.copy(timeLimit = value) } },
                label = { Text(stringResource(R.string.agent_tasks_field_time_limit)) },
                supportingText = { Text(stringResource(R.string.agent_tasks_field_time_limit_hint)) },
                isError = state.formValidationError == AgentTaskFormError.TIME_LIMIT_INVALID,
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.sm),
            )

            // 费用上限（口径：按已对账的累计费用判定，对账有延迟；留空不限）
            OutlinedTextField(
                value = form.costLimit,
                onValueChange = { value -> viewModel.updateForm { it.copy(costLimit = value) } },
                label = { Text(stringResource(R.string.agent_tasks_field_cost_limit)) },
                supportingText = { Text(stringResource(R.string.agent_tasks_field_cost_limit_hint)) },
                isError = state.formValidationError == AgentTaskFormError.COST_LIMIT_INVALID,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Decimal),
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.sm),
            )

            state.formError?.let {
                Text(
                    text = it,
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(vertical = Spacing.xs),
                )
            }
            Button(
                onClick = viewModel::saveForm,
                enabled = !state.formSaving,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = Spacing.sm, horizontal = Spacing.xl),
            ) {
                Text(stringResource(R.string.agent_tasks_create_submit))
            }
            Spacer(Modifier.height(Spacing.lg))
        }
    }
}

/** 智能体下拉：按钮 + DropdownMenu（与自动化页同款，不引新组件） */
@Composable
private fun AgentDropdown(
    state: AgentTasksUiState,
    viewModel: AgentTasksViewModel,
) {
    var menuOpen by remember { mutableStateOf(false) }
    Box {
        OutlinedButton(
            onClick = { menuOpen = true },
            enabled = !state.agentsLoading && state.agents.isNotEmpty(),
            shape = RoundedCornerShape(Radii.control),
            modifier = Modifier
                .fillMaxWidth()
                .padding(top = Spacing.xxs),
        ) {
            val form = state.form
            Text(
                text = form?.agentName?.ifBlank { null }
                    ?: stringResource(R.string.agent_tasks_field_agent_placeholder),
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (state.agentsLoading) {
                CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
            } else {
                Icon(Icons.Outlined.KeyboardArrowDown, contentDescription = null)
            }
        }
        DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
            state.agents.forEach { option ->
                DropdownMenuItem(
                    text = { Text(option.name, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                    onClick = {
                        menuOpen = false
                        viewModel.selectAgent(option.id, option.name)
                    },
                )
            }
        }
    }
}

/** 前置校验错误 → 界面文案 */
@Composable
internal fun formErrorText(error: AgentTaskFormError): String = stringResource(
    when (error) {
        AgentTaskFormError.GOAL_REQUIRED -> R.string.agent_tasks_error_goal_required
        AgentTaskFormError.GOAL_TOO_LONG -> R.string.agent_tasks_error_goal_too_long
        AgentTaskFormError.CONTEXT_TOO_LONG -> R.string.agent_tasks_error_context_too_long
        AgentTaskFormError.AGENT_REQUIRED -> R.string.agent_tasks_error_agent_required
        AgentTaskFormError.TIME_LIMIT_INVALID -> R.string.agent_tasks_error_time_limit_invalid
        AgentTaskFormError.COST_LIMIT_INVALID -> R.string.agent_tasks_error_cost_limit_invalid
    },
)
