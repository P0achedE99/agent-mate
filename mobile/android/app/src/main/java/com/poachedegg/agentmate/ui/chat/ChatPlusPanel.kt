package com.poachedegg.agentmate.ui.chat

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.provider.Settings
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.VolumeUp
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material.icons.outlined.AccountBalanceWallet
import androidx.compose.material.icons.outlined.AttachFile
import androidx.compose.material.icons.outlined.Checklist
import androidx.compose.material.icons.outlined.Image
import androidx.compose.material.icons.outlined.Mic
import androidx.compose.material.icons.outlined.Phone
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalLifecycleOwner
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.paneTitle
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.ui.navigation.Routes
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

// ---- 「+」扩展面板的纯逻辑口径（单测直接覆盖；组合层只负责呈现） ----

/** 面板功能条目：输入栏收进来的（图片/手绘/文件/通话）+ 直达页面的入口（朗读/速记/记账/待办） */
internal enum class ChatPlusEntry { IMAGE, DOCUMENT, DRAW, CALL, SPEAK, VOICE_NOTE, FINANCE, TODO }

/** 面板宫格的固定顺序：图片、文件、手绘、通话、朗读、速记、记账、待办 */
internal val chatPlusEntries: List<ChatPlusEntry> = listOf(
    ChatPlusEntry.IMAGE,
    ChatPlusEntry.DOCUMENT,
    ChatPlusEntry.DRAW,
    ChatPlusEntry.CALL,
    ChatPlusEntry.SPEAK,
    ChatPlusEntry.VOICE_NOTE,
    ChatPlusEntry.FINANCE,
    ChatPlusEntry.TODO,
)

/** 每行摆 4 个（微信式宫格），最后一行不足 4 个时右侧留空槽对齐 */
internal const val CHAT_PLUS_COLUMNS = 4

/** 条目清单按 4 列折行 */
internal fun chatPlusEntryRows(): List<List<ChatPlusEntry>> = chatPlusEntries.chunked(CHAT_PLUS_COLUMNS)

/** 条目可用性：只有「朗读」依赖当前存在可朗读的回答，其余恒可用 */
internal fun isPlusEntryEnabled(entry: ChatPlusEntry, speakable: Boolean): Boolean = when (entry) {
    ChatPlusEntry.SPEAK -> speakable
    else -> true
}

/**
 * 「朗读」的可朗读目标：路径上最后一条正文非空、未失败的助手回答。
 * 生成中不提供（回答未成形，与消息操作条「生成中不显示朗读」同一口径）；
 * 用户消息、空正文（含只有思考过程/工具调用）与失败回答都不算可朗读。
 */
internal fun speakableAnswerId(path: List<ChatMessage>, isStreaming: Boolean): String? {
    if (isStreaming) return null
    return path.lastOrNull {
        it.role == MessageRole.ASSISTANT &&
            it.content.isNotBlank() &&
            it.status != MessageStatus.FAILED
    }?.id
}

/** 面板展开/收起的事件源 */
internal enum class PlusPanelEvent {
    /** 点输入栏的「+」：开↔关翻转 */
    TOGGLE_BUTTON,
    /** 键盘弹出：面板与键盘互斥（二选一），让位给键盘 */
    KEYBOARD_SHOWN,
    /** 点面板外的消息区 */
    TAP_OUTSIDE,
    /** 返回键 */
    BACK_PRESSED,
    /** 切换会话 */
    SESSION_SWITCHED,
    /** 点了面板里的功能条目 */
    ITEM_CLICKED,
}

/**
 * 面板展开状态机（纯逻辑，单测覆盖）：只有「+」按钮翻转开关，
 * 其余一切事件（键盘、点外面、返回、切会话、点条目）都收起。
 */
internal fun nextPlusPanelVisible(current: Boolean, event: PlusPanelEvent): Boolean = when (event) {
    PlusPanelEvent.TOGGLE_BUTTON -> !current
    PlusPanelEvent.KEYBOARD_SHOWN,
    PlusPanelEvent.TAP_OUTSIDE,
    PlusPanelEvent.BACK_PRESSED,
    PlusPanelEvent.SESSION_SWITCHED,
    PlusPanelEvent.ITEM_CLICKED,
    -> false
}

