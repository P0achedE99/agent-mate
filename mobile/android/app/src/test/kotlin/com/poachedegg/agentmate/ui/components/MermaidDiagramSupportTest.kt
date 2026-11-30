package com.poachedegg.agentmate.ui.components

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Mermaid 渲染的宿主侧防线（WebView 本身无法在 JVM 上测，这里覆盖纯函数部分）：
 * 图内指令剥离、渲染 SVG 的白名单重建、回报高度钳制、样式设防与实体预处理。
 * 图源文本来自模型输出，是不可信内容，净化的每条规则在这里都有用例钉住。
 * 注意：净化用例刻意不依赖任何具体 XML 解析器实现（桌面 JDK 的 Xerces 与
 * Android 的 KXmlParser 行为不同，解析器 feature 配置类断言一律不写），
 * Android 运行时的实际表现（WebView 渲染、高度回报）由设备验证。
 */
class MermaidDiagramSupportTest {

    // ---- 图内指令剥离 ----

    @Test
    fun `剥离图首的 init 指令`() {
        val code = "%%{init: {'theme':'dark'}}%%\ngraph TD; A-->B;"
        assertEquals("\ngraph TD; A-->B;", stripMermaidDirectives(code))
    }

    @Test
    fun `指令体里的嵌套大括号一并剥掉`() {
        // 指令以 %% 结束而不是以 } 结束：嵌套 JSON 不能截断
        val code = "%%{init: {'flowchart': {'curve': 'basis'}}}%%graph TD;"
        assertEquals("graph TD;", stripMermaidDirectives(code))
    }

    @Test
    fun `多条指令全部剥掉`() {
        val code = "%%{init: {}}%%a\n%%{config: {}}%%b"
        assertEquals("a\nb", stripMermaidDirectives(code))
    }

    @Test
    fun `普通注释行保留`() {
        val code = "%% 这是注释\ngraph TD; A-->B;"
        assertEquals(code, stripMermaidDirectives(code))
    }

    @Test
    fun `未闭合的指令残段原样保留由渲染失败兜底`() {
        val code = "%%{init: {'theme':'dark'}"
        assertEquals(code, stripMermaidDirectives(code))
    }

    // ---- SVG 白名单重建 ----

    @Test
    fun `良性svg结构原样保留`() {
        val svg = "<svg xmlns=\"http://www.w3.org/2000/svg\" id=\"m1\" viewBox=\"0 0 10 10\">" +
            "<style>#m1 .node rect { fill: red; }</style>" +
            "<g class=\"node\"><rect x=\"1\" y=\"1\" width=\"8\" height=\"8\" fill=\"#fff\"/>" +
            "<text x=\"5\" y=\"5\">你好</text></g></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertTrue("根元素保留", clean.startsWith("<svg"))
        assertTrue("几何属性保留", clean.contains("width=\"8\""))
        assertTrue("文字内容保留", clean.contains("你好"))
        assertTrue("class 保留", clean.contains("class=\"node\""))
        assertTrue("viewBox 保留", clean.contains("viewBox=\"0 0 10 10\""))
    }

    @Test
    fun `脚本与外框元素连子树删除`() {
        val svg = "<svg><script>alert(1)</script>" +
            "<foreignObject><div>html 标签</div></foreignObject>" +
            "<iframe src=\"https://evil.example\"></iframe>" +
            "<rect width='1' height='1'/></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertFalse(clean.contains("script"))
        assertFalse("脚本内容不保留", clean.contains("alert"))
        assertFalse(clean.contains("foreignObject"))
        assertFalse("外框 HTML 不保留", clean.contains("div"))
        assertFalse(clean.contains("iframe"))
        assertTrue(clean.contains("rect"))
    }

    @Test
    fun `a 元素解包保留文字`() {
        val svg = "<svg><a href=\"https://evil.example\"><text>点我</text></a></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertFalse("链接元素不保留", clean.contains("<a"))
        assertFalse("外链地址不保留", clean.contains("evil.example"))
        assertTrue("链接里的文字保留", clean.contains("点我"))
    }

