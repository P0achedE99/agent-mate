package com.poachedegg.agentmate.ui.navigation

import com.poachedegg.agentmate.entrypoints.AppEntryTarget
import com.poachedegg.agentmate.notifications.NotificationDestination

/**
 * 通知目的地 → 导航路由（纯函数，供 JVM 单测固化跳转规则）：
 * 待办 / 记账 / 自动化是顶级功能页（2026-11-28 起不再有底部页签与 home?tab 深链，
 * 直接导航到对应页面），系统/未知类通知落全部会话页，会话直达对话页。
 */
fun routeForDestination(destination: NotificationDestination): String = when (destination) {
    is NotificationDestination.TodoTask -> Routes.todo(destination.taskId)
    // 自动化页带可选查询参数（模式串不能直接导航，用构造函数给无参形式）
    NotificationDestination.Automation -> Routes.automation()
    NotificationDestination.Finance -> Routes.FINANCE
    is NotificationDestination.Conversation -> Routes.chat(destination.conversationId)
    // 系统类通知落全部会话页（sessions 的带参模式串用构造函数给具体值）
    NotificationDestination.Chat -> Routes.sessions()
}

/**
 * 快捷方式 / 磁贴 / 桌面小组件落点 → 导航路由（纯函数，供 JVM 单测固化）。
 * 全部走顶级页切换口径（导航时 popUpTo 主对话引导，见 AgentMateNavGraph），
 * 返回键自然回到主对话；「主对话」落点就是主对话引导本身。
 * 带动作的小组件落点（已授权速记 / 待办新建）导航到与普通落点相同的页面，
 * 动作本身由 WidgetActionBus 的一次性信号承载、由页面自己消费——所以
 * 「已在落点页」时导航原地不动也不会丢动作。
 */
fun routeForAppEntry(target: AppEntryTarget, voiceNoteId: String? = null): String = when (target) {
    AppEntryTarget.MAIN_CHAT -> Routes.MAIN
    AppEntryTarget.VOICE_NOTE_RECORD, AppEntryTarget.VOICE_NOTE_RECORD_AUTO -> Routes.VOICE_NOTE_RECORD
    AppEntryTarget.TODO, AppEntryTarget.TODO_CREATE -> Routes.todo(null)
    AppEntryTarget.VOICE_NOTE_DETAIL ->
        voiceNoteId?.takeIf { it.isNotBlank() }?.let { Routes.voiceNoteDetail(it) } ?: Routes.VOICE_NOTES
}

/**
 * 落点 → 目的地的路由模式串（与 Routes 常量一致）。判断「已在落点页」时
 * 要拿它与 currentDestination.route 比（后者返回模式串而非解析后的路由），
 * 待办带 taskId 参数，导航用 routeForAppEntry，比对用这里。
 */
fun routePatternForAppEntry(target: AppEntryTarget): String = when (target) {
    AppEntryTarget.MAIN_CHAT -> Routes.MAIN
    AppEntryTarget.VOICE_NOTE_RECORD, AppEntryTarget.VOICE_NOTE_RECORD_AUTO -> Routes.VOICE_NOTE_RECORD
    AppEntryTarget.TODO, AppEntryTarget.TODO_CREATE -> Routes.TODO
    AppEntryTarget.VOICE_NOTE_DETAIL -> Routes.VOICE_NOTE_DETAIL
}

/**
 * 当前条目是否是主对话页（纯函数，供 JVM 单测固化）：拿当前会话 id 与
 * 主对话缓存比对，不用路由前缀猜——返回栈里任何会话目的地的路由前缀都
 * 相同，只有 id 等于主对话 id 的那一个才是主对话。未登录（缓存为空）或
 * 当前停在非会话页（sessionId 为空）时都不是。
 */
fun isMainConversation(currentSessionId: String?, mainConversationId: String?): Boolean =
    currentSessionId != null && mainConversationId != null && currentSessionId == mainConversationId

/** 入口落点的导航动作（导航根按此执行，纯决策供 JVM 单测固化） */
sealed interface AppEntryNavAction {
    /** 原地不动（已在落点页，或分享时已在主对话） */
    data object None : AppEntryNavAction

    /**
     * 弹回返回栈里已存在的主对话页条目（popBackStack）：保留该页上未发送的
     * 草稿，也不重复入栈一条相同会话
     */
    data object PopToExistingMainChat : AppEntryNavAction

    /** 顶级页切换口径导航到落点路由（清到主对话引导，栈底保留） */
    data object Navigate : AppEntryNavAction
}

/**
 * 入口落点 → 导航动作（纯函数，供 JVM 单测固化）。门控（splash / login /
 * 强制改密 / 录音守卫）在导航根调用前完成，这里只管「该动还是不动、怎么动」：
 * - 已在落点页：不动（popUpTo 会把当前页销毁重建一次）；
 * - 主对话落点：优先弹回返回栈里已有的主对话页条目（保住未发送草稿），
 *   没有该条目才清到主对话引导重建；
 * - 分享随行落点（forceNavigate=false）：只在不在主对话时动，规则同上。
 */
fun appEntryNavAction(
    target: AppEntryTarget,
    forceNavigate: Boolean,
    atMainConversation: Boolean,
    atTargetPage: Boolean,
    mainChatEntryInBackStack: Boolean,
): AppEntryNavAction = when {
    atTargetPage -> AppEntryNavAction.None
    // 分享随行落点：已在主对话时只带入内容，原地不动（优先于主对话弹回规则）
    !forceNavigate && atMainConversation -> AppEntryNavAction.None
    target == AppEntryTarget.MAIN_CHAT && mainChatEntryInBackStack -> AppEntryNavAction.PopToExistingMainChat
    forceNavigate -> AppEntryNavAction.Navigate
    !atMainConversation && mainChatEntryInBackStack -> AppEntryNavAction.PopToExistingMainChat
    !atMainConversation -> AppEntryNavAction.Navigate
    else -> AppEntryNavAction.None
}
