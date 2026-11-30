package com.poachedegg.agentmate.ui.home

import androidx.compose.animation.ExperimentalSharedTransitionApi
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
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
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.Archive
import androidx.compose.material.icons.outlined.CreateNewFolder
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.DriveFileMove
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.FolderOff
import androidx.compose.material.icons.outlined.Mic
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.PushPin
import androidx.compose.material.icons.outlined.Search
import androidx.compose.material.icons.outlined.Forum
import androidx.compose.material.icons.outlined.Unarchive
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SnackbarHostState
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
import androidx.compose.ui.draw.clip
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.Folder
import com.poachedegg.agentmate.ui.components.AgentAvatar
import com.poachedegg.agentmate.ui.components.AgentPickerSheet
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.DrawerMenuButton
import com.poachedegg.agentmate.ui.components.agentAvatarVisible
import com.poachedegg.agentmate.ui.navigation.LocalNavAnimatedVisibilityScope
import com.poachedegg.agentmate.ui.navigation.LocalSharedTransitionScope
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.DayOfWeek
import java.time.Duration
import java.time.LocalDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter

/** 一级页头的内容高度（不含状态栏），跨顶级页统一 */
internal val SessionsHeaderContentHeight = 64.dp

// 相对时间的展示格式（中文文案按跨切片统一规格，纯函数内固定便于单测固化）
private val SessionClockFormat = DateTimeFormatter.ofPattern("HH:mm")
private val MonthDayFormat = DateTimeFormatter.ofPattern("M月d日")
private val DateWithYearFormat = DateTimeFormatter.ofPattern("yyyy年M月d日")

private val WeekdayNames = mapOf(
    DayOfWeek.MONDAY to "星期一",
    DayOfWeek.TUESDAY to "星期二",
    DayOfWeek.WEDNESDAY to "星期三",
    DayOfWeek.THURSDAY to "星期四",
    DayOfWeek.FRIDAY to "星期五",
    DayOfWeek.SATURDAY to "星期六",
    DayOfWeek.SUNDAY to "星期日",
)

/**
 * 全部会话页（2026-11-28 导航重构：原首页会话列表整体迁入）：
 * 搜索 + 筛选/文件夹 chips + 分页列表 + 多选批量删除 + 新建/管理操作 + 主对话入口。
 * 抽屉「置顶 / 最近」的「…」菜单动作（多选整理、已归档、全部会话）都落到本页。
 */
