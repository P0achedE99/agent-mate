package com.poachedegg.agentmate

import android.content.Intent
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.core.splashscreen.SplashScreen.Companion.installSplashScreen
import androidx.core.view.WindowCompat
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.lifecycleScope
import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.entrypoints.AppEntryBus
import com.poachedegg.agentmate.entrypoints.AppEntryTarget
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ACTION
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_FOCUS_INPUT
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_ID
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_NONCE
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_PREFILL_TEXT
import com.poachedegg.agentmate.entrypoints.ChatInputFocusBus
import com.poachedegg.agentmate.entrypoints.ShareInboundBus
import com.poachedegg.agentmate.entrypoints.appEntryPlanFor
import com.poachedegg.agentmate.entrypoints.buildSharedDraft
import com.poachedegg.agentmate.notifications.BackgroundSyncController
import com.poachedegg.agentmate.notifications.DeepLinkBus
import com.poachedegg.agentmate.notifications.ForegroundTracker
import com.poachedegg.agentmate.notifications.deepLinkExtrasOf
import com.poachedegg.agentmate.ui.main.MainConversationCache
import com.poachedegg.agentmate.ui.navigation.AppViewModel
import com.poachedegg.agentmate.ui.navigation.AgentMateAppRoot
import com.poachedegg.agentmate.ui.theme.AgentMateTheme
import com.poachedegg.agentmate.ui.voicenote.VoiceNoteRecordLeaveGuard
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.launch
import javax.inject.Inject

/**
 * 唯一 Activity：系统启动页保持到应用状态就绪，随后进入 Compose 内容；
 * 边到边布局，主题跟随偏好（动态取色开关）。
 * 前台期间持有同步通道连接：onResume 开、onPause 关（不引 lifecycle-process 依赖，
 * 用 Activity 生命周期做前台判定的近似，单 Activity 应用下等价）；
 * 前台判定同时驱动通知的横幅 / 系统通知分支。登录态有效时登记后台补拉周期任务。
 * 外部入口（系统通知 / 系统分享 / 快捷方式 / 磁贴）只把 extras 换算成暂存，
 * 导航统一由导航根在主对话就绪后消费。
 */
@AndroidEntryPoint
class MainActivity : ComponentActivity() {

    private val appViewModel: AppViewModel by viewModels()

    @Inject
    lateinit var syncChannelManager: SyncChannelManager

    @Inject
    lateinit var foregroundTracker: ForegroundTracker

    @Inject
    lateinit var backgroundSyncController: BackgroundSyncController

    @Inject
    lateinit var widgetTodoScheduler: com.poachedegg.agentmate.widgets.WidgetTodoScheduler

    @Inject
    lateinit var tokenStore: TokenStore

    @Inject
    lateinit var deepLinkBus: DeepLinkBus

    @Inject
    lateinit var shareInboundBus: ShareInboundBus

    @Inject
    lateinit var appEntryBus: AppEntryBus

    @Inject
    lateinit var chatInputFocusBus: ChatInputFocusBus

    @Inject
    lateinit var widgetActionBus: com.poachedegg.agentmate.entrypoints.WidgetActionBus

    @Inject
    lateinit var widgetTodoRefresher: com.poachedegg.agentmate.widgets.WidgetTodoRefresher

    @Inject
    lateinit var mainConversationCache: MainConversationCache

    @Inject
    lateinit var mainConversationEntryHolder: com.poachedegg.agentmate.ui.navigation.MainConversationEntryHolder

    @Inject
    lateinit var voiceRecordLeaveGuard: VoiceNoteRecordLeaveGuard

