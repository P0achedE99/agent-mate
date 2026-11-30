package com.poachedegg.agentmate.ui.notifications

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.provider.Settings
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.horizontalScroll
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
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Notifications
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.Inventory2
import androidx.compose.material.icons.outlined.Unarchive
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.text.style.TextOverflow
import androidx.core.content.ContextCompat
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.InboxAction
import com.poachedegg.agentmate.data.remote.dto.InboxItem
import com.poachedegg.agentmate.data.remote.dto.InboxKind
import com.poachedegg.agentmate.data.remote.dto.InboxResolution
import com.poachedegg.agentmate.data.remote.dto.InboxState
import com.poachedegg.agentmate.data.remote.dto.InboxSummary
import com.poachedegg.agentmate.notifications.NotificationDestination
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.formatApiDateTime
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.ZoneId

/**
 * 通知中心页（收件箱）：收件箱 = 未归档的通知。分类页签（全部 / 提醒 /
 * 待确认 / 自动化 / 动态，计数来自摘要）+「待处理 / 已处理 / 已归档」筛选；
 * 未读加粗，提醒项直接给「完成 / 推迟 1 小时」，行内菜单归档 / 移回；
 * 顶部「全部已读」「归档已处理项」。点击一条 = 标记已读并按跳转规则进入
 * 对应页面。权限被拒 / 缺精确闹钟权限时顶部显示可点击引导。
 */
