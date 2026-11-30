package com.poachedegg.agentmate.ui.settings

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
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
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 「图片与视频」设置页：对话里收到的图片 / 视频在本应用内的自动保存偏好。
 * 开关与上限改动即刻生效（下次登记下载按新值决策）；清空只删应用内的缓存
 * 副本，已保存到相册的文件不受影响。
 */
@Composable
fun MediaSettingsScreen(
    onBack: () -> Unit,
    viewModel: MediaSettingsViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }
    val clearedText = stringResource(R.string.media_settings_cleared)
    val clearFailedText = stringResource(R.string.media_settings_clear_failed)
    var showClearDialog by remember { mutableStateOf(false) }

    LaunchedEffect(Unit) {
        viewModel.cleared.collect { snackbarHostState.showSnackbar(clearedText) }
    }
    LaunchedEffect(Unit) {
        viewModel.clearFailed.collect { snackbarHostState.showSnackbar(clearFailedText) }
    }

    Scaffold(
        topBar = { AppTopBar(title = stringResource(R.string.media_settings_title), onBack = onBack) },
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { innerPadding ->
        Surface(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
            color = MaterialTheme.colorScheme.surface,
        ) {
            Column(
                modifier = Modifier
                    .fillMaxSize()
                    .verticalScroll(rememberScrollState())
                    .padding(horizontal = Spacing.xl, vertical = Spacing.md),
                verticalArrangement = Arrangement.spacedBy(Spacing.md),
            ) {
                Text(
                    text = stringResource(R.string.media_settings_subtitle),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )

                VideoWifiCard(state = state, viewModel = viewModel)

                CapCard(state = state, viewModel = viewModel)

                UsageCard(state = state)

                ClearCard(state = state, onConfirmRequest = { showClearDialog = true })
            }
        }
    }

    if (showClearDialog) {
        AlertDialog(
            onDismissRequest = { showClearDialog = false },
            title = { Text(stringResource(R.string.media_settings_clear_confirm_title)) },
            text = { Text(stringResource(R.string.media_settings_clear_confirm_text)) },
            confirmButton = {
                TextButton(
                    enabled = !state.isClearing,
                    onClick = {
                        showClearDialog = false
                        viewModel.clearMedia()
                    },
                ) {
                    Text(stringResource(R.string.media_settings_clear_confirm_button))
                }
            },
            dismissButton = {
                TextButton(onClick = { showClearDialog = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/** 自动保存开关卡片：打开后图片随时保存，视频只在 Wi-Fi 等不计费网络保存 */
@Composable
private fun VideoWifiCard(
    state: MediaSettingsUiState,
    viewModel: MediaSettingsViewModel,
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
                    text = stringResource(R.string.media_settings_wifi_title),
                    style = MaterialTheme.typography.titleSmall,
                )
                Text(
                    text = stringResource(
                        if (state.videoUnmeteredOnly) R.string.media_settings_wifi_on_hint
                        else R.string.media_settings_wifi_off_hint,
                    ),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
            Spacer(Modifier.width(Spacing.md))
            Switch(
                checked = state.videoUnmeteredOnly,
                onCheckedChange = viewModel::onVideoUnmeteredOnlyChange,
            )
        }
    }
}

/** 本地空间上限卡片：单选即时生效；调低立即淘汰，放宽后超限文件下次进会话重新下载 */
@Composable
private fun CapCard(
    state: MediaSettingsUiState,
    viewModel: MediaSettingsViewModel,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            Text(
                text = stringResource(R.string.media_settings_cap_title),
                style = MaterialTheme.typography.titleSmall,
            )
            Text(
                text = stringResource(R.string.media_settings_cap_hint),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xxs),
            )
            Spacer(Modifier.height(Spacing.sm))
            MEDIA_CAP_OPTIONS.forEach { option ->
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable { viewModel.onMediaCapChange(option) }
                        .padding(vertical = Spacing.xs),
                ) {
                    RadioButton(
                        selected = state.mediaCapBytes == option,
                        onClick = { viewModel.onMediaCapChange(option) },
                    )
                    Text(
                        text = stringResource(mediaCapLabelRes(option)),
                        style = MaterialTheme.typography.bodyMedium,
                    )
                }
            }
        }
    }
}

/** 占用卡片：随仓库的占用观察流刷新（后台下载完成 / 淘汰 / 清空都即时更新） */
@Composable
private fun UsageCard(state: MediaSettingsUiState) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier
                .fillMaxWidth()
                .padding(Spacing.md),
        ) {
            Column(Modifier.weight(1f)) {
                Text(
                    text = stringResource(R.string.media_settings_usage_title),
                    style = MaterialTheme.typography.titleSmall,
                )
                Text(
                    text = stringResource(R.string.media_settings_usage_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
            // 尚未读到占用先显示占位（不显示成 0B 造成「有文件却是 0」的误导）
            Text(
                text = state.usage?.let { formatMediaBytes(it.totalBytes) }
                    ?: stringResource(R.string.media_settings_usage_loading),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.primary,
            )
        }
    }
}

/** 清空操作卡片：点击弹确认，确认后清应用内缓存副本（不动相册） */
@Composable
private fun ClearCard(
    state: MediaSettingsUiState,
    onConfirmRequest: () -> Unit,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .clickable(enabled = !state.isClearing, onClick = onConfirmRequest),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier
                .fillMaxWidth()
                .padding(Spacing.md),
        ) {
            Column(Modifier.weight(1f)) {
                Text(
                    text = stringResource(R.string.media_settings_clear_title),
                    style = MaterialTheme.typography.titleSmall,
                )
                Text(
                    text = stringResource(R.string.media_settings_clear_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
            if (state.isClearing) {
                CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
            }
        }
    }
}

/** 上限选项的展示名（按 MEDIA_CAP_OPTIONS 的档位序，0 = 不限制在首位） */
private fun mediaCapLabelRes(capBytes: Long): Int = when (val index = MEDIA_CAP_OPTIONS.indexOf(capBytes)) {
    0 -> R.string.media_settings_cap_unlimited
    1 -> R.string.media_settings_cap_512mb
    2 -> R.string.media_settings_cap_1gb
    3 -> R.string.media_settings_cap_2gb
    4 -> R.string.media_settings_cap_5gb
    5 -> R.string.media_settings_cap_10gb
    else -> R.string.media_settings_cap_unlimited
}
