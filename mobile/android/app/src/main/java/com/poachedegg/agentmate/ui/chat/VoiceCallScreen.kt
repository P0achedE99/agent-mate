package com.poachedegg.agentmate.ui.chat

import android.content.Context
import android.view.inputmethod.InputMethodManager
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.CallEnd
import androidx.compose.material.icons.filled.VolumeUp
import androidx.compose.material.icons.outlined.Hearing
import androidx.compose.material.icons.outlined.Mic
import androidx.compose.material.icons.outlined.MicOff
import androidx.compose.material.icons.outlined.Psychology
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.media.CallError
import com.poachedegg.agentmate.media.CallHint
import com.poachedegg.agentmate.media.CallPhase
import com.poachedegg.agentmate.media.CallSession
import com.poachedegg.agentmate.media.CallUiState
import com.poachedegg.agentmate.media.MicSensitivity
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlinx.coroutines.delay
import java.util.Locale

/** 耳机提示的展示时长：进通话先看到，随后不再占位 */
private const val HEADPHONE_HINT_MS = 6_000L

/** 通话计时展示：分:秒，补零对齐；ROOT locale 不受系统数字变体影响 */
internal fun formatCallDuration(durationMs: Long): String {
    val totalSeconds = durationMs / 1000
    return String.format(Locale.ROOT, "%02d:%02d", totalSeconds / 60, totalSeconds % 60)
}

/** 状态文案按轮替阶段取资源；ENDED 短暂展示后覆盖层即被宿主摘除 */
internal fun callStatusTextRes(phase: CallPhase): Int = when (phase) {
    CallPhase.LISTENING -> R.string.call_listening
    CallPhase.RECOGNIZING -> R.string.call_recognizing
    CallPhase.THINKING -> R.string.call_thinking
    CallPhase.SPEAKING -> R.string.call_speaking
    CallPhase.ENDED -> R.string.call_ended
}

/** 居中大圆钮的图标随阶段轮替（聆听麦克风 / 思考 / 播报 / 结束） */
internal fun callOrbIcon(phase: CallPhase): ImageVector = when (phase) {
    CallPhase.LISTENING, CallPhase.RECOGNIZING -> Icons.Outlined.Mic
    CallPhase.THINKING -> Icons.Outlined.Psychology
    CallPhase.SPEAKING -> Icons.Filled.VolumeUp
    CallPhase.ENDED -> Icons.Filled.CallEnd
}

/**
 * 语音通话全屏覆盖层（G5/N6 通话部分）：轮替状态 + 本轮字幕 + 计时 + 实时
 * 音量 + 灵敏度切换 + 静音/听筒扬声器/结束三个控制；点击屏幕任意处打断
 * （顶栏按钮各自消费点击，不触发打断；大圆钮带同等的「打断」点击语义供
 * TalkBack 使用）；系统返回键 = 结束通话（不弹确认）。切到后台直接结束通话
 * 并经宿主给一次提示，避免在后台占着麦克风。颜色全部取自主题，深浅色都正常。
 */
