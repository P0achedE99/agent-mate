package com.poachedegg.agentmate.ui.chat

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.provider.Settings
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.ExperimentalSharedTransitionApi
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.slideInVertically
import androidx.compose.animation.slideOutVertically
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.interaction.DragInteraction
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.ime
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.isImeVisible
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.ArrowBack
import androidx.compose.material.icons.automirrored.outlined.MenuBook
import androidx.compose.material.icons.filled.NotificationsActive
import androidx.compose.material.icons.filled.ThumbDown
import androidx.compose.material.icons.filled.ThumbUp
import androidx.compose.material.icons.filled.VolumeUp
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.Bolt
import androidx.compose.material.icons.outlined.ChatBubbleOutline
import androidx.compose.material.icons.outlined.Check
import androidx.compose.material.icons.outlined.CloudOff
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.ContentCopy
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Description
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material.icons.outlined.HourglassTop
import androidx.compose.material.icons.outlined.ImageNotSupported
import androidx.compose.material.icons.outlined.KeyboardArrowDown
import androidx.compose.material.icons.outlined.KeyboardArrowLeft
import androidx.compose.material.icons.outlined.KeyboardArrowRight
import androidx.compose.material.icons.outlined.Mic
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.Notifications
import androidx.compose.material.icons.outlined.MicOff
import androidx.compose.material.icons.outlined.Psychology
import androidx.compose.material.icons.outlined.Refresh
import androidx.compose.material.icons.outlined.RocketLaunch
import androidx.compose.material.icons.outlined.WarningAmber
import androidx.compose.material.icons.outlined.Settings
import androidx.compose.material.icons.outlined.Stop
import androidx.compose.material.icons.outlined.Timeline
import androidx.compose.material.icons.outlined.Tune
import androidx.compose.material.icons.outlined.ThumbDown
import androidx.compose.material.icons.outlined.ThumbUp
import androidx.compose.material.icons.outlined.VolumeOff
import androidx.compose.material.icons.outlined.VolumeUp
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.Badge
import androidx.compose.material3.BadgedBox
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import coil.compose.AsyncImage
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.notifications.badgeText
import com.poachedegg.agentmate.notifications.badgeVisible
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.ToolCallRecord
import com.poachedegg.agentmate.ui.components.AgentAvatar
import com.poachedegg.agentmate.ui.components.AgentPickerSheet
import com.poachedegg.agentmate.ui.components.agentThemeColorOrNone
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.GradientSendButton
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.MarkdownText
import com.poachedegg.agentmate.ui.components.StreamingCursor
import com.poachedegg.agentmate.model.AutomationRunCardAction
import com.poachedegg.agentmate.model.ReminderCardAction
import com.poachedegg.agentmate.model.TaskCardAction
import com.poachedegg.agentmate.ui.tasks.statusColor
import com.poachedegg.agentmate.ui.tasks.statusLabel
import com.poachedegg.agentmate.ui.components.parseApiDateTime
import com.poachedegg.agentmate.ui.components.toolLabel
import com.poachedegg.agentmate.ui.components.DrawerMenuButton
import com.poachedegg.agentmate.ui.layout.ChatContentMaxWidth
import com.poachedegg.agentmate.ui.navigation.LocalNavAnimatedVisibilityScope
import com.poachedegg.agentmate.ui.navigation.LocalSharedTransitionScope
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.time.format.DateTimeFormatter

// ---- 界面行为的纯逻辑口径（单测直接覆盖这些；组合层只负责呈现） ----

/** 思考块头部引导：思考进行中用动画光标，结束后换成静态图标（不再有任何动画） */
internal sealed interface ThinkingLead {
    data object AnimatedCursor : ThinkingLead
    data object StaticIcon : ThinkingLead
}

internal fun thinkingLead(thinkingActive: Boolean): ThinkingLead =
    if (thinkingActive) ThinkingLead.AnimatedCursor else ThinkingLead.StaticIcon

/** 思考结束只自动折叠一次；此后用户手动展开的状态（含滚出屏幕再滚回来重建）不被强制覆盖 */
internal fun shouldAutoCollapseThinking(thinkingActive: Boolean, alreadyCollapsed: Boolean): Boolean =
    !thinkingActive && !alreadyCollapsed

/**
 * 状态行秒数节拍：每秒重算一次「已用 N 秒」，随 [startedAtMs] 变化（新一轮生成）
 * 重置；0 = 未在生成，不跑循环。秒数口径见 [streamElapsedSeconds]（整条消息累计）。
 */
@Composable
internal fun rememberStreamElapsedSeconds(startedAtMs: Long): Int {
    var seconds by remember(startedAtMs) {
        mutableStateOf(streamElapsedSeconds(startedAtMs, System.currentTimeMillis()))
    }
    LaunchedEffect(startedAtMs) {
        if (startedAtMs <= 0L) return@LaunchedEffect
        while (isActive) {
            delay(1_000L)
            seconds = streamElapsedSeconds(startedAtMs, System.currentTimeMillis())
        }
    }
    return seconds
}

/** 状态行文案：生成中按阶段给「思考中/调用工具中 · N 秒」；null = 已过首字/已结束，回「思考过程」 */
@Composable
internal fun streamStatusLineText(phase: AgentStreamPhase?, elapsedSeconds: Int): String = when (phase) {
    AgentStreamPhase.Thinking ->
        pluralStringResource(R.plurals.chat_stream_status_thinking, elapsedSeconds, elapsedSeconds)
    AgentStreamPhase.ToolCalling ->
        pluralStringResource(R.plurals.chat_stream_status_tool, elapsedSeconds, elapsedSeconds)
    null -> stringResource(R.string.chat_thinking)
}

/**
 * 跟随滚动的挂起状态机（纯逻辑，单测覆盖）：跟随与否由挂起标志决定，
 * 不再从布局信息推导贴底——键盘弹出/输入区长高会把视口底边上移、锚点被推出
 * 视口，按布局推导会误判成「用户滚走了」。用户主动上滑（拖拽开始）是唯一暂停
 * 途径；发送新消息无条件恢复；松手或惯性停在绝对贴底（无法继续前滚）恢复。
 */
internal enum class FollowEvent { SEND_MESSAGE, DRAG_START, DRAG_STOP, DRAG_CANCEL, REACH_BOTTOM }

internal fun nextFollowSuspended(current: Boolean, event: FollowEvent, atStrictBottom: Boolean): Boolean =
    when (event) {
        FollowEvent.SEND_MESSAGE -> false
        FollowEvent.DRAG_START -> true
        FollowEvent.DRAG_STOP, FollowEvent.DRAG_CANCEL -> current && !atStrictBottom
        FollowEvent.REACH_BOTTOM -> false
    }

/** 跟随中的滚动判定：未挂起且列表非空才贴住末尾锚点（含输入区/键盘高度变化后的补滚） */
internal fun shouldFollowStream(followSuspended: Boolean, pathSize: Int): Boolean =
    !followSuspended && pathSize > 0

/** 「回到底部」按钮显隐：仅当用户主动上滑挂起了跟随 */
internal fun shouldShowScrollToBottom(followSuspended: Boolean, pathSize: Int): Boolean =
    pathSize > 0 && followSuspended

/** 块内滚动是否贴底（留一点像素容差）：贴底才自动跟随最新内容 */
internal fun isAtScrollBottom(offset: Int, maxOffset: Int, tolerancePx: Int = 4): Boolean =
    offset >= maxOffset - tolerancePx

/** 末尾零高度锚点 item 的下标（列表最后一项），是跟随与「回到底部」的滚动目标 */
internal fun chatAnchorIndex(totalItems: Int): Int = (totalItems - 1).coerceAtLeast(0)

/** 气泡最大宽度：不超过可用宽度的 80%，短内容自适应收窄 */
internal fun bubbleMaxWidth(availableWidth: Dp): Dp = availableWidth * 0.8f

/**
 * 通话入口的授权折算（纯逻辑，单测覆盖）：点了通话按钮才去申请权限
 * （pendingStart=true），系统弹窗授权成功后直接开始通话——部分 ROM
 * （MuMu 实测）不回调权限结果，只靠 ActivityResult 回调会漏掉这次开始；
 * 从系统设置返回的授权（pendingStart=false）不算，维持既有「只清说明」的口径。
 */
internal fun shouldAutoStartCall(pendingStart: Boolean, granted: Boolean): Boolean =
    pendingStart && granted

// ---- 语音输入按钮的按压决策（G3：按住说话 + 点一下开始/再点一下结束） ----

/** 按压状态机的相位：空闲 / 按住说话 / 点按切换模式（点一下开始、再点一下结束） */
internal enum class VoicePressPhase { IDLE, RECORDING_HOLD, RECORDING_TOGGLE }

/** 按压事件产生的动作 */
internal sealed interface VoicePressAction {
    data object Start : VoicePressAction
    data object Stop : VoicePressAction
    data object None : VoicePressAction
}

/** 按住短于该时长视为点按，松开后继续录音并进入点按切换模式 */
internal const val VOICE_TAP_MODE_MS = 300L

/** 按下：空闲时开始录音；点按切换模式下的再次按下是结束 */
internal fun onVoicePressDown(phase: VoicePressPhase): Pair<VoicePressPhase, VoicePressAction> =
    when (phase) {
        VoicePressPhase.IDLE -> VoicePressPhase.RECORDING_HOLD to VoicePressAction.Start
        VoicePressPhase.RECORDING_TOGGLE -> VoicePressPhase.IDLE to VoicePressAction.Stop
        // 手指还按着时的重复按下事件不重复触发
        VoicePressPhase.RECORDING_HOLD -> phase to VoicePressAction.None
    }

/** 松开：按住够久（真按住说话）就结束；短按转点按切换模式继续录 */
internal fun onVoicePressUp(phase: VoicePressPhase, heldMs: Long): Pair<VoicePressPhase, VoicePressAction> =
    when (phase) {
        VoicePressPhase.RECORDING_HOLD ->
            if (heldMs < VOICE_TAP_MODE_MS) {
                VoicePressPhase.RECORDING_TOGGLE to VoicePressAction.None
            } else {
                VoicePressPhase.IDLE to VoicePressAction.Stop
            }
        else -> phase to VoicePressAction.None
    }

/** 录到 120 秒上限的自动结束在任何相位都终止录音 */
internal fun onVoiceAutoStop(phase: VoicePressPhase): Pair<VoicePressPhase, VoicePressAction> =
    when (phase) {
        VoicePressPhase.RECORDING_HOLD, VoicePressPhase.RECORDING_TOGGLE ->
            VoicePressPhase.IDLE to VoicePressAction.Stop
        VoicePressPhase.IDLE -> phase to VoicePressAction.None
    }

/** 录音时长展示：分:秒（识别接口上限 120 秒，不会到小时级） */
internal fun formatVoiceDuration(durationMs: Long): String {
    val totalSeconds = durationMs / 1000
    // ROOT locale：纯数字计时不受系统语言（如阿拉伯数字变体）影响
    return String.format(java.util.Locale.ROOT, "%d:%02d", totalSeconds / 60, totalSeconds % 60)
}

// ---- 引用卡片（知识库引用） ----

/** 知识库引用与联网引用的区分：后端约定联网引用不带 knowledge_base_id */
internal fun isKnowledgeCitation(citation: Citation): Boolean = citation.knowledgeBaseId != null

/** 卡片标题行文案：文档标题 + 页码（页码文案已由资源格式化），无页码时只有标题 */
internal fun citationCardTitleLine(title: String, pageLabel: String?): String =
    if (pageLabel.isNullOrEmpty()) title else "$title · $pageLabel"

/** 卡片片段首行：按换行取第一行并去掉首尾空白；空片段不给第二行 */
internal fun citationSnippetFirstLine(snippet: String?): String? =
    snippet?.trim()
        ?.takeIf { it.isNotEmpty() }
        ?.lineSequence()
        ?.firstOrNull()
        ?.trim()
        ?.takeIf { it.isNotEmpty() }

/**
 * 对话页：消息树单路径渲染、SSE 流式（思考过程折叠、工具过程条、Markdown 正文、
 * 引用来源、图片附件）、停止、重新生成、点赞点踩、复制、编辑重发、删除消息、
 * 分支切换、贴底跟随滚动、409 会话锁提示、智能体切换抽屉（N3）、
 * 「+」扩展面板（输入栏精简后收编次要功能与直达入口）。
 */
