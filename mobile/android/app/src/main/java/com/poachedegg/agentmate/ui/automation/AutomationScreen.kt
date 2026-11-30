package com.poachedegg.agentmate.ui.automation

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
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.Bolt
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.KeyboardArrowDown
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.PlayArrow
import androidx.compose.material.icons.outlined.ReceiptLong
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.Automation
import com.poachedegg.agentmate.data.remote.dto.AutomationRun
import com.poachedegg.agentmate.data.remote.dto.AutomationRunStatus
import com.poachedegg.agentmate.data.remote.dto.AutomationTriggerType
import com.poachedegg.agentmate.ui.components.DateTimeField
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.formatApiDateTime
import com.poachedegg.agentmate.ui.components.DrawerMenuButton
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.ZoneId

/**
 * 自动化页（规划书 N16，手机首版）：分页列表（下拉刷新、加载更多）、
 * 启用开关、立即运行、删除、新建（定时 cron 或只跑一次）与运行记录抽屉
 * （含「结果回到对话」开关）。与网站端 AutomationsView 的差异（首版范围）：
 * 不做编辑、不做 Webhook 触发器及其令牌管理、不做一句话起草整个表单
 * （解析只用于定时字段）、不订阅 automation.completed 实时事件（打开运行
 * 记录时回填最新状态）。
 */
@Composable
fun AutomationScreen(
    snackbar: androidx.compose.material3.SnackbarHostState,
    /** 顶级入口（抽屉五入口 / 通知深链进入）：页头左侧汉堡按钮 */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    /** 对话页 automation_run 卡深链：进页即按 ID 打开运行记录抽屉 */
    initialRunsAutomationId: String? = null,
    /** 深链附带的自动化名称（抽屉标题回显用） */
    initialRunsAutomationName: String? = null,
    /** 「发回到：…」点击进入结果送回的会话 */
    onOpenConversation: (String) -> Unit = {},
    viewModel: AutomationViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val zone = remember { ZoneId.systemDefault() }
    val context = LocalContext.current

    // 深链参数：按 ID 直接打开运行记录抽屉（列表首屏另在后台装载并回填开关数据）
    LaunchedEffect(initialRunsAutomationId) {
        initialRunsAutomationId?.let { id ->
            viewModel.openRunsById(id, initialRunsAutomationName.orEmpty())
        }
    }

    LaunchedEffect(state.actionError) {
        state.actionError?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }
    LaunchedEffect(state.infoRes) {
        state.infoRes?.let { res ->
            snackbar.showSnackbar(context.getString(res))
            viewModel.clearInfo()
        }
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .statusBarsPadding(),
    ) {
        // 页头：标题 + 新建入口，规格与待办页头一致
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
            Column(Modifier.weight(1f)) {
                Text(
                    text = stringResource(R.string.automations_title),
                    style = MaterialTheme.typography.headlineSmall,
                )
                Text(
                    text = stringResource(R.string.automations_subtitle),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            IconButton(onClick = viewModel::openCreate) {
                Icon(Icons.Outlined.Add, contentDescription = stringResource(R.string.cd_automation_create))
            }
        }

        when {
            state.isLoading -> LoadingView(Modifier.weight(1f))
            state.error != null -> ErrorView(
                message = state.error.orEmpty(),
                modifier = Modifier.weight(1f),
                onRetry = viewModel::refresh,
            )
            state.items.isEmpty() -> EmptyView(
                text = stringResource(R.string.automations_empty),
                hint = stringResource(R.string.automations_empty_hint),
                icon = Icons.Outlined.Bolt,
                modifier = Modifier.weight(1f),
            )
            else -> AutomationList(
                state = state,
                viewModel = viewModel,
                zone = zone,
                modifier = Modifier.weight(1f),
            )
        }
    }

    state.form?.let { form ->
        AutomationFormSheet(
            form = form,
            state = state,
            viewModel = viewModel,
        )
    }

    state.deleteTarget?.let { target ->
        AlertDialog(
            onDismissRequest = viewModel::dismissDelete,
            title = { Text(stringResource(R.string.automations_delete_confirm_title)) },
            text = { Text(stringResource(R.string.automations_delete_confirm_text, target.name)) },
            confirmButton = {
                TextButton(onClick = viewModel::confirmDelete) {
                    Text(
                        stringResource(R.string.common_delete),
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            },
            dismissButton = {
                TextButton(onClick = viewModel::dismissDelete) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    if (state.runs.automationId != null) {
        RunsSheet(
            state = state,
            viewModel = viewModel,
            zone = zone,
            onOpenConversation = onOpenConversation,
        )
    }
}

/** 列表：下拉刷新 + 分页卡片 + 底部「加载更多」 */
@Composable
private fun AutomationList(
    state: AutomationUiState,
    viewModel: AutomationViewModel,
    zone: ZoneId,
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
            items(state.items, key = { it.id }) { item ->
                AutomationCard(
                    item = item,
                    lastRun = viewModel.lastRunOf(item),
                    agentName = agentDisplayName(item, state),
                    toggling = state.togglingId == item.id,
                    running = state.runningId == item.id,
                    onToggle = { viewModel.toggleEnabled(item, it) },
                    onRun = { viewModel.runNow(item) },
                    onOpenRuns = { viewModel.openRuns(item) },
                    onDelete = { viewModel.requestDelete(item) },
                    zone = zone,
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
                                    R.string.automations_loading_more
                                } else {
                                    R.string.automations_load_more
                                },
                            ),
                        )
                    }
                }
            }
        }
    }
}

