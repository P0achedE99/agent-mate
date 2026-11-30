package com.poachedegg.agentmate.ui.voicenote

import android.Manifest
import android.app.Activity
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.provider.Settings
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.app.ActivityCompat
import androidx.compose.animation.core.animateDpAsState
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Mic
import androidx.compose.material.icons.outlined.MicOff
import androidx.compose.material.icons.outlined.Stop
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 录音页（V1）：运行时申请麦克风权限（拒绝时给说明与去系统设置的入口），
 * 点击开始/停止；实时音量条与时长；到 120 秒自动切段并提示；停止后逐段
 * 上传 → 创建 → 事件跳详情；上传失败可重试且不清空录音。
 */
@Composable
fun VoiceNoteRecordScreen(
    onBack: () -> Unit,
    onCreated: (String) -> Unit,
    /** 上传超存储总额（413/11310）的「去清理」：直接压入账号与数据页，不弹录音页 */
    onGoCleanStorage: () -> Unit = {},
    viewModel: VoiceNoteRecordViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current
    val snackbar = remember { SnackbarHostState() }

    // 麦克风权限：进入页面先查一次；系统永久拒绝后再点授权只会被静默拒绝，
    // 用 shouldShowRequestPermissionRationale 识别出来直接引导去设置页
    var hasPermission by remember {
        mutableStateOf(
            ContextCompat.checkSelfPermission(context, Manifest.permission.RECORD_AUDIO) ==
                PackageManager.PERMISSION_GRANTED,
        )
    }
    var permanentlyDenied by remember { mutableStateOf(false) }
    val permissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { granted ->
        hasPermission = granted
        permanentlyDenied = !granted && isPermanentlyDenied(context)
    }
    // 从系统设置返回时重新检查：在设置里授权后回页自动进入录音面板
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                hasPermission = ContextCompat.checkSelfPermission(
                    context,
                    Manifest.permission.RECORD_AUDIO,
                ) == PackageManager.PERMISSION_GRANTED
            }
            // 退后台立即停止并进入上传：避免后台长时间占用麦克风、录进无关声音。
            // 「仍要离开」丢弃后的 ON_STOP 也走到这里，但停止请求因已丢弃而是空操作
            if (event == Lifecycle.Event.ON_STOP) {
                viewModel.stopRecording()
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    // 录音中 / 上传中 / 上传失败（录音还保留着可重试）离开都会丢掉这段录音：
    // 系统返回与顶栏返回都先经二次确认（与入口导航守卫的口径一致）
    val leaveGuarded = state.phase != RecordPhase.Idle
    var showLeaveConfirm by remember { mutableStateOf(false) }
    // 确认框开着时退后台：ON_STOP 停止并上传成功（创建事件已跳详情）或录音
    // 被清空都会让页面回到空闲——守卫解除时把仍滞留的确认框自动关掉
    LaunchedEffect(leaveGuarded) {
        if (!leaveGuarded) showLeaveConfirm = false
    }
    BackHandler(enabled = leaveGuarded) { showLeaveConfirm = true }

    // 一次性事件：切段/自动结束提示与创建成功跳转
    LaunchedEffect(Unit) {
        viewModel.events.collect { event ->
            when (event) {
                is RecordUiEvent.Created -> onCreated(event.noteId)
                is RecordUiEvent.SegmentCut -> snackbar.showSnackbar(
                    context.getString(R.string.voicenote_record_auto_cut, event.index),
                )
                RecordUiEvent.AutoFinished -> snackbar.showSnackbar(
                    context.getString(R.string.voicenote_record_max_segments),
                )
                RecordUiEvent.EmptyRecording -> snackbar.showSnackbar(
                    context.getString(R.string.voicenote_record_empty),
                )
            }
        }
    }

    // 桌面「速记」小组件的自动录音请求：页面可见时响应式收集（已在录音页时
    // 点小组件不再触发导航，靠这里的收集兜住），取走即清空（进程死亡恢复后
    // 不会重放），有麦克风权限就自动开始；无权限先记着，页面上授权成功
    // （权限态翻转）后自动开始。离开页面时丢弃未消费的请求，不在后台悬挂
    // （避免之后随便进一次录音页都无故开录）。startRecording 内部自带
    // 「已在录时跳过」的幂等守卫；小组件入口从不在后台申请权限
    val pendingAutoRecord by viewModel.pendingAutoRecord.collectAsStateWithLifecycle()
    LaunchedEffect(pendingAutoRecord) {
        if (pendingAutoRecord != null) viewModel.consumeAutoRecordRequest()
    }
    DisposableEffect(viewModel) {
        onDispose { viewModel.discardAutoRecordRequest() }
    }
    // 待开始标记放 ViewModel：旋转重建不丢（旋转后权限仍在就继续自动开录）
    LaunchedEffect(viewModel.shouldAutoStart, hasPermission) {
        if (viewModel.shouldAutoStart && hasPermission) {
            viewModel.autoStartConsumed()
            viewModel.startRecording()
        }
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbar) },
        topBar = {
            AppTopBar(
                title = stringResource(R.string.voicenote_record_title),
                onBack = { if (leaveGuarded) showLeaveConfirm = true else onBack() },
            )
        },
    ) { innerPadding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding)
                .padding(horizontal = Spacing.xl),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.Center,
        ) {
            when {
                !hasPermission -> PermissionGate(
                    context = context,
                    permanentlyDenied = permanentlyDenied,
                    onRequest = { permissionLauncher.launch(Manifest.permission.RECORD_AUDIO) },
                )
                else -> RecordPanel(
                    state = state,
                    onStart = viewModel::startRecording,
                    onStop = viewModel::stopRecording,
                    onRetry = viewModel::retryUpload,
                    onGoCleanStorage = onGoCleanStorage,
                )
            }
        }
    }

    if (showLeaveConfirm) {
        AlertDialog(
            onDismissRequest = { showLeaveConfirm = false },
            title = { Text(stringResource(R.string.voicenote_record_leave_confirm_title)) },
            text = {
                Text(
                    stringResource(
                        when (state.phase) {
                            is RecordPhase.UploadFailed -> R.string.voicenote_record_leave_failed_text
                            RecordPhase.Uploading -> R.string.voicenote_record_leave_uploading_text
                            else -> R.string.voicenote_record_leave_recording_text
                        },
                    )
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    showLeaveConfirm = false
                    // 文案承诺「离开后这段录音会被丢弃」：先丢弃（不进上传、
                    // 不创建速记）再弹栈；弹栈触发的 ON_STOP 停止请求是空操作
                    viewModel.discardRecording()
                    onBack()
                }) {
                    Text(stringResource(R.string.voicenote_record_leave_confirm))
                }
            },
            dismissButton = {
                TextButton(onClick = { showLeaveConfirm = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/** 系统永久拒绝（不再弹框）时 shouldShowRequestPermissionRationale 恒为 false */
private fun isPermanentlyDenied(context: Context): Boolean {
    val activity = context as? Activity ?: return false
    return !ActivityCompat.shouldShowRequestPermissionRationale(activity, Manifest.permission.RECORD_AUDIO)
}

/** 权限未授予态：说明用途 + 申请授权；永久拒绝时直接引导去系统设置 */
@Composable
private fun PermissionGate(
    context: Context,
    permanentlyDenied: Boolean,
    onRequest: () -> Unit,
) {
    Icon(
        Icons.Outlined.MicOff,
        contentDescription = null,
        tint = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.size(40.dp),
    )
    Spacer(Modifier.height(Spacing.md))
    Text(
        text = stringResource(
            if (permanentlyDenied) {
                R.string.voicenote_record_permanently_denied
            } else {
                R.string.voicenote_record_permission_rationale
            },
        ),
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        textAlign = TextAlign.Center,
    )
    Spacer(Modifier.height(Spacing.lg))
    if (permanentlyDenied) {
        // 再点授权系统会静默拒绝，不再展示申请按钮；去设置是唯一出路
        Button(
            onClick = { openAppSettings(context) },
            shape = RoundedCornerShape(Radii.control),
        ) {
            Text(stringResource(R.string.voicenote_record_open_settings))
        }
    } else {
        Button(onClick = onRequest, shape = RoundedCornerShape(Radii.control)) {
            Text(stringResource(R.string.voicenote_record_grant))
        }
        Spacer(Modifier.height(Spacing.sm))
        OutlinedButton(
            onClick = { openAppSettings(context) },
            shape = RoundedCornerShape(Radii.control),
        ) {
            Text(stringResource(R.string.voicenote_record_open_settings))
        }
    }
}

private fun openAppSettings(context: Context) {
    val intent = Intent(
        Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
        Uri.fromParts("package", context.packageName, null),
    ).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
    runCatching { context.startActivity(intent) }
}

/** 录音主面板：音量条 + 时长 + 段数 + 开始/停止 + 上传进度/失败（超限带「去清理」） */
@Composable
private fun RecordPanel(
    state: VoiceNoteRecordUiState,
    onStart: () -> Unit,
    onStop: () -> Unit,
    onRetry: () -> Unit,
    onGoCleanStorage: () -> Unit,
) {
    when (val phase = state.phase) {
        RecordPhase.Recording -> {
            LevelBar(level = state.level)
            Spacer(Modifier.height(Spacing.lg))
            Text(
                text = formatDuration(state.durationMs),
                style = MaterialTheme.typography.displaySmall,
            )
            Spacer(Modifier.height(Spacing.sm))
            Text(
                text = if (state.segmentCount > 0) {
                    stringResource(R.string.voicenote_record_segment_count, state.segmentCount)
                } else {
                    stringResource(R.string.voicenote_record_hint)
                },
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.xl))
            StopButton(onClick = onStop)
        }

        RecordPhase.Uploading -> {
            CircularProgressIndicator(modifier = Modifier.size(32.dp), strokeWidth = 3.dp)
            Spacer(Modifier.height(Spacing.md))
            Text(
                text = stringResource(
                    R.string.voicenote_uploading,
                    state.uploadedSegments,
                    state.totalSegments,
                ),
                style = MaterialTheme.typography.bodyMedium,
            )
        }

        is RecordPhase.UploadFailed -> {
            // 失败原因按类映射成中文说明，不把异常 message 原样拼给用户
            val failureText = when (val reason = phase.reason) {
                UploadFailureReason.Network -> stringResource(R.string.voicenote_error_network)
                is UploadFailureReason.Server -> reason.message
                UploadFailureReason.Unknown -> stringResource(R.string.voicenote_error_generic)
            }
            InlineErrorView(
                message = stringResource(R.string.voicenote_upload_failed, failureText),
                modifier = Modifier.fillMaxWidth(),
            )
            Spacer(Modifier.height(Spacing.md))
            Text(
                text = stringResource(
                    R.string.voicenote_record_kept,
                    state.segmentCount,
                    formatDuration(state.durationMs),
                ),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                textAlign = TextAlign.Center,
            )
            Spacer(Modifier.height(Spacing.lg))
            Row(horizontalArrangement = Arrangement.spacedBy(Spacing.sm)) {
                // 存储总额超限（413/11310）是确定性失败：给「去清理」引导（压入
                // 账号与数据页、不弹录音页），清理后返回本页仍可重试上传
                if (phase.quotaExceeded) {
                    Button(onClick = onGoCleanStorage, shape = RoundedCornerShape(Radii.control)) {
                        Text(stringResource(R.string.common_go_clean_storage))
                    }
                }
                Button(onClick = onRetry, shape = RoundedCornerShape(Radii.control)) {
                    Text(stringResource(R.string.voicenote_upload_retry))
                }
            }
        }

        RecordPhase.Idle -> {
            LevelBar(level = 0f)
            Spacer(Modifier.height(Spacing.lg))
            Text(
                text = stringResource(R.string.voicenote_record_ready_hint),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                textAlign = TextAlign.Center,
            )
            Spacer(Modifier.height(Spacing.xl))
            StartButton(onClick = onStart)
        }
    }
}

/** 实时音量条：宽度随音量在最小值与最大值之间动 */
@Composable
private fun LevelBar(level: Float) {
    val clamped = level.coerceIn(0f, 1f)
    val minWidth = 64.dp
    val maxWidth = 240.dp
    val width by animateDpAsState(
        targetValue = minWidth + (maxWidth - minWidth) * clamped,
        label = "levelBarWidth",
    )
    Box(
        modifier = Modifier
            .height(12.dp)
            .fillMaxWidth()
            .padding(horizontal = Spacing.xl),
        contentAlignment = Alignment.Center,
    ) {
        Box(
            modifier = Modifier
                .width(width)
                .height(12.dp)
                .background(MaterialTheme.colorScheme.primary, CircleShape),
        )
    }
}

@Composable
private fun StartButton(onClick: () -> Unit) {
    val cd = stringResource(R.string.voicenote_record_start)
    IconButton(
        onClick = onClick,
        modifier = Modifier
            .size(72.dp)
            .background(MaterialTheme.colorScheme.primary, CircleShape)
            .semantics { contentDescription = cd },
    ) {
        Icon(
            Icons.Outlined.Mic,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.onPrimary,
            modifier = Modifier.size(32.dp),
        )
    }
}

@Composable
private fun StopButton(onClick: () -> Unit) {
    val cd = stringResource(R.string.voicenote_record_stop)
    IconButton(
        onClick = onClick,
        modifier = Modifier
            .size(72.dp)
            .background(MaterialTheme.colorScheme.error, CircleShape)
            .semantics { contentDescription = cd },
    ) {
        Icon(
            Icons.Outlined.Stop,
            contentDescription = null,
            tint = Color.White,
            modifier = Modifier.size(32.dp),
        )
    }
}
