package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.Send
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.ui.theme.LocalExtendedColors

/**
 * 发送按钮的视觉语义：可用态用品牌渐变 + 白色图标、完全不透明；
 * 禁用态去掉渐变、图标转次要色并降透明度——两态必须一眼可辨。
 */
internal data class SendButtonVisual(
    val usesGradient: Boolean,
    val iconOnColor: Boolean,
    val alpha: Float,
)

internal fun sendButtonVisual(enabled: Boolean): SendButtonVisual =
    if (enabled) {
        SendButtonVisual(usesGradient = true, iconOnColor = true, alpha = 1f)
    } else {
        SendButtonVisual(usesGradient = false, iconOnColor = false, alpha = 0.55f)
    }

/**
 * 发送按钮：品牌强调渐变圆形按钮
 * （设计语言：渐变只用于发送按钮、流式光标与品牌元素）。
 */
@Composable
fun GradientSendButton(
    onClick: () -> Unit,
    enabled: Boolean,
    contentDescription: String,
    modifier: Modifier = Modifier,
) {
    val extended = LocalExtendedColors.current
    val visual = sendButtonVisual(enabled)
    val gradient = Brush.linearGradient(
        listOf(extended.accentGradientStart, extended.accentGradientEnd),
    )

    IconButton(
        onClick = onClick,
        enabled = enabled,
        modifier = modifier,
    ) {
        Box(
            modifier = Modifier
                .size(40.dp)
                .graphicsLayer { alpha = visual.alpha }
                .clip(CircleShape)
                .background(
                    if (visual.usesGradient) {
                        gradient
                    } else {
                        // 禁用态去渐变换灰底
                        SolidColor(MaterialTheme.colorScheme.surfaceContainerHighest)
                    },
                ),
            // 不设居中时图标会贴在渐变圆的左上角
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = Icons.AutoMirrored.Outlined.Send,
                contentDescription = contentDescription,
                tint = if (visual.iconOnColor) {
                    Color.White
                } else {
                    MaterialTheme.colorScheme.onSurfaceVariant
                },
                modifier = Modifier.size(20.dp),
            )
        }
    }
}