/** 智能体名回显：下拉清单里找不到（清单还没加载或已改名）用占位文案 */
@Composable
private fun agentDisplayName(item: Automation, state: AutomationUiState): String =
    state.agents.firstOrNull { it.id == item.agentId }?.name
        ?: stringResource(R.string.automations_unknown_agent)

/** 单张自动化卡片：名称、徽标（跑完停用 / 来自对话）、触发器摘要、下次运行、智能体、最近一次运行 + 开关与菜单 */
@Composable
private fun AutomationCard(
    item: Automation,
    lastRun: LastRunSummary?,
    agentName: String,
    toggling: Boolean,
    running: Boolean,
    onToggle: (Boolean) -> Unit,
    onRun: () -> Unit,
    onOpenRuns: () -> Unit,
    onDelete: () -> Unit,
    zone: ZoneId,
) {
    var menuOpen by remember { mutableStateOf(false) }
    val isSchedule = item.trigger.type == AutomationTriggerType.SCHEDULE
    val isOnce = item.trigger.type == AutomationTriggerType.ONCE
    // 一次性跑完自动停用：给明确状态而不是像坏了（与网站端 isFinishedOnce 同口径）
    val finishedOnce = isFinishedOnce(item, hasLastRun = lastRun != null)
    // 开关的可访问名是稳定的「启用「名称」」（与网站端 switchLabel 同口径）
    val switchLabel = stringResource(R.string.cd_automation_switch, item.name)

    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            verticalAlignment = Alignment.Top,
            modifier = Modifier.padding(start = Spacing.sm, top = Spacing.sm, bottom = Spacing.sm, end = Spacing.xs),
        ) {
            Column(Modifier.weight(1f)) {
                Text(
                    text = item.name,
                    style = MaterialTheme.typography.titleSmall,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (finishedOnce || item.conversationId != null) {
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                        modifier = Modifier.padding(top = Spacing.xxs),
                    ) {
                        if (finishedOnce) {
                            Text(
                                text = stringResource(R.string.automations_once_finished_badge),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                        // 从对话里创建的自动化：带一个小标记
                        if (item.conversationId != null) {
                            Text(
                                text = stringResource(R.string.automations_from_conversation_badge),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
                if (item.description.isNotBlank()) {
                    Text(
                        text = item.description,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.padding(top = Spacing.xxs),
                    )
                }
                Text(
                    text = triggerLine(item, zone),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
                // next_run_at 对 schedule 与 once 都有意义（once 就是 run_at）
                if ((isSchedule || isOnce) && item.nextRunAt != null) {
                    Text(
                        text = stringResource(
                            R.string.automations_next_run_line,
                            formatApiDateTime(item.nextRunAt, zone).orEmpty(),
                        ),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                Text(
                    text = stringResource(R.string.automations_agent_line, agentName),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    modifier = Modifier.padding(top = Spacing.xxs),
                ) {
                    Text(
                        text = lastRun?.at
                            ?.let { stringResource(R.string.automations_last_run_line, formatApiDateTime(it, zone).orEmpty()) }
                            ?: stringResource(R.string.automations_never_run),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    lastRun?.status?.let { status ->
                        Spacer(Modifier.width(Spacing.xs))
                        Text(
                            text = runStatusLabel(status),
                            style = MaterialTheme.typography.labelMedium,
                            color = runStatusColor(status),
                        )
                    }
                }
            }
            // 启用开关：受控（没有乐观更新），失败时状态不动并提示，等价回滚
            Switch(
                checked = item.enabled,
                onCheckedChange = onToggle,
                enabled = !toggling,
                modifier = Modifier
                    .padding(start = Spacing.xs)
                    .semantics { contentDescription = switchLabel },
            )
            Box {
                IconButton(onClick = { menuOpen = true }) {
                    Icon(
                        Icons.Outlined.MoreVert,
                        contentDescription = stringResource(R.string.cd_automation_menu),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.automations_menu_run)) },
                        onClick = { menuOpen = false; onRun() },
                        leadingIcon = {
                            if (running) {
                                CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                            } else {
                                Icon(Icons.Outlined.PlayArrow, contentDescription = null)
                            }
                        },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.automations_menu_runs)) },
                        onClick = { menuOpen = false; onOpenRuns() },
                        leadingIcon = { Icon(Icons.Outlined.ReceiptLong, contentDescription = null) },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.common_delete)) },
                        onClick = { menuOpen = false; onDelete() },
                        leadingIcon = { Icon(Icons.Outlined.Delete, contentDescription = null) },
                    )
                }
            }
        }
    }
}

