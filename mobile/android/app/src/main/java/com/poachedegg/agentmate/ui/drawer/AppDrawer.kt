package com.poachedegg.agentmate.ui.drawer

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.Bolt
import androidx.compose.material.icons.outlined.Checklist
import androidx.compose.material.icons.outlined.CreateNewFolder
import androidx.compose.material.icons.outlined.Forum
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.Notifications
import androidx.compose.material.icons.outlined.PushPin
import androidx.compose.material.icons.outlined.RocketLaunch
import androidx.compose.material.icons.outlined.Search
import androidx.compose.material.icons.outlined.Settings
import androidx.compose.material.icons.outlined.SmartToy
import androidx.compose.material3.Badge
import androidx.compose.material3.BadgedBox
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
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
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.ui.components.AgentAvatar
import com.poachedegg.agentmate.ui.components.AgentPickerSheet
import com.poachedegg.agentmate.ui.components.Avatar
import com.poachedegg.agentmate.ui.components.agentAvatarVisible
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.VariablesFormDialog
import com.poachedegg.agentmate.ui.home.formatRelativeTime
import com.poachedegg.agentmate.ui.home.parseApiTime
import com.poachedegg.agentmate.notifications.badgeText
import com.poachedegg.agentmate.notifications.badgeVisible
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.LocalDateTime

/** 抽屉顶部（应用名 + 搜索）与入口区行高的内容高度（跨切片规格） */
private val DrawerHeaderHeight = 64.dp

/**
 * 汉堡抽屉（2026-11-28 导航重构，布局参照豆包）：
 * 顶部应用名 + 搜索；一列带图标的入口 + 「查看全部」；分割线后是「置顶」「最近」
 * 两段会话（主对话永远排置顶区第一行并高亮，只出现一次；最近滚到底分页加载）；
 * 底部一行头像 + 昵称、通知铃铛（未读角标）、设置齿轮。入口区与底部行固定，中段滚动。
 */