@OptIn(ExperimentalSharedTransitionApi::class, ExperimentalFoundationApi::class, ExperimentalLayoutApi::class)
@Composable
fun ChatScreen(
    sessionId: String,
    onBack: () -> Unit,
    /** 顶栏铃铛：进入通知中心（N7） */
    onOpenNotifications: () -> Unit = {},
    /** 「+」面板的跳转条目（速记/记账/待办）：按路由字符串导航 */
    onOpenRoute: (String) -> Unit = {},
    /**
     * automation_run 卡的「查看运行记录」：跳自动化页并按 ID 打开运行记录抽屉
     * （id 与名称经路由查询参数带给自动化页）。
     */
    onOpenAutomationRuns: (com.poachedegg.agentmate.model.MessageCard) -> Unit = {},
    /** task 卡的点击：进子 agent 任务详情页（taskId 为卡片里的任务 ID） */
    onOpenTask: (String) -> Unit = {},
    /**
     * 顶级入口（主对话 / 抽屉「置顶·最近」进入，2026-11-28 导航重构）：
     * 左上角是汉堡按钮而非返回箭头，按返回键把应用退到后台
     */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    /** 抽屉是否展开：展开时顶级的返回键先关抽屉，不退后台 */
    drawerOpen: Boolean = false,
    viewModel: ChatViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val traceState by viewModel.traceState.collectAsStateWithLifecycle()
    val agents by viewModel.agents.collectAsStateWithLifecycle()
    // 通知角标（N7）：铃铛未读数，进页时以服务端口径校正一次
    val badgeViewModel: com.poachedegg.agentmate.ui.notifications.NotificationBadgeViewModel = hiltViewModel()
    val unreadCount by badgeViewModel.unreadCount.collectAsStateWithLifecycle()
    LaunchedEffect(Unit) { badgeViewModel.refreshBadge() }
    val autoReadEnabled by viewModel.autoReadEnabled.collectAsStateWithLifecycle()
    val speech by viewModel.speech.collectAsStateWithLifecycle()
    val voiceInput by viewModel.voiceInput.collectAsStateWithLifecycle()
    // 语音通话（G5/N6 通话部分）：非空即挂全屏覆盖层
    val callSession by viewModel.callSession.collectAsStateWithLifecycle()
    val callSensitivity by viewModel.callSensitivity.collectAsStateWithLifecycle()
    val listState = rememberLazyListState()
    val scope = rememberCoroutineScope()
    val snackbar = remember { SnackbarHostState() }
    val clipboard = LocalClipboardManager.current

    // 相册保存相关提示的专用 Snackbar 通道：「正在下载…」还在展示时结果提示
    // 到达就顶掉前一条（本地下载快时两条会背靠背，showSnackbar 串行等待会把
    // 结果压到 Short 时长之后）
    var gallerySnackbarJob by remember { mutableStateOf<kotlinx.coroutines.Job?>(null) }
    fun showGallerySnackbar(text: String) {
        gallerySnackbarJob?.cancel()
        gallerySnackbarJob = scope.launch { snackbar.showSnackbar(text) }
    }

    // 一次性事件：会话被删除时返回列表；记忆开关/语音输入的即时提示
    val eventContext = LocalContext.current
    LaunchedEffect(Unit) {
        viewModel.events.collect { event ->
            when (event) {
                ChatUiEvent.NavigateBack -> onBack()
                is ChatUiEvent.MemoryEnabledChanged -> snackbar.showSnackbar(
                    eventContext.getString(
                        if (event.enabled) R.string.chat_memory_on_toast else R.string.chat_memory_off_toast,
                    ),
                )
                ChatUiEvent.VoiceAutoStopped -> snackbar.showSnackbar(
                    eventContext.getString(R.string.chat_voice_max_duration),
                )
                // 提醒卡片动作成功的轻提示（T1）：完成与推迟共用一条文案
                is ChatUiEvent.ReminderActionSucceeded -> snackbar.showSnackbar(
                    eventContext.getString(
                        if (event.action == com.poachedegg.agentmate.model.ReminderCardAction.COMPLETE) {
                            R.string.chat_reminder_done_toast
                        } else {
                            R.string.chat_reminder_snoozed_toast
                        },
                    ),
                )
                // 导出 Word 完成（S15）：直接交系统分享面板；成功不另弹提示——
                // 分享面板本身就是反馈。文件已由仓库层落在 cacheDir/exports/（FileProvider 暴露的路径）
                is ChatUiEvent.WordExported -> com.poachedegg.agentmate.ui.common.shareExportFile(
                    eventContext,
                    event.file,
                    mimeType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
                    chooserTitle = eventContext.getString(R.string.chat_export_share_title),
                )
                // 导出失败就地提示：会话不存在 / 超时有专属文案，其余透传后端中文说明
                is ChatUiEvent.WordExportFailed -> snackbar.showSnackbar(
                    when (event.kind) {
                        WordExportFailure.NOT_FOUND -> eventContext.getString(R.string.chat_export_not_found)
                        WordExportFailure.TIMEOUT -> eventContext.getString(R.string.chat_export_timeout)
                        WordExportFailure.OTHER ->
                            event.message?.takeIf { it.isNotBlank() }
                                ?: eventContext.getString(R.string.error_request_failed)
                    },
                )
                // 长按保存到相册的收尾：成功 / 过期 / 失败各有中文文案；
                // 走专用通道顶掉「正在下载…」，不在 Snackbar 上排队
                is ChatUiEvent.MediaGallerySaved -> showGallerySnackbar(
                    when (val result = event.result) {
                        is com.poachedegg.agentmate.data.media.GallerySaveResult.Saved ->
                            eventContext.getString(R.string.chat_media_saved_to_gallery)
                        com.poachedegg.agentmate.data.media.GallerySaveResult.Expired ->
                            eventContext.getString(R.string.chat_media_gallery_expired)
                        is com.poachedegg.agentmate.data.media.GallerySaveResult.Failed ->
                            result.message?.takeIf { it.isNotBlank() }
                                ?: eventContext.getString(R.string.chat_media_gallery_failed)
                    },
                )
            }
        }
    }

    // ---- 长按「保存到相册」收口（媒体长按菜单统一走这里）：离线 / 过期预判、
    // 权限（API 26~28）与「正在下载」提示都在这一段处理，媒体组件只递请求 ----

    // 权限框期间的请求暂存（rememberSaveable 按字段拆存：权限框期间页面重建，
    // 授权回来后请求不静默丢失；data class 非 Parcelable，与列表选择同一拆法）
    var pendingSaveFileId by rememberSaveable { mutableStateOf<String?>(null) }
    var pendingSaveKindName by rememberSaveable { mutableStateOf<String?>(null) }
    var pendingSaveMime by rememberSaveable { mutableStateOf<String?>(null) }
    var pendingSaveFileName by rememberSaveable { mutableStateOf<String?>(null) }
    var pendingSaveHasLocal by rememberSaveable { mutableStateOf(false) }
    var pendingSaveExpired by rememberSaveable { mutableStateOf(false) }
    fun readPendingGallerySave(): GallerySaveRequest? = pendingSaveFileId?.let { fileId ->
        GallerySaveRequest(
            fileId = fileId,
            // valueOf 遇脏值（旧版本写入的未知枚举名等）会抛异常：按名字兜底回 IMAGE
            kind = com.poachedegg.agentmate.data.media.MediaKind.entries
                .firstOrNull { it.name == pendingSaveKindName }
                ?: com.poachedegg.agentmate.data.media.MediaKind.IMAGE,
            mime = pendingSaveMime,
            fileName = pendingSaveFileName,
            hasLocalFile = pendingSaveHasLocal,
            expired = pendingSaveExpired,
        )
    }

    fun storePendingGallerySave(value: GallerySaveRequest?) {
        pendingSaveFileId = value?.fileId
        pendingSaveKindName = value?.kind?.name
        pendingSaveMime = value?.mime
        pendingSaveFileName = value?.fileName
        pendingSaveHasLocal = value?.hasLocalFile ?: false
        pendingSaveExpired = value?.expired ?: false
    }
    // 系统永久拒绝（不再弹权限框）时的说明弹窗：只有这一种拒绝才引导去设置
    var galleryPermissionDenied by remember { mutableStateOf(false) }

    /** 离线 / 过期预判：拦下的直接提示不发请求；返回 false 表示已拦截 */
    fun precheckGallerySave(request: GallerySaveRequest): Boolean {
        // 离线且没有本地文件：明确提示，不发起下载（不让用户卡在「正在下载」）
        if (!request.hasLocalFile && state.isOffline) {
            showGallerySnackbar(eventContext.getString(R.string.chat_media_gallery_offline))
            return false
        }
        // 服务端已过期且本地没有：直接提示，不发必失败的下载
        if (!request.hasLocalFile && request.expired) {
            showGallerySnackbar(eventContext.getString(R.string.chat_media_gallery_expired))
            return false
        }
        return true
    }

    fun performGallerySave(request: GallerySaveRequest) {
        // 本地没有要先经内容接口下载：给进行中提示，结果随后由事件弹出（顶掉本条）
        if (!request.hasLocalFile) {
            showGallerySnackbar(eventContext.getString(R.string.chat_media_gallery_downloading))
        }
        viewModel.saveAttachmentToGallery(request.fileId, request.kind, request.mime, request.fileName)
    }

    val galleryPermissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { granted ->
        val request = readPendingGallerySave()
        storePendingGallerySave(null)
        if (granted && request != null) {
            // 权限框期间可能已断网 / 过期：授权回来重做一次预判，拦下必失败的下载
            if (precheckGallerySave(request)) performGallerySave(request)
        } else if (!granted) {
            // 与录音权限同一套口径（见 VoiceNoteRecordScreen）：拒绝后系统还会再弹框
            // （shouldShowRequestPermissionRationale = true）就只做应用内说明，用户下次
            // 长按可再授权；不再弹框（永久拒绝）才引导去系统设置
            val activity = eventContext as? android.app.Activity
            val permanentlyDenied = activity != null &&
                !androidx.core.app.ActivityCompat.shouldShowRequestPermissionRationale(
                    activity,
                    Manifest.permission.WRITE_EXTERNAL_STORAGE,
                )
            if (permanentlyDenied) {
                galleryPermissionDenied = true
            } else {
                showGallerySnackbar(eventContext.getString(R.string.chat_media_gallery_permission_denied))
            }
        }
    }

    fun requestGallerySave(request: GallerySaveRequest) {
        // 离线 / 过期预判先于申请权限：必失败的保存不必先弹权限框
        if (!precheckGallerySave(request)) return
        // 写公共相册只有 Android 9 及以下需要存储权限（29+ 走 MediaStore 免权限）
        val needsPermission = android.os.Build.VERSION.SDK_INT < 29 &&
            androidx.core.content.ContextCompat.checkSelfPermission(
                eventContext,
                Manifest.permission.WRITE_EXTERNAL_STORAGE,
            ) != PackageManager.PERMISSION_GRANTED
        if (needsPermission) {
            storePendingGallerySave(request)
            galleryPermissionLauncher.launch(Manifest.permission.WRITE_EXTERNAL_STORAGE)
        } else {
            performGallerySave(request)
        }
    }

    if (galleryPermissionDenied) {
        AlertDialog(
            onDismissRequest = { galleryPermissionDenied = false },
            title = { Text(stringResource(R.string.chat_media_save_to_gallery)) },
            text = { Text(stringResource(R.string.chat_media_gallery_permission_rationale)) },
            confirmButton = {
                TextButton(onClick = {
                    galleryPermissionDenied = false
                    eventContext.startActivity(
                        Intent(
                            Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
                            Uri.fromParts("package", eventContext.packageName, null),
                        ),
                    )
                }) {
                    Text(stringResource(R.string.chat_media_gallery_open_settings))
                }
            },
            dismissButton = {
                TextButton(onClick = { galleryPermissionDenied = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    // 系统分享带入（P1）：只在页面可见（lifecycle ≥ STARTED）时收集待带入草稿并触发
    // 取走；主对话页调用才生效（ViewModel 里按主对话 id 把关），返回栈深处的对话页
    // 不收集也不会抢走草稿
    val pendingShare by viewModel.pendingShare.collectAsStateWithLifecycle()
    LaunchedEffect(pendingShare) {
        if (pendingShare != null) viewModel.consumePendingShare()
    }
    // 带入成功提示按状态序号触发（P2-1）：冷启动 / 登录后带入 / 从别的页面回到
    // 主对话三条路径都不受一次性事件订阅时机影响。已提示序号随界面保存
    // （rememberSaveable）：同一序号在往返通知中心等页面时不会重弹，新带入才弹
    var shownPrefillSeq by androidx.compose.runtime.saveable.rememberSaveable {
        androidx.compose.runtime.mutableIntStateOf(0)
    }
    LaunchedEffect(state.prefillSeq) {
        if (state.prefillSeq > shownPrefillSeq) {
            shownPrefillSeq = state.prefillSeq
            snackbar.showSnackbar(eventContext.getString(R.string.share_inbound_prefilled))
        }
    }

    // 桌面小组件「提问」入口的聚焦请求（与分享带入同一套状态序号机制）：
    // 页面可见时收集并取走请求；序号前进后的聚焦动作在键盘控制器就绪后执行
    // （见下方 focusSeq 副作用）
    val pendingInputFocus by viewModel.pendingInputFocus.collectAsStateWithLifecycle()
    LaunchedEffect(pendingInputFocus) {
        if (pendingInputFocus != null) viewModel.consumePendingInputFocus()
    }
    var shownFocusSeq by androidx.compose.runtime.saveable.rememberSaveable {
        androidx.compose.runtime.mutableIntStateOf(0)
    }
    val inputFocusRequester = remember { androidx.compose.ui.focus.FocusRequester() }

    // 行内错误提示（含 409 会话锁的中文说明原样上屏）；文案解析须在组合期完成
    // （text() 是 @Composable）。存储超限（413/11310）带「去清理」动作：点了直接
    // 进「账号与数据」的存储卡片——确定性失败重试无意义，不像其它错误只给文案
    val actionError = state.actionError
    val quotaMessage = (actionError as? ChatUiError.StorageQuota)?.message
    val actionErrorText = if (quotaMessage != null) null else actionError?.text()
    val goCleanStorageText = stringResource(R.string.common_go_clean_storage)
    LaunchedEffect(actionError) {
        when {
            quotaMessage != null -> {
                val result = snackbar.showSnackbar(quotaMessage, actionLabel = goCleanStorageText)
                viewModel.clearActionError()
                if (result == androidx.compose.material3.SnackbarResult.ActionPerformed) {
                    onOpenRoute(com.poachedegg.agentmate.ui.navigation.Routes.ACCOUNT_DATA)
                }
            }
            actionErrorText != null -> {
                snackbar.showSnackbar(actionErrorText)
                viewModel.clearActionError()
            }
        }
    }

    // 跟随挂起状态：只有用户主动上滑才置位；发送新消息、点「回到底部」、滑回贴底都解除。
    // 不从布局推导贴底：键盘弹出/输入区长高会移动视口底边，把锚点挤出视口导致误判
    val followSuspended = remember { mutableStateOf(false) }
    val dragInProgress = remember { mutableStateOf(false) }

    // 拖拽即挂起跟随；拖拽中在底部小幅回抖不算恢复，松手结算
    LaunchedEffect(listState) {
        listState.interactionSource.interactions.collect { interaction ->
            when (interaction) {
                is DragInteraction.Start -> {
                    dragInProgress.value = true
                    followSuspended.value =
                        nextFollowSuspended(followSuspended.value, FollowEvent.DRAG_START, false)
                }
                is DragInteraction.Stop, is DragInteraction.Cancel -> {
                    dragInProgress.value = false
                    followSuspended.value = nextFollowSuspended(
                        followSuspended.value,
                        if (interaction is DragInteraction.Stop) FollowEvent.DRAG_STOP else FollowEvent.DRAG_CANCEL,
                        !listState.canScrollForward,
                    )
                }
            }
        }
    }
    // 松手后惯性滚到贴底也要恢复跟随
    LaunchedEffect(listState, dragInProgress) {
        snapshotFlow { listState.canScrollForward }
            .collect { canForward ->
                if (!canForward && !dragInProgress.value) {
                    followSuspended.value =
                        nextFollowSuspended(followSuspended.value, FollowEvent.REACH_BOTTOM, true)
                }
            }
    }

    // 生成中、刚生成完（新增操作行/用量行会把列表撑高）都跟随到末尾锚点。
    // 滚动目标用锚点（滚到最后一条消息只会把消息顶部对齐视口）；瞬时滚动避免增量动画互相打断。
    // thinkingToggleSeq：流式消息上手动展开/收起思考文字也会改变列表高度，而思考
    // 停顿或「调用工具中」期间没有增量来触发补滚——展开切换并入触发键，贴底时
    // 点开思考文字才能滚进视口
    var thinkingToggleSeq by remember { androidx.compose.runtime.mutableIntStateOf(0) }
    val lastMessage = state.path.lastOrNull()
    LaunchedEffect(
        state.path.size,
        lastMessage?.id,
        lastMessage?.content?.length,
        lastMessage?.reasoningContent?.length,
        lastMessage?.toolCalls?.size,
        lastMessage?.usage,
        state.isStreaming,
        thinkingToggleSeq,
    ) {
        if (shouldFollowStream(followSuspended.value, state.path.size)) {
            listState.scrollToItem(chatAnchorIndex(listState.layoutInfo.totalItemsCount))
        }
    }

    // 滚到顶部附近自动加载更早消息；拼页后把视口留在原第一条上
    val pendingAnchor = remember { mutableStateOf(false) }
    val prevCount = remember { mutableStateOf(-1) }
    LaunchedEffect(listState) {
        snapshotFlow { listState.firstVisibleItemIndex }
            .collect { index ->
                if (index <= 1 && state.hasMore && !state.isLoadingMore && !state.isStreaming) {
                    pendingAnchor.value = true
                    viewModel.loadEarlier()
                }
            }
    }
    LaunchedEffect(state.path.size) {
        val prev = prevCount.value
        if (prev > 0 && state.path.size > prev && pendingAnchor.value) {
            // +1：头部加载项常驻占位，消息从下标 1 开始
            listState.scrollToItem(1 + state.path.size - prev)
            pendingAnchor.value = false
        }
        prevCount.value = state.path.size
    }

    // 空态要展示开场白与推荐问题：完整的 Agent 模型在智能体列表里，会话就绪后按需拉一次
    LaunchedEffect(state.conversation?.id) {
        if (state.conversation != null) viewModel.ensureAgentsLoaded()
    }
    // 回到前台刷新费用行（B 费用行）：ON_RESUME 也覆盖首次进入，重复拉取幂等
    val lifecycleOwner = androidx.compose.ui.platform.LocalLifecycleOwner.current
    androidx.compose.runtime.DisposableEffect(lifecycleOwner) {
        val observer = androidx.lifecycle.LifecycleEventObserver { _, event ->
            if (event == androidx.lifecycle.Lifecycle.Event.ON_RESUME) viewModel.refreshUsageSummary()
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }
    // 提示词变量入口要先知道智能体声明了哪些变量：会话就绪后按需拉一次；
    // 没有声明变量时入口整个隐藏，避免弹出只剩「取消/保存」的空对话框
    LaunchedEffect(state.conversation?.agentId) {
        if (state.conversation != null) viewModel.ensureAgentVariables()
    }
    val currentAgent = state.conversation?.let { c -> agents.firstOrNull { it.id == c.agentId } }

    // 选图（系统相册，最多 9 张）：压缩在 IO 协程做，完成后交给 ViewModel 上传
    val pickContext = LocalContext.current
    val pickImages = rememberLauncherForActivityResult(
        ActivityResultContracts.PickMultipleVisualMedia(maxItems = 9),
    ) { uris ->
        uris.take(9).forEach { uri ->
            scope.launch {
                val bytes = withContext(Dispatchers.IO) {
                    com.poachedegg.agentmate.ui.chat.ImageUtils.compress(pickContext, uri)
                }
                if (bytes != null) viewModel.onImageBytesReady(bytes)
            }
        }
    }

    // 选文档（系统文件选择器）：先按元数据做本地预判（数量/大小/扩展名），
    // 通过后再读字节交给 ViewModel 上传；大小拿不到时读字节后按真实大小预判
    val pickDocument = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenDocument(),
    ) { uri ->
        if (uri != null) {
            scope.launch {
                val name = withContext(Dispatchers.IO) { documentDisplayName(pickContext, uri) }
                    ?: return@launch
                val size = withContext(Dispatchers.IO) { documentSize(pickContext, uri) }
                if (size >= 0) {
                    val localId = viewModel.onDocumentPicked(name, size) ?: return@launch
                    val bytes = withContext(Dispatchers.IO) { readDocumentBytes(pickContext, uri) }
                    viewModel.onDocumentBytesReady(localId, bytes)
                } else {
                    // 提供方没给大小：读出字节后按真实大小预判；读不出字节就没有可发的东西
                    val bytes = withContext(Dispatchers.IO) { readDocumentBytes(pickContext, uri) }
                        ?: return@launch
                    val localId = viewModel.onDocumentPicked(name, bytes.size.toLong()) ?: return@launch
                    viewModel.onDocumentBytesReady(localId, bytes)
                }
            }
        }
    }

    var deleteTarget by remember { mutableStateOf<ChatMessage?>(null) }
    var showAgentSheet by remember { mutableStateOf(false) }
    var showVariablesDialog by remember { mutableStateOf(false) }
    var showChatSettingsSheet by remember { mutableStateOf(false) }
    // 手绘白板（S20）：「＋」面板的手绘条目打开，加入对话走图片附件同一条路径
    var showWhiteboard by remember { mutableStateOf(false) }

    // 「+」扩展面板（纯逻辑状态机在 ChatPlusPanel.kt，单测覆盖）：
    // 只有「+」按钮翻转开关；键盘弹出、点面板外、返回键、条目点击、切会话都收起。
    // 面板与键盘互斥（二选一）：展开时收起键盘，键盘弹出时面板让位
    var plusPanelVisible by rememberSaveable { mutableStateOf(false) }
    val keyboardController = LocalSoftwareKeyboardController.current
    fun updatePlusPanel(event: PlusPanelEvent) {
        plusPanelVisible = nextPlusPanelVisible(plusPanelVisible, event)
    }
    // 键盘弹出时面板收起（互斥）：监听 IME 可见性翻转
    val imeVisible = WindowInsets.isImeVisible
    LaunchedEffect(imeVisible) {
        if (imeVisible && plusPanelVisible) updatePlusPanel(PlusPanelEvent.KEYBOARD_SHOWN)
    }
    // 桌面小组件「提问」入口的聚焦副作用：输入框获得焦点并弹出键盘。
    // 放在键盘控制器声明之后（取它做 show），序号随界面保存，往返页面不重聚焦。
    // 冷启动时窗口可能尚未获得焦点，直接 requestFocus 会被忽略——没获焦就挂到
    // 视图的消息队列上，等窗口获焦后的下一拍再请求
    val composeView = androidx.compose.ui.platform.LocalView.current
    LaunchedEffect(state.focusSeq) {
        if (state.focusSeq > shownFocusSeq) {
            shownFocusSeq = state.focusSeq
            val focusAndShowKeyboard = {
                inputFocusRequester.requestFocus()
                keyboardController?.show()
            }
            if (composeView.hasWindowFocus()) focusAndShowKeyboard() else composeView.post { focusAndShowKeyboard() }
        }
    }
    // 切换会话（sessionId 变化）时面板收起
    LaunchedEffect(sessionId) {
        if (plusPanelVisible) updatePlusPanel(PlusPanelEvent.SESSION_SWITCHED)
    }
    // 顶级会话（主对话 / 抽屉「置顶·最近」进入）按返回键把应用退到后台，不退出会话；
    // 抽屉开着时先关抽屉（交给抽屉的返回处理），面板展开时先收面板，
    // 手绘白板开着时由白板自身的返回处理接管（有未加入笔迹先弹丢弃确认）
    val activity = androidx.activity.compose.LocalActivity.current
    BackHandler(enabled = topLevel && !drawerOpen && !plusPanelVisible && !showWhiteboard) {
        activity?.moveTaskToBack(true)
    }
    // 面板展开时按返回键只收面板，不退出会话
    BackHandler(enabled = plusPanelVisible) { updatePlusPanel(PlusPanelEvent.BACK_PRESSED) }

    val sharedScope = LocalSharedTransitionScope.current
    val animatedScope = LocalNavAnimatedVisibilityScope.current
    val headerModifier = if (sharedScope != null && animatedScope != null) {
        with(sharedScope) {
            Modifier.sharedElement(
                rememberSharedContentState(key = "session-$sessionId"),
                animatedVisibilityScope = animatedScope,
            )
        }
    } else {
        Modifier
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbar) },
        containerColor = MaterialTheme.colorScheme.surface,
        // 输入区放 bottomBar 槽位：Snackbar 出现在它上方，消息列表也不再被它盖住。
        // 大屏限宽居中：输入栏与消息区同宽（ChatContentMaxWidth），不在平板上拉满整行
        bottomBar = {
            Box(modifier = Modifier.fillMaxWidth(), contentAlignment = Alignment.BottomCenter) {
                Column(modifier = Modifier.widthIn(max = ChatContentMaxWidth)) {
                    // 会话费用行（B）：输入栏上方；未拉到 / 拉取失败时整行不渲染
                    state.usageSummary?.let { summary ->
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(horizontal = Spacing.xl, vertical = 2.dp),
                        ) {
                            Text(
                                // 离线（OfflineMode）：请求失败不把数值冲成 0，用「-」占位
                                text = if (state.isOffline) {
                                    stringResource(R.string.chat_usage_offline)
                                } else {
                                    stringResource(
                                        R.string.chat_usage_summary,
                                        summary.inputTokens,
                                        summary.outputTokens,
                                        costDisplayText(summary.cost),
                                    )
                                },
                                style = MaterialTheme.typography.labelSmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                modifier = Modifier.weight(1f),
                            )
                            // 待对账提示（很轻）：unbilled_calls > 0 才显示；离线时不展示
                            if (summary.unbilledCalls > 0 && !state.isOffline) {
                                Text(
                                    text = stringResource(R.string.chat_usage_pending, summary.unbilledCalls),
                                    style = MaterialTheme.typography.labelSmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.7f),
                                )
                            }
                        }
                    }
                    // 「+」扩展面板：从下往上推出、把消息区顶上去（bottomBar 变高 →
                    // Scaffold 底边距变大 → 下方既有跟随逻辑补滚锚点保持贴底，不破坏
                    // 「输入区变高时保持贴底」的状态机）；动画为自下滑入 + 淡入
                    AnimatedVisibility(
                        visible = plusPanelVisible,
                        enter = slideInVertically { it } + fadeIn(),
                        exit = slideOutVertically { it } + fadeOut(),
                    ) {
                        ChatPlusPanel(
                            speakEnabled = speakableAnswerId(state.path, state.isStreaming) != null,
                            onEntryClick = { entry ->
                                // 条目点击先收起面板：跳走的先收再跳，选图/选文档回来面板也是收起态
                                updatePlusPanel(PlusPanelEvent.ITEM_CLICKED)
                                when (entry) {
                                    ChatPlusEntry.IMAGE -> pickImages.launch(
                                        PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly),
                                    )
                                    ChatPlusEntry.DOCUMENT -> pickDocument.launch(DOCUMENT_MIME_TYPES)
                                    // 手绘白板：就地打开弹层（键盘已随面板收起）
                                    ChatPlusEntry.DRAW -> showWhiteboard = true
                                    // 通话条目在面板内部先过麦克风权限，放行后才到这
                                    ChatPlusEntry.CALL -> viewModel.startCall()
                                    ChatPlusEntry.SPEAK ->
                                        speakableAnswerId(state.path, state.isStreaming)?.let(viewModel::toggleSpeech)
                                    // 速记/记账/待办：先收起面板再跳对应页面
                                    else -> plusEntryRoute(entry)?.let(onOpenRoute)
                                }
                            },
                        )
                    }
                    ChatInputBar(
                        state = state,
                        voiceInput = voiceInput,
                        plusPanelVisible = plusPanelVisible,
                        focusRequester = inputFocusRequester,
                        onDraftChange = viewModel::setDraft,
                        onCancelEdit = viewModel::cancelEdit,
                        onRemoveImage = viewModel::removePendingImage,
                        onRemoveDocument = viewModel::removePendingDocument,
                        onRetryDocument = viewModel::retryDocumentUpload,
                        onVoiceStart = viewModel::startVoiceInput,
                        onVoiceStop = viewModel::stopVoiceInput,
                        onRetryVoice = viewModel::retryVoiceRecognition,
                        onDismissVoiceError = viewModel::dismissVoiceError,
                        onPlusToggle = {
                            val opening = !plusPanelVisible
                            plusPanelVisible = nextPlusPanelVisible(plusPanelVisible, PlusPanelEvent.TOGGLE_BUTTON)
                            // 展开时收起键盘：面板与键盘互斥（二选一）
                            if (opening) keyboardController?.hide()
                        },
                        onSend = {
                            // 发送即无条件恢复跟随（清挂起，内容 key 变化后补滚锚点）：
                            // 新消息与生成内容都在视口下方，不恢复会停在上一条回答的结尾
                            followSuspended.value =
                                nextFollowSuspended(followSuspended.value, FollowEvent.SEND_MESSAGE, false)
                            viewModel.send()
                        },
                        onStop = viewModel::stop,
                    )
                }
            }
        },
    ) { padding ->
        // 处于跟随时输入区/键盘高度变化（多行输入、键盘弹收）会把可视区底边上移，
        // 补滚一次锚点保持贴底；挂起（用户在看历史）时不打扰
        val bottomInset = padding.calculateBottomPadding()
        val imeBottom = WindowInsets.ime.getBottom(LocalDensity.current)
        LaunchedEffect(bottomInset, imeBottom) {
            if (shouldFollowStream(followSuspended.value, state.path.size)) {
                listState.scrollToItem(chatAnchorIndex(listState.layoutInfo.totalItemsCount))
            }
        }
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .statusBarsPadding(),
        ) {
            ChatHeader(
                title = state.conversation?.title.orEmpty(),
                agentName = state.conversation?.agent?.name.orEmpty(),
                agentAvatarUrl = state.conversation?.agent?.avatarUrl,
                agentThemeColorHex = state.conversation?.agent?.themeColor,
                headerModifier = headerModifier,
                showVariablesEntry = state.declaredVariables.isNotEmpty(),
                unreadCount = unreadCount,
                topLevel = topLevel,
                onBack = onBack,
                onOpenDrawer = onOpenDrawer,
                onOpenNotifications = onOpenNotifications,
                onOpenAgentSheet = {
                    viewModel.ensureAgentsLoaded()
                    showAgentSheet = true
                },
                onOpenVariables = {
                    viewModel.ensureAgentVariables()
                    showVariablesDialog = true
                },
                onOpenSettings = { showChatSettingsSheet = true },
                // 导出 Word 进行中（或回答生成中）禁用菜单项，防并发重复导出
                exportWordEnabled = !state.exporting && !state.isStreaming,
                onExportWord = {
                    val exportDir = java.io.File(eventContext.cacheDir, "exports")
                    viewModel.exportWord(exportDir)
                },
            )

            // 离线提示条（离线缓存）：不阻塞浏览，随重连刷新消失；文案四口径——
            // 服务器繁忙（限流/5xx，自动退避重试中）、繁忙已用尽（请稍后重试）、
            // 连不上服务器（带「重试」）、真断网
            if (state.isOffline) {
                com.poachedegg.agentmate.ui.components.OfflineBanner(
                    text = stringResource(
                        when {
                            state.serverBusy && !state.serverBusyExhausted -> R.string.chat_server_busy_banner
                            state.serverBusy -> R.string.chat_server_busy_stalled
                            state.offlineServerUnreachable -> R.string.offline_banner_server
                            else -> R.string.offline_banner_content
                        },
                    ),
                    onRetry = viewModel::retry,
                    modifier = Modifier.padding(horizontal = Spacing.xl, vertical = Spacing.xs),
                )
            }

            when {
                state.isLoading -> LoadingView(Modifier.weight(1f))
                state.pageError != null -> ErrorView(
                    message = state.pageError.orEmpty(),
                    modifier = Modifier.weight(1f),
                    onRetry = viewModel::retry,
                )
                else -> {
                    Box(
                        Modifier
                            .weight(1f)
                            // 点面板外的消息区也收起面板（消息气泡等子组件自己消费的点击不冒泡，属正常）
                            .pointerInput(Unit) {
                                detectTapGestures {
                                    if (plusPanelVisible) updatePlusPanel(PlusPanelEvent.TAP_OUTSIDE)
                                }
                            },
                    ) {
                        // 个性化：聊天背景图（只作用于消息区，抽屉/列表/其它页面不应用）
                        val chatBackground by viewModel.chatBackground.collectAsStateWithLifecycle()
                        ChatBackgroundLayer(prefs = chatBackground)
                        LazyColumn(
                            state = listState,
                            // 大屏限宽：消息列表水平居中收在 ChatContentMaxWidth 内，
                            // 气泡宽度随之受控（bubbleMaxWidth 按容器宽计算）
                            modifier = Modifier
                                .align(Alignment.TopCenter)
                                .widthIn(max = ChatContentMaxWidth)
                                .fillMaxSize(),
                            contentPadding = PaddingValues(horizontal = Spacing.xl, vertical = Spacing.sm),
                            verticalArrangement = Arrangement.spacedBy(Spacing.sm),
                        ) {
                            // 头部加载项：常驻占位（非加载时零高度），避免显隐时整个列表跳动
                            item(key = "load-earlier") {
                                if (state.isLoadingMore) {
                                    Row(
                                        modifier = Modifier.fillMaxWidth(),
                                        horizontalArrangement = Arrangement.Center,
                                    ) {
                                        Text(
                                            text = stringResource(R.string.chat_loading_earlier),
                                            style = MaterialTheme.typography.labelMedium,
                                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                                        )
                                    }
                                }
                            }
                            items(state.path, key = { it.id }) { message ->
                                // 补判 GENERATING：重新生成到 message.start 之间，末尾还挂着
                                // 旧回答（已完成的兄弟分支父级或旧叶子），不能当成流式消息
                                // 渲染「正在输入」，否则和下方先行状态行重复
                                val streamingMessage = state.isStreaming &&
                                    message.id == state.path.lastOrNull()?.id &&
                                    message.role == MessageRole.ASSISTANT &&
                                    message.status == MessageStatus.GENERATING
                                MessageItem(
                                    message = message,
                                    branch = state.branchInfo[message.id],
                                    attachmentUrls = state.attachmentUrls,
                                    isStreamingMessage = streamingMessage,
                                    streamStartedAtMs = state.streamStartedAtMs,
                                    speech = speech,
                                    autoReadEnabled = autoReadEnabled,
                                    onAutoReadToggle = viewModel::setAutoReadEnabled,
                                    reminderCard = state.reminderCards[message.id],
                                    requestAttachmentUrl = viewModel::ensureAttachmentUrl,
                                    mediaFiles = state.mediaFiles,
                                    offline = state.isOffline,
                                    onTouchMedia = viewModel::touchMedia,
                                    onSwitchBranch = viewModel::switchBranch,
                                    onRegenerate = viewModel::regenerate,
                                    onRate = viewModel::rate,
                                    onCopy = { text -> clipboard.setText(AnnotatedString(text)) },
                                    onEdit = viewModel::startEdit,
                                    onDelete = { deleteTarget = it },
                                    onToggleSpeech = viewModel::toggleSpeech,
                                    onPauseSpeech = viewModel::pauseSpeech,
                                    onResumeSpeech = viewModel::resumeSpeech,
                                    onStopSpeech = viewModel::stopSpeech,
                                    onAnswerConfirm = viewModel::answerConfirm,
                                    onReminderAction = viewModel::onReminderAction,
                                    onClearReminderError = viewModel::clearReminderError,
                                    onOpenAutomationRuns = onOpenAutomationRuns,
                                    taskCardStatus = state.taskCardStatuses[message.card?.taskId],
                                    taskConfirmState = state.taskConfirmCards[message.id],
                                    onAnswerTaskConfirm = viewModel::answerTaskConfirm,
                                    onOpenTask = onOpenTask,
                                    // 长按图片/视频「保存到相册」：请求对象由媒体组件组装
                                    onSaveToGallery = ::requestGallerySave,
                                    // 运行轨迹入口（调试模式）：显隐口径在 MessageTraceLogic（纯函数）
                                    traceAvailable = traceEntryVisible(
                                        debugMode = state.debugMode,
                                        offline = state.isOffline,
                                        message = message,
                                        isStreamingMessage = streamingMessage,
                                    ),
                                    onOpenTrace = viewModel::openTrace,
                                    // 只有流式那条消息把思考展开切换上报给跟随触发键；
                                    // 历史消息的展开不影响视口
                                    onThinkingToggle = if (streamingMessage) {
                                        { thinkingToggleSeq++ }
                                    } else {
                                        null
                                    },
                                )
                            }
                            if (state.path.isEmpty()) {
                                item(key = "empty") {
                                    ChatEmptyState(
                                        agent = currentAgent,
                                        onAsk = { question ->
                                            viewModel.setDraft(question)
                                            viewModel.send()
                                        },
                                        // 在列表项里撑满剩余视口，实现垂直居中的空态
                                        modifier = Modifier.fillParentMaxSize(),
                                    )
                                }
                            }
                            // message.start 前的空窗（发送→首事件几十毫秒到一两秒，慢时更长）：
                            // 助手行还没插入，先用先行状态行给反馈，避免「发了却没反应」；
                            // 到达后助手行内的状态行接棒（同一 startedAt 口径，秒数连续）
                            val waitingStreamStart = state.isStreaming &&
                                state.path.lastOrNull()?.let {
                                    it.role == MessageRole.ASSISTANT && it.status == MessageStatus.GENERATING
                                } != true
                            if (waitingStreamStart) {
                                item(key = "stream-start-pending") {
                                    StreamStartPendingRow(startedAtMs = state.streamStartedAtMs)
                                }
                            }
                            // 末尾零高度锚点：贴底判定与跟随滚动的目标（滚到它才算真贴底）
                            item(key = "scroll-anchor") { Spacer(Modifier.height(0.dp)) }
                        }

                        // 回到底部：贴在输入区上方右侧，带阴影和描边以区别于消息正文
                        if (shouldShowScrollToBottom(followSuspended.value, state.path.size)) {
                            Surface(
                                onClick = {
                                    // 主动回底同时解除挂起，后续增量恢复跟随
                                    followSuspended.value =
                                        nextFollowSuspended(followSuspended.value, FollowEvent.REACH_BOTTOM, true)
                                    scope.launch {
                                        listState.animateScrollToItem(chatAnchorIndex(listState.layoutInfo.totalItemsCount))
                                    }
                                },
                                shape = CircleShape,
                                color = MaterialTheme.colorScheme.surfaceContainer,
                                border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
                                shadowElevation = 4.dp,
                                modifier = Modifier
                                    .align(Alignment.BottomEnd)
                                    .padding(end = Spacing.lg, bottom = Spacing.sm),
                            ) {
                                Icon(
                                    Icons.Outlined.KeyboardArrowDown,
                                    contentDescription = stringResource(R.string.chat_scroll_to_bottom),
                                    modifier = Modifier
                                        .padding(Spacing.xs)
                                        .size(24.dp),
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    // 删除消息确认：写明会连带删除后代
    deleteTarget?.let { target ->
        AlertDialog(
            onDismissRequest = { deleteTarget = null },
            title = { Text(stringResource(R.string.chat_delete_confirm_title)) },
            text = { Text(stringResource(R.string.chat_delete_confirm_text)) },
            confirmButton = {
                TextButton(onClick = {
                    viewModel.deleteMessage(target.id)
                    deleteTarget = null
                }) {
                    Text(stringResource(R.string.common_delete))
                }
            },
            dismissButton = {
                TextButton(onClick = { deleteTarget = null }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }

    // 提示词变量查看/修改（整体替换）
    if (showVariablesDialog) {
        com.poachedegg.agentmate.ui.components.VariablesFormDialog(
            title = stringResource(R.string.chat_variables_title),
            variables = state.declaredVariables,
            initialValues = state.conversation?.variables.orEmpty(),
            confirmLabel = stringResource(R.string.common_save),
            onConfirm = { values ->
                viewModel.updateVariables(values)
                showVariablesDialog = false
            },
            onDismiss = { showVariablesDialog = false },
        )
    }

    // 智能体切换抽屉（N3）
    AgentPickerSheet(
        visible = showAgentSheet,
        agents = agents,
        loading = false,
        title = stringResource(R.string.chat_switch_agent),
        onSelect = { agent ->
            viewModel.switchAgent(agent.id)
            showAgentSheet = false
        },
        onDismiss = { showAgentSheet = false },
    )

    // 对话设置：会话级记忆开关（亮 = 使用）
    ChatSettingsSheet(
        visible = showChatSettingsSheet,
        enabled = state.conversation?.memoryEnabled ?: true,
        onToggle = viewModel::setMemoryEnabled,
        onDismiss = { showChatSettingsSheet = false },
    )

    // 运行轨迹弹层（调试模式）：按消息打开，取数与缓存都在 ViewModel
    MessageTraceSheet(
        state = traceState,
        onDismiss = viewModel::dismissTrace,
        onRetry = viewModel::retryTrace,
    )

    // 语音通话覆盖层：盖在对话页上；结束后由这里摘除引用。
    // 自动结束（连续失败/切后台）经 Snackbar 给一次提示
    callSession?.let { session ->
        VoiceCallScreen(
            session = session,
            onEnded = viewModel::dismissCall,
            onAutoEndedHint = { res ->
                scope.launch { snackbar.showSnackbar(eventContext.getString(res)) }
            },
            sensitivity = callSensitivity,
            onSensitivityChange = viewModel::setCallSensitivity,
        )
    }

    // 手绘白板覆盖层（S20）：盖在对话页上；「加入对话」导出 PNG 走图片附件同一条路径
    if (showWhiteboard) {
        WhiteboardDialog(
            onJoin = { bytes -> viewModel.onImageBytesReady(bytes, mime = "image/png") },
            onDismiss = { showWhiteboard = false },
        )
    }
}

/**
 * 对话设置底部弹层：本会话专属设置（当前只有会话级记忆开关）。
 * 开关亮表示使用记忆；切换立即调用修改会话接口，失败回滚由 ViewModel 负责。
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ChatSettingsSheet(
    visible: Boolean,
    enabled: Boolean,
    onToggle: (Boolean) -> Unit,
    onDismiss: () -> Unit,
) {
    if (!visible) return
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(Modifier.padding(horizontal = Spacing.xl)) {
            Text(
                text = stringResource(R.string.chat_settings_title),
                style = MaterialTheme.typography.titleMedium,
            )
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = Spacing.md),
            ) {
                Column(Modifier.weight(1f)) {
                    Text(
                        text = stringResource(R.string.chat_memory_toggle_title),
                        style = MaterialTheme.typography.titleSmall,
                    )
                    Spacer(Modifier.height(Spacing.xxs))
                    Text(
                        text = stringResource(R.string.chat_memory_toggle_hint),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Switch(checked = enabled, onCheckedChange = onToggle)
            }
            Spacer(Modifier.height(Spacing.xxl))
        }
    }
}

/**
 * 对话页自己的页头：标题行（56dp，导航图标（顶级为汉堡、其余为返回箭头）+ 标题左对齐
 * 单行省略 + 右侧 48dp 动作按钮）加智能体切换行（头像 28dp 与文字水平垂直居中、
 * 整行可点、触控高度 ≥40dp）。右侧还有「更多」菜单（S15 起）：导出 Word 是
 * 第一项，后续入口（打印、归档快捷方式等）往同一个菜单里加。
 */
@Composable
private fun ChatHeader(
    title: String,
    agentName: String,
    agentAvatarUrl: String?,
    /** 会话摘要里的契约主题色（#rrggbb），描边 / 空心圆环用；null 表示没有 */
    agentThemeColorHex: String?,
    headerModifier: Modifier,
    showVariablesEntry: Boolean,
    /** 未读通知数：铃铛角标（N7），0 隐藏 */
    unreadCount: Int,
    topLevel: Boolean,
    onBack: () -> Unit,
    onOpenDrawer: () -> Unit,
    onOpenNotifications: () -> Unit,
    onOpenAgentSheet: () -> Unit,
    onOpenVariables: () -> Unit,
    onOpenSettings: () -> Unit,
    /** 「导出 Word」是否可点：导出或回答生成中为 false（禁用） */
    exportWordEnabled: Boolean,
    onExportWord: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .then(headerModifier)
            .padding(horizontal = Spacing.xs),
    ) {
        Row(
            modifier = Modifier.heightIn(min = 56.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            if (topLevel) {
                // 常驻侧栏（展开宽度）下抽屉已在左侧，汉堡自动隐藏
                DrawerMenuButton(onOpenDrawer)
            } else {
                IconButton(onClick = onBack) {
                    Icon(
                        Icons.AutoMirrored.Outlined.ArrowBack,
                        contentDescription = stringResource(R.string.cd_back),
                    )
                }
            }
            Text(
                text = title,
                style = MaterialTheme.typography.titleLarge,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            // 通知中心入口（N7）：铃铛 + 未读角标（99+ 封顶）
            IconButton(onClick = onOpenNotifications) {
                BadgedBox(
                    badge = {
                        if (badgeVisible(unreadCount)) {
                            Badge { Text(badgeText(unreadCount)) }
                        }
                    },
                ) {
                    Icon(
                        Icons.Outlined.Notifications,
                        contentDescription = if (unreadCount > 0) {
                            stringResource(R.string.notif_entry_unread, unreadCount)
                        } else {
                            stringResource(R.string.notif_entry)
                        },
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.size(20.dp),
                    )
                }
            }
            // 提示词变量入口（C2）：查看并整体替换
            if (showVariablesEntry) {
                IconButton(onClick = onOpenVariables) {
                    Icon(
                        Icons.Outlined.Tune,
                        contentDescription = stringResource(R.string.chat_variables_entry),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.size(20.dp),
                    )
                }
            }
            // 对话设置入口：会话级记忆开关等本会话专属设置
            IconButton(onClick = onOpenSettings) {
                Icon(
                    Icons.Outlined.Settings,
                    contentDescription = stringResource(R.string.chat_settings_entry),
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.size(20.dp),
                )
            }
            // 「更多」菜单（S15）：导出 Word 是第一项；做成可扩展菜单，后续入口往里加
            var moreMenuOpen by remember { mutableStateOf(false) }
            IconButton(onClick = { moreMenuOpen = true }) {
                Icon(
                    Icons.Outlined.MoreVert,
                    contentDescription = stringResource(R.string.chat_more_menu),
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.size(20.dp),
                )
            }
            DropdownMenu(expanded = moreMenuOpen, onDismissRequest = { moreMenuOpen = false }) {
                DropdownMenuItem(
                    text = { Text(stringResource(R.string.chat_export_word)) },
                    onClick = {
                        moreMenuOpen = false
                        onExportWord()
                    },
                    enabled = exportWordEnabled,
                )
            }
        }
        // 第二行：智能体切换入口；start 48dp 与标题左缘对齐（返回键宽 48dp）。
        // 会话还没加载完（名称为空）时先不展示，避免出现「智能体： · 点击切换」的空壳行
        if (agentName.isNotEmpty()) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(min = 40.dp)
                    .clip(RoundedCornerShape(Radii.control))
                    .combinedClickable(onClick = onOpenAgentSheet)
                    .padding(start = 48.dp, end = Spacing.sm),
            ) {
                // 摘要里的主题色（agent.updated 会就地刷新）：有头像描边、无头像画
                // 空心主题色圆环（内置智能体的辨识度）；两者都没有才不占位
                if (agentAvatarUrl != null || agentThemeColorOrNone(agentThemeColorHex) != null) {
                    AgentAvatar(
                        avatarUrl = agentAvatarUrl,
                        themeColorHex = agentThemeColorHex,
                        size = 28.dp,
                    )
                    Spacer(Modifier.width(Spacing.xs))
                }
                Text(
                    text = stringResource(R.string.chat_agent_of, agentName),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.primary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }
}

/** 空态：居中的图标 + 标题 + 说明，并展示智能体开场白与推荐问题（点击直接发送） */
@Composable
private fun ChatEmptyState(
    agent: Agent?,
    onAsk: (String) -> Unit,
    modifier: Modifier = Modifier,
) {
    Column(
        modifier = modifier.padding(horizontal = Spacing.xl),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        Icon(
            Icons.Outlined.ChatBubbleOutline,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.5f),
            modifier = Modifier.size(56.dp),
        )
        Spacer(Modifier.height(Spacing.md))
        Text(
            text = stringResource(R.string.chat_empty_title),
            style = MaterialTheme.typography.titleMedium,
        )
        Spacer(Modifier.height(Spacing.xxs))
        Text(
            text = stringResource(R.string.chat_empty_hint),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
        )
        agent?.greeting?.takeIf { it.isNotBlank() }?.let { greeting ->
            Spacer(Modifier.height(Spacing.sm))
            Text(
                text = greeting,
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                textAlign = TextAlign.Center,
            )
        }
        val questions = agent?.suggestedQuestions.orEmpty().filter { it.isNotBlank() }
        if (questions.isNotEmpty()) {
            Spacer(Modifier.height(Spacing.lg))
            Text(
                text = stringResource(R.string.agents_field_suggested_questions),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.xs))
            questions.take(4).forEach { question ->
                // 自绘胶囊：SuggestionChip 固定 32dp 高，两行文字会被裁成单行省略
                Surface(
                    onClick = { onAsk(question) },
                    shape = RoundedCornerShape(Radii.control),
                    color = MaterialTheme.colorScheme.surfaceContainerHighest,
                    border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
                    modifier = Modifier.padding(vertical = Spacing.xxs),
                ) {
                    Text(
                        text = question,
                        style = MaterialTheme.typography.bodySmall,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.padding(horizontal = Spacing.md, vertical = Spacing.xs),
                    )
                }
            }
        }
    }
}

@Composable
private fun MessageItem(
    message: ChatMessage,
    branch: BranchInfo?,
    attachmentUrls: Map<String, String>,
    isStreamingMessage: Boolean,
    /** 本轮流式生成的开始时刻：状态行「已用 N 秒」的起算点（仅流式那条消息用） */
    streamStartedAtMs: Long,
    speech: SpeechUiState,
    /** 「边生成边朗读」开关（自输入栏迁来）：亮 = 生成回复时自动朗读 */
    autoReadEnabled: Boolean,
    onAutoReadToggle: (Boolean) -> Unit,
    reminderCard: ReminderCardUi?,
    requestAttachmentUrl: (String) -> Unit,
    /** 本地媒体的渲染状态（fileId → 状态）：图片/视频优先用本地 ready 的文件 */
    mediaFiles: Map<String, com.poachedegg.agentmate.data.media.LocalMediaState>,
    /** 离线只读态：本地没有的图片/视频不再请求网络地址 */
    offline: Boolean,
    /** 渲染本地文件即算一次访问（容量淘汰保住最近在用的） */
    onTouchMedia: (String) -> Unit,
    onSwitchBranch: (String) -> Unit,
    onRegenerate: (String) -> Unit,
    onRate: (String, FeedbackRating) -> Unit,
    onCopy: (String) -> Unit,
    onEdit: (String) -> Unit,
    onDelete: (ChatMessage) -> Unit,
    onToggleSpeech: (String) -> Unit,
    onPauseSpeech: () -> Unit,
    onResumeSpeech: () -> Unit,
    onStopSpeech: () -> Unit,
    onAnswerConfirm: (String, Boolean) -> Unit,
    onReminderAction: (ChatMessage, String) -> Unit,
    onClearReminderError: (String) -> Unit,
    /** automation_run 卡的「查看运行记录」：跳自动化页并打开对应运行记录抽屉 */
    onOpenAutomationRuns: (com.poachedegg.agentmate.model.MessageCard) -> Unit,
    /** task 卡的实时状态覆盖（agent_task.progress 命中同一任务时非 null） */
    taskCardStatus: com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus?,
    /** task_confirm 卡的本地提交状态（busy / answered / invalid / error） */
    taskConfirmState: TaskConfirmCardUi?,
    /** task_confirm 卡的批准 / 拒绝（走卡片里的无头会话确认接口） */
    onAnswerTaskConfirm: (String, com.poachedegg.agentmate.model.MessageCard, Boolean) -> Unit,
    /** task 卡的点击：进任务详情 */
    onOpenTask: (String) -> Unit,
    /** 长按图片/视频「保存到相册」：媒体组件组装请求，收口在页面级（权限与提示） */
    onSaveToGallery: (GallerySaveRequest) -> Unit,
    /** 运行轨迹入口显隐（调试模式打开 + 助手消息 + 普通对话来源 + 非生成中 + 非离线） */
    traceAvailable: Boolean = false,
    /** 点「运行轨迹」：打开该消息的轨迹弹层 */
    onOpenTrace: (String) -> Unit = {},
    /** 流式消息上手动展开/收起思考文字的通知（贴底时驱动列表补滚）；非流式为 null */
    onThinkingToggle: (() -> Unit)? = null,
) {
    BoxWithConstraints(Modifier.fillMaxWidth()) {
        val maxBubbleWidth = bubbleMaxWidth(maxWidth)
        Column(Modifier.fillMaxWidth()) {
            // 来源小标（T1）：系统主动插入的消息（提醒 / 自动化 / 任务确认 / 任务汇报 / 系统）在气泡上方标注
            val originLabel = originBadgeRes(message.origin, message.card)?.let { stringResource(it) }
            if (originLabel != null) {
                Text(
                    text = originLabel,
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.xxs))
            }
            if (message.role == MessageRole.USER) {
                UserMessage(
                    message = message,
                    attachmentUrls = attachmentUrls,
                    requestAttachmentUrl = requestAttachmentUrl,
                    mediaFiles = mediaFiles,
                    offline = offline,
                    onTouchMedia = onTouchMedia,
                    maxBubbleWidth = maxBubbleWidth,
                    onCopy = onCopy,
                    onEdit = onEdit,
                    onDelete = onDelete,
                    onSaveToGallery = onSaveToGallery,
                )
            } else {
                AssistantMessage(
                    message = message,
                    attachmentUrls = attachmentUrls,
                    requestAttachmentUrl = requestAttachmentUrl,
                    mediaFiles = mediaFiles,
                    offline = offline,
                    onTouchMedia = onTouchMedia,
                    isStreaming = isStreamingMessage,
                    streamStartedAtMs = streamStartedAtMs,
                    onThinkingToggle = onThinkingToggle,
                    speech = speech,
                    autoReadEnabled = autoReadEnabled,
                    onAutoReadToggle = onAutoReadToggle,
                    maxBubbleWidth = maxBubbleWidth,
                    onRegenerate = onRegenerate,
                    onRate = onRate,
                    onCopy = onCopy,
                    onDelete = onDelete,
                    onToggleSpeech = onToggleSpeech,
                    onPauseSpeech = onPauseSpeech,
                    onResumeSpeech = onResumeSpeech,
                    onStopSpeech = onStopSpeech,
                    onAnswerConfirm = onAnswerConfirm,
                    traceAvailable = traceAvailable,
                    onOpenTrace = onOpenTrace,
                    onSaveToGallery = onSaveToGallery,
                )
                // 提醒卡片（T1）：随 reminder 消息渲染，动作走待办接口
                message.card?.takeIf { it.type == ReminderCardAction.TYPE_REMINDER }?.let { card ->
                    Spacer(Modifier.height(Spacing.xxs))
                    ReminderCardView(
                        card = card,
                        state = reminderCard,
                        onAction = { action -> onReminderAction(message, action) },
                        onDismissError = { onClearReminderError(message.id) },
                    )
                }
                // 自动化结果卡片：随 origin=automation 的消息渲染，按钮跳自动化页运行记录
                message.card?.takeIf { AutomationRunCardAction.isRenderable(it) }?.let { card ->
                    Spacer(Modifier.height(Spacing.xxs))
                    AutomationCardView(
                        card = card,
                        onOpenRuns = { onOpenAutomationRuns(card) },
                    )
                }
                // 子 agent 任务汇报卡片：状态 + 目标摘要，整卡可点进任务详情；
                // progress 事件命中同一任务时以实时状态覆盖卡片自带的终态快照
                message.card?.takeIf { TaskCardAction.isTaskRenderable(it) }?.let { card ->
                    Spacer(Modifier.height(Spacing.xxs))
                    TaskCardView(
                        card = card,
                        liveStatus = taskCardStatus,
                        onOpen = { card.taskId?.let(onOpenTask) },
                    )
                }
                // 子 agent 任务确认卡片：任务因敏感操作等待确认时出现在发起对话里，
                // 批准 / 拒绝走卡片里的无头会话确认接口
                message.card?.takeIf { TaskCardAction.isTaskConfirmRenderable(it) }?.let { card ->
                    Spacer(Modifier.height(Spacing.xxs))
                    TaskConfirmCardView(
                        card = card,
                        state = taskConfirmState,
                        onAnswer = { approve -> onAnswerTaskConfirm(message.id, card, approve) },
                    )
                }
            }
            // 分支切换器：‹ i/n ›
            if (branch != null && branch.count > 1) {
                BranchSwitcher(branch, onSwitchBranch)
            }
        }
    }
}

/** 用户消息：右侧气泡 + 图片缩略图；长按复制/编辑/删除。正文按纯文本渲染，不走 Markdown */
@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun UserMessage(
    message: ChatMessage,
    attachmentUrls: Map<String, String>,
    requestAttachmentUrl: (String) -> Unit,
    mediaFiles: Map<String, com.poachedegg.agentmate.data.media.LocalMediaState>,
    offline: Boolean,
    onTouchMedia: (String) -> Unit,
    maxBubbleWidth: Dp,
    onCopy: (String) -> Unit,
    onEdit: (String) -> Unit,
    onDelete: (ChatMessage) -> Unit,
    onSaveToGallery: (GallerySaveRequest) -> Unit,
) {
    var menuOpen by remember { mutableStateOf(false) }

    Column(horizontalAlignment = Alignment.End, modifier = Modifier.fillMaxWidth()) {
        // 附件分两路渲染：图片走缩略图，文档走文件卡片（图标 + 文件名 + 大小 + 读取状态）
        val images = message.attachments.filter { isImageAttachment(it) }
        val documents = message.attachments.filterNot { isImageAttachment(it) }
        if (images.isNotEmpty()) {
            // 多图横向滚动：平铺 5 张起就溢出屏幕了
            Row(
                modifier = Modifier.horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
            ) {
                images.forEach { attachment ->
                    AttachmentThumb(
                        attachment = attachment,
                        attachmentUrls = attachmentUrls,
                        requestAttachmentUrl = requestAttachmentUrl,
                        localState = mediaFiles[attachment.fileId],
                        offline = offline,
                        onTouchMedia = onTouchMedia,
                        onSaveToGallery = onSaveToGallery,
                    )
                }
            }
            Spacer(Modifier.height(Spacing.xxs))
        }
        if (documents.isNotEmpty()) {
            Column(
                verticalArrangement = Arrangement.spacedBy(Spacing.xxs),
                horizontalAlignment = Alignment.End,
            ) {
                documents.forEach { attachment ->
                    DocumentCard(attachment, modifier = Modifier.widthIn(max = maxBubbleWidth))
                }
            }
            Spacer(Modifier.height(Spacing.xxs))
        }
        Surface(
            shape = RoundedCornerShape(Radii.bubble),
            color = MaterialTheme.colorScheme.primary,
            // 不写死 300dp：上限取可用宽度的 80%，短消息自适应收窄
            modifier = Modifier
                .widthIn(max = maxBubbleWidth)
                .combinedClickable(onClick = {}, onLongClick = { menuOpen = true }),
        ) {
            Box {
                Text(
                    text = message.content,
                    style = MaterialTheme.typography.bodyLarge,
                    color = MaterialTheme.colorScheme.onPrimary,
                    modifier = Modifier.padding(horizontal = Spacing.md, vertical = Spacing.sm),
                )
                DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.common_copy)) },
                        onClick = {
                            menuOpen = false
                            onCopy(message.content)
                        },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.chat_action_edit)) },
                        onClick = {
                            menuOpen = false
                            onEdit(message.id)
                        },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.common_delete)) },
                        onClick = {
                            menuOpen = false
                            onDelete(message)
                        },
                    )
                }
            }
        }
    }
}

