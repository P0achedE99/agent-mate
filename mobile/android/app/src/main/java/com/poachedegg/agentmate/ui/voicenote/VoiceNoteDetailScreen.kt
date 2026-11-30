package com.poachedegg.agentmate.ui.voicenote

import android.media.AudioAttributes
import android.media.MediaPlayer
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
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material.icons.outlined.ErrorOutline
import androidx.compose.material.icons.outlined.Pause
import androidx.compose.material.icons.outlined.PlayArrow
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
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
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import androidx.lifecycle.Lifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.model.VoiceNoteMinutes
import com.poachedegg.agentmate.model.VoiceNoteMinutesActionItem
import com.poachedegg.agentmate.model.VoiceNoteStatus
import com.poachedegg.agentmate.model.VoiceNoteRefineStatus
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.parseApiDateTime
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import java.util.Locale

/** 详情页创建/更新时间的展示格式：跟随系统语言，不再硬编码中文模板 */
private val DetailTimeFormat: DateTimeFormatter =
    DateTimeFormatter.ofLocalizedDateTime(FormatStyle.MEDIUM, FormatStyle.SHORT)
        .withLocale(Locale.getDefault())

/** 单段回听的状态 */
private enum class PlayStatus { Idle, Preparing, Playing, Paused, Failed }

/**
 * 速记详情页（V2/V3）：逐段回听对照（地址过期自动重拉详情）、全文与复制、
 * 交给助手整理（可填要求）、失败重试、编辑标题与标签、删除二次确认。
 * 非终态经 repeatOnLifecycle 每 3 秒轮询，离开页面即停。
 */
