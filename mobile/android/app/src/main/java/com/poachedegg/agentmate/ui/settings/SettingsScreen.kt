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
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.KeyboardArrowRight
import androidx.compose.material.icons.outlined.Cable
import androidx.compose.material.icons.outlined.DataUsage
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.PhotoLibrary
import androidx.compose.material.icons.outlined.Psychology
import androidx.compose.material.icons.outlined.RecordVoiceOver
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.BuildConfig
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.components.AppTopBarSpec
import com.poachedegg.agentmate.ui.components.DrawerMenuButton
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 设置页：账号卡片（点头像进账号页）、服务渠道、外观、语音、关于。
 * 账号相关操作（改密、设备、登出）收在账号页。
 */
@Composable
fun SettingsScreen(
    onGoProfile: () -> Unit,
    /** 进入对话偏好页（用户级回复语气等，存服务端） */
    onGoChatPreferences: () -> Unit,
    /** 进入「图片与视频」页（本地自动保存偏好与清空） */
    onGoMediaSettings: () -> Unit,
    onGoProviders: () -> Unit,
    /** 进入账号与数据页（数据自主权：导出 / 清空对话 / 注销） */
    onGoAccountData: () -> Unit,
    /** 进入记忆页（N15） */
    onGoMemory: () -> Unit,
    /** 进入知识库页（N14） */
    onGoKnowledge: () -> Unit,
    /** 抽屉底部齿轮进入（顶级入口）：页头左侧汉堡按钮 */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    viewModel: SettingsViewModel = hiltViewModel(),
) {
    val account by viewModel.account.collectAsStateWithLifecycle()
    val ttsVoice by viewModel.ttsVoice.collectAsStateWithLifecycle()
    val voices by viewModel.voices.collectAsStateWithLifecycle()
    var showVoiceDialog by remember { mutableStateOf(false) }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .statusBarsPadding()
            .verticalScroll(rememberScrollState())
            .padding(horizontal = Spacing.xl),
    ) {
        // 顶级页页头：状态栏内边距 + 64dp 内容高度、标题左对齐（跨切片规格）
        Row(
            modifier = Modifier.height(AppTopBarSpec.CONTENT_HEIGHT_DP.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            if (topLevel) {
                // 常驻侧栏（展开宽度）下抽屉已在左侧，汉堡自动隐藏
                DrawerMenuButton(onOpenDrawer, modifier = Modifier.padding(end = Spacing.xs))
            }
            Text(
                text = stringResource(R.string.settings_title),
                style = MaterialTheme.typography.headlineSmall,
            )
        }

        // 账号卡片
        Card(
            shape = RoundedCornerShape(Radii.card),
            colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
            modifier = Modifier
                .fillMaxWidth()
                .clickable(onClick = onGoProfile),
        ) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(Spacing.md),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                com.poachedegg.agentmate.ui.components.Avatar(
                    nickname = account.user?.nickname.orEmpty(),
                    avatarUrl = account.avatarUrl,
                    size = 40.dp,
                )
                Column(
                    modifier = Modifier
                        .weight(1f)
                        .padding(start = Spacing.md),
                ) {
                    Text(
                        text = account.user?.nickname ?: stringResource(R.string.settings_account_not_loaded),
                        style = MaterialTheme.typography.titleSmall,
                    )
                    Text(
                        text = account.user?.email.orEmpty(),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Icon(
                    Icons.AutoMirrored.Outlined.KeyboardArrowRight,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }

        // 账号与数据（数据自主权）：导出 / 清空对话 / 注销，紧挨账号卡片
        SettingsEntry(
            icon = Icons.Outlined.DataUsage,
            title = stringResource(R.string.account_data_title),
            onClick = onGoAccountData,
        )

        // 对话偏好（回复语气等用户级设置）：紧跟账号区，先于服务渠道
        SettingsEntry(
            icon = Icons.Outlined.RecordVoiceOver,
            title = stringResource(R.string.settings_entry_chat_prefs),
            onClick = onGoChatPreferences,
        )

        // 图片与视频（本地自动保存偏好 + 清空）：与对话偏好相邻的聊天体验设置
        SettingsEntry(
            icon = Icons.Outlined.PhotoLibrary,
            title = stringResource(R.string.settings_entry_media),
            onClick = onGoMediaSettings,
        )

        Text(
            text = stringResource(R.string.settings_services),
            style = MaterialTheme.typography.titleSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(top = Spacing.lg, bottom = Spacing.sm),
        )

        SettingsEntry(
            icon = Icons.Outlined.Cable,
            title = stringResource(R.string.settings_providers),
            onClick = onGoProviders,
        )

        Text(
            text = stringResource(R.string.settings_memory),
            style = MaterialTheme.typography.titleSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(top = Spacing.lg, bottom = Spacing.sm),
        )

        SettingsEntry(
            icon = Icons.Outlined.Psychology,
            title = stringResource(R.string.memory_entry),
            onClick = onGoMemory,
        )

        Text(
            text = stringResource(R.string.settings_knowledge),
            style = MaterialTheme.typography.titleSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(top = Spacing.lg, bottom = Spacing.sm),
        )

        SettingsEntry(
            icon = Icons.Outlined.Folder,
            title = stringResource(R.string.knowledge_entry),
            onClick = onGoKnowledge,
        )

        Text(
            text = stringResource(R.string.settings_appearance),
            style = MaterialTheme.typography.titleSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(top = Spacing.lg, bottom = Spacing.sm),
        )

        // 个性化（2026-11-28）：配色方式三选一、界面大小、聊天背景图，
        // 替换原来的「动态取色」开关（旧偏好在配色方式里自动迁移）
        PersonalizationSection()

        Text(
            text = stringResource(R.string.settings_voice_section),
            style = MaterialTheme.typography.titleSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(top = Spacing.lg, bottom = Spacing.sm),
        )

        // 朗读音色：全局偏好，选择立即生效（消息朗读与边生成边朗读共用）
        Card(
            shape = MaterialTheme.shapes.medium,
            colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
            modifier = Modifier
                .fillMaxWidth()
                .clickable(onClick = { showVoiceDialog = true }),
        ) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(Spacing.md),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column(Modifier.weight(1f)) {
                    Text(
                        text = stringResource(R.string.settings_tts_voice_title),
                        style = MaterialTheme.typography.titleSmall,
                    )
                    Spacer(Modifier.height(Spacing.xxs))
                    Text(
                        text = stringResource(R.string.settings_tts_voice_desc),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Text(
                    text = ttsVoice?.let { id -> voices.firstOrNull { it.id == id }?.name ?: id }
                        ?: stringResource(R.string.settings_tts_voice_follow),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.primary,
                )
                Icon(
                    Icons.AutoMirrored.Outlined.KeyboardArrowRight,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }

        Text(
            text = stringResource(R.string.settings_about),
            style = MaterialTheme.typography.titleSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(top = Spacing.lg, bottom = Spacing.sm),
        )

        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = stringResource(R.string.app_name),
                style = MaterialTheme.typography.bodyMedium,
            )
            Text(
                text = stringResource(R.string.settings_version, BuildConfig.VERSION_NAME),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }

        Spacer(Modifier.height(Spacing.xxl))
    }

    // 音色选择：单选即时生效并关闭
    if (showVoiceDialog) {
        AlertDialog(
            onDismissRequest = { showVoiceDialog = false },
            title = { Text(stringResource(R.string.settings_tts_voice_dialog_title)) },
            text = {
                Column {
                    // 「跟随渠道（默认）」：未选音色时合成请求不带 voice，由服务端用渠道默认音色
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable {
                                viewModel.onVoiceChange(null)
                                showVoiceDialog = false
                            }
                            .padding(vertical = Spacing.xs),
                    ) {
                        RadioButton(
                            selected = ttsVoice == null,
                            onClick = {
                                viewModel.onVoiceChange(null)
                                showVoiceDialog = false
                            },
                        )
                        Column(Modifier.padding(start = Spacing.xs)) {
                            Text(
                                text = stringResource(R.string.settings_tts_voice_follow),
                                style = MaterialTheme.typography.bodyMedium,
                            )
                            Text(
                                text = stringResource(R.string.settings_tts_voice_follow_desc),
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                    voices.forEach { voice ->
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            modifier = Modifier
                                .fillMaxWidth()
                                .clickable {
                                    viewModel.onVoiceChange(voice.id)
                                    showVoiceDialog = false
                                }
                                .padding(vertical = Spacing.xs),
                        ) {
                            RadioButton(
                                selected = voice.id == ttsVoice,
                                onClick = {
                                    viewModel.onVoiceChange(voice.id)
                                    showVoiceDialog = false
                                },
                            )
                            Column(Modifier.padding(start = Spacing.xs)) {
                                Text(text = voice.name, style = MaterialTheme.typography.bodyMedium)
                                voice.description?.let {
                                    Text(
                                        text = it,
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                }
                            }

                        }
                    }
                }
            },
            confirmButton = {
                TextButton(onClick = { showVoiceDialog = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/** 通用设置条目 */
@Composable
internal fun SettingsEntry(
    icon: ImageVector,
    title: String,
    onClick: () -> Unit,
) {
    Card(
        shape = MaterialTheme.shapes.medium,
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(Spacing.md),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(
                icon,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.primary,
                modifier = Modifier.size(22.dp),
            )
            Text(
                text = title,
                style = MaterialTheme.typography.bodyMedium,
                modifier = Modifier
                    .weight(1f)
                    .padding(start = Spacing.md),
            )
            Icon(
                Icons.AutoMirrored.Outlined.KeyboardArrowRight,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}
