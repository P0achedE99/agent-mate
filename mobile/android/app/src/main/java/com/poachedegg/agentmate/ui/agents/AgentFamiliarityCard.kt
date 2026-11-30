package com.poachedegg.agentmate.ui.agents

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.AutoAwesome
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.FamiliarityLevel
import com.poachedegg.agentmate.model.FamiliarityMetrics
import com.poachedegg.agentmate.model.MemoryScope
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlin.math.min

/**
 * 熟悉度卡片（智能体详情页顶部）：展示这个智能体有多了解当前用户——记忆
 * 本来就在起作用，这里只是把了解程度可视化。左侧进度环显示分数（环色按
 * 等级由浅到深，取主题主色），右侧等级名与一句人话；下方三个小指标与
 * 「让它更懂你」建议。加载失败可重试，从不影响页面其它部分。
 */
@Composable
fun AgentFamiliarityCard(
    agentId: String,
    /** 关了记忆就不提「记得多少事」（后端此时记忆分项也为 0） */
    memoryEnabled: Boolean,
    /** 记得的事按范围取口径：isolated 独立池 / global 全局池 */
    memoryScope: MemoryScope,
    viewModel: AgentFamiliarityViewModel = hiltViewModel(key = "agent-familiarity-card-$agentId"),
) {
    LaunchedEffect(viewModel, agentId) { viewModel.bind(agentId) }
    val state by viewModel.uiState.collectAsStateWithLifecycle()

    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            when {
                state.isLoading -> FamiliaritySkeleton()
                state.error != null -> FamiliarityError(error = state.error.orEmpty(), onRetry = viewModel::load)
                else -> state.data?.let { data ->
                    val levelName = stringResource(familiarityLevelRes(data.level))

                    // 环与等级、说明句
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        FamiliarityRing(score = data.score, level = data.level, levelName = levelName)
                        Column(Modifier.weight(1f).padding(start = Spacing.md)) {
                            Text(
                                text = stringResource(R.string.agents_familiarity_title),
                                style = MaterialTheme.typography.labelSmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            Text(
                                text = levelName,
                                style = MaterialTheme.typography.titleMedium,
                            )
                            Spacer(Modifier.height(Spacing.xxs))
                            Text(
                                text = familiaritySummaryText(data.metrics, memoryEnabled, memoryScope),
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }

                    Spacer(Modifier.height(Spacing.md))

                    // 三个小指标：交流 / 记得的事（按范围取口径）/ 用户画像
                    Row(horizontalArrangement = Arrangement.spacedBy(Spacing.xs)) {
                        FamiliarityMetric(
                            label = stringResource(R.string.agents_familiarity_metric_chat),
                            value = stringResource(
                                R.string.agents_familiarity_chat_value,
                                data.metrics.conversations,
                                data.metrics.messages,
                            ),
                            modifier = Modifier.weight(1f),
                        )
                        FamiliarityMetric(
                            label = stringResource(R.string.agents_familiarity_metric_memory),
                            value = stringResource(
                                familiarityMemoryValueRes(memoryScope),
                                familiarityMemoryCount(data.metrics, memoryScope),
                            ),
                            modifier = Modifier.weight(1f),
                        )
                        FamiliarityMetric(
                            label = stringResource(R.string.agents_familiarity_metric_profile),
                            value = stringResource(
                                if (data.metrics.profileReady) {
                                    R.string.agents_familiarity_profile_ready
                                } else {
                                    R.string.agents_familiarity_profile_missing
                                },
                            ),
                            modifier = Modifier.weight(1f),
                        )
                    }

                    // 建议：tips 非空才出现（本端只展示可操作的句子，不做跳转）
                    if (data.tips.isNotEmpty()) {
                        Spacer(Modifier.height(Spacing.md))
                        HorizontalDivider(color = MaterialTheme.colorScheme.outlineVariant)
                        Spacer(Modifier.height(Spacing.sm))
                        Text(
                            text = stringResource(R.string.agents_familiarity_tips_title),
                            style = MaterialTheme.typography.labelLarge,
                        )
                        Column(Modifier.padding(top = Spacing.xs)) {
                            data.tips.forEach { tip ->
                                Row(
                                    verticalAlignment = Alignment.CenterVertically,
                                    modifier = Modifier.padding(vertical = Spacing.xxs),
                                ) {
                                    Icon(
                                        Icons.Outlined.AutoAwesome,
                                        contentDescription = null,
                                        tint = MaterialTheme.colorScheme.primary,
                                        modifier = Modifier.size(14.dp),
                                    )
                                    Text(
                                        text = stringResource(familiarityTipRes(tip)),
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                        modifier = Modifier.padding(start = Spacing.xs),
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

/** 说明句：片段各自解析后按文案分隔符拼接（中文逗号 / 英文逗号加空格） */
@Composable
private fun familiaritySummaryText(
    metrics: FamiliarityMetrics,
    memoryEnabled: Boolean,
    memoryScope: MemoryScope,
): String {
    val join = stringResource(R.string.agents_familiarity_summary_join)
    // joinToString 的 transform 不是 inline lambda，不能在里面调 stringResource，
    // 先在 Composable 上下文里逐段解析再拼接
    val resolved = familiaritySummaryParts(
        metrics,
        memoryEnabled,
        familiarityMemoryCount(metrics, memoryScope),
    ).map { stringResource(it.resId, *it.args.toTypedArray()) }
    return resolved.joinToString(join)
}

/** 加载骨架：环与两行占位，形状接近内容，避免加载完成时跳动过大 */
@Composable
private fun FamiliaritySkeleton() {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Box(
            Modifier
                .size(FamiliarityRingSize)
                .clip(CircleShape)
                .background(MaterialTheme.colorScheme.surfaceVariant),
        )
        Column(Modifier.weight(1f).padding(start = Spacing.md)) {
            Box(
                Modifier
                    .fillMaxWidth(0.4f)
                    .height(16.dp)
                    .clip(RoundedCornerShape(Radii.control))
                    .background(MaterialTheme.colorScheme.surfaceVariant),
            )
            Spacer(Modifier.height(Spacing.xs))
            Box(
                Modifier
                    .fillMaxWidth()
                    .height(14.dp)
                    .clip(RoundedCornerShape(Radii.control))
                    .background(MaterialTheme.colorScheme.surfaceVariant),
            )
        }
    }
    Spacer(Modifier.height(Spacing.md))
    Row(horizontalArrangement = Arrangement.spacedBy(Spacing.xs)) {
        repeat(3) {
            Box(
                Modifier
                    .weight(1f)
                    .height(52.dp)
                    .clip(RoundedCornerShape(Radii.control))
                    .background(MaterialTheme.colorScheme.surfaceVariant),
            )
        }
    }
}

/** 失败态：后端中文说明 + 重试按钮（不把详情页其它部分顶掉） */
@Composable
private fun FamiliarityError(error: String, onRetry: () -> Unit) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Column(Modifier.weight(1f)) {
            Text(
                text = stringResource(R.string.agents_familiarity_load_failed),
                style = MaterialTheme.typography.labelLarge,
                color = MaterialTheme.colorScheme.error,
            )
            Text(
                text = error,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        TextButton(onClick = onRetry) {
            Text(stringResource(R.string.common_retry))
        }
    }
}

/** 进度环：底圈 + 按分数展开的进度弧（环色 = 主题主色 × 等级 alpha），中心是分数 */
@Composable
private fun FamiliarityRing(score: Int, level: FamiliarityLevel, levelName: String) {
    val trackColor = MaterialTheme.colorScheme.outlineVariant
    val progressColor = MaterialTheme.colorScheme.primary.copy(alpha = familiarityRingAlpha(level))
    val progress = familiarityRingProgress(score)
    // 对读屏是一句话（分数 + 等级），内部图形不加语义
    val aria = stringResource(R.string.agents_familiarity_score_aria, score, levelName)
    Box(
        modifier = Modifier
            .size(FamiliarityRingSize)
            .semantics { contentDescription = aria },
        contentAlignment = Alignment.Center,
    ) {
        Canvas(Modifier.fillMaxSize()) {
            val stroke = Stroke(width = 6.dp.toPx(), cap = StrokeCap.Round)
            val diameter = min(size.width, size.height) - stroke.width
            val topLeft = Offset((size.width - diameter) / 2f, (size.height - diameter) / 2f)
            drawCircle(
                color = trackColor,
                radius = diameter / 2f,
                center = Offset(size.width / 2f, size.height / 2f),
                style = stroke,
            )
            if (progress > 0f) {
                drawArc(
                    color = progressColor,
                    startAngle = -90f,
                    sweepAngle = 360f * progress,
                    useCenter = false,
                    topLeft = topLeft,
                    size = Size(diameter, diameter),
                    style = stroke,
                )
            }
        }
        Text(
            text = score.toString(),
            style = MaterialTheme.typography.titleLarge,
        )
    }
}

/** 一个小指标：标签 + 值（浅底圆角小块，与卡片底色区分） */
@Composable
private fun FamiliarityMetric(label: String, value: String, modifier: Modifier = Modifier) {
    Column(
        modifier = modifier
            .clip(RoundedCornerShape(Radii.control))
            .background(MaterialTheme.colorScheme.surfaceContainerHighest)
            .padding(horizontal = Spacing.sm, vertical = Spacing.xs),
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            maxLines = 1,
        )
        Text(
            text = value,
            style = MaterialTheme.typography.bodySmall,
            maxLines = 2,
        )
    }
}

/** 环的显示尺寸：与网站 72px 的环同尺寸 */
private val FamiliarityRingSize = 72.dp