    override fun onCreate(savedInstanceState: Bundle?) {
        installSplashScreen().setKeepOnScreenCondition {
            // 重连态要露出启动页上的提示与重试按钮，不能被系统启动页挡住
            appViewModel.uiState.value.let { it.isLoading && !it.reconnecting }
        }
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        // 只在首次创建时处理入口 intent；进程死亡后恢复（savedInstanceState != null）
        // 不重放——分享暂存本就随进程丢失。处理完把 intent 换成剥离副本，
        // 防止 Activity 重建时系统重放原始 intent 把已消费的分享 / 快捷方式 / 深链再来一遍
        if (savedInstanceState == null) consumeEntryIntent(intent)

        setContent {
            // 运行中切换系统深浅色不重建 Activity（manifest 对 uiMode 声明了 configChanges），
            // enableEdgeToEdge 只在 onCreate 定一次图标明暗，必须在这里跟随主题重设
            val darkTheme = isSystemInDarkTheme()
            DisposableEffect(darkTheme) {
                val controller = WindowCompat.getInsetsController(window, window.decorView)
                controller.isAppearanceLightStatusBars = !darkTheme
                controller.isAppearanceLightNavigationBars = !darkTheme
                onDispose { }
            }
            val state by appViewModel.uiState.collectAsStateWithLifecycle()
            AgentMateTheme(
                colorMode = state.colorMode,
                customPrimary = state.customPrimary,
                customSecondary = state.customSecondary,
                uiSize = state.uiSize,
            ) {
                AgentMateAppRoot(
                    appState = state,
                    onRetryRestore = appViewModel::retryRestore,
                    notificationCenter = appViewModel.notificationCenter,
                    deepLinkBus = deepLinkBus,
                    entryBus = appEntryBus,
                    shareInboundBus = shareInboundBus,
                    chatInputFocusBus = chatInputFocusBus,
                    widgetActionBus = widgetActionBus,
                    mainConversationCache = mainConversationCache,
                    mainConversationEntryHolder = mainConversationEntryHolder,
                    voiceRecordLeaveGuard = voiceRecordLeaveGuard,
                    appendedBanners = appViewModel.appendedBanners,
                )
            }
        }
    }

    override fun onResume() {
        super.onResume()
        foregroundTracker.isForeground = true
        lifecycleScope.launch {
            syncChannelManager.start()
            // 登录态有效时登记后台补拉（幂等 KEEP）；未登录（如刚登出）则保持取消。
            // 桌面待办小组件的周期刷新同样在这里登记（Worker 自己会跳过未登录）
            if (tokenStore.read() != null) {
                backgroundSyncController.ensurePeriodic()
                widgetTodoScheduler.ensurePeriodic()
            }
        }
        // 回到前台即确保待办小组件刷新器被构造（M1：主对话路径没有别的注入点），
        // 先用本地缓存出图、再后台拉新数据——冷启动停在主对话按 Home 后，
        // 桌面小组件 1-2 秒内从占位变真实状态；没有小组件时内部直接返回。
        // 顺带重绘速记小组件，刷新 2×2 卡片上「最近一条速记」的相对时间文案
        widgetTodoRefresher.onAppResumed()
        com.poachedegg.agentmate.widgets.updateVoiceNoteWidgets(this)
    }

    override fun onPause() {
        foregroundTracker.isForeground = false
        syncChannelManager.stop()
        super.onPause()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        consumeEntryIntent(intent)
    }

    /**
     * 入口 intent 统一处理并销账：分享 / 快捷方式 / 磁贴 / 系统通知都只把 extras
     * 换算成待消费的暂存（换算在 entrypoints / notifications 纯函数里），导航由
     * 导航根等主对话就绪后统一消费。冷启动走 onCreate、热启动（应用已在后台）
     * 走 onNewIntent，两条路共用这里；处理完把 Activity 的 intent 换成剥离副本，
     * 重建时系统重放的最后 intent 不再携带入口信息。
     */
    private fun consumeEntryIntent(intent: Intent?) {
        handleEntryIntent(intent)
        handleDeepLink(intent)
        if (intent != null) {
            val stripped = Intent(intent)
            stripped.action = null
            stripped.replaceExtras(Bundle())
            setIntent(stripped)
        }
    }