/** 触发器行文案：定时走 cron 人话摘要（北京时间口径）、once 显示「一次性：时间（只运行一次）」、webhook 显示「外部触发」 */
@Composable
private fun triggerLine(item: Automation, zone: ZoneId): String {
    val summary: String
    val note: String
    when (item.trigger.type) {
        AutomationTriggerType.SCHEDULE -> {
            summary = cronText(item.trigger.cron.orEmpty())
            note = stringResource(R.string.automations_beijing_time_note)
        }
        AutomationTriggerType.ONCE -> {
            val time = item.trigger.runAt?.let { formatApiDateTime(it, zone) }
            summary = time
                ?.let { stringResource(R.string.automations_trigger_once, it) }
                ?: stringResource(R.string.automations_trigger_once_missing)
            note = stringResource(R.string.automations_once_only_note)
        }
        AutomationTriggerType.WEBHOOK -> {
            summary = stringResource(R.string.automations_trigger_webhook)
            note = ""
        }
    }
    return stringResource(R.string.automations_trigger_line, summary, note)
}

/** 运行状态 → 文案资源 */
@Composable
fun runStatusLabel(status: AutomationRunStatus): String = stringResource(
    when (status) {
        AutomationRunStatus.QUEUED -> R.string.automations_status_queued
        AutomationRunStatus.RUNNING -> R.string.automations_status_running
        AutomationRunStatus.SUCCESS -> R.string.automations_status_success
        AutomationRunStatus.FAILED -> R.string.automations_status_failed
        AutomationRunStatus.TIMEOUT -> R.string.automations_status_timeout
        AutomationRunStatus.SKIPPED -> R.string.automations_status_skipped
    },
)