@Composable
fun NotificationsScreen(
    onBack: () -> Unit,
    onOpenDestination: (NotificationDestination) -> Unit,
    onGoCreateTodo: () -> Unit,
    /** 顶级入口（抽屉底部铃铛 /「全部功能」进入）：左上角汉堡按钮替代返回箭头 */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    viewModel: NotificationsViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current
    val zone = remember { ZoneId.systemDefault() }
    val snackbar = remember { SnackbarHostState() }

    // 行内失败：业务码提示（13905）优先，其余用后端中文说明
    val actionErrorText = state.actionErrorHintRes?.let { context.getString(it) } ?: state.actionError
    LaunchedEffect(actionErrorText) {
        actionErrorText?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }
    LaunchedEffect(state.infoRes, state.infoArg) {
        state.infoRes?.let { res ->
            snackbar.showSnackbar(
                state.infoArg?.let { context.getString(res, it) } ?: context.getString(res),
            )
            viewModel.clearInfo()
        }
    }
    LaunchedEffect(Unit) {
        viewModel.events.collect { event ->
            if (event is NotificationsUiEvent.Open) onOpenDestination(event.destination)
        }
    }

    // POST_NOTIFICATIONS：第一次打开通知中心时请求；被拒过就不再弹，只留顶部引导
    val gateViewModel: NotificationGateViewModel = hiltViewModel()
    var declinedBeforeLaunch by remember { mutableStateOf(false) }
    val permissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { granted ->
        viewModel.onPermissionResult(granted, declinedBefore = declinedBeforeLaunch)
    }
    LaunchedEffect(Unit) {
        val declined = gateViewModel.isDeclinedNow()
        declinedBeforeLaunch = declined
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            val granted = ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) ==
                PackageManager.PERMISSION_GRANTED
            viewModel.onPermissionResult(granted = granted, declinedBefore = declined)
            if (gateViewModel.shouldRequest(granted)) permissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        } else {
            viewModel.onPermissionResult(granted = true, declinedBefore = declined)
        }
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbar) },
        topBar = {
            AppTopBar(
                title = stringResource(R.string.notifications_title),
                onBack = onBack,
                menu = if (topLevel) onOpenDrawer else null,
                actions = {
                    TextButton(onClick = viewModel::markAllRead, enabled = !state.markingAll) {
                        Text(stringResource(R.string.notifications_mark_all))
                    }
                    // 顶栏动作区贴边渲染：补上与页面内容一致的右边距
                    TextButton(
                        onClick = viewModel::archiveProcessed,
                        enabled = !state.archivingAll,
                        modifier = Modifier.padding(end = Spacing.md),
                    ) {
                        Text(stringResource(R.string.inbox_archive_processed))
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
            // 顶部引导：权限被拒（去系统设置）/ 缺精确闹钟权限且有待办提醒（去「闹钟和提醒」）
            if (state.permissionGuideVisible) {
                GuideBanner(
                    text = stringResource(R.string.notif_permission_guide),
                    action = stringResource(R.string.notif_permission_action),
                    onClick = { openNotificationSettings(context) },
                )
            }
            if (state.exactAlarmGuideVisible) {
                GuideBanner(
                    text = stringResource(R.string.notif_exact_alarm_guide),
                    action = stringResource(R.string.notif_exact_alarm_action),
                    onClick = { openExactAlarmSettings(context) },
                )
            }
            InboxFilterBars(
                tab = state.tab,
                stateFilter = state.stateFilter,
                summary = state.summary,
                onTab = viewModel::setTab,
                onState = viewModel::setStateFilter,
            )
            when {
                state.isLoading -> LoadingView(Modifier.weight(1f))
                state.error != null -> ErrorView(
                    message = state.error.orEmpty(),
                    modifier = Modifier.weight(1f),
                    onRetry = viewModel::refresh,
                )
                state.items.isEmpty() -> InboxEmptyState(
                    stateFilter = state.stateFilter,
                    onGoCreateTodo = onGoCreateTodo,
                    modifier = Modifier.weight(1f),
                )
                else -> InboxList(
                    state = state,
                    viewModel = viewModel,
                    zone = zone,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }
}

/** 空态（按状态筛选区分说法）；「待处理」空时给「去新建待办」的引导 */
@Composable
private fun InboxEmptyState(
    stateFilter: InboxState,
    onGoCreateTodo: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val (titleRes, bodyRes) = when (stateFilter) {
        InboxState.OPEN -> R.string.inbox_empty_open_title to R.string.inbox_empty_open_body
        InboxState.RESOLVED -> R.string.inbox_empty_resolved_title to R.string.inbox_empty_resolved_body
        InboxState.ARCHIVED -> R.string.inbox_empty_archived_title to R.string.inbox_empty_archived_body
    }
    Column(modifier = modifier.fillMaxWidth()) {
        EmptyView(
            text = stringResource(titleRes),
            hint = stringResource(bodyRes),
            icon = Icons.Outlined.Notifications,
            modifier = Modifier.weight(1f),
        )
        if (stateFilter == InboxState.OPEN) {
            Button(
                onClick = onGoCreateTodo,
                modifier = Modifier.align(Alignment.CenterHorizontally),
            ) {
                Text(stringResource(R.string.notifications_empty_action))
            }
            Spacer(Modifier.height(Spacing.lg))
        }
    }
}

/** 分类页签与状态筛选：计数来自摘要（缺的分类补 0），不做本地推算 */
@Composable
private fun InboxFilterBars(
    tab: InboxTab,
    stateFilter: InboxState,
    summary: InboxSummary?,
    onTab: (InboxTab) -> Unit,
    onState: (InboxState) -> Unit,
) {
    val tabs = remember(summary) { inboxTabs(summary?.byKind ?: emptyMap()) }
    Column(modifier = Modifier.fillMaxWidth()) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl, vertical = Spacing.xs),
            horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
        ) {
            tabs.forEach { entry ->
                FilterChip(
                    selected = tab == entry.tab,
                    onClick = { onTab(entry.tab) },
                    label = {
                        Text(stringResource(tabLabelRes(entry.tab), entry.count))
                    },
                )
            }
        }
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl, vertical = Spacing.xs),
            horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
        ) {
            INBOX_STATES.forEach { candidate ->
                FilterChip(
                    selected = stateFilter == candidate,
                    onClick = { onState(candidate) },
                    label = { Text(stringResource(inboxStateLabelRes(candidate))) },
                )
            }
        }
    }
}

