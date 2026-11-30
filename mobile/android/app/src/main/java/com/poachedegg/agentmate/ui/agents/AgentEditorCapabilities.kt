package com.poachedegg.agentmate.ui.agents

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.selection.toggleable
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.AgentTool
import com.poachedegg.agentmate.model.MemoryScope
import com.poachedegg.agentmate.model.ReplyTone
import com.poachedegg.agentmate.ui.components.AppTopBarSpec
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 智能体编辑页的能力分区（C1–C5 手机侧）：内置 / 自定义 / MCP 工具勾选、
 * 失效引用展示与移除、知识库挂载、记忆与子 agent 开关。
 * 三个清单（自定义工具 / MCP / 知识库）独立加载：失败与空态互不阻塞，
 * 也不影响上方基础字段的编辑。
 */
@Composable
internal fun ToolsSection(
    state: AgentEditorUiState,
    viewModel: AgentEditorViewModel,
) {
    SectionTitle(stringResource(R.string.agents_field_tools))

    // 内置工具：九项固定清单，新建默认勾选六项，编辑按保存的引用回显
    SectionSubtitle(stringResource(R.string.agents_tools_builtin))
    AgentTool.entries.forEach { tool ->
        ToolRow(
            title = stringResource(builtinToolNameRes(tool)),
            description = stringResource(builtinToolDescRes(tool)),
            checked = tool.wire in state.fields.enabledTools,
            onCheckedChange = { checked -> viewModel.onToolToggle(tool.wire, checked) },
        )
    }

    // 自定义工具：custom:<工具ID> 引用
    SectionSubtitle(stringResource(R.string.agents_tools_custom))
    CapabilityListArea(
        state = state.customToolsState,
        itemCount = state.customTools.size,
        emptyHintRes = R.string.agents_tools_custom_empty,
        onRetry = viewModel::retryCustomTools,
    ) {
        state.customTools.forEach { tool ->
            ToolRow(
                title = tool.displayName,
                description = tool.description.ifBlank { null },
                checked = "${com.poachedegg.agentmate.model.CUSTOM_TOOL_PREFIX}${tool.id}" in state.fields.enabledTools,
                onCheckedChange = { checked ->
                    viewModel.onToolToggle(
                        com.poachedegg.agentmate.model.CUSTOM_TOOL_PREFIX + tool.id,
                        checked,
                    )
                },
            )
        }
    }

    // MCP 工具：按服务器分组，mcp:<服务器ID>:<工具名> 引用
    SectionSubtitle(stringResource(R.string.agents_tools_mcp))
    CapabilityListArea(
        state = state.mcpServersState,
        itemCount = state.mcpServers.size,
        emptyHintRes = R.string.agents_tools_mcp_empty,
        onRetry = viewModel::retryMcpServers,
    ) {
        state.mcpServers.forEach { server ->
            Text(
                text = server.name,
                style = MaterialTheme.typography.labelLarge,
                modifier = Modifier.padding(top = Spacing.xs),
            )
            if (server.tools.isEmpty()) {
                Text(
                    text = stringResource(R.string.agents_tools_mcp_server_empty),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            } else {
                server.tools.forEach { tool ->
                    val ref = com.poachedegg.agentmate.model.MCP_TOOL_PREFIX + "${server.id}:${tool.name}"
                    ToolRow(
                        title = tool.name,
                        description = tool.description,
                        checked = ref in state.fields.enabledTools,
                        onCheckedChange = { checked -> viewModel.onToolToggle(ref, checked) },
                    )
                }
            }
        }
    }

    // 失效引用：可见、可手动移除，不自动剔除也不让保存失败
    val staleRefs = state.staleToolRefs
    if (staleRefs.isNotEmpty()) {
        SectionSubtitle(stringResource(R.string.agents_tools_stale_title))
        staleRefs.forEach { ref ->
            StaleToolRow(
                ref = ref,
                onRemove = { viewModel.onStaleToolRemove(ref) },
            )
        }
    }
}

/** 知识库挂载与两个能力开关（记忆 / 子 agent） */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun KnowledgeSection(
    state: AgentEditorUiState,
    viewModel: AgentEditorViewModel,
) {
    SectionTitle(stringResource(R.string.agent_field_knowledge))
    CapabilityListArea(
        state = state.knowledgeBasesState,
        itemCount = state.knowledgeBases.size,
        emptyHintRes = R.string.agent_knowledge_empty,
        onRetry = viewModel::retryKnowledgeBases,
    ) {
        state.knowledgeBases.forEach { kb ->
            ToolRow(
                title = kb.name,
                description = null,
                checked = kb.id in state.fields.knowledgeBaseIds,
                onCheckedChange = { checked -> viewModel.onKnowledgeBaseToggle(kb.id, checked) },
            )
        }
    }

    SwitchRow(
        title = stringResource(R.string.agent_field_memory),
        description = stringResource(R.string.agent_memory_desc),
        checked = state.fields.memoryEnabled,
        onCheckedChange = viewModel::onMemoryEnabledChange,
    )
    // 记忆范围（T1）：全局记忆（共享全局池）/ 独立记忆（只属于自己的池），随保存提交
    SectionSubtitle(stringResource(R.string.agents_memory_scope_title))
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(top = Spacing.xs),
        horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
    ) {
        FilterChip(
            selected = state.fields.memoryScope == MemoryScope.GLOBAL,
            onClick = { viewModel.onMemoryScopeChange(MemoryScope.GLOBAL) },
            label = { Text(stringResource(R.string.agents_memory_scope_global)) },
        )
        FilterChip(
            selected = state.fields.memoryScope == MemoryScope.ISOLATED,
            onClick = { viewModel.onMemoryScopeChange(MemoryScope.ISOLATED) },
            label = { Text(stringResource(R.string.agents_memory_scope_isolated)) },
        )
    }
    Text(
        text = stringResource(R.string.agents_memory_scope_desc),
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.padding(top = Spacing.xxs),
    )
    // 语气：跟随用户偏好（默认）/ 固定语气 / 自定义，优先于用户的对话偏好
    SectionSubtitle(stringResource(R.string.agents_field_tone))
    FlowRow(
        modifier = Modifier
            .fillMaxWidth()
            .padding(top = Spacing.xs),
        horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
    ) {
        // null = 跟随我的设置（三态之一，不在 ReplyTone 枚举里）
        FilterChip(
            selected = state.fields.tone == null,
            onClick = { viewModel.onToneChange(null) },
            label = { Text(stringResource(R.string.agents_tone_follow)) },
        )
        ReplyTone.entries.forEach { tone ->
            FilterChip(
                selected = state.fields.tone == tone,
                onClick = { viewModel.onToneChange(tone) },
                label = { Text(stringResource(agentToneLabelRes(tone))) },
            )
        }
    }
    Text(
        // 一句随取值变化的说明
        text = stringResource(agentToneHintRes(state.fields.tone)),
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.padding(top = Spacing.xxs),
    )
    // 自定义语气描述：只在选中「自定义」时出现（≤ 100 字，保存前本地校验必填）
    if (state.fields.tone == ReplyTone.CUSTOM) {
        OutlinedTextField(
            value = state.fields.toneCustom,
            onValueChange = viewModel::onToneCustomChange,
            label = { Text(stringResource(R.string.agents_tone_custom_label)) },
            placeholder = { Text(stringResource(R.string.agents_tone_custom_placeholder)) },
            isError = state.toneCustomError,
            supportingText = {
                if (state.toneCustomError) {
                    Text(
                        stringResource(R.string.agents_tone_custom_required),
                        color = MaterialTheme.colorScheme.error,
                    )
                } else {
                    Text(stringResource(R.string.chat_prefs_char_counter, state.fields.toneCustom.length))
                }
            },
            modifier = Modifier
                .fillMaxWidth()
                .padding(top = Spacing.xs),
        )
    }
    SwitchRow(
        title = stringResource(R.string.agent_field_subagent),
        description = stringResource(R.string.agent_subagent_desc),
        checked = state.fields.allowSubagent,
        onCheckedChange = viewModel::onAllowSubagentChange,
    )
}

