package com.poachedegg.agentmate.ui.settings

import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.Logout
import androidx.compose.material.icons.outlined.Devices
import androidx.compose.material.icons.outlined.Lock
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.Avatar
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 账号页：头像（相册选择并上传）、昵称、修改密码、设备管理、退出登录。
 * 登出后回到登录页（由导航层清空返回栈）。
 */
@Composable
fun ProfileScreen(
    onBack: () -> Unit,
    onGoChangePassword: () -> Unit,
    onGoDevices: () -> Unit,
    onLoggedOut: () -> Unit,
    /** 头像上传超存储总额（413/11310）提示里点「去清理」：进存储卡片 */
    onGoCleanStorage: () -> Unit = {},
    viewModel: ProfileViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }
    val nicknameSavedText = stringResource(R.string.profile_nickname_saved)
    val avatarUpdatedText = stringResource(R.string.profile_avatar_updated)
    val avatarReadFailedText = stringResource(R.string.profile_avatar_read_failed)
    // 与服务端昵称比对（保存成功后两者同步），决定「保存」按钮是否出现
    val nicknameChanged = state.user?.nickname != state.nickname

    LaunchedEffect(Unit) {
        viewModel.loggedOut.collect { onLoggedOut() }
    }

    LaunchedEffect(state.successMessage, state.avatarReadFailed) {
        when {
            state.successMessage == SUCCESS_NICKNAME_SAVED -> {
                snackbarHostState.showSnackbar(nicknameSavedText)
                viewModel.consumeSuccessMessage()
            }
            state.successMessage == SUCCESS_AVATAR_UPDATED -> {
                snackbarHostState.showSnackbar(avatarUpdatedText)
                viewModel.consumeSuccessMessage()
            }
            state.avatarReadFailed -> {
                snackbarHostState.showSnackbar(avatarReadFailedText)
                viewModel.consumeAvatarReadFailure()
            }
        }
    }

    // 系统相册选择器：只选图片
    val pickMedia = rememberLauncherForActivityResult(ActivityResultContracts.PickVisualMedia()) { uri ->
        if (uri != null) viewModel.uploadAvatar(uri)
    }

    Scaffold(
        topBar = {
            AppTopBar(
                title = stringResource(R.string.profile_title),
                onBack = onBack,
            )
        },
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
                    .imePadding()
                    .padding(horizontal = Spacing.xl, vertical = Spacing.lg),
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.spacedBy(Spacing.md),
            ) {
                // 头像：点击换图，上传中转圈
                if (state.isUploadingAvatar) {
                    CircularProgressIndicator(modifier = Modifier.size(72.dp))
                } else {
                    Avatar(
                        nickname = state.user?.nickname.orEmpty(),
                        avatarUrl = state.avatarUrl,
                        size = 72.dp,
                        modifier = Modifier.clickable {
                            pickMedia.launch(
                                PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly),
                            )
                        },
                    )
                }
                Text(
                    text = stringResource(R.string.profile_change_avatar),
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.clickable {
                        pickMedia.launch(
                            PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly),
                        )
                    },
                )

                // 昵称
                OutlinedTextField(
                    value = state.nickname,
                    onValueChange = viewModel::onNicknameChange,
                    label = { Text(stringResource(R.string.profile_nickname_label)) },
                    isError = state.nicknameError,
                    supportingText = {
                        if (state.nicknameError) {
                            Text(
                                text = stringResource(R.string.profile_error_nickname),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.error,
                            )
                        }
                    },
                    singleLine = true,
                    shape = RoundedCornerShape(Radii.control),
                    keyboardOptions = androidx.compose.foundation.text.KeyboardOptions(imeAction = ImeAction.Done),
                    keyboardActions = androidx.compose.foundation.text.KeyboardActions(onDone = { viewModel.saveNickname() }),
                    modifier = Modifier.fillMaxWidth(),
                )
                // 「保存」只在昵称确有改动时出现，不再常驻占满一行（问题清单 #51）
                if (nicknameChanged) {
                    Button(
                        onClick = viewModel::saveNickname,
                        enabled = !state.isSavingNickname,
                        shape = RoundedCornerShape(Radii.control),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        if (state.isSavingNickname) {
                            CircularProgressIndicator(
                                modifier = Modifier.size(20.dp),
                                strokeWidth = 2.dp,
                                color = MaterialTheme.colorScheme.onPrimary,
                            )
                        } else {
                            Text(stringResource(R.string.common_save))
                        }
                    }
                }

                state.actionError?.let { message ->
                    InlineErrorView(message)
                }
                // 存储超限（413/11310）：确定性失败，错误说明旁给「去清理」入口
                if (state.storageQuotaError && state.actionError != null) {
                    TextButton(
                        onClick = onGoCleanStorage,
                        modifier = Modifier.padding(top = Spacing.xxs),
                    ) {
                        Text(stringResource(R.string.common_go_clean_storage))
                    }
                }

                Spacer(Modifier.height(Spacing.sm))

                // 账号安全入口
                SettingsEntry(
                    icon = Icons.Outlined.Lock,
                    title = stringResource(R.string.profile_change_password),
                    onClick = onGoChangePassword,
                )
                SettingsEntry(
                    icon = Icons.Outlined.Devices,
                    title = stringResource(R.string.profile_devices),
                    onClick = onGoDevices,
                )

                Spacer(Modifier.height(Spacing.lg))

                OutlinedButton(
                    onClick = viewModel::logout,
                    enabled = !state.isLoggingOut,
                    shape = RoundedCornerShape(Radii.control),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    if (state.isLoggingOut) {
                        CircularProgressIndicator(modifier = Modifier.size(20.dp), strokeWidth = 2.dp)
                    } else {
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            Icon(
                                Icons.AutoMirrored.Outlined.Logout,
                                contentDescription = null,
                                modifier = Modifier.size(18.dp),
                            )
                            Text(
                                text = stringResource(R.string.profile_logout),
                                modifier = Modifier.padding(start = Spacing.xs),
                            )
                        }
                    }
                }
                Spacer(Modifier.height(Spacing.lg))
            }
        }
    }
}

private val SUCCESS_NICKNAME_SAVED = ProfileViewModel.SUCCESS_NICKNAME_SAVED
private val SUCCESS_AVATAR_UPDATED = ProfileViewModel.SUCCESS_AVATAR_UPDATED