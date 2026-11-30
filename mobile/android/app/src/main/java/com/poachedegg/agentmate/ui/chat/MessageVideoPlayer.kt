package com.poachedegg.agentmate.ui.chat

import android.content.Context
import android.view.View
import android.view.ViewGroup
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.border
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Videocam
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.composed
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.input.pointer.PointerEventPass
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.compose.ui.platform.LocalContext
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.ui.AspectRatioFrameLayout
import androidx.media3.ui.PlayerView
import androidx.media3.ui.TimeBar
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlinx.coroutines.withTimeoutOrNull

/**
 * 消息视频附件（生视频产物挂回助手消息）：Media3 播放器不自动播放、
 * 只预加载元数据；地址未就绪时显示「视频处理中」占位。
 * 播放器的创建 / 释放收口在 [MessageVideoPlayer] 接口后面（单测用假件
 * 验证进入组合绑定、离开组合释放成对发生），组合侧只调 [VideoPlayerSession]。
 */

/** 一个可嵌入组合的视频播放器的最小接口（Media3 实现；测试用假件替换） */
interface MessageVideoPlayer {
    /** 可放进 AndroidView 的视图（Media3 实现是 PlayerView） */
    val view: View

    /** 当前绑定的媒体项是否成功就绪（bind 后加载成功为真；失败、换源、未绑定为假） */
    val hasLoadedMedia: Boolean

    /** 绑定播放地址并预加载元数据；不自动播放 */
    fun bind(url: String)

    /** 释放底层资源（离开组合时由 DisposableEffect 调用） */
    fun release()
}

/** 播放器工厂：组合侧不直接 new Media3 类型，测试注入假工厂 */
fun interface MessageVideoPlayerFactory {
    fun createPlayer(): MessageVideoPlayer
}

/** 组合内一个播放器会话：构造即建播放器，bind / release 由组合侧配对调用 */
class VideoPlayerSession(private val factory: MessageVideoPlayerFactory) {

    private val player: MessageVideoPlayer = factory.createPlayer()

    /** 可放进 AndroidView 的视图 */
    val view: View get() = player.view

    /** 当前绑定的媒体项是否成功就绪（来源绑定决策用，见 [videoBindTarget]） */
    val hasLoadedMedia: Boolean get() = player.hasLoadedMedia

    fun bind(url: String) {
        player.bind(url)
    }

    fun release() {
        player.release()
    }
}

/**
 * 视频播放源的绑定决策（纯函数，JVM 单测固化）：上次绑定的源已成功加载
 * （含正在播放）时保持不切——本地副本落盘不重建播放器、进度不清零；从未
 * 绑定过、或上次加载失败（离线时喂过的地址失效、预签名过期等）时，只要有了
 * 可用来源（联网后的地址、本地副本）就绑定它，页面不离开也能恢复——不能因为
 * 「同一个文件」就沿用那个从未出画面或已报错的绑定；没有可用来源返回 null
 * （组合层显示占位）。
 */
internal fun videoBindTarget(lastBound: String?, hasLoadedMedia: Boolean, source: String?): String? =
    when {
        source == null -> null
        lastBound != null && hasLoadedMedia -> lastBound
        else -> source
    }

/** Media3 实现：PlayerView + ExoPlayer，playWhenReady=false，prepare 后停在首帧元数据 */
@androidx.annotation.OptIn(androidx.media3.common.util.UnstableApi::class)
class Media3VideoPlayer(context: Context) : MessageVideoPlayer {

    private val exoPlayer: ExoPlayer =
        ExoPlayer.Builder(context).build().apply { playWhenReady = false }

    /** bind 后媒体项是否成功就绪；加载失败或换源时置假（见 [videoBindTarget] 的决策依据） */
    private var loadedMedia = false

    private val stateListener = object : Player.Listener {
        override fun onPlaybackStateChanged(playbackState: Int) {
            if (playbackState == Player.STATE_READY) loadedMedia = true
        }

        override fun onPlayerError(error: PlaybackException) {
            loadedMedia = false
        }
    }

    private val playerView: PlayerView = PlayerView(context).apply {
        player = exoPlayer
        useController = true
        // 容器固定 16:9，画面按比例完整放入（不裁切）
        resizeMode = AspectRatioFrameLayout.RESIZE_MODE_FIT
    }

    init {
        exoPlayer.addListener(stateListener)
    }

    override val view: View get() = playerView

    override val hasLoadedMedia: Boolean get() = loadedMedia

    override fun bind(url: String) {
        loadedMedia = false
        exoPlayer.setMediaItem(MediaItem.fromUri(url))
        exoPlayer.prepare()
    }

    override fun release() {
        playerView.player = null
        exoPlayer.removeListener(stateListener)
        exoPlayer.release()
    }
}

/** 生产环境默认工厂：每次进入组合建一个新的 Media3 播放器 */
fun media3VideoPlayerFactory(context: Context): MessageVideoPlayerFactory =
    MessageVideoPlayerFactory { Media3VideoPlayer(context) }