/** 列表：下拉刷新 + 卡片 + 底部「加载更多」 */
@Composable
private fun InboxList(
    state: NotificationsUiState,
    viewModel: NotificationsViewModel,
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
            item {
                Text(
                    text = stringResource(R.string.notifications_total, state.total),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(vertical = Spacing.xs),
                )
            }
            items(state.items, key = { it.id }) { item ->
                InboxCard(
                    item = item,
                    zone = zone,
                    busy = state.actingId == item.id,
                    onOpen = { viewModel.open(item) },
                    onAction = { action -> viewModel.act(item, action) },
                    onArchive = { viewModel.archive(item) },
                    onRestore = { viewModel.restore(item) },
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
                        Text(stringResource(R.string.notifications_load_more))
                    }
                }
            }
        }
    }
}

/**
 * 一条收件箱卡片：分类角标 + 处理结论徽标 + 标题（未读加粗）+ 正文 + 时间；
 * 提醒项带「完成 / 推迟 1 小时」按钮；已归档的给「移回」，未归档的行尾菜单
 * 给「归档」。点击整卡 = 标记已读并跳转。
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun InboxCard(
    item: InboxItem,
    zone: ZoneId,
    busy: Boolean,
    onOpen: () -> Unit,
    onAction: (InboxAction) -> Unit,
    onArchive: () -> Unit,
    onRestore: () -> Unit,
) {
    var menuOpen by remember { mutableStateOf(false) }
    val unread = !item.isRead
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(
            containerColor = if (unread) {
                MaterialTheme.colorScheme.surfaceContainerHighest
            } else {
                MaterialTheme.colorScheme.surfaceContainer
            },
        ),
        modifier = Modifier
            .fillMaxWidth()
            .combinedClickable(onClick = onOpen),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = Spacing.md, vertical = Spacing.sm),
            verticalAlignment = Alignment.Top,
        ) {
            Column(modifier = Modifier.weight(1f)) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Surface(
                        shape = RoundedCornerShape(Radii.control),
                        color = MaterialTheme.colorScheme.secondaryContainer,
                    ) {
                        Text(
                            text = stringResource(inboxKindLabelRes(item.kind)),
                            style = MaterialTheme.typography.labelSmall,
                            color = MaterialTheme.colorScheme.onSecondaryContainer,
                            modifier = Modifier.padding(horizontal = Spacing.xs, vertical = 2.dp),
                        )
                    }
                    item.resolution?.let { resolution ->
                        Spacer(Modifier.width(Spacing.xs))
                        Surface(
                            shape = RoundedCornerShape(Radii.control),
                            color = MaterialTheme.colorScheme.tertiaryContainer,
                        ) {
                            Text(
                                text = stringResource(inboxResolutionLabelRes(resolution)),
                                style = MaterialTheme.typography.labelSmall,
                                color = MaterialTheme.colorScheme.onTertiaryContainer,
                                modifier = Modifier.padding(horizontal = Spacing.xs, vertical = 2.dp),
                            )
                        }
                    }
                    if (unread) {
                        Spacer(Modifier.width(Spacing.xs))
                        Text(
                            text = stringResource(R.string.notifications_unread_label),
                            style = MaterialTheme.typography.labelSmall,
                            color = MaterialTheme.colorScheme.primary,
                        )
                    }
                }
                Spacer(Modifier.height(Spacing.xs))
                Text(
                    text = item.title,
                    style = MaterialTheme.typography.titleSmall.copy(
                        fontWeight = if (unread) FontWeight.Bold else FontWeight.Normal,
                    ),
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
                if (item.body.isNotEmpty()) {
                    Spacer(Modifier.height(2.dp))
                    Text(
                        text = item.body,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 3,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                Spacer(Modifier.height(Spacing.xs))
                Text(
                    text = formatApiDateTime(item.createdAt, zone).orEmpty(),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                // 提醒项的行内动作：完成 / 推迟 1 小时（动作清单来自服务端）
                val actions = reminderActions(item)
                if (actions.isNotEmpty()) {
                    Spacer(Modifier.height(Spacing.xs))
                    Row(horizontalArrangement = Arrangement.spacedBy(Spacing.xs)) {
                        actions.forEach { action ->
                            OutlinedButton(
                                enabled = !busy,
                                onClick = { onAction(action) },
                                contentPadding = PaddingValues(horizontal = Spacing.md, vertical = Spacing.xxs),
                            ) {
                                Text(stringResource(inboxActionLabelRes(action)))
                            }
                        }
                    }
                }
            }
            Box {
                IconButton(onClick = { menuOpen = true }) {
                    Icon(
                        Icons.Outlined.Inventory2,
                        contentDescription = stringResource(
                            if (item.state == InboxState.ARCHIVED) R.string.inbox_menu_restore else R.string.inbox_menu_archive,
                        ),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                    if (item.state == InboxState.ARCHIVED) {
                        DropdownMenuItem(
                            text = { Text(stringResource(R.string.inbox_menu_restore)) },
                            leadingIcon = { Icon(Icons.Outlined.Unarchive, contentDescription = null) },
                            onClick = {
                                menuOpen = false
                                onRestore()
                            },
                        )
                    } else {
                        DropdownMenuItem(
                            text = { Text(stringResource(R.string.inbox_menu_archive)) },
                            leadingIcon = { Icon(Icons.Outlined.Inventory2, contentDescription = null) },
                            onClick = {
                                menuOpen = false
                                onArchive()
                            },
                        )
                    }
                }
            }
        }
    }
}

/** 顶部可点击引导条 */
@Composable
private fun GuideBanner(text: String, action: String, onClick: () -> Unit) {
    Surface(
        color = MaterialTheme.colorScheme.tertiaryContainer,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            modifier = Modifier.padding(horizontal = Spacing.md, vertical = Spacing.xs),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = text,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onTertiaryContainer,
                modifier = Modifier.weight(1f),
            )
            TextButton(onClick = onClick) {
                Text(action)
            }
        }
    }
}