@Composable
fun AppDrawer(
    state: AppDrawerUiState,
    /** 铃铛未读角标（0 隐藏） */
    unreadCount: Int,
    /** 回顶信号：抽屉每次打开由 ViewModel 递增，界面据此把会话列表滚回顶部 */
    scrollToTop: Int,
    onEntryClick: (DrawerEntry) -> Unit,
    onViewAllClick: () -> Unit,
    onSearchClick: () -> Unit,
    onConversationClick: (String) -> Unit,
    onSectionAction: (SectionActionKey) -> Unit,
    onProfileClick: () -> Unit,
    onNotificationsClick: () -> Unit,
    onSettingsClick: () -> Unit,
    onLoadMore: () -> Unit,
    /** 会话区加载失败后的重试（重新取或建主对话 + 刷新分区） */
    onRetry: () -> Unit,
    /** 「…」菜单里的新建文件夹：确认（抽屉内对话框） */
    onCreateFolder: (String) -> Unit,
    onDismissCreateFolder: () -> Unit,
    onDismissActionError: () -> Unit,
    /** 新对话流程：选智能体 / 变量表单 */
    onAgentSelected: (com.poachedegg.agentmate.model.Agent) -> Unit,
    onDismissAgentPicker: () -> Unit,
    onConfirmVariables: (Map<String, String>) -> Unit,
    onCancelVariables: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxHeight()
            .statusBarsPadding(),
    ) {
        // 顶部：应用名左对齐 + 右侧搜索（进现有的会话搜索）
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .height(DrawerHeaderHeight)
                .padding(horizontal = Spacing.xl),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = stringResource(R.string.app_name),
                style = MaterialTheme.typography.headlineSmall,
                modifier = Modifier.weight(1f),
            )
            IconButton(onClick = onSearchClick) {
                Icon(
                    Icons.Outlined.Search,
                    contentDescription = stringResource(R.string.cd_drawer_search),
                )
            }
        }

        // 入口区：新对话 / 智能体 / 自主任务 / 自动化 / 待办
        drawerEntries.forEach { entry ->
            DrawerEntryRow(entry = entry, onClick = { onEntryClick(entry) })
        }

        // 查看全部：灰色一行，进「全部功能」页
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier
                .fillMaxWidth()
                .clickable(onClick = onViewAllClick)
                .padding(horizontal = Spacing.xl, vertical = Spacing.sm),
        ) {
            Text(
                text = stringResource(R.string.drawer_view_all),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }

        HorizontalDivider()

        // 中段会话区：唯一滚动区域
        DrawerConversationArea(
            state = state,
            scrollToTop = scrollToTop,
            onConversationClick = onConversationClick,
            onSectionAction = onSectionAction,
            onLoadMore = onLoadMore,
            onRetry = onRetry,
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth(),
        )

        // 动作失败提示：行内一条，点击消失
        state.actionError?.let { message ->
            Text(
                text = message,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.error,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier
                    .fillMaxWidth()
                    .clickable(onClick = onDismissActionError)
                    .padding(horizontal = Spacing.xl, vertical = Spacing.xs),
            )
        }

        // 底部行：头像 + 昵称、通知铃铛（角标）、设置
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .height(DrawerHeaderHeight)
                .padding(horizontal = Spacing.xl),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .weight(1f)
                    .clip(RoundedCornerShape(Radii.control))
                    .clickable(onClick = onProfileClick)
                    .padding(vertical = Spacing.xs),
            ) {
                Avatar(
                    nickname = state.nickname.ifBlank { "A" },
                    avatarUrl = state.avatarUrl,
                    size = 32.dp,
                )
                Spacer(Modifier.width(Spacing.sm))
                Text(
                    text = state.nickname.ifBlank { stringResource(R.string.drawer_bottom_profile) },
                    style = MaterialTheme.typography.titleSmall,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            IconButton(onClick = onNotificationsClick) {
                BadgedBox(
                    badge = {
                        if (badgeVisible(unreadCount)) {
                            Badge { Text(badgeText(unreadCount)) }
                        }
                    },
                ) {
                    Icon(
                        Icons.Outlined.Notifications,
                        contentDescription = stringResource(R.string.drawer_bottom_notifications),
                    )
                }
            }
            IconButton(onClick = onSettingsClick) {
                Icon(
                    Icons.Outlined.Settings,
                    contentDescription = stringResource(R.string.drawer_bottom_settings),
                )
            }
        }
    }

    // 新对话：选智能体抽屉（与首页/对话页共用组件）
    AgentPickerSheet(
        visible = state.showAgentPicker,
        agents = state.agents,
        loading = state.agentsLoading,
        title = stringResource(R.string.session_create_pick_agent),
        onSelect = { agent ->
            onDismissAgentPicker()
            onAgentSelected(agent)
        },
        onDismiss = onDismissAgentPicker,
    )

    // 带变量的智能体：先填变量（可留空）再建会话
    state.pendingVariablesAgent?.let { agent ->
        VariablesFormDialog(
            title = stringResource(R.string.agent_variables_form_title),
            variables = agent.variables,
            initialValues = emptyMap(),
            confirmLabel = stringResource(R.string.agent_variables_save),
            onConfirm = onConfirmVariables,
            onDismiss = onCancelVariables,
        )
    }

    // 「最近」菜单的新建文件夹：抽屉内对话框
    if (state.showCreateFolder) {
        com.poachedegg.agentmate.ui.home.TextInputDialog(
            title = stringResource(R.string.folder_create_title),
            initialValue = "",
            confirmLabel = stringResource(R.string.common_save),
            onConfirm = onCreateFolder,
            onDismiss = onDismissCreateFolder,
        )
    }
}

/** 入口清单的图标 */
private fun entryIcon(entry: DrawerEntry) = when (entry) {
    DrawerEntry.NEW_CHAT -> Icons.Outlined.Add
    DrawerEntry.AGENTS -> Icons.Outlined.SmartToy
    DrawerEntry.AGENT_TASKS -> Icons.Outlined.RocketLaunch
    DrawerEntry.AUTOMATION -> Icons.Outlined.Bolt
    DrawerEntry.TODO -> Icons.Outlined.Checklist
}

/** 入口清单的文字 */
@Composable
private fun entryLabel(entry: DrawerEntry): String = when (entry) {
    DrawerEntry.NEW_CHAT -> stringResource(R.string.drawer_entry_new_chat)
    DrawerEntry.AGENTS -> stringResource(R.string.nav_agents)
    DrawerEntry.AGENT_TASKS -> stringResource(R.string.drawer_entry_agent_tasks)
    DrawerEntry.AUTOMATION -> stringResource(R.string.nav_automation)
    DrawerEntry.TODO -> stringResource(R.string.nav_todo)
}

/** 一行带图标的入口 */
@Composable
private fun DrawerEntryRow(entry: DrawerEntry, onClick: () -> Unit) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(horizontal = Spacing.xl, vertical = Spacing.sm),
    ) {
        Icon(
            entryIcon(entry),
            contentDescription = null,
            tint = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.size(24.dp),
        )
        Spacer(Modifier.width(Spacing.md))
        Text(
            text = entryLabel(entry),
            style = MaterialTheme.typography.bodyLarge,
        )
    }
}

