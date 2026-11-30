package com.poachedegg.agentmate.ui.navigation

import androidx.activity.compose.BackHandler
import androidx.compose.animation.AnimatedVisibilityScope
import androidx.compose.animation.ExperimentalSharedTransitionApi
import androidx.compose.animation.SharedTransitionLayout
import androidx.compose.animation.SharedTransitionScope
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.DrawerValue
import androidx.compose.material3.ModalDrawerSheet
import androidx.compose.material3.ModalNavigationDrawer
import androidx.compose.material3.PermanentDrawerSheet
import androidx.compose.material3.PermanentNavigationDrawer
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.rememberDrawerState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.data.remote.dto.AppNotification
import androidx.navigation.NavHostController
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.rememberNavController
import com.poachedegg.agentmate.ui.agents.AgentDetailScreen
import com.poachedegg.agentmate.ui.agents.AgentEditorScreen
import com.poachedegg.agentmate.ui.agents.AgentListDetailPane
import com.poachedegg.agentmate.ui.agents.AgentsScreen
import com.poachedegg.agentmate.ui.chat.ChatScreen
import com.poachedegg.agentmate.ui.drawer.AppDrawer
import com.poachedegg.agentmate.ui.drawer.AppDrawerEvent
import com.poachedegg.agentmate.ui.drawer.AppDrawerViewModel
import com.poachedegg.agentmate.ui.drawer.DrawerEntryTarget
import com.poachedegg.agentmate.ui.drawer.SectionActionTarget
import com.poachedegg.agentmate.ui.drawer.drawerEntryTarget
import com.poachedegg.agentmate.ui.drawer.drawerMaxWidth
import com.poachedegg.agentmate.ui.drawer.sectionActionTarget
import com.poachedegg.agentmate.ui.layout.LocalPermanentDrawer
import com.poachedegg.agentmate.ui.layout.isListDetailEnabled
import com.poachedegg.agentmate.ui.layout.isPermanentDrawerEnabled
import com.poachedegg.agentmate.ui.layout.rememberWindowWidthBucket
import com.poachedegg.agentmate.ui.features.AllFeaturesScreen
import com.poachedegg.agentmate.ui.home.AllConversationsScreen
import com.poachedegg.agentmate.ui.login.LoginScreen
import com.poachedegg.agentmate.ui.main.MainChatBootstrap
import com.poachedegg.agentmate.ui.memory.MemoryScreen
import com.poachedegg.agentmate.ui.settings.ChangePasswordScreen
import com.poachedegg.agentmate.ui.settings.DevicesScreen
import com.poachedegg.agentmate.ui.settings.ProfileScreen
import com.poachedegg.agentmate.ui.settings.ProviderFormScreen
import com.poachedegg.agentmate.ui.settings.ProvidersScreen
import com.poachedegg.agentmate.ui.settings.SettingsScreen
import com.poachedegg.agentmate.ui.splash.SplashRoute
import com.poachedegg.agentmate.ui.tasks.AgentTaskListDetailPane
import com.poachedegg.agentmate.ui.tasks.AgentTasksScreen
import com.poachedegg.agentmate.ui.voicenote.VoiceNoteDetailScreen
import com.poachedegg.agentmate.ui.voicenote.VoiceNoteListScreen
import com.poachedegg.agentmate.ui.voicenote.VoiceNoteRecordScreen
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.navigation.NavBackStackEntry
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.entrypoints.AppEntryBus
import com.poachedegg.agentmate.entrypoints.AppEntryTarget
import com.poachedegg.agentmate.entrypoints.ShareInboundBus
import com.poachedegg.agentmate.notifications.DeepLinkBus
import com.poachedegg.agentmate.notifications.NotificationCenter
import com.poachedegg.agentmate.notifications.NotificationDestination
import com.poachedegg.agentmate.notifications.destinationFor
import com.poachedegg.agentmate.ui.main.MainConversationCache
import com.poachedegg.agentmate.ui.voicenote.VoiceNoteRecordLeaveGuard
import kotlinx.coroutines.launch
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 路由表（2026-11-28 导航重构）：splash → (login | main)；
 * main（取或建主对话，常驻返回栈底）→ chat/{sessionId}?topLevel=…
 * 抽屉五入口（智能体、自主任务、自动化、待办、查看全部）与会话管理
 * （全部会话）都是顶级目的地；其余（详情/编辑、设置子页、从设置进入的
 * 知识库/记忆）是普通嵌套页，左上角用返回箭头。
 */
object Routes {
    const val SPLASH = "splash"
    const val LOGIN = "login"

    /**
     * 主对话引导：调 GET /conversations/main 取或建后进入顶级对话页。
     * 本页常驻返回栈底（不弹栈），作为 popUpTo 的锚点；返回栈退到这里时
     * 用缓存的主对话 id 直接再进主对话。
     */
    const val MAIN = "main"

    /**
     * topLevel=true 表示顶级入口（启动引导或抽屉「置顶 / 最近」进入）：
     * 左上角是汉堡按钮，按返回键把应用退到后台；
     * 其余路径（通知深链、未来的智能体详情「开始对话」）为 false，用返回箭头。
     */
    const val CHAT = "chat/{sessionId}?topLevel={topLevel}"

    /** 通知中心（N7）：抽屉底部铃铛 / 全部功能 / 对话页顶栏铃铛进入 */
    const val NOTIFICATIONS = "notifications"
    const val AGENT_DETAIL = "agent/{agentId}"
    /** agentId 可选：不带参数即新建 */
    const val AGENT_EDITOR = "agentEditor?agentId={agentId}"
    const val PROFILE = "profile"
    /** 对话偏好（用户级回复语气等，存服务端）：设置主页进入 */
    const val CHAT_PREFERENCES = "chatPreferences"
    /** 图片与视频（本地自动保存偏好与清空）：设置主页进入 */
    const val MEDIA_SETTINGS = "mediaSettings"
    const val CHANGE_PASSWORD = "changePassword"
    /** 强制改密：待改密码账号登录后 / 会话中被 403/11109 拦住时的目的地 */
    const val FORCE_CHANGE_PASSWORD = "forceChangePassword"
    const val DEVICES = "devices"
    /** 账号与数据（数据自主权：导出 / 清空对话 / 注销，均需当前密码二次确认） */
    const val ACCOUNT_DATA = "accountData"
    const val PROVIDERS = "providers"

    /**
     * 记忆 / 知识库有两个入口：抽屉「全部功能」进入时 topLevel=true（汉堡按钮），
     * 设置页进入时 topLevel=false（返回箭头）。
     */
    const val MEMORY = "memory?topLevel={topLevel}"
    /** 知识库（N14）：列表、某库的文档列表、文档详情三个目的地 */
    const val KNOWLEDGE = "knowledge?topLevel={topLevel}"
    const val KNOWLEDGE_DOCUMENTS = "knowledgeDocs/{kbId}"
    const val KNOWLEDGE_DOCUMENT = "knowledgeDoc/{kbId}/{docId}"
    /** providerId 可选：不带参数即新建 */
    const val PROVIDER_FORM = "providerForm?providerId={providerId}"
    /** 口述速记：列表、录音、详情三个目的地。小组件的「已授权自动录音」
     * 不走路由参数：由 WidgetActionBus 的一次性信号承载，录音页自己消费 */
    const val VOICE_NOTES = "voiceNotes"
    const val VOICE_NOTE_RECORD = "voiceNoteRecord"
    const val VOICE_NOTE_DETAIL = "voiceNote/{noteId}"

    // ---- 抽屉入口与功能页（原底部页签改为顶级目的地） ----