/** 运行状态 → 主题语义色（成功用主色、失败与超时用错误色，其余中性） */
@Composable
fun runStatusColor(status: AutomationRunStatus) = when (status) {
    AutomationRunStatus.SUCCESS -> MaterialTheme.colorScheme.primary
    AutomationRunStatus.FAILED, AutomationRunStatus.TIMEOUT -> MaterialTheme.colorScheme.error
    AutomationRunStatus.RUNNING -> MaterialTheme.colorScheme.tertiary
    AutomationRunStatus.QUEUED, AutomationRunStatus.SKIPPED -> MaterialTheme.colorScheme.onSurfaceVariant
}

/** cron 表达式 → 人话摘要；翻译不出的复杂组合回显原表达式（与网站端同口径） */
@Composable
fun cronText(expr: String): String {
    val descriptor = describeCron(expr) ?: return expr
    return cronDescriptorText(descriptor)
}

/** 描述符 → 文案；星期参数按当前语言渲染成「周一」/ "Mon" 等 */
@Composable
fun cronDescriptorText(descriptor: CronDescriptor): String = when (descriptor.phrase) {
    CronPhrase.EVERY_MINUTE -> stringResource(R.string.automations_cron_every_minute)
    CronPhrase.EVERY_MINUTES -> stringResource(R.string.automations_cron_every_minutes, descriptor.n ?: 1)
    CronPhrase.EVERY_HOUR -> stringResource(R.string.automations_cron_every_hour)
    CronPhrase.EVERY_HOURS -> stringResource(R.string.automations_cron_every_hours, descriptor.n ?: 1)
    CronPhrase.DAILY -> stringResource(R.string.automations_cron_daily, descriptor.time.orEmpty())
    CronPhrase.WEEKDAYS -> stringResource(R.string.automations_cron_weekdays, descriptor.time.orEmpty())
    CronPhrase.WEEKLY -> stringResource(
        R.string.automations_cron_weekly,
        weekdayLabel(descriptor.weekdays.firstOrNull() ?: 0),
        descriptor.time.orEmpty(),
    )
    CronPhrase.WEEKLY_MULTI -> {
        // 手工拼接星期串：@Composable 的 weekdayLabel 不能进非组合的 joinToString lambda
        val join = stringResource(R.string.automations_cron_weekday_join)
        var days = ""
        descriptor.weekdays.forEachIndexed { index, day ->
            if (index > 0) days += join
            days += weekdayLabel(day)
        }
        stringResource(R.string.automations_cron_weekly_multi, days, descriptor.time.orEmpty())
    }
    CronPhrase.MONTHLY -> stringResource(
        R.string.automations_cron_monthly,
        descriptor.dayOfMonth ?: 1,
        descriptor.time.orEmpty(),
    )
}

/** 星期序号（0=周日）→ 文案资源 */
@Composable
fun weekdayLabel(day: Int): String = stringResource(
    when (day) {
        0 -> R.string.automations_cron_weekday_0
        1 -> R.string.automations_cron_weekday_1
        2 -> R.string.automations_cron_weekday_2
        3 -> R.string.automations_cron_weekday_3
        4 -> R.string.automations_cron_weekday_4
        5 -> R.string.automations_cron_weekday_5
        else -> R.string.automations_cron_weekday_6
    },
)

// ---- 新建表单 ----

/**
 * 新建表单（底部抽屉）：名称、智能体（本人的自建智能体下拉）、定时（自然
 * 语言输入，失焦或「检查」时调解析接口显示解析结果；解析不出提示换种说法；
 * 直接输入 5 段 cron 的走本地校验）、提示词、启用开关。动作固定「运行后
 * 通知」（首版不提供 Webhook 动作与编辑）。
 */