/**
 * 图片缩略图：本地已保存（ready）优先用本地文件、不再走服务器流量；正在
 * 下载时给「保存中」进度提示；服务端已过期且本地没有时显示「图片已过期」
 * 占位；其余沿用预签名地址（离线不再请求）。点开看大图同样本地优先。
 * 长按弹出「保存到相册」（媒体操作优先于消息气泡的复制/删除菜单——两者
 * 挂在不同的组件上，互不触发）。
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun AttachmentThumb(
    attachment: MessageAttachment,
    attachmentUrls: Map<String, String>,
    requestAttachmentUrl: (String) -> Unit,
    localState: com.poachedegg.agentmate.data.media.LocalMediaState?,
    offline: Boolean,
    onTouchMedia: (String) -> Unit,
    onSaveToGallery: (GallerySaveRequest) -> Unit = {},
) {
    // 本地路径组合一次解析（存在性由仓库的启动对账保证，不在重组期做磁盘 stat）
    val localFile = remember(localState?.path) { localState?.path?.let { java.io.File(it) } }
    // 过期判定：服务端 expired 标记优先，expires_at 时刻已过兜底（客户端停留
    // 跨过到期时刻、旧快照没带标记）；时刻判定的精度到一次重组即可，真正的
    // 不可访问由服务端 410/11309 与仓库登记行保证
    val nowMs = System.currentTimeMillis()
    val serverGone = isMediaExpired(attachment.expired, attachment.expiresAt, nowMs) ||
        localState?.expired == true
    // 距过期不足 48 小时：缩略图顶部给「N 天后过期 / 24 小时内过期」徽标
    val expiringSoon = isMediaExpiringSoon(attachment.expired, attachment.expiresAt, nowMs)
    val expiryBadgeText = if (expiringSoon) {
        daysUntilMediaExpiry(attachment.expired, attachment.expiresAt, nowMs)
            ?.let { stringResource(R.string.chat_media_expiring_days, it) }
            ?: stringResource(R.string.chat_media_expiring_within_24h)
    } else {
        ""
    }
    // 本地文件渲染即算访问：容量淘汰按 last_access_at 保住最近在用的（仓库侧节流）
    LaunchedEffect(localFile) {
        if (localFile != null) onTouchMedia(attachment.fileId)
    }
    // 需要网络地址的场景才请求：本地没有、未离线、服务端还在
    LaunchedEffect(attachment.fileId, offline, localFile != null, serverGone) {
        if (localFile == null && !offline && !serverGone) requestAttachmentUrl(attachment.fileId)
    }
    val url = attachmentUrls[attachment.fileId]
    when {
        localFile != null -> {
            var viewer by remember { mutableStateOf(false) }
            var menuOpen by remember { mutableStateOf(false) }
            MediaSaveMenuHost(
                request = gallerySaveRequest(attachment, com.poachedegg.agentmate.data.media.MediaKind.IMAGE, localState),
                onSaveToGallery = onSaveToGallery,
                menuOpen = menuOpen,
                onMenuChange = { menuOpen = it },
            ) {
                AsyncImage(
                    model = localFile,
                    contentDescription = attachment.fileName,
                    contentScale = ContentScale.Crop,
                    modifier = Modifier
                        .size(72.dp)
                        .clip(RoundedCornerShape(Radii.control))
                        .combinedClickable(onClick = { viewer = true }, onLongClick = { menuOpen = true }),
                )
                MediaExpiryBadge(expiryBadgeText)
            }
            if (viewer) {
                androidx.compose.ui.window.Dialog(onDismissRequest = { viewer = false }) {
                    AsyncImage(
                        model = localFile,
                        contentDescription = null,
                        contentScale = ContentScale.Fit,
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(Radii.card)),
                    )
                }
            }
        }
        serverGone -> ThumbPlaceholder(
            icon = Icons.Outlined.ImageNotSupported,
            textRes = R.string.chat_media_image_expired,
        )
        // 离线且没有本地副本也没有可用的历史地址：明确占位，不渲染空白块
        offline && url == null -> ThumbPlaceholder(
            icon = Icons.Outlined.CloudOff,
            textRes = R.string.chat_media_offline,
        )
        else -> {
            var viewer by remember { mutableStateOf<String?>(null) }
            var menuOpen by remember { mutableStateOf(false) }
            MediaSaveMenuHost(
                request = gallerySaveRequest(attachment, com.poachedegg.agentmate.data.media.MediaKind.IMAGE, localState),
                onSaveToGallery = onSaveToGallery,
                menuOpen = menuOpen,
                onMenuChange = { menuOpen = it },
            ) {
                AsyncImage(
                    model = url,
                    contentDescription = attachment.fileName,
                    contentScale = ContentScale.Crop,
                    modifier = Modifier
                        .size(72.dp)
                        .clip(RoundedCornerShape(Radii.control))
                        .combinedClickable(
                            onClick = { url?.let { viewer = it } },
                            onLongClick = { menuOpen = true },
                        ),
                )
                // 正在下载本地副本：缩略图中央给小进度提示（原地址照常显示）
                if (localState?.downloading == true) {
                    Text(
                        text = stringResource(R.string.chat_media_saving),
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.onSurface,
                        modifier = Modifier.align(Alignment.Center),
                    )
                }
                MediaExpiryBadge(expiryBadgeText)
            }
            viewer?.let { openUrl ->
                androidx.compose.ui.window.Dialog(onDismissRequest = { viewer = null }) {
                    AsyncImage(
                        model = openUrl,
                        contentDescription = null,
                        contentScale = ContentScale.Fit,
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(Radii.card)),
                    )
                }
            }
        }
    }
}

/** 一次「保存到相册」请求：媒体长按菜单组装，页面级收口（权限 / 离线 / 过期） */
data class GallerySaveRequest(
    val fileId: String,
    val kind: com.poachedegg.agentmate.data.media.MediaKind,
    val mime: String?,
    val fileName: String?,
    /** 本地已有缓存副本：直接写相册，无需网络 */
    val hasLocalFile: Boolean,
    /** 服务端已过期（附件标记或登记行过期）：本地没有时点了只给提示 */
    val expired: Boolean,
)

