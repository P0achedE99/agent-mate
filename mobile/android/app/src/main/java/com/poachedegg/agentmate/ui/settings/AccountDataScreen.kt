package com.poachedegg.agentmate.ui.settings

import android.widget.Toast
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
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
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.PasswordTextField
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlinx.coroutines.launch

/**
 * 设置里的「账号与数据」页（数据自主权）：导出全部数据、清空全部对话、
 * 注销账号三张卡片，各带一段直白说明。点任意一个弹输入当前密码的对话框；
 * 导出成功先落缓存再拉起系统「创建文档」选保存位置。
 */
@Composable
fun AccountDataScreen(
    onBack: () -> Unit,
    /** 清空成功：回到主对话（主对话下次进入自动重建） */
    onClearedToMain: () -> Unit,
    viewModel: AccountDataViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current

    // 导出成功：拉起系统文件选择器的「创建文档」，建议文件名取响应头或缺省名
    val saveExport = rememberLauncherForActivityResult(
        ActivityResultContracts.CreateDocument("application/json"),
    ) { uri ->
        viewModel.onExportSaved(uri?.toString())
    }

    LaunchedEffect(Unit) {
        // 事件收集器先就绪（UNDISPATCHED 立即订阅），再恢复可能存在的导出草稿
        // （进程在保存框打开期间被杀 → 回到页面重新拉起保存框收尾）
        launch(start = kotlinx.coroutines.CoroutineStart.UNDISPATCHED) {
            viewModel.events.collect { event ->
                when (event) {
                    is AccountDataEvent.ExportReady -> saveExport.launch(event.suggestedName)
                    is AccountDataEvent.ConversationsCleared -> {
                        Toast.makeText(
                            context,
                            context.getString(R.string.account_data_clear_done, event.deletedCount),
                            Toast.LENGTH_LONG,
                        ).show()
                        onClearedToMain()
                    }
                    AccountDataEvent.AccountDeleted -> Toast.makeText(
                        context,
                        context.getString(R.string.account_data_delete_done),
                        Toast.LENGTH_LONG,
                    ).show()
                }
            }
        }
        viewModel.resumePendingExport()
    }
    // 提示位：取消保存 / 保存失败 / 草稿丢失，各自的直白说明
    LaunchedEffect(state.hint) {
        val res = when (state.hint) {
            HINT_EXPORT_NOT_SAVED -> R.string.account_data_export_not_saved
            HINT_EXPORT_SAVE_FAILED -> R.string.account_data_export_save_failed
            HINT_EXPORT_DRAFT_MISSING -> R.string.account_data_export_draft_missing
            else -> null
        }
        if (res != null) {
            Toast.makeText(context, context.getString(res), Toast.LENGTH_LONG).show()
            viewModel.consumeHint()
        }
    }
    LaunchedEffect(state.successMessage) {
        if (state.successMessage == SUCCESS_EXPORT_SAVED) {
            Toast.makeText(
                context,
                context.getString(R.string.account_data_export_saved),
                Toast.LENGTH_SHORT,
            ).show()
            viewModel.consumeSuccessMessage()
        }
    }

    Scaffold(
        topBar = {
            AppTopBar(
                title = stringResource(R.string.account_data_title),
                onBack = onBack,
            )
        },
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
            ) {
                Text(
                    text = stringResource(R.string.account_data_intro),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(bottom = Spacing.md),
                )

                // 存储空间：已用 / 500 MB 进度条 + 四类别小计 + 一键清除
                // （对话文件与语音，密码二次确认），与网页端同口径
                AccountStorageCard()

                AccountDataCard(
                    title = stringResource(R.string.account_data_export_title),
                    description = stringResource(R.string.account_data_export_desc),
                    onClick = { viewModel.openDialog(AccountDataOp.EXPORT) },
                )
                AccountDataCard(
                    title = stringResource(R.string.account_data_clear_title),
                    description = stringResource(R.string.account_data_clear_desc),
                    onClick = { viewModel.openDialog(AccountDataOp.CLEAR_CONVERSATIONS) },
                )
                AccountDataCard(
                    title = stringResource(R.string.account_data_delete_title),
                    description = stringResource(R.string.account_data_delete_desc),
                    onClick = { viewModel.openDialog(AccountDataOp.DELETE_ACCOUNT) },
                )
                Spacer(Modifier.height(Spacing.xxl))
            }
        }
    }

    state.activeOp?.let { op ->
        AccountPasswordDialog(
            state = state,
            op = op,
            viewModel = viewModel,
        )
    }
}

