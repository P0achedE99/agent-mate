package com.poachedegg.agentmate.ui.drawer

import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.ui.navigation.Routes

/**
 * 抽屉的纯逻辑口径（无 Android 依赖，JVM 单测固化）：
 * 入口清单与落点、会话分区组装（主对话只在置顶区出现一次、置顶/最近去重）、
 * 置顶区小标题的显示条件、标准抽屉宽度、两个「…」菜单的动作清单。组合层只负责呈现。
 */

/** 抽屉上半部的功能入口（顺序固定：新对话、智能体、自主任务、自动化、待办） */
enum class DrawerEntry {
    NEW_CHAT,
    AGENTS,
    AGENT_TASKS,
    AUTOMATION,
    TODO,
}

/** 抽屉入口清单（固定顺序，参照豆包布局：一列带图标的入口） */
val drawerEntries: List<DrawerEntry> = listOf(
    DrawerEntry.NEW_CHAT,
    DrawerEntry.AGENTS,
    DrawerEntry.AGENT_TASKS,
    DrawerEntry.AUTOMATION,
    DrawerEntry.TODO,
)

/** 入口的落点：NEW_CHAT 走选智能体建会话的抽屉内流程，其余是导航路由 */
sealed interface DrawerEntryTarget {
    data object NewChat : DrawerEntryTarget
    data class Route(val route: String) : DrawerEntryTarget
}

/** 入口 → 落点（纯函数，单测固化路由映射；带参路由用构造函数给具体值，不导航模式串） */
fun drawerEntryTarget(entry: DrawerEntry): DrawerEntryTarget = when (entry) {
    DrawerEntry.NEW_CHAT -> DrawerEntryTarget.NewChat
    DrawerEntry.AGENTS -> DrawerEntryTarget.Route(Routes.AGENTS)
    DrawerEntry.AGENT_TASKS -> DrawerEntryTarget.Route(Routes.AGENT_TASKS)
    DrawerEntry.AUTOMATION -> DrawerEntryTarget.Route(Routes.automation())
    DrawerEntry.TODO -> DrawerEntryTarget.Route(Routes.todo(null))
}

/** 置顶区「…」菜单的动作：只有多选整理 */
enum class PinnedSectionAction { MULTI_SELECT }

val pinnedSectionActions: List<PinnedSectionAction> = listOf(PinnedSectionAction.MULTI_SELECT)

/** 最近区「…」菜单的动作（顺序固定：新建文件夹、多选整理、已归档、全部会话） */
enum class RecentSectionAction { NEW_FOLDER, MULTI_SELECT, ARCHIVED, ALL_SESSIONS }

val recentSectionActions: List<RecentSectionAction> = listOf(
    RecentSectionAction.NEW_FOLDER,
    RecentSectionAction.MULTI_SELECT,
    RecentSectionAction.ARCHIVED,
    RecentSectionAction.ALL_SESSIONS,
)

/** 菜单动作 → 落点；NEW_FOLDER 是抽屉内对话框，不走导航 */
sealed interface SectionActionTarget {
    data object DrawerDialog : SectionActionTarget
    data class Route(val route: String) : SectionActionTarget
}

/** 动作 → 落点（纯函数，单测固化）：多选整理进全部会话页并直接开启多选 */
fun sectionActionTarget(action: SectionActionKey): SectionActionTarget = when (action) {
    SectionActionKey.PIN_MULTI_SELECT, SectionActionKey.RECENT_MULTI_SELECT ->
        SectionActionTarget.Route(Routes.sessions(select = true))
    SectionActionKey.RECENT_NEW_FOLDER -> SectionActionTarget.DrawerDialog
    SectionActionKey.RECENT_ARCHIVED -> SectionActionTarget.Route(Routes.sessions(archived = true))
    SectionActionKey.RECENT_ALL -> SectionActionTarget.Route(Routes.sessions())
}

/** 两个「…」菜单动作的统一键：来源区 + 动作，组合层据此回调 */
enum class SectionActionKey {
    PIN_MULTI_SELECT,
    RECENT_NEW_FOLDER,
    RECENT_MULTI_SELECT,
    RECENT_ARCHIVED,
    RECENT_ALL,
}

