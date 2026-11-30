package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.theme.BrandPalette
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 星环品牌标志的统一入口：深藏青圆角底板（对角线渐变）承托标志本体图片。
 *
 * 底板在亮暗主题下都用同一份深色底——这正是应用图标的最终样式（用户确认），
 * 所以这个组件放在任何主题的背景上都成立；反过来说，透明底标志本体
 * 不要直接放到浅色背景上（白色星芒会看不见）。
 */
@Composable
fun AppLogo(
    size: Dp,
    wordmark: Boolean = false,
    modifier: Modifier = Modifier,
) {
    Row(modifier = modifier, verticalAlignment = Alignment.CenterVertically) {
        Box(
            modifier = Modifier
                .size(size)
                .clip(RoundedCornerShape(size * BrandPalette.LOGO_PLATE_RADIUS_FRACTION))
                .background(
                    // 默认 linearGradient 即左上 → 右下，与导出图标的烘焙渐变同向
                    Brush.linearGradient(
                        listOf(
                            Color(BrandPalette.LOGO_PLATE_START),
                            Color(BrandPalette.LOGO_PLATE_END),
                        ),
                    ),
                ),
            contentAlignment = Alignment.Center,
        ) {
            Image(
                painter = painterResource(R.drawable.app_logo_mark),
                contentDescription = stringResource(R.string.app_name),
                contentScale = ContentScale.Fit,
                // 内缩留白，构图接近导出的底板图标
                modifier = Modifier
                    .fillMaxSize()
                    .padding(size * MARK_INSET_FRACTION),
            )
        }
        if (wordmark) {
            Text(
                text = stringResource(R.string.app_name),
                style = MaterialTheme.typography.titleMedium,
                fontWeight = FontWeight.SemiBold,
                color = MaterialTheme.colorScheme.onSurface,
                modifier = Modifier.padding(start = Spacing.sm),
            )
        }
    }
}

/** 标志本体相对底板的内缩比例，取值对照导出图标的构图留白 */
private const val MARK_INSET_FRACTION = 0.08f
