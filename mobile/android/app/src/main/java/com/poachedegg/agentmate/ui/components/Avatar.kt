package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import coil.compose.AsyncImage
import com.poachedegg.agentmate.ui.theme.ColorMath

/** 描边宽度：头像的主题色描边与空心圆环共用，2dp 在小尺寸头像上仍可辨认 */
private val THEME_BORDER_WIDTH = 2.dp

/**
 * 契约主题色（theme_color，形如 #fdd450）转 Compose 颜色；非法格式返回 null
 * （调用方按「无主题色」处理，不崩）。解析走 [ColorMath.parseHex]，与取色器
 * 同一口径。
 */
fun agentThemeColorOrNone(hex: String?): Color? =
    hex?.let { ColorMath.parseHex(it) }?.let { argb -> Color(argb) }

/**
 * 会话行是否显示智能体头像位：有头像地址，或有能解析出主题色（画空心圆环）
 * 才占位；两者都没有整块留空不占位。抽屉与「全部会话」页共用同一判定。
 * 刻意不构造 Compose 颜色（只判可解析性），JVM 单测可直接调用。
 */
fun agentAvatarVisible(avatarUrl: String?, themeColorHex: String?): Boolean =
    avatarUrl != null || (themeColorHex != null && ColorMath.parseHex(themeColorHex) != null)

/**
 * 圆形头像：有预签名地址时加载图片，否则显示昵称首字。
 * 亮暗主题分别取色，保证对比度。调用方用 Modifier.size 控制尺寸。
 *
 * 可选参数（默认行为不变，用户头像调用点不受影响）：
 * - [showPlaceholder] 为 false 时无头像不画首字占位底（智能体调用点用）；
 *   此时若有 [borderColor] 则画空心的主题色圆环（保持列表对齐），否则整个留空
 *   （仍占位同尺寸，只是不画任何东西）；
 * - [borderColor] 有头像时画主题色描边；
 * - [imageModel] 覆盖加载模型（本地图选后的字节预览等），为 null 时用 [avatarUrl]。
 */
@Composable
fun Avatar(
    nickname: String,
    avatarUrl: String?,
    modifier: Modifier = Modifier,
    showPlaceholder: Boolean = true,
    borderColor: Color? = null,
    imageModel: Any? = null,
) {
    // 描边画在最外圈，内容整体内缩同等宽度，避免图片盖住描边
    val bordered = if (borderColor != null) {
        modifier
            .border(THEME_BORDER_WIDTH, borderColor, CircleShape)
            .padding(THEME_BORDER_WIDTH)
    } else {
        modifier
    }
    Box(
        modifier = bordered.background(
            if (showPlaceholder) MaterialTheme.colorScheme.primaryContainer else Color.Transparent,
            CircleShape,
        ),
        contentAlignment = Alignment.Center,
    ) {
        val model = imageModel ?: avatarUrl
        when {
            model != null -> AsyncImage(
                model = model,
                contentDescription = null,
                contentScale = ContentScale.Crop,
                modifier = Modifier.clip(CircleShape),
            )
            showPlaceholder -> Text(
                text = nickname.trim().firstOrNull()?.toString() ?: "A",
                style = MaterialTheme.typography.titleMedium,
                color = MaterialTheme.colorScheme.onPrimaryContainer,
            )
            // 无头像也不显示占位：空 Box 保留尺寸参与布局（列表对齐），不画任何东西
        }
    }
}

/** 固定尺寸头像的便捷用法 */
@Composable
fun Avatar(
    nickname: String,
    avatarUrl: String?,
    size: Dp,
    modifier: Modifier = Modifier,
    showPlaceholder: Boolean = true,
    borderColor: Color? = null,
    imageModel: Any? = null,
) {
    Avatar(
        nickname = nickname,
        avatarUrl = avatarUrl,
        modifier = modifier.size(size),
        showPlaceholder = showPlaceholder,
        borderColor = borderColor,
        imageModel = imageModel,
    )
}

/**
 * 智能体头像（列表卡片 / 详情页 / 选择器等拿得到完整智能体的调用点）：
 * 有头像显示图片并用主题色描边；没头像不再显示名字首字——有主题色画空心
 * 主题色圆环（保持列表对齐，也给内置智能体一点辨识度），否则整个不占位。
 */
@Composable
fun AgentAvatar(
    avatarUrl: String?,
    themeColorHex: String?,
    size: Dp,
    modifier: Modifier = Modifier,
    imageModel: Any? = null,
) {
    Avatar(
        nickname = "",
        avatarUrl = avatarUrl,
        size = size,
        modifier = modifier,
        showPlaceholder = false,
        borderColor = agentThemeColorOrNone(themeColorHex),
        imageModel = imageModel,
    )
}
