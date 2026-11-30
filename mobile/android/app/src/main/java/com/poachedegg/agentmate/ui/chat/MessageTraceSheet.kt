package com.poachedegg.agentmate.ui.chat

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.MessageTraceDto
import com.poachedegg.agentmate.data.remote.dto.MessageTraceToolCallDto
import com.poachedegg.agentmate.ui.components.toolLabel
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 运行轨迹底部弹层（调试模式）：展示一次生成的过程记录——顶部汇总（状态徽标、
 * 轮数 / token / 耗时 / 费用）、逐轮模型调用与工具入参出参、「发给模型的上下文」
 * 折叠区（提示词分段占比、历史回放统计、诊断事件、注入的记忆 / 知识 / 技能包、
 * 最终系统提示词全文）。数据已由 ViewModel 取好并按消息缓存，本组件只负责呈现。
 * ModalBottomSheet 自带返回键处理：弹层打开时返回键只关弹层，不影响对话页。
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun MessageTraceSheet(
    state: MessageTraceUiState,
    onDismiss: () -> Unit,
    onRetry: () -> Unit,
) {
    if (state.messageId == null) return
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(
            Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl),
        ) {
            Text(
                text = stringResource(R.string.chat_trace_toggle),
                style = MaterialTheme.typography.titleMedium,
            )
            Spacer(Modifier.height(Spacing.sm))
            HorizontalDivider()

            when {
                state.loading -> TraceLoading()
                // 生成当时调试模式没开 / 未记录 / 消息不可见：后端一律 404
                state.notFound -> TraceNotFound()
                state.error != null -> TraceLoadError(state.error, onRetry)
                state.trace != null -> TraceContent(state.trace)
            }
            Spacer(Modifier.height(Spacing.xxl))
        }
    }
}

