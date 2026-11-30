package com.poachedegg.agentmate.ui.todo

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.Alarm
import androidx.compose.material.icons.outlined.CheckCircle
import androidx.compose.material.icons.outlined.Checklist
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material.icons.outlined.Event
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.Repeat
import androidx.compose.material.icons.outlined.Replay
import androidx.compose.material3.AlertDialog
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
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.formatApiDateTime
import com.poachedegg.agentmate.ui.components.DrawerMenuButton
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.LocalDateTime
import java.time.ZoneId

/**
 * 待办页（规划书 H5 手机侧）：顶部一句话解析 + 未完成 / 已完成过滤列表 +
 * 新建 / 编辑底部表单。列表时间按本地时区展示，过期未完成有醒目标记。
 */
@Composable
fun TodoScreen(
    snackbar: androidx.compose.material3.SnackbarHostState,
    /** 从通知 / 提醒深链进来时定位到对应任务（卡片高亮） */
    highlightTaskId: String? = null,
    /** 顶级入口（抽屉五入口 / 通知深链进入）：页头左侧汉堡按钮 */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    viewModel: TodoViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val zone = remember { ZoneId.systemDefault() }
    val context = androidx.compose.ui.platform.LocalContext.current

    // 桌面待办小组件的「新建」入口：一次性信号由页面可见时消费并打开表单
    // （取走即清空；已在待办页时导航原地不动，靠这里的收集兜住）
    val pendingCreate by viewModel.pendingCreateRequest.collectAsStateWithLifecycle()
    LaunchedEffect(pendingCreate) {
        if (pendingCreate != null) viewModel.consumePendingCreateRequest()
    }

    LaunchedEffect(state.actionError) {
        state.actionError?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }

    // POST_NOTIFICATIONS（N7）：第一次创建带提醒时间的待办时请求；被拒过不再弹
    val gateViewModel: com.poachedegg.agentmate.ui.notifications.NotificationGateViewModel = hiltViewModel()
    val permissionLauncher = androidx.activity.compose.rememberLauncherForActivityResult(
        androidx.activity.result.contract.ActivityResultContracts.RequestPermission(),
    ) { granted ->
        if (!granted) gateViewModel.markDeclined()
    }
    LaunchedEffect(Unit) {
        viewModel.events.collect { event ->
            if (event !is TodoUiEvent.ReminderTaskSaved) return@collect
            if (android.os.Build.VERSION.SDK_INT < android.os.Build.VERSION_CODES.TIRAMISU) return@collect
            val granted = androidx.core.content.ContextCompat.checkSelfPermission(
                context,
                android.Manifest.permission.POST_NOTIFICATIONS,
            ) == android.content.pm.PackageManager.PERMISSION_GRANTED
            if (gateViewModel.shouldRequest(granted)) {
                permissionLauncher.launch(android.Manifest.permission.POST_NOTIFICATIONS)
            }
        }
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .statusBarsPadding(),
    ) {
        // 页头：标题 + 新建入口，规格与其它顶级页一致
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
                text = stringResource(R.string.todo_title),
                style = MaterialTheme.typography.headlineSmall,
                modifier = Modifier.weight(1f),
            )
            IconButton(onClick = viewModel::openCreate) {
                Icon(Icons.Outlined.Add, contentDescription = stringResource(R.string.cd_todo_create))
            }
        }

        ParseBar(
            state = state,
            viewModel = viewModel,
        )

        // 未完成 / 已完成过滤
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = Spacing.xl),
            horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
        ) {
            FilterChip(
                selected = state.filter == TodoFilter.PENDING,
                onClick = { viewModel.setFilter(TodoFilter.PENDING) },
                label = { Text(stringResource(R.string.todo_filter_pending)) },
            )
            FilterChip(
                selected = state.filter == TodoFilter.DONE,
                onClick = { viewModel.setFilter(TodoFilter.DONE) },
                label = { Text(stringResource(R.string.todo_filter_done)) },
            )
        }

        Spacer(Modifier.height(Spacing.sm))

        when {
            state.isLoading -> LoadingView(Modifier.weight(1f))
            state.error != null -> ErrorView(
                message = state.error.orEmpty(),
                modifier = Modifier.weight(1f),
                onRetry = viewModel::refresh,
            )
            state.items.isEmpty() -> EmptyView(
                text = stringResource(
                    if (state.filter == TodoFilter.PENDING) R.string.todo_empty_pending else R.string.todo_empty_done,
                ),
                icon = Icons.Outlined.Checklist,
                modifier = Modifier.weight(1f),
            )
            else -> TaskList(
                state = state,
                viewModel = viewModel,
                zone = zone,
                highlightTaskId = highlightTaskId,
                modifier = Modifier.weight(1f),
            )
        }
    }

    state.form?.let { form ->
        TodoFormSheet(
            form = form,
            validationError = state.formValidationError,
            backendError = state.formError,
            saving = state.formSaving,
            viewModel = viewModel,
            zone = zone,
        )
    }

    state.deleteTarget?.let { target ->
        AlertDialog(
            onDismissRequest = viewModel::dismissDelete,
            title = { Text(stringResource(R.string.todo_delete_confirm_title)) },
            text = { Text(stringResource(R.string.todo_delete_confirm_text, target.title)) },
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
}

/** 顶部一句话解析条：输入 + 「帮我填好」；失败保留原文并给「重试 / 手动填写」 */
@Composable
private fun ParseBar(
    state: TodoUiState,
    viewModel: TodoViewModel,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = Spacing.xl),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            OutlinedTextField(
                value = state.parseInput,
                onValueChange = viewModel::onParseInputChanged,
                placeholder = { Text(stringResource(R.string.todo_parse_hint)) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.weight(1f),
            )
            Spacer(Modifier.width(Spacing.xs))
            if (state.parseRunning) {
                CircularProgressIndicator(
                    modifier = Modifier.size(24.dp),
                    strokeWidth = 2.dp,
                )
            } else {
                Button(
                    onClick = viewModel::parse,
                    // 输入为空时禁用（与网站一致），避免点了只得到一句「请先输入」
                    enabled = state.parseInput.isNotBlank(),
                    shape = RoundedCornerShape(Radii.control),
                ) {
                    Text(stringResource(R.string.todo_parse_submit))
                }
            }
        }
        if (state.parseError != null || state.parseInputEmpty) {
            Text(
                text = state.parseError
                    ?: stringResource(R.string.todo_parse_empty),
                style = MaterialTheme.typography.labelLarge,
                color = MaterialTheme.colorScheme.error,
                modifier = Modifier.padding(top = Spacing.xs),
            )
            Row {
                TextButton(onClick = viewModel::parse) {
                    Text(stringResource(R.string.common_retry))
                }
                TextButton(onClick = viewModel::manualFill) {
                    Text(stringResource(R.string.todo_parse_manual))
                }
            }
        }
    }
    Spacer(Modifier.height(Spacing.sm))
}

