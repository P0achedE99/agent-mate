package com.poachedegg.agentmate.ui.login

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.wrapContentHeight
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.components.FieldErrorText
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.components.PasswordTextField
import com.poachedegg.agentmate.ui.components.AppLogo
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 登录页：品牌区 + 表单（邮箱、密码；校验、后端错误提示、加载态）。
 * 注册接口已废弃（账号由管理员创建），登录页不再提供注册入口。
 */
@Composable
fun LoginScreen(
    onLoggedIn: () -> Unit,
    onMustChangePassword: () -> Unit,
    viewModel: LoginViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val focusManager = LocalFocusManager.current

    LaunchedEffect(Unit) {
        viewModel.destination.collect { destination ->
            when (destination) {
                LoginDestination.Home -> onLoggedIn()
                LoginDestination.ForceChangePassword -> onMustChangePassword()
            }
        }
    }

    Surface(
        modifier = Modifier.fillMaxSize(),
        color = MaterialTheme.colorScheme.surface,
    ) {
        // verticalScroll 给子节点无限高约束，外层 Column 的 Arrangement.Center 不起作用；
        // 改用「内容最小高度 = 可视高度 + wrapContentHeight 居中」的组合：
        // 内容不足一屏时垂直居中，超出时仍可滚动；内边距（状态栏、键盘）先扣再算
        // 居中基准，键盘弹出时内容在剩余空间里重新居中（问题清单 #27）。
        BoxWithConstraints(
            modifier = Modifier
                .fillMaxSize()
                .statusBarsPadding()
                .imePadding()
                .padding(horizontal = Spacing.xl, vertical = Spacing.xxl),
        ) {
            val viewportHeight = maxHeight
            Column(
                modifier = Modifier
                    .fillMaxSize()
                    .verticalScroll(rememberScrollState()),
                horizontalAlignment = Alignment.CenterHorizontally,
            ) {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .heightIn(min = viewportHeight)
                        .wrapContentHeight(Alignment.CenterVertically),
                    horizontalAlignment = Alignment.CenterHorizontally,
                ) {
                    // 品牌区：星环标志（深藏青底板形态，亮暗主题通用）
                    AppLogo(size = 72.dp)
                    Text(
                        text = stringResource(R.string.app_name),
                        style = MaterialTheme.typography.displayLarge,
                        fontWeight = FontWeight.SemiBold,
                        modifier = Modifier.padding(top = Spacing.md),
                    )
                    Text(
                        text = stringResource(R.string.login_subtitle),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(top = Spacing.xs, bottom = Spacing.xxl),
                    )

                    // 表单区
                    Column(
                        modifier = Modifier
                            .widthIn(max = 420.dp)
                            .fillMaxWidth(),
                        verticalArrangement = Arrangement.spacedBy(Spacing.md),
                    ) {
                        val emailLabel = stringResource(R.string.field_email_label)
                        OutlinedTextField(
                            value = state.email,
                            onValueChange = viewModel::onEmailChange,
                            label = { Text(emailLabel) },
                            placeholder = { Text(stringResource(R.string.field_email_placeholder)) },
                            isError = state.emailError != null,
                            supportingText = {
                                when (state.emailError) {
                                    AuthFormValidator.EmailError.REQUIRED ->
                                        FieldErrorText(stringResource(R.string.field_error_email_required))
                                    AuthFormValidator.EmailError.FORMAT ->
                                        FieldErrorText(stringResource(R.string.field_error_email_format))
                                    null -> Unit
                                }
                            },
                            singleLine = true,
                            shape = RoundedCornerShape(Radii.control),
                            keyboardOptions = KeyboardOptions(
                                keyboardType = KeyboardType.Email,
                                imeAction = ImeAction.Next,
                            ),
                            modifier = Modifier.fillMaxWidth(),
                        )

                        PasswordTextField(
                            value = state.password,
                            onValueChange = viewModel::onPasswordChange,
                            label = stringResource(R.string.field_password_label),
                            placeholder = stringResource(R.string.field_password_placeholder),
                            isError = state.passwordError != null,
                            supportingText = {
                                when (state.passwordError) {
                                    AuthFormValidator.PasswordError.REQUIRED ->
                                        FieldErrorText(stringResource(R.string.field_error_password_required))
                                    AuthFormValidator.PasswordError.LENGTH ->
                                        FieldErrorText(stringResource(R.string.field_error_password_length))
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

                        Button(
                            onClick = {
                                focusManager.clearFocus()
                                viewModel.submit()
                            },
                            enabled = !state.isSubmitting,
                            shape = RoundedCornerShape(Radii.control),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = MaterialTheme.colorScheme.primary,
                                contentColor = MaterialTheme.colorScheme.onPrimary,
                            ),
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
                                Text(stringResource(R.string.login_submit), style = MaterialTheme.typography.titleMedium)
                            }
                        }
                    }
                }
            }
        }
    }
}
