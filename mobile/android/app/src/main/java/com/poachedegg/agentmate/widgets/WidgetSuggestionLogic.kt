package com.poachedegg.agentmate.widgets

import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json

/**
 * 「问智能体」小组件的推荐问题逻辑（纯函数，供 JVM 单测固化）：
 * 与主对话空态同一份数据源（智能体的推荐问题），这里做入缓存前的整备
 * （去空白、去重、限量），缓存线格式（JSON 字符串数组）的编解码，
 * 以及按小组件实际尺寸选择排版档位与推荐问题行数。
 */

/** 小组件最多展示的推荐问题条数 */
const val WIDGET_SUGGESTION_LIMIT = 3

/**
 * 默认档（2×2）的纵向固定开销（dp）：与 widget_ask_agent.xml 逐项对应——
 * 上下内边距 14×2 = 28 + 标签行（12sp 行高）16 + 按钮上边距 8 + 主按钮 44
 * + 问题区顶部间距 8 = 104
 */
internal const val ASK_COMPACT_FIXED_DP = 104

/**
 * 单条推荐问题胶囊高度与条间距（dp）：胶囊（13sp 单行 + 上下内边距 6+6）约 30，
 * 条间距 6（末条无下间距），故步长 36，n 条共需 fixed + 30×n + 6×(n−1)
 * （默认档 1/2/3 条临界高度分别为 134 / 170 / 206dp）
 */
internal const val ASK_CHIP_DP = 30
internal const val ASK_ROW_GAP_DP = 6
internal const val ASK_ROW_STRIDE_DP = ASK_CHIP_DP + ASK_ROW_GAP_DP

/** 宽条档（4×2）右列只放推荐问题：固定开销只有上下内边距 */
internal const val ASK_WIDE_FIXED_DP = 28

/**
 * 宽条阈值（dp）：与 widget_ask_agent_wide.xml 对应——左右 1:1.3 分列 + 12dp
 * 间距 + 内边距 28，300dp 时左列约 113dp（放下「开始提问」）、右列约 147dp
 * （放下中文推荐问题），低于此值胶囊会被大面积省略。WIDE 是 4×2 的形态，
 * 70dp 格桌面 4×2 约 334dp 宽、MuMu（约 135dp 格）2×2 约 268dp 宽判回 COMPACT
 */
internal const val ASK_WIDE_MIN_WIDTH_DP = 300

/** 矮条高度上限（dp）：标准 70dp 格桌面 1 行高约 55–95dp 走横排矮条 */
internal const val ASK_BAR_MAX_HEIGHT_DP = 105

/**
 * 矮条是否显示「● + 标签」（纯函数）：矮条布局的固定开销（内边距 + 圆点 +
 * 间距 + 按钮）约 116dp，中文标签「问智能体」（14sp × 4 字）还要约 56dp——
 * 宽度低于 172dp 时标签会被 weight 挤成 0dp，此时隐藏标签与圆点、只留「提问」
 * 按钮（整行仍可点）。拿不到宽度（0）按显示处理。
 */
fun askAgentBarShowsLabel(widthDp: Int): Boolean = widthDp <= 0 || widthDp >= 172

/** 问智能体小组件的排版档位 */
enum class AskAgentTier {
    /** 矮条（2×1 / 3×1 / 4×1）：一行标签 + 「提问」按钮 */
    BAR,

    /** 默认（2×2）：标签 + 主按钮 + 推荐问题竖排 */
    COMPACT,

    /** 宽条（4×2）：左半按钮，右半推荐问题 */
    WIDE,
}

/**
 * 小组件尺寸 → 排版档位（纯函数，供 JVM 单测固化）：拿不到尺寸（0 或更小）
 * 按默认档（2×2）处理；高度不足两行时一律走矮条（1 行高度放不下竖排推荐问题）。
 */
fun askAgentTier(widthDp: Int, heightDp: Int): AskAgentTier = when {
    heightDp in 1 until ASK_BAR_MAX_HEIGHT_DP -> AskAgentTier.BAR
    widthDp >= ASK_WIDE_MIN_WIDTH_DP -> AskAgentTier.WIDE
    else -> AskAgentTier.COMPACT
}

/**
 * 小组件高度 → 显示几条推荐问题（纯函数，供 JVM 单测固化）：2×2 放不下
 * 三条，按系统给的最大高度算可用行数；拿不到高度（0 或更小）按保守值 0 处理
 * （首绑定期没有尺寸信息，宁可不显示也不在 110dp 的 2×2 上裁切，尺寸到位后
 * onAppWidgetOptionsChanged 会立即重算）。行数下限 0（一条也放不下时整块隐藏）。
 * [fixedOverheadDp] 是档位相关的纵向固定开销（默认档含按钮区，宽条右列只有
 * 上下内边距）。
 */
fun visibleSuggestionRows(
    widgetMaxHeightDp: Int,
    maxRows: Int = WIDGET_SUGGESTION_LIMIT,
    fixedOverheadDp: Int = ASK_COMPACT_FIXED_DP,
): Int {
    if (widgetMaxHeightDp <= 0) return 0
    val available = widgetMaxHeightDp - fixedOverheadDp
    if (available < ASK_CHIP_DP) return 0
    return ((available + ASK_ROW_GAP_DP) / ASK_ROW_STRIDE_DP).coerceIn(0, maxRows)
}

/** 推荐问题入缓存前的整备（纯函数）：去首尾空白、丢空行、去重、最多取 3 条 */
fun selectWidgetSuggestions(questions: List<String>): List<String> =
    questions.asSequence()
        .map { it.trim() }
        .filter { it.isNotEmpty() }
        .distinct()
        .take(WIDGET_SUGGESTION_LIMIT)
        .toList()

/** 偏好缓存的线格式容器（含条数上限，超限只保留前缀） */
@Serializable
data class WidgetSuggestions(val questions: List<String>)

/** 缓存线格式的编解码；损坏输入一律回退空列表，小组件只显示按钮 */
object WidgetSuggestionCodec {

    private val json = Json { ignoreUnknownKeys = true }

    fun encode(questions: List<String>): String = json.encodeToString(
        WidgetSuggestions(questions.take(WIDGET_SUGGESTION_LIMIT)),
    )

    /** null / 空串 / 损坏 JSON 都返回空列表 */
    fun decode(text: String?): List<String> = runCatching {
        if (text.isNullOrBlank()) return emptyList()
        json.decodeFromString<WidgetSuggestions>(text).questions
    }.getOrDefault(emptyList())
}
