package com.poachedegg.agentmate.ui.theme

import android.os.Build
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.unit.Density

/**
 * 应用主题入口。
 *
 * 配色方式三选一（个性化偏好，全部只存本地）：跟随壁纸（动态取色，仅
 * Android 12+ 生效）、品牌默认、自定义主/副色（由 CustomColorMath 推导整套槽位，
 * 其余角色沿用品牌令牌）。
 * 界面大小三档经 fontScale 与系统字体缩放相乘叠加，系统设置照常生效。
 *
 * 深色主题黑字的系统性修复：Material 3 的 LocalContentColor 默认值是
 * Color.Black（组件库字节码可证）。所有不落在提供 contentColor 的容器
 * （Scaffold/Surface/Card 等）里的 Text/Icon 在深色主题下会渲染成黑字——
 * 裸排 Column 直排在导航里的页面（设置、全部功能、自主任务、记忆等）正踩在
 * 这个默认值上。这里在主题根部把默认前景统一指到 onSurface：亮色下与旧默认
 * 等价（黑），深色下跟随主题变浅，整类问题从源头收口。
 *
 * Material 3 Expressive 的主题入口在当前稳定版中仍是 internal，
 * 这里先用 MaterialTheme + 快中慢弹簧动效令牌实现同一设计意图，待上游开放后切换。
 */
@Composable
fun AgentMateTheme(
    colorMode: ColorMode,
    /** 自定义主色（ARGB），仅 colorMode = CUSTOM 时生效 */
    customPrimary: Int? = null,
    /** 自定义副色（ARGB），仅 colorMode = CUSTOM 时生效 */
    customSecondary: Int? = null,
    /** 界面大小档位 */
    uiSize: UiSize = UiSize.MEDIUM,
    darkTheme: Boolean = isSystemInDarkTheme(),
    content: @Composable () -> Unit,
) {
    val palette = if (darkTheme) BrandPalette.dark else BrandPalette.light

    // 动态取色：仅 Android 12+ 支持且配色方式选了跟随壁纸
    val colorScheme = if (colorMode == ColorMode.WALLPAPER &&
        Build.VERSION.SDK_INT >= Build.VERSION_CODES.S
    ) {
        val context = LocalContext.current
        if (darkTheme) dynamicDarkColorScheme(context) else dynamicLightColorScheme(context)
    } else {
        val custom = if (colorMode == ColorMode.CUSTOM && customPrimary != null && customSecondary != null) {
            remember(customPrimary, customSecondary, darkTheme) {
                deriveCustomColors(customPrimary, customSecondary, darkTheme)
            }
        } else {
            null
        }
        remember(palette, custom) { palette.toColorScheme(custom) }
    }

    val extended = remember(palette) { brandExtendedColors(palette) }

    // 界面大小：在系统字体缩放的基础上乘档位系数（不替换用户的系统缩放）
    val density = LocalDensity.current
    val scaledDensity = remember(density, uiSize) {
        Density(density = density.density, fontScale = UiSize.combinedFontScale(density.fontScale, uiSize))
    }

    CompositionLocalProvider(
        LocalContentColor provides colorScheme.onSurface,
        LocalExtendedColors provides extended,
        LocalAgentMateMotion provides AgentMateMotion.expressive,
        LocalDensity provides scaledDensity,
    ) {
        MaterialTheme(
            colorScheme = colorScheme,
            typography = AgentMateTypography,
            shapes = AgentMateShapes,
            content = content,
        )
    }
}
