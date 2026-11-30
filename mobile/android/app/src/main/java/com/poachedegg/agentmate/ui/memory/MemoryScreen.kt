package com.poachedegg.agentmate.ui.memory

import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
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
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.PushPin
import androidx.compose.material.icons.outlined.Search
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.FilterChip
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Memory
import com.poachedegg.agentmate.model.MemorySource
import com.poachedegg.agentmate.model.MemoryStatus
import com.poachedegg.agentmate.model.MemoryType
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.parseApiDateTime
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.io.File
import java.time.ZoneId
import java.time.format.DateTimeFormatter

/**
 * 记忆页（N15）：列表（类型/状态筛选、搜索、分页）、单条编辑/置顶/禁用/删除/
 * 来源查看、总开关、全部清空与导出（系统分享面板）。
 */
@Composable
fun MemoryScreen(
    onBack: () -> Unit,
    onOpenConversation: (String) -> Unit,
    /** 抽屉「全部功能」进入为 true（汉堡按钮）；设置进入保持返回箭头 */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    viewModel: MemoryViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current
    val snackbar = remember { SnackbarHostState() }
    val exportDir = remember { File(context.cacheDir, "exports") }
    val masterSwitchLabel = stringResource(R.string.memory_master_switch)

    var menuOpen by remember { mutableStateOf(false) }
    var showClearConfirm by remember { mutableStateOf(false) }
    var deleteTarget by remember { mutableStateOf<Memory?>(null) }
    var editTarget by remember { mutableStateOf<Memory?>(null) }
    var showProfileEditor by remember { mutableStateOf(false) }

    // 一次性事件：清空/更新成功提示与导出文件的系统分享
    LaunchedEffect(Unit) {
        viewModel.events.collect { event ->
            when (event) {
                is MemoryUiEvent.Cleared -> snackbar.showSnackbar(
                    context.getString(R.string.memory_cleared_toast, event.deleted),
                )
                MemoryUiEvent.MemoryUpdated -> {
                    // 编辑保存成功：先关对话框再弹提示。showSnackbar 会挂起本协程直到
                    // 提示消失，状态写在它后面会让对话框卡在提示期间关不掉；失败时
                    // 不发该事件，对话框保持打开并在对话框内显示 editError。
                    // 这段是 Compose 界面状态逻辑，工程的 JVM 单测没有 Robolectric/
                    // instrumentation 依赖测不到界面，事件流（成功必发 MemoryUpdated）
                    // 由 MemoryViewModelTest 钉住，关闭动效由设备验证
                    editTarget = null
                    snackbar.showSnackbar(context.getString(R.string.memory_updated_toast))
                }
                MemoryUiEvent.ProfileUpdated -> snackbar.showSnackbar(
                    context.getString(R.string.memory_profile_updated_toast),
                )
                is MemoryUiEvent.Exported -> com.poachedegg.agentmate.ui.common.shareExportFile(
                    context,
                    event.file,
                    mimeType = "application/json",
                    chooserTitle = context.getString(R.string.memory_export_share_title),
                )
            }
        }
    }

    // 行内错误提示（后端中文说明）；文案解析须在组合期完成
    val actionErrorText = state.actionError
    LaunchedEffect(actionErrorText) {
        actionErrorText?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }

    // 滑到底部附近预取下一页（ViewModel 内部有防抖与 hasMore 守卫）
    val listState = rememberLazyListState()
    LaunchedEffect(listState) {
        snapshotFlow { listState.layoutInfo.visibleItemsInfo.lastOrNull()?.index ?: -1 }
            .collect { index -> if (index >= 0) viewModel.loadNextPage() }
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbar) },
        topBar = {
            AppTopBar(
                title = stringResource(R.string.memory_title),
                onBack = onBack,
                menu = if (topLevel) onOpenDrawer else null,
                actions = {
                    Switch(
                        checked = state.masterEnabled,
                        onCheckedChange = { viewModel.toggleMasterSwitch() },
                        modifier = Modifier.semantics { contentDescription = masterSwitchLabel },
                    )
                    IconButton(onClick = { menuOpen = true }) {
                        Icon(
                            Icons.Outlined.MoreVert,
                            contentDescription = stringResource(R.string.memory_menu),
                        )
                    }
                    DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                        DropdownMenuItem(
                            text = { Text(stringResource(R.string.memory_export)) },
                            onClick = {
                                menuOpen = false
                                viewModel.export(exportDir)
                            },
                        )
                        DropdownMenuItem(
                            text = {
                                Text(
                                    stringResource(R.string.memory_clear_all),
                                    color = MaterialTheme.colorScheme.error,
                                )
                            },
                            onClick = {
                                menuOpen = false
                                showClearConfirm = true
                            },
                        )
                    }
                },
            )
        },
    ) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding),
        ) {
            if (!state.masterEnabled) {
                // 总开关关闭：列表区顶部常驻说明（与网站端一致）
                Text(
                    text = stringResource(R.string.memory_disabled_banner),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = Spacing.xl, vertical = Spacing.sm),
                )
            }

            // 用户画像卡片（T1 用户画像）：Markdown 渲染，支持修正与重新生成
            UserProfileCard(
                profile = state.profile,
                loading = state.profileLoading,
                saving = state.profileSaving,
                regenerating = state.regenerating,
                onEdit = { showProfileEditor = true },
                onRegenerate = { viewModel.regenerateProfile() },
            )

            // 记忆池切换（T1 记忆池）：全局池 + 本人 isolated 的自建智能体
            if (state.pools.size > 1) {
                MemoryPoolBar(
                    pools = state.pools,
                    activeAgentId = state.activePoolAgentId,
                    onPick = viewModel::setPool,
                )
            }

            MemoryFilterBar(
                typeFilter = state.typeFilter,
                statusFilter = state.statusFilter,
                searchInput = state.searchInput,
                onTypeChange = viewModel::setTypeFilter,
                onStatusChange = viewModel::setStatusFilter,
                onSearchInput = viewModel::onSearchInputChanged,
            )

            when {
                state.isLoading -> LoadingView(Modifier.weight(1f))
                state.error != null && state.items.isEmpty() -> ErrorView(
                    message = state.error.orEmpty(),
                    modifier = Modifier.weight(1f),
                    onRetry = viewModel::refresh,
                )
                state.items.isEmpty() -> EmptyView(
                    text = stringResource(
                        if (state.typeFilter != null || state.statusFilter != null ||
                            state.searchQuery.isNotBlank()
                        ) {
                            R.string.memory_empty_filtered
                        } else {
                            R.string.memory_empty
                        },
                    ),
                    hint = stringResource(R.string.memory_empty_hint),
                    modifier = Modifier.weight(1f),
                )
                else -> LazyColumn(
                    state = listState,
                    modifier = Modifier.weight(1f),
                    contentPadding = PaddingValues(Spacing.xl),
                    verticalArrangement = Arrangement.spacedBy(Spacing.sm),
                ) {
                    items(state.items, key = { it.id }) { memory ->
                        MemoryCard(
                            memory = memory,
                            expanded = state.expandedMemoryId == memory.id,
                            sourceState = state.sourceStates[memory.id],
                            busy = state.busyMemoryId == memory.id,
                            onToggleExpand = { viewModel.expandMemory(memory) },
                            onEdit = { editTarget = memory },
                            onTogglePin = { viewModel.togglePin(memory) },
                            onToggleDisabled = { viewModel.toggleDisabled(memory) },
                            onDelete = { deleteTarget = memory },
                            onOpenConversation = onOpenConversation,
                        )
                    }
                    if (state.isLoadingMore) {
                        item(key = "load-more") {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.Center,
                            ) {
                                CircularProgressIndicator(modifier = Modifier.size(20.dp), strokeWidth = 2.dp)
                            }
                        }
                    }
                }
            }
        }
    }

    if (showClearConfirm) {
        AlertDialog(
            onDismissRequest = { showClearConfirm = false },
            title = { Text(stringResource(R.string.memory_clear_confirm_title)) },
            text = { Text(stringResource(R.string.memory_clear_confirm_text)) },
            confirmButton = {
                TextButton(
                    onClick = {
                        viewModel.clearAll()
                        showClearConfirm = false
                    },
                ) {
                    Text(
                        stringResource(R.string.memory_clear_all),
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            },
            dismissButton = {
                TextButton(onClick = { showClearConfirm = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    deleteTarget?.let { target ->
        AlertDialog(
            onDismissRequest = { deleteTarget = null },
            title = { Text(stringResource(R.string.memory_delete_confirm_title)) },
            text = { Text(stringResource(R.string.memory_delete_confirm_text)) },
            confirmButton = {
                TextButton(
                    onClick = {
                        viewModel.deleteMemory(target.id)
                        deleteTarget = null
                    },
                ) {
                    Text(stringResource(R.string.common_delete), color = MaterialTheme.colorScheme.error)
                }
            },
            dismissButton = {
                TextButton(onClick = { deleteTarget = null }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    editTarget?.let { target ->
        EditMemoryDialog(
            target = target,
            submitting = state.editingMemoryId == target.id,
            errorText = state.editError,
            onDismiss = {
                editTarget = null
                viewModel.clearEditError()
            },
            onConfirm = { content, type ->
                viewModel.submitEdit(target.id, content, type)
            },
        )
    }

    // 用户画像编辑（T1）：Markdown 纯文本，保存走 PUT
    if (showProfileEditor) {
        EditProfileDialog(
            initialContent = state.profile?.content.orEmpty(),
            saving = state.profileSaving,
            onDismiss = { showProfileEditor = false },
            onConfirm = { content ->
                viewModel.saveProfile(content)
                showProfileEditor = false
            },
        )
    }

    // 重新生成被拒（409/11606：画像已被手动修改）：先确认再带 force=true
    if (state.profileForceConfirm) {
        AlertDialog(
            onDismissRequest = viewModel::dismissProfileForceConfirm,
            title = { Text(stringResource(R.string.memory_profile_force_confirm_title)) },
            text = { Text(stringResource(R.string.memory_profile_force_confirm_text)) },
            confirmButton = {
                TextButton(onClick = { viewModel.regenerateProfile(force = true) }) {
                    Text(stringResource(R.string.memory_profile_force_confirm_confirm))
                }
            },
            dismissButton = {
                TextButton(onClick = viewModel::dismissProfileForceConfirm) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/**
 * 用户画像卡片（T1 用户画像）：Markdown 渲染；空态给「重新生成」引导。
 * 「编辑」打开修正对话框，「重新生成」直接触发（被 409/11606 拒时 ViewModel
 * 置确认标记、由页面弹确认框）。
 */
@Composable
private fun UserProfileCard(
    profile: com.poachedegg.agentmate.model.UserProfile?,
    loading: Boolean,
    saving: Boolean,
    regenerating: Boolean,
    onEdit: () -> Unit,
    onRegenerate: () -> Unit,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = Spacing.xl, vertical = Spacing.sm),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            Text(
                text = stringResource(R.string.memory_profile_title),
                style = MaterialTheme.typography.titleSmall,
            )
            Spacer(Modifier.height(Spacing.xs))
            when {
                loading -> Row(verticalAlignment = Alignment.CenterVertically) {
                    CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                    Spacer(Modifier.width(Spacing.sm))
                    Text(
                        text = stringResource(R.string.common_loading),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                profile == null || profile.content.isBlank() -> Text(
                    text = stringResource(R.string.memory_profile_empty),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                else -> com.poachedegg.agentmate.ui.components.MarkdownText(profile.content)
            }
            Spacer(Modifier.height(Spacing.xs))
            Row {
                // 只在已有画像时可修正；尚未生成时只给「重新生成」
                if (profile != null && profile.content.isNotBlank()) {
                    TextButton(onClick = onEdit, enabled = !saving) {
                        Text(stringResource(R.string.common_edit))
                    }
                }
                TextButton(onClick = onRegenerate, enabled = !regenerating && !saving) {
                    Text(stringResource(R.string.memory_profile_regenerate))
                }
            }
        }
    }
}

/** 记忆池切换行（T1 记忆池）：全局池 + isolated 自建智能体；切换带 agent_id 重新拉列表 */
@Composable
private fun MemoryPoolBar(
    pools: List<MemoryPool>,
    activeAgentId: String?,
    onPick: (MemoryPool) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .horizontalScroll(rememberScrollState())
            .padding(horizontal = Spacing.xl),
        horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            text = stringResource(R.string.memory_pool_label),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        pools.forEach { pool ->
            FilterChip(
                selected = pool.queryAgentId == activeAgentId,
                onClick = { onPick(pool) },
                label = {
                    Text(
                        pool.agentName ?: stringResource(R.string.memory_pool_global),
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                },
            )
        }
    }
}

/** 画像修正对话框：Markdown 纯文本（≤ 4000 字由服务端校验，说明原样透出） */
@Composable
private fun EditProfileDialog(
    initialContent: String,
    saving: Boolean,
    onDismiss: () -> Unit,
    onConfirm: (String) -> Unit,
) {
    var content by remember { mutableStateOf(initialContent) }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.memory_profile_edit_title)) },
        text = {
            OutlinedTextField(
                value = content,
                onValueChange = { content = it },
                placeholder = { Text(stringResource(R.string.memory_profile_content_hint)) },
                singleLine = false,
                maxLines = 10,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
        },
        confirmButton = {
            TextButton(enabled = !saving, onClick = { onConfirm(content) }) {
                Text(stringResource(R.string.common_save))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

/** 类型/状态筛选行加搜索框（q 300ms 防抖由 ViewModel 负责） */
@Composable
private fun MemoryFilterBar(
    typeFilter: MemoryType?,
    statusFilter: MemoryStatus?,
    searchInput: String,
    onTypeChange: (MemoryType?) -> Unit,
    onStatusChange: (MemoryStatus?) -> Unit,
    onSearchInput: (String) -> Unit,
) {
    Column(Modifier.fillMaxWidth()) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl),
            horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
        ) {
            FilterChip(
                selected = typeFilter == null,
                onClick = { onTypeChange(null) },
                label = { Text(stringResource(R.string.memory_type_all)) },
            )
            MemoryType.entries.forEach { type ->
                FilterChip(
                    selected = typeFilter == type,
                    onClick = { onTypeChange(type) },
                    label = { Text(typeLabel(type)) },
                )
            }
        }
        Spacer(Modifier.height(Spacing.xs))
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl),
            horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
        ) {
            FilterChip(
                selected = statusFilter == null,
                onClick = { onStatusChange(null) },
                label = { Text(stringResource(R.string.memory_status_all)) },
            )
            listOf(MemoryStatus.ACTIVE, MemoryStatus.DISABLED, MemoryStatus.ARCHIVED).forEach { status ->
                FilterChip(
                    selected = statusFilter == status,
                    onClick = { onStatusChange(status) },
                    label = { Text(statusLabel(status)) },
                )
            }
        }
        OutlinedTextField(
            value = searchInput,
            onValueChange = onSearchInput,
            placeholder = { Text(stringResource(R.string.memory_search_hint)) },
            leadingIcon = {
                Icon(Icons.Outlined.Search, contentDescription = null)
            },
            trailingIcon = {
                if (searchInput.isNotEmpty()) {
                    IconButton(onClick = { onSearchInput("") }) {
                        Icon(
                            Icons.Outlined.Close,
                            contentDescription = stringResource(R.string.memory_search_clear),
                        )
                    }
                }
            },
            singleLine = true,
            shape = RoundedCornerShape(Radii.control),
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = Spacing.xl, vertical = Spacing.sm),
        )
    }
}

/** 单条记忆卡片：正文 + 标记 + 更新时间；点开展开详情与来源；行内菜单做单条操作 */
@Composable
private fun MemoryCard(
    memory: Memory,
    expanded: Boolean,
    sourceState: MemorySourceUi?,
    busy: Boolean,
    onToggleExpand: () -> Unit,
    onEdit: () -> Unit,
    onTogglePin: () -> Unit,
    onToggleDisabled: () -> Unit,
    onDelete: () -> Unit,
    onOpenConversation: (String) -> Unit,
) {
    var menuOpen by remember { mutableStateOf(false) }
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onToggleExpand),
    ) {
        Row(modifier = Modifier.padding(start = Spacing.md, top = Spacing.md, bottom = Spacing.md)) {
            Column(Modifier.weight(1f)) {
                Text(
                    text = memory.content,
                    style = MaterialTheme.typography.bodyMedium,
                    color = if (memory.status == MemoryStatus.DISABLED) {
                        MaterialTheme.colorScheme.onSurfaceVariant
                    } else {
                        MaterialTheme.colorScheme.onSurface
                    },
                )
                Spacer(Modifier.height(Spacing.xs))
                Row(verticalAlignment = Alignment.CenterVertically) {
                    MemoryBadge(text = typeLabel(memory.type))
                    if (memory.pinned) {
                        Spacer(Modifier.width(Spacing.xs))
                        Icon(
                            Icons.Outlined.PushPin,
                            contentDescription = stringResource(R.string.memory_pinned_badge),
                            tint = MaterialTheme.colorScheme.primary,
                            modifier = Modifier.size(14.dp),
                        )
                    }
                    if (memory.sensitive) {
                        Spacer(Modifier.width(Spacing.xs))
                        MemoryBadge(
                            text = stringResource(R.string.memory_sensitive_badge),
                            color = MaterialTheme.colorScheme.error,
                        )
                    }
                    if (memory.status != MemoryStatus.ACTIVE) {
                        Spacer(Modifier.width(Spacing.xs))
                        MemoryBadge(
                            text = statusLabel(memory.status),
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
                Spacer(Modifier.height(Spacing.xs))
                Text(
                    text = stringResource(R.string.memory_updated_at, formatMemoryTime(memory.updatedAt)),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (expanded) {
                    HorizontalDivider(modifier = Modifier.padding(vertical = Spacing.sm))
                    MemoryDetail(memory, sourceState, onOpenConversation)
                }
            }
            Column(horizontalAlignment = Alignment.CenterHorizontally) {
                IconButton(onClick = { menuOpen = true }) {
                    Icon(
                        Icons.Outlined.MoreVert,
                        contentDescription = stringResource(R.string.memory_actions),
                    )
                }
                if (busy) {
                    CircularProgressIndicator(modifier = Modifier.size(20.dp), strokeWidth = 2.dp)
                }
                DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.common_edit)) },
                        onClick = {
                            menuOpen = false
                            onEdit()
                        },
                    )
                    DropdownMenuItem(
                        text = {
                            Text(
                                stringResource(
                                    if (memory.pinned) R.string.memory_unpin else R.string.memory_pin,
                                ),
                            )
                        },
                        onClick = {
                            menuOpen = false
                            onTogglePin()
                        },
                    )
                    DropdownMenuItem(
                        text = {
                            Text(
                                stringResource(
                                    if (memory.status == MemoryStatus.ACTIVE) {
                                        R.string.memory_disable
                                    } else {
                                        R.string.memory_enable
                                    },
                                ),
                            )
                        },
                        onClick = {
                            menuOpen = false
                            onToggleDisabled()
                        },
                    )
                    DropdownMenuItem(
                        text = {
                            Text(stringResource(R.string.common_delete), color = MaterialTheme.colorScheme.error)
                        },
                        onClick = {
                            menuOpen = false
                            onDelete()
                        },
                    )
                }
            }
        }
    }
}

/** 展开区：完整信息与来源（来源会话可跳转） */
@Composable
private fun MemoryDetail(
    memory: Memory,
    sourceState: MemorySourceUi?,
    onOpenConversation: (String) -> Unit,
) {
    Column(Modifier.fillMaxWidth()) {
        DetailRow(stringResource(R.string.memory_field_type), typeLabel(memory.type))
        DetailRow(stringResource(R.string.memory_field_status), statusLabel(memory.status))
        DetailRow(stringResource(R.string.memory_field_created), formatMemoryTime(memory.createdAt))
        if (memory.lastUsedAt != null) {
            DetailRow(stringResource(R.string.memory_field_last_used), formatMemoryTime(memory.lastUsedAt))
        }
        Spacer(Modifier.height(Spacing.xs))
        Text(
            text = stringResource(R.string.memory_source_title),
            style = MaterialTheme.typography.titleSmall,
        )
        Spacer(Modifier.height(Spacing.xxs))
        when (sourceState) {
            null, MemorySourceUi.Loading -> Row(verticalAlignment = Alignment.CenterVertically) {
                CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                Spacer(Modifier.width(Spacing.sm))
                Text(
                    text = stringResource(R.string.common_loading),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            MemorySourceUi.Manual -> Text(
                text = stringResource(R.string.memory_source_manual),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            is MemorySourceUi.Loaded -> SourceLoaded(
                source = sourceState.source,
                onOpenConversation = onOpenConversation,
            )
            is MemorySourceUi.Failed -> Text(
                text = sourceState.message,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.error,
            )
        }
    }
}

@Composable
private fun SourceLoaded(source: MemorySource, onOpenConversation: (String) -> Unit) {
    Column(Modifier.fillMaxWidth()) {
        if (source.conversationDeleted || source.conversationTitle.isBlank()) {
            Text(
                text = stringResource(R.string.memory_source_deleted),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        } else {
            Text(
                text = stringResource(R.string.memory_source_from, source.conversationTitle),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        if (source.snippet.isNotBlank()) {
            Spacer(Modifier.height(Spacing.xxs))
            Surface(
                shape = RoundedCornerShape(Radii.control),
                color = MaterialTheme.colorScheme.surface,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(
                    text = source.snippet,
                    style = MaterialTheme.typography.bodySmall,
                    modifier = Modifier.padding(Spacing.sm),
                )
            }
        }
        if (!source.conversationDeleted && source.conversationId.isNotBlank()) {
            TextButton(onClick = { onOpenConversation(source.conversationId) }) {
                Text(stringResource(R.string.memory_source_open_conversation))
            }
        }
    }
}

@Composable
private fun DetailRow(label: String, value: String) {
    Row(modifier = Modifier.padding(vertical = Spacing.xxs)) {
        Text(
            text = label,
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Spacer(Modifier.width(Spacing.sm))
        Text(text = value, style = MaterialTheme.typography.bodySmall)
    }
}

@Composable
private fun MemoryBadge(text: String, color: androidx.compose.ui.graphics.Color = MaterialTheme.colorScheme.primary) {
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = color.copy(alpha = 0.12f),
        contentColor = color,
    ) {
        Text(
            text = text,
            style = MaterialTheme.typography.labelSmall,
            modifier = Modifier.padding(horizontal = Spacing.xs, vertical = 2.dp),
        )
    }
}

/** 编辑对话框：正文 + 类型（后端校验说明原样展示） */
@Composable
private fun EditMemoryDialog(
    target: Memory,
    submitting: Boolean,
    errorText: String?,
    onDismiss: () -> Unit,
    onConfirm: (String, MemoryType) -> Unit,
) {
    var content by remember(target.id) { mutableStateOf(target.content) }
    var type by remember(target.id) { mutableStateOf(target.type) }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.memory_edit_title)) },
        text = {
            Column {
                OutlinedTextField(
                    value = content,
                    onValueChange = { content = it },
                    placeholder = { Text(stringResource(R.string.memory_content_hint)) },
                    singleLine = false,
                    maxLines = 4,
                    shape = RoundedCornerShape(Radii.control),
                    modifier = Modifier.fillMaxWidth(),
                )
                Spacer(Modifier.height(Spacing.sm))
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .horizontalScroll(rememberScrollState()),
                    horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
                ) {
                    MemoryType.entries.forEach { candidate ->
                        FilterChip(
                            selected = type == candidate,
                            onClick = { type = candidate },
                            label = { Text(typeLabel(candidate)) },
                        )
                    }
                }
                if (errorText != null) {
                    Spacer(Modifier.height(Spacing.sm))
                    com.poachedegg.agentmate.ui.components.InlineErrorView(message = errorText)
                }
            }
        },
        confirmButton = {
            TextButton(
                enabled = !submitting,
                onClick = { onConfirm(content.trim(), type) },
            ) {
                Text(stringResource(R.string.common_save))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

@Composable
internal fun typeLabel(type: MemoryType): String = stringResource(
    when (type) {
        MemoryType.PROFILE -> R.string.memory_type_profile
        MemoryType.PREFERENCE -> R.string.memory_type_preference
        MemoryType.ONGOING -> R.string.memory_type_ongoing
        MemoryType.EVENT -> R.string.memory_type_event
    },
)

@Composable
internal fun statusLabel(status: MemoryStatus): String = stringResource(
    when (status) {
        MemoryStatus.ACTIVE -> R.string.memory_status_active
        MemoryStatus.DISABLED -> R.string.memory_status_disabled
        MemoryStatus.ARCHIVED -> R.string.memory_status_archived
    },
)

/** 更新时间展示格式：到分钟（解析必须带时区偏移换算，公共实现见 ui/components/ApiTime） */
private val MemoryTimeFormat: DateTimeFormatter = DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm")

internal fun formatMemoryTime(value: String, zone: ZoneId = ZoneId.systemDefault()): String {
    val parsed = parseApiDateTime(value, zone)
    return parsed?.format(MemoryTimeFormat) ?: value.replace("T", " ")
}