@Composable
fun VoiceCallScreen(
    session: CallSession,
    onEnded: () -> Unit,
    onAutoEndedHint: (Int) -> Unit = {},
    sensitivity: MicSensitivity = MicSensitivity.MEDIUM,
    onSensitivityChange: (MicSensitivity) -> Unit = {},
) {
    val state by session.state.collectAsStateWithLifecycle()
    val view = LocalView.current
    val focusManager = LocalFocusManager.current
    val context = LocalContext.current

    // 结束后通知宿主摘掉覆盖层（session 引用一并释放）；连续失败自动结束
    // 给一次提示，别让通话「无声无息地没了」
    LaunchedEffect(state.phase) {
        if (state.phase == CallPhase.ENDED) {
            if (state.endedByFailures) onAutoEndedHint(R.string.call_auto_ended)
            onEnded()
        }
    }
    // 返回键 = 结束通话：直接结束，不弹确认
    BackHandler(onBack = session::end)

    // 切后台（ON_STOP）直接结束通话：不会在后台占着麦克风与通话路由，
    // 宿主经提示把原因讲清楚
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(session, lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_STOP) {
                session.end()
                onAutoEndedHint(R.string.call_ended_background)
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    // 进入时清焦点收起软键盘（别把输入框的键盘带进覆盖层）；通话期间保持亮屏
    DisposableEffect(Unit) {
        view.keepScreenOn = true
        focusManager.clearFocus()
        (context.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager)
            ?.hideSoftInputFromWindow(view.windowToken, 0)
        onDispose { view.keepScreenOn = false }
    }

    // 进入时的耳机提示：几秒后自动收起，避免常驻占位
    var showHeadphoneHint by rememberSaveable { mutableStateOf(true) }
    LaunchedEffect(Unit) {
        delay(HEADPHONE_HINT_MS)
        showHeadphoneHint = false
    }

    Surface(
        color = MaterialTheme.colorScheme.surface,
        modifier = Modifier
            .fillMaxSize()
            // 软键盘弹起时整层上移，别让底部控制被键盘盖住
            .imePadding(),
    ) {
        // 打断层铺满整屏；按钮与错误条在它之上、自带点击消费
        Box(
            modifier = Modifier
                .fillMaxSize()
                .pointerInput(Unit) { detectTapGestures { session.interrupt() } }
                .statusBarsPadding()
                .navigationBarsPadding()
                .padding(Spacing.xl),
        ) {
            Column(
                modifier = Modifier.fillMaxSize(),
                horizontalAlignment = Alignment.CenterHorizontally,
            ) {
                Text(
                    text = formatCallDuration(state.elapsedMs),
                    style = MaterialTheme.typography.titleMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.weight(1f))

                CallOrb(state.phase, onInterrupt = session::interrupt)
                Spacer(Modifier.height(Spacing.lg))
                Text(
                    text = stringResource(callStatusTextRes(state.phase)),
                    style = MaterialTheme.typography.titleLarge,
                    color = MaterialTheme.colorScheme.onSurface,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                state.error?.let { error ->
                    Spacer(Modifier.height(Spacing.sm))
                    CallErrorBanner(
                        error = error,
                        errorDetail = state.errorDetail,
                        canRetry = state.canRetry,
                        onRetry = session::retryLastRound,
                    )
                }
                Spacer(Modifier.height(Spacing.xl))

                RoundSubtitles(userText = state.userText, assistantText = state.assistantText)
                Spacer(Modifier.weight(1f))

                CallLevelBar(level = state.level)
                state.hint?.let { hint ->
                    Spacer(Modifier.height(Spacing.sm))
                    Text(
                        text = stringResource(hintTextRes(hint)),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        textAlign = TextAlign.Center,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                if (showHeadphoneHint) {
                    Spacer(Modifier.height(Spacing.sm))
                    Text(
                        text = stringResource(R.string.call_headphone_hint),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        textAlign = TextAlign.Center,
                    )
                }
                Spacer(Modifier.height(Spacing.sm))

                CallSensitivityPicker(
                    current = sensitivity,
                    onChange = onSensitivityChange,
                )
                Spacer(Modifier.height(Spacing.lg))

                CallControls(
                    state = state,
                    onToggleMute = { session.setMuted(!state.muted) },
                    onToggleSpeaker = { session.setSpeaker(!state.speakerOn) },
                    onEnd = session::end,
                )
            }
        }
    }
}

/** 聆听提示映射的文案资源 */
internal fun hintTextRes(hint: CallHint): Int = when (hint) {
    CallHint.NOISY_ENVIRONMENT -> R.string.call_hint_noisy
    CallHint.EMPTY_RECOGNITION -> R.string.call_hint_empty
}

/** 居中大圆钮：112dp 圆形容器 + 阶段图标；带「打断」点击语义（TalkBack 可用） */
@Composable
private fun CallOrb(
    phase: CallPhase,
    onInterrupt: () -> Unit,
) {
    Box(
        modifier = Modifier
            .size(112.dp)
            .clip(CircleShape)
            .background(MaterialTheme.colorScheme.primaryContainer)
            // 整屏点击打断只靠手势，TalkBack 用户没法触发：大圆钮给出等价语义
            .clickable(
                role = Role.Button,
                onClickLabel = stringResource(R.string.call_interrupt),
            ) { onInterrupt() },
        contentAlignment = Alignment.Center,
    ) {
        Icon(
            callOrbIcon(phase),
            contentDescription = null,
            tint = MaterialTheme.colorScheme.onPrimaryContainer,
            modifier = Modifier.size(48.dp),
        )
    }
}

/** 失败条：中文提示（识别失败优先显示后端说明）+ 可选的「重试上一句」；自带点击消费 */
@Composable
private fun CallErrorBanner(
    error: CallError,
    errorDetail: String?,
    canRetry: Boolean,
    onRetry: () -> Unit,
) {
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.errorContainer,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(horizontal = Spacing.md, vertical = Spacing.xxs),
        ) {
            Text(
                text = errorDetail?.takeIf { it.isNotBlank() } ?: stringResource(
                    when (error) {
                        CallError.TRANSCRIBE -> R.string.call_error_transcribe
                        CallError.SEND -> R.string.call_error_send
                        CallError.SPEAK -> R.string.call_error_speak
                        CallError.MIC -> R.string.call_error_mic
                    },
                ),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onErrorContainer,
                modifier = Modifier.weight(1f),
            )
            if (canRetry) {
                TextButton(onClick = onRetry) {
                    Text(stringResource(R.string.call_retry_last))
                }
            }
        }
    }
}

/** 本轮字幕：用户句靠右、助手句靠左（与对话气泡方向一致）；长了可滚动 */
@Composable
private fun RoundSubtitles(userText: String, assistantText: String) {
    if (userText.isEmpty() && assistantText.isEmpty()) return
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(max = 220.dp)
            .verticalScroll(rememberScrollState()),
        verticalArrangement = Arrangement.spacedBy(Spacing.xs),
    ) {
        if (userText.isNotEmpty()) {
            Text(
                text = stringResource(R.string.call_subtitle_you),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.primary,
                modifier = Modifier.fillMaxWidth(),
                textAlign = TextAlign.End,
            )
            Text(
                text = userText,
                style = MaterialTheme.typography.bodyLarge,
                color = MaterialTheme.colorScheme.onSurface,
                modifier = Modifier.fillMaxWidth(),
                textAlign = TextAlign.End,
            )
        }
        if (assistantText.isNotEmpty()) {
            Text(
                text = stringResource(R.string.call_subtitle_agent),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.primary,
            )
            Text(
                text = assistantText,
                style = MaterialTheme.typography.bodyLarge,
                color = MaterialTheme.colorScheme.onSurface,
            )
        }
    }
}

/** 实时音量条：轨道 + 按振幅撑宽的前景（仅聆听时有值，其余阶段归零） */
@Composable
private fun CallLevelBar(level: Float) {
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .height(8.dp)
            .clip(RoundedCornerShape(Radii.control))
            .background(MaterialTheme.colorScheme.surfaceContainerHighest),
    ) {
        Box(
            modifier = Modifier
                .fillMaxWidth(level.coerceIn(0f, 1f))
                .height(8.dp)
                .clip(RoundedCornerShape(Radii.control))
                .background(MaterialTheme.colorScheme.primary),
        )
    }
}

