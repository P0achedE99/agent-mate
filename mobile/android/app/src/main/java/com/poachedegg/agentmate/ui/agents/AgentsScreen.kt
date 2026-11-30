package com.poachedegg.agentmate.ui.agents

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.SmartToy
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.ui.components.AppTopBarSpec
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.DrawerMenuButton
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 智能体页：内置（只读，可克隆）与我的（可新建、编辑、删除）两个分组。
 * 没有对话渠道时顶部给出引导，链接到服务渠道页。
 * 大屏（展开宽度）下本页作为双栏的左栏整页复用，[selectedAgentId] 非空时
 * 对应卡片高亮（点选只换双栏右栏详情，不导航，滚动位置保留）。
 */
@Composable
fun AgentsScreen(
    onOpenAgent: (String) -> Unit,
    onCreateAgent: () -> Unit,
    onGoProviders: () -> Unit,
    /** 顶级入口（抽屉进入，2026-11-28 导航重构）：页头左侧汉堡按钮 */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    /** 双栏左栏形态的选中项：对应卡片高亮；单栏整页形态恒为 null（不高亮） */
    selectedAgentId: String? = null,
    viewModel: AgentsViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()

    // 从详情/编辑页返回时重新拉取，保证克隆、编辑、删除的结果可见
    LaunchedEffect(Unit) { viewModel.refresh() }

    Scaffold(
        floatingActionButton = {
            FloatingActionButton(
                onClick = onCreateAgent,
                containerColor = MaterialTheme.colorScheme.primary,
                contentColor = MaterialTheme.colorScheme.onPrimary,
            ) {
                Icon(Icons.Outlined.Add, contentDescription = stringResource(R.string.agents_create))
            }
        },
    ) { innerPadding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                // 状态栏内边距只算一次：本页 Scaffold 的 innerPadding 已含一份顶部内边距，
                // 这里不再叠加 statusBarsPadding，否则页头低一个状态栏高度（实测 24dp）
                .padding(innerPadding),
        ) {
            // 页头：64dp 内容高度，标题左对齐、横向内边距与其它顶级页一致（跨切片规格）
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(AppTopBarSpec.CONTENT_HEIGHT_DP.dp)
                    .padding(horizontal = Spacing.xl),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                if (topLevel) {
                    // 常驻侧栏（展开宽度）下抽屉已在左侧，汉堡自动隐藏
                    DrawerMenuButton(onOpenDrawer, modifier = Modifier.padding(end = Spacing.xs))
                }
                Text(
                    text = stringResource(R.string.agents_title),
                    style = MaterialTheme.typography.headlineSmall,
                    modifier = Modifier.weight(1f),
                )
                // 已有数据时的静默刷新只在页头给一个小转圈，不出全屏加载
                if (state.isRefreshing && !state.isEmpty) {
                    CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                }
            }

            // 无对话渠道引导
            if (!state.hasChatProvider && !state.isLoading) {
                ChatProviderGuide(onGoProviders = onGoProviders)
            }

            when {
                // 已有数据时始终展示列表：刷新保持静默，加载/错误态不把旧内容顶掉
                !state.isEmpty -> AgentList(
                    state = state,
                    onOpenAgent = onOpenAgent,
                    selectedAgentId = selectedAgentId,
                )
                state.isLoading -> LoadingView()
                state.error != null -> ErrorView(message = state.error.orEmpty(), onRetry = viewModel::refresh)
                else -> EmptyView(stringResource(R.string.agents_empty))
            }
        }
    }
}

/** 无对话渠道的引导卡片 */
@Composable
private fun ChatProviderGuide(onGoProviders: () -> Unit) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = Spacing.xl, vertical = Spacing.sm),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(Spacing.md),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(
                Icons.Outlined.SmartToy,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.primary,
            )
            Column(
                modifier = Modifier
                    .weight(1f)
                    .padding(start = Spacing.md),
            ) {
                Text(
                    text = stringResource(R.string.agents_no_chat_provider),
                    style = MaterialTheme.typography.bodyMedium,
                )
                Spacer(Modifier.height(Spacing.xs))
                // 裸文字只有一行高，够不到 48dp 触控标准；TextButton + heightIn 补足
                TextButton(
                    onClick = onGoProviders,
                    contentPadding = PaddingValues(horizontal = Spacing.xs),
                    modifier = Modifier.heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp),
                ) {
                    Text(stringResource(R.string.agents_no_chat_provider_action))
                }
            }
        }
    }
}

@Composable
private fun AgentList(
    state: AgentsUiState,
    onOpenAgent: (String) -> Unit,
    selectedAgentId: String?,
) {
    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        // 底部给足空隙：FAB 56dp + 悬浮间距 16dp + 呼吸空间，滚动到底时最后一张卡片不被 FAB 压住
        contentPadding = PaddingValues(
            start = Spacing.xl,
            end = Spacing.xl,
            top = Spacing.sm,
            bottom = 88.dp,
        ),
        verticalArrangement = Arrangement.spacedBy(Spacing.sm),
    ) {
        if (state.builtinAgents.isNotEmpty()) {
            item(key = "header-builtin") {
                SectionHeader(stringResource(R.string.agents_section_builtin))
            }
            items(state.builtinAgents, key = { "builtin-${it.id}" }) { agent ->
                AgentCard(
                    agent = agent,
                    selected = agent.id == selectedAgentId,
                    onClick = { onOpenAgent(agent.id) },
                )
            }
        }
        if (state.myAgents.isNotEmpty()) {
            item(key = "header-mine") {
                SectionHeader(stringResource(R.string.agents_section_mine))
            }
            items(state.myAgents, key = { it.id }) { agent ->
                AgentCard(
                    agent = agent,
                    selected = agent.id == selectedAgentId,
                    onClick = { onOpenAgent(agent.id) },
                )
            }
        }
    }
}

@Composable
private fun SectionHeader(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.titleSmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.padding(top = Spacing.sm, bottom = Spacing.xs),
    )
}

/** 智能体卡片：双栏左栏形态下选中项加主色描边并染主色浅底（与抽屉主对话行同口径） */
@Composable
private fun AgentCard(agent: Agent, selected: Boolean, onClick: () -> Unit) {
    Card(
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
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick),
    ) {
        Row(Modifier.padding(Spacing.md), verticalAlignment = Alignment.CenterVertically) {
            com.poachedegg.agentmate.ui.components.AgentAvatar(
                avatarUrl = agent.avatarUrl,
                themeColorHex = agent.themeColor,
                size = 40.dp,
            )
            Column(Modifier.weight(1f).padding(start = Spacing.md)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    text = agent.name,
                    style = MaterialTheme.typography.titleSmall,
                    modifier = Modifier.weight(1f),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (agent.isBuiltin) {
                    AssistChip(
                        onClick = onClick,
                        label = { Text(stringResource(R.string.agents_badge_builtin)) },
                    )
                }
                // 熟悉度徽标（右上角）：独立加载、失败静默，不阻塞列表
                AgentFamiliarityBadge(agentId = agent.id)
            }
            if (agent.description.isNotBlank()) {
                Spacer(Modifier.height(Spacing.xs))
                Text(
                    text = agent.description,
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            }
        }
    }
}
