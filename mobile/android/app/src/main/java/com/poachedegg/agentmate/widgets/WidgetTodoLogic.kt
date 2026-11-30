package com.poachedegg.agentmate.widgets

import com.poachedegg.agentmate.data.network.RefreshOutcome
import com.poachedegg.agentmate.data.network.refreshOutcomeOf
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import com.poachedegg.agentmate.ui.components.parseApiDateTime
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.time.LocalDate
import java.time.ZoneId

/**
 * 待办小组件的纯逻辑（无 Android 依赖，供 JVM 单测固化）：
 * 条目筛选（今天到期与已过期未完成）、排序与截断、快照线格式的编解码、
 * 勾选完成的乐观状态机（先本地置灰、成功以新数据为准、失败回滚）、
 * 以及刷新失败时的下一步决策（401/15201 先续期重试，小组件路径绝不触发登出）。
 */

/** 小组件可见的待办条目；done 是乐观完成的本地标记（服务端结果以重拉为准） */
@Serializable
data class WidgetTodoEntry(
    val id: String,
    val title: String,
    /** 行上展示的生效时间短格式（提醒时间 ?: 截止时间），null = 两者皆无 */
    val timeText: String? = null,
    val done: Boolean = false,
)

/** 待办小组件的本地快照：小组件渲染与 RemoteViewsService 都只读它 */
@Serializable
data class WidgetTodoSnapshot(
    val entries: List<WidgetTodoEntry> = emptyList(),
)

/** 待办小组件正文的三种形态（纯决策，RemoteViews 按 it 切可见性） */
enum class WidgetTodoBody {
    /** 未登录（或令牌失效）：整块显示「请先登录」 */
    LOGGED_OUT,

    /** 今天没有待办：空态文案 + 「新建」入口 */
    EMPTY,

    /** 有条目：列表（条数由小组件高度决定并截断，不再整列滚动） */
    ITEMS,
}

/** 小组件快照最多缓存的条目数：拉一页足够铺满小组件可视高度 */
const val WIDGET_TODO_MAX_ENTRIES = 50

/** 网关拉取的分页大小与页数上限（6 页 = 300 条过期积压也取全） */
const val WIDGET_TODO_PAGE_SIZE = 50
const val WIDGET_TODO_MAX_PAGES = 6

/**
 * 待办小组件的条目筛选（纯函数）：「未完成且提醒时间或截止时间任一（本地
 * 时区）不晚于今天」——只有提醒时间、没有截止日期的待办（自然语言建待办
 * 的常见形态）同样入选（M2）。按生效时间（提醒时间 ?: 截止时间）升序
 * （同时间按创建先后），最多取 [maxCount] 条。
 */
fun selectWidgetTodos(
    tasks: List<Task>,
    zone: ZoneId,
    today: LocalDate,
    maxCount: Int,
): List<Task> = tasks.asSequence()
    .filter { it.status == TaskStatus.PENDING }
    .mapNotNull { task ->
        val remind = task.remindAt?.let { parseApiDateTime(it, zone) }
        val due = task.dueAt?.let { parseApiDateTime(it, zone) }
        val hit = listOfNotNull(remind, due).any { !it.toLocalDate().isAfter(today) }
        if (!hit) return@mapNotNull null
        // 行上展示与排序都用生效时间：优先提醒时间，没有提醒时间用截止时间
        Triple(task, remind ?: due, remind)
    }
    .sortedWith(compareBy({ it.second }, { it.first.createdAt }))
    .map { it.first }
    .take(maxCount)
    .toList()

/** 行上展示的时间（纯函数）：生效时间的短格式「M/d HH:mm」，解析不出返回 null */
fun formatWidgetTaskTime(iso: String?, zone: ZoneId): String? {
    if (iso == null) return null
    val local = parseApiDateTime(iso, zone) ?: return null
    return local.format(java.time.format.DateTimeFormatter.ofPattern("M/d HH:mm"))
}

/** 筛选结果 → 本地快照（小组件渲染只依赖快照，不持有领域对象；时间取生效时间） */
fun snapshotFromTasks(tasks: List<Task>, zone: ZoneId): WidgetTodoSnapshot = WidgetTodoSnapshot(
    entries = tasks.map { task ->
        WidgetTodoEntry(
            id = task.id,
            title = task.title,
            timeText = formatWidgetTaskTime(task.remindAt ?: task.dueAt, zone),
        )
    },
)