/** 中段会话区：置顶 / 最近两段，加载/错误/滚动翻页都在这里 */
@Composable
private fun DrawerConversationArea(
    state: AppDrawerUiState,
    /** 抽屉打开递增的回顶信号（主对话 ID 变化时也回顶，见下） */
    scrollToTop: Int,
    onConversationClick: (String) -> Unit,
    onSectionAction: (SectionActionKey) -> Unit,
    onLoadMore: () -> Unit,
    onRetry: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val listState = rememberLazyListState()

    // 抽屉每次打开（scrollToTop 递增）与主对话 ID 变化时把列表拉回顶部：
    // 带稳定 key 的 LazyColumn 会把首个可见项钉在原位，列表从「没有置顶区」的
    // 状态补齐数据时，前插的小标题与主对话卡片会留在视口上方看不见
    LaunchedEffect(listState, scrollToTop, state.main?.id) {
        listState.scrollToItem(0)
    }

    // 滚到底部附近自动翻页（与全部会话页同一口径：末尾可见下标 ≥ 总数 − 3）
    LaunchedEffect(listState) {
        snapshotFlow { listState.layoutInfo.visibleItemsInfo.lastOrNull()?.index }
            .collect { lastVisible ->
                val total = listState.layoutInfo.totalItemsCount
                if (lastVisible != null && total > 0 && lastVisible >= total - 3) {
                    onLoadMore()
                }
            }
    }

    when {
        state.isLoading -> LoadingView(modifier)
        state.error != null -> ErrorView(
            message = state.error.orEmpty(),
            modifier = modifier,
            onRetry = onRetry,
        )
        else -> LazyColumn(
            state = listState,
            modifier = modifier,
            verticalArrangement = Arrangement.spacedBy(Spacing.xxs),
        ) {
            // 离线提示条（离线缓存）：显示的是缓存的最近会话，随重连刷新消失；
            // 有网但连不上服务器时文案区分并带「重试」动作
            if (state.isOffline) {
                item(key = "drawer-offline-banner") {
                    com.poachedegg.agentmate.ui.components.OfflineBanner(
                        text = stringResource(
                            if (state.offlineServerUnreachable) {
                                R.string.offline_banner_server
                            } else {
                                R.string.offline_banner_content
                            },
                        ),
                        onRetry = onRetry,
                        modifier = Modifier.padding(horizontal = Spacing.sm),
                    )
                }
            }
            // 主对话算置顶区内容（永远排第一行）：只要有它或有人工置顶，就出小标题与「…」；
            // 条目顺序必须与 drawerConversationItemKeys 一致（小标题在主对话卡片之前）
            if (hasPinnedSection(state.main, state.pinned)) {
                item(key = "section-pinned") {
                    DrawerSectionHeader(
                        title = stringResource(R.string.drawer_section_pinned),
                        menuExpandedContent = { close ->
                            pinnedSectionActions.forEach { action ->
                                DropdownMenuItem(
                                    text = { Text(stringResource(R.string.drawer_action_multi_select)) },
                                    onClick = {
                                        close()
                                        onSectionAction(SectionActionKey.PIN_MULTI_SELECT)
                                    },
                                )
                            }
                        },
                    )
                }
                state.main?.let { main ->
                    item(key = "drawer-main") {
                        DrawerMainConversationRow(
                            conversation = main,
                            onClick = { onConversationClick(main.id) },
                        )
                    }
                }
                items(state.pinned, key = { "conv-${it.id}" }) { conversation ->
                    DrawerConversationRow(
                        conversation = conversation,
                        pinned = true,
                        onClick = { onConversationClick(conversation.id) },
                    )
                }
            }

            item(key = "section-recent") {
                DrawerSectionHeader(
                    title = stringResource(R.string.drawer_section_recent),
                    menuExpandedContent = { close ->
                        recentSectionActions.forEach { action ->
                            DropdownMenuItem(
                                text = {
                                    Text(
                                        stringResource(
                                            when (action) {
                                                RecentSectionAction.NEW_FOLDER -> R.string.folder_create_title
                                                RecentSectionAction.MULTI_SELECT -> R.string.drawer_action_multi_select
                                                RecentSectionAction.ARCHIVED -> R.string.drawer_action_archived
                                                RecentSectionAction.ALL_SESSIONS -> R.string.drawer_action_all_sessions
                                            },
                                        ),
                                    )
                                },
                                onClick = {
                                    close()
                                    onSectionAction(
                                        when (action) {
                                            RecentSectionAction.NEW_FOLDER -> SectionActionKey.RECENT_NEW_FOLDER
                                            RecentSectionAction.MULTI_SELECT -> SectionActionKey.RECENT_MULTI_SELECT
                                            RecentSectionAction.ARCHIVED -> SectionActionKey.RECENT_ARCHIVED
                                            RecentSectionAction.ALL_SESSIONS -> SectionActionKey.RECENT_ALL
                                        },
                                    )
                                },
                            )
                        }
                    },
                )
            }
            if (state.recent.isEmpty()) {
                item(key = "recent-empty") {
                    Text(
                        text = stringResource(R.string.drawer_recent_empty),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = Spacing.xl, vertical = Spacing.sm),
                    )
                }
            }
            items(state.recent, key = { "conv-${it.id}" }) { conversation ->
                DrawerConversationRow(
                    conversation = conversation,
                    pinned = false,
                    onClick = { onConversationClick(conversation.id) },
                )
            }
            if (state.isLoadingMore) {
                item(key = "loading-more") {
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

/** 分区小标题：左标题 + 右侧「…」菜单 */
@Composable
private fun DrawerSectionHeader(
    title: String,
    /** 菜单条目内容；[close] 先关菜单再执行动作 */
    menuExpandedContent: @Composable (() -> Unit) -> Unit,
) {
    var menuOpen by remember { mutableStateOf(false) }
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = Spacing.xl, end = Spacing.xs, top = Spacing.sm, bottom = Spacing.xxs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            text = title,
            style = MaterialTheme.typography.labelLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.weight(1f),
        )
        Box {
            IconButton(onClick = { menuOpen = true }) {
                Icon(
                    Icons.Outlined.MoreVert,
                    contentDescription = stringResource(R.string.drawer_section_menu),
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.size(20.dp),
                )
            }
            DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                menuExpandedContent { menuOpen = false }
            }
        }
    }
}

/**
 * 置顶区第一行的主对话：高亮圆角底色（主色浅底 + 主色描边），带圆形底图标；
 * 全抽屉只有这一处呈现主对话。
 */
@Composable
private fun DrawerMainConversationRow(conversation: Conversation, onClick: () -> Unit) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = Spacing.lg, vertical = Spacing.xxs)
            .clip(RoundedCornerShape(Radii.card))
            .background(MaterialTheme.colorScheme.primary.copy(alpha = 0.10f))
            .clickable(onClick = onClick)
            .padding(horizontal = Spacing.sm, vertical = Spacing.sm),
    ) {
        Box(
            contentAlignment = Alignment.Center,
            modifier = Modifier
                .size(32.dp)
                .clip(CircleShape)
                .background(MaterialTheme.colorScheme.primary.copy(alpha = 0.14f)),
        ) {
            Icon(
                Icons.Outlined.Forum,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.primary,
                modifier = Modifier.size(18.dp),
            )
        }
        Spacer(Modifier.width(Spacing.sm))
        Column(Modifier.weight(1f)) {
            Text(
                text = stringResource(R.string.main_conversation_entry_title),
                style = MaterialTheme.typography.titleSmall,
                color = MaterialTheme.colorScheme.primary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = stringResource(R.string.main_conversation_entry_subtitle),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

/** 普通会话行：圆形智能体头像 + 标题 + 相对时间（置顶行带图钉徽标） */
@Composable
private fun DrawerConversationRow(
    conversation: Conversation,
    pinned: Boolean,
    onClick: () -> Unit,
) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(horizontal = Spacing.xl, vertical = Spacing.xs),
    ) {
        // 摘要里的主题色（agent.updated 会就地刷新）：有头像描边、无头像画空心
        // 主题色圆环（内置智能体的辨识度）；两者都没有才不占位
        if (agentAvatarVisible(conversation.agent.avatarUrl, conversation.agent.themeColor)) {
            AgentAvatar(
                avatarUrl = conversation.agent.avatarUrl,
                themeColorHex = conversation.agent.themeColor,
                size = 32.dp,
                modifier = Modifier.padding(end = Spacing.sm),
            )
        }
        Column(Modifier.weight(1f)) {
            Text(
                text = conversation.title,
                style = MaterialTheme.typography.titleSmall,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = conversation.agent.name,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (pinned) {
            Icon(
                Icons.Outlined.PushPin,
                contentDescription = stringResource(R.string.session_pinned_badge),
                tint = MaterialTheme.colorScheme.primary,
                modifier = Modifier
                    .padding(start = Spacing.xs)
                    .size(16.dp),
            )
        }
        conversation.lastMessageAt?.let { raw ->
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
}