@Composable
private fun SectionSubtitle(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.labelLarge,
        modifier = Modifier.padding(top = Spacing.xs),
    )
}

/** 语气选项名的资源映射（跟随我的设置不在枚举里，由调用方单独处理） */
private fun agentToneLabelRes(tone: ReplyTone): Int = when (tone) {
    ReplyTone.AUTO -> R.string.agents_tone_auto
    ReplyTone.WARM -> R.string.agents_tone_warm
    ReplyTone.PROFESSIONAL -> R.string.agents_tone_professional
    ReplyTone.CONCISE -> R.string.agents_tone_concise
    ReplyTone.PLAYFUL -> R.string.agents_tone_playful
    ReplyTone.GENTLE -> R.string.agents_tone_gentle
    ReplyTone.CUSTOM -> R.string.agents_tone_custom
}

/** 随语气取值变化的一句说明（null = 跟随用户偏好） */
private fun agentToneHintRes(tone: ReplyTone?): Int = when (tone) {
    null -> R.string.agents_tone_hint_follow
    ReplyTone.AUTO -> R.string.agents_tone_hint_auto
    ReplyTone.WARM -> R.string.agents_tone_hint_warm
    ReplyTone.PROFESSIONAL -> R.string.agents_tone_hint_professional
    ReplyTone.CONCISE -> R.string.agents_tone_hint_concise
    ReplyTone.PLAYFUL -> R.string.agents_tone_hint_playful
    ReplyTone.GENTLE -> R.string.agents_tone_hint_gentle
    ReplyTone.CUSTOM -> R.string.agents_tone_hint_custom
}

