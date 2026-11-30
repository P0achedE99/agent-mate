package com.poachedegg.agentmate.ui.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.ArrowBack
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.NetworkCheck
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Provider
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 服务渠道页：列表（名称、类型、地址、密钥掩码、能力）、连通性测试（结果含成功与否、
 * 耗时、原因）、删除；新增与修改走渠道表单页。
 */
@Composable
fun ProvidersScreen(
    onBack: () -> Unit,
    onGoCreate: () -> Unit,
    onGoEdit: (String) -> Unit,
    viewModel: ProvidersViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    var pendingDeleteId by rememberSaveable { mutableStateOf<String?>(null) }

    LaunchedEffect(Unit) { viewModel.refresh() }

    Scaffold(
        topBar = {
            ProvidersTopBar(onBack = onBack)
        },
        floatingActionButton = {
            FloatingActionButton(
                onClick = onGoCreate,
                containerColor = MaterialTheme.colorScheme.primary,
                contentColor = MaterialTheme.colorScheme.onPrimary,
            ) {
                Icon(Icons.Outlined.Add, contentDescription = stringResource(R.string.providers_create))
            }
        },
    ) { innerPadding ->
        Surface(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
            color = MaterialTheme.colorScheme.surface,
        ) {
            Column(Modifier.fillMaxSize()) {
                when {
                    state.isLoading -> LoadingView()
                    state.error != null -> ErrorView(message = state.error.orEmpty(), onRetry = viewModel::refresh)
                    state.providers.isEmpty() -> EmptyView(stringResource(R.string.providers_empty))
                    else -> {
                        state.actionError?.let { message ->
                            InlineErrorView(
                                message = message,
                                modifier = Modifier.padding(horizontal = Spacing.xl),
                            )
                        }
                        LazyColumn(
                            modifier = Modifier.fillMaxSize(),
                            // 底部多留 FAB 高度（56dp）+ 间距，最后一张卡片不被浮动按钮压住
                            // （导航栏高度已由 Scaffold 的 innerPadding 兜住）
                            contentPadding = androidx.compose.foundation.layout.PaddingValues(
                                start = Spacing.xl,
                                top = Spacing.md,
                                end = Spacing.xl,
                                bottom = 56.dp + Spacing.lg,
                            ),
                            verticalArrangement = Arrangement.spacedBy(Spacing.sm),
                        ) {
                            items(state.providers, key = { it.id }) { provider ->
                                ProviderCard(
                                    provider = provider,
                                    result = state.testResults[provider.id],
                                    isTesting = state.testingProviderId == provider.id,
                                    onTest = { viewModel.testProvider(provider) },
                                    onEdit = { onGoEdit(provider.id) },
                                    onDelete = { pendingDeleteId = provider.id },
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    if (pendingDeleteId != null) {
        val provider = state.providers.firstOrNull { it.id == pendingDeleteId }
        AlertDialog(
            onDismissRequest = { pendingDeleteId = null },
            title = { Text(stringResource(R.string.providers_delete_confirm_title)) },
            text = { Text(stringResource(R.string.providers_delete_confirm_text, provider?.name.orEmpty())) },
            confirmButton = {
                TextButton(
                    onClick = {
                        viewModel.deleteProvider(pendingDeleteId.orEmpty())
                        pendingDeleteId = null
                    },
                ) {
                    Text(stringResource(R.string.common_delete), color = MaterialTheme.colorScheme.error)
                }
            },
            dismissButton = {
                TextButton(onClick = { pendingDeleteId = null }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

@Composable
private fun ProvidersTopBar(onBack: () -> Unit) {
    AppTopBar(title = stringResource(R.string.providers_title), onBack = onBack)
}

@Composable
private fun ProviderCard(
    provider: Provider,
    result: com.poachedegg.agentmate.model.ProviderTestResult?,
    isTesting: Boolean,
    onTest: () -> Unit,
    onEdit: () -> Unit,
    onDelete: () -> Unit,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(
            containerColor = MaterialTheme.colorScheme.surfaceContainer,
        ),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) {
                    Text(
                        text = provider.name,
                        style = MaterialTheme.typography.titleSmall,
                    )
                    // 地址允许两行换行，长地址不再被硬截成一行（问题清单 #20）
                    Text(
                        text = provider.baseUrl,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                // 「编辑」是文字操作，用 TextButton 而不是塞进 IconButton（问题清单 #39）
                TextButton(onClick = onEdit) {
                    Text(stringResource(R.string.common_edit))
                }
                IconButton(onClick = onDelete) {
                    Icon(
                        Icons.Outlined.Delete,
                        contentDescription = stringResource(R.string.common_delete),
                        tint = MaterialTheme.colorScheme.error,
                    )
                }
            }

            Spacer(Modifier.height(Spacing.sm))
            Text(
                text = maskedKeyLine(provider),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.xs))
            Text(
                text = capabilitiesLine(provider),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            // 渠道配置了默认音色才显示这一行（未设置不显示）
            if (provider.speechVoice != null) {
                Spacer(Modifier.height(Spacing.xs))
                Text(
                    text = stringResource(
                        R.string.providers_speech_voice_line,
                        speechVoiceLabel(provider.speechVoice),
                    ),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }

            Spacer(Modifier.height(Spacing.md))
            Row(verticalAlignment = Alignment.CenterVertically) {
                OutlinedButton(
                    onClick = onTest,
                    enabled = !isTesting,
                    shape = RoundedCornerShape(Radii.control),
                ) {
                    if (isTesting) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(18.dp),
                            strokeWidth = 2.dp,
                        )
                    } else {
                        Icon(
                            Icons.Outlined.NetworkCheck,
                            contentDescription = null,
                            modifier = Modifier.size(18.dp),
                        )
                        Text(
                            text = stringResource(R.string.providers_test),
                            modifier = Modifier.padding(start = Spacing.xs),
                        )
                    }
                }
                result?.let { testResult ->
                    Column(Modifier.padding(start = Spacing.md)) {
                        Text(
                            text = if (testResult.success) {
                                stringResource(R.string.providers_test_success, testResult.durationMs)
                            } else {
                                stringResource(R.string.providers_test_failure)
                            },
                            style = MaterialTheme.typography.labelLarge,
                            color = if (testResult.success) {
                                MaterialTheme.colorScheme.primary
                            } else {
                                MaterialTheme.colorScheme.error
                            },
                        )
                        if (!testResult.success && !testResult.errorMessage.isNullOrEmpty()) {
                            Text(
                                text = testResult.errorMessage,
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun maskedKeyLine(provider: Provider): String =
    stringResource(R.string.providers_key_masked, provider.apiKeyMasked)

/** composable 调用不能出现在 joinToString 的 lambda 里，用普通 for 循环拼接 */
@Composable
private fun capabilitiesLine(provider: Provider): String {
    val parts = mutableListOf<String>()
    for (capability in provider.capabilities) {
        parts.add(capabilityLabel(capability))
    }
    return stringResource(R.string.providers_capabilities, parts.joinToString(separator = "、"))
}

/** 能力标签的中文可读名 */
@Composable
fun capabilityLabel(capability: com.poachedegg.agentmate.model.ProviderCapability): String = when (capability) {
    com.poachedegg.agentmate.model.ProviderCapability.CHAT -> stringResource(R.string.capability_chat)
    com.poachedegg.agentmate.model.ProviderCapability.EMBEDDING -> stringResource(R.string.capability_embedding)
    com.poachedegg.agentmate.model.ProviderCapability.RERANK -> stringResource(R.string.capability_rerank)
    com.poachedegg.agentmate.model.ProviderCapability.ASR -> stringResource(R.string.capability_asr)
    com.poachedegg.agentmate.model.ProviderCapability.TTS -> stringResource(R.string.capability_tts)
    com.poachedegg.agentmate.model.ProviderCapability.SEARCH -> stringResource(R.string.capability_search)
    com.poachedegg.agentmate.model.ProviderCapability.FETCH -> stringResource(R.string.capability_fetch)
    com.poachedegg.agentmate.model.ProviderCapability.OCR -> stringResource(R.string.capability_ocr)
    com.poachedegg.agentmate.model.ProviderCapability.IMAGE_GENERATION -> stringResource(R.string.capability_image_generation)
    com.poachedegg.agentmate.model.ProviderCapability.VIDEO_GENERATION -> stringResource(R.string.capability_video_generation)
}