/** 从附件与本地渲染状态组装保存请求（长按菜单与视频卡共用） */
private fun gallerySaveRequest(
    attachment: MessageAttachment,
    kind: com.poachedegg.agentmate.data.media.MediaKind,
    localState: com.poachedegg.agentmate.data.media.LocalMediaState?,
): GallerySaveRequest = GallerySaveRequest(
    fileId = attachment.fileId,
    kind = kind,
    mime = attachment.mimeType,
    fileName = attachment.fileName,
    hasLocalFile = localState?.path != null,
    // 过期口径与缩略图一致：服务端标记 / 本地登记行 / expires_at 时刻已过
    expired = isMediaExpired(attachment.expired, attachment.expiresAt, System.currentTimeMillis()) ||
        localState?.expired == true,
)

/** 缩略图长按菜单的宿主：持有「保存到相册」菜单项，锚在媒体内容上 */
@Composable
private fun MediaSaveMenuHost(
    request: GallerySaveRequest,
    onSaveToGallery: (GallerySaveRequest) -> Unit,
    menuOpen: Boolean,
    onMenuChange: (Boolean) -> Unit,
    content: @Composable androidx.compose.foundation.layout.BoxScope.() -> Unit,
) {
    androidx.compose.foundation.layout.Box {
        content()
        DropdownMenu(expanded = menuOpen, onDismissRequest = { onMenuChange(false) }) {
            DropdownMenuItem(
                text = { Text(stringResource(R.string.chat_media_save_to_gallery)) },
                onClick = {
                    onMenuChange(false)
                    onSaveToGallery(request)
                },
            )
        }
    }
}

