package com.poachedegg.agentmate.ui.theme

import org.junit.Assert.assertTrue
import org.junit.Test
import kotlin.math.pow

/**
 * 两套品牌配色的对比度（WCAG 2.1 相对亮度公式）：
 * 正文、次要文字与「用作文字的主色/错误色」不低于 4.5:1；占位与禁用不低于 3:1。
 * 口径：文字按其出现的底色（应用底色、面板、次级面板）校验；
 * 边框不适用 4.5 口径，按非文字可见度校验（暗色对底色 ≥2.5、对面板 ≥2.0）；
 * 暗色面板相对底色要有肉眼可辨的层次（面板 ≥1.25、次级面板 ≥1.55、两级之间 ≥1.15）。
 */
class BrandPaletteContrastTest {

    // ---- WCAG 相对亮度与对比度 ----

    private fun srgbChannel(v: Int): Double {
        val c = v / 255.0
        return if (c <= 0.03928) c / 12.92 else ((c + 0.055) / 1.055).pow(2.4)
    }

    private fun relativeLuminance(argb: Int): Double {
        val r = srgbChannel((argb shr 16) and 0xFF)
        val g = srgbChannel((argb shr 8) and 0xFF)
        val b = srgbChannel(argb and 0xFF)
        return 0.2126 * r + 0.7152 * g + 0.0722 * b
    }

    private fun contrastRatio(a: Int, b: Int): Double {
        val la = relativeLuminance(a)
        val lb = relativeLuminance(b)
        val lighter = maxOf(la, lb)
        val darker = minOf(la, lb)
        return (lighter + 0.05) / (darker + 0.05)
    }

    private fun assertAtLeast(foreground: Int, background: Int, min: Double, label: String) {
        val ratio = contrastRatio(foreground, background)
        assertTrue(
            "$label 对比度不足：%.2f < $min".format(ratio),
            ratio >= min,
        )
    }

    // ---- 亮色主题 ----

    @Test
    fun `亮色正文对比度达标`() {
        val p = BrandPalette.light
        assertAtLeast(p.onSurface, p.surfacePanel, 4.5, "正文/面板")
        assertAtLeast(p.onSurface, p.surfacePanelSecondary, 4.5, "正文/次级面板")
        assertAtLeast(p.onSurface, p.surface, 4.5, "正文/应用底色")
    }

    @Test
    fun `亮色次要文字对比度达标`() {
        val p = BrandPalette.light
        assertAtLeast(p.onSurfaceSecondary, p.surfacePanel, 4.5, "次要/面板")
        assertAtLeast(p.onSurfaceSecondary, p.surface, 4.5, "次要/应用底色")
    }

    @Test
    fun `亮色占位与禁用对比度达标`() {
        val p = BrandPalette.light
        assertAtLeast(p.placeholder, p.surfacePanel, 3.0, "占位/面板")
    }

    @Test
    fun `亮色主色与错误色对比度达标`() {
        val p = BrandPalette.light
        // 主色兼作文字色（链接、选中态、聚焦描边标签）
        assertAtLeast(p.primary, p.surface, 4.5, "主色/应用底色")
        assertAtLeast(p.primary, p.surfacePanel, 4.5, "主色/面板")
        // 错误色兼作文字色（表单错误、行内错误提示），三种底色都要达标
        assertAtLeast(p.danger, p.surfacePanel, 4.5, "错误/面板")
        assertAtLeast(p.danger, p.surfacePanelSecondary, 4.5, "错误/次级面板")
        assertAtLeast(p.danger, p.surface, 4.5, "错误/应用底色")
    }

    // ---- 暗色主题 ----

    @Test
    fun `暗色正文对比度达标`() {
        val p = BrandPalette.dark
        assertAtLeast(p.onSurface, p.surfacePanel, 4.5, "正文/面板")
        assertAtLeast(p.onSurface, p.surfacePanelSecondary, 4.5, "正文/次级面板")
        assertAtLeast(p.onSurface, p.surface, 4.5, "正文/应用底色")
    }

    @Test
    fun `暗色次要文字对比度达标`() {
        val p = BrandPalette.dark
        assertAtLeast(p.onSurfaceSecondary, p.surfacePanel, 4.5, "次要/面板")
        assertAtLeast(p.onSurfaceSecondary, p.surfacePanelSecondary, 4.5, "次要/次级面板")
        assertAtLeast(p.onSurfaceSecondary, p.surface, 4.5, "次要/应用底色")
    }

    @Test
    fun `暗色占位与禁用对比度达标`() {
        val p = BrandPalette.dark
        assertAtLeast(p.placeholder, p.surfacePanel, 3.0, "占位/面板")
    }

    @Test
    fun `暗色主色与错误色对比度达标`() {
        val p = BrandPalette.dark
        // 暗色主色大量用作文字（链接、TextButton、思考块内链接），可能落在三种底色上
        assertAtLeast(p.primary, p.surface, 4.5, "主色/应用底色")
        assertAtLeast(p.primary, p.surfacePanel, 4.5, "主色/面板")
        assertAtLeast(p.primary, p.surfacePanelSecondary, 4.5, "主色/次级面板")
        assertAtLeast(p.danger, p.surface, 4.5, "错误/应用底色")
        assertAtLeast(p.danger, p.surfacePanel, 4.5, "错误/面板")
        assertAtLeast(p.danger, p.surfacePanelSecondary, 4.5, "错误/次级面板")
    }

    @Test
    fun `暗色边框可见度达标`() {
        val p = BrandPalette.dark
        // 旧值 #262B36 对底色/面板只有 1.37/1.26，输入框与 Chip 描边肉眼不可见
        assertAtLeast(p.outline, p.surface, 2.5, "边框/应用底色")
        assertAtLeast(p.outline, p.surfacePanel, 2.0, "边框/面板")
    }

    @Test
    fun `暗色面板层次达标`() {
        val p = BrandPalette.dark
        // 卡片/输入区比底色亮一档，弹层/思考块再亮一档（改前分别只有 1.08/1.19/1.10）
        assertAtLeast(p.surfacePanel, p.surface, 1.25, "面板/应用底色")
        assertAtLeast(p.surfacePanelSecondary, p.surface, 1.55, "次级面板/应用底色")
        assertAtLeast(p.surfacePanelSecondary, p.surfacePanel, 1.15, "次级面板/面板")
    }
}