/** 任务列表：按行渲染 + 底部「加载更多」 */
@Composable
private fun TaskList(
    state: TodoUiState,
    viewModel: TodoViewModel,
    zone: ZoneId,
    /** 深链定位的任务 id：命中的卡片高亮 */
    highlightTaskId: String? = null,
    modifier: Modifier = Modifier,
) {
    LazyColumn(
        modifier = modifier.fillMaxSize(),
        contentPadding = androidx.compose.foundation.layout.PaddingValues(
            horizontal = Spacing.xl,
            vertical = Spacing.xs,
        ),
        verticalArrangement = Arrangement.spacedBy(Spacing.xs),
    ) {
        items(state.items, key = { it.id }) { task ->
            TaskCard(
                task = task,
                zone = zone,
                now = LocalDateTime.now(zone),
                highlighted = task.id == highlightTaskId,
                onToggleDone = { viewModel.toggleDone(task) },
                onEdit = { viewModel.openEdit(task) },
                onDelete = { viewModel.requestDelete(task) },
            )
        }
        if (state.hasMore) {
            item {
                OutlinedButton(
                    onClick = viewModel::loadMore,
                    enabled = !state.isLoadingMore,
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(vertical = Spacing.sm),
                ) {
                    Text(
                        stringResource(
                            if (state.isLoadingMore) R.string.todo_loading_more else R.string.todo_load_more,
                        ),
                    )
                }
            }
        }
    }
}