/** 72dp 缩略占位（过期 / 离线不可用共用样式，按场景换图标与文案） */
@Composable
private fun ThumbPlaceholder(
    icon: androidx.compose.ui.graphics.vector.ImageVector,
    textRes: Int,
) {
    Column(
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
        modifier = Modifier
            .size(72.dp)
            .clip(RoundedCornerShape(Radii.control))
            .border(
                width = 1.dp,
                color = MaterialTheme.colorScheme.outlineVariant,
                shape = RoundedCornerShape(Radii.control),
            )
            .padding(horizontal = Spacing.xxs),
    ) {
        Icon(
            icon,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.size(20.dp),
        )
        Text(
            text = stringResource(textRes),
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
            maxLines = 2,
        )
    }
}

/**
 * 到期提醒徽标（距过期不足 48 小时）：缩略图顶边居中的小药丸，浅色面板底
 * 保证叠在图片上可读；[text] 为空串时不渲染（未临期）。
 */
@Composable
private fun androidx.compose.foundation.layout.BoxScope.MediaExpiryBadge(text: String) {
    if (text.isEmpty()) return
    Text(
        text = text,
        style = MaterialTheme.typography.labelSmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        maxLines = 1,
        modifier = Modifier
            .align(Alignment.TopCenter)
            .clip(RoundedCornerShape(50))
            .background(MaterialTheme.colorScheme.surface.copy(alpha = 0.92f))
            .padding(horizontal = Spacing.xs, vertical = 1.dp),
    )
}

