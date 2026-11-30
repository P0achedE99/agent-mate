package com.poachedegg.agentmate.ui.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.FieldErrorText
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.components.PasswordTextField
import com.poachedegg.agentmate.ui.login.AuthFormValidator
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 修改密码页：旧密码、新密码、确认新密码；成功后返回账号页。
 * [mandatory] 为 true 时是强制改密流程（待改密码账号被 403/11109 拦住）：
 * 不提供返回入口、系统返回键也不生效，改密成功后由 [onChanged] 进入主界面。
 */
@Composable
fun ChangePasswordScreen(
    onBack: () -> Unit,
    onChanged: () -> Unit,
    mandatory: Boolean = false,
    viewModel: ChangePasswordViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val focusManager = LocalFocusManager.current

    LaunchedEffect(Unit) {
        viewModel.changed.collect { onChanged() }
    }

    // 强制改密不可跳过：吞掉系统返回（手势与返回键都走这里）
    androidx.activity.compose.BackHandler(enabled = mandatory) { /* 拦截，不退出 */ }

    Scaffold(
        topBar = {
            AppTopBar(
                title = stringResource(
                    if (mandatory) R.string.force_change_password_title else R.string.change_password_title,
                ),
                onBack = if (mandatory) null else onBack,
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
                    .imePadding()
                    .padding(horizontal = Spacing.xl, vertical = Spacing.lg),
                horizontalAlignment = Alignment.CenterHorizontally,
            ) {
                Column(
                    modifier = Modifier
                        .widthIn(max = 420.dp)
                        .fillMaxWidth(),
                    verticalArrangement = Arrangement.spacedBy(Spacing.md),
                ) {
                    if (mandatory) {
                        Text(
                            text = stringResource(R.string.force_change_password_notice),
                            style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }

                    // 「旧密码」统一改叫「当前密码」（接口字段已是 current_password）；
                    // 强制模式下它是管理员给的初始密码，提示与网站一致（编排者复验补充）
                    val currentLabel = stringResource(R.string.change_password_current)
                    val currentPlaceholder = if (mandatory) {
                        stringResource(R.string.change_password_initial_hint)
                    } else {
                        currentLabel
                    }
                    PasswordTextField(
                        value = state.oldPassword,
                        onValueChange = viewModel::onOldPasswordChange,
                        label = currentLabel,
                        placeholder = currentPlaceholder,
                        isError = state.oldPasswordError != null,
                        supportingText = {
                            when (state.oldPasswordError) {
                                AuthFormValidator.PasswordError.REQUIRED ->
                                    FieldErrorText(stringResource(R.string.field_error_password_required))
                                AuthFormValidator.PasswordError.LENGTH ->
                                    FieldErrorText(stringResource(R.string.field_error_password_length))
                                null -> Unit
                            }
                        },
                        imeAction = ImeAction.Next,
                        onImeAction = { focusManager.moveFocus(androidx.compose.ui.focus.FocusDirection.Down) },
                        modifier = Modifier.fillMaxWidth(),
                    )

                    val newLabel = stringResource(R.string.change_password_new)
                    PasswordTextField(
                        value = state.newPassword,
                        onValueChange = viewModel::onNewPasswordChange,
                        label = newLabel,
                        placeholder = newLabel,
                        isError = state.newPasswordError != null,
                        supportingText = {
                            when (state.newPasswordError) {
                                AuthFormValidator.PasswordError.REQUIRED ->
                                    FieldErrorText(stringResource(R.string.field_error_password_required))
                                AuthFormValidator.PasswordError.LENGTH ->
                                    FieldErrorText(stringResource(R.string.field_error_password_length))
                                null -> Unit
                            }
                        },
                        imeAction = ImeAction.Next,
                        onImeAction = { focusManager.moveFocus(androidx.compose.ui.focus.FocusDirection.Down) },
                        modifier = Modifier.fillMaxWidth(),
                    )

                    val confirmLabel = stringResource(R.string.change_password_confirm)
                    PasswordTextField(
                        value = state.confirmPassword,
                        onValueChange = viewModel::onConfirmPasswordChange,
                        label = confirmLabel,
                        placeholder = confirmLabel,
                        isError = state.confirmError != null,
                        supportingText = {
                            when (state.confirmError) {
                                AuthFormValidator.ConfirmError.REQUIRED ->
                                    FieldErrorText(stringResource(R.string.register_error_confirm_required))
                                AuthFormValidator.ConfirmError.MISMATCH ->
                                    FieldErrorText(stringResource(R.string.register_error_confirm_mismatch))
                                null -> Unit
                            }
                        },
                        imeAction = ImeAction.Go,
                        onImeAction = {
                            focusManager.clearFocus()
                            viewModel.submit()
                        },
                        modifier = Modifier.fillMaxWidth(),
                    )

                    state.submitError?.let { message ->
                        InlineErrorView(message)
                    }

                    // 必填未填满时按钮显示禁用态（与发送按钮一样由 enabled 驱动 M3 灰化），
                    // 不再亮色实心误导可点（编排者复验补充）
                    val fieldsComplete = state.oldPassword.isNotBlank() &&
                        state.newPassword.isNotBlank() &&
                        state.confirmPassword.isNotBlank()
                    Button(
                        onClick = {
                            focusManager.clearFocus()
                            viewModel.submit()
                        },
                        enabled = !state.isSubmitting && fieldsComplete,
                        shape = RoundedCornerShape(Radii.control),
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(52.dp),
                    ) {
                        if (state.isSubmitting) {
                            CircularProgressIndicator(
                                modifier = Modifier.size(20.dp),
                                strokeWidth = 2.dp,
                                color = MaterialTheme.colorScheme.onPrimary,
                            )
                        } else {
                            // 强制改密改完即进入主界面，文案与网站一致
                            val submitLabel = if (mandatory) {
                                stringResource(R.string.change_password_save_and_start)
                            } else {
                                stringResource(R.string.change_password_submit)
                            }
                            Text(submitLabel, style = MaterialTheme.typography.titleMedium)
                        }
                    }
                }
            }
        }
    }
}