/** 快照 → 小组件正文形态（纯函数）：未登录优先；有条目（含乐观置灰）就是列表 */
fun widgetTodoBody(loggedIn: Boolean, snapshot: WidgetTodoSnapshot): WidgetTodoBody = when {
    !loggedIn -> WidgetTodoBody.LOGGED_OUT
    snapshot.entries.isEmpty() -> WidgetTodoBody.EMPTY
    else -> WidgetTodoBody.ITEMS
}

/** 顶部角标显示的未完成数量（乐观置灰中的条目不计入未完成） */
fun pendingTodoCount(snapshot: WidgetTodoSnapshot): Int =
    snapshot.entries.count { !it.done }

/** 待办小组件可视行数的计算结果（纯数据，供 JVM 单测固化） */
data class TodoWidgetLayoutBudget(
    /** 列表实际展示的条数 */
    val visibleRows: Int,
    /** 放不下而在底部「还有 N 项」里折叠的条数；0 表示全部展示、不显示底部提示 */
    val overflowCount: Int,
    /** 是否展示底部「还有 N 项」行：高度只够一行时不放底栏，把整行高度让给条目 */
    val showFooter: Boolean,
)

/**
 * 与 widget_todo.xml 逐项对应的纵向开销（dp）：
 * - [TODO_HEADER_OVERHEAD_DP]：上下内边距 8+10 + 常驻顶栏 44 + 与正文间距 2 = 64；
 * - [TODO_FOOTER_OVERHEAD_DP]：头部 64 + 底栏「还有 N 项」28 + 与列表间距 4 = 96；
 * - [TODO_ROW_DP]：单行高 44（行模板固定高、无分隔线）。
 * 三个常量由 WidgetTodoBudgetGuardTest 与布局 XML 数值钉在一起，改布局必须同步。
 */
internal const val TODO_HEADER_OVERHEAD_DP = 64
internal const val TODO_FOOTER_OVERHEAD_DP = 96
internal const val TODO_ROW_DP = 44

/** 拿不到高度（0）时的默认口径：按 2×2 档约 180dp 处理 */
private const val TODO_DEFAULT_HEIGHT_DP = 180

/**
 * 待办小组件高度 + 总条数 → 可视行数、「还有 N 项」数量与是否放底栏
 * （纯函数，供 JVM 单测固化）。全部条目放得下时不占底栏高度；放不下时优先
 * 预留底栏、按行高 44dp 取最多条数；预留底栏后连一行都放不下（高度约
 * 110–139dp）时退成不放底栏、显示一行真实条目，避免列表被压扁或裁切。
 */
fun todoLayoutBudget(widgetHeightDp: Int, totalEntries: Int): TodoWidgetLayoutBudget {
    if (totalEntries <= 0) return TodoWidgetLayoutBudget(0, 0, showFooter = false)
    val height = if (widgetHeightDp <= 0) TODO_DEFAULT_HEIGHT_DP else widgetHeightDp
    val rowsWithoutFooter = ((height - TODO_HEADER_OVERHEAD_DP) / TODO_ROW_DP).coerceAtLeast(0)
    if (totalEntries <= rowsWithoutFooter) {
        return TodoWidgetLayoutBudget(totalEntries, 0, showFooter = false)
    }
    val rowsWithFooter = ((height - TODO_FOOTER_OVERHEAD_DP) / TODO_ROW_DP).coerceAtLeast(0)
    if (rowsWithFooter >= 1) {
        return TodoWidgetLayoutBudget(rowsWithFooter, totalEntries - rowsWithFooter, showFooter = true)
    }
    if (rowsWithoutFooter >= 1) {
        return TodoWidgetLayoutBudget(1, totalEntries - 1, showFooter = false)
    }
    // 连一行都放不下（高度 < 108dp）：只出「还有 N 项」底栏；底栏 32dp 也
    // 放不下（高度 < 96dp）时连底栏都不出，只保留常驻顶栏
    return TodoWidgetLayoutBudget(0, totalEntries, showFooter = height >= TODO_FOOTER_OVERHEAD_DP)
}

/**
 * 窄宽度是否显示行内时间列（纯函数）：行内固定开销（内边距 + 勾选框 + 标题
 * 内边距）约 76dp，时间「M/d HH:mm」约 74dp——宽度低于 150dp 时标题会被
 * weight 挤成 0dp，此时隐藏时间列把宽度让给标题。拿不到宽度（0）按显示处理。
 */