/** 助手消息：思考过程 + 敏感操作确认卡 + 工具过程条 + 正文 + 视频附件 + 朗读状态条 + 引用来源 + 用量 + 操作行 */
@Composable
private fun AssistantMessage(
    message: ChatMessage,
    attachmentUrls: Map<String, String>,
    requestAttachmentUrl: (String) -> Unit,
    mediaFiles: Map<String, com.poachedegg.agentmate.data.media.LocalMediaState>,
    offline: Boolean,
    onTouchMedia: (String) -> Unit,
    isStreaming: Boolean,
    /** 本轮流式生成的开始时刻：状态行「已用 N 秒」的起算点 */
    streamStartedAtMs: Long,
    /** 手动展开/收起思考文字的通知（流式消息上报给列表跟随触发键）；非流式为 null */
    onThinkingToggle: (() -> Unit)? = null,
    speech: SpeechUiState,
    autoReadEnabled: Boolean,
    onAutoReadToggle: (Boolean) -> Unit,
    maxBubbleWidth: Dp,
    onRegenerate: (String) -> Unit,
    onRate: (String, FeedbackRating) -> Unit,
    onCopy: (String) -> Unit,
    onDelete: (ChatMessage) -> Unit,
    onToggleSpeech: (String) -> Unit,
    onPauseSpeech: () -> Unit,
    onResumeSpeech: () -> Unit,
    onStopSpeech: () -> Unit,
    onAnswerConfirm: (String, Boolean) -> Unit,
    /** 运行轨迹入口（调试模式）：true 时操作行带「运行轨迹」图标 */
    traceAvailable: Boolean = false,
    onOpenTrace: (String) -> Unit = {},
    /** 长按图片/视频「保存到相册」：媒体组件组装请求，收口在页面级 */
    onSaveToGallery: (GallerySaveRequest) -> Unit = {},
) {
    Column(Modifier.fillMaxWidth()) {
        // 状态行（对话过程反馈）：message.start 起显示「思考中/调用工具中 · N 秒」，
        // 正文第一个字到达即隐藏（其后正文气泡下方保留「正在输入」提示）。阶段与
        // 秒数口径在 agentStreamPhase / streamElapsedSeconds（纯函数，单测覆盖）。
        // 有思考文字时状态行兼任思考块的折叠头；没有思考文字也单独成行给反馈
        val streamPhase = agentStreamPhase(isStreaming, message)
        val elapsedSeconds = rememberStreamElapsedSeconds(if (streamPhase != null) streamStartedAtMs else 0L)
        if (!message.reasoningContent.isNullOrEmpty()) {
            ThinkingBlock(message, streamPhase, elapsedSeconds, onThinkingToggle)
            Spacer(Modifier.height(Spacing.xs))
        } else if (streamPhase != null) {
            // 无思考文字（纯工具轮次 / 首个增量未到）：裸状态行，不可展开
            StreamStatusRow(streamPhase, elapsedSeconds, expandable = false)
            Spacer(Modifier.height(Spacing.xs))
        }
        // 敏感操作确认卡（F6）：带确认态的调用渲染成卡、置于过程行上方；
        // tool.result 清掉确认态后卡片自然收起成普通过程行。历史落库的
        // tool_calls 没有确认态，历史消息不会出卡
        val confirmCalls = message.toolCalls.filter { it.confirm != null }
        confirmCalls.forEach { call ->
            ToolConfirmCard(
                call = call,
                onAnswer = { approve -> onAnswerConfirm(call.callId, approve) },
            )
            Spacer(Modifier.height(Spacing.xxs))
        }
        val plainCalls = message.toolCalls.filter { it.confirm == null }
        if (plainCalls.isNotEmpty()) {
            ToolStrip(plainCalls)
            Spacer(Modifier.height(Spacing.xs))
        }

        // 正文：Markdown 实时渲染；首字前的等待反馈已由上方状态行承担。
        // 气泡只在阶段为空（有非空白正文，或已结束）时渲染：首个增量是空白时
        // 状态行仍在岗，不能状态行与空气泡并存
        if (streamPhase == null && message.content.isNotEmpty()) {
            Surface(
                shape = RoundedCornerShape(Radii.bubble),
                color = MaterialTheme.colorScheme.surfaceContainer,
                // 自适应宽度、上限 80%：一句话的回复不再占满整行色块
                modifier = Modifier.widthIn(max = maxBubbleWidth),
            ) {
                Column(Modifier.padding(horizontal = Spacing.md, vertical = Spacing.sm)) {
                    MarkdownText(message.content)
                    if (isStreaming) {
                        Spacer(Modifier.height(Spacing.xxs))
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            StreamingCursor()
                            Spacer(Modifier.width(Spacing.xs))
                            Text(
                                text = stringResource(R.string.chat_streaming_hint),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
            }
        }

        // 视频附件（生视频产物挂回助手消息，B1）：不自动播放的播放器；本地已
        // 保存优先本地文件；无可用源时按状态显示带说明的占位。其余附件类型沿用现状不另渲染。
        // 长按与图片同一套菜单：长按只弹菜单，点「保存到相册」才执行保存
        message.attachments.filter { isVideoAttachment(it) }.forEach { attachment ->
            Spacer(Modifier.height(Spacing.xxs))
            var videoMenuOpen by remember { mutableStateOf(false) }
            MediaSaveMenuHost(
                request = gallerySaveRequest(
                    attachment,
                    com.poachedegg.agentmate.data.media.MediaKind.VIDEO,
                    mediaFiles[attachment.fileId],
                ),
                onSaveToGallery = onSaveToGallery,
                menuOpen = videoMenuOpen,
                onMenuChange = { videoMenuOpen = it },
            ) {
                VideoAttachmentCard(
                    attachment = attachment,
                    attachmentUrls = attachmentUrls,
                    requestAttachmentUrl = requestAttachmentUrl,
                    localState = mediaFiles[attachment.fileId],
                    offline = offline,
                    onTouchMedia = onTouchMedia,
                    // 长按弹菜单；保存动作由菜单项触发（请求对象已带在菜单宿主里）
                    onLongPress = { videoMenuOpen = true },
                    modifier = Modifier.widthIn(max = maxBubbleWidth),
                )
            }
        }

        // 图片附件（生图产物 / 用户发的图片挂回助手消息）：与用户消息同一套
        // 缩略图渲染，预签名地址取法与视频附件同一条（ensureAttachmentUrl），
        // 点开看大图。附件可能在回答之后才到（message.updated 整条替换进来），
        // 重组时逐个补拉地址即可显示
        val assistantImages = message.attachments.filter { isImageAttachment(it) }
        if (assistantImages.isNotEmpty()) {
            Spacer(Modifier.height(Spacing.xxs))
            Row(
                modifier = Modifier.horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
            ) {
                assistantImages.forEach { attachment ->
                    AttachmentThumb(
                        attachment = attachment,
                        attachmentUrls = attachmentUrls,
                        requestAttachmentUrl = requestAttachmentUrl,
                        localState = mediaFiles[attachment.fileId],
                        offline = offline,
                        onTouchMedia = onTouchMedia,
                        onSaveToGallery = onSaveToGallery,
                    )
                }
            }
        }

        // 失败原因 + 重试（重新生成）
        if (message.status == MessageStatus.FAILED) {
            Spacer(Modifier.height(Spacing.xxs))
            Text(
                text = message.errorMessage ?: stringResource(R.string.chat_failed),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.error,
            )
            TextButton(onClick = { onRegenerate(message.id) }) {
                Text(stringResource(R.string.chat_retry_regenerate))
            }
        }

        // 引用来源（F2/F3）
        if (message.citations.isNotEmpty()) {
            Spacer(Modifier.height(Spacing.xs))
            CitationCards(message.citations)
        }

        // 朗读状态条（G4）：读这条消息时显示进度与暂停/继续/停止；
        // Markdown 逐句高亮做不了，按简报口径显示「正在朗读 第 N 句」
        if (speech.messageId == message.id) {
            Spacer(Modifier.height(Spacing.xxs))
            SpeechStatusBar(
                speech = speech,
                autoReadEnabled = autoReadEnabled,
                onAutoReadToggle = onAutoReadToggle,
                onPauseResume = { if (speech.paused) onResumeSpeech() else onPauseSpeech() },
                onStop = onStopSpeech,
            )
        }

        // 用量
        message.usage?.let { usage ->
            Spacer(Modifier.height(Spacing.xxs))
            Text(
                text = stringResource(
                    R.string.chat_usage,
                    usage.inputTokens,
                    usage.outputTokens,
                    usage.cost ?: "-",
                ),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }

        // 操作行：复制 / 赞 / 踩 / 朗读 / 重新生成 / 删除（生成中不显示）。
        // 系统主动插入的消息（origin ≠ chat，T1）不是模型生成的回答：
        // 不显示「重新生成」与「评分」，保留复制等只读操作。
        // 失败的消息本来没有操作行，但调试模式下要给「运行轨迹」入口。
        if (!isStreaming && (message.status != MessageStatus.FAILED || traceAvailable)) {
            Spacer(Modifier.height(Spacing.xxs))
            val assistantActionsAllowed = allowAssistantActions(message.origin)
            val failedMessage = message.status == MessageStatus.FAILED
            Row(verticalAlignment = Alignment.CenterVertically) {
                if (!failedMessage) {
                    ActionIcon(Icons.Outlined.ContentCopy, R.string.common_copy) { onCopy(message.content) }
                    if (assistantActionsAllowed) {
                        ActionIcon(
                            if (message.rating == FeedbackRating.LIKE) Icons.Filled.ThumbUp else Icons.Outlined.ThumbUp,
                            R.string.chat_action_like,
                            tint = if (message.rating == FeedbackRating.LIKE) MaterialTheme.colorScheme.primary else null,
                        ) { onRate(message.id, FeedbackRating.LIKE) }
                        ActionIcon(
                            if (message.rating == FeedbackRating.DISLIKE) Icons.Filled.ThumbDown else Icons.Outlined.ThumbDown,
                            R.string.chat_action_dislike,
                            tint = if (message.rating == FeedbackRating.DISLIKE) MaterialTheme.colorScheme.error else null,
                        ) { onRate(message.id, FeedbackRating.DISLIKE) }
                    }
                    ActionIcon(
                        Icons.Filled.VolumeUp,
                        R.string.chat_action_speak,
                        tint = if (speech.messageId == message.id) MaterialTheme.colorScheme.primary else null,
                    ) { onToggleSpeech(message.id) }
                    if (assistantActionsAllowed) {
                        ActionIcon(Icons.Outlined.Refresh, R.string.chat_action_regenerate) { onRegenerate(message.id) }
                    }
                    ActionIcon(Icons.Outlined.Delete, R.string.common_delete) { onDelete(message) }
                }
                // 运行轨迹（调试模式）：助手消息查看一次生成的过程记录
                if (traceAvailable) {
                    ActionIcon(Icons.Outlined.Timeline, R.string.chat_trace_toggle) { onOpenTrace(message.id) }
                }
            }
        }
    }
}

/**
 * 提醒卡片（T1）：标题、错过的提醒角标、原定时间，按钮按契约 actions 渲染
 * （完成 / 推迟 1 小时 / 推迟到明天）。成功后整体置灰；失败给后端中文说明，
 * 提示消失后恢复可点（保持可重试）。
 */
@Composable
private fun ReminderCardView(
    card: com.poachedegg.agentmate.model.MessageCard,
    state: ReminderCardUi?,
    onAction: (String) -> Unit,
    onDismissError: () -> Unit,
) {
    val busy = state?.busy == true
    val done = state?.done == true
    Surface(
        shape = RoundedCornerShape(Radii.card),
        color = MaterialTheme.colorScheme.secondaryContainer,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(
                    Icons.Filled.NotificationsActive,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.size(16.dp),
                )
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = card.title.orEmpty(),
                    style = MaterialTheme.typography.titleSmall,
                    modifier = Modifier.weight(1f),
                )
                if (card.missed) {
                    Text(
                        text = stringResource(R.string.chat_reminder_missed),
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            }
            card.dueAt?.let { raw ->
                parseApiDateTime(raw)?.let { due ->
                    Spacer(Modifier.height(Spacing.xxs))
                    Text(
                        text = stringResource(R.string.chat_reminder_due_at, ReminderDueFormat.format(due)),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
            if (card.actions.isNotEmpty()) {
                Spacer(Modifier.height(Spacing.xs))
                Row(horizontalArrangement = Arrangement.spacedBy(Spacing.xs)) {
                    card.actions.forEach { action ->
                        val label = reminderActionLabelRes(action)?.let { stringResource(it) } ?: return@forEach
                        TextButton(
                            enabled = !busy && !done,
                            onClick = { onAction(action) },
                        ) {
                            Text(label)
                        }
                    }
                }
            }
            when {
                state?.error != null -> Text(
                    text = state.error.orEmpty(),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.pointerInput(Unit) { detectTapGestures { onDismissError() } },
                )
                busy -> Text(
                    text = stringResource(R.string.common_loading),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

/** 提醒卡片原定时间的展示格式：到分钟 */
private val ReminderDueFormat: DateTimeFormatter = DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm")

/**
 * 自动化结果卡片（随 origin=automation 的消息出现在气泡下方）：自动化名称 +
 * 运行状态徽标（文案与配色与自动化页运行记录同口径）+「查看运行记录」入口。
 * 跳自动化页并按 card.automation_id 打开对应运行记录抽屉。
 */
@Composable
private fun AutomationCardView(
    card: com.poachedegg.agentmate.model.MessageCard,
    onOpenRuns: () -> Unit,
) {
    Surface(
        shape = RoundedCornerShape(Radii.card),
        color = MaterialTheme.colorScheme.secondaryContainer,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.md)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(
                    Icons.Outlined.Bolt,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.size(16.dp),
                )
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = card.automationName.orEmpty().ifBlank {
                        stringResource(R.string.chat_automation_run_unnamed)
                    },
                    style = MaterialTheme.typography.titleSmall,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                // 状态徽标：已知取值走文案令牌，契约外的开放取值原样展示
                val statusLabel = automationRunStatusLabelRes(card.status)?.let { stringResource(it) }
                    ?: card.status.orEmpty()
                if (statusLabel.isNotEmpty()) {
                    Text(
                        text = statusLabel,
                        style = MaterialTheme.typography.labelMedium,
                        color = when (automationRunCardTone(card.status)) {
                            AutomationRunCardTone.PRIMARY -> MaterialTheme.colorScheme.primary
                            AutomationRunCardTone.ERROR -> MaterialTheme.colorScheme.error
                            AutomationRunCardTone.NEUTRAL -> MaterialTheme.colorScheme.onSurfaceVariant
                        },
                    )
                }
            }
            Spacer(Modifier.height(Spacing.xs))
            TextButton(onClick = onOpenRuns) {
                Text(stringResource(R.string.chat_automation_run_view_runs))
            }
        }
    }
}

/**
 * 子 agent 任务汇报卡片（task 卡，随 origin=task 的终态汇报消息出现在气泡下方）：
 * 状态徽标 + 任务目标摘要，整卡可点，进任务详情。卡片上的状态是派发时刻的
 * 快照；agent_task.progress 同步事件命中同一任务时用实时状态就地覆盖显示。
 */
@Composable
private fun TaskCardView(
    card: com.poachedegg.agentmate.model.MessageCard,
    liveStatus: com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus?,
    onOpen: () -> Unit,
) {
    val status = taskCardDisplayStatus(card, liveStatus)
    Surface(
        shape = RoundedCornerShape(Radii.card),
        color = MaterialTheme.colorScheme.secondaryContainer,
        modifier = Modifier
            .fillMaxWidth()
            .clickable { onOpen() },
    ) {
        Column(Modifier.padding(Spacing.md)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(
                    Icons.Outlined.RocketLaunch,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.size(16.dp),
                )
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = card.title.orEmpty().ifBlank { stringResource(R.string.chat_task_card_unnamed) },
                    style = MaterialTheme.typography.titleSmall,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                Text(
                    text = statusLabel(status),
                    style = MaterialTheme.typography.labelMedium,
                    color = statusColor(status),
                )
                Icon(
                    Icons.Outlined.KeyboardArrowRight,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.size(14.dp),
                )
            }
        }
    }
}

/**
 * 子 agent 任务敏感操作确认卡（task_confirm，origin=task）：任务因敏感操作
 * 等待确认时出现在发起对话里。两个按钮调对话模块既有的确认接口——路径里的
 * 会话 ID 用卡片里的 conversation_id（无头会话），不是消息所在的发起对话。
 * 状态来源（优先级从高到低，见 taskConfirmCardStatus）：服务端回写的
 * resolution 最可信；actions 置空按只读失效；本地提交成功是回写前的过渡态。
 * 请求期间按钮禁用；只读态不渲染按钮、显示对应的中文提示。
 */
@Composable
private fun TaskConfirmCardView(
    card: com.poachedegg.agentmate.model.MessageCard,
    state: TaskConfirmCardUi?,
    onAnswer: (approve: Boolean) -> Unit,
) {
    val status = taskConfirmCardStatus(card, state)
    val pending = status == TaskConfirmCardStatus.PENDING
    val busy = state?.busy == true

    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerLow,
        border = BorderStroke(
            width = 1.dp,
            color = if (pending || busy) {
                MaterialTheme.colorScheme.error.copy(alpha = 0.4f)
            } else {
                MaterialTheme.colorScheme.outlineVariant
            },
        ),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(horizontal = Spacing.sm, vertical = Spacing.sm)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(
                    imageVector = Icons.Outlined.WarningAmber,
                    contentDescription = null,
                    tint = if (pending || busy) {
                        MaterialTheme.colorScheme.error
                    } else {
                        MaterialTheme.colorScheme.onSurfaceVariant
                    },
                    modifier = Modifier.size(16.dp),
                )
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = stringResource(R.string.chat_task_confirm_title),
                    style = MaterialTheme.typography.labelLarge,
                )
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = toolLabel(card.toolName.orEmpty()),
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                if (busy) {
                    CircularProgressIndicator(modifier = Modifier.size(14.dp), strokeWidth = 2.dp)
                }
            }

            // 待确认操作的摘要（后端截断到 200 字）；没有为 null 不渲染
            card.summary?.takeIf { it.isNotBlank() }?.let { summary ->
                Spacer(Modifier.height(Spacing.xxs))
                Text(
                    text = summary,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }

            // 可重试失败：后端中文说明，按钮保留可重试
            state?.error?.let { message ->
                Spacer(Modifier.height(Spacing.xxs))
                Text(
                    text = message,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                )
            }

            // 终态与失效提示（回写 / 本地失效 / 提交成功过渡）
            val statusHint = when (status) {
                TaskConfirmCardStatus.APPROVED -> stringResource(R.string.chat_task_confirm_approved)
                TaskConfirmCardStatus.REJECTED -> stringResource(R.string.chat_task_confirm_rejected)
                TaskConfirmCardStatus.TIMEOUT -> stringResource(R.string.chat_task_confirm_expired)
                TaskConfirmCardStatus.ANSWERED -> stringResource(R.string.chat_task_confirm_answered)
                TaskConfirmCardStatus.INVALID -> stringResource(R.string.chat_task_confirm_invalid)
                TaskConfirmCardStatus.PENDING -> null
            }
            statusHint?.let { hint ->
                Spacer(Modifier.height(Spacing.xxs))
                Text(
                    text = hint,
                    style = MaterialTheme.typography.bodySmall,
                    color = if (status == TaskConfirmCardStatus.ANSWERED || status == TaskConfirmCardStatus.INVALID) {
                        MaterialTheme.colorScheme.error
                    } else {
                        MaterialTheme.colorScheme.onSurfaceVariant
                    },
                )
            }

            if (pending) {
                Spacer(Modifier.height(Spacing.xs))
                Row(
                    horizontalArrangement = Arrangement.End,
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    // 按契约 actions 渲染（只画服务端建议的按钮，缺省回落两个）；
                    // busy 时禁用防连点（重复回答虽有后端 409 兜底，但本地禁用体验更对）
                    if (showsTaskConfirmReject(card)) {
                        TextButton(
                            onClick = { onAnswer(false) },
                            enabled = !busy,
                        ) {
                            Text(stringResource(R.string.chat_task_confirm_reject))
                        }
                        Spacer(Modifier.width(Spacing.xs))
                    }
                    if (showsTaskConfirmApprove(card)) {
                        Button(
                            onClick = { onAnswer(true) },
                            enabled = !busy,
                        ) {
                            Text(stringResource(R.string.chat_task_confirm_approve))
                        }
                    }
                }
            }
        }
    }
}

/**
 * 朗读状态条：进行中/暂停 + 第几句 + 暂停（继续）与停止，末尾是「边生成边朗读」开关
 * （自输入栏迁入：该开关只对朗读播放有意义，跟着朗读条走；亮 = 生成回复时自动朗读）
 */
@Composable
private fun SpeechStatusBar(
    speech: SpeechUiState,
    autoReadEnabled: Boolean,
    onAutoReadToggle: (Boolean) -> Unit,
    onPauseResume: () -> Unit,
    onStop: () -> Unit,
) {
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(horizontal = Spacing.sm, vertical = Spacing.xxs),
        ) {
            Icon(
                Icons.Filled.VolumeUp,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.primary,
                modifier = Modifier.size(16.dp),
            )
            Spacer(Modifier.width(Spacing.xs))
            Text(
                text = if (speech.paused) {
                    stringResource(R.string.chat_speech_paused)
                } else {
                    stringResource(R.string.chat_speech_ongoing, speech.sentenceIndex.coerceAtLeast(1))
                },
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.weight(1f),
            )
            TextButton(onClick = onPauseResume) {
                Text(stringResource(if (speech.paused) R.string.chat_speech_resume else R.string.chat_speech_pause))
            }
            TextButton(onClick = onStop) {
                Text(stringResource(R.string.chat_speech_stop))
            }
            // 「边生成边朗读」开关（N6 前半）
            IconButton(onClick = { onAutoReadToggle(!autoReadEnabled) }) {
                Icon(
                    if (autoReadEnabled) Icons.Filled.VolumeUp else Icons.Outlined.VolumeOff,
                    contentDescription = stringResource(R.string.chat_speech_auto_read),
                    tint = if (autoReadEnabled) {
                        MaterialTheme.colorScheme.primary
                    } else {
                        MaterialTheme.colorScheme.onSurfaceVariant
                    },
                    modifier = Modifier.size(20.dp),
                )
            }
        }
    }
}

@Composable
private fun ActionIcon(
    icon: androidx.compose.ui.graphics.vector.ImageVector,
    descriptionRes: Int,
    tint: androidx.compose.ui.graphics.Color? = null,
    onClick: () -> Unit,
) {
    IconButton(onClick = onClick) {
        Icon(
            icon,
            contentDescription = stringResource(descriptionRes),
            tint = tint ?: MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.size(18.dp),
        )
    }
}

/**
 * 思考过程块：生成中也默认收起——只露状态行（拍板口径：思考文字点开才看）；
 * 头部即折叠头：生成中显示「思考中/调用工具中 · N 秒」（点击展开实时滚动的
 * 思考文字，再点收起），正文开始/结束后回静态「思考过程」头，可展开回看。
 * 只有一层 Surface：头部行直接内嵌，避免与状态行的裸形态叠两层面板底色。
 */
@Composable
private fun ThinkingBlock(
    message: ChatMessage,
    phase: AgentStreamPhase?,
    elapsedSeconds: Int,
    /** 手动展开/收起的通知（流式消息上报给列表跟随触发键）；null = 不上报 */
    onThinkingToggle: (() -> Unit)? = null,
) {
    val thinkingActive = phase != null
    var expanded by rememberSaveable(message.id) { mutableStateOf(false) }
    // 思考结束只自动折叠一次；此后（如块滚出屏幕再滚回来重建）尊重用户手动展开的状态
    var autoCollapsed by rememberSaveable(message.id) { mutableStateOf(!thinkingActive) }
    LaunchedEffect(thinkingActive) {
        if (shouldAutoCollapseThinking(thinkingActive, autoCollapsed)) {
            expanded = false
            autoCollapsed = true
        }
    }
    // 块内跟随：思考进行中自动滚到最新一行；用户在块内上滑离开底部后不再打扰，
    // 滚回底部自动恢复。自身 scrollTo 也会落回底部，与用户贴底是同一种状态
    val thinkingScroll = rememberScrollState()
    val blockPinned = remember(message.id) { mutableStateOf(true) }
    LaunchedEffect(thinkingScroll) {
        snapshotFlow { thinkingScroll.value }.collect {
            blockPinned.value = isAtScrollBottom(thinkingScroll.value, thinkingScroll.maxValue)
        }
    }
    LaunchedEffect(message.reasoningContent?.length, expanded) {
        if (expanded && blockPinned.value) {
            thinkingScroll.scrollTo(thinkingScroll.maxValue)
        }
    }
    // 手动切换要上报：贴底时展开插入的高度（最多 240dp）没有增量触发补滚就全在折叠线下
    val toggle: () -> Unit = {
        expanded = !expanded
        onThinkingToggle?.invoke()
    }
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column {
            StreamStatusHeader(
                phase = phase,
                elapsedSeconds = elapsedSeconds,
                expandable = true,
                expanded = expanded,
                onToggle = toggle,
            )
            if (expanded) {
                Text(
                    text = message.reasoningContent.orEmpty(),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier
                        .fillMaxWidth()
                        .heightIn(max = 240.dp)
                        // 展开的长内容要能滚动，否则被截断看不全
                        .verticalScroll(thinkingScroll)
                        .padding(horizontal = Spacing.sm),
                )
                Spacer(Modifier.height(Spacing.xs))
            }
        }
    }
}

/**
 * 状态行（对话过程反馈）：动态光标 + 阶段文案 + 已用秒数，如「思考中 · 12 秒」；
 * 只透出阶段不透出工具名与内部阶段名。[expandable] 为 true 时兼任思考块折叠头
 * （整行可点、带 chevron，toggleable 语义让读屏知道可展开与当前状态）；裸状态行
 * （无思考文字）不可点。[phase] 为 null 时按静态「思考过程」样式渲染（仅思考块
 * 的完成态用到）。
 */
@Composable
private fun StreamStatusRow(
    phase: AgentStreamPhase?,
    elapsedSeconds: Int,
    expandable: Boolean,
    expanded: Boolean = false,
    onToggle: () -> Unit = {},
) {
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        modifier = Modifier.fillMaxWidth(),
    ) {
        StreamStatusHeader(phase, elapsedSeconds, expandable, expanded, onToggle)
    }
}