@OptIn(androidx.compose.material3.ExperimentalMaterial3Api::class)
@Composable
private fun AutomationFormSheet(
    form: AutomationFormState,
    state: AutomationUiState,
    viewModel: AutomationViewModel,
) {
    ModalBottomSheet(onDismissRequest = viewModel::dismissForm) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl),
        ) {
            Text(
                text = stringResource(R.string.automations_form_create_title),
                style = MaterialTheme.typography.titleLarge,
            )
            Text(
                text = stringResource(R.string.automations_form_description),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xxs),
            )
            Spacer(Modifier.height(Spacing.sm))

            OutlinedTextField(
                value = form.name,
                onValueChange = { value -> viewModel.updateForm { it.copy(name = value) } },
                label = { Text(stringResource(R.string.automations_field_name)) },
                placeholder = { Text(stringResource(R.string.automations_field_name_placeholder)) },
                isError = state.formValidationError == AutomationFormError.NAME_REQUIRED ||
                    state.formValidationError == AutomationFormError.NAME_TOO_LONG,
                supportingText = state.formValidationError?.let { { Text(automationErrorText(it)) } },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )

            Text(
                text = stringResource(R.string.automations_field_agent),
                style = MaterialTheme.typography.labelLarge,
                modifier = Modifier.padding(top = Spacing.sm),
            )
            AgentDropdown(
                form = form,
                state = state,
                viewModel = viewModel,
            )
            if (state.formValidationError == AutomationFormError.AGENT_REQUIRED) {
                Text(
                    text = automationErrorText(AutomationFormError.AGENT_REQUIRED),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }

            // 触发方式（Webhook 首版不支持，不出现）：定时 / 只跑一次
            Text(
                text = stringResource(R.string.automations_field_trigger_type),
                style = MaterialTheme.typography.labelLarge,
                modifier = Modifier.padding(top = Spacing.sm),
            )
            Row(
                horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.xxs),
            ) {
                AutomationFormTriggerMode.entries.forEach { mode ->
                    FilterChip(
                        selected = form.triggerMode == mode,
                        onClick = {
                            viewModel.updateForm {
                                it.copy(
                                    triggerMode = mode,
                                    // 切换形态时清掉另一形态的解析结果与错误
                                    parsedCron = null,
                                    runAt = if (mode == AutomationFormTriggerMode.ONCE) it.runAt else null,
                                )
                            }
                        },
                        label = {
                            Text(
                                stringResource(
                                    if (mode == AutomationFormTriggerMode.ONCE) {
                                        R.string.automations_trigger_type_once
                                    } else {
                                        R.string.automations_trigger_type_schedule
                                    },
                                ),
                            )
                        },
                    )
                }
            }

            if (form.triggerMode == AutomationFormTriggerMode.ONCE) {
                // 只跑一次：选日期 + 时间；到点只运行一次，跑完自动停用
                DateTimeField(
                    label = stringResource(R.string.automations_once_field_label),
                    value = form.runAt,
                    onValueChange = { value -> viewModel.updateForm { it.copy(runAt = value) } },
                    isError = state.formValidationError == AutomationFormError.ONCE_REQUIRED ||
                        state.formValidationError == AutomationFormError.ONCE_INVALID ||
                        state.formValidationError == AutomationFormError.ONCE_PAST,
                    supportingText = state.formValidationError?.let { { Text(automationErrorText(it)) } },
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = Spacing.xxs),
                )
                Text(
                    text = stringResource(R.string.automations_trigger_once_hint),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            } else {
                ScheduleField(
                    form = form,
                    state = state,
                    viewModel = viewModel,
                )
            }

            OutlinedTextField(
                value = form.prompt,
                onValueChange = { value -> viewModel.updateForm { it.copy(prompt = value) } },
                label = { Text(stringResource(R.string.automations_field_prompt)) },
                placeholder = { Text(stringResource(R.string.automations_field_prompt_placeholder)) },
                isError = state.formValidationError == AutomationFormError.PROMPT_REQUIRED ||
                    state.formValidationError == AutomationFormError.PROMPT_TOO_LONG,
                supportingText = state.formValidationError?.let { { Text(automationErrorText(it)) } },
                minLines = 3,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.sm),
            )

            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.sm),
            ) {
                Text(
                    text = stringResource(R.string.automations_form_enabled),
                    style = MaterialTheme.typography.labelLarge,
                    modifier = Modifier.weight(1f),
                )
                Switch(
                    checked = form.enabled,
                    onCheckedChange = { checked -> viewModel.updateForm { it.copy(enabled = checked) } },
                )
            }
            Text(
                text = stringResource(R.string.automations_action_fixed_note),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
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
                Text(stringResource(R.string.common_save))
            }
            Spacer(Modifier.height(Spacing.lg))
        }
    }
}

