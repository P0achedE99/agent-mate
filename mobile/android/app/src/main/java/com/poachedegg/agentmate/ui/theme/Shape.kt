package com.poachedegg.agentmate.ui.theme

import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Shapes
import androidx.compose.ui.unit.dp

/** 圆角令牌（与 Web 一致）：控件 10、卡片 16、气泡 18、底部弹层 24 */
object Radii {
    val control = 10.dp
    val card = 16.dp
    val bubble = 18.dp
    val sheet = 24.dp
}

/** Material 圆角槽位映射：extraSmall/small=控件，medium=卡片，large=气泡，extraLarge=弹层 */
val AgentMateShapes = Shapes(
    extraSmall = RoundedCornerShape(Radii.control),
    small = RoundedCornerShape(Radii.control),
    medium = RoundedCornerShape(Radii.card),
    large = RoundedCornerShape(Radii.bubble),
    extraLarge = RoundedCornerShape(Radii.sheet),
)