/** 状态行的行内容（不含面板底）：光标/图标 + 文案 + chevron，折叠头形态用 toggleable 语义 */
@Composable
private fun StreamStatusHeader(
    phase: AgentStreamPhase?,
    elapsedSeconds: Int,
    expandable: Boolean,
    expanded: Boolean,
    onToggle: () -> Unit,
) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .fillMaxWidth()
            .then(
                if (expandable) {
                    // toggleable 而非 clickable：无障碍服务读出「按钮，已展开/未展开」
                    Modifier.toggleable(value = expanded, role = Role.Button, onValueChange = { onToggle() })
                } else {
                    Modifier
                },
            )
            .padding(horizontal = Spacing.sm, vertical = Spacing.xs),
    ) {
        when (thinkingLead(phase != null)) {
            ThinkingLead.AnimatedCursor -> StreamingCursor()
            ThinkingLead.StaticIcon -> Icon(
                Icons.Outlined.Psychology,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.size(18.dp),
            )
        }
        Spacer(Modifier.width(Spacing.xs))
        Text(
            text = streamStatusLineText(phase, elapsedSeconds),
            style = MaterialTheme.typography.labelLarge,
            modifier = Modifier.weight(1f),
        )
        if (expandable) {
            Icon(
                if (expanded) Icons.Outlined.KeyboardArrowDown else Icons.Outlined.KeyboardArrowRight,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.size(18.dp),
            )
        }
    }
}

/** message.start 前的先行状态行：与思考块头同一样式；还没有思考文字，不可展开 */
@Composable
private fun StreamStartPendingRow(startedAtMs: Long) {
    val elapsedSeconds = rememberStreamElapsedSeconds(startedAtMs)
    StreamStatusRow(
        phase = AgentStreamPhase.Thinking,
        elapsedSeconds = elapsedSeconds,
        expandable = false,
    )
}

/** 工具过程条：进行中 / 成功 / 失败三种状态，展开看参数与结果摘要；相邻联网调用合并成组 */
@Composable
private fun ToolStrip(calls: List<ToolCallRecord>) {
    Column(verticalArrangement = Arrangement.spacedBy(Spacing.xxs)) {
        splitToolTrail(calls).forEach { segment ->
            when (segment) {
                is ToolTrailSegment.Single -> ToolRow(segment.call)
                is ToolTrailSegment.WebGroup -> WebToolGroup(segment.calls)
            }
        }
    }
}

/** 过程行状态图标：沙漏=进行中 / 对勾=成功 / 叉号=失败（单条行与联网组共用一套口径） */
@Composable
private fun ToolStatusIcon(success: Boolean?) {
    // 状态用图标：沙漏/对勾/叉号字符在不同机型上渲染差异大
    Icon(
        imageVector = when (success) {
            null -> Icons.Outlined.HourglassTop
            true -> Icons.Outlined.Check
            else -> Icons.Outlined.Close
        },
        contentDescription = stringResource(
            when (success) {
                null -> R.string.chat_tool_running
                true -> R.string.chat_tool_success
                else -> R.string.chat_tool_failed
            },
        ),
        tint = when (success) {
            null -> MaterialTheme.colorScheme.onSurfaceVariant
            true -> MaterialTheme.colorScheme.primary
            else -> MaterialTheme.colorScheme.error
        },
        modifier = Modifier.size(18.dp),
    )
}

/** 过程行右侧的状态短文案（与图标同口径） */
@Composable
private fun toolStatusText(success: Boolean?): String = stringResource(
    when (success) {
        null -> R.string.chat_tool_running
        true -> R.string.chat_tool_success
        else -> R.string.chat_tool_failed
    },
)

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun ToolRow(call: ToolCallRecord) {
    var expanded by rememberSaveable(call.callId) { mutableStateOf(false) }
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .combinedClickable(onClick = { expanded = !expanded })
                    .padding(horizontal = Spacing.sm, vertical = Spacing.xs),
            ) {
                ToolStatusIcon(call.success)
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = toolLabel(call.toolName),
                    style = MaterialTheme.typography.labelLarge,
                    modifier = Modifier.weight(1f),
                )
                Text(
                    text = toolStatusText(call.success),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            if (expanded) {
                if (call.argumentsJson.isNotBlank()) {
                    Text(
                        text = call.argumentsJson,
                        style = MaterialTheme.typography.bodySmall.copy(fontFamily = FontFamily.Monospace),
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(horizontal = Spacing.sm),
                    )
                }
                call.resultSummary?.let {
                    Text(
                        text = it,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 4,
                        modifier = Modifier.padding(horizontal = Spacing.sm, vertical = Spacing.xxs),
                    )
                }
            }
        }
    }
}

