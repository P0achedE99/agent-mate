package com.poachedegg.agentmate.ui.settings

import android.widget.Toast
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
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.repository.AccountStorageSummary
import com.poachedegg.agentmate.ui.components.PasswordTextField
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 设置「账号与数据」里的存储空间卡片（与网页端同口径）：已用 / 500 MB 进度条
 * （≥ 90% 转警示色）、四类别小计、7 天保留期说明、「清除对话文件与语音」
 * 按钮 → 确认说明 + 当前密码二次确认 → 分批清除 → 结果提示。概览加载失败
 * 不刷整页错误，卡片内给重试入口。
 */
@Composable
fun AccountStorageCard(
    viewModel: AccountStorageViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current

    // 一次性结果提示：全部清完 / 仍有剩余（剩余时如实说明，不能谎报清完）
    LaunchedEffect(Unit) {
        viewModel.events.collect { event ->
            when (event) {
                is AccountStorageEvent.Cleared -> Toast.makeText(
                    context,
                    context.getString(
                        R.string.account_storage_clear_done,
                        formatMediaBytes(event.releasedBytes),
                        event.releasedCount,
                    ),
                    Toast.LENGTH_LONG,
                ).show()
                is AccountStorageEvent.PartiallyCleared -> Toast.makeText(
                    context,
                    context.getString(
                        R.string.account_storage_clear_partial,
                        event.releasedCount,
                        event.remaining,
                    ),
                    Toast.LENGTH_LONG,
                ).show()
                is AccountStorageEvent.Interrupted -> Toast.makeText(
                    context,
                    context.getString(R.string.account_storage_clear_interrupted, event.releasedCount),
                    Toast.LENGTH_LONG,
                ).show()
            }
        }
    }

    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .padding(bottom = Spacing.md),
    ) {
        Column(modifier = Modifier.padding(Spacing.md)) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(
                    text = stringResource(R.string.account_storage_title),
                    style = MaterialTheme.typography.titleSmall,
                    modifier = Modifier.weight(1f),
                )
                Text(
                    text = stringResource(
                        R.string.account_storage_usage,
                        formatMediaBytes(state.summary?.usedBytes ?: 0L),
                        formatMediaBytes(state.summary?.limitBytes ?: 0L),
                    ),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Spacer(Modifier.height(Spacing.sm))
            val percent = storageUsagePercent(state.summary)
            LinearProgressIndicator(
                progress = { percent / 100f },
                modifier = Modifier.fillMaxWidth(),
                // 临近额度转警示色（与网页 ≥ 90% 同口径）
                color = if (percent >= STORAGE_WARN_PERCENT) {
                    MaterialTheme.colorScheme.error
                } else {
                    MaterialTheme.colorScheme.primary
                },
                trackColor = MaterialTheme.colorScheme.surfaceContainerHighest,
            )
            Spacer(Modifier.height(Spacing.sm))
            if (state.loadFailed) {
                // 加载失败给重试入口（概览是辅助信息）
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(
                        text = stringResource(R.string.account_storage_load_failed),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.weight(1f),
                    )
                    TextButton(onClick = viewModel::load) {
                        Text(stringResource(R.string.common_retry))
                    }
                }
            } else {
                StorageCategoriesGrid(state.summary)
            }
            Spacer(Modifier.height(Spacing.xs))
            Text(
                text = stringResource(R.string.account_storage_hint),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.sm))
            Button(
                onClick = viewModel::openClearDialog,
                enabled = !state.isClearing,
                shape = RoundedCornerShape(Radii.control),
            ) {
                Text(stringResource(R.string.account_storage_clear_action))
            }
        }
    }

    if (state.showClearDialog) {
        AccountStorageClearDialog(state = state, viewModel = viewModel)
    }
}

/** 四类别小计（2 × 2 网格）；概览未拉到时按 0 展示 */
@Composable
private fun StorageCategoriesGrid(summary: AccountStorageSummary?) {
    Column(verticalArrangement = Arrangement.spacedBy(Spacing.xs)) {
        listOf(
            listOf(
                "conversation" to R.string.account_storage_cat_conversation,
                "voice" to R.string.account_storage_cat_voice,
            ),
            listOf(
                "knowledge_base" to R.string.account_storage_cat_knowledge_base,
                "avatar" to R.string.account_storage_cat_avatar,
            ),
        ).forEach { rowCategories ->
            Row(modifier = Modifier.fillMaxWidth()) {
                rowCategories.forEachIndexed { index, (key, labelRes) ->
                    val bucket = summary?.categories?.get(key)
                    if (index > 0) Spacer(Modifier.width(Spacing.lg))
                    Column(modifier = Modifier.weight(1f)) {
                        Text(
                            text = stringResource(labelRes),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        Text(
                            text = formatMediaBytes(bucket?.bytes ?: 0L) + " · " +
                                stringResource(R.string.account_storage_count, bucket?.count ?: 0L),
                            style = MaterialTheme.typography.bodySmall,
                        )
                    }
                }
            }
        }
    }
}

/** 清除对话框：说明（只清对话文件与语音）+ 当前密码二次确认；提交中不可关闭 */
@Composable
private fun AccountStorageClearDialog(
    state: AccountStorageUiState,
    viewModel: AccountStorageViewModel,
) {
    AlertDialog(
        onDismissRequest = viewModel::dismissClearDialog,
        title = { Text(stringResource(R.string.account_storage_clear_dialog_title)) },
        text = {
            Column {
                Text(
                    text = stringResource(R.string.account_storage_clear_dialog_desc),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.sm))
                PasswordTextField(
                    value = state.password,
                    onValueChange = viewModel::onPasswordChange,
                    label = stringResource(R.string.account_data_password_label),
                    placeholder = stringResource(R.string.field_password_placeholder),
                    isError = state.error != null || state.passwordEmpty,
                    supportingText = {
                        when {
                            state.passwordEmpty -> Text(
                                text = stringResource(R.string.account_data_error_password_empty),
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.error,
                            )
                            state.error != null -> Text(
                                text = state.error.orEmpty(),
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.error,
                            )
                        }
                    },
                    imeAction = ImeAction.Done,
                    onImeAction = viewModel::submitClear,
                )
            }
        },
        confirmButton = {
            Row(verticalAlignment = Alignment.CenterVertically) {
                if (state.isClearing) {
                    CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                }
                Button(
                    onClick = viewModel::submitClear,
                    enabled = !state.isClearing && state.password.isNotEmpty(),
                    modifier = Modifier.padding(start = Spacing.xs),
                ) {
                    Text(stringResource(R.string.account_storage_clear_confirm))
                }
            }
        },
        dismissButton = {
            TextButton(onClick = viewModel::dismissClearDialog, enabled = !state.isClearing) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

/** 临近额度的警示阈值（与网页同口径） */
internal const val STORAGE_WARN_PERCENT = 90
