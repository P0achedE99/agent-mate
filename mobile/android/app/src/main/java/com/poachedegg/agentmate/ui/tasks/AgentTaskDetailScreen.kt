package com.poachedegg.agentmate.ui.tasks

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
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
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.KeyboardArrowDown
import androidx.compose.material.icons.outlined.KeyboardArrowUp
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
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
import com.poachedegg.agentmate.data.remote.dto.AgentTaskDetail
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStep
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStepStatus
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStepType
import com.poachedegg.agentmate.ui.chat.formatCostAmount
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.MarkdownText
import com.poachedegg.agentmate.ui.components.formatApiDateTime
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.ZoneId
import kotlinx.coroutines.delay

/** 详情页轮询间隔：与列表页一致 */
private const val DETAIL_POLL_INTERVAL_MS = 5_000L

/**
 * 自主任务详情页：状态 / 用时 / 暂停原因（confirm 给回到发起对话的入口）、
 * 步骤时间线（可展开输入输出摘要，progress 事件整页替换 + 轮询兜底）、
 * 结果（完成渲染 Markdown，失败 / 超时显示原因）、用量（轮数带约束上限）与
 * 干预区（运行中可请求暂停并显示「将在本轮结束后暂停」、已暂停可恢复并在
 * 达上限暂停时放宽轮数 / 费用、终态可删除）。进行中的任务每 5 秒静默刷新，
 * `agent_task.progress` 事件由 ViewModel 驱动。
 * 双栏（展开宽度）右栏形态：[paneTaskId] 非空时本页由双栏容器直接挂载，
 * 没有「agentTask/{taskId}」路由参数，ViewModel 按选中 id 分 key 创建并经
 * bind 注入——路由形态与双栏形态共用同一套界面与逻辑。
 */
