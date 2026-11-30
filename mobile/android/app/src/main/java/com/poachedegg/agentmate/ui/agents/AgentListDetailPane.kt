package com.poachedegg.agentmate.ui.agents

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.width
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.SmartToy
import androidx.compose.material3.VerticalDivider
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.listSaver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.layout.ListDetailSelection

/**
 * 智能体列表 + 详情双栏（展开宽度 ≥ 840dp，2026-11-29 大屏布局）。
 * 左栏整页复用 AgentsScreen（页头 / 新建 FAB / 渠道引导 / 分组列表），点选只
 * 换选中不导航——左栏滚动位置因此保留；右栏挂选中项的详情页（AgentDetailScreen
 * 原样复用），未选中时给引导占位。两个落点共用本容器：
 * - 智能体列表路由：初始不选中（右栏占位）；
 * - 智能体详情路由（通知 / 统计页等入口直进）：初始选中路由参数对应的智能体，
 *   左栏自动高亮，无需再点一次。
 * 选中态经 rememberSaveable 持久化，旋转 / 折叠开合（Activity 不重建）以及
 * 进程重建后选中项都不丢。
 */

/** 左栏（列表）固定宽度：Material 规范的列表栏宽度，右栏占剩余宽度 */
private val AgentListPaneWidth = 360.dp

/** ListDetailSelection 的 rememberSaveable 存取（data class 非 Parcelable，按字段拆存） */
private val AgentListDetailSelectionSaver = listSaver<ListDetailSelection, String?>(
    save = { listOf(it.selectedId) },
    restore = { ListDetailSelection(selectedId = it[0]) },
)

@Composable
fun AgentListDetailPane(
    /** 详情路由直进时的选中项（路由参数）；列表路由传 null（右栏占位） */
    initialSelectedAgentId: String?,
    onEditAgent: (String) -> Unit,
    onCloned: (String) -> Unit,
    onCreateAgent: () -> Unit,
    onGoProviders: () -> Unit,
    onOpenDrawer: () -> Unit,
) {
    var selection by rememberSaveable(stateSaver = AgentListDetailSelectionSaver) {
        mutableStateOf(ListDetailSelection.fromRoute(initialSelectedAgentId))
    }

    Row(modifier = Modifier.fillMaxSize()) {
        // 左栏：智能体列表整页复用，点选只换选中（不导航，滚动位置保留）
        Box(modifier = Modifier.width(AgentListPaneWidth)) {
            AgentsScreen(
                onOpenAgent = { agentId -> selection = selection.select(agentId) },
                onCreateAgent = onCreateAgent,
                onGoProviders = onGoProviders,
                selectedAgentId = selection.selectedId,
                topLevel = true,
                onOpenDrawer = onOpenDrawer,
            )
        }
        VerticalDivider()
        // 右栏：选中项详情；未选中给引导占位。删除 / 右栏返回都清空选中回占位
        // （单栏整页形态里这两个动作是弹栈，双栏形态没有页面可弹）
        Box(modifier = Modifier.weight(1f)) {
            val selectedAgentId = selection.selectedId
            if (selectedAgentId == null) {
                EmptyView(
                    text = stringResource(R.string.list_detail_agent_placeholder),
                    icon = Icons.Outlined.SmartToy,
                )
            } else {
                AgentDetailScreen(
                    onBack = { selection = selection.clear() },
                    onEdit = onEditAgent,
                    onCloned = onCloned,
                    onDeleted = { selection = selection.clear() },
                    paneAgentId = selectedAgentId,
                )
            }
        }
    }
}
