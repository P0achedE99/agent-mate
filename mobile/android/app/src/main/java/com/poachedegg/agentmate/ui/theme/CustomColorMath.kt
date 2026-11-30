package com.poachedegg.agentmate.ui.theme

/**
 * 自定义主色/副色的配色推导与颜色数学（纯 Kotlin，不依赖 Android）。
 *
 * 全部放成纯函数是为了让对比度测试直接在 JVM 上跑（不引入 Robolectric）。
 * 推导规则（亮暗各一套，底色沿用品牌令牌）：
 * - 容器色 = 主/副色与表面色按比例混合（浅色主题以表面色为主，得到淡色底；
 *   深色主题同理得到暗色底），保证容器与表面有同色系关联又不刺眼；
 * - onPrimary / onContainer 这类前景色按「白 or 近黑谁对比度高选谁」自动定，
 *   数学上对任意底色两者之一必然 ≥4.5:1（见 CustomColorMathTest 的全色相扫描）。
 */

/** 自定义配色推导出的槽位覆盖（ARGB 整数），其余 Material 槽位沿用品牌配色 */
data class CustomColors(
    val primary: Int,
    val onPrimary: Int,
    val primaryContainer: Int,
    val onPrimaryContainer: Int,
    val secondary: Int,
    val onSecondary: Int,
    val secondaryContainer: Int,
    val onSecondaryContainer: Int,
)

/** 容器色混色时表面色的权重：偏表面，容器只是主色的淡淡延伸 */
private const val CONTAINER_SURFACE_WEIGHT = 0.87

object ColorMath {

    /** 近黑前景候选：带一点蓝的近黑，比纯黑柔和且对任何底色对比度都高 */
    const val DARK_TEXT: Int = 0xFF16181D.toInt()

    /** 白色前景候选 */
    const val LIGHT_TEXT: Int = 0xFFFFFFFF.toInt()

    /** 纯黑兜底候选：中亮底色上白与近黑都不达标时使用 */
    const val PURE_BLACK: Int = 0xFF000000.toInt()

    /** WCAG 正文级对比度下限（推导与测试共用同一口径） */
    const val MIN_BODY_CONTRAST: Double = 4.5

    /** WCAG 2.1 相对亮度（sRGB 通道线性化后加权） */
    fun luminance(argb: Int): Double {
        fun channel(shift: Int): Double {
            val c = (argb shr shift and 0xFF) / 255.0
            return if (c <= 0.03928) c / 12.92 else Math.pow((c + 0.055) / 1.055, 2.4)
        }
        return 0.2126 * channel(16) + 0.7152 * channel(8) + 0.0722 * channel(0)
    }

    /** WCAG 对比度（与透明度无关，按不透明处理） */
    fun contrastRatio(a: Int, b: Int): Double {
        val la = luminance(a)
        val lb = luminance(b)
        val lighter = maxOf(la, lb)
        val darker = minOf(la, lb)
        return (lighter + 0.05) / (darker + 0.05)
    }

    /** sRGB 线性混合：weight 为 [bg] 的权重（0..1） */
    fun mix(fg: Int, bg: Int, bgWeight: Double): Int {
        val w = bgWeight.coerceIn(0.0, 1.0)
        fun blend(shift: Int): Int {
            val f = (fg shr shift and 0xFF) / 255.0
            val b = (bg shr shift and 0xFF) / 255.0
            return ((f * (1 - w) + b * w) * 255.0 + 0.5).toInt().coerceIn(0, 255)
        }
        return (0xFF shl 24) or (blend(16) shl 16) or (blend(8) shl 8) or blend(0)
    }

    /**
     * 前景色自动选择：按「柔和近黑 → 白 → 纯黑」的顺序取第一个对比度 ≥4.5:1
     * 的候选；三者数学上覆盖全部底色亮度区间（近黑管亮底、白管暗底、纯黑兜住
     * 中间极窄的死区），兜底返回对比度最高的候选。
     */
    fun readableOn(background: Int): Int {
        val candidates = intArrayOf(DARK_TEXT, LIGHT_TEXT, PURE_BLACK)
        var best = candidates[0]
        var bestRatio = -1.0
        for (candidate in candidates) {
            val ratio = contrastRatio(candidate, background)
            if (ratio >= MIN_BODY_CONTRAST) return candidate
            if (ratio > bestRatio) {
                bestRatio = ratio
                best = candidate
            }
        }
        return best
    }