@Composable
fun AgentTaskDetailScreen(
    snackbar: androidx.compose.material3.SnackbarHostState,
    onBack: () -> Unit = {},
    /** paused(confirm) 的「回到发起对话」入口：conversationId 是任务关联的发起对话 */
    onOpenConversation: (String) -> Unit = {},
    /** 双栏右栏形态的选中项；路由整页形态为 null（走 SavedStateHandle 参数） */
    paneTaskId: String? = null,
    viewModel: AgentTaskDetailViewModel = hiltViewModel(),
) {
    // 双栏形态按选中 id 分 key 取 VM（每个任务一份，互不串数据）并绑定加载；
    // 路由形态沿用调用点传入的默认 VM（id 来自路由参数）
    val detailViewModel: AgentTaskDetailViewModel = if (paneTaskId != null) {
        hiltViewModel(key = "task-pane-$paneTaskId")
    } else {
        viewModel
    }
    LaunchedEffect(detailViewModel, paneTaskId) {
        paneTaskId?.let(detailViewModel::bind)
    }
    val state by detailViewModel.uiState.collectAsStateWithLifecycle()
    val lifecycleOwner = LocalLifecycleOwner.current
    val context = LocalContext.current

    // 干预失败提示（后端中文说明），展示一次后清除
    LaunchedEffect(state.actionError) {
        state.actionError?.let {
            snackbar.showSnackbar(it)
            detailViewModel.clearActionError()
        }
    }

    // 删除成功：系统 Toast 提示后立即返回（showSnackbar 会挂起约 4 秒，
    // 等待会让返回像卡住）；列表刷新后任务即消失
    LaunchedEffect(state.deleted) {
        if (state.deleted) {
            android.widget.Toast.makeText(
                context,
                context.getString(R.string.agent_tasks_deleted_toast),
                android.widget.Toast.LENGTH_SHORT,
            ).show()
            detailViewModel.consumeDeleted()
            onBack()
        }
    }

    // 页面可见性：不可见时停轮询
    var visible by remember { mutableStateOf(true) }
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            visible = event == Lifecycle.Event.ON_RESUME
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    val polling = shouldPoll(
        hasActive = state.detail?.let { isTaskActive(it.task.status) } == true,
        visible = visible,
    )
    LaunchedEffect(polling) {
        if (!polling) return@LaunchedEffect
        while (true) {
            delay(DETAIL_POLL_INTERVAL_MS)
            detailViewModel.silentRefresh()
        }
    }

    // 终态任务的删除确认框
    var deleteConfirmOpen by remember { mutableStateOf(false) }

    Column(modifier = Modifier.fillMaxSize()) {
        AppTopBar(
            title = stringResource(R.string.agent_tasks_detail_title),
            onBack = onBack,
        )

        when {
            state.isLoading -> LoadingView(Modifier.weight(1f))
            state.error != null -> ErrorView(
                message = state.error.orEmpty(),
                modifier = Modifier.weight(1f),
                onRetry = detailViewModel::refresh,
            )
            else -> state.detail?.let { detail ->
                DetailContent(
                    detail = detail,
                    state = state,
                    viewModel = detailViewModel,
                    onOpenConversation = onOpenConversation,
                    onRequestDelete = { deleteConfirmOpen = true },
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }

    // 恢复任务：一句指示；达上限暂停时可放宽轮数 / 费用上限
    state.resumeForm?.let {
        ResumeDialog(
            state = state,
            viewModel = detailViewModel,
            onDismiss = detailViewModel::dismissResume,
        )
    }

    if (deleteConfirmOpen) {
        AlertDialog(
            onDismissRequest = { deleteConfirmOpen = false },
            title = { Text(stringResource(R.string.agent_tasks_delete_title)) },
            text = { Text(stringResource(R.string.agent_tasks_delete_text)) },
            confirmButton = {
                TextButton(
                    onClick = {
                        deleteConfirmOpen = false
                        detailViewModel.delete()
                    },
                    enabled = !state.actionRunning,
                ) {
                    Text(stringResource(R.string.agent_tasks_action_delete))
                }
            },
            dismissButton = {
                TextButton(onClick = { deleteConfirmOpen = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/** 详情主体：概览卡 + 步骤时间线 + 结果 + 用量 + 干预区 */
@Composable
private fun DetailContent(
    detail: AgentTaskDetail,
    state: AgentTaskDetailUiState,
    viewModel: AgentTaskDetailViewModel,
    onOpenConversation: (String) -> Unit,
    onRequestDelete: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val task = detail.task
    val zone = remember { ZoneId.systemDefault() }
    val steps = remember(detail.steps) { sortSteps(detail.steps) }

    LazyColumn(
        modifier = modifier.fillMaxSize(),
        contentPadding = PaddingValues(horizontal = Spacing.xl, vertical = Spacing.sm),
        verticalArrangement = Arrangement.spacedBy(Spacing.xs),
    ) {
        // 概览：目标全文、状态、用时、暂停原因、起止时间
        item(key = "overview") {
            Card(
                shape = RoundedCornerShape(Radii.card),
                colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
                modifier = Modifier.fillMaxWidth(),
            ) {
                Column(Modifier.padding(Spacing.sm)) {
                    Text(
                        text = task.goal,
                        style = MaterialTheme.typography.titleSmall,
                    )
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                        modifier = Modifier.padding(top = Spacing.xxs),
                    ) {
                        Text(
                            text = statusLabel(task.status),
                            style = MaterialTheme.typography.labelLarge,
                            color = statusColor(task.status),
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
                        if (state.isRefreshing) {
                            CircularProgressIndicator(modifier = Modifier.size(14.dp), strokeWidth = 2.dp)
                        }
                    }
                    PauseReasonLine(
                        task = task,
                        pauseRequested = state.pauseRequested,
                        mainConversationId = state.mainConversationId,
                        onOpenConversation = onOpenConversation,
                    )
                    Text(
                        text = stringResource(
                            R.string.agent_tasks_created_line,
                            formatApiDateTime(task.createdAt, zone).orEmpty(),
                        ),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(top = Spacing.xxs),
                    )
                    task.context?.takeIf { it.isNotBlank() }?.let { context ->
                        Text(
                            text = stringResource(R.string.agent_tasks_context_line, context),
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier.padding(top = Spacing.xxs),
                        )
                    }
                }
            }
        }

        // 步骤时间线
        item(key = "steps-title") {
            Text(
                text = stringResource(R.string.agent_tasks_section_steps),
                style = MaterialTheme.typography.titleSmall,
                modifier = Modifier.padding(top = Spacing.xs),
            )
        }
        if (steps.isEmpty()) {
            item(key = "steps-empty") {
                Text(
                    text = stringResource(R.string.agent_tasks_steps_preparing),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        } else {
            items(steps.size, key = { steps[it].index }) { i ->
                StepRow(step = steps[i])
            }
        }

        // 结果（完成渲染 Markdown；失败 / 超时 / 取消显示原因）。
        // paused 任务的 error_message（如达上限的说明）属于暂停原因：已由概览卡的
        // 「暂停原因」中性展示，不走「失败原因」红字区
        val showAsFailure = task.status == AgentTaskStatus.FAILED
        if (task.status != AgentTaskStatus.PAUSED && (task.result != null || task.errorMessage != null)) {
            item(key = "result-title") {
                Text(
                    text = stringResource(
                        if (showAsFailure) {
                            R.string.agent_tasks_error_section
                        } else {
                            R.string.agent_tasks_section_result
                        },
                    ),
                    style = MaterialTheme.typography.titleSmall,
                    modifier = Modifier.padding(top = Spacing.sm),
                )
            }
            item(key = "result-body") {
                Card(
                    shape = RoundedCornerShape(Radii.card),
                    colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(Modifier.padding(Spacing.sm)) {
                        when {
                            // 失败原因用错误色；超时 / 取消的原因走中性「结果」区
                            task.errorMessage != null && showAsFailure -> Text(
                                text = task.errorMessage,
                                style = MaterialTheme.typography.bodyMedium,
                                color = MaterialTheme.colorScheme.error,
                            )
                            task.errorMessage != null -> Text(
                                text = task.errorMessage,
                                style = MaterialTheme.typography.bodyMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            else -> MarkdownText(task.result.orEmpty())
                        }
                    }
                }
            }
        }

        // 用量（回填后展示）：轮数带约束上限（「2 / 5」），未给上限只显示已用
        item(key = "usage") {
            Column(modifier = Modifier.padding(top = Spacing.sm)) {
                Text(
                    text = stringResource(R.string.agent_tasks_section_usage),
                    style = MaterialTheme.typography.titleSmall,
                )
                Text(
                    text = if (task.maxRounds != null) {
                        stringResource(R.string.agent_tasks_rounds_line_with_limit, task.roundsUsed, task.maxRounds)
                    } else {
                        stringResource(R.string.agent_tasks_rounds_line, task.roundsUsed)
                    },
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
                task.usage?.let { usage ->
                    Text(
                        text = stringResource(
                            R.string.agent_tasks_tokens_line,
                            usage.inputTokens,
                            usage.outputTokens,
                        ),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    usage.cost?.let { cost ->
                        Text(
                            text = stringResource(R.string.agent_tasks_cost_line, formatCostAmount(cost)),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
                task.costCents?.let { cents ->
                    Text(
                        text = stringResource(R.string.agent_tasks_cost_line, formatCostCents(cents)),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
        }

        // 干预区
        item(key = "actions") {
            InterventionActions(
                task = task,
                busy = state.actionRunning,
                pauseRequested = state.pauseRequested,
                onPause = viewModel::pause,
                onOpenResume = viewModel::openResume,
                onCancel = viewModel::cancel,
                onRequestDelete = onRequestDelete,
                onOpenConversation = onOpenConversation,
            )
        }
    }
}

/** 暂停原因行：运行中已请求暂停显示「暂停请求中」；confirm 给确认入口（无会话回退主对话） */
@Composable
private fun PauseReasonLine(
    task: com.poachedegg.agentmate.data.remote.dto.AgentTask,
    pauseRequested: Boolean,
    mainConversationId: String?,
    onOpenConversation: (String) -> Unit,
) {
    if (pauseRequested) {
        Text(
            text = stringResource(R.string.agent_tasks_pause_requested),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.tertiary,
            modifier = Modifier.padding(top = Spacing.xxs),
        )
        return
    }
    task.pauseReason?.let { reason ->
        Text(
            text = stringResource(
                R.string.agent_tasks_paused_because,
                pauseReasonLabel(reason),
            ),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.tertiary,
            modifier = Modifier.padding(top = Spacing.xxs),
        )
        // 等待敏感确认：确认卡在发起对话里；安卓任务页新建的任务没有会话，
        // 服务端把这类确认卡发到主对话，入口跟着回退
        if (reason == com.poachedegg.agentmate.data.remote.dto.AgentTaskPauseReason.CONFIRM) {
            Text(
                text = stringResource(R.string.agent_tasks_await_confirm_note),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xxs),
            )
            val target = task.conversationId ?: mainConversationId
            if (target != null) {
                TextButton(
                    onClick = { onOpenConversation(target) },
                    contentPadding = androidx.compose.foundation.layout.PaddingValues(horizontal = Spacing.sm),
                    modifier = Modifier.padding(top = Spacing.xxs),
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
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
        }
    }
}

/** 干预区按钮：运行中可暂停（请求后进入不可重复点击态）；已暂停可恢复；终态可删除 */
@Composable
private fun InterventionActions(
    task: com.poachedegg.agentmate.data.remote.dto.AgentTask,
    busy: Boolean,
    pauseRequested: Boolean,
    onPause: () -> Unit,
    onOpenResume: () -> Unit,
    onCancel: () -> Unit,
    onRequestDelete: () -> Unit,
    onOpenConversation: (String) -> Unit,
) {
    val status = task.status
    if (!canPauseTask(status) && !canResumeTask(status) && !canCancelTask(status) && !canDeleteTask(status)) return
    Column(modifier = Modifier.padding(top = Spacing.sm)) {
        Row(horizontalArrangement = Arrangement.spacedBy(Spacing.sm)) {
            if (canResumeTask(status)) {
                Button(onClick = onOpenResume, enabled = !busy) {
                    Text(stringResource(R.string.agent_tasks_action_resume))
                }
            }
            if (isTaskActive(status)) {
                // 暂停：请求已发出（或排队任务已暂停）就禁用，防重复请求
                OutlinedButton(onClick = onPause, enabled = !busy && !pauseRequested) {
                    Text(stringResource(R.string.agent_tasks_action_pause))
                }
                OutlinedButton(onClick = onCancel, enabled = !busy) {
                    Text(stringResource(R.string.agent_tasks_action_cancel))
                }
            }
            if (canDeleteTask(status)) {
                OutlinedButton(onClick = onRequestDelete, enabled = !busy) {
                    Text(stringResource(R.string.agent_tasks_action_delete))
                }
            }
        }
        if (status == AgentTaskStatus.RUNNING) {
            Text(
                text = stringResource(
                    if (pauseRequested) R.string.agent_tasks_pause_requested_note
                    else R.string.agent_tasks_pause_hint_running,
                ),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xxs),
            )
        }
    }
}

/** 恢复对话框：一句指示；达上限暂停时显示放宽轮数 / 费用上限两个输入 */
@Composable
private fun ResumeDialog(
    state: AgentTaskDetailUiState,
    viewModel: AgentTaskDetailViewModel,
    onDismiss: () -> Unit,
) {
    val form = state.resumeForm ?: return
    val detail = state.detail
    val relaxLimit = detail?.task?.pauseReason == com.poachedegg.agentmate.data.remote.dto.AgentTaskPauseReason.LIMIT
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.agent_tasks_resume_title)) },
        text = {
            Column {
                // 信息行：放宽前先看到现状（轮数与上限、已对账费用）
                detail?.task?.let { resumeTask ->
                    if (resumeTask.maxRounds != null) {
                        Text(
                            text = stringResource(
                                R.string.agent_tasks_resume_info_rounds,
                                "${resumeTask.roundsUsed} / ${resumeTask.maxRounds}",
                            ),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    Text(
                        text = stringResource(
                            R.string.agent_tasks_resume_info_cost,
                            resumeTask.costCents?.let { "¥${formatCostCents(it)}" }
                                ?: stringResource(R.string.agent_tasks_resume_info_cost_none),
                        ),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(top = Spacing.xxs),
                    )
                }
                OutlinedTextField(
                    value = form.guidance,
                    onValueChange = { value -> viewModel.updateResumeForm { it.copy(guidance = value) } },
                    label = { Text(stringResource(R.string.agent_tasks_resume_guidance_label)) },
                    shape = RoundedCornerShape(Radii.control),
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = Spacing.xs),
                )
                if (relaxLimit) {
                    Text(
                        text = stringResource(R.string.agent_tasks_resume_limits_note),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(top = Spacing.xs),
                    )
                    OutlinedTextField(
                        value = form.maxRounds,
                        onValueChange = { value -> viewModel.updateResumeForm { it.copy(maxRounds = value) } },
                        label = { Text(stringResource(R.string.agent_tasks_resume_rounds_label)) },
                        supportingText = { Text(stringResource(R.string.agent_tasks_resume_rounds_hint)) },
                        isError = state.resumeFormError == AgentTaskResumeFormError.MAX_ROUNDS_INVALID ||
                            state.resumeFormError == AgentTaskResumeFormError.MAX_ROUNDS_BELOW_USED,
                        singleLine = true,
                        shape = RoundedCornerShape(Radii.control),
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(top = Spacing.xs),
                    )
                    OutlinedTextField(
                        value = form.costLimit,
                        onValueChange = { value -> viewModel.updateResumeForm { it.copy(costLimit = value) } },
                        label = { Text(stringResource(R.string.agent_tasks_resume_cost_label)) },
                        supportingText = { Text(stringResource(R.string.agent_tasks_resume_cost_hint)) },
                        isError = state.resumeFormError == AgentTaskResumeFormError.COST_LIMIT_INVALID,
                        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Decimal),
                        singleLine = true,
                        shape = RoundedCornerShape(Radii.control),
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(top = Spacing.xs),
                    )
                }
                state.resumeFormError?.let { error ->
                    Text(
                        text = resumeErrorText(error, detail?.task?.roundsUsed ?: 0),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.error,
                        modifier = Modifier.padding(top = Spacing.xs),
                    )
                }
            }
        },
        confirmButton = {
            TextButton(onClick = viewModel::resume, enabled = !state.actionRunning) {
                Text(stringResource(R.string.agent_tasks_action_resume))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss, enabled = !state.actionRunning) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

/** 恢复表单前置校验错误 → 界面文案（只有「必须大于已用轮数」带占位符） */
@Composable
internal fun resumeErrorText(error: AgentTaskResumeFormError, roundsUsed: Int): String = when (error) {
    AgentTaskResumeFormError.MAX_ROUNDS_BELOW_USED ->
        stringResource(R.string.agent_tasks_resume_error_rounds_below_used, roundsUsed)
    AgentTaskResumeFormError.MAX_ROUNDS_INVALID ->
        stringResource(R.string.agent_tasks_resume_error_rounds_invalid)
    AgentTaskResumeFormError.COST_LIMIT_INVALID ->
        stringResource(R.string.agent_tasks_resume_error_cost_invalid)
}

/** 单个步骤行：类型小标 + 标题 + 状态；进行中有动画，完成显示耗时；点击展开输入输出摘要 */
@Composable
private fun StepRow(step: AgentTaskStep) {
    var expanded by remember(step.index) { mutableStateOf(false) }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clickable { expanded = !expanded }
            .padding(vertical = Spacing.xs),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(
                text = stepTypeLabel(step.type),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.primary,
            )
            Spacer(Modifier.width(Spacing.xs))
            Text(
                text = step.title,
                style = MaterialTheme.typography.bodyMedium,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (step.status == AgentTaskStepStatus.RUNNING) {
                // 进行中的步骤带动画
                CircularProgressIndicator(modifier = Modifier.size(14.dp), strokeWidth = 2.dp)
            } else {
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = stepStatusLabel(step.status),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Icon(
                imageVector = if (expanded) Icons.Outlined.KeyboardArrowUp else Icons.Outlined.KeyboardArrowDown,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        // 完成的步骤显示耗时
        if (step.status == AgentTaskStepStatus.DONE && step.durationMs != null) {
            taskDurationOf(step.durationMs)?.let { duration ->
                Text(
                    text = stringResource(R.string.agent_tasks_step_duration, durationText(duration)),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
        }
        if (expanded) {
            step.inputSummary?.let {
                SummaryLine(labelRes = R.string.agent_tasks_step_input, text = it)
            }
            step.outputSummary?.let {
                SummaryLine(labelRes = R.string.agent_tasks_step_output, text = it)
            }
        }
    }
}

/** 输入 / 输出摘要行 */
@Composable
private fun SummaryLine(labelRes: Int, text: String) {
    Text(
        text = stringResource(labelRes),
        style = MaterialTheme.typography.labelMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.padding(top = Spacing.xxs),
    )
    Text(
        text = text,
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
}

/** 步骤类型 → 文案资源 */
@Composable
private fun stepTypeLabel(type: AgentTaskStepType): String = stringResource(
    when (type) {
        AgentTaskStepType.THINK -> R.string.agent_tasks_step_type_think
        AgentTaskStepType.TOOL -> R.string.agent_tasks_step_type_tool
        AgentTaskStepType.MESSAGE -> R.string.agent_tasks_step_type_message
    },
)

/** 步骤状态 → 文案资源 */
@Composable
private fun stepStatusLabel(status: AgentTaskStepStatus): String = stringResource(
    when (status) {
        AgentTaskStepStatus.RUNNING -> R.string.agent_tasks_step_status_running
        AgentTaskStepStatus.DONE -> R.string.agent_tasks_step_status_done
        AgentTaskStepStatus.FAILED -> R.string.agent_tasks_step_status_failed
        AgentTaskStepStatus.SKIPPED -> R.string.agent_tasks_step_status_skipped
    },
)
