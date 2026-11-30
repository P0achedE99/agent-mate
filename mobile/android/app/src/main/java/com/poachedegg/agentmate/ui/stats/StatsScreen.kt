package com.poachedegg.agentmate.ui.stats

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.UsageDayTrend
import com.poachedegg.agentmate.model.UsageModelCount
import com.poachedegg.agentmate.model.UsageProfile
import com.poachedegg.agentmate.model.UsageSummary
import com.poachedegg.agentmate.model.UsageTopAgent
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlin.math.roundToInt

/**
 * 统计页（用量与使用画像）：顶部时间范围切换（最近 7 / 30 / 90 天，两块数据
 * 共用）、「使用画像」卡片（关键数字、活跃热力图、时段 / 一周分布、常用智能体）
 * 与「用量与费用」卡片（调用次数 / Token / 费用、按天趋势、按渠道 / 业务类型 /
 * 模型）。柱状图用 Canvas 自绘，不引入图表库；热力图用逐格语义节点，
 * 每格有无障碍描述（「日期：N 条消息」）。颜色一律取主题令牌，
 * 深浅模式都靠 colorScheme 的对比度兜底。
 */
@Composable
fun StatsScreen(
    topLevel: Boolean = true,
    onOpenDrawer: () -> Unit = {},
    onOpenAgent: (String) -> Unit = {},
    viewModel: StatsViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val snackbar = remember { SnackbarHostState() }

    Scaffold(snackbarHost = { SnackbarHost(snackbar) }) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState()),
        ) {
            AppTopBar(
                title = stringResource(R.string.nav_stats),
                menu = if (topLevel) onOpenDrawer else null,
            )

            // 时间范围切换：两块数据共用（与网站统计页同一交互）
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = Spacing.md, vertical = Spacing.xs),
                horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
            ) {
                listOf(7, 30, 90).forEach { option ->
                    FilterChip(
                        selected = state.days == option,
                        onClick = { viewModel.selectDays(option) },
                        label = {
                            Text(
                                stringResource(
                                    when (option) {
                                        7 -> R.string.stats_range_7
                                        90 -> R.string.stats_range_90
                                        else -> R.string.stats_range_30
                                    },
                                ),
                            )
                        },
                    )
                }
            }

            when {
                state.loading -> LoadingView(Modifier.fillMaxWidth().height(360.dp))
                state.loadError != null -> ErrorView(
                    message = state.loadError.orEmpty(),
                    modifier = Modifier.fillMaxWidth().height(360.dp),
                    onRetry = viewModel::retry,
                )
                // 空态口径：区间内没有任何消息（画像与用量都无从谈起）
                (state.profile?.userMessages ?: 0) + (state.profile?.assistantMessages ?: 0) == 0 -> EmptyView(
                    text = stringResource(R.string.stats_empty_title),
                    hint = stringResource(R.string.stats_empty_hint),
                )
                else -> {
                    val profile = state.profile
                    val summary = state.summary
                    if (profile != null) {
                        ProfileCard(profile = profile, onOpenAgent = onOpenAgent)
                    }
                    if (summary != null) {
                        Spacer(Modifier.height(Spacing.md))
                        UsageCard(summary = summary)
                    }
                    Spacer(Modifier.height(Spacing.xl))
                }
            }
        }
    }
}

/** 卡片通用壳：主题面板底色 + 16dp 圆角 + 统一内边距 */
@Composable
private fun StatsCard(content: @Composable () -> Unit) {
    Surface(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = Spacing.md),
        shape = RoundedCornerShape(Radii.card),
        color = MaterialTheme.colorScheme.surfaceContainerLow,
    ) {
        Column(modifier = Modifier.padding(Spacing.md)) {
            content()
        }
    }
}

/** 卡片小节标题 */
@Composable
private fun SectionTitle(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.titleSmall,
        color = MaterialTheme.colorScheme.onSurface,
    )
}