    /** ARGB → HSL（h 0..360、s/l 0..1，取色器滑杆用） */
    fun argbToHsl(argb: Int): FloatArray {
        val r = (argb shr 16 and 0xFF) / 255f
        val g = (argb shr 8 and 0xFF) / 255f
        val b = (argb and 0xFF) / 255f
        val max = maxOf(r, g, b)
        val min = minOf(r, g, b)
        val l = (max + min) / 2f
        val d = max - min
        val s = if (d == 0f) 0f else d / (1f - Math.abs(2f * l - 1f).coerceAtMost(1f))
        val h = when {
            d == 0f -> 0f
            max == r -> 60f * (((g - b) / d) % 6f)
            max == g -> 60f * ((b - r) / d + 2f)
            else -> 60f * ((r - g) / d + 4f)
        }.let { if (it < 0f) it + 360f else it }
        return floatArrayOf(h, s.coerceIn(0f, 1f), l.coerceIn(0f, 1f))
    }

    /** HSL → ARGB（不透明） */
    fun hslToArgb(h: Float, s: Float, l: Float): Int {
        val hh = ((h % 360f) + 360f) % 360f
        val ss = s.coerceIn(0f, 1f)
        val ll = l.coerceIn(0f, 1f)
        val c = (1f - Math.abs(2f * ll - 1f)) * ss
        val x = c * (1f - Math.abs((hh / 60f) % 2f - 1f))
        val m = ll - c / 2f
        val (r1, g1, b1) = when ((hh / 60f).toInt() % 6) {
            0 -> Triple(c, x, 0f)
            1 -> Triple(x, c, 0f)
            2 -> Triple(0f, c, x)
            3 -> Triple(0f, x, c)
            4 -> Triple(x, 0f, c)
            else -> Triple(c, 0f, x)
        }
        fun ch(v: Float) = ((v + m) * 255f + 0.5f).toInt().coerceIn(0, 255)
        return (0xFF shl 24) or (ch(r1) shl 16) or (ch(g1) shl 8) or ch(b1)
    }

    /**
     * 解析十六进制色值：#RGB / #RRGGBB / #AARRGGBB（# 可省略）。
     * RGB 位数不带透明度，一律按不透明处理。不合法返回 null
     * （取色器输入框据此报错，不抛异常）。
     */
    fun parseHex(text: String): Int? {
        val raw = text.trim().removePrefix("#")
        val expanded = when (raw.length) {
            3 -> raw.map { c -> "$c$c" }.joinToString("").also { expanded ->
                if (expanded.any { it !in "0123456789abcdefABCDEF" }) return null
            }
            6, 8 -> raw
            else -> return null
        }
        val value = expanded.toLongOrNull(16) ?: return null
        val argb = if (raw.length == 8) value else value or 0xFF000000L
        return argb.toInt()
    }

    /** ARGB → #RRGGBB 文本（取色器输入框回显用） */
    fun toHex(argb: Int): String = "#%06X".format(argb and 0xFFFFFF)
}

/**
 * 由自定义主色/副色推导整套槽位。容器色按表面色权重混合得到；
 * onPrimary/onContainer 按对比度自动选深浅。其余角色（表面、文字、语义色）沿用品牌令牌。
 */
fun deriveCustomColors(primaryArgb: Int, secondaryArgb: Int, dark: Boolean): CustomColors {
    val surface = if (dark) BrandPalette.dark.surface else BrandPalette.light.surface
    fun slots(accent: Int): Quad {
        val container = ColorMath.mix(accent, surface, CONTAINER_SURFACE_WEIGHT)
        return Quad(
            base = accent,
            onBase = ColorMath.readableOn(accent),
            container = container,
            onContainer = ColorMath.readableOn(container),
        )
    }
    val primary = slots(primaryArgb)
    val secondary = slots(secondaryArgb)
    return CustomColors(
        primary = primary.base,
        onPrimary = primary.onBase,
        primaryContainer = primary.container,
        onPrimaryContainer = primary.onContainer,
        secondary = secondary.base,
        onSecondary = secondary.onBase,
        secondaryContainer = secondary.container,
        onSecondaryContainer = secondary.onContainer,
    )
}

/** 一对「色 + 其上的内容色」的临时结构（内部用） */
private data class Quad(val base: Int, val onBase: Int, val container: Int, val onContainer: Int)