    @Test
    fun `事件属性全部剥掉`() {
        val svg = "<svg onload=\"evil()\"><rect onclick=\"evil()\" onerror=\"evil()\" " +
            "width=\"1\" height=\"1\"/></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertFalse("on* 属性进不了结果", clean.contains("evil"))
    }

    @Test
    fun `外链属性剥掉而片段引用保留`() {
        val svg = "<svg xmlns:xlink=\"http://www.w3.org/1999/xlink\">" +
            "<use xlink:href=\"#m1\"/>" +
            "<rect href=\"https://evil.example\" width=\"1\" height=\"1\"/>" +
            "<textPath href=\"#p\"><tspan>路径文字</tspan></textPath></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertTrue("片段引用保留", clean.contains("xlink:href=\"#m1\""))
        assertTrue(clean.contains("href=\"#p\""))
        assertFalse("外链地址不保留", clean.contains("evil.example"))
    }

    @Test
    fun `image 元素只允许 data 内嵌图`() {
        val svg = "<svg xmlns:xlink=\"http://www.w3.org/1999/xlink\">" +
            "<image xlink:href=\"data:image/png;base64,iVBOR\" width=\"2\" height=\"2\"/>" +
            "<image xlink:href=\"https://evil.example/x.png\" width=\"2\" height=\"2\"/></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertTrue("data 图保留", clean.contains("data:image/png;base64"))
        assertFalse("外链 image 整元素删除", clean.contains("evil.example"))
    }

    @Test
    fun `image 的 data URI 只放行位图类型`() {
        // svg 类型的 data URI 能内嵌脚本与外框元素：按外链处理，整个 <image> 元素删除
        val svgImage = sanitizeMermaidSvg("<svg><image href=\"data:image/svg+xml;base64,PHN2Zy8+\"/></svg>")!!
        assertFalse("svg data 图整元素删除", svgImage.contains("image"))
        val svgScript = sanitizeMermaidSvg("<svg><image href=\"data:application/javascript;base64,YWxlcnQoMSk=\"/></svg>")!!
        assertFalse("非 image 类型 data URI 整元素删除", svgScript.contains("image"))
        val bitmap = sanitizeMermaidSvg("<svg><image href=\"data:image/webp;base64,UklGRg==\"/></svg>")!!
        assertTrue("webp 位图放行", bitmap.contains("data:image/webp"))
    }

    @Test
    fun `解析失败或根元素不是svg按失败处理`() {
        assertNull("标签不闭合", sanitizeMermaidSvg("<svg><g></svg>"))
        assertNull("根不是 svg", sanitizeMermaidSvg("<html><body>x</body></html>"))
        assertNull("空内容", sanitizeMermaidSvg(""))
    }

    @Test
    fun `DOCTYPE 与实体注入被拒绝`() {
        // 拒绝发生在解析前的文本预检，不依赖任何具体解析器实现的 feature 支持
        // （Android 的 KXmlParser 不支持 setFeature/XInclude，这条用例两端都成立）
        val xxe = "<?xml version=\"1.0\"?>" +
            "<!DOCTYPE svg [<!ENTITY xxe SYSTEM \"file:///etc/passwd\">]>" +
            "<svg><text>&xxe;</text></svg>"
        assertNull("禁 DTD：实体注入按净化失败处理", sanitizeMermaidSvg(xxe))
    }

    @Test
    fun `含 DOCTYPE 或 ENTITY 的输入直接被文本预检拒绝`() {
        assertNull("纯 DOCTYPE 声明拒绝", sanitizeMermaidSvg("<!DOCTYPE svg><svg><text>x</text></svg>"))
        assertNull("小写变体拒绝", sanitizeMermaidSvg("<!doctype html><svg/>"))
        assertNull("实体声明拒绝", sanitizeMermaidSvg("<svg><!ENTITY a \"b\"><text>&a;</text></svg>"))
        assertNull("CDATA 里的 DTD 字样按失败处理（宁可错杀）", sanitizeMermaidSvg("<svg><![CDATA[<!ENTITY a \"b\">]]></svg>"))
        // 转义过的文字不算声明：合法内容不误伤
        assertEquals(
            "转义文字保留",
            "<svg><text>&lt;!DOCTYPE</text></svg>",
            sanitizeMermaidSvg("<svg><text>&lt;!DOCTYPE</text></svg>"),
        )
    }

    @Test
    fun `HTML 具名实体预处理成 Unicode 不再导致解析失败`() {
        // mermaid 9.4.3 按 HTML 序列化输出，&nbsp; 等不是 XML 实体，直接解析会失败
        val clean = sanitizeMermaidSvg("<svg><text>a&nbsp;b&mdash;&hellip;&middot;c</text></svg>")!!
        assertTrue("nbsp 保留为不间断空格", clean.contains("a\u00A0b"))
        assertTrue("mdash 保留", clean.contains("\u2014"))
        assertTrue("hellip 保留", clean.contains("\u2026"))
        assertTrue("middot 保留", clean.contains("\u00B7"))
        // XML 预定义实体不在替换表里：转义结构保持完好
        val amp = sanitizeMermaidSvg("<svg><text>a&amp;b</text></svg>")!!
        assertTrue("amp 转义保留", amp.contains("a&amp;b"))
    }

    // ---- 样式设防（url / @import / expression） ----

    @Test
    fun `样式文本里的外链构造剥掉`() {
        val svg = "<svg><style>#a rect { fill: url(https://evil.example/x.png); }" +
            "@import 'https://evil.example/x.css';</style>" +
            "<rect width=\"1\" height=\"1\"/></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertFalse("url( 外链剥掉", clean.contains("evil.example"))
        assertFalse("@import 剥掉", clean.contains("@import"))
        assertTrue("正常声明保留", clean.contains("#a rect"))
    }

    @Test
    fun `style 属性里的 expression 剥掉`() {
        val svg = "<svg><rect width=\"1\" height=\"1\" " +
            "style=\"fill: red; width: expression(alert(1))\"/></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertFalse("expression 剥掉", clean.contains("expression"))
        assertFalse("脚本内容剥掉", clean.contains("alert"))
        assertTrue("正常声明保留", clean.contains("fill: red"))
    }

    @Test
    fun `被空白或注释拆开的危险构造剥掉`() {
        val svg = "<svg><style>a { fill: u r l( https://evil.example/x.png ); }" +
            "b { stroke: ur/**/l( #fff ) } c { fill: URL ( #123 ) }</style></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertFalse("空白拆开的 url 剥掉", clean.contains("evil.example"))
        assertFalse("注释拆开的 url 剥掉", clean.contains("/**/"))
        assertFalse("大写与空白变体剥掉", clean.contains("URL"))
    }

    @Test
    fun `白名单补充 mermaid 实际输出的属性`() {
        val svg = "<svg><text xml:space=\"preserve\">a  b</text>" +
            "<path d=\"M0 0L1 1\" fill-rule=\"evenodd\" transform-origin=\"center\"/></svg>"
        val clean = sanitizeMermaidSvg(svg)!!
        assertTrue("xml:space 保留（否则连续空格折叠）", clean.contains("xml:space=\"preserve\""))
        assertTrue("fill-rule 保留", clean.contains("fill-rule=\"evenodd\""))
        assertTrue("transform-origin 保留", clean.contains("transform-origin=\"center\""))
    }

    // ---- 高度钳制 ----

    @Test
    fun `高度回报钳制在合理范围`() {
        assertEquals("正常回报按密度换算", 300, clampMermaidHeightPx(150, 2f, 2000))
        assertEquals("零与负数压到下界", 1, clampMermaidHeightPx(0, 2f, 2000))
        assertEquals(1, clampMermaidHeightPx(-5, 2f, 2000))
        assertEquals("异常大的回报截到 4 倍屏高", 8000, clampMermaidHeightPx(Int.MAX_VALUE, 2f, 2000))
        assertEquals("恰好等于上限时不放大", 8000, clampMermaidHeightPx(10_000, 2f, 2000))
    }
}