/** 单条任务：标题、备注、截止 / 提醒时间、过期标记与行内操作 */
@Composable
private fun TaskCard(
    task: Task,
    zone: ZoneId,
    now: LocalDateTime,
    highlighted: Boolean = false,
    onToggleDone: () -> Unit,
    onEdit: () -> Unit,
    onDelete: () -> Unit,
) {
    var menuOpen by remember { mutableStateOf(false) }
    val overdue = isOverdue(task, now, zone)

    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(
            containerColor = if (highlighted) {
                MaterialTheme.colorScheme.surfaceContainerHighest
            } else {
                MaterialTheme.colorScheme.surfaceContainer
            },
        ),
        border = if (highlighted) {
            androidx.compose.foundation.BorderStroke(2.dp, MaterialTheme.colorScheme.primary)
        } else {
            null
        },
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(start = Spacing.sm, top = Spacing.sm, bottom = Spacing.sm, end = Spacing.xs),
        ) {
            Column(Modifier.weight(1f)) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(
                        text = task.title,
                        style = MaterialTheme.typography.titleSmall,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        textDecoration = if (task.status == TaskStatus.DONE) TextDecoration.LineThrough else null,
                        modifier = Modifier.weight(1f, fill = false),
                    )
                    if (task.repeatRule != null) {
                        Icon(
                            Icons.Outlined.Repeat,
                            contentDescription = stringResource(R.string.todo_repeat_badge),
                            tint = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier
                                .padding(start = Spacing.xs)
                                .size(16.dp),
                        )
                    }
                }
                if (task.notes.isNotBlank()) {
                    Text(
                        text = task.notes,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    modifier = Modifier.padding(top = Spacing.xs),
                ) {
                    task.dueAt?.let { due ->
                        Icon(
                            Icons.Outlined.Event,
                            contentDescription = null,
                            tint = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier.size(14.dp),
                        )
                        Text(
                            text = formatApiDateTime(due, zone).orEmpty(),
                            style = MaterialTheme.typography.labelMedium,
                            color = if (overdue) {
                                MaterialTheme.colorScheme.error
                            } else {
                                MaterialTheme.colorScheme.onSurfaceVariant
                            },
                            modifier = Modifier.padding(start = Spacing.xs / 2),
                        )
                    }
                    task.remindAt?.let { remind ->
                        Icon(
                            Icons.Outlined.Alarm,
                            contentDescription = null,
                            tint = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier
                                .padding(start = Spacing.sm)
                                .size(14.dp),
                        )
                        Text(
                            text = formatApiDateTime(remind, zone).orEmpty(),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier.padding(start = Spacing.xs / 2),
                        )
                    }
                    if (overdue) {
                        Text(
                            text = stringResource(R.string.todo_overdue_badge),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.error,
                            modifier = Modifier.padding(start = Spacing.sm),
                        )
                    }
                }
            }
            // 完成 / 重开
            IconButton(onClick = onToggleDone) {
                val done = task.status == TaskStatus.DONE
                Icon(
                    if (done) Icons.Outlined.Replay else Icons.Outlined.CheckCircle,
                    contentDescription = stringResource(
                        if (done) R.string.cd_todo_reopen else R.string.cd_todo_complete,
                    ),
                    tint = if (done) {
                        MaterialTheme.colorScheme.onSurfaceVariant
                    } else {
                        MaterialTheme.colorScheme.primary
                    },
                )
            }
            androidx.compose.foundation.layout.Box {
                IconButton(onClick = { menuOpen = true }) {
                    Icon(
                        Icons.Outlined.MoreVert,
                        contentDescription = stringResource(R.string.cd_todo_menu),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.common_edit)) },
                        onClick = { menuOpen = false; onEdit() },
                        leadingIcon = { Icon(Icons.Outlined.Edit, contentDescription = null) },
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