/** 内置工具名的资源映射：与 ToolLabel 的全局映射同源（中文名只维护一份，详情页共用） */
private fun builtinToolNameRes(tool: AgentTool): Int =
    requireNotNull(com.poachedegg.agentmate.ui.components.toolNameResource(tool.wire)) {
        "内置工具缺少中文名映射：${tool.wire}"
    }

private fun builtinToolDescRes(tool: AgentTool): Int = when (tool) {
    AgentTool.WEB_SEARCH -> R.string.tool_desc_web_search
    AgentTool.FETCH_URL -> R.string.tool_desc_fetch_url
    AgentTool.GET_CURRENT_TIME -> R.string.tool_desc_current_time
    AgentTool.CALCULATOR -> R.string.tool_desc_calculator
    AgentTool.GET_WEATHER -> R.string.tool_desc_weather
    AgentTool.KNOWLEDGE_SEARCH -> R.string.tool_desc_knowledge_search
    AgentTool.IMAGE_GENERATION -> R.string.tool_desc_image_generation
    AgentTool.TODO_MANAGE -> R.string.tool_desc_todo_manage
    AgentTool.EXPENSE_MANAGE -> R.string.tool_desc_expense_manage
}

/**
 * 勾选列表的公共容器：加载中显示进度、失败给「重试」入口、空了给引导文案，
 * 就绪时渲染勾选项。各列表独立失败，不阻塞其它分区。
 */
@Composable
private fun CapabilityListArea(
    state: CapabilityListState,
    itemCount: Int,
    emptyHintRes: Int,
    onRetry: () -> Unit,
    content: @Composable () -> Unit,
) {
    when (state) {
        CapabilityListState.LOADING -> Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
        }
        CapabilityListState.FAILED -> TextButton(
            onClick = onRetry,
            modifier = Modifier.heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp),
        ) {
            Text(stringResource(R.string.agents_list_load_failed))
        }
        CapabilityListState.READY -> {
            if (itemCount == 0) {
                Text(
                    text = stringResource(emptyHintRes),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            } else {
                content()
            }
        }
    }
}

/** 单行勾选项：名称 + 一句说明；整行是唯一可点目标（带 Checkbox 语义） */
@Composable
private fun ToolRow(
    title: String,
    description: String?,
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp)
            .toggleable(
                value = checked,
                role = Role.Checkbox,
                onValueChange = onCheckedChange,
            ),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        // Checkbox 自身 onCheckedChange 置空：避免外层行与勾选框各响应一次、语义重复
        Checkbox(checked = checked, onCheckedChange = null)
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(Spacing.xs),
        ) {
            Text(text = title, style = MaterialTheme.typography.bodyMedium)
            if (description != null) {
                Text(
                    text = description,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

/** 失效引用行：原样显示引用值并标注「已失效」，提供移除按钮 */
@Composable
private fun StaleToolRow(
    ref: String,
    onRemove: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp)
            .padding(vertical = Spacing.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(modifier = Modifier.weight(1f)) {
            Text(text = ref, style = MaterialTheme.typography.bodyMedium)
            Text(
                text = stringResource(R.string.agents_tools_stale_badge),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.error,
            )
        }
        TextButton(onClick = onRemove) {
            Text(stringResource(R.string.agents_tools_stale_remove))
        }
    }
}

/** 开关行：名称 + 一句说明；整行可点（带 Switch 语义），Switch 自身不重复响应 */
@Composable
private fun SwitchRow(
    title: String,
    description: String,
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp)
            .toggleable(
                value = checked,
                role = Role.Switch,
                onValueChange = onCheckedChange,
            ),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(modifier = Modifier.weight(1f)) {
            Text(text = title, style = MaterialTheme.typography.bodyMedium)
            Text(
                text = description,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        Switch(checked = checked, onCheckedChange = null)
    }
}