    /** 智能体（抽屉五入口之一） */
    const val AGENTS = "agents"
    /** 自主任务（抽屉五入口之一）：列表 + 新建；详情单独一个目的地 */
    const val AGENT_TASKS = "agentTasks"
    /** 自主任务详情（步骤时间线、结果、干预） */
    const val AGENT_TASK_DETAIL = "agentTask/{taskId}"
    /** 待办：taskId 可选（提醒通知深链定位对应任务）。小组件的「新建」入口
     * 不走路由参数：由 WidgetActionBus 的一次性信号承载，待办页自己消费 */
    const val TODO = "todo?taskId={taskId}"
    const val FINANCE = "finance"
    /**
     * 自动化：automationId/automationName 可选（对话里 automation_run 卡的
     * 「查看运行记录」深链按 ID 打开运行记录抽屉；名称仅用于抽屉标题回显）。
     */
    const val AUTOMATION = "automation?automationId={automationId}&automationName={automationName}"
    /** 统计（用量与使用画像）：全部功能页进入，汉堡按钮顶级页 */
    const val STATS = "stats"
    /** 设置（抽屉底部齿轮） */
    const val SETTINGS = "settings"
    /** 全部功能（抽屉「查看全部」）：记账、通知中心、口述速记、知识库、记忆、统计 */
    const val ALL_FEATURES = "allFeatures"

    /**
     * 全部会话（原首页会话列表整体迁入）：select=true 进页面即开启多选整理
     * （抽屉「…」菜单入口），filter=archived 预选归档筛选（抽屉「已归档」）。
     */
    const val SESSIONS = "sessions?select={select}&filter={filter}"

    fun chat(sessionId: String, topLevel: Boolean = false) =
        "chat/$sessionId?topLevel=$topLevel"

    fun agentDetail(agentId: String) = "agent/$agentId"

    fun agentEditor(agentId: String?) =
        if (agentId == null) "agentEditor" else "agentEditor?agentId=$agentId"

    fun providerForm(providerId: String?) =
        if (providerId == null) "providerForm" else "providerForm?providerId=$providerId"

    fun voiceNoteDetail(noteId: String) = "voiceNote/$noteId"

    /** 自主任务详情的深链构造 */
    fun agentTaskDetail(taskId: String) = "agentTask/$taskId"

    fun knowledgeDocuments(kbId: String) = "knowledgeDocs/$kbId"

    fun knowledgeDocument(kbId: String, docId: String) = "knowledgeDoc/$kbId/$docId"

    /** 待办深链构造：taskId 定位待办任务（可省略） */
    fun todo(taskId: String?): String =
        if (taskId == null) "todo" else "todo?taskId=$taskId"

    /**
     * 自动化深链构造：automationId 打开对应运行记录抽屉（可省略），
     * automationName 只用于抽屉标题回显，进路由前要百分号编码
     * （手写编码保持本对象不依赖 android.*，JVM 单测可直接调用）。
     */
    fun automation(automationId: String? = null, automationName: String? = null): String {
        val params = mutableListOf<String>()
        if (automationId != null) params += "automationId=" + encodeRouteValue(automationId)
        if (automationName != null) params += "automationName=" + encodeRouteValue(automationName)
        return if (params.isEmpty()) "automation" else "automation?" + params.joinToString("&")
    }

    /** 查询参数值的百分号编码：非「字母数字与 -._~」一律按 UTF-8 转成 %XX */
    private fun encodeRouteValue(value: String): String {
        val safe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"
        val bytes = value.toByteArray(Charsets.UTF_8)
        val out = StringBuilder()
        for (b in bytes) {
            val c = b.toInt() and 0xFF
            if (c in safe.map { it.code }) {
                out.append(c.toChar())
            } else {
                out.append('%')
                out.append(c.toString(16).padStart(2, '0').uppercase())
            }
        }
        return out.toString()
    }

    /** 全部会话的深链构造：select 开多选整理、archived 预选归档筛选（均可省略） */
    fun sessions(select: Boolean = false, archived: Boolean = false): String {
        val params = mutableListOf<String>()
        if (select) params += "select=true"
        if (archived) params += "filter=archived"
        return if (params.isEmpty()) "sessions" else "sessions?" + params.joinToString("&")
    }

    /** 知识库 / 记忆的构造：带顶级与否（抽屉「全部功能」= true，设置页 = false） */
    fun knowledge(topLevel: Boolean) = "knowledge?topLevel=$topLevel"

    fun memory(topLevel: Boolean) = "memory?topLevel=$topLevel"
}

/** 共享元素转场需要的两个作用域，通过 CompositionLocal 传给各页面 */
@OptIn(ExperimentalSharedTransitionApi::class)
val LocalSharedTransitionScope = staticCompositionLocalOf<SharedTransitionScope?> { null }

val LocalNavAnimatedVisibilityScope = staticCompositionLocalOf<AnimatedVisibilityScope?> { null }

/**
 * 应用导航根。SharedTransitionLayout 包住 NavHost，
 * 支撑会话列表 → 对话页的共享元素转场（规划书 5.1 第 4 条）。
 * 汉堡抽屉挂在根上：所有顶级页面共用一个抽屉实例，点遮罩 / 返回键关闭；
 * 登出时关抽屉并清空抽屉数据。同时承载通知（N7）：
 * 系统通知点开的深链消费与前台实时横幅。
 */
