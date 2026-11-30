package com.poachedegg.agentmate.ui.agents

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.ReplyTone
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.toolLabel
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 智能体详情页：内置智能体只读展示并可克隆；我的智能体可编辑与删除。
 * 克隆没有对话渠道时，后端的引导提示原样展示在操作按钮下方。
 * 双栏（展开宽度）右栏形态：[paneAgentId] 非空时本页由双栏容器直接挂载，
 * 没有「agent/{agentId}」路由参数，ViewModel 按选中 id 分 key 创建并经
 * bind 注入——路由形态与双栏形态共用同一套界面与逻辑。
 */
@Composable
fun AgentDetailScreen(
    onBack: () -> Unit,
    onEdit: (agentId: String) -> Unit,
    onCloned: (agentId: String) -> Unit,
    onDeleted: () -> Unit,
    /** 双栏右栏形态的选中项；路由整页形态为 null（走 SavedStateHandle 参数） */
    paneAgentId: String? = null,
    viewModel: AgentDetailViewModel = hiltViewModel(),
) {
    // 双栏形态按选中 id 分 key 取 VM（每个智能体一份，互不串数据）并绑定加载；
    // 路由形态沿用调用点传入的默认 VM（id 来自路由参数）
    val detailViewModel: AgentDetailViewModel = if (paneAgentId != null) {
        hiltViewModel(key = "agent-pane-$paneAgentId")
    } else {
        viewModel
    }
    LaunchedEffect(detailViewModel, paneAgentId) {
        paneAgentId?.let(detailViewModel::bind)
    }
    val state by detailViewModel.uiState.collectAsStateWithLifecycle()
    var showDeleteConfirm by rememberSaveable { mutableStateOf(false) }

    LaunchedEffect(Unit) {
        detailViewModel.cloned.collect { onCloned(it) }
        detailViewModel.deleted.collect { onDeleted() }
    }

    Scaffold(
        topBar = {
            AppTopBar(
                title = state.agent?.name.orEmpty(),
                onBack = onBack,
            )
        },
    ) { innerPadding ->
        Surface(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
            color = MaterialTheme.colorScheme.surface,
        ) {
            when {
                state.isLoading -> LoadingView()
                state.error != null -> ErrorView(message = state.error.orEmpty(), onRetry = detailViewModel::load)
                else -> {
                    val agent = state.agent ?: return@Surface
                    Column(
                        modifier = Modifier
                            .fillMaxSize()
                            .verticalScroll(rememberScrollState())
                            .padding(horizontal = Spacing.xl, vertical = Spacing.md),
                        verticalArrangement = Arrangement.spacedBy(Spacing.md),
                    ) {
                        // 头像 + 名称
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            com.poachedegg.agentmate.ui.components.AgentAvatar(
                                avatarUrl = agent.avatarUrl,
                                themeColorHex = agent.themeColor,
                                size = 56.dp,
                            )
                            Text(
                                text = agent.name,
                                style = MaterialTheme.typography.titleLarge,
                                modifier = Modifier.padding(start = Spacing.md),
                            )
                        }

                        // 描述
                        if (agent.description.isNotBlank()) {
                            Text(
                                text = agent.description,
                                style = MaterialTheme.typography.bodyLarge,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }

                        // 系统提示词
                        DetailSection(title = stringResource(R.string.agents_field_system_prompt)) {
                            Text(
                                text = agent.systemPrompt.ifBlank { stringResource(R.string.common_unset) },
                                style = MaterialTheme.typography.bodyMedium,
                            )
                        }

                        // 模型配置
                        DetailSection(title = stringResource(R.string.agents_field_model_config)) {
                            Text(
                                text = modelConfigSummary(agent),
                                style = MaterialTheme.typography.bodyMedium,
                            )
                        }

                        // 熟悉度：这个智能体有多了解你（放在语气之前，与网站编辑页同口径）
                        AgentFamiliarityCard(
                            agentId = agent.id,
                            memoryEnabled = agent.memoryEnabled,
                            memoryScope = agent.memoryScope,
                        )

                        // 语气：跟随我的设置 / 自适应 / 具体语气（自定义附描述）
                        DetailSection(title = stringResource(R.string.agents_field_tone)) {
                            Column {
                                Text(
                                    text = stringResource(toneLabelRes(agent.tone)),
                                    style = MaterialTheme.typography.bodyMedium,
                                )
                                if (agent.tone == ReplyTone.CUSTOM &&
                                    agent.toneCustom.isNotBlank()
                                ) {
                                    Text(
                                        text = stringResource(
                                            R.string.agents_tone_custom_value,
                                            agent.toneCustom,
                                        ),
                                        style = MaterialTheme.typography.bodyMedium,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                }
                            }
                        }

                        // 开场白
                        DetailSection(title = stringResource(R.string.agents_field_greeting)) {
                            Text(
                                text = agent.greeting.ifBlank { stringResource(R.string.common_unset) },
                                style = MaterialTheme.typography.bodyMedium,
                            )
                        }

                        // 推荐问题
                        if (agent.suggestedQuestions.isNotEmpty()) {
                            DetailSection(title = stringResource(R.string.agents_field_suggested_questions)) {
                                Column(verticalArrangement = Arrangement.spacedBy(Spacing.xs)) {
                                    agent.suggestedQuestions.forEach { question ->
                                        Text(
                                            text = stringResource(R.string.agents_question_bullet, question),
                                            style = MaterialTheme.typography.bodyMedium,
                                        )
                                    }
                                }
                            }
                        }

                        // 提示词变量（只读展示）
                        if (agent.variables.isNotEmpty()) {
                            DetailSection(title = stringResource(R.string.agent_variables_title)) {
                                Text(
                                    text = agent.variables.joinToString("、"),
                                    style = MaterialTheme.typography.bodyMedium,
                                )
                            }
                        }

                        // 启用的工具
                        DetailSection(title = stringResource(R.string.agents_field_tools)) {
                            Text(
                                text = toolsSummary(agent.enabledTools),
                                style = MaterialTheme.typography.bodyMedium,
                            )
                        }

                        state.actionError?.let { message ->
                            InlineErrorView(message)
                        }

                        // 操作区：内置 → 克隆；我的 → 编辑 + 删除
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(top = Spacing.sm),
                            horizontalArrangement = Arrangement.spacedBy(Spacing.md),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            if (agent.isBuiltin) {
                                Button(
                                    onClick = detailViewModel::clone,
                                    enabled = !state.isWorking,
                                    shape = RoundedCornerShape(Radii.control),
                                    modifier = Modifier.weight(1f),
                                ) {
                                    if (state.isWorking) {
                                        CircularProgressIndicator(modifier = Modifier.size(20.dp), strokeWidth = 2.dp)
                                    } else {
                                        Text(stringResource(R.string.agents_action_clone))
                                    }
                                }
                            } else {
                                Button(
                                    onClick = { onEdit(agent.id) },
                                    enabled = !state.isWorking,
                                    shape = RoundedCornerShape(Radii.control),
                                    modifier = Modifier.weight(1f),
                                ) {
                                    Text(stringResource(R.string.agents_action_edit))
                                }
                                OutlinedButton(
                                    onClick = { showDeleteConfirm = true },
                                    enabled = !state.isWorking,
                                    shape = RoundedCornerShape(Radii.control),
                                    colors = ButtonDefaults.outlinedButtonColors(
                                        contentColor = MaterialTheme.colorScheme.error,
                                    ),
                                    modifier = Modifier.weight(1f),
                                ) {
                                    Text(stringResource(R.string.agents_action_delete))
                                }
                            }
                        }
                        Spacer(Modifier.height(Spacing.lg))
                    }
                }
            }
        }
    }

    if (showDeleteConfirm) {
        AlertDialog(
            onDismissRequest = { showDeleteConfirm = false },
            title = { Text(stringResource(R.string.agents_delete_confirm_title)) },
            text = { Text(stringResource(R.string.agents_delete_confirm_text, state.agent?.name.orEmpty())) },
            confirmButton = {
                TextButton(
                    onClick = {
                        showDeleteConfirm = false
                        detailViewModel.delete()
                    },
                ) {
                    Text(stringResource(R.string.agents_action_delete), color = MaterialTheme.colorScheme.error)
                }
            },
            dismissButton = {
                TextButton(onClick = { showDeleteConfirm = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    // 删除遇到 409：有会话在用。给三个选择：取消 / 连同会话一起删除
    // （「去查看这些会话」依赖会话列表按智能体筛选，现有列表暂不支持，按编排者给的兜底只留两项）
    state.deleteConflictCount?.let { count ->
        AlertDialog(
            onDismissRequest = detailViewModel::dismissDeleteConflict,
            title = { Text(stringResource(R.string.agents_delete_confirm_title)) },
            text = { Text(stringResource(R.string.agents_delete_conflict_text, count)) },
            confirmButton = {
                TextButton(onClick = detailViewModel::confirmForceDelete) {
                    Text(
                        stringResource(R.string.agents_delete_conflict_force),
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            },
            dismissButton = {
                TextButton(onClick = detailViewModel::dismissDeleteConflict) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

@Composable
private fun DetailSection(title: String, content: @Composable () -> Unit) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            Text(
                text = title,
                style = MaterialTheme.typography.titleSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(bottom = Spacing.xs),
            )
            content()
        }
    }
}

/** 模型配置摘要：渠道与模型 ID 是运行时信息，详情页只展示采样参数 */
@Composable
private fun modelConfigSummary(agent: Agent): String {
    val config = agent.modelConfig
    return stringResource(
        R.string.agents_model_config_summary,
        config.temperature,
        config.topP,
        config.maxOutputTokens,
    )
}

/** 语气展示名：null = 跟随我的设置；未知取值在领域层已兜底为 null */
private fun toneLabelRes(tone: ReplyTone?): Int = when (tone) {
    null -> R.string.agents_tone_follow
    ReplyTone.AUTO -> R.string.agents_tone_auto
    ReplyTone.WARM -> R.string.agents_tone_warm
    ReplyTone.PROFESSIONAL -> R.string.agents_tone_professional
    ReplyTone.CONCISE -> R.string.agents_tone_concise
    ReplyTone.PLAYFUL -> R.string.agents_tone_playful
    ReplyTone.GENTLE -> R.string.agents_tone_gentle
    ReplyTone.CUSTOM -> R.string.agents_tone_custom
}

/** 工具标识转可读名称；未知标识（自定义 / MCP 工具）原样展示。映射收口在 ToolLabel，不另维护一份 */
@Composable
private fun toolsSummary(enabledTools: List<String>): String {
    if (enabledTools.isEmpty()) return stringResource(R.string.common_unset)
    // toolLabel 是 composable，不能进 joinToString 的 lambda，用 for 循环逐个解析
    val names = StringBuilder()
    for ((index, tool) in enabledTools.withIndex()) {
        if (index > 0) names.append("、")
        names.append(toolLabel(tool))
    }
    return names.toString()
}