/**
 * 消息里的视频附件卡：16:9 容器、圆角与边框参照图片附件；本地已保存优先用
 * 本地文件，服务端已过期且本地没有时显示「视频已过期」占位；其余走预签名
 * 地址。离线且没有本地副本时不把不可用的网络地址喂给播放器（空播放器只有
 * 黑屏和 00:00，用户不知道发生了什么），改按状态显示带说明的占位。进入组合
 * 绑定播放地址、离开组合释放播放器；来源变化走 [videoBindTarget] 的重绑
 * 决策——正在播放的不被本地落盘切走，加载失败 / 从未加载的有新来源就重绑。
 * [onLongPress] 非空时支持长按弹「保存到相册」菜单。
 */
@Composable
fun VideoAttachmentCard(
    attachment: MessageAttachment,
    attachmentUrls: Map<String, String>,
    requestAttachmentUrl: (String) -> Unit,
    modifier: Modifier = Modifier,
    localState: com.poachedegg.agentmate.data.media.LocalMediaState? = null,
    offline: Boolean = false,
    onTouchMedia: (String) -> Unit = {},
    onLongPress: (() -> Unit)? = null,
    factory: MessageVideoPlayerFactory = media3VideoPlayerFactory(LocalContext.current),
) {
    // 本地路径组合一次解析（存在性由仓库的启动对账保证，不在重组期做磁盘 stat）
    val localFile = remember(localState?.path) { localState?.path?.let { java.io.File(it) } }
    val serverGone = attachment.expired || localState?.expired == true
    // 本地文件渲染即算访问：容量淘汰保住最近在用的（仓库侧节流）
    LaunchedEffect(localFile) {
        if (localFile != null) onTouchMedia(attachment.fileId)
    }
    // 需要网络地址的场景才请求：本地没有、未离线、服务端还在
    LaunchedEffect(attachment.fileId, offline, localFile != null, serverGone) {
        if (localFile == null && !offline && !serverGone) requestAttachmentUrl(attachment.fileId)
    }
    val url = attachmentUrls[attachment.fileId]
    // 本轮可用的播放源（本地文件优先，不再走服务器流量）；null 时按状态显示占位。
    // 正在下载本地副本时若在线地址已就绪，照常播在线地址（后台默默存本地）。
    // 离线时不采用网络地址：早前取到的地址此刻不可达，喂给播放器只会得到黑屏
    val source: String? = when {
        localFile != null -> android.net.Uri.fromFile(localFile).toString()
        serverGone -> null
        offline -> null
        url != null -> url
        else -> null
    }
    if (source == null) {
        // 占位：下载中「保存中」、服务端已过期「视频已过期」、保存失败给失败说明、
        // 离线「联网后可播放」、地址取不到「视频加载失败」、其余「视频处理中」
        val hintRes = when {
            localState?.downloading == true -> R.string.chat_media_saving
            serverGone -> R.string.chat_media_video_expired
            localState?.failed == true -> R.string.chat_media_video_failed
            offline -> R.string.chat_media_video_offline
            url == null -> R.string.chat_media_video_unavailable
            else -> R.string.chat_video_processing
        }
        Column(
            horizontalAlignment = Alignment.CenterHorizontally,
            modifier = modifier
                .fillMaxWidth()
                .aspectRatio(16f / 9f)
                .clip(RoundedCornerShape(Radii.control))
                .border(
                    width = 1.dp,
                    color = MaterialTheme.colorScheme.outlineVariant,
                    shape = RoundedCornerShape(Radii.control),
                ),
        ) {
            Spacer(Modifier.height(Spacing.sm))
            Icon(
                Icons.Outlined.Videocam,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.size(20.dp),
            )
            Text(
                text = stringResource(hintRes),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.sm))
        }
        return
    }
    // 播放器会话只建一次（不再按源 key 重建）：换源走 [videoBindTarget] 的重绑
    // 决策，同一个播放器实例换绑地址——「有可用媒体项才保持、否则来源一变就重绑」
    // 不依赖组合结构，页面不离开也能从加载失败里恢复
    val session = remember { VideoPlayerSession(factory) }
    DisposableEffect(session) {
        onDispose { session.release() }
    }
    // 上一次实际绑定给播放器的源（决策的「保持」一侧）
    var lastBound by remember { mutableStateOf<String?>(null) }
    val target = videoBindTarget(lastBound, session.hasLoadedMedia, source)
    LaunchedEffect(target) {
        target?.let { sourceToBind ->
            session.bind(sourceToBind)
            lastBound = sourceToBind
        }
    }
    AndroidView(
        factory = { session.view },
        modifier = modifier
            .playerLongPressDetector(
                onLongPress = onLongPress,
                // 控制条可见时按住控件（进度条 / 按钮）是拖进度 / 开关播放，不判长按
                hitControls = { playerControllerHitTest(session.view, it) },
            )
            .fillMaxWidth()
            .aspectRatio(16f / 9f)
            .clip(RoundedCornerShape(Radii.control))
            .border(
                width = 1.dp,
                color = MaterialTheme.colorScheme.outlineVariant,
                shape = RoundedCornerShape(Radii.control),
            ),
    )
}

