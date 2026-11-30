package com.poachedegg.agentmate.ui.chat

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.WarningAmber
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.CONFIRM_WINDOW_MS
import com.poachedegg.agentmate.model.ToolCallConfirmStatus
import com.poachedegg.agentmate.model.ToolCallRecord
import com.poachedegg.agentmate.ui.components.toolLabel
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlinx.coroutines.delay
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement

/**
 * 敏感操作确认卡（F6 / confirm.required）：模型调用被标记为敏感的工具
 * （自定义工具、MCP 服务器的工具）时，服务端先下发 confirm.required 并暂停
 * 等待，用户点「允许一次 / 拒绝」后经确认接口转达，生成才继续。
 *
 * 只展示与提交，卡片本身不执行任何东西；参数与工具名一律纯文本插值，
 * 不解析成富文本。确认态挂在 [ToolCallRecord.confirm] 上（ViewModel 维护），
 * tool.result 到达后确认态被清除、卡片收起成普通过程行。
 */
@Composable
internal fun ToolConfirmCard(
    call: ToolCallRecord,
    onAnswer: (approve: Boolean) -> Unit,
) {
    val confirm = call.confirm ?: return
    // 倒计时：每秒刷新一次当前时刻，按 confirm.required 到达时刻折算剩余窗口
    var nowMs by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(call.callId, confirm.requestedAtMs) {
        while (true) {
            nowMs = System.currentTimeMillis()
            delay(1_000L)
        }
    }
    val pending = confirm.status == ToolCallConfirmStatus.PENDING
    val remainingMs = (confirm.requestedAtMs + CONFIRM_WINDOW_MS - nowMs).coerceAtLeast(0L)
    // 只读卡（旁观接入）没有可靠的起点时刻，倒计时从 5:00 重算会偏长，
    // 所以不显示，避免给出错误的剩余时间；到点只收起按钮，状态由后端超时收口
    val expired = pending && !confirm.readonly && remainingMs <= 0L
    val answerable = pending && !confirm.readonly && !expired

    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerLow,
        border = BorderStroke(
            width = 1.dp,
            color = if (answerable || confirm.submitting) {
                MaterialTheme.colorScheme.error.copy(alpha = 0.4f)
            } else {
                MaterialTheme.colorScheme.outlineVariant
            },
        ),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(horizontal = Spacing.sm, vertical = Spacing.sm)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(
                    imageVector = Icons.Outlined.WarningAmber,
                    contentDescription = null,
                    tint = if (answerable || confirm.submitting) {
                        MaterialTheme.colorScheme.error
                    } else {
                        MaterialTheme.colorScheme.onSurfaceVariant
                    },
                    modifier = Modifier.size(16.dp),
                )
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = stringResource(R.string.chat_confirm_title),
                    style = MaterialTheme.typography.labelLarge,
                )
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = toolLabel(call.toolName),
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                if (answerable) {
                    val totalSeconds = (remainingMs / 1000L).toInt()
                    val seconds = totalSeconds % 60
                    val countdown = "${totalSeconds / 60}:${if (seconds < 10) "0" else ""}$seconds"
                    Text(
                        text = stringResource(R.string.chat_confirm_countdown, countdown),
                        style = MaterialTheme.typography.labelMedium,
                        fontFamily = FontFamily.Monospace,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                } else if (expired) {
                    Text(
                        text = stringResource(R.string.chat_confirm_expired),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            }

            // 风险提示（待确认时）
            if (pending) {
                Spacer(Modifier.height(Spacing.xxs))
                Text(
                    text = stringResource(R.string.chat_confirm_risk_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }

            ConfirmArguments(call.argumentsJson)

            // 提交失败：后端中文说明，按钮保留可重试
            confirm.error?.let { message ->
                Spacer(Modifier.height(Spacing.xxs))
                Text(
                    text = message,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                )
            }

            // 终态与只读提示
            val statusHint = when {
                confirm.status == ToolCallConfirmStatus.ANSWERED && confirm.approved == true ->
                    stringResource(R.string.chat_confirm_allowed)
                confirm.status == ToolCallConfirmStatus.ANSWERED ->
                    stringResource(R.string.chat_confirm_rejected)
                confirm.status == ToolCallConfirmStatus.INVALID ->
                    stringResource(R.string.chat_confirm_invalid)
                confirm.status == ToolCallConfirmStatus.STOPPED ->
                    stringResource(R.string.chat_confirm_stopped)
                confirm.readonly ->
                    stringResource(R.string.chat_confirm_readonly)
                else -> null
            }
            statusHint?.let { hint ->
                Spacer(Modifier.height(Spacing.xxs))
                Text(
                    text = hint,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }

            if (answerable) {
                Spacer(Modifier.height(Spacing.xs))
                Row(
                    horizontalArrangement = Arrangement.End,
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    // 拒绝是次要操作；submitting 时禁用两个按钮防连点（重复回答
                    // 虽有后端 409 兜底，但本地禁用体验更对）
                    TextButton(
                        onClick = { onAnswer(false) },
                        enabled = !confirm.submitting,
                    ) {
                        Text(stringResource(R.string.chat_confirm_reject))
                    }
                    Spacer(Modifier.width(Spacing.xs))
                    Button(
                        onClick = { onAnswer(true) },
                        enabled = !confirm.submitting,
                    ) {
                        Text(stringResource(R.string.chat_confirm_allow))
                    }
                }
            }
        }
    }
}

/** 参数 JSON：等宽纯文本；长参数（超 200 字符或超 6 行）默认折叠到 2 行、可展开 */
@Composable
private fun ConfirmArguments(argumentsJson: String) {
    // 重新格式化成多行缩进仅为可读性（与网站端一致）；解析失败按原文展示。
    // 结果仍然走 Text 纯文本插值，不渲染任何富文本
    val argsText = remember(argumentsJson) { formatArguments(argumentsJson) }
    if (argsText.isEmpty() || argsText == "{}") return
    val long = argsText.length > ARGS_COMPACT_LIMIT ||
        argsText.count { it == '\n' } + 1 > ARGS_MAX_LINES
    var expanded by rememberSaveable(argumentsJson) { mutableStateOf(false) }
    if (long) {
        TextButton(onClick = { expanded = !expanded }) {
            Text(
                text = stringResource(
                    if (expanded) R.string.chat_confirm_args_hide else R.string.chat_confirm_args_show,
                ),
                style = MaterialTheme.typography.labelMedium,
            )
        }
    }
    Text(
        text = argsText,
        style = MaterialTheme.typography.bodySmall.copy(fontFamily = FontFamily.Monospace),
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        // 折叠到 2 行；展开后放开的行数上限要足够容纳长参数
        maxLines = if (long && !expanded) ARGS_COLLAPSED_LINES else Int.MAX_VALUE,
        overflow = TextOverflow.Ellipsis,
    )
}

/** 工具入参 JSON 的展示文本：能解析就缩进重排，空对象返回原文（调用方隐藏） */
private fun formatArguments(argumentsJson: String): String {
    if (argumentsJson.isBlank()) return ""
    return runCatching {
        prettyJson.encodeToString(JsonElement.serializer(), prettyJson.parseToJsonElement(argumentsJson))
    }.getOrDefault(argumentsJson)
}

/** 参数超过约 200 字符默认折叠（与网站端口径一致） */
private const val ARGS_COMPACT_LIMIT = 200

/** 参数行数超过 6 行默认折叠（与网站端口径一致） */
private const val ARGS_MAX_LINES = 6

/** 折叠态保留的行数（与网站端一致） */
private const val ARGS_COLLAPSED_LINES = 2

/** 仅用于参数展示文本的缩进重排 */
private val prettyJson = Json { prettyPrint = true }