/** 新建 / 编辑表单（底部抽屉）：前置校验错误就地提示，后端错误原样透传 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun TodoFormSheet(
    form: TodoFormState,
    validationError: TodoFormError?,
    backendError: String?,
    saving: Boolean,
    viewModel: TodoViewModel,
    zone: ZoneId,
) {
    ModalBottomSheet(onDismissRequest = viewModel::dismissForm) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl),
        ) {
            Text(
                text = stringResource(
                    if (form.editingId == null) R.string.todo_form_create_title else R.string.todo_form_edit_title,
                ),
                style = MaterialTheme.typography.titleLarge,
            )
            Spacer(Modifier.height(Spacing.sm))

            OutlinedTextField(
                value = form.title,
                onValueChange = { value -> viewModel.updateForm { it.copy(title = value) } },
                label = { Text(stringResource(R.string.todo_field_title)) },
                isError = validationError == TodoFormError.TITLE_REQUIRED,
                supportingText = validationError?.let { { Text(todoErrorText(it)) } },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = form.notes,
                onValueChange = { value -> viewModel.updateForm { it.copy(notes = value) } },
                label = { Text(stringResource(R.string.todo_field_notes)) },
                singleLine = false,
                maxLines = 3,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
            com.poachedegg.agentmate.ui.components.DateTimeField(
                label = stringResource(R.string.todo_field_due),
                value = form.dueAt,
                onValueChange = { value -> viewModel.updateForm { it.copy(dueAt = value) } },
                modifier = Modifier.fillMaxWidth(),
            )
            com.poachedegg.agentmate.ui.components.DateTimeField(
                label = stringResource(R.string.todo_field_remind),
                value = form.remindAt,
                onValueChange = { value -> viewModel.updateForm { it.copy(remindAt = value) } },
                modifier = Modifier.fillMaxWidth(),
            )

            // 重复规则
            Text(
                text = stringResource(R.string.todo_field_repeat),
                style = MaterialTheme.typography.labelLarge,
                modifier = Modifier.padding(top = Spacing.sm),
            )
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
            ) {
                TodoRepeatFreq.entries.forEach { freq ->
                    FilterChip(
                        selected = form.freq == freq,
                        onClick = { viewModel.updateForm { it.copy(freq = freq) } },
                        label = { Text(stringResource(freq.labelRes())) },
                    )
                }
            }
            if (form.freq != TodoRepeatFreq.NONE) {
                if (form.remindAt == null) {
                    // 契约前置校验：没有提醒时间不能带重复规则
                    Text(
                        text = todoErrorText(TodoFormError.REPEAT_WITHOUT_REMIND),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.error,
                        modifier = Modifier.padding(top = Spacing.xs),
                    )
                }
                OutlinedTextField(
                    value = form.intervalText,
                    onValueChange = { value -> viewModel.updateForm { it.copy(intervalText = value) } },
                    label = { Text(stringResource(R.string.todo_repeat_interval)) },
                    isError = validationError == TodoFormError.INTERVAL_INVALID,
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
                    TodoEndMode.entries.forEach { mode ->
                        FilterChip(
                            selected = form.endMode == mode,
                            onClick = { viewModel.updateForm { it.copy(endMode = mode) } },
                            label = {
                                Text(
                                    stringResource(
                                        when (mode) {
                                            TodoEndMode.NONE -> R.string.todo_repeat_end_none
                                            TodoEndMode.UNTIL -> R.string.todo_repeat_end_until
                                            TodoEndMode.COUNT -> R.string.todo_repeat_end_count
                                        },
                                    ),
                                )
                            },
                        )
                    }
                }
                when (form.endMode) {
                    TodoEndMode.UNTIL -> com.poachedegg.agentmate.ui.components.DateTimeField(
                        label = stringResource(R.string.todo_repeat_until),
                        value = form.until,
                        onValueChange = { value -> viewModel.updateForm { it.copy(until = value) } },
                        modifier = Modifier.fillMaxWidth(),
                    )
                    TodoEndMode.COUNT -> OutlinedTextField(
                        value = form.countText,
                        onValueChange = { value -> viewModel.updateForm { it.copy(countText = value) } },
                        label = { Text(stringResource(R.string.todo_repeat_count)) },
                        isError = validationError == TodoFormError.COUNT_INVALID,
                        singleLine = true,
                        shape = RoundedCornerShape(Radii.control),
                        modifier = Modifier.fillMaxWidth(),
                    )
                    TodoEndMode.NONE -> {
                        if (validationError == TodoFormError.UNTIL_REQUIRED) {
                            Text(
                                text = todoErrorText(TodoFormError.UNTIL_REQUIRED),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.error,
                            )
                        }
                    }
                }
            }

            backendError?.let {
                Text(
                    text = it,
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(vertical = Spacing.xs),
                )
            }
            Button(
                onClick = viewModel::saveForm,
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

/** 前置校验错误 → 界面文案 */
@Composable
internal fun todoErrorText(error: TodoFormError): String = stringResource(
    when (error) {
        TodoFormError.TITLE_REQUIRED -> R.string.todo_error_title_required
        TodoFormError.REMIND_AFTER_DUE -> R.string.todo_error_remind_after_due
        TodoFormError.REPEAT_WITHOUT_REMIND -> R.string.todo_error_repeat_without_remind
        TodoFormError.INTERVAL_INVALID -> R.string.todo_error_interval_invalid
        TodoFormError.COUNT_INVALID -> R.string.todo_error_count_invalid
        TodoFormError.UNTIL_REQUIRED -> R.string.todo_error_until_required
    },
)

/** 重复频率的文案资源 */
@Composable
private fun TodoRepeatFreq.labelRes() = when (this) {
    TodoRepeatFreq.NONE -> R.string.todo_repeat_none
    TodoRepeatFreq.DAILY -> R.string.todo_repeat_daily
    TodoRepeatFreq.WEEKLY -> R.string.todo_repeat_weekly
    TodoRepeatFreq.MONTHLY -> R.string.todo_repeat_monthly
    TodoRepeatFreq.YEARLY -> R.string.todo_repeat_yearly
}