/** 条目 → 跳转路由（纯逻辑，单测固化）；选图/手绘/选文档/通话/朗读是就地动作，返回 null */
internal fun plusEntryRoute(entry: ChatPlusEntry): String? = when (entry) {
    ChatPlusEntry.VOICE_NOTE -> Routes.VOICE_NOTES
    ChatPlusEntry.FINANCE -> Routes.FINANCE
    ChatPlusEntry.TODO -> Routes.todo(null)
    else -> null
}

// ---- 组合层 ----

/**
 * 对话页的「+」扩展面板：点击输入栏「+」后从底部向上推出（把消息区顶上去，
 * 不悬浮盖住），宫格摆 8 个功能，每行 4 个、图标在上文字在下。
 * 底部安全区由其下方的输入栏（navigationBarsPadding/imePadding）负责，
 * 面板只占输入栏上方的空间，不重复叠加导航栏内边距。
 */
@Composable
internal fun ChatPlusPanel(
    /** 「朗读」是否可用（当前无可朗读的回答时置灰） */
    speakEnabled: Boolean,
    /** 条目点击统一回调；通话条目在面板内部先过麦克风权限，放行后才回调 */
    onEntryClick: (ChatPlusEntry) -> Unit,
    modifier: Modifier = Modifier,
) {
    // 半模态面板语义：无障碍服务把整个面板当作一个带标题的窗格朗读
    val paneTitleText = stringResource(R.string.chat_plus_pane_title)
    Surface(
        color = MaterialTheme.colorScheme.surfaceContainer,
        modifier = modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier
                .padding(horizontal = Spacing.lg, vertical = Spacing.md)
                .semantics { paneTitle = paneTitleText },
        ) {
            chatPlusEntryRows().forEach { row ->
                Row(Modifier.fillMaxWidth()) {
                    row.forEach { entry ->
                        Box(Modifier.weight(1f)) {
                            when (entry) {
                                ChatPlusEntry.CALL -> PlusCallCell(onEntryClick)
                                else -> PlusEntryCell(
                                    icon = iconFor(entry),
                                    label = labelFor(entry),
                                    enabled = isPlusEntryEnabled(entry, speakEnabled),
                                    onClick = { onEntryClick(entry) },
                                )
                            }
                        }
                    }
                    // 不足 4 个的末行补空槽，保持宫格按 4 列对齐
                    repeat(CHAT_PLUS_COLUMNS - row.size) { Spacer(Modifier.weight(1f)) }
                }
            }
        }
    }
}

private fun iconFor(entry: ChatPlusEntry): ImageVector = when (entry) {
    ChatPlusEntry.IMAGE -> Icons.Outlined.Image
    ChatPlusEntry.DOCUMENT -> Icons.Outlined.AttachFile
    ChatPlusEntry.DRAW -> Icons.Outlined.Edit
    ChatPlusEntry.CALL -> Icons.Outlined.Phone
    ChatPlusEntry.SPEAK -> Icons.Filled.VolumeUp
    ChatPlusEntry.VOICE_NOTE -> Icons.Outlined.Mic
    ChatPlusEntry.FINANCE -> Icons.Outlined.AccountBalanceWallet
    ChatPlusEntry.TODO -> Icons.Outlined.Checklist
}

@Composable
private fun labelFor(entry: ChatPlusEntry): String = when (entry) {
    // 图片/文件/通话/朗读沿用输入栏与消息操作条的既有文案令牌；
    // 速记/记账/待办沿用各自页面与底部页签的既有文案令牌
    ChatPlusEntry.IMAGE -> stringResource(R.string.chat_action_image)
    ChatPlusEntry.DOCUMENT -> stringResource(R.string.chat_action_document)
    // 手绘白板（S20）：画一张草图，导出 PNG 走图片附件路径
    ChatPlusEntry.DRAW -> stringResource(R.string.whiteboard_entry)
    ChatPlusEntry.CALL -> stringResource(R.string.chat_action_call)
    ChatPlusEntry.SPEAK -> stringResource(R.string.chat_action_speak)
    ChatPlusEntry.VOICE_NOTE -> stringResource(R.string.voicenote_title)
    ChatPlusEntry.FINANCE -> stringResource(R.string.nav_finance)
    ChatPlusEntry.TODO -> stringResource(R.string.nav_todo)
}