/** 抽屉会话区的三个分区 */
data class DrawerConversationSections(
    /** 主对话（置顶区第一行，高亮圆角底色；取或建失败或列表未含它时为 null） */
    val main: Conversation?,
    /** 用户置顶的会话（主对话之外） */
    val pinned: List<Conversation>,
    /** 最近会话（非置顶、非主对话，保持服务端排序） */
    val recent: List<Conversation>,
)

/** 按 id 去重，保留首次出现的顺序（分页漂移可能带回同一会话） */
fun dedupConversationsById(conversations: List<Conversation>): List<Conversation> {
    val seen = HashSet<String>()
    return conversations.filter { seen.add(it.id) }
}

/**
 * 组装抽屉会话分区：
 * - [main] 来自取或建接口（启动时已拿到）；为 null 时回退到加载结果里的 isMain 会话；
 * - [pinnedQuery] 是置顶筛选的一页结果，[loadedPages] 是最近会话的累积分页；
 * - 主对话只出现在置顶区第一行（高亮），置顶/最近两个分区都不会再出现它；
 * - 两个分区互斥（置顶的会话不进最近），整体按 id 去重防 LazyColumn 重复 key。
 */
fun assembleDrawerSections(
    main: Conversation?,
    pinnedQuery: List<Conversation>,
    loadedPages: List<Conversation>,
): DrawerConversationSections {
    val all = dedupConversationsById(pinnedQuery + loadedPages)
    val resolvedMain = main ?: all.firstOrNull { it.isMain }
    val pinned = all.filter { it.pinned && !it.isMain }
    val recent = all.filter { !it.pinned && !it.isMain }
    return DrawerConversationSections(main = resolvedMain, pinned = pinned, recent = recent)
}

/**
 * 置顶区是否渲染小标题与「…」菜单：主对话永远排置顶区第一行（见 [assembleDrawerSections]），
 * 算置顶区内容——只要主对话存在或有人工置顶会话，置顶区就不空，
 * 与「最近」段的小标题保持对称。
 */
fun hasPinnedSection(main: Conversation?, pinned: List<Conversation>): Boolean =
    main != null || pinned.isNotEmpty()

/** 手机竖屏的基准抽屉宽（Material 规范的容器宽 360dp，也是宽屏比例宽的下限） */
private val DrawerBaseWidth = 360.dp

/** 宽屏（平板/模拟器）上抽屉随屏宽变宽的上限 */
private val DrawerWideMaxWidth = 480.dp

/** 抽屉宽度随屏宽伸缩的比例（真机 360dp 屏上抽屉约占 83% 屏宽） */
private const val DrawerScreenWidthFraction = 0.83f

/** 抽屉打开时右侧给主内容留出的可见宽度 */
private val DrawerEdgeGap = 56.dp

/**
 * 标准抽屉宽度 = min(屏宽 − 56dp, max(360dp, 屏宽 × 83%), 480dp)：
 * 手机竖屏取「屏宽 − 56dp」（360dp 屏得 304dp），中段屏宽落在比例宽的下限 360dp，
 * 宽屏（平板/模拟器）随屏宽变宽（83% 段），超过 480dp 后不再变宽。
 * 挂载处按屏宽换算后给 ModalDrawerSheet 定宽。
 */
fun drawerMaxWidth(screenWidth: Dp): Dp =
    minOf(
        screenWidth - DrawerEdgeGap,
        maxOf(DrawerBaseWidth, screenWidth * DrawerScreenWidthFraction),
        DrawerWideMaxWidth,
    )

/**
 * 会话区 LazyColumn 的数据条目键序（AppDrawer 组合层按此顺序声明条目，JVM 单测固化；
 * 不含 isLoadingMore 的瞬时指示条）：置顶小标题永远排在主对话卡片之前。
 * 带稳定 key 的 LazyColumn 在条目集变化时会把首个可见项钉在原位——顺序错了，
 * 列表从「没有置顶区」的状态补齐数据时，前插的小标题会留在视口上方看不见。
 */
fun drawerConversationItemKeys(
    main: Conversation?,
    pinned: List<Conversation>,
    recent: List<Conversation>,
): List<String> {
    val keys = mutableListOf<String>()
    if (hasPinnedSection(main, pinned)) {
        keys += "section-pinned"
        if (main != null) keys += "drawer-main"
        keys += pinned.map { "conv-${it.id}" }
    }
    keys += "section-recent"
    if (recent.isEmpty()) keys += "recent-empty"
    keys += recent.map { "conv-${it.id}" }
    return keys
}
