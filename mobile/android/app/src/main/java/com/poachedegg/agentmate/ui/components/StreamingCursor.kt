package com.poachedegg.agentmate.ui.components

import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.ui.theme.LocalExtendedColors
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlin.math.abs

/**
 * 流式光标：三个点的呼吸动画，颜色用品牌强调渐变
 * （设计语言：渐变只用于发送按钮、流式光标与品牌元素）。
 */
@Composable
fun StreamingCursor(modifier: Modifier = Modifier, dotSize: Dp = 6.dp) {
    val extended = LocalExtendedColors.current
    val gradient = Brush.linearGradient(
        listOf(extended.accentGradientStart, extended.accentGradientEnd),
    )

    val transition = rememberInfiniteTransition(label = "streaming-cursor")
    val phase by transition.animateFloat(
        initialValue = 0f,
        targetValue = 3f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 900, easing = LinearEasing),
        ),
        label = "streaming-phase",
    )

    Row(
        modifier = modifier,
        horizontalArrangement = Arrangement.spacedBy(Spacing.xxs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        repeat(3) { index ->
            // 相位相差一格的呼吸，模拟“正在输入”
            val delta = ((phase - index) % 3 + 3) % 3
            val cursorAlpha = 0.25f + 0.75f * (1f - abs(delta - 1f)).coerceIn(0f, 1f)
            Box(
                modifier = Modifier
                    .size(dotSize)
                    .graphicsLayer { alpha = cursorAlpha }
                    .background(gradient, CircleShape),
            )
        }
    }
}
