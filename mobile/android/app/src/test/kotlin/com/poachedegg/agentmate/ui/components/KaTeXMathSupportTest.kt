package com.poachedegg.agentmate.ui.components

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * KaTeX 离屏渲染的宿主侧纯函数：颜色/字号/尺寸换算、桥回传的合法性校验、
 * 下发脚本的组装。WebView 与 KaTeX 本身无法在 JVM 上测，真机渲染效果由设备
 * 冒烟验证（含 R8 混淆后的 releaseSmoke 包）。
 */
class KaTeXMathSupportTest {

    // ---- 颜色换算 ----

    @Test
    fun `不透明颜色走 RRGGBB 形式`() {
        assertEquals("#1A2B3C", mathColorCss(0xFF1A2B3C.toInt()))
        assertEquals("#000000", mathColorCss(0xFF000000.toInt()))
        assertEquals("#FFFFFF", mathColorCss(0xFFFFFFFF.toInt()))
    }

    @Test
    fun `带透明度的颜色走 RRGGBBAA 形式`() {
        // CSS 十六进制透明度在末尾，与 ARGB 的开头相反
        assertEquals("#1A2B3C80", mathColorCss(0x801A2B3C.toInt()))
        assertEquals("#00000001", mathColorCss(0x01000000))
    }

    // ---- 字号换算 ----

    @Test
    fun `位图字号按设备密度换算成 css 字号`() {
        assertEquals(31.923f, katexFontCssPx(83, 2.6f), 0.01f)
        assertEquals(0f, katexFontCssPx(0, 2.6f), 0f)
    }

    @Test
    fun `密度异常时换算结果为零让渲染失败兜底`() {
        assertEquals(0f, katexFontCssPx(83, 0f), 0f)
        assertEquals(0f, katexFontCssPx(83, -1f), 0f)
    }

    // ---- 截图尺寸换算 ----

    @Test
    fun `css 尺寸向上取整换算物理像素`() {
        assertEquals(26, captureSizePx(10, 2.6f))
        assertEquals(8, captureSizePx(3, 2.6f)) // 7.8 向上取整
        assertEquals(0, captureSizePx(0, 2.6f))
    }

    // ---- 桥回传校验 ----

    @Test
    fun `合法量测宽高放行`() {
        assertTrue(isPlausibleMeasuredSize(1, 1))
        assertTrue(isPlausibleMeasuredSize(120, 40))
        assertTrue(isPlausibleMeasuredSize(KaTeXMathRenderer.MAX_MEASURED_CSS, 1))
    }

    @Test
    fun `零值负值与超界量测拒绝`() {
        // JS 侧 NaN 经桥转换可能落成 0 或负数，一律按渲染失败处理
        assertFalse(isPlausibleMeasuredSize(0, 10))
        assertFalse(isPlausibleMeasuredSize(10, 0))
        assertFalse(isPlausibleMeasuredSize(-5, 10))
        assertFalse(isPlausibleMeasuredSize(10, -5))
        assertFalse(isPlausibleMeasuredSize(KaTeXMathRenderer.MAX_MEASURED_CSS + 1, 10))
    }

    // ---- 渲染脚本组装 ----

    @Test
    fun `脚本包含 token 与转义后的公式`() {
        val script = buildRenderScript(7, "E=mc^2", false, "#1A2B3C", 31.923f)
        assertTrue(script.startsWith("try { window.renderMath(7, "))
        assertTrue(script.contains("\"E=mc^2\""))
        assertTrue(script.contains("false"))
        assertTrue(script.contains("\"#1A2B3C\""))
        assertTrue(script.contains("31.923"))
        assertTrue(script.endsWith("catch (e) { window.AmBridge && window.AmBridge.onError(7, String(e)) }"))
    }

    @Test
    fun `公式内容经 JSON 转义不破坏脚本结构`() {
        // 反斜杠与引号是 LaTeX 常见字符，转义错误会注入脚本或改写语义
        val script = buildRenderScript(1, "\\frac{1}{2}", true, "#FFFFFF", 12f)
        assertTrue(script.contains("\"\\\\frac{1}{2}\""))
        assertTrue(script.contains(", true, "))
        // 引号后紧跟单反斜杠的原样形式不得出现（开头引号 + \\ 才是正确的转义形态；
        // 引号 + 单 \\frac 意味着 JSON 转义没做，会改写脚本语义）
        assertFalse(script.contains("\"\\frac"))
    }

    // ---- JSON 字面量转义 ----

    @Test
    fun `jsonQuote 处理反斜杠与引号`() {
        assertEquals("\"a\\\\b\"", jsonQuote("a\\b"))
        assertEquals("\"say \\\"hi\\\"\"", jsonQuote("say \"hi\""))
    }

    @Test
    fun `jsonQuote 处理控制字符`() {
        assertEquals("\"a\\nb\"", jsonQuote("a\nb"))
        assertEquals("\"a\\tb\"", jsonQuote("a\tb"))
        assertEquals("\"a\\r\\nb\"", jsonQuote("a\r\nb"))
        // 其余控制字符转成 \\uXXXX 大写十六进制
        assertEquals("\"\\u0001\"", jsonQuote("\u0001"))
    }

    @Test
    fun `jsonQuote 保留中文与普通字符`() {
        assertEquals("\"质能方程\"", jsonQuote("质能方程"))
        assertEquals("\"\"", jsonQuote(""))
    }

    // ---- 位图缓存键（display 进键：行内与块级同源文本不得共用位图） ----

    @Test
    fun `展示形态不同的同源文本是不同的缓存键`() {
        val inline = MathRenderKey("a+b", display = false, colorArgb = 0xFF000000.toInt(), sizePx = 83)
        val display = MathRenderKey("a+b", display = true, colorArgb = 0xFF000000.toInt(), sizePx = 83)
        assertFalse(inline == display)
    }
}