@OptIn(ExperimentalSharedTransitionApi::class)
@Composable
fun AgentMateAppRoot(
    appState: AppUiState,
    /** 启动恢复遇网络故障时的手动重试入口（由 AppViewModel 驱动） */
    onRetryRestore: () -> Unit = {},
    /** 通知枢纽：未读角标与实时到达的通知流（前台横幅） */
    notificationCenter: NotificationCenter,
    /** 系统通知点开后的待消费深链 */
    deepLinkBus: DeepLinkBus,
    /** 快捷方式 / 磁贴 / 系统分享的待消费落点 */
    entryBus: AppEntryBus,
    /** 系统分享的草稿暂存：录音守卫生效丢弃入口时由导航根一并清掉 */
    shareInboundBus: ShareInboundBus,
    /** 小组件「提问」入口的输入框聚焦请求：录音守卫生效丢弃入口时一并取走 */
    chatInputFocusBus: com.poachedegg.agentmate.entrypoints.ChatInputFocusBus,
    /** 小组件带动作落点（待办新建 / 已授权速记）的一次性信号 */
    widgetActionBus: com.poachedegg.agentmate.entrypoints.WidgetActionBus,
    /** 主对话会话 id 缓存：落点导航据此判断「当前是否已在主对话」（按会话 id，不看路由前缀） */
    mainConversationCache: MainConversationCache,
    /** 主对话页在返回栈中的条目 id：弹回它可保留未发送草稿（P2-2a） */
    mainConversationEntryHolder: MainConversationEntryHolder,
    /** 速记录音 / 上传进行中的标记：入口导航不把录音中的页面弹走 */
    voiceRecordLeaveGuard: VoiceNoteRecordLeaveGuard,
    /** 主动消息横幅（T1）：别的页面收到 message.appended 时弹出，带「查看」进会话 */
    appendedBanners: kotlinx.coroutines.flow.Flow<AppNotification> =
        kotlinx.coroutines.flow.emptyFlow(),
    navController: NavHostController = rememberNavController(),
) {
    val drawerState = rememberDrawerState(DrawerValue.Closed)
    val scope = rememberCoroutineScope()
    val drawerViewModel: AppDrawerViewModel = androidx.hilt.navigation.compose.hiltViewModel()
    val drawerUiState by drawerViewModel.uiState.collectAsStateWithLifecycle()
    val drawerUnread by drawerViewModel.unreadCount.collectAsStateWithLifecycle()
    val drawerScrollToTop by drawerViewModel.scrollToTop.collectAsStateWithLifecycle()

    // 窗口宽度三档（官方 WindowWidthSizeClass）：紧凑与中等都维持手机做法
    // （汉堡抽屉 + 单栏导航，中等只保留对话页限宽这类无害处理——中等宽度若
    // 常驻 360dp 侧栏，640dp 屏的主内容只剩 280dp，MuMu 实测不可用）；
    // 仅展开宽度抽屉常驻为侧栏（PermanentNavigationDrawer）并启用双栏。
    // 档位随旋转 / 折叠 / 分屏由 configuration 原地更新，Activity 不重建
    // （manifest configChanges），页面与输入草稿、滚动位置都不丢
    val widthBucket = rememberWindowWidthBucket()
    val permanentDrawer = isPermanentDrawerEnabled(widthBucket)

    fun openDrawer() {
        scope.launch { drawerState.open() }
    }

    // 录音守卫生效期间（录音 / 上传中 / 上传失败保留，含「去清理」跳到账号与
    // 数据页的失败态），侧栏与横幅里走 popUpTo(MAIN) 的跨页跳转会把录音页连带
    // 弹掉（onCleared 释放录音器），绕过「仍要离开」确认——一律拦截并提示。
    // 拦截而非代弹确认：确认框与丢弃语义（取消上传、释放录音器）内聚在录音页
    // 内部，导航根跨层取它的 ViewModel 复刻一份丢弃路径是脆弱耦合；「此刻不能
    // 走」与下方入口导航丢弃入口（同 Toast 惯例）的既有口径一致。会话点击走
    // push（不弹栈），录音页被覆盖触发 ON_STOP 停止并上传保存，数据不丢，不在
    // 拦截范围。
    val navGuardContext = androidx.compose.ui.platform.LocalContext.current
    fun blockedByRecordingGuard(): Boolean {
        if (!voiceRecordLeaveGuard.guarded) return false
        android.widget.Toast.makeText(
            navGuardContext,
            navGuardContext.getString(R.string.navigation_blocked_recording),
            android.widget.Toast.LENGTH_SHORT,
        ).show()
        return true
    }

    /** 关抽屉后导航；popToMain=true 时清掉主对话引导之上的页面（顶级页切换口径）。
     * 常驻侧栏没有「关抽屉」，直接导航 */
    fun closeDrawerAndNavigate(route: String, popToMain: Boolean) {
        if (blockedByRecordingGuard()) return
        scope.launch {
            if (!permanentDrawer) drawerState.close()
            navController.navigate(route) {
                if (popToMain) {
                    popUpTo(Routes.MAIN) { inclusive = false }
                }
                launchSingleTop = true
            }
        }
    }

    /**
     * 进入一个会话（抽屉 / 任务页 / 通知 / 会话列表等统一入口）。
     *
     * 关键约束（实测缺陷，早于 2026-11-29 的任务功能就存在）：当前栈顶已经
     * 是会话页时不能 launchSingleTop——Navigation 会复用同一个返回栈条目
     * （连同它的 ViewModel），换了 sessionId 界面也不切换。规则：
     * - 已在目标会话页（栈顶即它）：不重复入栈（原抽屉对主对话的「弹回」口径）；
     * - 栈顶是别的会话页：压入新条目（新的页面与 ViewModel，返回键回到原会话）；
     * - 栈顶不是会话页：singleTop 推入（返回键回到原页面）。
     */
    fun navigateToConversation(sessionId: String, topLevel: Boolean) {
        val atChatTop = navController.currentDestination?.route == Routes.CHAT
        if (atChatTop &&
            navController.currentBackStackEntry?.arguments?.getString("sessionId") == sessionId
        ) {
            return
        }
        navController.navigate(Routes.chat(sessionId, topLevel = topLevel)) {
            launchSingleTop = !atChatTop
        }
    }

    // 登录态失效（启动恢复失败之外的场景，如同步通道 device.revoked）：清栈回登录页。
    // 登出同时关抽屉并清空抽屉数据
    androidx.compose.runtime.LaunchedEffect(appState.isLoading, appState.isLoggedIn) {
        if (!appState.isLoading && !appState.isLoggedIn) {
            drawerState.close()
            drawerViewModel.clear()
            if (navController.currentDestination?.route != Routes.LOGIN) {
                navController.navigate(Routes.LOGIN) {
                    popUpTo(0) { inclusive = true }
                }
            }
        }
    }

    // 会话中收到 403/11109（管理员重置密码等）：无条件清栈到强制改密页，改密成功前无法离开
    androidx.compose.runtime.LaunchedEffect(appState.mustChangePassword) {
        if (appState.mustChangePassword &&
            navController.currentDestination?.route != Routes.FORCE_CHANGE_PASSWORD
        ) {
            navController.navigate(Routes.FORCE_CHANGE_PASSWORD) {
                popUpTo(0) { inclusive = true }
            }
        }
    }

    // 抽屉每次展开：刷新资料、角标、置顶与最近会话
    androidx.compose.runtime.LaunchedEffect(drawerState) {
        snapshotFlow { drawerState.targetValue }
            .collect { target ->
                if (target == DrawerValue.Open) drawerViewModel.onOpen()
            }
    }

    // 抽屉「新对话」建会话成功：关抽屉并进入新会话（非顶级入口）。
    // 走统一入口：栈顶已是会话页（如在主对话里开抽屉新建）时不能 singleTop，
    // 否则复用同一返回栈条目，新会话打不开；常驻侧栏没有「关抽屉」
    androidx.compose.runtime.LaunchedEffect(Unit) {
        drawerViewModel.events.collect { event ->
            if (event is AppDrawerEvent.OpenConversation) {
                scope.launch {
                    if (!permanentDrawer) drawerState.close()
                    navigateToConversation(event.conversationId, topLevel = false)
                }
            }
        }
    }

    // 系统通知点开的深链：消费后按跳转规则进入对应页面。
    // 启动页未就绪（冷启动点通知进来）时先挂着，等 isLoading 翻转后再消费，
    // 避免目的地被随后 splash → main 的清栈导航冲掉。
    val pendingDeepLink by deepLinkBus.pending.collectAsStateWithLifecycle()
    androidx.compose.runtime.LaunchedEffect(pendingDeepLink, appState.isLoading) {
        val pending = pendingDeepLink ?: return@LaunchedEffect
        if (appState.isLoading) return@LaunchedEffect
        // 功能页目的地走 popUpTo(MAIN)：录音守卫生效时会弹掉录音页，拦截并丢弃
        // （与下方入口导航同一口径：提示后本次深链作废）
        if (blockedByRecordingGuard()) {
            deepLinkBus.consume()
            return@LaunchedEffect
        }
        navigateToDestination(navController, pending.destination)
        deepLinkBus.consume()
    }

    // 快捷方式 / 磁贴 / 系统分享的落点：等导航走过 splash / login 后消费。
    // 以当前路由为触发键：冷启动要等 splash → main → chat 落定，热启动要等
    // onNewIntent 入队，两者都靠路由变化重启本副作用。
    val pendingEntry by entryBus.pending.collectAsStateWithLifecycle()
    val currentBackStackEntry by navController.currentBackStackEntryFlow
        .collectAsStateWithLifecycle(initialValue = null)
    val currentEntryRoute = currentBackStackEntry?.destination?.route
    // 主对话按会话 id 判断（P1）：会话目的地的路由前缀都一样，只有 id
    // 等于主对话缓存的才是主对话；非会话页 / 未登录（缓存为空）都不是
    val currentSessionId = currentBackStackEntry?.arguments?.getString("sessionId")
    val entryContext = androidx.compose.ui.platform.LocalContext.current
    // 常驻侧栏的内容永远可见，「打开抽屉才刷新」不会触发：改为顶级页切换时
    // 静默刷新（与抽屉打开同口径但不回顶，见 AppDrawerViewModel.silentRefreshAll），
    // 首次进入常驻形态（含从紧凑折叠展开）时也由本副作用完成首装
    androidx.compose.runtime.LaunchedEffect(permanentDrawer, currentEntryRoute) {
        if (permanentDrawer) drawerViewModel.silentRefreshAll()
    }
    androidx.compose.runtime.LaunchedEffect(
        pendingEntry,
        currentEntryRoute,
        currentSessionId,
        appState.mustChangePassword,
    ) {
        val pending = pendingEntry ?: return@LaunchedEffect
        // 强制改密页是独占页面：改密成功前不做任何入口导航（按路由与状态双门控）
        if (appState.mustChangePassword || currentEntryRoute == Routes.FORCE_CHANGE_PASSWORD) {
            return@LaunchedEffect
        }
        // splash / login 阶段不动：登录完成后登录流程自己进 main，落点继续挂着
        if (currentEntryRoute == null ||
            currentEntryRoute == Routes.SPLASH ||
            currentEntryRoute == Routes.LOGIN
        ) {
            return@LaunchedEffect
        }
        // 正在录速记（录音 / 上传中 / 失败保留）：不把录音页弹走，本次入口整体
        // 丢弃——分享草稿与入口附带的动作信号一并清掉（否则稍后回到主对话会
        // 突然带入一条没见到提示的内容、键盘无故弹出）；保留落点会在用户主动
        // 离开后把他再拉回来，形成循环。只看守卫不看当前路由：录音页可能不在
        // 栈顶（「去清理」会把它压在账号与数据页下面），守卫仍为真，入口导航
        // 的 popUpTo(MAIN) 照样能把它弹掉
        if (voiceRecordLeaveGuard.guarded) {
            shareInboundBus.clear()
            chatInputFocusBus.take()
            widgetActionBus.clearAll()
            entryBus.consume()
            // 分享与小组件入口同一文案：正在录音时带入内容与自动开录都被忽略
            android.widget.Toast.makeText(
                entryContext,
                entryContext.getString(R.string.share_ignored_recording),
                android.widget.Toast.LENGTH_SHORT,
            ).show()
            return@LaunchedEffect
        }
        // 已在落点页时不导航：popUpTo(MAIN) 会把当前页销毁重建一次。
        // 「主对话」落点的目标涵盖主对话页本身——已在主对话（含引导页）时原地不动
        val atTargetPage = when (pending.target) {
            AppEntryTarget.MAIN_CHAT -> currentEntryRoute == Routes.MAIN ||
                isMainConversation(currentSessionId, mainConversationCache.conversationId)
            AppEntryTarget.VOICE_NOTE_DETAIL -> {
                val targetId = pending.voiceNoteId
                if (targetId.isNullOrBlank()) {
                    currentEntryRoute == Routes.VOICE_NOTES
                } else {
                    currentEntryRoute == Routes.VOICE_NOTE_DETAIL &&
                        currentBackStackEntry?.arguments?.getString("noteId") == targetId
                }
            }
            else -> currentEntryRoute == routePatternForAppEntry(pending.target)
        }
        val mainChatEntryId = mainConversationEntryHolder.entryId
        when (
            appEntryNavAction(
                target = pending.target,
                forceNavigate = pending.forceNavigate,
                atMainConversation = isMainConversation(
                    currentSessionId,
                    mainConversationCache.conversationId,
                ),
                atTargetPage = atTargetPage,
                mainChatEntryInBackStack = mainChatEntryId != null,
            )
        ) {
            AppEntryNavAction.None -> Unit
            // 弹回已有的主对话页条目：未发送草稿与页面状态都保留（P2-2a）。
            // 按 chat 路由弹回（栈顶的会话条目；所有 chat 条目共用一个目的地，
            // 公开 API 没有按条目实例弹回）；弹不到时退回顶级切换口径，
            // 草稿由 ChatDraftMemory 在重建的页面上恢复
            AppEntryNavAction.PopToExistingMainChat ->
                if (mainChatEntryId != null && navController.popBackStack(Routes.CHAT, inclusive = false)) {
                    Unit
                } else {
                    navigateForAppEntry(navController, pending.target, pending.voiceNoteId)
                }
            AppEntryNavAction.Navigate -> navigateForAppEntry(navController, pending.target, pending.voiceNoteId)
        }
        entryBus.consume()
    }

    // 前台实时横幅：同步通道到达通知时顶部弹一条，几秒后自动消失；
    // 主动消息（message.appended）在别的页面到达时复用同一条横幅样式
    var banner by remember { mutableStateOf<AppNotification?>(null) }
    androidx.compose.runtime.LaunchedEffect(Unit) {
        kotlinx.coroutines.flow.merge(
            notificationCenter.liveNotifications,
            appendedBanners,
        ).collect { banner = it }
    }
    androidx.compose.runtime.LaunchedEffect(banner) {
        if (banner != null) {
            kotlinx.coroutines.delay(BANNER_AUTO_DISMISS_MS)
            banner = null
        }
    }

    val drawerOpen = drawerState.isOpen
    val onOpenDrawer = { openDrawer() }

    // 抽屉内容在两档共用（AppDrawer 原样复用，不复制一份），宿主按档位各挂一次：
    // 紧凑与中等档是 ModalNavigationDrawer + ModalDrawerSheet（宽度口径见
    // drawerMaxWidth，中等宽度维持手机做法）；仅展开档是 PermanentNavigationDrawer +
    // PermanentDrawerSheet（m3 默认常驻侧栏容器宽 360dp，不随屏宽拉伸）。
    // 常驻时 LocalPermanentDrawer 置真，各页顶栏的汉堡按钮（DrawerMenuButton）
    // 自动隐藏——抽屉已在左侧，无需点汉堡
    val drawerContent: @Composable () -> Unit = {
        // 抽屉内容的系统栏内边距由 AppDrawer 自己负责，Sheet 的默认 insets 清零
        // 避免叠加两份状态栏/导航栏高度（紧凑 / 常驻两个 Sheet 同口径）
        AppDrawer(
            state = drawerUiState,
            unreadCount = drawerUnread,
            scrollToTop = drawerScrollToTop,
            onEntryClick = { entry ->
                when (val target = drawerEntryTarget(entry)) {
                    // 新对话在抽屉内走选智能体的流程，不关抽屉
                    DrawerEntryTarget.NewChat -> drawerViewModel.createNewChat()
                    is DrawerEntryTarget.Route -> closeDrawerAndNavigate(target.route, popToMain = true)
                }
            },
            onViewAllClick = { closeDrawerAndNavigate(Routes.ALL_FEATURES, popToMain = true) },
            onSearchClick = { closeDrawerAndNavigate(Routes.sessions(), popToMain = true) },
            onConversationClick = { id ->
                scope.launch {
                    if (!permanentDrawer) drawerState.close()
                    // 统一入口：目标会话在栈里就弹回（主对话保留未发送草稿），
                    // 不在就推入；栈顶是会话页时不能 singleTop（会复用条目不切换）
                    navigateToConversation(id, topLevel = true)
                }
            },
            onSectionAction = { key ->
                when (val target = sectionActionTarget(key)) {
                    SectionActionTarget.DrawerDialog -> drawerViewModel.openCreateFolder()
                    is SectionActionTarget.Route -> closeDrawerAndNavigate(target.route, popToMain = true)
                }
            },
            onProfileClick = { closeDrawerAndNavigate(Routes.PROFILE, popToMain = true) },
            onNotificationsClick = { closeDrawerAndNavigate(Routes.NOTIFICATIONS, popToMain = true) },
            onSettingsClick = { closeDrawerAndNavigate(Routes.SETTINGS, popToMain = true) },
            onLoadMore = drawerViewModel::loadMore,
            onRetry = drawerViewModel::onOpen,
            onCreateFolder = drawerViewModel::createFolder,
            onDismissCreateFolder = drawerViewModel::dismissCreateFolder,
            onDismissActionError = drawerViewModel::clearActionError,
            onAgentSelected = drawerViewModel::onAgentSelected,
            onDismissAgentPicker = drawerViewModel::dismissAgentPicker,
            onConfirmVariables = drawerViewModel::confirmVariablesForm,
            onCancelVariables = drawerViewModel::cancelVariablesForm,
        )
    }

    // 主内容两档共用：Box + SharedTransitionLayout + NavHost 原样（NavHost 的
    // navController 在根上创建，档位切换（折叠开合跨档）时返回栈与各页状态不丢）
    val appContent: @Composable () -> Unit = {
        Box(modifier = Modifier.fillMaxSize()) {
            SharedTransitionLayout {
                CompositionLocalProvider(LocalSharedTransitionScope provides this) {
                    NavHost(
                        navController = navController,
                        startDestination = Routes.SPLASH,
                    ) {
                        composable(Routes.SPLASH) {
                            WithAnimatedScope(this) {
                                SplashRoute(
                                    isLoggedIn = appState.isLoggedIn,
                                    reconnecting = appState.reconnecting,
                                    onRetry = onRetryRestore,
                                    onReady = { destination ->
                                        navController.navigate(destination) {
                                            popUpTo(Routes.SPLASH) { inclusive = true }
                                        }
                                    },
                                )
                            }
                        }

                        composable(Routes.LOGIN) {
                            WithAnimatedScope(this) {
                                LoginScreen(
                                    onLoggedIn = {
                                        navController.navigate(Routes.MAIN) {
                                            // 登录/登出切换后清空历史，返回键不会回到登录页
                                            popUpTo(Routes.LOGIN) { inclusive = true }
                                        }
                                    },
                                    onMustChangePassword = {
                                        // 待改密码账号：进入强制改密页并清空历史，改密成功前无法离开
                                        navController.navigate(Routes.FORCE_CHANGE_PASSWORD) {
                                            popUpTo(0) { inclusive = true }
                                        }
                                    },
                                )
                            }
                        }

                        composable(Routes.MAIN) {
                            WithAnimatedScope(this) {
                                MainChatBootstrap(
                                    onReady = { conversationId ->
                                        navController.navigate(Routes.chat(conversationId, topLevel = true)) {
                                            launchSingleTop = true
                                        }
                                    },
                                )
                            }
                        }

                        composable(
                            Routes.CHAT,
                            arguments = listOf(
                                androidx.navigation.navArgument("sessionId") {
                                    type = androidx.navigation.NavType.StringType
                                },
                                androidx.navigation.navArgument("topLevel") {
                                    type = androidx.navigation.NavType.StringType
                                    defaultValue = "false"
                                },
                            ),
                        ) { entry ->
                            val sessionId = entry.arguments?.getString("sessionId").orEmpty()
                            val topLevel = entry.arguments?.getString("topLevel") == "true"
                            // 主对话页条目登记（P2-2a）：入口导航弹回该条目时保留未发送草稿
                            TrackMainConversationEntry(
                                entry = entry,
                                sessionId = sessionId,
                                mainConversationCache = mainConversationCache,
                                holder = mainConversationEntryHolder,
                            )
                            WithAnimatedScope(this) {
                                ChatScreen(
                                    sessionId = sessionId,
                                    onBack = { navController.popBackStack() },
                                    onOpenNotifications = { navController.navigate(Routes.NOTIFICATIONS) },
                                    onOpenRoute = { route -> openRouteFromChat(navController, route) },
                                    onOpenAutomationRuns = { card ->
                                        openRouteFromChat(
                                            navController,
                                            Routes.automation(
                                                automationId = card.automationId,
                                                automationName = card.automationName,
                                            ),
                                        )
                                    },
                                    onOpenTask = { taskId ->
                                        navController.navigate(Routes.agentTaskDetail(taskId))
                                    },
                                    topLevel = topLevel,
                                    onOpenDrawer = onOpenDrawer,
                                    drawerOpen = drawerOpen,
                                )
                            }
                        }

                        composable(Routes.NOTIFICATIONS) {
                            WithAnimatedScope(this) {
                                com.poachedegg.agentmate.ui.notifications.NotificationsScreen(
                                    onBack = { navController.popBackStack() },
                                    onOpenDestination = { destination ->
                                        navigateToDestination(
                                            navController,
                                            destination,
                                        )
                                    },
                                    onGoCreateTodo = {
                                        navigateToDestination(
                                            navController,
                                            NotificationDestination.TodoTask(null),
                                        )
                                    },
                                    topLevel = true,
                                    onOpenDrawer = onOpenDrawer,
                                )
                            }
                        }

                        composable(Routes.AGENTS) {
                            WithAnimatedScope(this) {
                                if (isListDetailEnabled(widthBucket)) {
                                    // 展开宽度：列表 + 详情双栏，初始不选中（右栏引导占位）
                                    AgentListDetailPane(
                                        initialSelectedAgentId = null,
                                        onEditAgent = { agentId ->
                                            navController.navigate(Routes.agentEditor(agentId))
                                        },
                                        onCloned = { newAgentId ->
                                            navController.navigate(Routes.agentEditor(newAgentId)) {
                                                popUpTo(Routes.AGENT_DETAIL) { inclusive = true }
                                            }
                                        },
                                        onCreateAgent = { navController.navigate(Routes.agentEditor(null)) },
                                        onGoProviders = { navController.navigate(Routes.PROVIDERS) },
                                        onOpenDrawer = onOpenDrawer,
                                    )
                                } else {
                                    AgentsScreen(
                                        onOpenAgent = { agentId ->
                                            navController.navigate(Routes.agentDetail(agentId))
                                        },
                                        onCreateAgent = { navController.navigate(Routes.agentEditor(null)) },
                                        onGoProviders = { navController.navigate(Routes.PROVIDERS) },
                                        topLevel = true,
                                        onOpenDrawer = onOpenDrawer,
                                    )
                                }
                            }
                        }

                        composable(Routes.AGENT_TASKS) {
                            WithAnimatedScope(this) {
                                FeaturePageScaffold {
                                    if (isListDetailEnabled(widthBucket)) {
                                        // 展开宽度：列表 + 详情双栏，初始不选中（右栏引导占位）
                                        AgentTaskListDetailPane(
                                            snackbar = it,
                                            initialSelectedTaskId = null,
                                            onOpenConversation = { conversationId ->
                                                navigateToConversation(conversationId, topLevel = false)
                                            },
                                            onGoAgentEditor = { navController.navigate(Routes.agentEditor(null)) },
                                            onOpenDrawer = onOpenDrawer,
                                        )
                                    } else {
                                        AgentTasksScreen(
                                            snackbar = it,
                                            onOpenDrawer = onOpenDrawer,
                                            onOpenTask = { taskId ->
                                                navController.navigate(Routes.agentTaskDetail(taskId))
                                            },
                                            onGoAgentEditor = { navController.navigate(Routes.agentEditor(null)) },
                                            onOpenConversation = { conversationId ->
                                                navigateToConversation(conversationId, topLevel = false)
                                            },
                                        )
                                    }
                                }
                            }
                        }

                        composable(Routes.AGENT_TASK_DETAIL) { entry ->
                            val taskId = entry.arguments?.getString("taskId").orEmpty()
                            WithAnimatedScope(this) {
                                FeaturePageScaffold {
                                    if (isListDetailEnabled(widthBucket)) {
                                        // 展开宽度：深链 / 通知直进详情也落到同一双栏，
                                        // 左栏按路由参数选中对应任务
                                        AgentTaskListDetailPane(
                                            snackbar = it,
                                            initialSelectedTaskId = taskId,
                                            onOpenConversation = { conversationId ->
                                                navigateToConversation(conversationId, topLevel = false)
                                            },
                                            onGoAgentEditor = { navController.navigate(Routes.agentEditor(null)) },
                                            onOpenDrawer = onOpenDrawer,
                                        )
                                    } else {
                                        com.poachedegg.agentmate.ui.tasks.AgentTaskDetailScreen(
                                            snackbar = it,
                                            onBack = { navController.popBackStack() },
                                            onOpenConversation = { conversationId ->
                                                navigateToConversation(conversationId, topLevel = false)
                                            },
                                        )
                                    }
                                }
                            }
                        }

                        composable(
                            Routes.TODO,
                            arguments = listOf(
                                androidx.navigation.navArgument("taskId") {
                                    type = androidx.navigation.NavType.StringType
                                    nullable = true
                                    defaultValue = null
                                },
                            ),
                        ) { entry ->
                            val highlightTaskId = entry.arguments?.getString("taskId")
                            WithAnimatedScope(this) {
                                FeaturePageScaffold {
                                    com.poachedegg.agentmate.ui.todo.TodoScreen(
                                        snackbar = it,
                                        highlightTaskId = highlightTaskId,
                                        topLevel = true,
                                        onOpenDrawer = onOpenDrawer,
                                    )
                                }
                            }
                        }

                        composable(Routes.FINANCE) {
                            WithAnimatedScope(this) {
                                FeaturePageScaffold {
                                    com.poachedegg.agentmate.ui.finance.FinanceScreen(
                                        snackbar = it,
                                        topLevel = true,
                                        onOpenDrawer = onOpenDrawer,
                                    )
                                }
                            }
                        }

                        composable(
                            Routes.AUTOMATION,
                            arguments = listOf(
                                androidx.navigation.navArgument("automationId") {
                                    type = androidx.navigation.NavType.StringType
                                    nullable = true
                                    defaultValue = null
                                },
                                androidx.navigation.navArgument("automationName") {
                                    type = androidx.navigation.NavType.StringType
                                    nullable = true
                                    defaultValue = null
                                },
                            ),
                        ) { entry ->
                            val runsAutomationId = entry.arguments?.getString("automationId")
                            val runsAutomationName = entry.arguments?.getString("automationName")
                            WithAnimatedScope(this) {
                                FeaturePageScaffold {
                                    com.poachedegg.agentmate.ui.automation.AutomationScreen(
                                        snackbar = it,
                                        topLevel = true,
                                        onOpenDrawer = onOpenDrawer,
                                        initialRunsAutomationId = runsAutomationId,
                                        initialRunsAutomationName = runsAutomationName,
                                        onOpenConversation = { conversationId ->
                                            navigateToConversation(conversationId, topLevel = false)
                                        },
                                    )
                                }
                            }
                        }

                        composable(Routes.SETTINGS) {
                            WithAnimatedScope(this) {
                                SettingsScreen(
                                    onGoProfile = { navController.navigate(Routes.PROFILE) },
                                    onGoChatPreferences = { navController.navigate(Routes.CHAT_PREFERENCES) },
                                    onGoMediaSettings = { navController.navigate(Routes.MEDIA_SETTINGS) },
                                    onGoProviders = { navController.navigate(Routes.PROVIDERS) },
                                    onGoAccountData = { navController.navigate(Routes.ACCOUNT_DATA) },
                                    // 设置进入的知识库/记忆用返回箭头（topLevel=false）
                                    onGoMemory = { navController.navigate(Routes.memory(topLevel = false)) },
                                    onGoKnowledge = { navController.navigate(Routes.knowledge(topLevel = false)) },
                                    topLevel = true,
                                    onOpenDrawer = onOpenDrawer,
                                )
                            }
                        }

                        // 对话偏好（用户级回复语气，存服务端）：设置主页进入的普通嵌套页
                        composable(Routes.CHAT_PREFERENCES) {
                            WithAnimatedScope(this) {
                                com.poachedegg.agentmate.ui.settings.ChatPreferencesScreen(
                                    onBack = { navController.popBackStack() },
                                )
                            }
                        }

                        // 图片与视频（本地自动保存偏好与清空）：设置主页进入的普通嵌套页
                        composable(Routes.MEDIA_SETTINGS) {
                            WithAnimatedScope(this) {
                                com.poachedegg.agentmate.ui.settings.MediaSettingsScreen(
                                    onBack = { navController.popBackStack() },
                                )
                            }
                        }

                        // 账号与数据（数据自主权）。清空成功后回主对话：
                        // 清栈到 MAIN，引导页重新取或建（主对话已删，自动重建）
                        composable(Routes.ACCOUNT_DATA) {
                            WithAnimatedScope(this) {
                                com.poachedegg.agentmate.ui.settings.AccountDataScreen(
                                    onBack = { navController.popBackStack() },
                                    onClearedToMain = {
                                        navController.navigate(Routes.MAIN) {
                                            popUpTo(0) { inclusive = true }
                                        }
                                    },
                                )
                            }
                        }

                        composable(Routes.ALL_FEATURES) {
                            WithAnimatedScope(this) {
                                AllFeaturesScreen(
                                    onNavigate = { route -> navController.navigate(route) },
                                    onOpenDrawer = onOpenDrawer,
                                )
                            }
                        }

                        // 统计（用量与使用画像）：全部功能页进入，与其他顶级功能页同口径
                        composable(Routes.STATS) {
                            WithAnimatedScope(this) {
                                com.poachedegg.agentmate.ui.stats.StatsScreen(
                                    topLevel = true,
                                    onOpenDrawer = onOpenDrawer,
                                    onOpenAgent = { agentId ->
                                        navController.navigate(Routes.agentDetail(agentId))
                                    },
                                )
                            }
                        }

                        composable(
                            Routes.SESSIONS,
                            arguments = listOf(
                                androidx.navigation.navArgument("select") {
                                    type = androidx.navigation.NavType.StringType
                                    defaultValue = "false"
                                },
                                androidx.navigation.navArgument("filter") {
                                    type = androidx.navigation.NavType.StringType
                                    defaultValue = ""
                                },
                            ),
                        ) { entry ->
                            val initialSelectionMode = entry.arguments?.getString("select") == "true"
                            val initialArchived = entry.arguments?.getString("filter") == "archived"
                            WithAnimatedScope(this) {
                                FeaturePageScaffold {
                                    AllConversationsScreen(
                                        snackbar = it,
                                        onOpenSession = { sessionId ->
                                            navigateToConversation(sessionId, topLevel = false)
                                        },
                                        onNavigate = { route -> navController.navigate(route) },
                                        initialSelectionMode = initialSelectionMode,
                                        initialArchived = initialArchived,
                                        topLevel = true,
                                        onOpenDrawer = onOpenDrawer,
                                    )
                                }
                            }
                        }

                        composable(Routes.AGENT_DETAIL) { entry ->
                            val agentId = entry.arguments?.getString("agentId").orEmpty()
                            WithAnimatedScope(this) {
                                if (isListDetailEnabled(widthBucket)) {
                                    // 展开宽度：深链 / 统计页直进详情也落到同一双栏，
                                    // 左栏按路由参数选中对应智能体
                                    AgentListDetailPane(
                                        initialSelectedAgentId = agentId,
                                        onEditAgent = { id -> navController.navigate(Routes.agentEditor(id)) },
                                        onCloned = { newAgentId ->
                                            // 克隆成功直接进新智能体的编辑页，方便补模型配置
                                            navController.navigate(Routes.agentEditor(newAgentId)) {
                                                popUpTo(Routes.AGENT_DETAIL) { inclusive = true }
                                            }
                                        },
                                        onCreateAgent = { navController.navigate(Routes.agentEditor(null)) },
                                        onGoProviders = { navController.navigate(Routes.PROVIDERS) },
                                        onOpenDrawer = onOpenDrawer,
                                    )
                                } else {
                                    AgentDetailScreen(
                                        onBack = { navController.popBackStack() },
                                        onEdit = { id -> navController.navigate(Routes.agentEditor(id)) },
                                        onCloned = { newAgentId ->
                                            // 克隆成功直接进新智能体的编辑页，方便补模型配置
                                            navController.navigate(Routes.agentEditor(newAgentId)) {
                                                popUpTo(Routes.AGENT_DETAIL) { inclusive = true }
                                            }
                                        },
                                        onDeleted = { navController.popBackStack() },
                                    )
                                }
                            }
                        }

                        composable(Routes.AGENT_EDITOR) {
                            WithAnimatedScope(this) {
                                AgentEditorScreen(
                                    onBack = { navController.popBackStack() },
                                    onGoProviders = {
                                        navController.navigate(Routes.PROVIDERS)
                                    },
                                )
                            }
                        }

                        composable(Routes.PROFILE) {
                            WithAnimatedScope(this) {
                                ProfileScreen(
                                    onBack = { navController.popBackStack() },
                                    onGoChangePassword = { navController.navigate(Routes.CHANGE_PASSWORD) },
                                    onGoDevices = { navController.navigate(Routes.DEVICES) },
                                    onLoggedOut = {
                                        navController.navigate(Routes.LOGIN) {
                                            popUpTo(0) { inclusive = true }
                                        }
                                    },
                                    // 头像上传超存储总额（413/11310）：引导去存储卡片清理
                                    onGoCleanStorage = { navController.navigate(Routes.ACCOUNT_DATA) },
                                )
                            }
                        }

                        composable(Routes.CHANGE_PASSWORD) {
                            WithAnimatedScope(this) {
                                ChangePasswordScreen(
                                    onBack = { navController.popBackStack() },
                                    onChanged = { navController.popBackStack() },
                                )
                            }
                        }

                        composable(Routes.FORCE_CHANGE_PASSWORD) {
                            WithAnimatedScope(this) {
                                ChangePasswordScreen(
                                    mandatory = true,
                                    onBack = {},
                                    onChanged = {
                                        // 改密成功（信号已由 ViewModel 复位）：清栈进主对话引导
                                        navController.navigate(Routes.MAIN) {
                                            popUpTo(0) { inclusive = true }
                                        }
                                    },
                                )
                            }
                        }

                        composable(Routes.DEVICES) {
                            WithAnimatedScope(this) {
                                DevicesScreen(
                                    onBack = { navController.popBackStack() },
                                )
                            }
                        }

                        composable(Routes.PROVIDERS) {
                            WithAnimatedScope(this) {
                                ProvidersScreen(
                                    onBack = { navController.popBackStack() },
                                    onGoCreate = { navController.navigate(Routes.providerForm(null)) },
                                    onGoEdit = { providerId ->
                                        navController.navigate(Routes.providerForm(providerId))
                                    },
                                )
                            }
                        }

                        composable(Routes.PROVIDER_FORM) {
                            WithAnimatedScope(this) {
                                ProviderFormScreen(
                                    onBack = { navController.popBackStack() },
                                )
                            }
                        }

                        // 从设置进入的知识库/记忆保持返回箭头（topLevel=false）；
                        // 从抽屉「全部功能」进入时 topLevel=true，左上角是汉堡按钮
                        composable(
                            Routes.MEMORY,
                            arguments = listOf(
                                androidx.navigation.navArgument("topLevel") {
                                    type = androidx.navigation.NavType.StringType
                                    defaultValue = "false"
                                },
                            ),
                        ) { entry ->
                            val topLevel = entry.arguments?.getString("topLevel") == "true"
                            WithAnimatedScope(this) {
                                MemoryScreen(
                                    onBack = { navController.popBackStack() },
                                    onOpenConversation = { conversationId ->
                                        navigateToConversation(conversationId, topLevel = false)
                                    },
                                    topLevel = topLevel,
                                    onOpenDrawer = onOpenDrawer,
                                )
                            }
                        }

                        composable(
                            Routes.KNOWLEDGE,
                            arguments = listOf(
                                androidx.navigation.navArgument("topLevel") {
                                    type = androidx.navigation.NavType.StringType
                                    defaultValue = "false"
                                },
                            ),
                        ) { entry ->
                            val topLevel = entry.arguments?.getString("topLevel") == "true"
                            WithAnimatedScope(this) {
                                com.poachedegg.agentmate.ui.knowledge.KnowledgeScreen(
                                    onBack = { navController.popBackStack() },
                                    onOpenKb = { kbId ->
                                        navController.navigate(Routes.knowledgeDocuments(kbId))
                                    },
                                    topLevel = topLevel,
                                    onOpenDrawer = onOpenDrawer,
                                )
                            }
                        }

                        composable(Routes.KNOWLEDGE_DOCUMENTS) { entry ->
                            val kbId = entry.arguments?.getString("kbId").orEmpty()
                            WithAnimatedScope(this) {
                                com.poachedegg.agentmate.ui.knowledge.KnowledgeDocumentsScreen(
                                    onBack = { navController.popBackStack() },
                                    onOpenDocument = { _, docId ->
                                        navController.navigate(Routes.knowledgeDocument(kbId, docId))
                                    },
                                    // 上传超存储总额（413/11310）：引导去存储卡片清理
                                    onGoCleanStorage = { navController.navigate(Routes.ACCOUNT_DATA) },
                                )
                            }
                        }

                        composable(Routes.KNOWLEDGE_DOCUMENT) { entry ->
                            WithAnimatedScope(this) {
                                com.poachedegg.agentmate.ui.knowledge.KnowledgeDocumentDetailScreen(
                                    onBack = { navController.popBackStack() },
                                )
                            }
                        }

                        composable(Routes.VOICE_NOTES) {
                            WithAnimatedScope(this) {
                                VoiceNoteListScreen(
                                    onBack = { navController.popBackStack() },
                                    onGoRecord = { navController.navigate(Routes.VOICE_NOTE_RECORD) },
                                    onOpenNote = { noteId ->
                                        navController.navigate(Routes.voiceNoteDetail(noteId))
                                    },
                                    topLevel = true,
                                    onOpenDrawer = onOpenDrawer,
                                )
                            }
                        }

                        composable(Routes.VOICE_NOTE_RECORD) {
                            WithAnimatedScope(this) {
                                VoiceNoteRecordScreen(
                                    onBack = { navController.popBackStack() },
                                    onCreated = { noteId ->
                                        // 创建成功直接进详情，录音页不留栈（返回键回到列表）
                                        navController.navigate(Routes.voiceNoteDetail(noteId)) {
                                            popUpTo(Routes.VOICE_NOTE_RECORD) { inclusive = true }
                                        }
                                    },
                                    // 上传超存储总额（413/11310）的「去清理」：直接压入账号
                                    // 与数据页，不弹录音页——失败态保留，清理后返回仍可重试
                                    onGoCleanStorage = { navController.navigate(Routes.ACCOUNT_DATA) },
                                )
                            }
                        }

                        composable(Routes.VOICE_NOTE_DETAIL) { entry ->
                            val noteId = entry.arguments?.getString("noteId").orEmpty()
                            WithAnimatedScope(this) {
                                VoiceNoteDetailScreen(
                                    noteId = noteId,
                                    onBack = { navController.popBackStack() },
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    // 抽屉宿主按档位二选一（中等宽度与手机同口径，走 ModalNavigationDrawer 分支）；
    // 两档共用上面同一份 drawerContent 与 appContent
    // 速记录音页的「离开需确认」标记：可观察流，录音开始 / 结束时抽屉手势随即启停
    val recordLeaveGuarded by voiceRecordLeaveGuard.guardedFlow.collectAsStateWithLifecycle()
    CompositionLocalProvider(LocalPermanentDrawer provides permanentDrawer) {
        if (permanentDrawer) {
            PermanentNavigationDrawer(
                drawerContent = {
                    PermanentDrawerSheet(windowInsets = WindowInsets(0, 0, 0, 0)) {
                        drawerContent()
                    }
                },
            ) {
                appContent()
            }
        } else {
            ModalNavigationDrawer(
                drawerState = drawerState,
                // 录音中（含上传 / 上传失败，与「离开需确认」同口径）禁用抽屉手势：
                // 边缘滑动拉开抽屉能切到别的顶级页、绕过「仍要离开」确认弹栈丢录音
                gesturesEnabled = !recordLeaveGuarded,
                drawerContent = {
                    // 宽度给标准值 min(屏宽 − 56dp, max(360dp, 屏宽 × 83%), 480dp)：
                    // 手机右侧留 56dp 露出主内容，宽屏随屏宽变宽但不超过 480dp；
                    // Sheet 默认只夹在 [240dp, 360dp] 之间按内容收缩，不定宽会跟着内容变窄
                    ModalDrawerSheet(
                        modifier = Modifier.width(drawerMaxWidth(LocalConfiguration.current.screenWidthDp.dp)),
                        windowInsets = WindowInsets(0, 0, 0, 0),
                    ) {
                        drawerContent()
                    }
                },
            ) {
                appContent()
            }
        }
    }

    // 抽屉开着时按返回键先关抽屉（ModalNavigationDrawer 自带处理，
    // 这里兜底保证与顶级对话页的「退后台」拦截互不抢占——后者在抽屉展开时已被禁用）
    BackHandler(enabled = drawerOpen) {
        scope.launch { drawerState.close() }
    }

    // 前台横幅（N7）：覆盖在内容之上，带「查看」动作，几秒后自动消失
    banner?.let { notification ->
        com.poachedegg.agentmate.ui.notifications.InAppNotificationBanner(
            notification = notification,
            onView = {
                // 功能页目的地走 popUpTo(MAIN)：录音守卫生效时会弹掉录音页，
                // 拦截并提示；横幅保留（本就几秒后自动消失），过后可再点
                if (!blockedByRecordingGuard()) {
                    navigateToDestination(
                        navController,
                        destinationFor(notification),
                    )
                    banner = null
                }
            },
            onDismiss = { banner = null },
        )
    }
}

/**
 * 顶级功能页的通用壳：自持一个 SnackbarHost，把提示显示在本页底部。
 * 待办 / 记账 / 自动化 / 全部会话共用（这些页面原本挂在带 snackbar 的应用壳下）。
 */
@Composable
private fun FeaturePageScaffold(content: @Composable (SnackbarHostState) -> Unit) {
    val snackbar = remember { SnackbarHostState() }
    Scaffold(snackbarHost = { SnackbarHost(snackbar) }) { padding ->
        Box(modifier = Modifier
            .fillMaxSize()
            .padding(padding)) {
            content(snackbar)
        }
    }
}

/**
 * 通知目的地 → 导航动作（横幅「查看」、通知中心点击、系统通知深链共用）：
 * 功能页目的地清到主对话引导再落入对应顶级页（顶级页切换口径，栈上不留中间页），
 * 会话目的地推入对话页（保留当前页面，按返回键回到原来的地方）——
 * 目的地是主对话且返回栈里已有它的条目时，弹回那条条目（保留未发送草稿、不重复入栈）。
 */
private fun navigateToDestination(
    navController: NavHostController,
    destination: NotificationDestination,
) {
    if (destination is NotificationDestination.Conversation) {
        val sessionId = destination.conversationId
        // 已在该会话页：不重复入栈；栈顶是别的会话页时不能 singleTop
        // （会复用同一返回栈条目，换了会话不切换）
        val atChatTop = navController.currentDestination?.route == Routes.CHAT
        if (!(atChatTop &&
                    navController.currentBackStackEntry?.arguments?.getString("sessionId") == sessionId)
        ) {
            navController.navigate(Routes.chat(sessionId, topLevel = false)) {
                launchSingleTop = !atChatTop
            }
        }
        return
    }
    navController.navigate(routeForDestination(destination)) {
        // 顶级功能页：清掉主对话引导之上的页面，落点本身不重复入栈
        popUpTo(Routes.MAIN) { inclusive = false }
        launchSingleTop = true
    }
}

/**
 * 主对话页在返回栈中的条目 id（进程内单例）：入口导航 / 通知目的地在栈里
 * 找得到主对话页时按 chat 路由弹回（保留页面与未发送草稿），否则清到
 * 主对话引导重建（草稿由 ChatDraftMemory 恢复）。条目由聊天目的地自己在
 * 组合期间登记、离开返回栈时注销（见 TrackMainConversationEntry）。
 */
@Singleton
class MainConversationEntryHolder @Inject constructor() {
    @Volatile
    var entryId: String? = null
}

/**
 * 主对话页条目登记（P2-2a）：本目的地是主对话会话时记录它的条目 id；
 * 被别的页面盖住时仍保留（条目还在栈里），条目销毁（离开返回栈）才注销。
 */
@Composable
private fun TrackMainConversationEntry(
    entry: NavBackStackEntry,
    sessionId: String,
    mainConversationCache: MainConversationCache,
    holder: MainConversationEntryHolder,
) {
    if (sessionId != mainConversationCache.conversationId) return
    androidx.compose.runtime.DisposableEffect(entry) {
        holder.entryId = entry.id
        onDispose {
            if (holder.entryId == entry.id) holder.entryId = null
        }
    }
}

/**
 * 快捷方式 / 磁贴 / 分享落点 → 导航动作：与顶级功能页同口径
 * （清掉主对话引导之上的页面，栈底保留 MAIN），返回键自然回到主对话，
 * 不出现「返回即退出」的死路。「主对话」落点是 MAIN 本身，主对话引导页
 * 重新可见时会用缓存直接再进主对话。
 */
private fun navigateForAppEntry(
    navController: NavHostController,
    target: AppEntryTarget,
    voiceNoteId: String? = null,
) {
    navController.navigate(routeForAppEntry(target, voiceNoteId)) {
        popUpTo(Routes.MAIN) { inclusive = false }
        launchSingleTop = true
    }
}

/**
 * 对话页「+」面板的跳转（速记 / 记账 / 待办）：直接推入导航栈到对应页面，
 * 按返回键回到对话页（2026-11-28 起不再有 home?tab 深链）。
 */
private fun openRouteFromChat(navController: NavHostController, route: String) {
    navController.navigate(route) { launchSingleTop = true }
}

/** 横幅自动消失的时长（毫秒） */
private const val BANNER_AUTO_DISMISS_MS = 5_000L

/** 把 composable 的 AnimatedVisibilityScope 提供给页面，供 sharedElement 使用 */
@Composable
private fun WithAnimatedScope(
    scope: AnimatedVisibilityScope,
    content: @Composable () -> Unit,
) {
    CompositionLocalProvider(LocalNavAnimatedVisibilityScope provides scope, content = content)
}
