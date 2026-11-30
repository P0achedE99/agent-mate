package com.poachedegg.agentmate.ui.theme

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** 个性化枚举的存取映射与界面大小缩放叠加（纯 JVM） */
class PersonalizationTest {

    @Test
    fun `界面大小三档系数与小中大档位对应`() {
        assertEquals(0.90f, UiSize.SMALL.fontScaleFactor, 1e-6f)
        assertEquals(1.00f, UiSize.MEDIUM.fontScaleFactor, 1e-6f)
        assertEquals(1.15f, UiSize.LARGE.fontScaleFactor, 1e-6f)
    }

    @Test
    fun `界面大小与系统字体缩放相乘叠加而不是替换`() {
        assertEquals(0.9f, UiSize.combinedFontScale(1.0f, UiSize.SMALL), 1e-4f)
        assertEquals(1.15f, UiSize.combinedFontScale(1.0f, UiSize.LARGE), 1e-4f)
        // 系统「字体大小」调大时照常叠加（1.3 × 1.15）
        assertEquals(1.3f * 1.15f, UiSize.combinedFontScale(1.3f, UiSize.LARGE), 1e-4f)
        // 系统缩放为 1 时三档互不覆盖
        assertEquals(1.0f, UiSize.combinedFontScale(1.0f, UiSize.MEDIUM), 1e-4f)
    }

    @Test
    fun `界面大小档位与系统缩放结果有安全上限`() {
        // 极端系统缩放 + 大档也不会把文字放大到布局崩溃
        assertEquals(2.0f, UiSize.combinedFontScale(2.5f, UiSize.LARGE), 1e-4f)
        // 异常小的系统缩放被抬到下限之上
        assertTrue(UiSize.combinedFontScale(0.1f, UiSize.SMALL) >= 0.5f * 0.9f - 1e-4f)
    }

    @Test
    fun `界面大小 raw 字符串可逆解析且未知值回退中档`() {
        assertEquals(UiSize.SMALL, UiSize.fromRaw("small"))
        assertEquals(UiSize.MEDIUM, UiSize.fromRaw("medium"))
        assertEquals(UiSize.LARGE, UiSize.fromRaw("large"))
        assertEquals(UiSize.MEDIUM, UiSize.fromRaw(null))
        assertEquals(UiSize.MEDIUM, UiSize.fromRaw("huge"))
        assertEquals("small", UiSize.SMALL.raw)
    }

    @Test
    fun `配色方式可逆解析且未知值回退跟随壁纸`() {
        assertEquals(ColorMode.WALLPAPER, ColorMode.resolve("wallpaper", null))
        assertEquals(ColorMode.BRAND, ColorMode.resolve("brand", null))
        assertEquals(ColorMode.CUSTOM, ColorMode.resolve("custom", null))
        assertEquals(ColorMode.WALLPAPER, ColorMode.resolve(null, null))
        assertEquals(ColorMode.WALLPAPER, ColorMode.resolve("bogus", true))
    }

    @Test
    fun `旧动态取色开关迁移到配色方式`() {
        // 存量用户关过动态取色 → 迁到品牌默认；开过（或从未设置）→ 跟随壁纸
        assertEquals(ColorMode.BRAND, ColorMode.resolve(null, false))
        assertEquals(ColorMode.WALLPAPER, ColorMode.resolve(null, true))
    }

    @Test
    fun `预设色板有十二个互不重复的主色`() {
        assertEquals(12, PresetColors.primary.size)
        assertEquals(PresetColors.primary.size, PresetColors.primary.toSet().size)
        // 全部为不透明色
        PresetColors.primary.forEach { assertEquals(0xFF, it ushr 24 and 0xFF) }
    }
}