/** 智能体下拉：按钮 + DropdownMenu（与仓库既有的菜单模式一致，不引新组件） */
@Composable
private fun AgentDropdown(
    form: AutomationFormState,
    state: AutomationUiState,
    viewModel: AutomationViewModel,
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
            Text(
                text = form.agentName.ifBlank { stringResource(R.string.automations_field_agent_placeholder) },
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
            if (state.agents.isEmpty()) {
                DropdownMenuItem(
                    text = { Text(stringResource(R.string.automations_field_agent_empty)) },
                    onClick = { menuOpen = false },
                )
            }
            state.agents.forEach { option ->
                DropdownMenuItem(
                    text = { Text(option.name, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                    onClick = {
                        menuOpen = false
                        viewModel.selectAgent(option)
                    },
                )
            }
        }
    }
}

/** 定时字段：自然语言输入 + 「检查」；失焦同样触发解析，解析结果显示在下方 */
@Composable
private fun ScheduleField(
    form: AutomationFormState,
    state: AutomationUiState,
    viewModel: AutomationViewModel,
) {
    var scheduleFocused by remember { mutableStateOf(false) }

    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .fillMaxWidth()
            .padding(top = Spacing.sm),
    ) {
        OutlinedTextField(
            value = form.scheduleInput,
            onValueChange = { value -> viewModel.updateForm { it.copy(scheduleInput = value) } },
            label = { Text(stringResource(R.string.automations_field_schedule)) },
            placeholder = { Text(stringResource(R.string.automations_field_schedule_placeholder)) },
            isError = state.formValidationError == AutomationFormError.SCHEDULE_REQUIRED ||
                state.formValidationError == AutomationFormError.SCHEDULE_UNRESOLVED ||
                state.formValidationError == AutomationFormError.SCHEDULE_INVALID,
            supportingText = state.formValidationError?.let { { Text(automationErrorText(it)) } },
            singleLine = true,
            shape = RoundedCornerShape(Radii.control),
            modifier = Modifier
                .weight(1f)
                .onFocusChanged { focusState ->
                    val wasFocused = scheduleFocused
                    scheduleFocused = focusState.isFocused
                    // 失焦且输入非空时自动检查一次（输入本身是 cron 的走本地校验）
                    if (wasFocused && !focusState.isFocused) viewModel.checkSchedule()
                },
        )
        Spacer(Modifier.width(Spacing.xs))
        if (state.scheduleChecking) {
            CircularProgressIndicator(modifier = Modifier.size(24.dp), strokeWidth = 2.dp)
        } else {
            Button(
                onClick = viewModel::checkSchedule,
                enabled = form.scheduleInput.isNotBlank(),
                shape = RoundedCornerShape(Radii.control),
            ) {
                Text(stringResource(R.string.automations_schedule_check))
            }
        }
    }

    when {
        // 解析成功：显示人话摘要（北京时间口径）
        form.parsedCron != null -> Text(
            text = stringResource(
                R.string.automations_schedule_parsed_line,
                cronText(form.parsedCron.orEmpty()),
                stringResource(R.string.automations_beijing_time_note),
            ),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.primary,
            modifier = Modifier.padding(top = Spacing.xxs),
        )
        // 检查失败：后端说明优先（如 13808 的「暂时无法解析」），否则本地文案
        state.scheduleHintText != null -> Text(
            text = state.scheduleHintText.orEmpty(),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.error,
            modifier = Modifier.padding(top = Spacing.xxs),
        )
        state.scheduleHintRes != null -> Text(
            text = stringResource(state.scheduleHintRes),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.error,
            modifier = Modifier.padding(top = Spacing.xxs),
        )
    }
}

