package com.poachedegg.agentmate.ui.theme

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 自定义主/副色配色推导的验收（纯 JVM）：onPrimary / onContainer 这类前景色
 * 在任意用户选色下都必须对底色保持 ≥4.5:1 的对比度（亮暗各一套），容器色
 * 必须是底色与主色之间的混合、不越界。扫描全色相 + 常用饱和度/明度组合。
 */
class CustomColorMathTest {

    /** WCAG 正文级对比度下限 */
    private val minContrast = 4.5

    @Test
    fun `全色相扫描下主色与容器色的前景对比度都不低于四比五`() {
        var checked = 0
        for (h in 0..360 step 15) {
            for (s in listOf(0.25f, 0.55f, 0.85f)) {
                for (l in listOf(0.3f, 0.5f, 0.7f)) {
                    val argb = ColorMath.hslToArgb(h.toFloat(), s, l)
                    for (dark in listOf(false, true)) {
                        val derived = deriveCustomColors(argb, argb, dark)
                        assertTrue(
                            "主色前景 h=$h s=$s l=$l dark=$dark " +
                                "contrast=${ColorMath.contrastRatio(derived.primary, derived.onPrimary)}",
                            ColorMath.contrastRatio(derived.primary, derived.onPrimary) >= minContrast,
                        )
                        assertTrue(
                            "主色容器前景 h=$h s=$s l=$l dark=$dark " +
                                "contrast=${ColorMath.contrastRatio(derived.primaryContainer, derived.onPrimaryContainer)}",
                            ColorMath.contrastRatio(derived.primaryContainer, derived.onPrimaryContainer) >= minContrast,
                        )
                        assertTrue(
                            "副色前景 h=$h s=$s l=$l dark=$dark",
                            ColorMath.contrastRatio(derived.secondary, derived.onSecondary) >= minContrast,
                        )
                        assertTrue(
                            "副色容器前景 h=$h s=$s l=$l dark=$dark",
                            ColorMath.contrastRatio(derived.secondaryContainer, derived.onSecondaryContainer) >= minContrast,
                        )
                        checked += 4
                    }
                }
            }
        }
        assertTrue("扫描覆盖不足：$checked", checked >= 9 * 3 * 3 * 2 * 4)
    }

    @Test
    fun `预设色板十二色在亮暗两套下前景对比度全部达标`() {
        for (color in PresetColors.primary) {
            for (dark in listOf(false, true)) {
                val derived = deriveCustomColors(color, color, dark)
                assertTrue(
                    "preset=${ColorMath.toHex(color)} dark=$dark primary",
                    ColorMath.contrastRatio(derived.primary, derived.onPrimary) >= minContrast,
                )
                assertTrue(
                    "preset=${ColorMath.toHex(color)} dark=$dark container",
                    ColorMath.contrastRatio(derived.primaryContainer, derived.onPrimaryContainer) >= minContrast,
                )
            }
        }
    }

    @Test
    fun `容器色介于主色与表面色之间`() {
        val primary = 0xFF3D5EF5.toInt()
        for (dark in listOf(false, true)) {
            val surface = if (dark) BrandPalette.dark.surface else BrandPalette.light.surface
            val derived = deriveCustomColors(primary, primary, dark)
            val containerLuminance = ColorMath.luminance(derived.primaryContainer)
            val primaryLuminance = ColorMath.luminance(primary)
            val surfaceLuminance = ColorMath.luminance(surface)
            // 三个亮度里容器应当落在主色与表面之间（不比两端都亮/都暗）
            val minL = minOf(primaryLuminance, surfaceLuminance)
            val maxL = maxOf(primaryLuminance, surfaceLuminance)
            assertTrue(
                "容器亮度 $containerLuminance 应在 [$minL, $maxL] 区间内（dark=$dark）",
                containerLuminance in minL..maxL,
            )
            assertTrue(
                "容器与主色必须不同（dark=$dark）",
                derived.primaryContainer != primary,
            )
        }
    }

    @Test
    fun `亮暗两套的容器色各自贴近对应主题的表面色`() {
        val primary = 0xFFEC4899.toInt()
        val light = deriveCustomColors(primary, primary, dark = false)
        val dark = deriveCustomColors(primary, primary, dark = true)
        val lightSurface = ColorMath.luminance(BrandPalette.light.surface)
        val darkSurface = ColorMath.luminance(BrandPalette.dark.surface)
        val lightContainer = ColorMath.luminance(light.primaryContainer)
        val darkContainer = ColorMath.luminance(dark.primaryContainer)
        // 亮色容器离亮表面更近、暗色容器离暗表面更近
        assertTrue(
            kotlin.math.abs(lightContainer - lightSurface) <
                kotlin.math.abs(lightContainer - darkSurface),
        )
        assertTrue(
            kotlin.math.abs(darkContainer - darkSurface) <
                kotlin.math.abs(darkContainer - lightSurface),
        )
    }

    @Test
    fun `对比度计算的已知值校验`() {
        // 白底黑字 = 21:1
        assertEquals(21.0, ColorMath.contrastRatio(0xFFFFFFFF.toInt(), 0xFF000000.toInt()), 0.01)
        // 同色 = 1:1
        assertEquals(1.0, ColorMath.contrastRatio(0xFF888888.toInt(), 0xFF888888.toInt()), 0.01)
        // readableOn 的两个候选必然一深一浅
        val onBrand = ColorMath.readableOn(0xFF3D5EF5.toInt())
        assertTrue(ColorMath.contrastRatio(onBrand, 0xFF3D5EF5.toInt()) >= minContrast)
    }

    @Test
    fun `十六进制解析支持三种位数并可回写`() {
        assertEquals(0xFF112233.toInt(), ColorMath.parseHex("#112233"))
        assertEquals(0xFF123456.toInt(), ColorMath.parseHex("123456"))
        assertEquals(0x80112233.toInt(), ColorMath.parseHex("#80112233"))
        assertEquals(0xFF112233.toInt(), ColorMath.parseHex("#123"))
        assertNull(ColorMath.parseHex("#12345"))
        assertNull(ColorMath.parseHex("zzzzzz"))
        assertEquals("#112233", ColorMath.toHex(0xFF112233.toInt()))
        // 回显只保留 RGB 六位（透明度不参与展示）
        assertEquals("#112233", ColorMath.toHex(0x80112233.toInt()))
    }

    @Test
    fun `智能体主题色的契约格式可解析_非法值按无主题色处理`() {
        // 契约示例形如 #fdd450（小写）：与取色器同一口径必须接得住
        assertEquals(0xFFFDD450.toInt(), ColorMath.parseHex("#fdd450"))
        assertEquals(0xFFFDD450.toInt(), ColorMath.parseHex("fdd450"))
        // 非法格式（错位数 / 非十六进制 / 空白）一律 null，调用方按无主题色处理不崩
        assertNull(ColorMath.parseHex("#fdd45"))
        assertNull(ColorMath.parseHex("#fdd45g"))
        assertNull(ColorMath.parseHex(""))
    }

    @Test
    fun `HSL 与 RGB 互转在纯色附近保持稳定`() {
        val red = ColorMath.hslToArgb(0f, 1f, 0.5f)
        assertEquals(255, red shr 16 and 0xFF)
        assertEquals(0, red shr 8 and 0xFF)
        assertEquals(0, red and 0xFF)
        val hsl = ColorMath.argbToHsl(red)
        assertEquals(0f, hsl[0], 1f)
        assertEquals(1f, hsl[1], 0.01f)
        assertEquals(0.5f, hsl[2], 0.01f)
    }
}