/**
 * 应用内横幅（N7 前台分支）：同步通道实时到达通知时从顶部弹出，
 * 带「查看」动作（按跳转规则进入对应页面）与关闭钮；自动消失由调用方控制。
 */
@Composable
fun InAppNotificationBanner(
    notification: com.poachedegg.agentmate.data.remote.dto.AppNotification,
    onView: () -> Unit,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
) {
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.inverseSurface,
        shadowElevation = 6.dp,
        modifier = modifier
            .fillMaxWidth()
            .padding(horizontal = Spacing.md, vertical = Spacing.xs),
    ) {
        Row(
            modifier = Modifier.padding(start = Spacing.md, end = Spacing.xs, top = Spacing.xs, bottom = Spacing.xs),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(
                Icons.Outlined.Notifications,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.inverseOnSurface,
                modifier = Modifier.size(18.dp),
            )
            Spacer(Modifier.width(Spacing.xs))
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = notification.title,
                    style = MaterialTheme.typography.titleSmall,
                    color = MaterialTheme.colorScheme.inverseOnSurface,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (notification.body.isNotEmpty()) {
                    Text(
                        text = notification.body,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.inverseOnSurface.copy(alpha = 0.8f),
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            TextButton(onClick = onView) {
                Text(stringResource(R.string.notif_banner_view))
            }
            IconButton(onClick = onDismiss) {
                Icon(
                    Icons.Outlined.Close,
                    contentDescription = stringResource(R.string.notif_banner_dismiss),
                    tint = MaterialTheme.colorScheme.inverseOnSurface,
                    modifier = Modifier.size(18.dp),
                )
            }
        }
    }
}

/** 系统设置里的本应用通知页（权限引导的去处） */
private fun openNotificationSettings(context: android.content.Context) {
    val intent = Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS)
        .putExtra(Settings.EXTRA_APP_PACKAGE, context.packageName)
    runCatching { context.startActivity(intent) }
}

/** 「闹钟和提醒」设置页（精确闹钟权限引导的去处；API 31+ 才有） */
private fun openExactAlarmSettings(context: android.content.Context) {
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
        val intent = Intent(Settings.ACTION_REQUEST_SCHEDULE_EXACT_ALARM)
            .setData(android.net.Uri.fromParts("package", context.packageName, null))
        runCatching { context.startActivity(intent) }
    }
}
