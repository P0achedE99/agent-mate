package com.poachedegg.agentmate.ui.tasks

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.width
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.RocketLaunch
import androidx.compose.material3.SnackbarHostState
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
 * 自主任务列表 + 详情双栏（展开宽度 ≥ 840dp，2026-11-29 大屏布局）。
 * 左栏整页复用 AgentTasksScreen（页签 / 下拉刷新 / 轮询 / 新建表单），点选只
 * 换选中不导航——左栏滚动位置因此保留；右栏挂选中任务的详情页
 * （AgentTaskDetailScreen 原样复用，含 progress 事件与轮询），未选中时给引导
 * 占位。两个落点共用本容器：
 * - 任务列表路由：初始不选中（右栏占位）；
 * - 任务详情路由（通知深链等入口直进）：初始选中路由参数对应的任务，
 *   左栏自动高亮。列表页「新建成功进详情」的一次性信号在双栏形态下同样
 *   只切换选中，不压栈。
 * 选中态经 rememberSaveable 持久化，旋转 / 折叠开合（Activity 不重建）以及
 * 进程重建后选中项都不丢。
 */

/** 左栏（列表）固定宽度：与智能体双栏一致，右栏占剩余宽度 */
private val TaskListPaneWidth = 360.dp

/** ListDetailSelection 的 rememberSaveable 存取（data class 非 Parcelable，按字段拆存） */
private val TaskListDetailSelectionSaver = listSaver<ListDetailSelection, String?>(
    save = { listOf(it.selectedId) },
    restore = { ListDetailSelection(selectedId = it[0]) },
)

@Composable
fun AgentTaskListDetailPane(
    snackbar: SnackbarHostState,
    /** 详情路由直进时的选中项（路由参数）；列表路由传 null（右栏占位） */
    initialSelectedTaskId: String?,
    /** paused(confirm) 的「回到发起对话」入口：列表卡与右栏详情共用 */
    onOpenConversation: (String) -> Unit,
    /** 新建表单里「去编辑页打开允许派发」 */
    onGoAgentEditor: () -> Unit,
    onOpenDrawer: () -> Unit,
) {
    var selection by rememberSaveable(stateSaver = TaskListDetailSelectionSaver) {
        mutableStateOf(ListDetailSelection.fromRoute(initialSelectedTaskId))
    }

    Row(modifier = Modifier.fillMaxSize()) {
        // 左栏：任务列表整页复用，「点卡片进详情」与「新建成功进详情」都只换选中
        Box(modifier = Modifier.width(TaskListPaneWidth)) {
            AgentTasksScreen(
                snackbar = snackbar,
                onOpenDrawer = onOpenDrawer,
                onOpenTask = { taskId -> selection = selection.select(taskId) },
                onGoAgentEditor = onGoAgentEditor,
                onOpenConversation = onOpenConversation,
                selectedTaskId = selection.selectedId,
            )
        }
        VerticalDivider()
        // 右栏：选中任务详情；未选中给引导占位。删除 / 右栏返回都清空选中回占位
        // （单栏整页形态里这两个动作是弹栈，双栏形态没有页面可弹）
        Box(modifier = Modifier.weight(1f)) {
            val selectedTaskId = selection.selectedId
            if (selectedTaskId == null) {
                EmptyView(
                    text = stringResource(R.string.list_detail_task_placeholder),
                    icon = Icons.Outlined.RocketLaunch,
                )
            } else {
                AgentTaskDetailScreen(
                    snackbar = snackbar,
                    onBack = { selection = selection.clear() },
                    onOpenConversation = onOpenConversation,
                    paneTaskId = selectedTaskId,
                )
            }
        }
    }
}