    /**
     * 系统分享与快捷方式 / 磁贴入口。launchMode 为 singleTop：分享面板从别的
     * 任务以 NEW_TASK 发起时，只要本应用任务栈顶是现有实例（单 Activity 应用下
     * 恒成立），intent 就送到这里经 onNewIntent 进入，不会另起实例；
     * 已在 Android 15（API 35，MuMu 模拟器）实测通过，更低版本未逐一验证。
     */
    private fun handleEntryIntent(intent: Intent?) {
        intent ?: return
        when (intent.action) {
            // 系统分享（文本）：换算成草稿暂存；落点随行「回主对话」。
            // 例外：正在录速记时导航根会整体丢弃（含草稿），见 AgentMateNavGraph
            Intent.ACTION_SEND -> {
                val subject = intent.getCharSequenceExtra(Intent.EXTRA_SUBJECT)?.toString()
                val text = intent.getCharSequenceExtra(Intent.EXTRA_TEXT)?.toString()
                val draft = buildSharedDraft(subject, text)
                if (draft != null) {
                    shareInboundBus.post(draft)
                    appEntryBus.post(AppEntryTarget.MAIN_CHAT, forceNavigate = false)
                }
            }
            // 静态快捷方式 / 磁贴 / 桌面小组件：extras 换算成入口计划（纯函数）。
            // 带动作的入口必须携带并匹配每安装一份的防伪 nonce，不匹配只当普通
            // 启动（APP_ENTRY 是公开 action，任何前台应用都能构造同样 intent）；
            // 未登录时不发动作信号（动作悬挂到登录后才执行没有意义），只保留
            // 落点导航让用户看到登录页；
            // 带预填内容（小组件推荐问题）：与系统分享同口径——草稿暂存 + 不强制导航
            // 的主对话落点，进主对话后填进输入框不自动发送；
            // 带聚焦标记（小组件「提问」）：落点照常强制导航，聚焦请求入队等
            // 主对话页可见时取走（冷启动时页面还没组装，不能立即聚焦）；
            // 带动作的小组件落点（待办新建 / 已授权速记）：动作入一次性信号总线，
            // 由目标页自己消费（已在页面时导航原地不动也不会丢动作）；
            // 其余：普通落点导航。
            APP_ENTRY_ACTION -> {
                val plan = appEntryPlanFor(
                    id = intent.getStringExtra(APP_ENTRY_EXTRA_ID),
                    focusInput = intent.getBooleanExtra(APP_ENTRY_EXTRA_FOCUS_INPUT, false),
                    prefillText = intent.getStringExtra(APP_ENTRY_EXTRA_PREFILL_TEXT),
                    voiceNoteId = intent.getStringExtra(
                        com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_VOICE_NOTE_ID,
                    ),
                ) ?: return
                val carriesAction = plan.focusInput || plan.prefillDraft != null ||
                    plan.target == AppEntryTarget.TODO_CREATE ||
                    plan.target == AppEntryTarget.VOICE_NOTE_RECORD_AUTO ||
                    plan.target == AppEntryTarget.VOICE_NOTE_DETAIL
                if (carriesAction &&
                    !com.poachedegg.agentmate.widgets.WidgetEntryGuard.isValid(
                        this,
                        intent.getStringExtra(APP_ENTRY_EXTRA_NONCE),
                    )
                ) {
                    return
                }
                if (plan.prefillDraft != null) {
                    shareInboundBus.post(plan.prefillDraft)
                    appEntryBus.post(AppEntryTarget.MAIN_CHAT, forceNavigate = false)
                    return
                }
                // 未登录时不发动作信号（动作悬挂到登录后才执行没有意义）；
                // 令牌读取有磁盘 IO，挪到 IO 协程（总线与落点入队都线程安全）
                lifecycleScope.launch(kotlinx.coroutines.Dispatchers.IO) {
                    val loggedIn = runCatching { tokenStore.read() }.getOrNull() != null
                    if (!loggedIn) return@launch
                    when (plan.target) {
                        AppEntryTarget.TODO_CREATE -> widgetActionBus.requestCreateTodo()
                        AppEntryTarget.VOICE_NOTE_RECORD_AUTO -> widgetActionBus.requestAutoRecord()
                        else -> Unit
                    }
                    if (plan.focusInput) chatInputFocusBus.request()
                }
                appEntryBus.post(plan.target, forceNavigate = true, voiceNoteId = plan.voiceNoteId)
            }
        }
    }

    /**
     * 系统通知点开：extras 换算成待消费深链，导航根收集后跳到对应页面。
     * 不带通知键的 intent（点图标冷启动等）extras 为空，不产生导航——
     * launchMode=singleTop 后这类 intent 也会进 onNewIntent，必须挡住。
     */
    private fun handleDeepLink(intent: Intent?) {
        val extras = deepLinkExtrasOf(intent?.extras)
        if (extras.isNotEmpty()) deepLinkBus.post(extras)
    }
}