/**
 * 互操作视图（PlayerView 自己消费触摸）上的长按侦测：必须在 Initial pass
 * 拦截——父级的 combinedClickable 排在 View 之后的 Main pass，收不到事件。
 * 长按成立的判定不用「事件是否被消费」（PlayerView 处理控制条时会消费 MOVE，
 * 1px 抖动就误判取消；起手拖动但还没人消费时又漏判成按住不动），改为按
 * 「落点离按下点的直线距离」判位移（与系统长按同一口径，累计路径对缓慢漂移
 * 更严）：按住超过系统长按阈值且位移没超过 touchSlop 才成立。成立后持续消费
 * 后续事件直到全部抬起——消费只对「还没分发的事件」生效，已经送进 PlayerView
 * 的 ACTION_DOWN / MOVE 追不回来；拦住后续 MOVE / UP 后 View 收不到完整的抬起，
 * 不会把这次触摸当单击去拉控制条。单击（未超阈值就抬起）不消费，PlayerView
 * 照常拉起控制条。控制条可见且落点在其控件上（进度条 / 按钮）时不判长按——
 * 那是拖进度 / 开关播放的手势。[onLongPress] 为 null 时不挂任何侦测。
 */
private fun Modifier.playerLongPressDetector(
    onLongPress: (() -> Unit)?,
    hitControls: ((Offset) -> Boolean)? = null,
): Modifier =
    if (onLongPress == null) {
        this
    } else {
        val callback = onLongPress
        composed {
            // pointerInput(Unit) 固定一份侦测，回调与命中测试经 rememberUpdatedState 取最新
            val latestCallback by rememberUpdatedState(callback)
            val latestHitControls by rememberUpdatedState(hitControls)
            pointerInput(Unit) {
                awaitEachGesture {
                    val down = awaitFirstDown(requireUnconsumed = false, pass = PointerEventPass.Initial)
                    // 控制条可见且落点在控件上：手势让给控件（不消费不回调），等全部抬起
                    if (latestHitControls?.invoke(down.position) == true) {
                        while (true) {
                            val event = awaitPointerEvent(PointerEventPass.Initial)
                            if (event.changes.none { it.pressed }) break
                        }
                        return@awaitEachGesture
                    }
                    // 抬起 / 位移超 touchSlop 都置位 settled；只有超时退出循环
                    // （withTimeoutOrNull 在挂起点取消等待）settled 仍为 false → 长按成立
                    var settled = false
                    withTimeoutOrNull(viewConfiguration.longPressTimeoutMillis) {
                        while (true) {
                            val event = awaitPointerEvent(PointerEventPass.Initial)
                            for (change in event.changes) {
                                // 抬起：单次点击，交给 PlayerView（控制条显隐）
                                if (!change.pressed) {
                                    settled = true
                                    return@withTimeoutOrNull
                                }
                                // 位移按离按下点的直线距离判，超 touchSlop 是拖动，放弃长按
                                if ((change.position - down.position).getDistance() > viewConfiguration.touchSlop) {
                                    settled = true
                                    return@withTimeoutOrNull
                                }
                            }
                        }
                    }
                    if (!settled) {
                        // 长按成立：消费后续事件直到全部抬起（见函数注释）
                        while (true) {
                            val event = awaitPointerEvent(PointerEventPass.Initial)
                            event.changes.forEach { it.consume() }
                            if (event.changes.none { it.pressed }) break
                        }
                        latestCallback()
                    }
                }
            }
        }
    }

/**
 * 落点是否压在播放控制条的可交互控件上（播放/暂停按钮、进度条等）：控件可见时
 * 按住这些控件是拖进度 / 开关播放，不应弹「保存到相册」菜单。从 [playerView] 的
 * 子树往下找包含落点的最深一层子 View，命中的是可点击 / 可长按控件或进度条
 * 才算控件；命中画面本体或空白区不算——控制条可见时长按画面区域仍能弹菜单
 */
@androidx.annotation.OptIn(androidx.media3.common.util.UnstableApi::class)
fun playerControllerHitTest(playerView: View, position: Offset): Boolean {
    if (playerView !is PlayerView) return false
    if (!playerView.isControllerFullyVisible) return false
    return hitInteractiveChild(playerView, position.x, position.y)
}

/** 递归找包含 (x, y) 的最深一层可交互子 View（坐标逐层换算成子 View 局部坐标） */
@androidx.annotation.OptIn(androidx.media3.common.util.UnstableApi::class)
private fun hitInteractiveChild(group: ViewGroup, x: Float, y: Float): Boolean {
    for (i in group.childCount - 1 downTo 0) {
        val child = group.getChildAt(i)
        if (child.visibility != View.VISIBLE) continue
        val localX = x - child.left
        val localY = y - child.top
        if (localX < 0f || localY < 0f || localX >= child.width || localY >= child.height) continue
        if (child.isClickable || child.isLongClickable || child is TimeBar) return true
        if (child is ViewGroup && hitInteractiveChild(child, localX, localY)) return true
    }
    return false
}
