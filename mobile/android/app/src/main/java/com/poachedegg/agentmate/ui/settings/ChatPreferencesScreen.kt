package com.poachedegg.agentmate.ui.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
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
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.ReplyTone
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 对话偏好（用户级，存服务端）：回复语气 + 调试模式两张卡片，底部一次保存
 * 整体提交全部偏好键；之后新增的偏好按同样的卡片结构继续往下加。
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun ChatPreferencesScreen(
    onBack: () -> Unit,
    viewModel: ChatPreferencesViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }
    val savedText = stringResource(R.string.chat_prefs_saved)

    LaunchedEffect(Unit) {
        viewModel.saved.collect { snackbarHostState.showSnackbar(savedText) }
    }

    Scaffold(
        topBar = { AppTopBar(title = stringResource(R.string.chat_prefs_title), onBack = onBack) },
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { innerPadding ->
        Surface(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
            color = MaterialTheme.colorScheme.surface,
        ) {
            when {
                state.isLoading -> LoadingView(Modifier.fillMaxSize())
                state.loadError != null -> ErrorView(
                    message = state.loadError.orEmpty(),
                    modifier = Modifier.fillMaxSize(),
                    onRetry = viewModel::load,
                )
                else -> Column(
                    modifier = Modifier
                        .fillMaxSize()
                        .verticalScroll(rememberScrollState())
                        .padding(horizontal = Spacing.xl, vertical = Spacing.md),
                    verticalArrangement = Arrangement.spacedBy(Spacing.md),
                ) {
                    Text(
                        text = stringResource(R.string.chat_prefs_subtitle),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )

                    ToneCard(state = state, viewModel = viewModel)

                    // 调试模式：打开后新生成的回复记录运行轨迹（消息下方「运行轨迹」查看）
                    DebugModeCard(state = state, viewModel = viewModel)

                    // 保存区在两张卡片之后：一次保存整体提交全部偏好键
                    SaveSection(state = state, viewModel = viewModel)
                }
            }
        }
    }
}

/** 回复语气卡片：一排可选 chip + 随取值变化的说明 + 自定义描述输入 + 保存 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ToneCard(
    state: ChatPreferencesUiState,
    viewModel: ChatPreferencesViewModel,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            Text(
                text = stringResource(R.string.chat_prefs_tone_title),
                style = MaterialTheme.typography.titleSmall,
            )
            Text(
                text = stringResource(R.string.chat_prefs_tone_subtitle),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xxs),
            )

            Spacer(Modifier.height(Spacing.sm))
            // 一排可选 chip：七个契约取值一一对应（缺省自适应）
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
            ) {
                ReplyTone.entries.forEach { tone ->
                    FilterChip(
                        selected = state.tone == tone,
                        onClick = { viewModel.onToneChange(tone) },
                        label = { Text(stringResource(toneOptionLabelRes(tone))) },
                    )
                }
            }
            Text(
                // 一句说明：随选中项变化
                text = stringResource(toneOptionDescRes(state.tone)),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xs),
            )

            // 自定义语气描述：只在选中「自定义」时出现（≤ 100 字，去空白后必填）
            if (state.customInputVisible) {
                Spacer(Modifier.height(Spacing.sm))
                OutlinedTextField(
                    value = state.toneCustom,
                    onValueChange = viewModel::onToneCustomChange,
                    label = { Text(stringResource(R.string.chat_prefs_tone_custom_label)) },
                    placeholder = { Text(stringResource(R.string.chat_prefs_tone_custom_placeholder)) },
                    isError = state.toneCustomError,
                    supportingText = {
                        if (state.toneCustomError) {
                            Text(
                                stringResource(R.string.chat_prefs_tone_custom_required),
                                color = MaterialTheme.colorScheme.error,
                            )
                        } else {
                            Text(stringResource(R.string.chat_prefs_char_counter, state.toneCustom.length))
                        }
                    },
                    modifier = Modifier.fillMaxWidth(),
                )
            }

            Text(
                text = stringResource(R.string.chat_prefs_scope_hint),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.sm),
            )
        }
    }
}

/** 调试模式卡片：开关 + 说明；与语气一起走页面底部的整体保存 */
@Composable
private fun DebugModeCard(
    state: ChatPreferencesUiState,
    viewModel: ChatPreferencesViewModel,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(Spacing.md),
        ) {
            Column(Modifier.weight(1f)) {
                Text(
                    text = stringResource(R.string.chat_prefs_debug_title),
                    style = MaterialTheme.typography.titleSmall,
                )
                Text(
                    text = stringResource(R.string.chat_prefs_debug_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
            Spacer(Modifier.width(Spacing.md))
            Switch(
                checked = state.debugMode,
                onCheckedChange = viewModel::onDebugModeChange,
            )
        }
    }
}

/** 保存区：失败就地展示（保留选择可重试）+ 保存按钮（整体提交全部偏好键） */
@Composable
private fun SaveSection(
    state: ChatPreferencesUiState,
    viewModel: ChatPreferencesViewModel,
) {
    Column(Modifier.fillMaxWidth()) {
        // 保存失败就地展示：保留用户选择，可直接重试
        state.saveError?.let { message ->
            Text(
                text = message,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.error,
            )
        }
        Button(
            onClick = viewModel::save,
            enabled = !state.isSaving,
            shape = RoundedCornerShape(Radii.control),
            modifier = Modifier
                .padding(top = Spacing.sm)
                .fillMaxWidth(),
        ) {
            if (state.isSaving) {
                CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                Spacer(Modifier.size(Spacing.xs))
            }
            Text(stringResource(R.string.common_save))
        }
    }
}

/** 语气选项名的资源映射 */
private fun toneOptionLabelRes(tone: ReplyTone): Int = when (tone) {
    ReplyTone.AUTO -> R.string.chat_prefs_tone_auto
    ReplyTone.WARM -> R.string.chat_prefs_tone_warm
    ReplyTone.PROFESSIONAL -> R.string.chat_prefs_tone_professional
    ReplyTone.CONCISE -> R.string.chat_prefs_tone_concise
    ReplyTone.PLAYFUL -> R.string.chat_prefs_tone_playful
    ReplyTone.GENTLE -> R.string.chat_prefs_tone_gentle
    ReplyTone.CUSTOM -> R.string.chat_prefs_tone_custom
}

/** 每个语气选项的一句说明 */
private fun toneOptionDescRes(tone: ReplyTone): Int = when (tone) {
    ReplyTone.AUTO -> R.string.chat_prefs_tone_auto_desc
    ReplyTone.WARM -> R.string.chat_prefs_tone_warm_desc
    ReplyTone.PROFESSIONAL -> R.string.chat_prefs_tone_professional_desc
    ReplyTone.CONCISE -> R.string.chat_prefs_tone_concise_desc
    ReplyTone.PLAYFUL -> R.string.chat_prefs_tone_playful_desc
    ReplyTone.GENTLE -> R.string.chat_prefs_tone_gentle_desc
    ReplyTone.CUSTOM -> R.string.chat_prefs_tone_custom_desc
}
