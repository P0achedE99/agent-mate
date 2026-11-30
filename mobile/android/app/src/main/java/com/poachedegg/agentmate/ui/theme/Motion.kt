package com.poachedegg.agentmate.ui.theme

import androidx.compose.animation.core.FiniteAnimationSpec
import androidx.compose.animation.core.spring
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.staticCompositionLocalOf

/**
 * 动效令牌：统一使用弹簧规格，分快、中、慢三档（规划书 5.1 第 4 条：动效有目的）。
 * 快档用于小控件反馈，中档用于常规过渡，慢档用于大面板进入。
 */
@Immutable
data class AgentMateMotion(
    val fast: FiniteAnimationSpec<Float>,
    val medium: FiniteAnimationSpec<Float>,
    val slow: FiniteAnimationSpec<Float>,
) {
    companion object {
        val expressive = AgentMateMotion(
            fast = spring(dampingRatio = 0.85f, stiffness = 1200f),
            medium = spring(dampingRatio = 0.8f, stiffness = 600f),
            slow = spring(dampingRatio = 0.75f, stiffness = 260f),
        )
    }
}

/** 动效规格通过 CompositionLocal 分发，动画代码统一从这里取弹簧参数 */
val LocalAgentMateMotion = staticCompositionLocalOf { AgentMateMotion.expressive }