/** 前置校验错误 → 界面文案 */
@Composable
internal fun automationErrorText(error: AutomationFormError): String = stringResource(
    when (error) {
        AutomationFormError.NAME_REQUIRED -> R.string.automations_error_name_required
        AutomationFormError.NAME_TOO_LONG -> R.string.automations_error_name_too_long
        AutomationFormError.AGENT_REQUIRED -> R.string.automations_error_agent_required
        AutomationFormError.PROMPT_REQUIRED -> R.string.automations_error_prompt_required
        AutomationFormError.PROMPT_TOO_LONG -> R.string.automations_error_prompt_too_long
        AutomationFormError.SCHEDULE_REQUIRED -> R.string.automations_error_schedule_required
        AutomationFormError.SCHEDULE_UNRESOLVED -> R.string.automations_error_schedule_unresolved
        AutomationFormError.SCHEDULE_INVALID -> R.string.automations_error_schedule_invalid
        AutomationFormError.ONCE_REQUIRED -> R.string.automations_error_once_required
        AutomationFormError.ONCE_INVALID -> R.string.automations_error_once_invalid
        AutomationFormError.ONCE_PAST -> R.string.automations_error_once_past
    },
)

// ---- 运行记录抽屉 ----

/** 运行记录抽屉：分页列表；每条显示状态、触发来源、开始时间、耗时与结果摘要；顶部带「结果回到对话」开关 */
@OptIn(androidx.compose.material3.ExperimentalMaterial3Api::class)
@Composable
private fun RunsSheet(
    state: AutomationUiState,
    viewModel: AutomationViewModel,
    zone: ZoneId,
    onOpenConversation: (String) -> Unit,
) {
    val runs = state.runs
    ModalBottomSheet(onDismissRequest = viewModel::dismissRuns) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = Spacing.xl),
        ) {
            Text(
                text = stringResource(R.string.automations_runs_title),
                style = MaterialTheme.typography.titleLarge,
            )
            Text(
                text = stringResource(R.string.automations_runs_of, runs.automationName),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )

            // 「结果回到对话」开关（对话里创建的自动化）：切换即 PATCH
            if (runs.deliverToConversation != null) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = Spacing.xs),
                ) {
                    Column(Modifier.weight(1f)) {
                        Text(
                            text = stringResource(R.string.automations_deliver_title),
                            style = MaterialTheme.typography.labelLarge,
                        )
                        Text(
                            text = stringResource(R.string.automations_deliver_hint),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        // 目标会话：主对话给「主对话」，其余会话给「会话」，可点击进入
                        runs.conversationId?.let { conversationId ->
                            val isMain = conversationId == state.mainConversationId
                            TextButton(onClick = { onOpenConversation(conversationId) }) {
                                Text(
                                    text = stringResource(R.string.automations_deliver_target_prefix) + " " + stringResource(
                                        if (isMain) {
                                            R.string.automations_deliver_target_main
                                        } else {
                                            R.string.automations_deliver_target_conversation
                                        },
                                    ),
                                )
                            }
                        }
                    }
                    Switch(
                        checked = runs.deliverToConversation,
                        onCheckedChange = viewModel::setDeliverToConversation,
                        enabled = !runs.deliverToggling,
                    )
                }
            }

            // 抽屉内翻页失败的就地提示
            runs.actionError?.let {
                Text(
                    text = it,
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
            Spacer(Modifier.height(Spacing.sm))

            when {
                runs.isLoading -> LoadingView(Modifier.height(160.dp))
                runs.items.isEmpty() -> EmptyView(
                    text = stringResource(R.string.automations_runs_empty),
                    modifier = Modifier.height(160.dp),
                )
                else -> {
                    LazyColumn(
                        modifier = Modifier
                            .fillMaxWidth()
                            .weight(1f, fill = false),
                        verticalArrangement = Arrangement.spacedBy(Spacing.xs),
                    ) {
                        items(runs.items, key = { it.id }) { run ->
                            RunCard(run = run, zone = zone)
                        }
                        if (runs.hasMore) {
                            item {
                                OutlinedButton(
                                    onClick = viewModel::loadMoreRuns,
                                    enabled = !runs.isLoadingMore,
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .padding(vertical = Spacing.sm),
                                ) {
                                    Text(
                                        stringResource(
                                            if (runs.isLoadingMore) {
                                                R.string.automations_loading_more
                                            } else {
                                                R.string.automations_runs_load_more
                                            },
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
            Spacer(Modifier.height(Spacing.lg))
        }
    }
}

/** 单条运行记录：状态、触发来源、开始时间、耗时、失败原因或输出摘要 */
@Composable
private fun RunCard(
    run: AutomationRun,
    zone: ZoneId,
) {
    Card(
        shape = RoundedCornerShape(Radii.control),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.sm)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    text = runStatusLabel(run.status),
                    style = MaterialTheme.typography.labelLarge,
                    color = runStatusColor(run.status),
                    modifier = Modifier.weight(1f, fill = false),
                )
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = runTriggerLabel(run),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Text(
                text = run.startedAt
                    ?.let { stringResource(R.string.automations_last_run_line, formatApiDateTime(it, zone).orEmpty()) }
                    ?: stringResource(R.string.automations_duration_not_started),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xxs),
            )
            Text(
                text = durationText(run.durationMs),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            run.errorMessage?.let { error ->
                Text(
                    text = stringResource(R.string.automations_run_error_line, error),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
            if (run.errorMessage == null) {
                outputPreview(run.output)?.let { preview ->
                    Text(
                        text = stringResource(R.string.automations_run_output_label),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(top = Spacing.xxs),
                    )
                    Text(
                        text = preview,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurface,
                        maxLines = 3,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

/** 触发来源文案（定时 / Webhook / 手动） */
@Composable
private fun runTriggerLabel(run: AutomationRun): String = stringResource(
    when (run.triggerType) {
        com.poachedegg.agentmate.data.remote.dto.AutomationRunTriggerType.SCHEDULE -> R.string.automations_run_trigger_schedule
        com.poachedegg.agentmate.data.remote.dto.AutomationRunTriggerType.WEBHOOK -> R.string.automations_run_trigger_webhook
        com.poachedegg.agentmate.data.remote.dto.AutomationRunTriggerType.MANUAL -> R.string.automations_run_trigger_manual
    },
)

/** 耗时 → 文案；未结束按「排队中」（与网站端 notStarted 同口径） */
@Composable
private fun durationText(durationMs: Long?): String = when (val d = runDuration(durationMs)) {
    RunDuration.NotStarted -> stringResource(R.string.automations_duration_not_started)
    is RunDuration.MilliSeconds -> stringResource(R.string.automations_duration_ms, d.value)
    is RunDuration.Seconds -> stringResource(R.string.automations_duration_sec, d.value)
    is RunDuration.MinutesSeconds -> stringResource(R.string.automations_duration_min_sec, d.minutes, d.seconds)
}