fun todoRowShowsTime(widgetWidthDp: Int): Boolean = widgetWidthDp <= 0 || widgetWidthDp >= 150

/**
 * 勾选完成的第一步（纯函数）：把该条标记为乐观完成（本地先置灰）。
 * 条目不在快照里、或已被乐观标记时返回 null——本次点击被忽略
 * （不存在的条目不动作，进行中的请求不重复发起）。
 */
fun markOptimisticDone(snapshot: WidgetTodoSnapshot, taskId: String): WidgetTodoSnapshot? {
    if (snapshot.entries.none { it.id == taskId && !it.done }) return null
    return snapshot.copy(
        entries = snapshot.entries.map { if (it.id == taskId) it.copy(done = true) else it },
    )
}

/**
 * 勾选完成的结算（纯函数）：成功以重拉的 [fresh] 快照为准（重拉失败时就地
 * 移除该条——服务端已完成，条目不该再出现在「今天」里）；失败清除乐观标记
 * （回滚置灰，条目保留，其余条目不受影响）。
 */
fun settleOptimisticDone(
    snapshot: WidgetTodoSnapshot,
    taskId: String,
    success: Boolean,
    fresh: WidgetTodoSnapshot?,
): WidgetTodoSnapshot = when {
    success -> fresh ?: snapshot.copy(entries = snapshot.entries.filterNot { it.id == taskId })
    else -> snapshot.copy(
        entries = snapshot.entries.map { if (it.id == taskId) it.copy(done = false) else it },
    )
}

// ---- 线格式编解码（SharedPreferences 存的是编解码后的字符串） ----

/** 快照与 JSON 线格式的互转；损坏输入一律回退空快照，小组件不崩 */
object WidgetTodoSnapshotCodec {

    private val json = Json { ignoreUnknownKeys = true }

    fun encode(snapshot: WidgetTodoSnapshot): String = json.encodeToString(
        WidgetTodoSnapshot.serializer(),
        snapshot,
    )

    /** null / 空串 / 损坏 JSON 都返回 null（调用方按无缓存处理） */
    fun decode(text: String?): WidgetTodoSnapshot? = runCatching {
        if (text.isNullOrBlank()) return null
        json.decodeFromString(WidgetTodoSnapshot.serializer(), text)
    }.getOrNull()
}

// ---- 刷新失败时的下一步决策（小组件路径不触发任何登出逻辑） ----

/** 刷新失败后的下一步 */
sealed interface WidgetTokenStep {
    /** 令牌可能只是过期：先续期再重试一次 */
    data object RetryWithRefresh : WidgetTokenStep

    /** 网络类/瞬时故障：放弃本次，小组件保持现状 */
    data object GiveUp : WidgetTokenStep
}

/** 刷新结果 → 下一步 */
sealed interface WidgetRefreshResult {
    /** 拿到新令牌：重试一次业务请求（新令牌由调用方落盘） */
    data class GotTokens(val tokens: com.poachedegg.agentmate.data.network.TokenPair) : WidgetRefreshResult

    /**
     * 刷新令牌已失效（401 / 403-15201）：只把小组件置为未登录态，
     * 不清本地令牌——小组件的刷新在后台静默进行，登出仍由应用自身路径处理
     */
    data object ShowLoggedOut : WidgetRefreshResult

    /** 续期也没成功（网络类）：放弃本次，保持现状 */
    data object GiveUp : WidgetRefreshResult
}

/**
 * 业务请求失败 → 下一步（纯函数）：复用会话层的失效归类——只有刷新令牌
 * 明确失效（401 / 403-15201）才走续期；其余（网络断、5xx、限流）一律放弃本次。
 */
fun widgetTokenStepOf(error: Throwable): WidgetTokenStep = when (refreshOutcomeOf(error)) {
    RefreshOutcome.Invalid -> WidgetTokenStep.RetryWithRefresh
    else -> WidgetTokenStep.GiveUp
}

/** 续期结果 → 下一步（纯函数）：小组件路径只呈现未登录态，绝不清令牌 */
fun widgetRefreshResultOf(outcome: RefreshOutcome): WidgetRefreshResult = when (outcome) {
    is RefreshOutcome.Success -> WidgetRefreshResult.GotTokens(outcome.tokens)
    RefreshOutcome.Invalid -> WidgetRefreshResult.ShowLoggedOut
    RefreshOutcome.Transient -> WidgetRefreshResult.GiveUp
}
