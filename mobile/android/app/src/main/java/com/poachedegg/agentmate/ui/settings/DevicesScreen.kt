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
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Device
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.LocalDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter

/**
 * 设备管理页：登录设备列表（最近活跃倒序），非当前设备可「下线」；
 * 当前设备要退出请用账号页的退出登录。
 */
@Composable
fun DevicesScreen(
    onBack: () -> Unit,
    viewModel: DevicesViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    var pendingRevokeId by rememberSaveable { mutableStateOf<String?>(null) }
    val pendingDevice = state.devices.firstOrNull { it.id == pendingRevokeId }

    Scaffold(
        topBar = {
            AppTopBar(
                title = stringResource(R.string.devices_title),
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
            Column(Modifier.fillMaxSize()) {
                when {
                    state.isLoading -> LoadingView()
                    state.error != null -> ErrorView(message = state.error.orEmpty(), onRetry = viewModel::load)
                    state.devices.isEmpty() -> EmptyView(stringResource(R.string.devices_empty))
                    else -> {
                        state.actionError?.let { message ->
                            InlineErrorView(
                                message = message,
                                modifier = Modifier.padding(horizontal = Spacing.xl),
                            )
                        }
                        LazyColumn(
                            modifier = Modifier.fillMaxSize(),
                            contentPadding = androidx.compose.foundation.layout.PaddingValues(Spacing.xl),
                            verticalArrangement = Arrangement.spacedBy(Spacing.sm),
                        ) {
                            items(state.devices, key = { it.id }) { device ->
                                DeviceCard(
                                    device = device,
                                    isRevoking = state.revokingDeviceId == device.id,
                                    onRevoke = { pendingRevokeId = device.id },
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    if (pendingDevice != null) {
        AlertDialog(
            onDismissRequest = { pendingRevokeId = null },
            title = { Text(stringResource(R.string.devices_revoke_confirm_title)) },
            text = {
                Text(stringResource(R.string.devices_revoke_confirm_text, pendingDevice.deviceName))
            },
            confirmButton = {
                TextButton(
                    onClick = {
                        viewModel.revoke(pendingDevice.id)
                        pendingRevokeId = null
                    },
                ) {
                    Text(stringResource(R.string.devices_revoke), color = MaterialTheme.colorScheme.error)
                }
            },
            dismissButton = {
                TextButton(onClick = { pendingRevokeId = null }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

@Composable
private fun DeviceCard(
    device: Device,
    isRevoking: Boolean,
    onRevoke: () -> Unit,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(Spacing.md),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Column(Modifier.weight(1f)) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(
                        text = device.deviceName,
                        style = MaterialTheme.typography.titleSmall,
                    )
                    if (device.isCurrent) {
                        Text(
                            text = stringResource(R.string.devices_current_badge),
                            style = MaterialTheme.typography.labelSmall,
                            color = MaterialTheme.colorScheme.primary,
                            modifier = Modifier.padding(start = Spacing.sm),
                        )
                    }
                }
                Spacer(Modifier.height(Spacing.xxs))
                // 两个时间各占一行并带标签，分得清哪个是哪个（问题清单 #26）
                Text(
                    text = stringResource(R.string.devices_login_time, formatDeviceClock(device.createdAt)),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                device.lastActiveAt?.let { lastActive ->
                    Text(
                        text = stringResource(R.string.devices_last_active, formatDeviceClock(lastActive)),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
            if (device.isCurrent) {
                // 当前设备不能在本页下线（契约返回 400），只留提示
                Text(
                    text = stringResource(R.string.devices_current_hint),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            } else if (isRevoking) {
                CircularProgressIndicator(modifier = Modifier.size(20.dp), strokeWidth = 2.dp)
            } else {
                Button(
                    onClick = onRevoke,
                    shape = RoundedCornerShape(Radii.control),
                    contentPadding = androidx.compose.foundation.layout.PaddingValues(
                        horizontal = Spacing.md,
                        vertical = 6.dp,
                    ),
                ) {
                    Text(stringResource(R.string.devices_revoke))
                }
            }
        }
    }
}

/**
 * 服务端时间（RFC 3339，带时区偏移）到本地时区的解析。实现已抽到
 * ui/components/ApiTime.kt（与主页 parseApiTime 是同一段逻辑），这里保留
 * 同名包装供既有调用与单测使用。
 */
internal fun parseDeviceTime(value: String, zone: ZoneId = ZoneId.systemDefault()): LocalDateTime? =
    com.poachedegg.agentmate.ui.components.parseApiDateTime(value, zone)

/** 时间展示格式：到分钟 */
private val DeviceClockFormat: DateTimeFormatter = DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm")

/** 解析并格式化为「yyyy-MM-dd HH:mm」；解析失败退回原始串（仅把 T 换成空格） */
internal fun formatDeviceClock(value: String, zone: ZoneId = ZoneId.systemDefault()): String {
    val parsed = parseDeviceTime(value, zone)
    return parsed?.let(DeviceClockFormat::format) ?: value.replace("T", " ")
}