/** 关键数字格：标签在上、数值在下（四格 / 三格网格的单元）；weight 由调用方按行传入 */
@Composable
private fun MetricBox(label: String, value: String, modifier: Modifier = Modifier) {
    Box(
        modifier = modifier
            .border(
                width = 1.dp,
                color = MaterialTheme.colorScheme.outlineVariant,
                shape = RoundedCornerShape(Radii.control),
            )
            .padding(Spacing.sm),
    ) {
        Column {
            Text(
                text = label,
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.xs))
            Text(
                text = value,
                style = MaterialTheme.typography.titleMedium,
                color = MaterialTheme.colorScheme.onSurface,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

// ---- 使用画像卡片 ----

@Composable
private fun ProfileCard(profile: UsageProfile, onOpenAgent: (String) -> Unit) {
    StatsCard {
        SectionTitle(stringResource(R.string.stats_profile_title))
        Spacer(Modifier.height(Spacing.sm))

        // 关键数字：2×2 网格（消息数 / 会话数 / 连续活跃 / 最活跃的一天）
        val dayCounts = remember(profile) { profile.heatmap.map { StatsLogic.DayCount(it.date, it.count) } }
        val streak = StatsLogic.streak(dayCounts, profile.endDate)
        val busiest = StatsLogic.busiestDay(dayCounts)
        Row(horizontalArrangement = Arrangement.spacedBy(Spacing.sm)) {
            MetricBox(
                modifier = Modifier.weight(1f),
                label = stringResource(R.string.stats_profile_messages),
                value = StatsLogic.formatInt(profile.userMessages + profile.assistantMessages),
            )
            MetricBox(
                modifier = Modifier.weight(1f),
                label = stringResource(R.string.stats_profile_conversations),
                value = StatsLogic.formatInt(profile.conversations),
            )
        }
        Spacer(Modifier.height(Spacing.sm))
        Row(horizontalArrangement = Arrangement.spacedBy(Spacing.sm)) {
            MetricBox(
                modifier = Modifier.weight(1f),
                label = stringResource(R.string.stats_profile_streak),
                value = stringResource(R.string.stats_profile_streak_value, streak.current),
            )
            MetricBox(
                modifier = Modifier.weight(1f),
                label = stringResource(R.string.stats_profile_busiest),
                value = busiestText(busiest),
            )
        }

        Spacer(Modifier.height(Spacing.lg))
        HeatmapSection(profile)
        Spacer(Modifier.height(Spacing.lg))
        HourBarsSection(profile)
        Spacer(Modifier.height(Spacing.lg))
        WeekdayBarsSection(profile)
        Spacer(Modifier.height(Spacing.lg))
        TopAgentsSection(profile.topAgents, onOpenAgent)
    }
}

/** 最活跃的一天的数值文案：M月D日（N 条）；区间无任何消息时给占位 */
@Composable
private fun busiestText(busiest: StatsLogic.BusiestDay?): String {
    if (busiest == null) {
        return stringResource(R.string.stats_busiest_none)
    }
    val date = monthDayLabel(busiest.date)
    return stringResource(
        R.string.stats_profile_busiest_value,
        date,
        StatsLogic.formatInt(busiest.count),
    )
}

/** 活跃热力图：行 = 周一…周日，列 = 周；格子边长随容器宽自适应，逐格带无障碍描述 */
@Composable
private fun HeatmapSection(profile: UsageProfile) {
    val days = remember(profile) { profile.heatmap.map { StatsLogic.DayCount(it.date, it.count) } }
    val columns = StatsLogic.heatmapColumns(days)
    val summary = StatsLogic.heatmapSummary(days)
    Column {
        Row(verticalAlignment = Alignment.CenterVertically) {
            SectionTitle(stringResource(R.string.stats_heatmap_title))
            Spacer(Modifier.weight(1f))
            Text(
                text = stringResource(
                    R.string.stats_heatmap_summary,
                    summary.activeDays,
                    StatsLogic.formatInt(summary.totalMessages),
                ),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        Spacer(Modifier.height(Spacing.sm))
        BoxWithConstraints {
            val cellSize = StatsLogic.heatmapCellSize(maxWidth.value.roundToInt(), columns.size)
            Row {
                // 行标列（周一 ~ 周日）：右对齐，高度与格子一致
                Column(verticalArrangement = Arrangement.spacedBy(cellSpacing())) {
                    weekdayLabels().forEach { label ->
                        Box(
                            modifier = Modifier.height(cellSize.dp),
                            contentAlignment = Alignment.CenterEnd,
                        ) {
                            Text(
                                text = label,
                                style = MaterialTheme.typography.labelSmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
                Spacer(Modifier.width(cellSpacing()))
                // 按周排列的格子列；尺寸已按容器宽收敛，极端窄屏允许横向滚动兜底
                Row(
                    horizontalArrangement = Arrangement.spacedBy(cellSpacing()),
                    modifier = Modifier.horizontalScroll(rememberScrollState()),
                ) {
                    columns.forEach { column ->
                        Column(verticalArrangement = Arrangement.spacedBy(cellSpacing())) {
                            column.forEach { gridCell ->
                                HeatmapCellBox(cell = gridCell, cellSize = cellSize)
                            }
                        }
                    }
                }
            }
        }
        Spacer(Modifier.height(Spacing.xs))
        Text(
            text = stringResource(R.string.stats_heatmap_range, profile.startDate, profile.endDate),
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

/** 热力图格子间距的 Dp（纯逻辑常量在这里转成单位） */
private fun cellSpacing() = (StatsLogic.HEATMAP_SPACING_DP).dp

/** 一格热力图：0 档（无消息）只留描边空格，其余档位按主题主色分透明度 */
@Composable
private fun HeatmapCellBox(cell: StatsLogic.HeatmapCell?, cellSize: Int) {
    val boxModifier: Modifier = if (cell == null) {
        Modifier
            .size(cellSize.dp)
            .border(
                width = 1.dp,
                color = MaterialTheme.colorScheme.outlineVariant.copy(alpha = 0.4f),
                shape = RoundedCornerShape(2.dp),
            )
    } else {
        val description = stringResource(R.string.stats_heatmap_cell, cell.date, StatsLogic.formatInt(cell.count))
        val alpha = StatsLogic.cellAlpha(cell.level)
        Modifier
            .size(cellSize.dp)
            .semantics { contentDescription = description }
            .then(
                if (alpha > 0f) {
                    Modifier.background(
                        color = MaterialTheme.colorScheme.primary.copy(alpha = alpha),
                        shape = RoundedCornerShape(2.dp),
                    )
                } else {
                    Modifier.border(
                        width = 1.dp,
                        color = MaterialTheme.colorScheme.outlineVariant,
                        shape = RoundedCornerShape(2.dp),
                    )
                },
            )
    }
    Box(modifier = boxModifier)
}

/** 周一 ~ 周日的行标文案（ISO 序 1-7） */
@Composable
private fun weekdayLabels(): List<String> = listOf(
    stringResource(R.string.stats_weekday_1),
    stringResource(R.string.stats_weekday_2),
    stringResource(R.string.stats_weekday_3),
    stringResource(R.string.stats_weekday_4),
    stringResource(R.string.stats_weekday_5),
    stringResource(R.string.stats_weekday_6),
    stringResource(R.string.stats_weekday_7),
)

/**
 * 一天中的活跃时段：24 根柱（Canvas 自绘）+ 独立轴行；刻度按容器宽抽稀，
 * 窄屏只标 0 / 6 / 12 / 18。
 */
@Composable
private fun HourBarsSection(profile: UsageProfile) {
    val counts = remember(profile) { profile.byHour.sortedBy { it.hour }.map { it.count } }
    Column {
        SectionTitle(stringResource(R.string.stats_hours_title))
        Spacer(Modifier.height(Spacing.xs))
        BoxWithConstraints {
            val ticks = StatsLogic.hourTicks(maxWidth.value.roundToInt())
            BarChart(
                values = counts,
                modifier = Modifier
                    .fillMaxWidth()
                    .height(96.dp),
                barContentDescription = stringResource(R.string.stats_hours_title),
            )
            // 轴行与柱列同宽同分布（每根柱一格），刻度小时居中标注
            Row(modifier = Modifier.fillMaxWidth()) {
                repeat(24) { hour ->
                    Box(modifier = Modifier.weight(1f), contentAlignment = Alignment.Center) {
                        if (hour in ticks) {
                            Text(
                                text = stringResource(R.string.stats_hour_label, hour),
                                style = MaterialTheme.typography.labelSmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                maxLines = 1,
                            )
                        }
                    }
                }
            }
        }
    }
}

/** 一周分布：7 根柱（Canvas 自绘），每根下方固定标注星期 */
@Composable
private fun WeekdayBarsSection(profile: UsageProfile) {
    val counts = remember(profile) {
        val byWeekday = profile.byWeekday.associate { it.weekday to it.count }
        (1..7).map { byWeekday[it] ?: 0 }
    }
    Column {
        SectionTitle(stringResource(R.string.stats_weekdays_title))
        Spacer(Modifier.height(Spacing.xs))
        BarChart(
            values = counts,
            modifier = Modifier
                .fillMaxWidth()
                .height(96.dp),
            barContentDescription = stringResource(R.string.stats_weekdays_title),
        )
        Row(modifier = Modifier.fillMaxWidth()) {
            weekdayLabels().forEach { label ->
                Box(modifier = Modifier.weight(1f), contentAlignment = Alignment.Center) {
                    Text(
                        text = label,
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 1,
                    )
                }
            }
        }
    }
}

/**
 * 通用条形图（Canvas 自绘）：每个值一根柱，高度相对区间最大值；底轨浅色描出
 * 零值位置。整体的无障碍描述挂在画布上（逐柱的具体数值由轴行 / 明细列表承担）。
 */
@Composable
private fun BarChart(
    values: List<Int>,
    modifier: Modifier = Modifier,
    barContentDescription: String,
) {
    val maxOf = values.maxOrNull() ?: 0
    val barColor = MaterialTheme.colorScheme.primary.copy(alpha = 0.7f)
    val trackColor = MaterialTheme.colorScheme.surfaceVariant
    Canvas(
        modifier = modifier.semantics { contentDescription = barContentDescription },
    ) {
        if (values.isEmpty()) return@Canvas
        val gap = 2.dp.toPx()
        val barWidth = (size.width - gap * (values.size - 1)) / values.size
        val radius = CornerRadius(2.dp.toPx(), 2.dp.toPx())
        values.forEachIndexed { index, value ->
            val left = index * (barWidth + gap)
            // 底轨：零值也可见（与网站端「轨道 + 条身」的做法一致）
            drawRoundRect(
                color = trackColor,
                topLeft = Offset(left, 0f),
                size = Size(barWidth, size.height),
                cornerRadius = radius,
            )
            if (value > 0 && maxOf > 0) {
                val barHeight = (value.toDouble() / maxOf * size.height).toFloat()
                drawRoundRect(
                    color = barColor,
                    topLeft = Offset(left, size.height - barHeight),
                    size = Size(barWidth, barHeight),
                    cornerRadius = radius,
                )
            }
        }
    }
}

/** 常用智能体榜单：已知智能体可点进详情；查不到名称的占位行不可点 */
@Composable
private fun TopAgentsSection(agents: List<UsageTopAgent>, onOpenAgent: (String) -> Unit) {
    Column {
        SectionTitle(stringResource(R.string.stats_agents_title))
        Spacer(Modifier.height(Spacing.xs))
        if (agents.isEmpty()) {
            Text(
                text = stringResource(R.string.stats_agents_empty),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = Spacing.md),
            )
            return
        }
        agents.forEach { agent ->
            // 后端对查不到名称的智能体回退固定占位文案（与服务端同一字面量），
            // 已删除的智能体没有详情页，不渲染成链接
            val known = agent.name != UNKNOWN_AGENT_NAME
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .then(
                        if (known) {
                            Modifier.clickable { onOpenAgent(agent.id) }
                        } else {
                            Modifier
                        },
                    )
                    .padding(vertical = Spacing.sm),
            ) {
                Text(
                    text = if (known) agent.name else stringResource(R.string.stats_agent_unknown),
                    style = MaterialTheme.typography.bodyMedium,
                    color = if (known) {
                        MaterialTheme.colorScheme.primary
                    } else {
                        MaterialTheme.colorScheme.onSurfaceVariant
                    },
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                if (agent.isBuiltin) {
                    // 内置智能体标签：描边小胶囊
                    Box(
                        modifier = Modifier
                            .border(
                                width = 1.dp,
                                color = MaterialTheme.colorScheme.outlineVariant,
                                shape = RoundedCornerShape(Radii.control),
                            )
                            .padding(horizontal = Spacing.xs, vertical = 2.dp),
                    ) {
                        Text(
                            text = stringResource(R.string.stats_agent_builtin),
                            style = MaterialTheme.typography.labelSmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    Spacer(Modifier.width(Spacing.sm))
                }
                Text(
                    text = stringResource(
                        R.string.stats_agent_stats,
                        StatsLogic.formatInt(agent.messages),
                        StatsLogic.formatInt(agent.conversations),
                    ),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

// ---- 用量与费用卡片 ----

@Composable
private fun UsageCard(summary: UsageSummary) {
    StatsCard {
        SectionTitle(stringResource(R.string.stats_usage_title))
        Spacer(Modifier.height(Spacing.sm))
        val totalCalls = summary.billedCalls + summary.unbilledCalls
        Row(horizontalArrangement = Arrangement.spacedBy(Spacing.sm)) {
            MetricBox(
                modifier = Modifier.weight(1f),
                label = stringResource(R.string.stats_usage_calls),
                value = StatsLogic.formatInt(totalCalls),
            )
            MetricBox(
                modifier = Modifier.weight(1f),
                label = stringResource(R.string.stats_usage_tokens),
                value = StatsLogic.formatInt(summary.totalInputTokens + summary.totalOutputTokens),
            )
            MetricBox(
                modifier = Modifier.weight(1f),
                label = stringResource(R.string.stats_usage_cost),
                value = stringResource(
                    R.string.stats_usage_cost_value,
                    StatsLogic.formatCost(summary.totalCost),
                ),
            )
        }
        if (summary.unbilledCalls > 0) {
            Spacer(Modifier.height(Spacing.xs))
            Text(
                text = stringResource(R.string.stats_unbilled_hint, summary.unbilledCalls),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }

        Spacer(Modifier.height(Spacing.lg))
        TrendSection(summary.byDay)

        Spacer(Modifier.height(Spacing.lg))
        DimensionSection(
            title = stringResource(R.string.stats_by_provider),
            // 被删渠道的多行「未知渠道」与无 ID 行名称相同：同名合并、次数相加
            rows = StatsLogic
                .mergeProviderRows(summary.byProvider.map { StatsLogic.ProviderUsageRow(it.providerName, it.calls) })
                .map { Triple(it.name, it.calls, totalCalls) },
        )
        Spacer(Modifier.height(Spacing.lg))
        DimensionSection(
            title = stringResource(R.string.stats_by_business_type),
            rows = summary.byBusinessType.map {
                Triple(businessTypeLabel(it.businessType), it.calls, totalCalls)
            },
        )
        Spacer(Modifier.height(Spacing.lg))
        DimensionSection(
            title = stringResource(R.string.stats_by_model),
            rows = summary.byModel.map {
                Triple(modelLabel(it), it.calls, totalCalls)
            },
        )
    }
}

/**
 * 模型维度展示名：有模型名直接用；空名（语音识别、搜索等没有模型的用量）
 * 显示成「未记录模型（业务类型）」，多条无名行才分得清。
 */
@Composable
private fun modelLabel(row: UsageModelCount): String {
    if (!StatsLogic.modelNeedsTypeSuffix(row.model)) return row.model
    return stringResource(R.string.stats_model_unknown_with_type, businessTypeLabel(row.businessType))
}

/** 按天趋势：区间内每天的调用次数（补零序列），首尾日期标注 */
@Composable
private fun TrendSection(days: List<UsageDayTrend>) {
    val counts = remember(days) { days.map { it.calls } }
    Column {
        SectionTitle(stringResource(R.string.stats_trend_title))
        Spacer(Modifier.height(Spacing.xs))
        BarChart(
            values = counts,
            modifier = Modifier
                .fillMaxWidth()
                .height(96.dp),
            barContentDescription = stringResource(R.string.stats_trend_title),
        )
        Row(modifier = Modifier.fillMaxWidth()) {
            Text(
                text = days.firstOrNull()?.let { monthDayLabel(it.date) }.orEmpty(),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.weight(1f))
            Text(
                text = days.lastOrNull()?.let { monthDayLabel(it.date) }.orEmpty(),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

/**
 * 名称 + 次数 + 占比的简单列表（渠道 / 业务类型 / 模型共用）：
 * [rows] 的三元组是（展示名, 次数, 总次数）。
 */
@Composable
private fun DimensionSection(title: String, rows: List<Triple<String, Int, Int>>) {
    Column {
        SectionTitle(title)
        Spacer(Modifier.height(Spacing.xs))
        if (rows.isEmpty()) {
            Text(
                text = stringResource(R.string.stats_no_dimension_data),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(vertical = Spacing.xs),
            )
            return
        }
        rows.forEach { (name, calls, total) ->
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = Spacing.xs),
            ) {
                Text(
                    text = name,
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurface,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                Spacer(Modifier.width(Spacing.sm))
                Text(
                    text = stringResource(R.string.stats_dimension_calls, StatsLogic.formatInt(calls)),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.width(Spacing.sm))
                Text(
                    text = stringResource(R.string.stats_share_value, StatsLogic.percentOf(calls, total)),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

/** 契约业务类型固定清单的展示名（未知值原样兜底） */
@Composable
private fun businessTypeLabel(wire: String): String = when (wire) {
    "chat" -> stringResource(R.string.stats_business_chat)
    "embedding" -> stringResource(R.string.stats_business_embedding)
    "rerank" -> stringResource(R.string.stats_business_rerank)
    "asr" -> stringResource(R.string.stats_business_asr)
    "tts" -> stringResource(R.string.stats_business_tts)
    "search" -> stringResource(R.string.stats_business_search)
    "fetch" -> stringResource(R.string.stats_business_fetch)
    "ocr" -> stringResource(R.string.stats_business_ocr)
    "image_generation" -> stringResource(R.string.stats_business_image_generation)
    "video_generation" -> stringResource(R.string.stats_business_video_generation)
    else -> wire
}

/** YYYY-MM-DD → M月D日（只有区间首尾与最活跃日标注，省空间） */
@Composable
private fun monthDayLabel(iso: String): String {
    val parts = iso.split('-')
    val month = parts.getOrNull(1)?.toIntOrNull() ?: 0
    val day = parts.getOrNull(2)?.toIntOrNull() ?: 0
    return stringResource(R.string.stats_date_md, month, day)
}

/** 后端对查不到名称的智能体的固定回退文案（与服务端 stats 模块同一字面量） */
private const val UNKNOWN_AGENT_NAME = "未知智能体"