@Composable
private fun TraceLoading() {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier.padding(vertical = Spacing.lg),
    ) {
        CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
        Spacer(Modifier.width(Spacing.sm))
        Text(
            text = stringResource(R.string.common_loading),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Composable
private fun TraceNotFound() {
    Text(
        text = stringResource(R.string.chat_trace_not_found),
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.padding(vertical = Spacing.lg),
    )
}

@Composable
private fun TraceLoadError(error: String?, onRetry: () -> Unit) {
    Column(Modifier.padding(vertical = Spacing.lg)) {
        Text(
            // 后端中文说明为空时退回通用失败文案
            text = error?.takeIf { it.isNotBlank() }
                ?: stringResource(R.string.chat_trace_load_failed),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.error,
        )
        Spacer(Modifier.height(Spacing.sm))
        Button(onClick = onRetry, shape = RoundedCornerShape(Radii.control)) {
            Text(stringResource(R.string.common_retry))
        }
    }
}

@Composable
private fun TraceContent(trace: MessageTraceDto) {
    val totals = trace.trace.totals

    // 顶部摘要：状态徽标 + 轮数 / token / 耗时（+ 费用，非空时）
    TraceSummary(trace)

    // 失败原因（final_status 为 failed 时带中文说明）
    if (totals.finalStatus == "failed" && !totals.error.isNullOrBlank()) {
        Spacer(Modifier.height(Spacing.xs))
        Text(
            text = stringResource(R.string.chat_trace_error_label) + "：" + totals.error,
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.error,
        )
    }

    // 逐轮时间线
    Spacer(Modifier.height(Spacing.md))
    Text(
        text = stringResource(R.string.chat_trace_rounds_title),
        style = MaterialTheme.typography.labelMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
    if (trace.trace.rounds.isEmpty()) {
        Spacer(Modifier.height(Spacing.xs))
        Text(
            text = stringResource(R.string.chat_trace_empty_rounds),
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
    trace.trace.rounds.forEach { round ->
        Spacer(Modifier.height(Spacing.sm))
        TraceRoundCard(round)
    }

    // 发给模型的上下文（默认折叠）
    Spacer(Modifier.height(Spacing.md))
    TraceContextSection(trace)
}

/** 顶部摘要：状态徽标 + 汇总数字 + 费用（cost 非空才显示金额） */
@Composable
private fun TraceSummary(trace: MessageTraceDto) {
    val totals = trace.trace.totals
    Spacer(Modifier.height(Spacing.sm))
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .fillMaxWidth()
            .padding(top = Spacing.sm),
    ) {
        val badgeRes = traceFinalStatusLabelRes(totals.finalStatus)
        if (badgeRes != null) {
            TraceStatusBadge(
                label = stringResource(badgeRes),
                tone = when (totals.finalStatus) {
                    "completed" -> TraceBadgeTone.PRIMARY
                    "stopped" -> TraceBadgeTone.TERTIARY
                    else -> TraceBadgeTone.ERROR
                },
            )
            Spacer(Modifier.width(Spacing.sm))
        }
        Text(
            text = stringResource(
                R.string.chat_trace_summary_stats,
                totals.rounds,
                totals.inputTokens,
                totals.outputTokens,
                formatTraceSeconds(totals.durationMs),
            ),
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
    // 费用：后端生成时对不上实际金额为 null，此时不显示
    totals.cost?.let {
        Spacer(Modifier.height(Spacing.xxs))
        Text(
            text = costDisplayText(it),
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

/** 徽标配色的语义归类：完成用主色、已停止用第三色、失败用错误色（全部取自主题） */
internal enum class TraceBadgeTone { PRIMARY, TERTIARY, ERROR }

@Composable
private fun TraceStatusBadge(label: String, tone: TraceBadgeTone) {
    val color = when (tone) {
        TraceBadgeTone.PRIMARY -> MaterialTheme.colorScheme.primary
        TraceBadgeTone.TERTIARY -> MaterialTheme.colorScheme.tertiary
        TraceBadgeTone.ERROR -> MaterialTheme.colorScheme.error
    }
    Surface(
        shape = RoundedCornerShape(50),
        color = color.copy(alpha = 0.1f),
        border = BorderStroke(1.dp, color.copy(alpha = 0.4f)),
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            color = color,
            fontWeight = FontWeight.Medium,
            modifier = Modifier.padding(horizontal = Spacing.sm, vertical = 2.dp),
        )
    }
}

/** 一轮模型调用：轮次 / 模型 / 结束原因 / 耗时 / token，及其工具调用列表 */
@Composable
private fun TraceRoundCard(round: com.poachedegg.agentmate.data.remote.dto.MessageTraceRoundDto) {
    Surface(
        shape = RoundedCornerShape(Radii.card),
        color = MaterialTheme.colorScheme.surfaceContainer,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(
                    text = stringResource(R.string.chat_trace_round_label, round.round),
                    style = MaterialTheme.typography.titleSmall,
                )
                Spacer(Modifier.width(Spacing.sm))
                Text(
                    text = round.model,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Spacer(Modifier.height(Spacing.xxs))
            // 结束原因与耗时：独立一行，避免窄屏溢出
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier.fillMaxWidth(),
            ) {
                val reasonRes = traceFinishReasonLabelRes(round.finishReason)
                if (reasonRes != null) {
                    TraceStatusBadge(label = stringResource(reasonRes), tone = TraceBadgeTone.TERTIARY)
                    Spacer(Modifier.width(Spacing.sm))
                } else {
                    // 契约枚举外的结束原因原样展示
                    Text(
                        text = round.finishReason,
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Spacer(Modifier.width(Spacing.sm))
                }
                Text(
                    text = stringResource(R.string.chat_trace_duration_ms, round.durationMs),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Spacer(Modifier.height(Spacing.xxs))
            val tokenLine = stringResource(
                R.string.chat_trace_round_tokens,
                round.inputTokens,
                round.outputTokens,
            )
            Text(
                text = if (round.cost != null) tokenLine + " · " + costDisplayText(round.cost) else tokenLine,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )

            round.toolCalls.forEach { call ->
                Spacer(Modifier.height(Spacing.sm))
                TraceToolCallCard(call)
            }
        }
    }
}

/** 一次工具调用：中文名（未知原样）+ 成败（跳过标「未执行」）+ 耗时 + 入参与结果 */
@Composable
private fun TraceToolCallCard(call: MessageTraceToolCallDto) {
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surface,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.sm)) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(
                    text = toolLabel(call.toolName),
                    style = MaterialTheme.typography.titleSmall,
                )
                Spacer(Modifier.width(Spacing.sm))
                val statusRes = traceToolStatusLabelRes(call.skipped, call.success)
                TraceStatusBadge(
                    label = stringResource(statusRes),
                    tone = when {
                        call.skipped -> TraceBadgeTone.TERTIARY
                        call.success -> TraceBadgeTone.PRIMARY
                        else -> TraceBadgeTone.ERROR
                    },
                )
                Spacer(Modifier.width(Spacing.sm))
                Text(
                    text = stringResource(R.string.chat_trace_duration_ms, call.durationMs),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            if (call.resultTruncated) {
                Spacer(Modifier.height(Spacing.xxs))
                Text(
                    text = stringResource(R.string.chat_trace_result_truncated),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }

            // 入参：JSON 代码块，默认折叠可展开，横向可滚
            var argsOpen by rememberSaveable(call.callId) { mutableStateOf(false) }
            Spacer(Modifier.height(Spacing.xs))
            TraceToggleRow(
                label = stringResource(R.string.chat_trace_args_label),
                expanded = argsOpen,
                onToggle = { argsOpen = !argsOpen },
            )
            if (argsOpen) {
                Spacer(Modifier.height(Spacing.xxs))
                TraceCodeBlock(text = formatTraceArguments(call.arguments))
            }

            // 结果：等宽字体，默认限高可展开，横向可滚
            if (call.result.isNotEmpty()) {
                var resultOpen by rememberSaveable("r-" + call.callId) { mutableStateOf(false) }
                Spacer(Modifier.height(Spacing.xs))
                TraceToggleRow(
                    label = stringResource(R.string.chat_trace_result_label),
                    expanded = resultOpen,
                    onToggle = { resultOpen = !resultOpen },
                )
                Spacer(Modifier.height(Spacing.xxs))
                TraceCodeBlock(
                    text = call.result,
                    maxHeightDp = if (resultOpen) 320 else 96,
                )
            }
        }
    }
}

/**
 * 入参 / 结果 / 上下文的展开收起开关行：用紧凑的可点击文本，不用 Button——
 * MaterialButton 的最小高度约束（40dp）会让折叠态留出一块空白内容框，
 * 折叠态必须只占标签那一行的高度。
 */
@Composable
private fun TraceToggleRow(label: String, expanded: Boolean, onToggle: () -> Unit) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .clip(RoundedCornerShape(Radii.control))
            .clickable(onClick = onToggle)
            .padding(vertical = Spacing.xxs),
    ) {
        Text(
            text = label + " " + stringResource(
                if (expanded) R.string.chat_trace_collapse else R.string.chat_trace_expand,
            ),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

/** 等宽代码块：纵向限高（展开后更高）、两个方向都可滚动，深浅主题下都走表面色 */
@Composable
private fun TraceCodeBlock(text: String, maxHeightDp: Int = 160) {
    Box(
        Modifier
            .fillMaxWidth()
            .heightIn(max = maxHeightDp.dp)
            .verticalScroll(rememberScrollState())
            .clip(RoundedCornerShape(Radii.control))
            .background(MaterialTheme.colorScheme.surfaceContainerHighest)
            .padding(Spacing.sm),
    ) {
        Text(
            text = text,
            style = MaterialTheme.typography.labelSmall,
            fontFamily = FontFamily.Monospace,
            modifier = Modifier.horizontalScroll(rememberScrollState()),
        )
    }
}

/** 「发给模型的上下文」折叠区：分段占比、历史回放、诊断事件、记忆 / 知识 / 技能包、最终系统提示词 */
@Composable
private fun TraceContextSection(trace: MessageTraceDto) {
    val context = trace.trace.context
    var contextOpen by rememberSaveable { mutableStateOf(false) }

    Surface(
        shape = RoundedCornerShape(Radii.card),
        color = MaterialTheme.colorScheme.surfaceContainer,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            TraceToggleRow(
                label = stringResource(R.string.chat_trace_context_title),
                expanded = contextOpen,
                onToggle = { contextOpen = !contextOpen },
            )

            if (contextOpen) {
                Spacer(Modifier.height(Spacing.sm))

                // 提示词分段占比条（按 chars 简单比例）
                if (context.systemPromptSegments.isNotEmpty()) {
                    TraceSectionTitle(R.string.chat_trace_segments_title)
                    val totalChars = context.systemPromptSegments.sumOf { it.chars }
                    context.systemPromptSegments.forEach { segment ->
                        val percent = traceSegmentWidthPercent(segment.chars, totalChars)
                        Spacer(Modifier.height(Spacing.xxs))
                        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.fillMaxWidth()) {
                            Text(
                                text = segment.name,
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                modifier = Modifier.weight(1f),
                            )
                            Text(
                                text = stringResource(R.string.chat_trace_segment_chars, segment.chars),
                                style = MaterialTheme.typography.labelSmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                        Spacer(Modifier.height(2.dp))
                        Box(
                            Modifier
                                .fillMaxWidth()
                                .height(6.dp)
                                .clip(RoundedCornerShape(3.dp))
                                .background(MaterialTheme.colorScheme.surfaceVariant),
                        ) {
                            if (percent > 0) {
                                Box(
                                    Modifier
                                        .fillMaxWidth(percent / 100f)
                                        .height(6.dp)
                                        .clip(RoundedCornerShape(3.dp))
                                        .background(MaterialTheme.colorScheme.primary),
                                )
                            }
                        }
                    }
                }

                // 历史回放统计
                Spacer(Modifier.height(Spacing.sm))
                TraceSectionTitle(R.string.chat_trace_history_title)
                Spacer(Modifier.height(Spacing.xxs))
                val history = context.history
                Text(
                    text = stringResource(
                        R.string.chat_trace_history_line,
                        history.replayedMessages,
                        history.estimatedTokens,
                        history.trimmedMessages,
                    ) + " · " + stringResource(
                        if (history.summaryUsed) {
                            R.string.chat_trace_summary_used
                        } else {
                            R.string.chat_trace_summary_not_used
                        },
                    ),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )

                // 诊断事件（detail 是中文说明，原样展示）
                if (context.events.isNotEmpty()) {
                    Spacer(Modifier.height(Spacing.sm))
                    TraceSectionTitle(R.string.chat_trace_events_title)
                    context.events.forEach { event ->
                        Spacer(Modifier.height(Spacing.xxs))
                        Text(
                            text = event.name + " · " + event.detail,
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }

                // 注入的记忆预览
                if (context.memories.isNotEmpty()) {
                    Spacer(Modifier.height(Spacing.sm))
                    TraceSectionTitle(R.string.chat_trace_memories_title)
                    context.memories.forEach { memory ->
                        Spacer(Modifier.height(Spacing.xxs))
                        Text(
                            text = memory.type + " · " + memory.preview,
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }

                // 命中的知识分块（带相似度）
                if (context.knowledgeChunks.isNotEmpty()) {
                    Spacer(Modifier.height(Spacing.sm))
                    TraceSectionTitle(R.string.chat_trace_knowledge_title)
                    context.knowledgeChunks.forEach { chunk ->
                        Spacer(Modifier.height(Spacing.xxs))
                        val scoreText = chunk.score?.let { score ->
                            stringResource(R.string.chat_trace_chunk_score, score.toString()) + " "
                        }.orEmpty()
                        Text(
                            text = scoreText + chunk.preview,
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }

                // 技能包名
                if (context.skills.isNotEmpty()) {
                    Spacer(Modifier.height(Spacing.sm))
                    TraceSectionTitle(R.string.chat_trace_skills_title)
                    context.skills.forEach { skill ->
                        Spacer(Modifier.height(Spacing.xxs))
                        Text(
                            text = skill.name,
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }

                // 最终系统提示词全文：默认折叠，展开后限高可滚
                var syspromptOpen by rememberSaveable { mutableStateOf(false) }
                Spacer(Modifier.height(Spacing.sm))
                TraceToggleRow(
                    label = stringResource(R.string.chat_trace_sysprompt_title),
                    expanded = syspromptOpen,
                    onToggle = { syspromptOpen = !syspromptOpen },
                )
                if (syspromptOpen && context.systemPrompt.isNotEmpty()) {
                    Spacer(Modifier.height(Spacing.xxs))
                    TraceCodeBlock(text = context.systemPrompt, maxHeightDp = 240)
                }
            }
        }
    }
}

/** 折叠区内的小节标题 */
@Composable
private fun TraceSectionTitle(@androidx.annotation.StringRes res: Int) {
    Text(
        text = stringResource(res),
        style = MaterialTheme.typography.titleSmall,
    )
}
