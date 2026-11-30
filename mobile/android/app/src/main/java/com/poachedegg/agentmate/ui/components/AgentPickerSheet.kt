package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Agent
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 智能体选择抽屉：新建会话（会话列表右上角）与会话内切换智能体（对话页）
 * 共用这一个组件。空列表时给出引导文案。
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AgentPickerSheet(
    visible: Boolean,
    agents: List<Agent>,
    loading: Boolean,
    title: String,
    onSelect: (Agent) -> Unit,
    onDismiss: () -> Unit,
) {
    if (!visible) return
    // 直接全展开：列表较长时默认半展开还要再上拖一次
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(Modifier.padding(horizontal = Spacing.xl)) {
            Text(
                text = title,
                style = MaterialTheme.typography.titleMedium,
                modifier = Modifier.padding(bottom = Spacing.sm),
            )
            if (loading && agents.isEmpty()) {
                Text(
                    text = stringResource(R.string.common_loading),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(vertical = Spacing.xl),
                )
            } else if (agents.isEmpty()) {
                Text(
                    text = stringResource(R.string.session_create_empty),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(vertical = Spacing.xl),
                )
            } else {
                LazyColumn(Modifier.padding(bottom = Spacing.xxl)) {
                    items(agents, key = { it.id }) { agent ->
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            modifier = Modifier
                                .fillMaxWidth()
                                .clickable { onSelect(agent) }
                                .padding(vertical = Spacing.sm),
                        ) {
                            com.poachedegg.agentmate.ui.components.AgentAvatar(
                                avatarUrl = agent.avatarUrl,
                                themeColorHex = agent.themeColor,
                                size = 36.dp,
                                modifier = Modifier.padding(end = Spacing.sm),
                            )
                            Column(Modifier.weight(1f)) {
                                Text(
                                    text = agent.name,
                                    style = MaterialTheme.typography.titleSmall,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                if (agent.description.isNotBlank()) {
                                    Text(
                                        text = agent.description,
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                }
                            }
                            if (agent.isBuiltin) {
                                Text(
                                    text = stringResource(R.string.agents_badge_builtin),
                                    style = MaterialTheme.typography.labelSmall,
                                    color = MaterialTheme.colorScheme.primary,
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}