/**
 * 相邻联网调用的合并组：默认只露一行「联网搜索 · N 步」，点击展开成逐条过程行。
 * 展开状态以组内第一个调用的 callId 记住——流式过程中组只会长（首个调用不变），
 * 已展开的不会因新步骤到达而收起；步数与整体状态随新调用实时刷新。
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun WebToolGroup(calls: List<ToolCallRecord>) {
    var expanded by rememberSaveable(calls.first().callId) { mutableStateOf(false) }
    val groupSuccess = webGroupSuccess(calls)
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .combinedClickable(onClick = { expanded = !expanded })
                    .padding(horizontal = Spacing.sm, vertical = Spacing.xs),
            ) {
                ToolStatusIcon(groupSuccess)
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = stringResource(R.string.chat_tool_search_group, calls.size),
                    style = MaterialTheme.typography.labelLarge,
                    modifier = Modifier.weight(1f),
                )
                Text(
                    text = toolStatusText(groupSuccess),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Icon(
                    if (expanded) Icons.Outlined.KeyboardArrowDown else Icons.Outlined.KeyboardArrowRight,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.size(18.dp),
                )
            }
            if (expanded) {
                // 展开后逐条照常展示（状态、参数、结果摘要），缩进表达归属本组
                Column(
                    verticalArrangement = Arrangement.spacedBy(Spacing.xxs),
                    modifier = Modifier.padding(start = Spacing.sm, end = Spacing.sm, bottom = Spacing.xs),
                ) {
                    calls.forEach { call ->
                        ToolRow(call)
                    }
                }
            }
        }
    }
}

/**
 * 引用来源卡片：序号（下标 + 1，对应正文里的 [n] 标记）。
 * 文档附件引用（file_id 非空）与知识库引用点击打开底部弹层看完整片段（弹层标题区分）；
 * 联网引用保持现状，点击用系统浏览器打开链接。联网来源默认只露第一条，
 * 其余收进「展开其余 N 个来源」——一次回答引用十几条网页时列表不再被刷穿。
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun CitationCards(citations: List<Citation>) {
    val context = LocalContext.current
    var selectedCitation by remember { mutableStateOf<Citation?>(null) }
    // 联网来源的收起集合（纯逻辑单测覆盖）：知识库/附件引用不进集合，显示不受影响
    val hiddenWebIndexes = hiddenWebCitationIndexes(citations)
    var webExpanded by remember { mutableStateOf(false) }
    Column(verticalArrangement = Arrangement.spacedBy(Spacing.xxs)) {
        citations.forEachIndexed { index, citation ->
            when {
                // 附件引用：本轮发送的文档被读取后的定位引用
                citation.fileId != null -> KnowledgeCitationCard(
                    index = index + 1,
                    icon = Icons.Outlined.Description,
                    titleLine = citationCardTitleLine(
                        citation.title,
                        citation.pageNumber?.let { stringResource(R.string.chat_citation_page, it) },
                    ),
                    snippetFirstLine = citationSnippetFirstLine(citation.snippet),
                    onClick = { selectedCitation = citation },
                )
                isKnowledgeCitation(citation) -> KnowledgeCitationCard(
                    index = index + 1,
                    icon = Icons.AutoMirrored.Outlined.MenuBook,
                    titleLine = citationCardTitleLine(
                        citation.title,
                        citation.pageNumber?.let { stringResource(R.string.chat_citation_page, it) },
                    ),
                    snippetFirstLine = citationSnippetFirstLine(citation.snippet),
                    onClick = { selectedCitation = citation },
                )
                // 联网（与无定位字段的兜底）引用：收起时第一条照常显示，其余不渲染
                else -> if (webExpanded || index !in hiddenWebIndexes) {
                    Surface(
                        shape = RoundedCornerShape(Radii.control),
                        color = MaterialTheme.colorScheme.surfaceContainerHighest,
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            modifier = Modifier
                                .combinedClickable(onClick = {
                                    // 只放行 http/https，避免非 web 协议被拉起外部应用
                                    citation.url
                                        ?.takeIf { it.startsWith("http://") || it.startsWith("https://") }
                                        ?.let { url ->
                                            runCatching {
                                                context.startActivity(
                                                    android.content.Intent(
                                                        android.content.Intent.ACTION_VIEW,
                                                        android.net.Uri.parse(url),
                                                    ),
                                                )
                                            }
                                        }
                                })
                                .padding(horizontal = Spacing.sm, vertical = Spacing.xs),
                        ) {
                            Column(Modifier.weight(1f)) {
                                Text(
                                    text = citation.title,
                                    style = MaterialTheme.typography.labelLarge,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                citation.snippet?.let {
                                    Text(
                                        text = it,
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                        maxLines = 2,
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
        // 按钮计数 = 收起时被隐藏的条数（展开后不再隐藏，按钮只负责收起）
        if (hiddenWebIndexes.isNotEmpty()) {
            TextButton(onClick = { webExpanded = !webExpanded }) {
                Text(
                    text = stringResource(
                        if (webExpanded) {
                            R.string.chat_citation_web_collapse
                        } else {
                            R.string.chat_citation_web_expand
                        },
                        hiddenWebIndexes.size,
                    ),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
    // 弹层标题按引用类型区分：附件引用与知识库引用共用一套片段展示
    CitationDetailSheet(
        citation = selectedCitation,
        onDismiss = { selectedCitation = null },
        title = stringResource(
            if (selectedCitation?.fileId != null) {
                R.string.chat_attachment_citation_snippet_title
            } else {
                R.string.chat_citation_snippet_title
            },
        ),
    )
}

/** 带序号的引用卡片（知识库命中与文档附件引用共用）：序号 + 图标 + 标题/页码 + 片段首行 */
@Composable
private fun KnowledgeCitationCard(
    index: Int,
    icon: androidx.compose.ui.graphics.vector.ImageVector,
    titleLine: String,
    snippetFirstLine: String?,
    onClick: () -> Unit,
) {
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier
                .combinedClickable(onClick = onClick)
                .padding(horizontal = Spacing.sm, vertical = Spacing.xs),
        ) {
            Text(
                text = index.toString(),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.primary,
                modifier = Modifier.widthIn(min = 18.dp),
            )
            Icon(
                icon,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.size(16.dp),
            )
            Spacer(Modifier.width(Spacing.xs))
            Column(Modifier.weight(1f)) {
                Text(
                    text = titleLine,
                    style = MaterialTheme.typography.labelLarge,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                snippetFirstLine?.let {
                    Text(
                        text = it,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

/** 分支切换器：‹ i/n ›，生成中由 ViewModel 侧拦截 */
@Composable
private fun BranchSwitcher(branch: BranchInfo, onSwitchBranch: (String) -> Unit) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier.padding(top = Spacing.xxs),
    ) {
        IconButton(
            onClick = { branch.siblingIds.getOrNull(branch.index - 2)?.let(onSwitchBranch) },
            enabled = branch.index > 1,
            modifier = Modifier.size(48.dp),
        ) {
            Icon(
                Icons.Outlined.KeyboardArrowLeft,
                contentDescription = stringResource(R.string.chat_branch_previous),
                modifier = Modifier.size(20.dp),
            )
        }
        Text(
            text = "${branch.index}/${branch.count}",
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        IconButton(
            onClick = { branch.siblingIds.getOrNull(branch.index)?.let(onSwitchBranch) },
            enabled = branch.index < branch.count,
            modifier = Modifier.size(48.dp),
        ) {
            Icon(
                Icons.Outlined.KeyboardArrowRight,
                contentDescription = stringResource(R.string.chat_branch_next),
                modifier = Modifier.size(20.dp),
            )
        }
    }
}

/** 行内错误 → 界面文案：枚举项走资源，Raw 原样展示后端中文说明 */
@Composable
private fun ChatUiError.text(): String = when (this) {
    ChatUiError.GenerationLock -> stringResource(R.string.chat_error_generation_lock)
    ChatUiError.UploadPending -> stringResource(R.string.chat_error_upload_pending)
    ChatUiError.TooManyImages -> stringResource(R.string.chat_error_too_many_images)
    ChatUiError.UnsupportedDocument -> stringResource(R.string.chat_error_unsupported_document)
    ChatUiError.DocumentTooLarge -> stringResource(R.string.chat_error_document_too_large)
    ChatUiError.TooManyDocuments -> stringResource(R.string.chat_error_too_many_documents)
    ChatUiError.StreamInterrupted -> stringResource(R.string.chat_error_stream_interrupted)
    ChatUiError.SpeechEmpty -> stringResource(R.string.chat_speech_empty)
    ChatUiError.SpeechFailed -> stringResource(R.string.chat_speech_failed)
    // 存储超限走 Snackbar 动作分支（组合期提前解出 message），这里兜底原样透传
    is ChatUiError.StorageQuota -> message
    is ChatUiError.Raw -> message
}

// ---- 文档选择的内容解析（IO 协程内调用；ViewModel 不碰 Uri/Context） ----

/** 选择器返回的 Uri 的展示名；查询不到时退回路径末段 */
private fun documentDisplayName(context: android.content.Context, uri: android.net.Uri): String? =
    runCatching {
        var name: String? = null
        context.contentResolver.query(
            uri,
            arrayOf(android.provider.OpenableColumns.DISPLAY_NAME),
            null,
            null,
            null,
        )?.use { cursor ->
            val idx = cursor.getColumnIndex(android.provider.OpenableColumns.DISPLAY_NAME)
            if (idx >= 0 && cursor.moveToFirst()) name = cursor.getString(idx)
        }
        name ?: uri.lastPathSegment
    }.getOrNull()

/** 文件大小（字节）；提供方没给时返回 -1，由调用方读字节后再预判 */
private fun documentSize(context: android.content.Context, uri: android.net.Uri): Long =
    runCatching {
        var size = -1L
        context.contentResolver.query(
            uri,
            arrayOf(android.provider.OpenableColumns.SIZE),
            null,
            null,
            null,
        )?.use { cursor ->
            val idx = cursor.getColumnIndex(android.provider.OpenableColumns.SIZE)
            if (idx >= 0 && cursor.moveToFirst() && !cursor.isNull(idx)) size = cursor.getLong(idx)
        }
        size
    }.getOrDefault(-1L)

/** 整读文件字节；读取失败返回 null（待发送 chip 置为失败可重试） */
private fun readDocumentBytes(context: android.content.Context, uri: android.net.Uri): ByteArray? =
    runCatching {
        context.contentResolver.openInputStream(uri)?.use { it.readBytes() }
    }.getOrNull()

/**
 * 输入栏（精简为微信式单排）：编辑横幅 + 待发送图片/文档（删除触控 ≥40dp）+
 * 语音输入/输入框/「+」/发送 同排；图片、文档、通话、朗读开关收进「+」面板，
 * 「边生成边朗读」开关迁到朗读状态条。录音、识别、识别失败三条状态条按需出现。
 */
@Composable
private fun ChatInputBar(
    state: ChatUiState,
    voiceInput: VoiceInputUiState,
    /** 「+」面板展开态：决定「+」按钮的无障碍描述 */
    plusPanelVisible: Boolean,
    /** 输入框的焦点控制器：桌面小组件「提问」入口进主对话时聚焦并弹键盘 */
    focusRequester: androidx.compose.ui.focus.FocusRequester,
    onDraftChange: (String) -> Unit,
    onCancelEdit: () -> Unit,
    onRemoveImage: (String) -> Unit,
    onRemoveDocument: (String) -> Unit,
    onRetryDocument: (String) -> Unit,
    onVoiceStart: () -> Unit,
    onVoiceStop: () -> Unit,
    onRetryVoice: () -> Unit,
    onDismissVoiceError: () -> Unit,
    onPlusToggle: () -> Unit,
    onSend: () -> Unit,
    onStop: () -> Unit,
) {
    val generating = state.isStreaming
    val voice = voiceInput
    // 离线只读（离线缓存）：输入栏禁用，占位说明换成「联网后可以继续对话」
    val readOnly = state.isOffline
    Surface(
        shape = RoundedCornerShape(Radii.card),
        color = MaterialTheme.colorScheme.surfaceContainer,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
        modifier = Modifier
            .fillMaxWidth()
            .navigationBarsPadding()
            .imePadding()
            .padding(horizontal = Spacing.xl, vertical = Spacing.sm),
    ) {
        Column(Modifier.padding(Spacing.sm)) {
            if (state.editingMessageId != null) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Icon(
                        Icons.Outlined.Edit,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.size(16.dp),
                    )
                    Spacer(Modifier.width(Spacing.xs))
                    Text(
                        text = stringResource(R.string.chat_edit_banner),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.weight(1f),
                    )
                    TextButton(onClick = onCancelEdit) {
                        Text(stringResource(R.string.common_cancel))
                    }
                }
            }
            if (state.pendingImages.isNotEmpty()) {
                Row(
                    modifier = Modifier.horizontalScroll(rememberScrollState()),
                    horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
                ) {
                    state.pendingImages.forEach { image ->
                        Box {
                            AsyncImage(
                                model = image.localId,
                                contentDescription = null,
                                contentScale = ContentScale.Crop,
                                modifier = Modifier
                                    .size(56.dp)
                                    .clip(RoundedCornerShape(Radii.control)),
                            )
                            if (image.fileId == null) {
                                Text(
                                    text = stringResource(R.string.chat_uploading),
                                    style = MaterialTheme.typography.labelSmall,
                                    modifier = Modifier.align(Alignment.Center),
                                )
                            }
                            // 删除按钮触控区 40dp：原来 20dp 几乎点不中
                            Surface(
                                shape = CircleShape,
                                color = MaterialTheme.colorScheme.surfaceContainer,
                                modifier = Modifier.align(Alignment.TopEnd),
                            ) {
                                IconButton(
                                    onClick = { onRemoveImage(image.localId) },
                                    modifier = Modifier.size(40.dp),
                                ) {
                                    Icon(
                                        Icons.Outlined.Delete,
                                        contentDescription = stringResource(R.string.common_delete),
                                        modifier = Modifier.size(16.dp),
                                    )
                                }
                            }
                        }
                    }
                }
                Spacer(Modifier.height(Spacing.xs))
            }
            // 待发送文档：竖排 chip（文件名 + 上传中/大小/失败重试 + 移除）
            if (state.pendingDocuments.isNotEmpty()) {
                Column(verticalArrangement = Arrangement.spacedBy(Spacing.xxs)) {
                    state.pendingDocuments.forEach { document ->
                        PendingDocumentChip(
                            document = document,
                            onRetry = { onRetryDocument(document.localId) },
                            onRemove = { onRemoveDocument(document.localId) },
                        )
                    }
                }
                Spacer(Modifier.height(Spacing.xs))
            }
            // 语音输入的三种状态条：录音中（实时音量与时长）、识别中、失败可重试
            when {
                voice.recording -> {
                    VoiceRecordingStrip(level = voice.level, durationMs = voice.durationMs)
                    Spacer(Modifier.height(Spacing.xs))
                }
                voice.recognizing -> {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                        Spacer(Modifier.width(Spacing.xs))
                        Text(
                            text = stringResource(R.string.chat_voice_recognizing),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    Spacer(Modifier.height(Spacing.xs))
                }
                voice.recognizeError -> {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Text(
                            text = stringResource(R.string.chat_voice_failed),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.error,
                            modifier = Modifier.weight(1f),
                        )
                        TextButton(onClick = onRetryVoice) {
                            Text(stringResource(R.string.common_retry))
                        }
                        TextButton(onClick = onDismissVoiceError) {
                            Text(stringResource(R.string.common_cancel))
                        }
                    }
                    Spacer(Modifier.height(Spacing.xs))
                }
            }
            // 主排：语音输入在最左（口述是高频用法）、输入框、扩展面板「+」、发送/停止。
            // 原来的图片/文档/朗读开关/通话四个按钮已收进「+」面板与朗读状态条
            Row(verticalAlignment = Alignment.Bottom) {
                VoiceInputButton(
                    recording = voice.recording,
                    recognizing = voice.recognizing,
                    onStart = onVoiceStart,
                    onStop = onVoiceStop,
                )
                OutlinedTextField(
                    value = state.draft,
                    onValueChange = onDraftChange,
                    placeholder = {
                        Text(
                            stringResource(
                                when {
                                    // 服务器繁忙（限流/5xx）与真断网共用只读输入，但口径要分开
                                    readOnly && state.serverBusy -> R.string.chat_busy_input_hint
                                    readOnly -> R.string.offline_input_hint
                                    else -> R.string.chat_input_hint
                                },
                            )
                        )
                    },
                    enabled = !readOnly,
                    shape = RoundedCornerShape(Radii.control),
                    colors = OutlinedTextFieldDefaults.colors(
                        focusedContainerColor = MaterialTheme.colorScheme.surfaceContainer,
                        unfocusedContainerColor = MaterialTheme.colorScheme.surfaceContainer,
                        focusedBorderColor = MaterialTheme.colorScheme.outlineVariant,
                        unfocusedBorderColor = MaterialTheme.colorScheme.outlineVariant,
                    ),
                    maxLines = 4,
                    modifier = Modifier
                        .weight(1f)
                        .heightIn(min = 48.dp)
                        .focusRequester(focusRequester),
                )
                // 「+」扩展面板入口（微信式）：展开态与收起态的无障碍描述不同
                IconButton(onClick = onPlusToggle, modifier = Modifier.size(48.dp)) {
                    Icon(
                        Icons.Outlined.Add,
                        contentDescription = stringResource(
                            if (plusPanelVisible) R.string.chat_plus_collapse else R.string.chat_plus_expand,
                        ),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                if (generating) {
                    // 停止按钮：与发送按钮同规格的 40dp 圆形容器、居中停止图标
                    IconButton(onClick = onStop, modifier = Modifier.size(48.dp)) {
                        Box(
                            modifier = Modifier
                                .size(40.dp)
                                .clip(CircleShape)
                                .background(MaterialTheme.colorScheme.errorContainer),
                            contentAlignment = Alignment.Center,
                        ) {
                            Icon(
                                Icons.Outlined.Stop,
                                contentDescription = stringResource(R.string.chat_action_stop),
                                tint = MaterialTheme.colorScheme.error,
                                modifier = Modifier.size(20.dp),
                            )
                        }
                    }
                } else {
                    GradientSendButton(
                        onClick = onSend,
                        enabled = !readOnly &&
                            (state.draft.isNotBlank() ||
                                state.pendingImages.isNotEmpty() ||
                                state.pendingDocuments.isNotEmpty()),
                        contentDescription = stringResource(R.string.chat_action_send),
                    )
                }
            }
        }
    }
}

/** 录音状态条：红点 + 实时音量条 + 时长 + 操作提示 */
@Composable
private fun VoiceRecordingStrip(level: Float, durationMs: Long) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Box(
            modifier = Modifier
                .size(10.dp)
                .clip(CircleShape)
                .background(MaterialTheme.colorScheme.error),
        )
        Spacer(Modifier.width(Spacing.sm))
        // 实时音量条：轨道 + 按振幅撑宽的前景条
        Box(
            modifier = Modifier
                .weight(1f)
                .height(6.dp)
                .clip(RoundedCornerShape(Radii.control))
                .background(MaterialTheme.colorScheme.surfaceContainerHighest),
        ) {
            Box(
                modifier = Modifier
                    .fillMaxWidth(level.coerceIn(0f, 1f))
                    .height(6.dp)
                    .clip(RoundedCornerShape(Radii.control))
                    .background(MaterialTheme.colorScheme.primary),
            )
        }
        Spacer(Modifier.width(Spacing.sm))
        Text(
            text = formatVoiceDuration(durationMs),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Spacer(Modifier.width(Spacing.sm))
        Text(
            text = stringResource(R.string.chat_voice_recording_hint),
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

/**
 * 语音输入按钮（G3）：按住说话，也支持点一下开始、再点一下结束；
 * 麦克风权限未授予时先申请，永久拒绝给说明与去系统设置的入口。
 */
@Composable
private fun VoiceInputButton(
    recording: Boolean,
    recognizing: Boolean,
    onStart: () -> Unit,
    onStop: () -> Unit,
) {
    val context = LocalContext.current
    var hasPermission by remember {
        mutableStateOf(
            ContextCompat.checkSelfPermission(context, Manifest.permission.RECORD_AUDIO) ==
                PackageManager.PERMISSION_GRANTED,
        )
    }
    // 申请被拒后给说明；shouldShowRationale=false 的二次拒绝即永久拒绝，出口只有系统设置
    var showRationale by remember { mutableStateOf(false) }
    val permissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { granted ->
        hasPermission = granted
        if (!granted) showRationale = true
    }
    // 从系统设置返回时重新检查：授权后可直接开始录音
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                hasPermission = ContextCompat.checkSelfPermission(
                    context,
                    Manifest.permission.RECORD_AUDIO,
                ) == PackageManager.PERMISSION_GRANTED
                if (hasPermission) showRationale = false
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    // 按压状态机（纯逻辑在上面的 internal 函数里，单测覆盖）
    var phase by remember { mutableStateOf(VoicePressPhase.IDLE) }
    var pressAt by remember { mutableStateOf(0L) }
    fun applyAction(action: VoicePressAction) {
        when (action) {
            VoicePressAction.Start -> {
                if (hasPermission) {
                    onStart()
                } else {
                    permissionLauncher.launch(Manifest.permission.RECORD_AUDIO)
                }
            }
            VoicePressAction.Stop -> onStop()
            VoicePressAction.None -> Unit
        }
    }
    // 录到 120 秒上限自动结束：界面相位与录音状态保持一致
    LaunchedEffect(recording) {
        if (!recording && phase != VoicePressPhase.IDLE) {
            val (_, action) = onVoiceAutoStop(phase)
            phase = VoicePressPhase.IDLE
            applyAction(action)
        }
    }

    Box(
        modifier = Modifier
            .size(48.dp)
            .pointerInput(hasPermission, recognizing) {
                detectTapGestures(
                    onPress = {
                        val (next, action) = onVoicePressDown(phase)
                        pressAt = System.currentTimeMillis()
                        phase = next
                        applyAction(action)
                        tryAwaitRelease()
                        val (settled, releaseAction) = onVoicePressUp(
                            phase,
                            System.currentTimeMillis() - pressAt,
                        )
                        phase = settled
                        applyAction(releaseAction)
                    },
                )
            },
        contentAlignment = Alignment.Center,
    ) {
        Icon(
            when {
                !hasPermission -> Icons.Outlined.MicOff
                recording -> Icons.Outlined.Stop
                else -> Icons.Outlined.Mic
            },
            contentDescription = stringResource(R.string.chat_action_voice),
            tint = when {
                !hasPermission -> MaterialTheme.colorScheme.onSurfaceVariant
                recording -> MaterialTheme.colorScheme.error
                else -> MaterialTheme.colorScheme.onSurfaceVariant
            },
        )
    }

    if (showRationale) {
        AlertDialog(
            onDismissRequest = { showRationale = false },
            title = { Text(stringResource(R.string.chat_action_voice)) },
            text = { Text(stringResource(R.string.chat_voice_permission_rationale)) },
            confirmButton = {
                TextButton(onClick = {
                    showRationale = false
                    context.startActivity(
                        Intent(
                            Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
                            Uri.fromParts("package", context.packageName, null),
                        ),
                    )
                }) {
                    Text(stringResource(R.string.chat_voice_open_settings))
                }
            },
            dismissButton = {
                TextButton(onClick = {
                    showRationale = false
                    permissionLauncher.launch(Manifest.permission.RECORD_AUDIO)
                }) {
                    Text(stringResource(R.string.chat_voice_permission_grant))
                }
            },
        )
    }
}
