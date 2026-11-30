package com.poachedegg.agentmate.ui.agents

import androidx.annotation.StringRes
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.FamiliarityLevel
import com.poachedegg.agentmate.model.FamiliarityMetrics
import com.poachedegg.agentmate.model.FamiliarityTip
import com.poachedegg.agentmate.model.MemoryScope

/**
 * 熟悉度展示的纯逻辑（无 Android 依赖，便于 JVM 单测）：等级 / 建议 → 文案资源、
 * 「一句人话」说明句的拼法、记得的事的口径选择、进度环的进度与等级色阶。
 * 与网站端 components/agents/familiarity.ts 同一规则；文案由客户端翻译，
 * 后端只给枚举 key。
 */

/** 等级 → 等级名文案：初识 / 认识 / 了解 / 熟悉 / 默契 */
@StringRes
fun familiarityLevelRes(level: FamiliarityLevel): Int = when (level) {
    FamiliarityLevel.STRANGER -> R.string.agents_familiarity_level_stranger
    FamiliarityLevel.ACQUAINTED -> R.string.agents_familiarity_level_acquainted
    FamiliarityLevel.FAMILIAR_WITH -> R.string.agents_familiarity_level_familiar_with
    FamiliarityLevel.CLOSE -> R.string.agents_familiarity_level_close
    FamiliarityLevel.KINDRED -> R.string.agents_familiarity_level_kindred
}

/** 建议 key → 可操作的句子（不跳转，只展示文案） */
@StringRes
fun familiarityTipRes(tip: FamiliarityTip): Int = when (tip) {
    FamiliarityTip.ENABLE_MEMORY -> R.string.agents_familiarity_tip_enable_memory
    FamiliarityTip.CHAT_MORE -> R.string.agents_familiarity_tip_chat_more
    FamiliarityTip.BUILD_PROFILE -> R.string.agents_familiarity_tip_build_profile
}

/**
 * 说明句的一个片段：资源 ID + 格式参数，界面侧 stringResource(resId, *args)
 * 后按顺序拼接。拆成片段而非整句，是为了让分隔符也走文案（中文逗号 /
 * 英文逗号加空格），中英拼法各自成立。
 */
data class FamiliaritySummaryPart(
    @StringRes val resId: Int,
    val args: List<Any> = emptyList(),
)

/**
 * 一句人话的说明。从未聊过（无会话也无消息）直接给引导句；聊过的按
 * 「聊了多少 → 记得多少事 → 有画像」拼起来。各种数据为 0 时措辞都通顺：
 * 记忆未开或条数为 0 不提记忆；画像没有不提画像。
 * [memoryCount] 由调用方按记忆范围选好口径传入（见 [familiarityMemoryCount]）。
 */
fun familiaritySummaryParts(
    metrics: FamiliarityMetrics,
    memoryEnabled: Boolean,
    memoryCount: Long,
): List<FamiliaritySummaryPart> {
    if (metrics.conversations == 0L && metrics.messages == 0L) {
        return listOf(FamiliaritySummaryPart(R.string.agents_familiarity_summary_none))
    }
    val parts = mutableListOf(
        FamiliaritySummaryPart(
            R.string.agents_familiarity_summary_chat,
            listOf(metrics.conversations, metrics.messages),
        ),
    )
    if (memoryEnabled && memoryCount > 0L) {
        parts += FamiliaritySummaryPart(
            R.string.agents_familiarity_summary_memory,
            listOf(memoryCount),
        )
    }
    if (metrics.profileReady) {
        parts += FamiliaritySummaryPart(R.string.agents_familiarity_summary_profile)
    }
    return parts
}

/**
 * 「记得的事」的口径：独立池显示专属记忆（memories_own），全局范围显示
 * 通用记忆（memories_shared，全局池的记忆不属于任何智能体，它就是与该
 * 智能体相关的口径）。
 */
fun familiarityMemoryCount(metrics: FamiliarityMetrics, scope: MemoryScope): Long =
    if (scope == MemoryScope.ISOLATED) metrics.memoriesOwn else metrics.memoriesShared

/** 「记得的事」指标卡的值文案：独立池与全局范围各一种说法 */
fun familiarityMemoryValueRes(scope: MemoryScope): Int =
    if (scope == MemoryScope.ISOLATED) {
        R.string.agents_familiarity_memory_own_value
    } else {
        R.string.agents_familiarity_memory_shared_value
    }

/**
 * 进度环进度（0f–1f）：契约保证 0–100，坏值防御性夹取，不画出圈外。
 */
fun familiarityRingProgress(score: Int): Float = score.coerceIn(0, 100) / 100f

/**
 * 进度环色阶：环色 = 主题主色 × 此 alpha，按等级由浅到深（同统计页热力图
 * 的分档思路），跟随主题与亮暗模式。数值与网站的 color-mix 百分比同口径。
 */
fun familiarityRingAlpha(level: FamiliarityLevel): Float = when (level) {
    FamiliarityLevel.STRANGER -> 0.30f
    FamiliarityLevel.ACQUAINTED -> 0.50f
    FamiliarityLevel.FAMILIAR_WITH -> 0.70f
    FamiliarityLevel.CLOSE -> 0.85f
    FamiliarityLevel.KINDRED -> 1.00f
}