@Composable
fun VoiceNoteDetailScreen(
    noteId: String,
    onBack: () -> Unit,
    viewModel: VoiceNoteDetailViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val snackbar = remember { SnackbarHostState() }
    val clipboard = LocalClipboardManager.current
    val context = LocalContext.current

    var showEditDialog by remember { mutableStateOf(false) }
    var showRefineDialog by remember { mutableStateOf(false) }
    var showDeleteConfirm by remember { mutableStateOf(false) }
    /** 纪要的重新生成 / 删除确认框（两个动作都会覆盖或清掉现有内容） */
    var showRegenerateMinutesConfirm by remember { mutableStateOf(false) }
    var showDeleteMinutesConfirm by remember { mutableStateOf(false) }
    /** 点了过期地址后挂起的播放意图：等新地址到了再播 */
    var pendingPlayIndex by remember { mutableIntStateOf(-1) }
    /** 挂起播放时的地址快照与地址时间戳：用来识别「新地址确实到了」，避免拿旧地址续播 */
    var pendingPlayUrls by remember { mutableStateOf<List<String?>?>(null) }
    var pendingPlayFetchedAtMs by remember { mutableLongStateOf(0L) }
    /** 回听失败已自动重拉过一次，避免死循环 */
    var retriedPlayIndex by remember { mutableIntStateOf(-1) }
    /**
     * 已确认「录音已过期」的段（语音只保留 7 天）：地址为 null（服务端对过期
     * 段直接置 null），或重拉后仍产不出可用地址、或录音已超出保留期而播放
     * 失败。翻成过期占位后播放入口禁用，不再发必然失败的请求
     */
    var expiredSegments by remember { mutableStateOf(setOf<Int>()) }

    val player = remember { SegmentPlayer() }
    DisposableEffect(Unit) {
        onDispose { player.stop() }
    }

    // 首屏加载
    LaunchedEffect(noteId) {
        viewModel.refresh(noteId)
    }

    // 非终态轮询：离开页面（STARTED 以下）或离开组合即停
    val lifecycleOwner = LocalLifecycleOwner.current
    LaunchedEffect(noteId) {
        lifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            viewModel.polling(noteId).collect { /* 状态经 uiState 到界面 */ }
        }
    }

    // 一次性事件：删除成功回列表
    LaunchedEffect(Unit) {
        viewModel.events.collect {
            player.stop()
            onBack()
        }
    }

    // 行内错误提示（后端中文说明）
    val actionErrorText = state.actionError
    LaunchedEffect(actionErrorText) {
        actionErrorText?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }

    // 操作成功提示（纪要生成 / 保存 / 删除 / 建待办）
    LaunchedEffect(state.infoRes, state.infoArg) {
        state.infoRes?.let { res ->
            snackbar.showSnackbar(
                state.infoArg?.let { context.getString(res, it) } ?: context.getString(res),
            )
            viewModel.clearInfo()
        }
    }

    // 挂起的播放意图：只有 refreshAudioUrls 真的带回新地址（地址时间戳更新）才续播，
    // 否则会拿旧 note 里的过期地址立刻开播。重拉后地址没变说明服务端仍能签出
    // 地址（播放失败的原因未必是过期，也可能是对象存储瞬时故障）——只有录音
    // 已超出 7 天保留期才按过期占位，未超期维持「暂时不可用」提示，不误标过期
    val note = state.note
    LaunchedEffect(state.audioFetchedAtMs) {
        val index = pendingPlayIndex
        if (note != null && index >= 0 && state.audioFetchedAtMs > pendingPlayFetchedAtMs) {
            if (note.audioUrls == pendingPlayUrls) {
                pendingPlayIndex = -1
                pendingPlayUrls = null
                if (isVoiceNoteBeyondRetention(note.createdAt, System.currentTimeMillis())) {
                    expiredSegments = expiredSegments + index
                } else {
                    snackbar.showSnackbar(context.getString(R.string.voicenote_play_unavailable))
                }
            } else {
                val url = note.audioUrls.getOrNull(index)
                if (url != null) player.play(url, index)
                pendingPlayIndex = -1
                pendingPlayUrls = null
            }
        }
    }

    // 回听失败（预签名地址被服务端拒绝等）：自动重拉一次详情换新地址再播；第二次仍
    // 失败时，录音已超出 7 天保留期的按过期占位（地址换签名也救不回被清理的文件），
    // 否则按暂时不可用给提示。复位只发生在用户发起的播放处：自动续播不再清标记，
    // 否则「失败→重拉→续播→再失败」会绕回第一步形成无限自动重拉，页面永远停不下来
    LaunchedEffect(player.status) {
        when (player.status) {
            PlayStatus.Failed -> if (note != null) {
                if (retriedPlayIndex == player.playingIndex) {
                    if (isVoiceNoteBeyondRetention(note.createdAt, System.currentTimeMillis())) {
                        expiredSegments = expiredSegments + player.playingIndex
                    } else {
                        snackbar.showSnackbar(context.getString(R.string.voicenote_play_unavailable))
                    }
                } else {
                    retriedPlayIndex = player.playingIndex
                    pendingPlayFetchedAtMs = state.audioFetchedAtMs
                    pendingPlayUrls = note.audioUrls
                    pendingPlayIndex = player.playingIndex
                    viewModel.refreshAudioUrls(note.id)
                }
            }
            else -> Unit
        }
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbar) },
        topBar = {
            AppTopBar(
                title = note?.title ?: stringResource(R.string.voicenote_title),
                onBack = onBack,
                actions = if (note != null) {
                    {
                        IconButton(onClick = { showEditDialog = true }) {
                            Icon(Icons.Outlined.Edit, contentDescription = stringResource(R.string.common_edit))
                        }
                        IconButton(onClick = { showDeleteConfirm = true }) {
                            Icon(Icons.Outlined.Delete, contentDescription = stringResource(R.string.common_delete))
                        }
                    }
                } else {
                    null
                },
            )
        },
    ) { innerPadding ->
        when {
            state.isLoading -> LoadingView(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
            )
            state.error != null -> ErrorView(
                message = state.error.orEmpty(),
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
                onRetry = { viewModel.refresh(noteId) },
            )
            note != null -> Column(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding)
                    .verticalScroll(rememberScrollState())
                    .padding(horizontal = Spacing.xl),
            ) {
                // 转写失败横幅 + 重试
                if (note.status == VoiceNoteStatus.FAILED) {
                    InlineErrorView(
                        message = note.errorMessage ?: stringResource(R.string.voicenote_status_failed),
                        modifier = Modifier.fillMaxWidth(),
                    )
                    Button(
                        onClick = { viewModel.retry(note.id) },
                        enabled = !state.busy,
                        shape = RoundedCornerShape(Radii.control),
                        modifier = Modifier.align(Alignment.CenterHorizontally),
                    ) {
                        Text(stringResource(R.string.voicenote_retry_action))
                    }
                    Spacer(Modifier.height(Spacing.md))
                }

                // 逐段回听：点行播放/暂停/继续；地址可能过期就先重拉详情，新地址到达后自动续播。
                // 文字速记没有录音段，整节隐藏（只看全文）
                if (showsAudioSection(note)) {
                    SegmentsSection(
                        note = note,
                        playStatus = player.status,
                        playingIndex = player.playingIndex,
                        expiredIndexes = expiredSegments,
                        onToggle = { index ->
                            // 任何新的点击先作废挂起中的续播意图，避免稍后自动打断当前操作
                            pendingPlayIndex = -1
                            pendingPlayUrls = null
                            // 用户发起的播放重置该段的自动重拉标记：这是终止条件，
                            // 自动续播路径不复位
                            retriedPlayIndex = -1
                            val url = note.audioUrls.getOrNull(index)
                            when {
                                player.playingIndex == index && player.status == PlayStatus.Playing -> player.pause()
                                player.playingIndex == index && player.status == PlayStatus.Paused -> player.resume()
                                player.playingIndex == index && player.status == PlayStatus.Preparing -> player.stop()
                                url == null -> Unit
                                needsAudioUrlRefresh(state.audioFetchedAtMs, System.currentTimeMillis()) -> {
                                    pendingPlayFetchedAtMs = state.audioFetchedAtMs
                                    pendingPlayUrls = note.audioUrls
                                    pendingPlayIndex = index
                                    viewModel.refreshAudioUrls(note.id)
                                }
                                else -> player.play(url, index)
                            }
                        },
                    )
                    Spacer(Modifier.height(Spacing.md))
                }

                // 文字速记来源徽标（录音速记不标，避免噪音）
                if (isTextNote(note)) {
                    Text(
                        text = stringResource(R.string.voicenote_source_badge),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Spacer(Modifier.height(Spacing.xxs))
                }

                // 转写全文与复制
                if (note.text.isNotEmpty()) {
                    SectionHeader(stringResource(R.string.voicenote_detail_full_text))
                    Text(
                        text = note.text,
                        style = MaterialTheme.typography.bodyMedium,
                    )
                    TextButton(onClick = {
                        clipboard.setText(AnnotatedString(note.text))
                    }) {
                        Text(stringResource(R.string.voicenote_detail_copy))
                    }
                    Spacer(Modifier.height(Spacing.sm))
                } else if (note.status != VoiceNoteStatus.FAILED) {
                    Text(
                        text = stringResource(R.string.voicenote_detail_transcribing_hint),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Spacer(Modifier.height(Spacing.sm))
                }

                // 整理（交给助手）：文字速记同样可用（现有流程不变）
                RefineSection(
                    note = note,
                    busy = state.busy,
                    onRefine = { showRefineDialog = true },
                    onRetryRefine = { viewModel.retry(note.id) },
                )
                Spacer(Modifier.height(Spacing.sm))

                // 会议纪要（S17）：录音速记与文字速记都可用；加载中 / 加载失败
                // （可重试）/ 生成入口 / 展示与编辑 / 勾选建待办 / 重新生成与
                // 删除（后两个要确认）
                MinutesSection(
                    state = state,
                    noteReady = note.status == VoiceNoteStatus.READY,
                    onGenerate = { viewModel.generateMinutes(note.id) },
                    onLoadRetry = { viewModel.retryMinutesLoad(note.id) },
                    onStartEdit = viewModel::startMinutesEdit,
                    onCancelEdit = viewModel::cancelMinutesEdit,
                    onDraftChange = viewModel::updateMinutesDraft,
                    onSave = { viewModel.saveMinutes(note.id) },
                    onToggleItem = viewModel::toggleItemChecked,
                    onCreateTodos = { viewModel.createMinutesTodos(note.id) },
                    onRequestRegenerate = { showRegenerateMinutesConfirm = true },
                    onRequestDelete = { showDeleteMinutesConfirm = true },
                )
                Spacer(Modifier.height(Spacing.sm))

                // 元信息
                parseApiDateTime(note.createdAt)?.let { time ->
                    // 文字速记不是「录制」的，创建时间换「创建于」的说法
                    val labelRes = if (isTextNote(note)) {
                        R.string.voicenote_created_at_text
                    } else {
                        R.string.voicenote_created_at_long
                    }
                    Text(
                        text = stringResource(labelRes, DetailTimeFormat.format(time)),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                if (note.tags.isNotEmpty()) {
                    Spacer(Modifier.height(Spacing.xs))
                    Text(
                        text = note.tags.joinToString(" ") { "#$it" },
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.primary,
                    )
                }
                Spacer(Modifier.height(Spacing.xl))
            }
        }
    }

    // 编辑标题与标签
    if (showEditDialog && note != null) {
        EditMetaDialog(
            note = note,
            busy = state.busy,
            onConfirm = { title, tags ->
                viewModel.updateMeta(note.id, title, tags)
                showEditDialog = false
            },
            onDismiss = { showEditDialog = false },
        )
    }

    // 交给助手整理（要求可空）
    if (showRefineDialog && note != null) {
        RefineDialog(
            busy = state.busy,
            onConfirm = { instruction ->
                viewModel.refine(note.id, instruction)
                showRefineDialog = false
            },
            onDismiss = { showRefineDialog = false },
        )
    }

    // 删除二次确认
    if (showDeleteConfirm && note != null) {
        AlertDialog(
            onDismissRequest = { showDeleteConfirm = false },
            title = { Text(stringResource(R.string.voicenote_delete_confirm_title)) },
            text = { Text(stringResource(R.string.voicenote_delete_confirm_text, note.title)) },
            confirmButton = {
                TextButton(
                    enabled = !state.busy,
                    onClick = {
                        showDeleteConfirm = false
                        viewModel.delete(note.id)
                    },
                ) {
                    Text(stringResource(R.string.common_delete))
                }
            },
            dismissButton = {
                TextButton(onClick = { showDeleteConfirm = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    // 纪要重新生成确认：会覆盖现有纪要（含手动编辑过的内容）
    if (showRegenerateMinutesConfirm && note != null) {
        AlertDialog(
            onDismissRequest = { showRegenerateMinutesConfirm = false },
            title = { Text(stringResource(R.string.voicenote_minutes_regenerate_confirm_title)) },
            text = { Text(stringResource(R.string.voicenote_minutes_regenerate_confirm_body)) },
            confirmButton = {
                TextButton(
                    enabled = !state.generatingMinutes,
                    onClick = {
                        showRegenerateMinutesConfirm = false
                        viewModel.generateMinutes(note.id)
                    },
                ) {
                    Text(stringResource(R.string.voicenote_minutes_regenerate))
                }
            },
            dismissButton = {
                TextButton(onClick = { showRegenerateMinutesConfirm = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    // 纪要删除确认：已建成的待办不受影响
    if (showDeleteMinutesConfirm && note != null) {
        AlertDialog(
            onDismissRequest = { showDeleteMinutesConfirm = false },
            title = { Text(stringResource(R.string.voicenote_minutes_delete_confirm_title)) },
            text = { Text(stringResource(R.string.voicenote_minutes_delete_confirm_body)) },
            confirmButton = {
                TextButton(
                    onClick = {
                        showDeleteMinutesConfirm = false
                        viewModel.deleteMinutes(note.id)
                    },
                ) {
                    Text(stringResource(R.string.common_delete))
                }
            },
            dismissButton = {
                TextButton(onClick = { showDeleteMinutesConfirm = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/** 逐段回听区：每段一个播放行；已过期的段给占位并禁用播放入口 */
@Composable
private fun SegmentsSection(
    note: VoiceNote,
    playStatus: PlayStatus,
    playingIndex: Int,
    expiredIndexes: Set<Int>,
    onToggle: (Int) -> Unit,
) {
    SectionHeader(stringResource(R.string.voicenote_detail_audio_section))
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.padding(vertical = Spacing.xs)) {
            repeat(note.segmentCount) { index ->
                val url = note.audioUrls.getOrNull(index)
                // 过期口径：地址为 null 不只代表过期——服务端对任何签名失败都置
                // null（含对象存储瞬时故障），所以只有录音超出 7 天保留期才用过期
                // 占位，未超期保留「该段回听不可用」的警示与重试语义；本地确认
                // （expiredSegments）只在超保留期的失败路径写入。转写未完成时
                // 列表还没长到该段（getOrNull 为 null 但不是显式 null），同样
                // 按「该段回听不可用」展示
                val beyondRetention = isVoiceNoteBeyondRetention(note.createdAt, System.currentTimeMillis())
                val expired = index in expiredIndexes ||
                    (index < note.audioUrls.size && note.audioUrls[index] == null && beyondRetention)
                val isPlaying = playStatus == PlayStatus.Playing && playingIndex == index
                val isPreparing = playStatus == PlayStatus.Preparing && playingIndex == index
                val isPaused = playStatus == PlayStatus.Paused && playingIndex == index
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    modifier = Modifier
                        .fillMaxWidth()
                        // 过期段入口禁用：点了只会得到必然失败的请求
                        .clickable(enabled = url != null && !expired) { onToggle(index) }
                        .padding(horizontal = Spacing.sm, vertical = Spacing.xs),
                ) {
                    when {
                        expired -> Icon(
                            Icons.Outlined.ErrorOutline,
                            contentDescription = null,
                            tint = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier.size(22.dp),
                        )
                        url == null -> Icon(
                            Icons.Outlined.ErrorOutline,
                            contentDescription = null,
                            tint = MaterialTheme.colorScheme.error,
                            modifier = Modifier.size(22.dp),
                        )
                        isPreparing -> CircularProgressIndicator(
                            modifier = Modifier.size(18.dp),
                            strokeWidth = 2.dp,
                        )
                        else -> Icon(
                            if (isPlaying) Icons.Outlined.Pause else Icons.Outlined.PlayArrow,
                            contentDescription = stringResource(
                                when {
                                    isPlaying -> R.string.voicenote_detail_pause
                                    isPaused -> R.string.voicenote_detail_resume
                                    else -> R.string.voicenote_detail_play
                                },
                                index + 1,
                            ),
                            tint = MaterialTheme.colorScheme.primary,
                            modifier = Modifier.size(22.dp),
                        )
                    }
                    Spacer(Modifier.width(Spacing.sm))
                    Text(
                        text = stringResource(R.string.voicenote_segment_label, index + 1),
                        style = MaterialTheme.typography.bodyMedium,
                        modifier = Modifier.weight(1f),
                    )
                    Text(
                        text = when {
                            expired -> stringResource(R.string.voicenote_audio_expired)
                            url == null -> stringResource(R.string.voicenote_detail_audio_failed)
                            isPlaying -> stringResource(R.string.voicenote_detail_playing)
                            isPaused -> stringResource(R.string.voicenote_detail_paused)
                            else -> ""
                        },
                        style = MaterialTheme.typography.labelMedium,
                        // 过期占位用中性色（与网页端占位同口径）；地址意外缺失仍用警示色
                        color = when {
                            expired -> MaterialTheme.colorScheme.onSurfaceVariant
                            url == null -> MaterialTheme.colorScheme.error
                            else -> MaterialTheme.colorScheme.onSurfaceVariant
                        },
                    )
                }
            }
        }
    }
}

/** 整理区：四种形态（入口/进行中/结果/失败重试） */
@Composable
private fun RefineSection(
    note: VoiceNote,
    busy: Boolean,
    onRefine: () -> Unit,
    onRetryRefine: () -> Unit,
) {
    when (note.refineStatus) {
        VoiceNoteRefineStatus.NONE -> if (note.status == VoiceNoteStatus.READY) {
            Button(
                onClick = onRefine,
                enabled = !busy,
                shape = RoundedCornerShape(Radii.control),
            ) {
                Text(stringResource(R.string.voicenote_refine_action))
            }
        }
        VoiceNoteRefineStatus.PENDING, VoiceNoteRefineStatus.PROCESSING -> {
            SectionHeader(stringResource(R.string.voicenote_refine_result))
            Row(verticalAlignment = Alignment.CenterVertically) {
                CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                Spacer(Modifier.width(Spacing.sm))
                Text(
                    text = stringResource(R.string.voicenote_refine_ongoing),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
        VoiceNoteRefineStatus.READY -> {
            SectionHeader(stringResource(R.string.voicenote_refine_result))
            if (note.refineInstruction != null) {
                Text(
                    text = stringResource(R.string.voicenote_refine_instruction_label, note.refineInstruction),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.xs))
            }
            Text(
                text = note.refinedText ?: "",
                style = MaterialTheme.typography.bodyMedium,
            )
        }
        VoiceNoteRefineStatus.FAILED -> {
            SectionHeader(stringResource(R.string.voicenote_refine_result))
            InlineErrorView(
                message = stringResource(R.string.voicenote_refine_failed),
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedButton(
                onClick = onRetryRefine,
                enabled = !busy,
                shape = RoundedCornerShape(Radii.control),
            ) {
                Text(stringResource(R.string.voicenote_refine_retry))
            }
        }
    }
}

/**
 * 会议纪要区（S17）：四态与网站一致——加载中（spinner）、加载失败（可重试）、
 * 没有纪要给「生成会议纪要」入口（同步，可能几十秒，按钮 loading 防重复）、
 * 有纪要是纪要卡片——标题、摘要、讨论要点、决议、待办事项（勾选框 +
 * 「已建成待办」标记），操作行「编辑 / 重新生成 / 删除」，勾选后「建为待办」
 * 逐条回写结果。生成入口只在确认「还没有纪要」时出现，加载中/失败绝不给
 * （防止加载结果回来是已有纪要被覆盖）。编辑态整份提交。
 */
@Composable
private fun MinutesSection(
    state: VoiceNoteDetailUiState,
    noteReady: Boolean,
    onGenerate: () -> Unit,
    onLoadRetry: () -> Unit,
    onStartEdit: () -> Unit,
    onCancelEdit: () -> Unit,
    onDraftChange: (MinutesDraft) -> Unit,
    onSave: () -> Unit,
    onToggleItem: (String) -> Unit,
    onCreateTodos: () -> Unit,
    onRequestRegenerate: () -> Unit,
    onRequestDelete: () -> Unit,
) {
    val draft = state.minutesDraft
    when {
        // 编辑态：表单整份编辑
        draft != null -> MinutesEditForm(
            draft = draft,
            error = state.minutesDraftError,
            saving = state.savingMinutes,
            onDraftChange = onDraftChange,
            onSave = onSave,
            onCancel = onCancelEdit,
        )
        // 有纪要：浏览态
        state.minutes != null -> MinutesViewCard(
            minutes = state.minutes,
            generating = state.generatingMinutes,
            creatingTodos = state.creatingTodos,
            deletingMinutes = state.deletingMinutes,
            checkedItemIds = state.checkedItemIds,
            todosResults = state.todosResults,
            onToggleItem = onToggleItem,
            onCreateTodos = onCreateTodos,
            onStartEdit = onStartEdit,
            onRequestRegenerate = onRequestRegenerate,
            onRequestDelete = onRequestDelete,
        )
        // 加载中：hasMinutes=true 但内容还没到，不出生成入口
        state.minutesLoading -> {
            SectionHeader(stringResource(R.string.voicenote_minutes_title))
            Row(verticalAlignment = Alignment.CenterVertically) {
                CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                Spacer(Modifier.width(Spacing.sm))
                Text(
                    text = stringResource(R.string.voicenote_minutes_loading),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
        // 加载失败：确认不了存在与否，给重试、不给生成入口
        state.minutesLoadError -> {
            SectionHeader(stringResource(R.string.voicenote_minutes_title))
            InlineErrorView(
                message = stringResource(R.string.voicenote_minutes_load_failed),
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedButton(
                onClick = onLoadRetry,
                shape = RoundedCornerShape(Radii.control),
            ) {
                Text(stringResource(R.string.common_retry))
            }
        }
        // 确认还没有纪要：生成入口（速记未就绪时禁用；生成中转圈防重复）
        state.minutesReady -> {
            SectionHeader(stringResource(R.string.voicenote_minutes_title))
            if (state.generatingMinutes) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                    Spacer(Modifier.width(Spacing.sm))
                    Text(
                        text = stringResource(R.string.voicenote_minutes_generating),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Text(
                    text = stringResource(R.string.voicenote_minutes_generating_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            } else {
                Text(
                    text = stringResource(R.string.voicenote_minutes_empty_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.xs))
                Button(
                    onClick = onGenerate,
                    enabled = noteReady,
                    shape = RoundedCornerShape(Radii.control),
                ) {
                    Text(stringResource(R.string.voicenote_minutes_generate))
                }
            }
        }
        // 详情刚落地、纪要还没确认存在与否：等加载（或 hasMinutes=false 的确认）
        else -> Unit
    }
}

/** 浏览态的纪要卡片：内容 + 建待办 + 操作行（在途动作期间操作行整体禁用） */
@Composable
private fun MinutesViewCard(
    minutes: VoiceNoteMinutes,
    generating: Boolean,
    creatingTodos: Boolean,
    deletingMinutes: Boolean,
    checkedItemIds: Set<String>,
    todosResults: List<com.poachedegg.agentmate.model.VoiceNoteMinutesTodoItemResult>,
    onToggleItem: (String) -> Unit,
    onCreateTodos: () -> Unit,
    onStartEdit: () -> Unit,
    onRequestRegenerate: () -> Unit,
    onRequestDelete: () -> Unit,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.padding(Spacing.md)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    text = minutes.title,
                    style = MaterialTheme.typography.titleMedium,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                Surface(
                    shape = RoundedCornerShape(Radii.control),
                    color = MaterialTheme.colorScheme.secondaryContainer,
                ) {
                    Text(
                        text = stringResource(minutesSourceLabelRes(minutes.source)),
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.onSecondaryContainer,
                        modifier = Modifier.padding(horizontal = Spacing.xs, vertical = 2.dp),
                    )
                }
            }
            if (minutes.summary.isNotEmpty()) {
                Spacer(Modifier.height(Spacing.xs))
                Text(
                    text = minutes.summary,
                    style = MaterialTheme.typography.bodyMedium,
                )
            }
            if (minutes.topics.isNotEmpty()) {
                Spacer(Modifier.height(Spacing.sm))
                Text(
                    text = stringResource(R.string.voicenote_minutes_topics_title),
                    style = MaterialTheme.typography.titleSmall,
                )
                minutes.topics.forEach { topic ->
                    Text(
                        text = topic,
                        style = MaterialTheme.typography.bodyMedium,
                        modifier = Modifier.padding(top = Spacing.xxs),
                    )
                }
            }
            if (minutes.decisions.isNotEmpty()) {
                Spacer(Modifier.height(Spacing.sm))
                Text(
                    text = stringResource(R.string.voicenote_minutes_decisions_title),
                    style = MaterialTheme.typography.titleSmall,
                )
                minutes.decisions.forEach { decision ->
                    Text(
                        text = decision,
                        style = MaterialTheme.typography.bodyMedium,
                        modifier = Modifier.padding(top = Spacing.xxs),
                    )
                }
            }
            if (minutes.actionItems.isNotEmpty()) {
                Spacer(Modifier.height(Spacing.sm))
                Text(
                    text = stringResource(R.string.voicenote_minutes_items_title),
                    style = MaterialTheme.typography.titleSmall,
                )
                minutes.actionItems.forEach { item ->
                    MinutesItemRow(
                        item = item,
                        checked = item.id in checkedItemIds,
                        failureReason = todosResults
                            .firstOrNull { it.itemId == item.id && !it.ok }
                            ?.reason,
                        onToggle = { onToggleItem(item.id) },
                    )
                }
                // 建为待办：勾选了按勾选来，没勾选 = 全部未建的；部分失败逐条显示原因。
                // 按钮文案与可用性按「将要建的条数」算：勾的全是已建条目时没有
                // 要建的，按钮禁用（此时绝不能省略请求体=全部未建）
                val unbuilt = minutes.actionItems.count { !it.isBuilt }
                val creatableCount = if (checkedItemIds.isEmpty()) {
                    unbuilt
                } else {
                    minutes.actionItems.count { it.id in checkedItemIds && !it.isBuilt }
                }
                if (unbuilt > 0) {
                    Spacer(Modifier.height(Spacing.xs))
                    Text(
                        text = stringResource(R.string.voicenote_minutes_create_todos_hint),
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Spacer(Modifier.height(Spacing.xxs))
                    Button(
                        onClick = onCreateTodos,
                        enabled = !creatingTodos && creatableCount > 0,
                        shape = RoundedCornerShape(Radii.control),
                    ) {
                        if (creatingTodos) {
                            CircularProgressIndicator(modifier = Modifier.size(14.dp), strokeWidth = 2.dp)
                            Spacer(Modifier.width(Spacing.xs))
                        }
                        Text(
                            text = stringResource(
                                R.string.voicenote_minutes_create_todos,
                                creatableCount,
                            ),
                        )
                    }
                }
            }
            if (generating) {
                Spacer(Modifier.height(Spacing.sm))
                Row(verticalAlignment = Alignment.CenterVertically) {
                    CircularProgressIndicator(modifier = Modifier.size(14.dp), strokeWidth = 2.dp)
                    Spacer(Modifier.width(Spacing.sm))
                    Text(
                        text = stringResource(R.string.voicenote_minutes_generating),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
            Spacer(Modifier.height(Spacing.sm))
            HorizontalDivider()
            Spacer(Modifier.height(Spacing.xs))
            Row(horizontalArrangement = Arrangement.spacedBy(Spacing.xs)) {
                // 编辑在途（建待办 / 删除进行中）也要禁用：否则进入编辑后保存
                // 会带旧的 todo_id 整份提交，把刚建立的待办关联覆盖掉
                TextButton(onClick = onStartEdit, enabled = !generating && !creatingTodos && !deletingMinutes) {
                    Text(stringResource(R.string.common_edit))
                }
                TextButton(onClick = onRequestRegenerate, enabled = !generating) {
                    Text(stringResource(R.string.voicenote_minutes_regenerate))
                }
                TextButton(onClick = onRequestDelete, enabled = !generating && !deletingMinutes) {
                    Text(stringResource(R.string.common_delete))
                }
            }
        }
    }
}

/** 一条待办事项：勾选框 + 标题 + 负责人 / 截止 +「已建成待办」标记 + 失败原因 */
@Composable
private fun MinutesItemRow(
    item: VoiceNoteMinutesActionItem,
    checked: Boolean,
    failureReason: String?,
    onToggle: () -> Unit,
) {
    Row(verticalAlignment = Alignment.Top) {
        Checkbox(
            checked = checked,
            onCheckedChange = { onToggle() },
            enabled = !item.isBuilt,
        )
        Column(modifier = Modifier.padding(top = Spacing.xs)) {
            Text(
                text = item.title,
                style = MaterialTheme.typography.bodyMedium,
            )
            val meta = buildList {
                item.owner?.takeIf { it.isNotBlank() }?.let { add(stringResource(R.string.voicenote_minutes_item_owner, it)) }
                parseApiDateTime(item.dueDate ?: "")?.let {
                    add(stringResource(R.string.voicenote_minutes_item_due, DetailTimeFormat.format(it)))
                }
            }
            if (meta.isNotEmpty()) {
                Text(
                    text = meta.joinToString(" · "),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            if (item.isBuilt) {
                Text(
                    text = stringResource(R.string.voicenote_minutes_item_built),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.primary,
                )
            }
            failureReason?.let { reason ->
                Text(
                    text = reason,
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.error,
                )
            }
        }
    }
}

/** 编辑态表单：标题 / 摘要 / 讨论要点（一行一条）/ 决议（一行一条）/ 各事项标题与负责人 */
@Composable
private fun MinutesEditForm(
    draft: MinutesDraft,
    error: MinutesDraftError?,
    saving: Boolean,
    onDraftChange: (MinutesDraft) -> Unit,
    onSave: () -> Unit,
    onCancel: () -> Unit,
) {
    SectionHeader(stringResource(R.string.voicenote_minutes_edit_title))
    Column(verticalArrangement = Arrangement.spacedBy(Spacing.sm)) {
        OutlinedTextField(
            value = draft.title,
            onValueChange = { onDraftChange(draft.copy(title = it)) },
            label = { Text(stringResource(R.string.voicenote_minutes_field_title)) },
            singleLine = true,
            modifier = Modifier.fillMaxWidth(),
        )
        OutlinedTextField(
            value = draft.summary,
            onValueChange = { onDraftChange(draft.copy(summary = it)) },
            label = { Text(stringResource(R.string.voicenote_minutes_field_summary)) },
            modifier = Modifier.fillMaxWidth(),
        )
        OutlinedTextField(
            value = draft.topicsText,
            onValueChange = { onDraftChange(draft.copy(topicsText = it)) },
            label = { Text(stringResource(R.string.voicenote_minutes_field_topics)) },
            modifier = Modifier.fillMaxWidth(),
        )
        OutlinedTextField(
            value = draft.decisionsText,
            onValueChange = { onDraftChange(draft.copy(decisionsText = it)) },
            label = { Text(stringResource(R.string.voicenote_minutes_field_decisions)) },
            modifier = Modifier.fillMaxWidth(),
        )
        draft.items.forEachIndexed { index, item ->
            OutlinedTextField(
                value = item.title,
                onValueChange = { value ->
                    onDraftChange(
                        draft.copy(items = draft.items.mapIndexed { i, it ->
                            if (i == index) it.copy(title = value) else it
                        }),
                    )
                },
                label = { Text(stringResource(R.string.voicenote_minutes_field_item_title, index + 1)) },
                singleLine = true,
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = item.owner,
                onValueChange = { value ->
                    onDraftChange(draft.copy(items = draft.items.mapIndexed { i, it -> if (i == index) it.copy(owner = value) else it }))
                },
                label = { Text(stringResource(R.string.voicenote_minutes_field_item_owner)) },
                singleLine = true,
                modifier = Modifier.fillMaxWidth(),
            )
        }
        error?.let { err ->
            InlineErrorView(
                message = stringResource(minutesDraftErrorRes(err)),
                modifier = Modifier.fillMaxWidth(),
            )
        }
        Row(horizontalArrangement = Arrangement.spacedBy(Spacing.sm)) {
            Button(
                onClick = onSave,
                enabled = !saving,
                shape = RoundedCornerShape(Radii.control),
            ) {
                if (saving) {
                    CircularProgressIndicator(modifier = Modifier.size(14.dp), strokeWidth = 2.dp)
                    Spacer(Modifier.width(Spacing.xs))
                }
                Text(stringResource(R.string.common_save))
            }
            OutlinedButton(
                onClick = onCancel,
                enabled = !saving,
                shape = RoundedCornerShape(Radii.control),
            ) {
                Text(stringResource(R.string.common_cancel))
            }
        }
    }
}

@Composable
private fun SectionHeader(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.titleSmall,
        modifier = Modifier.padding(bottom = Spacing.xs),
    )
}

/** 编辑标题与标签：标签整组替换，逗号分隔 */
@Composable
private fun EditMetaDialog(
    note: VoiceNote,
    busy: Boolean,
    onConfirm: (String, List<String>) -> Unit,
    onDismiss: () -> Unit,
) {
    var title by remember { mutableStateOf(note.title) }
    // 预填用半角逗号加空格：与输入框文案「逗号分隔」及用户键入习惯一致，保存两侧都支持
    var tagsInput by remember { mutableStateOf(note.tags.joinToString(", ")) }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.voicenote_edit_title)) },
        text = {
            Column {
                OutlinedTextField(
                    value = title,
                    onValueChange = { title = it },
                    label = { Text(stringResource(R.string.voicenote_field_title)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
                Spacer(Modifier.height(Spacing.sm))
                OutlinedTextField(
                    value = tagsInput,
                    onValueChange = { tagsInput = it },
                    label = { Text(stringResource(R.string.voicenote_field_tags)) },
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        },
        confirmButton = {
            TextButton(
                enabled = !busy && title.isNotBlank(),
                onClick = {
                    onConfirm(title, tagsInput.split('，', ','))
                },
            ) {
                Text(stringResource(R.string.common_save))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

/** 交给助手整理的要求输入（≤500 字，带计数） */
@Composable
private fun RefineDialog(
    busy: Boolean,
    onConfirm: (String?) -> Unit,
    onDismiss: () -> Unit,
) {
    var instruction by remember { mutableStateOf("") }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.voicenote_refine_dialog_title)) },
        text = {
            Column {
                Text(
                    text = stringResource(R.string.voicenote_refine_dialog_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.sm))
                OutlinedTextField(
                    value = instruction,
                    onValueChange = { if (it.length <= REFINE_INSTRUCTION_MAX) instruction = it },
                    placeholder = { Text(stringResource(R.string.voicenote_refine_instruction_hint)) },
                    supportingText = {
                        Text(
                            "${instruction.length}/$REFINE_INSTRUCTION_MAX",
                            style = MaterialTheme.typography.labelSmall,
                        )
                    },
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        },
        confirmButton = {
            TextButton(
                enabled = !busy,
                onClick = { onConfirm(instruction.takeIf { it.isNotBlank() }) },
            ) {
                Text(stringResource(R.string.voicenote_refine_submit))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

private const val REFINE_INSTRUCTION_MAX = 500

/**
 * 单段回听控制：包一层 MediaPlayer，把「准备中/播放中/暂停/失败」映射给界面。
 * status/playingIndex 是 Compose 状态（写入触发重组）；播放前由界面判断
 * 地址新鲜度（[needsAudioUrlRefresh]），过期先重拉详情。
 */
private class SegmentPlayer {

    var status: PlayStatus by mutableStateOf(PlayStatus.Idle)
        private set

    /** 当前操作的段下标（preparing/playing/paused/failed 都算），-1 表示空闲 */
    var playingIndex: Int by mutableIntStateOf(-1)
        private set

    private var player: MediaPlayer? = null

    fun play(url: String, index: Int) {
        releasePlayer()
        reset()
        playingIndex = index
        status = PlayStatus.Preparing
        val media = MediaPlayer()
        player = try {
            media.setAudioAttributes(
                AudioAttributes.Builder()
                    .setUsage(AudioAttributes.USAGE_MEDIA)
                    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                    .build(),
            )
            media.setDataSource(url)
            media.setOnPreparedListener { mp ->
                status = PlayStatus.Playing
                mp.start()
            }
            media.setOnCompletionListener { mp ->
                releaseInstance(mp)
                // 异步回调到达时可能已经换了新的播放实例，只清自己
                if (player === mp) reset()
            }
            media.setOnErrorListener { _, _, _ ->
                releaseInstance(media)
                if (player === media) {
                    player = null
                    status = PlayStatus.Failed
                }
                true
            }
            media.prepareAsync()
            media
        } catch (e: Exception) {
            // setDataSource 对坏地址/不可达资源会同步抛：置失败态而不是崩掉页面
            releaseInstance(media)
            player = null
            status = PlayStatus.Failed
            null
        }
    }

    /** 真正的暂停：保留实例与进度，继续时原地 start，不再是「停止再从头播」 */
    fun pause() {
        val media = player ?: return
        runCatching {
            if (media.isPlaying) media.pause()
            status = PlayStatus.Paused
        }
    }

    fun resume() {
        val media = player ?: return
        runCatching {
            media.start()
            status = PlayStatus.Playing
        }
    }

    fun stop() {
        releasePlayer()
        reset()
    }

    /** 释放单个实例：stop/isPlaying 在已释放或未初始化的实例上会抛，逐个兜住 */
    private fun releaseInstance(media: MediaPlayer) {
        runCatching {
            if (media.isPlaying) media.stop()
        }
        runCatching { media.release() }
    }

    private fun releasePlayer() {
        player?.let { releaseInstance(it) }
        player = null
    }

    private fun reset() {
        player = null
        status = PlayStatus.Idle
        playingIndex = -1
    }
}