@Composable
fun AllConversationsScreen(
    snackbar: SnackbarHostState,
    onOpenSession: (String) -> Unit,
    onNavigate: (String) -> Unit,
    /** 抽屉「多选整理」进入：进页面直接开启多选 */
    initialSelectionMode: Boolean = false,
    /** 抽屉「已归档」进入：预选归档筛选 */
    initialArchived: Boolean = false,
    /** 顶级入口（抽屉进入）：左上角汉堡按钮 */
    topLevel: Boolean = true,
    onOpenDrawer: () -> Unit = {},
    viewModel: HomeViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    // 回顶信号：单调递增计数，新建会话或刷新换掉列表首条时 +1
    val scrollToTop by viewModel.scrollToTop.collectAsStateWithLifecycle()
    // 主对话入口打开中：卡片转圈并防连点
    val mainOpening by viewModel.mainOpening.collectAsStateWithLifecycle()

    // 抽屉「…」菜单动作进入时的初始状态（只在本页首次组合时生效）
    LaunchedEffect(Unit) {
        if (initialArchived && state.filter != SessionFilter.ARCHIVED) {
            viewModel.setFilter(SessionFilter.ARCHIVED)
        }
        if (initialSelectionMode) viewModel.beginSelectionMode()
    }

    // 一次性事件：新会话创建后跳转
    LaunchedEffect(Unit) {
        viewModel.events.collect { event ->
            if (event is HomeUiEvent.OpenConversation) onOpenSession(event.conversationId)
        }
    }
    LaunchedEffect(state.actionError) {
        state.actionError?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }

    // 对话框状态
    var showCreateSheet by remember { mutableStateOf(false) }
    var renameTarget by remember { mutableStateOf<Conversation?>(null) }
    var deleteTarget by remember { mutableStateOf<Conversation?>(null) }
    var moveTarget by remember { mutableStateOf<Conversation?>(null) }
    var showFolderDialog by remember { mutableStateOf(false) } // 新建文件夹
    var renameFolderTarget by remember { mutableStateOf<Folder?>(null) }
    var deleteFolderTarget by remember { mutableStateOf<Folder?>(null) }
    var confirmBatchDelete by remember { mutableStateOf(false) }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .statusBarsPadding(),
    ) {
        // 顶栏：状态栏内边距 + 64dp 内容高度，标题左对齐，保留新建入口
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .height(SessionsHeaderContentHeight)
                .padding(horizontal = Spacing.xl),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            if (topLevel) {
                // 常驻侧栏（展开宽度）下抽屉已在左侧，汉堡自动隐藏
                DrawerMenuButton(onOpenDrawer, modifier = Modifier.padding(end = Spacing.xs))
            }
            Text(
                text = stringResource(R.string.sessions_title),
                style = MaterialTheme.typography.headlineSmall,
                modifier = Modifier.weight(1f),
            )
            if (!state.selectionMode) {
                // 速记入口（规划书 V1）：推导航栈到速记列表
                IconButton(onClick = { onNavigate(com.poachedegg.agentmate.ui.navigation.Routes.VOICE_NOTES) }) {
                    Icon(Icons.Outlined.Mic, contentDescription = stringResource(R.string.voicenote_entry))
                }
                IconButton(onClick = { viewModel.ensureAgents(); showCreateSheet = true }) {
                    Icon(Icons.Outlined.Add, contentDescription = stringResource(R.string.shell_new_chat))
                }
            }
        }

        // 搜索框（服务端按标题模糊匹配，输入防抖）
        OutlinedTextField(
            value = state.searchQuery,
            onValueChange = viewModel::setSearchQuery,
            placeholder = { Text(stringResource(R.string.session_search_hint)) },
            leadingIcon = { Icon(Icons.Outlined.Search, contentDescription = null) },
            singleLine = true,
            shape = RoundedCornerShape(Radii.control),
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = Spacing.xl),
        )

        Spacer(Modifier.height(Spacing.sm))

        // 筛选 chips：全部/置顶/归档 + 文件夹 + 新建文件夹
        FilterChipsRow(
            state = state,
            viewModel = viewModel,
            onCreateFolder = { showFolderDialog = true },
            onRenameFolder = { renameFolderTarget = it },
            onDeleteFolder = { deleteFolderTarget = it },
        )

        Spacer(Modifier.height(Spacing.sm))

        // 主对话入口（T1）：固定在会话列表最上方，点击取或建主对话后进入；
        // 主对话已从普通列表排除，这张卡片是它在「全部会话」里的入口
        MainConversationEntry(
            opening = mainOpening,
            selected = isMainEntrySelected(state.mainConversationId, state.activeConversationId),
            onClick = viewModel::openMainConversation,
        )

        Spacer(Modifier.height(Spacing.xs))

        // 分区小标题：上面是常驻的主对话入口，下面是普通会话历史，一眼可分
        Text(
            text = stringResource(R.string.session_list_section_recent),
            style = MaterialTheme.typography.labelLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = Spacing.xl, vertical = Spacing.xs),
        )

        // 多选操作条
        if (state.selectionMode) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = Spacing.xl),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = stringResource(R.string.session_selected_count, state.selectedIds.size),
                    style = MaterialTheme.typography.labelLarge,
                    modifier = Modifier.weight(1f),
                )
                TextButton(onClick = viewModel::selectAll) {
                    Text(stringResource(R.string.session_select_all))
                }
                TextButton(onClick = viewModel::exitSelectionMode) {
                    Text(stringResource(R.string.common_cancel))
                }
                TextButton(onClick = { confirmBatchDelete = true }) {
                    Text(
                        stringResource(R.string.session_batch_delete),
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            }
        }

        when {
            state.isLoading -> LoadingView(Modifier.weight(1f))
            state.error != null -> ErrorView(
                message = state.error.orEmpty(),
                modifier = Modifier.weight(1f),
                onRetry = viewModel::refresh,
            )
            state.conversations.isEmpty() -> EmptyView(
                text = when {
                    state.filter == SessionFilter.ARCHIVED -> stringResource(R.string.session_archived_empty)
                    // 只剩主对话（它不进普通列表）：空态文案换成「还没有其它对话」
                    state.onlyMainConversation -> stringResource(R.string.session_list_only_main_empty)
                    else -> stringResource(R.string.session_list_empty)
                },
                modifier = Modifier.weight(1f),
            )
            else -> {
                val listState = androidx.compose.foundation.lazy.rememberLazyListState()

                // 列表首条变化（新建会话/刷新换头）时回顶：带稳定 key 的 LazyColumn 会把
                // 首个可见项钉在原位，前置的新项留在视口上方看不见；回到本页重组后也会
                // 借信号对齐到最新首条
                LaunchedEffect(listState, scrollToTop) {
                    listState.scrollToItem(0)
                }

                // 滚到底部附近自动翻页
                LaunchedEffect(listState) {
                    snapshotFlow { listState.layoutInfo.visibleItemsInfo.lastOrNull()?.index }
                        .collect { lastVisible ->
                            val total = listState.layoutInfo.totalItemsCount
                            if (lastVisible != null && total > 0 && lastVisible >= total - 3) {
                                viewModel.loadMore()
                            }
                        }
                }

                LazyColumn(
                    state = listState,
                    modifier = Modifier.fillMaxSize(),
                    contentPadding = androidx.compose.foundation.layout.PaddingValues(
                        horizontal = Spacing.xl,
                        vertical = Spacing.xs,
                    ),
                    verticalArrangement = Arrangement.spacedBy(Spacing.xs),
                ) {
                    // 离线提示条（离线缓存）：显示的是缓存的最近会话，随重连刷新消失；
                    // 有网但连不上服务器时文案区分并带「重试」动作
                    if (state.isOffline) {
                        item(key = "offline-banner") {
                            com.poachedegg.agentmate.ui.components.OfflineBanner(
                                text = stringResource(
                                    if (state.offlineServerUnreachable) {
                                        R.string.offline_banner_server
                                    } else {
                                        R.string.offline_banner_content
                                    },
                                ),
                                onRetry = viewModel::refresh,
                            )
                        }
                    }
                    items(state.conversations, key = { it.id }) { session ->
                        SessionCard(
                            session = session,
                            selectionMode = state.selectionMode,
                            selected = session.id in state.selectedIds,
                            onClick = {
                                if (state.selectionMode) {
                                    viewModel.toggleSelected(session.id)
                                } else {
                                    // 记录当前会话：主对话入口卡片据此退出选中态
                                    viewModel.setActiveConversation(session.id)
                                    onOpenSession(session.id)
                                }
                            },
                            onLongClick = {
                                if (!state.selectionMode) {
                                    viewModel.enterSelectionMode(session.id)
                                }
                            },
                            onRename = { renameTarget = session },
                            onTogglePinned = { viewModel.togglePinned(session.id) },
                            onToggleArchived = { viewModel.toggleArchived(session.id) },
                            onMove = { moveTarget = session },
                            onDelete = { deleteTarget = session },
                        )
                    }
                    if (state.isLoadingMore) {
                        item {
                            Text(
                                text = stringResource(R.string.session_loading_more),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .padding(vertical = Spacing.sm),
                                textAlign = androidx.compose.ui.text.style.TextAlign.Center,
                            )
                        }
                    }
                }
            }
        }
    }

    // 新建会话：选智能体抽屉（与对话页切换智能体共用组件）
    AgentPickerSheet(
        visible = showCreateSheet,
        agents = state.agents,
        loading = state.agentsLoading,
        title = stringResource(R.string.session_create_pick_agent),
        onSelect = { agent ->
            showCreateSheet = false
            viewModel.onAgentSelected(agent)
        },
        onDismiss = { showCreateSheet = false },
    )

    // 带变量的智能体：先填变量（可留空，留空按空值处理）再建会话
    state.pendingVariablesAgent?.let { agent ->
        com.poachedegg.agentmate.ui.components.VariablesFormDialog(
            title = stringResource(R.string.agent_variables_form_title),
            variables = agent.variables,
            initialValues = emptyMap(),
            confirmLabel = stringResource(R.string.agent_variables_save),
            onConfirm = viewModel::confirmVariablesForm,
            onDismiss = viewModel::cancelVariablesForm,
        )
    }

    // 重命名会话
    renameTarget?.let { target ->
        TextInputDialog(
            title = stringResource(R.string.session_rename_title),
            initialValue = target.title,
            confirmLabel = stringResource(R.string.common_save),
            onConfirm = {
                viewModel.renameConversation(target.id, it)
                renameTarget = null
            },
            onDismiss = { renameTarget = null },
        )
    }

    // 删除会话确认
    deleteTarget?.let { target ->
        AlertDialog(
            onDismissRequest = { deleteTarget = null },
            title = { Text(stringResource(R.string.session_delete_confirm_title)) },
            text = {
                Text(stringResource(R.string.session_delete_confirm_text, target.title))
            },
            confirmButton = {
                TextButton(onClick = {
                    viewModel.deleteConversation(target.id)
                    deleteTarget = null
                }) {
                    Text(stringResource(R.string.common_delete))
                }
            },
            dismissButton = {
                TextButton(onClick = { deleteTarget = null }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    // 移入/移出文件夹
    moveTarget?.let { target ->
        MoveToFolderDialog(
            conversation = target,
            folders = state.folders,
            onPick = { folderId ->
                viewModel.moveConversationToFolder(target.id, folderId)
                moveTarget = null
            },
            onDismiss = { moveTarget = null },
        )
    }

    // 新建/重命名文件夹
    if (showFolderDialog) {
        TextInputDialog(
            title = stringResource(R.string.folder_create_title),
            initialValue = "",
            confirmLabel = stringResource(R.string.common_save),
            onConfirm = {
                viewModel.createFolder(it)
                showFolderDialog = false
            },
            onDismiss = { showFolderDialog = false },
        )
    }
    renameFolderTarget?.let { folder ->
        TextInputDialog(
            title = stringResource(R.string.folder_rename_title),
            initialValue = folder.name,
            confirmLabel = stringResource(R.string.common_save),
            onConfirm = {
                viewModel.renameFolder(folder.id, it)
                renameFolderTarget = null
            },
            onDismiss = { renameFolderTarget = null },
        )
    }
    deleteFolderTarget?.let { folder ->
        AlertDialog(
            onDismissRequest = { deleteFolderTarget = null },
            title = { Text(stringResource(R.string.folder_delete_confirm_title)) },
            text = { Text(stringResource(R.string.folder_delete_confirm_text, folder.name)) },
            confirmButton = {
                TextButton(onClick = {
                    viewModel.deleteFolder(folder.id)
                    deleteFolderTarget = null
                }) {
                    Text(stringResource(R.string.common_delete))
                }
            },
            dismissButton = {
                TextButton(onClick = { deleteFolderTarget = null }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    // 批量删除确认
    if (confirmBatchDelete) {
        AlertDialog(
            onDismissRequest = { confirmBatchDelete = false },
            title = { Text(stringResource(R.string.session_batch_delete)) },
            text = {
                Text(stringResource(R.string.session_batch_delete_confirm, state.selectedIds.size))
            },
            confirmButton = {
                TextButton(onClick = {
                    viewModel.batchDeleteSelected()
                    confirmBatchDelete = false
                }) {
                    Text(stringResource(R.string.common_delete))
                }
            },
            dismissButton = {
                TextButton(onClick = { confirmBatchDelete = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/**
 * 主对话入口卡片（T1）：常驻会话列表上方，点击取或建主对话后进入。
 * 比普通会话行更高更醒目（圆底图标 + 标题 + 副标题 + 主色浅底与强调边），
 * 正在看主对话时呈选中态（加深底色、加粗边）。
 */
@Composable
internal fun MainConversationEntry(
    opening: Boolean,
    selected: Boolean,
    onClick: () -> Unit,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(
            containerColor = if (selected) {
                MaterialTheme.colorScheme.primary.copy(alpha = 0.16f)
            } else {
                MaterialTheme.colorScheme.primary.copy(alpha = 0.08f)
            },
        ),
        border = BorderStroke(
            width = if (selected) 2.dp else 1.dp,
            color = if (selected) {
                MaterialTheme.colorScheme.primary
            } else {
                MaterialTheme.colorScheme.primary.copy(alpha = 0.35f)
            },
        ),
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = Spacing.xl, vertical = Spacing.xs)
            .combinedClickable(onClick = onClick, enabled = !opening),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(horizontal = Spacing.md, vertical = Spacing.md),
        ) {
            // 主色圆底图标：与下方无图标的普通会话行拉开视觉层级
            Box(
                contentAlignment = Alignment.Center,
                modifier = Modifier
                    .size(40.dp)
                    .clip(CircleShape)
                    .background(MaterialTheme.colorScheme.primary.copy(alpha = 0.14f)),
            ) {
                Icon(
                    Icons.Outlined.Forum,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.size(22.dp),
                )
            }
            Spacer(Modifier.width(Spacing.md))
            Column(Modifier.weight(1f)) {
                Text(
                    text = stringResource(R.string.main_conversation_entry_title),
                    style = MaterialTheme.typography.titleMedium,
                )
                Spacer(Modifier.height(Spacing.xxs))
                Text(
                    text = stringResource(R.string.main_conversation_entry_subtitle),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            if (opening) {
                Spacer(Modifier.width(Spacing.sm))
                androidx.compose.material3.CircularProgressIndicator(
                    modifier = Modifier.size(16.dp),
                    strokeWidth = 2.dp,
                )
            }
        }
    }
}

/** 筛选行：全部/置顶/归档 + 文件夹 chips（长按重命名/删除）+ 新建文件夹 */
@Composable
private fun FilterChipsRow(
    state: HomeUiState,
    viewModel: HomeViewModel,
    onCreateFolder: () -> Unit,
    onRenameFolder: (Folder) -> Unit,
    onDeleteFolder: (Folder) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .horizontalScroll(rememberScrollState())
            .padding(horizontal = Spacing.xl),
        horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        FilterChip(
            selected = state.filter == SessionFilter.ALL,
            onClick = { viewModel.setFilter(SessionFilter.ALL) },
            label = { Text(stringResource(R.string.session_filter_all)) },
        )
        FilterChip(
            selected = state.filter == SessionFilter.PINNED,
            onClick = { viewModel.setFilter(SessionFilter.PINNED) },
            label = { Text(stringResource(R.string.session_filter_pinned)) },
        )
        FilterChip(
            selected = state.filter == SessionFilter.ARCHIVED,
            onClick = { viewModel.setFilter(SessionFilter.ARCHIVED) },
            label = { Text(stringResource(R.string.session_filter_archived)) },
        )
        state.folders.forEach { folder ->
            var menuOpen by remember { mutableStateOf(false) }
            // 长按弹管理菜单只走 pointerInput 的手势探测：不再往 modifier 上叠 combinedClickable 的
            // onClick，避免与 FilterChip 自身的 onClick 叠加成一次点击触发两次 setFolder
            FilterChip(
                selected = state.activeFolderId == folder.id,
                onClick = {
                    viewModel.setFolder(if (state.activeFolderId == folder.id) null else folder.id)
                },
                label = {
                    Text(
                        "${folder.name} (${folder.conversationCount})",
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                },
                leadingIcon = {
                    Box {
                        Icon(Icons.Outlined.Folder, contentDescription = null, modifier = Modifier.size(16.dp))
                        DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                            DropdownMenuItem(
                                text = { Text(stringResource(R.string.common_edit)) },
                                onClick = {
                                    menuOpen = false
                                    onRenameFolder(folder)
                                },
                            )
                            DropdownMenuItem(
                                text = { Text(stringResource(R.string.common_delete)) },
                                onClick = {
                                    menuOpen = false
                                    onDeleteFolder(folder)
                                },
                            )
                        }
                    }
                },
                modifier = Modifier.pointerInput(folder.id) {
                    detectTapGestures(onLongPress = { menuOpen = true })
                },
            )
        }
        // 新建文件夹：带文字标签说明用途，TextButton 自带 48dp 触控目标
        TextButton(onClick = onCreateFolder) {
            Icon(
                Icons.Outlined.CreateNewFolder,
                contentDescription = null,
                modifier = Modifier.size(18.dp),
            )
            Spacer(Modifier.width(Spacing.xs))
            Text(stringResource(R.string.folder_create_title))
        }
    }
}

/** 会话卡片：共享元素转场 + 置顶徽标 + 多选框 + 长按/更多菜单 */
@OptIn(ExperimentalSharedTransitionApi::class, ExperimentalFoundationApi::class)
@Composable
private fun SessionCard(
    session: Conversation,
    selectionMode: Boolean,
    selected: Boolean,
    onClick: () -> Unit,
    onLongClick: () -> Unit,
    onRename: () -> Unit,
    onTogglePinned: () -> Unit,
    onToggleArchived: () -> Unit,
    onMove: () -> Unit,
    onDelete: () -> Unit,
) {
    val sharedScope = LocalSharedTransitionScope.current
    val animatedScope = LocalNavAnimatedVisibilityScope.current
    var menuOpen by remember { mutableStateOf(false) }

    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .combinedClickable(onClick = onClick, onLongClick = onLongClick)
            .then(
                if (sharedScope != null && animatedScope != null && !selectionMode) {
                    with(sharedScope) {
                        Modifier.sharedElement(
                            rememberSharedContentState(key = "session-${session.id}"),
                            animatedVisibilityScope = animatedScope,
                        )
                    }
                } else {
                    Modifier
                },
            ),
    ) {
        // 内边距收紧到 12dp，配合 8dp 卡片间距提高一屏可见的会话数量
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(start = Spacing.sm, top = Spacing.sm, bottom = Spacing.sm, end = Spacing.xs),
        ) {
            if (selectionMode) {
                Checkbox(checked = selected, onCheckedChange = { onClick() })
            } else if (session.pinned) {
                Icon(
                    Icons.Outlined.PushPin,
                    contentDescription = stringResource(R.string.session_pinned_badge),
                    tint = MaterialTheme.colorScheme.primary,
                    modifier = Modifier
                        .padding(end = Spacing.xs)
                        .size(16.dp),
                )
            }
            // 智能体头像与抽屉会话行同一口径：有头像描边、无头像画空心主题色圆环，
            // 都没有不占位（32dp 不高于两行文本，行高与密度不变）
            if (agentAvatarVisible(session.agent.avatarUrl, session.agent.themeColor)) {
                AgentAvatar(
                    avatarUrl = session.agent.avatarUrl,
                    themeColorHex = session.agent.themeColor,
                    size = 32.dp,
                    modifier = Modifier.padding(end = Spacing.sm),
                )
            }
            Column(Modifier.weight(1f)) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(
                        text = session.title,
                        style = MaterialTheme.typography.titleSmall,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                    session.lastMessageAt?.let { raw ->
                        parseApiTime(raw)?.let { time ->
                            Text(
                                text = formatRelativeTime(time, LocalDateTime.now()),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                maxLines = 1,
                                modifier = Modifier.padding(start = Spacing.xs),
                            )
                        }
                    }
                }
                Text(
                    text = session.agent.name,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            Box {
                IconButton(onClick = { menuOpen = true }) {
                    Icon(
                        Icons.Outlined.MoreVert,
                        contentDescription = stringResource(R.string.session_menu),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.session_action_rename)) },
                        onClick = { menuOpen = false; onRename() },
                        leadingIcon = { Icon(Icons.Outlined.Edit, contentDescription = null) },
                    )
                    DropdownMenuItem(
                        text = {
                            Text(
                                stringResource(
                                    if (session.pinned) R.string.session_action_unpin else R.string.session_action_pin,
                                ),
                            )
                        },
                        onClick = { menuOpen = false; onTogglePinned() },
                        leadingIcon = { Icon(Icons.Outlined.PushPin, contentDescription = null) },
                    )
                    DropdownMenuItem(
                        text = {
                            Text(
                                stringResource(
                                    if (session.archived) R.string.session_action_unarchive else R.string.session_action_archive,
                                ),
                            )
                        },
                        onClick = { menuOpen = false; onToggleArchived() },
                        leadingIcon = {
                            Icon(
                                if (session.archived) Icons.Outlined.Unarchive else Icons.Outlined.Archive,
                                contentDescription = null,
                            )
                        },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.session_action_move_folder)) },
                        onClick = { menuOpen = false; onMove() },
                        leadingIcon = { Icon(Icons.Outlined.DriveFileMove, contentDescription = null) },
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

/** 移入/移出文件夹对话框（E3）：文件夹多时可滚动，避免下面的选项看不到 */
@Composable
private fun MoveToFolderDialog(
    conversation: Conversation,
    folders: List<Folder>,
    onPick: (String?) -> Unit,
    onDismiss: () -> Unit,
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.session_move_folder_title, conversation.title)) },
        text = {
            Column(
                modifier = Modifier
                    .heightIn(max = 320.dp)
                    .verticalScroll(rememberScrollState()),
            ) {
                if (folders.isEmpty()) {
                    Text(
                        text = stringResource(R.string.folder_empty_hint),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                folders.forEach { folder ->
                    TextButton(onClick = { onPick(folder.id) }) {
                        Icon(Icons.Outlined.Folder, contentDescription = null, modifier = Modifier.size(16.dp))
                        Spacer(Modifier.width(Spacing.xs))
                        Text(folder.name)
                    }
                }
                if (conversation.folderId != null) {
                    TextButton(onClick = { onPick(null) }) {
                        Icon(Icons.Outlined.FolderOff, contentDescription = null, modifier = Modifier.size(16.dp))
                        Spacer(Modifier.width(Spacing.xs))
                        Text(stringResource(R.string.folder_move_out))
                    }
                }
            }
        },
        confirmButton = {},
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

/** 单输入框对话框：重命名会话/文件夹、新建文件夹共用 */
@Composable
internal fun TextInputDialog(
    title: String,
    initialValue: String,
    confirmLabel: String,
    onConfirm: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    var text by remember { mutableStateOf(initialValue) }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = {
            OutlinedTextField(
                value = text,
                onValueChange = { text = it },
                singleLine = true,
                modifier = Modifier.fillMaxWidth(),
            )
        },
        confirmButton = {
            TextButton(
                enabled = text.isNotBlank(),
                onClick = { onConfirm(text) },
            ) {
                Text(confirmLabel)
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

// ---- 服务端时间解析与相对时间展示（纯函数，单测见 HomeTimeFormatTest） ----

/**
 * 解析服务端 ISO-8601 时间并换算到 [zone] 时区。实现已抽到
 * ui/components/ApiTime.kt（与设备页的 parseDeviceTime 是同一段逻辑），
 * 这里保留同名包装供既有调用与单测使用。
 */
internal fun parseApiTime(value: String, zone: ZoneId = ZoneId.systemDefault()): LocalDateTime? =
    com.poachedegg.agentmate.ui.components.parseApiDateTime(value, zone)

/**
 * 相对时间文案：一分钟内「刚刚」；一小时内「N 分钟前」；当天「HH:mm」；
 * 昨天「昨天」；一周内「星期N」；同年更早「M月d日」；跨年带年份。
 * [now] 由调用方注入，便于单测固定时钟。
 */
internal fun formatRelativeTime(time: LocalDateTime, now: LocalDateTime): String {
    val minutes = Duration.between(time, now).toMinutes()
    if (minutes < 1) return "刚刚"
    if (minutes < 60) return "$minutes 分钟前"
    val date = time.toLocalDate()
    val today = now.toLocalDate()
    return when {
        date == today -> SessionClockFormat.format(time)
        date == today.minusDays(1) -> "昨天"
        date >= today.minusDays(6) -> WeekdayNames.getValue(time.dayOfWeek)
        date.year == today.year -> MonthDayFormat.format(time)
        else -> DateWithYearFormat.format(time)
    }
}
