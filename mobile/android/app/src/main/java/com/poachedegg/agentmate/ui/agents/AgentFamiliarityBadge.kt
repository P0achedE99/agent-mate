package com.poachedegg.agentmate.ui.agents

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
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
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 熟悉度小徽标（智能体列表卡片右上角）：等级名 + 分数，让用户一眼看到哪个
 * 智能体最懂自己。每个徽标按 agentId 分 key 独立加载自己的数据，不阻塞
 * 列表本身；加载中与失败都静默不显示（失败常见于该智能体暂不可查，
 * 不值得打扰用户）。与网站端 AgentFamiliarityBadge 同一行为。
 */
@Composable
fun AgentFamiliarityBadge(
    agentId: String,
    viewModel: AgentFamiliarityViewModel = hiltViewModel(key = "agent-familiarity-badge-$agentId"),
) {
    LaunchedEffect(viewModel, agentId) { viewModel.bind(agentId) }
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    // 静默：徽标是锦上添花的信息，加载不出就当没有
    val data = state.data ?: return

    Surface(
        shape = RoundedCornerShape(50),
        color = MaterialTheme.colorScheme.surface,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(horizontal = Spacing.sm, vertical = 2.dp),
        ) {
            Text(
                text = stringResource(familiarityLevelRes(data.level)),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = data.score.toString(),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(start = Spacing.xxs),
            )
        }
    }
}