@Composable
private fun AccountDataCard(
    title: String,
    description: String,
    onClick: () -> Unit,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .padding(bottom = Spacing.md)
            .clickable(onClick = onClick),
    ) {
        Column(modifier = Modifier.padding(Spacing.md)) {
            Text(text = title, style = MaterialTheme.typography.titleSmall)
            Spacer(Modifier.height(Spacing.xxs))
            Text(
                text = description,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

/**
 * 输入当前密码的对话框：密码框复用 PasswordTextField（自带显隐切换与密码键盘，
 * 长度上限 64 由 ViewModel 截断）；请求期间按钮禁用且对话框不可关闭（返回键 /
 * 点外部都不关）；错误就地提示且可直接重试；注销额外要求勾选「不可恢复」。
 */
@Composable
private fun AccountPasswordDialog(
    state: AccountDataUiState,
    op: AccountDataOp,
    viewModel: AccountDataViewModel,
) {
    val (titleRes, descRes, confirmRes) = when (op) {
        AccountDataOp.EXPORT -> Triple(
            R.string.account_data_export_title,
            R.string.account_data_dialog_export_desc,
            R.string.account_data_confirm_export,
        )
        AccountDataOp.CLEAR_CONVERSATIONS -> Triple(
            R.string.account_data_clear_title,
            R.string.account_data_dialog_clear_desc,
            R.string.account_data_confirm_clear,
        )
        AccountDataOp.DELETE_ACCOUNT -> Triple(
            R.string.account_data_delete_title,
            R.string.account_data_dialog_delete_desc,
            R.string.account_data_confirm_delete,
        )
    }

    AlertDialog(
        onDismissRequest = viewModel::dismissDialog,
        title = { Text(stringResource(titleRes)) },
        text = {
            Column {
                Text(
                    text = stringResource(descRes),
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
                            state.passwordEmpty -> DialogErrorText(
                                stringResource(R.string.account_data_error_password_empty),
                            )
                            state.error != null -> DialogErrorText(state.error.orEmpty())
                        }
                    },
                    imeAction = ImeAction.Done,
                    onImeAction = viewModel::submit,
                )
                if (op == AccountDataOp.DELETE_ACCOUNT) {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(top = Spacing.xs),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Checkbox(
                            checked = state.confirmNoRestore,
                            onCheckedChange = viewModel::onConfirmNoRestoreChange,
                        )
                        Text(
                            text = stringResource(R.string.account_data_confirm_no_restore),
                            style = MaterialTheme.typography.bodySmall,
                            modifier = Modifier.padding(start = Spacing.xs),
                        )
                    }
                }
            }
        },
        confirmButton = {
            Row(verticalAlignment = Alignment.CenterVertically) {
                if (state.isSubmitting) {
                    CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                }
                Button(
                    onClick = viewModel::submit,
                    enabled = !state.isSubmitting &&
                        (op != AccountDataOp.DELETE_ACCOUNT || state.confirmNoRestore),
                    modifier = Modifier.padding(start = Spacing.xs),
                ) {
                    Text(stringResource(confirmRes))
                }
            }
        },
        dismissButton = {
            TextButton(onClick = viewModel::dismissDialog, enabled = !state.isSubmitting) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

@Composable
private fun DialogErrorText(message: String) {
    Text(
        text = message,
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.error,
        modifier = Modifier.padding(top = Spacing.xs),
    )
}