/** 麦克风灵敏度三档：切换立即对后续音频块生效（选择由宿主持久化） */
@Composable
private fun CallSensitivityPicker(
    current: MicSensitivity,
    onChange: (MicSensitivity) -> Unit,
) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Spacing.xxs),
    ) {
        Text(
            text = stringResource(R.string.call_sensitivity_label),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(end = Spacing.xxs),
        )
        listOf(MicSensitivity.HIGH, MicSensitivity.MEDIUM, MicSensitivity.LOW).forEach { level ->
            val selected = level == current
            TextButton(onClick = { onChange(level) }) {
                Text(
                    text = stringResource(
                        when (level) {
                            MicSensitivity.HIGH -> R.string.call_sensitivity_high
                            MicSensitivity.MEDIUM -> R.string.call_sensitivity_medium
                            MicSensitivity.LOW -> R.string.call_sensitivity_low
                        },
                    ),
                    style = MaterialTheme.typography.labelMedium,
                    color = if (selected) {
                        MaterialTheme.colorScheme.primary
                    } else {
                        MaterialTheme.colorScheme.onSurfaceVariant
                    },
                )
            }
        }
    }
}

/** 底部三控制：静音、听筒/扬声器、结束；圆钮 56dp，含标签整列 ≥48dp 可点 */
@Composable
private fun CallControls(
    state: CallUiState,
    onToggleMute: () -> Unit,
    onToggleSpeaker: () -> Unit,
    onEnd: () -> Unit,
) {
    Row(
        horizontalArrangement = Arrangement.spacedBy(Spacing.xxl),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        CallActionButton(
            icon = if (state.muted) Icons.Outlined.MicOff else Icons.Outlined.Mic,
            label = stringResource(if (state.muted) R.string.call_unmute else R.string.call_mute),
            container = MaterialTheme.colorScheme.surfaceContainerHighest,
            tint = MaterialTheme.colorScheme.onSurface,
            onClick = onToggleMute,
        )
        CallActionButton(
            icon = if (state.speakerOn) Icons.Filled.VolumeUp else Icons.Outlined.Hearing,
            label = stringResource(if (state.speakerOn) R.string.call_speaker else R.string.call_earpiece),
            container = MaterialTheme.colorScheme.surfaceContainerHighest,
            tint = MaterialTheme.colorScheme.onSurface,
            onClick = onToggleSpeaker,
        )
        CallActionButton(
            icon = Icons.Filled.CallEnd,
            label = stringResource(R.string.call_end),
            container = MaterialTheme.colorScheme.errorContainer,
            tint = MaterialTheme.colorScheme.error,
            onClick = onEnd,
        )
    }
}

@Composable
private fun CallActionButton(
    icon: ImageVector,
    label: String,
    container: Color,
    tint: Color,
    onClick: () -> Unit,
) {
    Column(
        horizontalAlignment = Alignment.CenterHorizontally,
        modifier = Modifier
            .clip(RoundedCornerShape(Radii.control))
            .clickable(onClick = onClick)
            .padding(Spacing.xs),
    ) {
        Box(
            modifier = Modifier
                .size(56.dp)
                .clip(CircleShape)
                .background(container),
            contentAlignment = Alignment.Center,
        ) {
            // 图标描述置空：按钮文字标签就在下方，描述重复会让 TalkBack 读两遍
            Icon(
                icon,
                contentDescription = null,
                tint = tint,
                modifier = Modifier.size(24.dp),
            )
        }
        Spacer(Modifier.height(Spacing.xxs))
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}