/** 宫格单元：图标在上、文字在下，整格可点、高度 ≥48dp 触控目标；置灰时不可点 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun PlusEntryCell(
    icon: ImageVector,
    label: String,
    enabled: Boolean,
    onClick: () -> Unit,
) {
    Column(
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
        modifier = Modifier
            .heightIn(min = 72.dp)
            .clip(RoundedCornerShape(Radii.control))
            .then(if (enabled) Modifier.combinedClickable(onClick = onClick) else Modifier)
            .padding(vertical = Spacing.xs)
            .alpha(if (enabled) 1f else 0.38f),
    ) {
        Icon(
            icon,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.size(24.dp),
        )
        Spacer(Modifier.height(Spacing.xxs))
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            maxLines = 1,
        )
    }
}

/**
 * 面板里的语音通话条目（G5/N6 通话部分，自输入栏迁入）：无麦克风权限先申请，
 * 授权才回调放行；被拒给说明，永久拒绝（二次拒绝不出 rationale）的出口只有系统设置。
 * 与语音输入按钮共用一套权限处理写法（原输入栏通话按钮逻辑照搬，触控目标换成整格）。
 */
@Composable
private fun PlusCallCell(onGranted: (ChatPlusEntry) -> Unit) {
    val context = LocalContext.current
    var hasPermission by remember {
        mutableStateOf(
            ContextCompat.checkSelfPermission(context, Manifest.permission.RECORD_AUDIO) ==
                PackageManager.PERMISSION_GRANTED,
        )
    }
    var showRationale by remember { mutableStateOf(false) }
    // 刚点了通话去申请权限：授权回来直接开始通话。只靠 ActivityResult
    // 回调在部分 ROM（MuMu 实测）上收不到结果，ON_RESUME 兜底也按这个标志走
    var pendingStart by remember { mutableStateOf(false) }
    val permissionLauncher = androidx.activity.compose.rememberLauncherForActivityResult(
        androidx.activity.result.contract.ActivityResultContracts.RequestPermission(),
    ) { granted ->
        hasPermission = granted
        if (granted && pendingStart) {
            pendingStart = false
            onGranted(ChatPlusEntry.CALL)
        } else if (!granted) {
            pendingStart = false
            showRationale = true
        }
    }
    // 从系统权限弹窗/设置返回时重新检查；授权后清掉说明。部分 ROM 不回调
    // 权限结果，这里按 pendingStart 兜底补一次「授权即开始通话」
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                hasPermission = ContextCompat.checkSelfPermission(
                    context,
                    Manifest.permission.RECORD_AUDIO,
                ) == PackageManager.PERMISSION_GRANTED
                if (hasPermission) {
                    showRationale = false
                    if (pendingStart) {
                        pendingStart = false
                        onGranted(ChatPlusEntry.CALL)
                    }
                } else {
                    // 被拒不再挂起自动开始，避免之后无关的 ON_RESUME 意外触发通话
                    pendingStart = false
                }
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    PlusEntryCell(
        icon = Icons.Outlined.Phone,
        label = stringResource(R.string.chat_action_call),
        enabled = true,
        onClick = {
            if (hasPermission) {
                onGranted(ChatPlusEntry.CALL)
            } else {
                pendingStart = true
                permissionLauncher.launch(Manifest.permission.RECORD_AUDIO)
            }
        },
    )

    if (showRationale) {
        AlertDialog(
            onDismissRequest = { showRationale = false },
            title = { Text(stringResource(R.string.chat_action_call)) },
            text = { Text(stringResource(R.string.call_permission_rationale)) },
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
                    // 从说明弹窗里再授一次：授权回来同样直接开始通话
                    pendingStart = true
                    permissionLauncher.launch(Manifest.permission.RECORD_AUDIO)
                }) {
                    Text(stringResource(R.string.chat_voice_permission_grant))
                }
            },
        )
    }
}
