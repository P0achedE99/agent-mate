package com.poachedegg.agentmate.ui.theme

import androidx.compose.material3.ColorScheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.graphics.Color

/** ARGB Int 转 Compose Color */
private fun Int.toColor(): Color = Color(this)

/** 品牌令牌到 Material 3 配色槽位的映射，亮暗两套分别调色（规划书 5.1 第 5 条） */
fun BrandPalette.toColorScheme(): ColorScheme = toColorScheme(custom = null)

/**
 * 带自定义主/副色覆盖的映射：给到 [custom] 时，主色与副色及其容器/内容槽位
 * 用推导结果替换，其余槽位（表面、文字、语义色）仍沿用品牌令牌。
 */
fun BrandPalette.toColorScheme(custom: CustomColors?): ColorScheme {
    val isLight = surface == BrandPalette.light.surface
    val panel = surfacePanel.toColor()
    val panelSecondary = surfacePanelSecondary.toColor()
    val body = onSurface.toColor()
    val secondaryText = onSurfaceSecondary.toColor()
    val border = outline.toColor()
    val brand = custom?.primary?.toColor() ?: primary.toColor()
    val brandContainer = custom?.primaryContainer?.toColor() ?: primaryContainer.toColor()
    val onBrand = custom?.onPrimary?.toColor()
        ?: if (isLight) Color.White else Color(0xFF0A1440)
    val onBrandContainer = custom?.onPrimaryContainer?.toColor()
        ?: if (isLight) Color(0xFF2B46D9) else Color(0xFFB4C4FF)
    val secondaryBase = custom?.secondary?.toColor() ?: secondaryText
    val onSecondaryBase = custom?.onSecondary?.toColor() ?: if (isLight) Color.White else panel
    val secondaryContainerBase = custom?.secondaryContainer?.toColor() ?: panelSecondary
    val onSecondaryContainerBase = custom?.onSecondaryContainer?.toColor() ?: body

    return if (isLight) {
        lightColorScheme(
            primary = brand,
            onPrimary = onBrand,
            primaryContainer = brandContainer,
            onPrimaryContainer = onBrandContainer,
            secondary = secondaryBase,
            onSecondary = onSecondaryBase,
            secondaryContainer = secondaryContainerBase,
            onSecondaryContainer = onSecondaryContainerBase,
            tertiary = secondaryText,
            onTertiary = Color.White,
            tertiaryContainer = panelSecondary,
            onTertiaryContainer = body,
            background = surface.toColor(),
            onBackground = body,
            surface = surface.toColor(),
            onSurface = body,
            surfaceVariant = panelSecondary,
            onSurfaceVariant = secondaryText,
            surfaceContainerLowest = surface.toColor(),
            surfaceContainerLow = panel,
            surfaceContainer = panel,
            surfaceContainerHigh = panelSecondary,
            surfaceContainerHighest = panelSecondary,
            surfaceDim = surface.toColor(),
            surfaceBright = panel,
            outline = secondaryText,
            outlineVariant = border,
            error = danger.toColor(),
            onError = Color.White,
            errorContainer = Color(0xFFFCE8E8),
            onErrorContainer = Color(0xFF8C1D1D),
            inverseSurface = body,
            inverseOnSurface = surface.toColor(),
            inversePrimary = brand,
            scrim = Color.Black,
        )
    } else {
        darkColorScheme(
            primary = brand,
            // 暗色主色提亮后按 M3 惯例内容色转深：白字对提亮后的主色只有约 2.9:1
            onPrimary = onBrand,
            primaryContainer = brandContainer,
            onPrimaryContainer = onBrandContainer,
            secondary = secondaryBase,
            onSecondary = onSecondaryBase,
            secondaryContainer = secondaryContainerBase,
            onSecondaryContainer = onSecondaryContainerBase,
            tertiary = secondaryText,
            onTertiary = panel,
            tertiaryContainer = panelSecondary,
            onTertiaryContainer = body,
            background = surface.toColor(),
            onBackground = body,
            surface = surface.toColor(),
            onSurface = body,
            surfaceVariant = panelSecondary,
            onSurfaceVariant = secondaryText,
            surfaceContainerLowest = surface.toColor(),
            surfaceContainerLow = panel,
            surfaceContainer = panel,
            surfaceContainerHigh = panelSecondary,
            surfaceContainerHighest = panelSecondary,
            surfaceDim = surface.toColor(),
            surfaceBright = panelSecondary,
            outline = secondaryText,
            outlineVariant = border,
            error = danger.toColor(),
            onError = panel,
            errorContainer = Color(0xFF4A1F1F),
            onErrorContainer = Color(0xFFFFB4B4),
            inverseSurface = body,
            inverseOnSurface = surface.toColor(),
            // 反色表面是亮底，主色槽位已提亮、放上去会糊掉，这里固定用品牌蓝
            inversePrimary = Color(BrandPalette.ACCENT_GRADIENT_START.toInt()),
            scrim = Color.Black,
        )
    }
}

/** 品牌配色之外的扩展语义令牌：语义色、强调渐变、占位色 */
@Immutable
data class ExtendedColors(
    val success: Color,
    val warning: Color,
    val danger: Color,
    val placeholder: Color,
    val accentGradientStart: Color,
    val accentGradientEnd: Color,
)

/** 扩展令牌通过 CompositionLocal 分发，避免全局单例阻碍主题切换 */
val LocalExtendedColors = staticCompositionLocalOf {
    BrandPalette.light.toExtendedColors()
}

private fun BrandPalette.toExtendedColors() = ExtendedColors(
    success = success.toColor(),
    warning = warning.toColor(),
    danger = danger.toColor(),
    placeholder = placeholder.toColor(),
    accentGradientStart = Color(BrandPalette.ACCENT_GRADIENT_START.toInt()),
    accentGradientEnd = Color(BrandPalette.ACCENT_GRADIENT_END.toInt()),
)

/** 内部使用：从品牌令牌构造扩展色 */
internal fun brandExtendedColors(palette: BrandPalette): ExtendedColors = palette.toExtendedColors()
