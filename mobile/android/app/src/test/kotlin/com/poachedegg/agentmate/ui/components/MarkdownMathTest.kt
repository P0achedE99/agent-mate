package com.poachedegg.agentmate.ui.components

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 公式识别口径：与网站端（web/client/src/lib/chat/markdown.ts）的规则一致，
 * 移动端另有两条从严差异——转义 `\$` 不当公式起点、行内 `$$...$$` 也按公式处理。
 * 价格类文本（「100$ 到 200$」）靠「内容首尾不得是空白」这条挡住。
 */
class MarkdownMathTest {

    // ---- 行内公式 ----

    @Test
    fun `行内公式识别出源文本`() {
        val spans = extractInlineMath("质能方程 \$E=mc^2\$ 很有名")
        assertEquals(1, spans.size)
        assertEquals("E=mc^2", spans[0].formula)
        assertEquals(false, spans[0].display)
    }

    @Test
    fun `多个行内公式互不重叠`() {
        val spans = extractInlineMath("\$a\$ 加 \$b\$")
        assertEquals(listOf("a", "b"), spans.map { it.formula })
    }

    @Test
    fun `价格写法不误伤`() {
        // 内容首尾带空白：与网站端一致地拒绝
        assertEquals(0, extractInlineMath("100\$ 到 200\$").size)
        assertEquals(0, extractInlineMath("价格 \$5 到 \$10 元").size)
        // 转义过的美元：移动端从严，不认公式
        assertEquals(0, extractInlineMath("\\\$100 与 \\\$200").size)
    }

    @Test
    fun `中文不留空格的价格会误判成公式（与网站端共同的已知问题）`() {
        // 「共$100，现$80」的内容首尾都不是空白，通过了校验——这是与网站端
        // 一致的已知口径问题，刻意不改（要改需两端一起改）。此用例固化现状，
        // 若某天两端同步修正口径，应同时更新本用例与网站端
        val spans = extractInlineMath("共\$100，现\$80")
        assertEquals(1, spans.size)
        assertEquals("100，现", spans[0].formula)
    }

    @Test
    fun `空白或空内容不识别`() {
        assertEquals(0, extractInlineMath("\$ \$").size)
        assertEquals(0, extractInlineMath("\$  \$").size)
    }

    @Test
    fun `行内公式不跨行`() {
        assertEquals(0, extractInlineMath("\$a\nb\$").size)
    }

    @Test
    fun `未闭合的美元符按普通文本`() {
        assertEquals(0, extractInlineMath("只要 \$5 就卖").size)
    }

    @Test
    fun `行内块级定界符识别为展示型`() {
        val spans = extractInlineMath("看 \$\$a+b\$\$ 就明白")
        assertEquals(1, spans.size)
        assertEquals("a+b", spans[0].formula)
        assertTrue(spans[0].display)
    }

    @Test
    fun `公式内容里的转义保留`() {
        // LaTeX 内容里的 \$ 转义不终止公式扫描
        val spans = extractInlineMath("\$a\\\$b\$")
        assertEquals("a\\\$b", spans[0].formula)
    }

    // ---- 块级公式 ----

    @Test
    fun `同行闭合的块级公式`() {
        val scan = parseMathBlock("x = y\$\$", emptyList())
        assertEquals("x = y", scan?.latex)
        assertEquals(0, scan?.consumedLines)
        assertEquals("", scan?.tail)
    }

    @Test
    fun `多行块级公式取到闭栏行`() {
        // tail 只指闭栏行内 $$ 之后的剩余文字；「后续」是闭栏行的下一行，由块解析继续处理
        val scan = parseMathBlock("", listOf("\\frac{1}{2}", "  \$\$", "后续"))
        assertEquals("\\frac{1}{2}", scan?.latex)
        assertEquals(2, scan?.consumedLines)
        assertEquals("", scan?.tail)
    }

    @Test
    fun `闭栏行内剩余文字进 tail`() {
        val scan = parseMathBlock("", listOf("a+b", "\$\$ 备注"))
        assertEquals("a+b", scan?.latex)
        assertEquals("备注", scan?.tail)
    }

    @Test
    fun `未闭合的块级公式返回 null`() {
        assertNull(parseMathBlock("x =", listOf("y", "z")))
    }

    // ---- mermaid 围栏 ----

    @Test
    fun `mermaid 语言标记大小写不敏感`() {
        assertTrue(isMermaidLanguage("mermaid"))
        assertTrue(isMermaidLanguage("Mermaid"))
        assertTrue(!isMermaidLanguage("kotlin"))
    }

    // ---- 与块解析的协同 ----

    @Test
    fun `块级公式解析为独立的块`() {
        val blocks = parseBlocks("\$\$\n\\frac{1}{2}\n\$\$")
        val math = blocks.filterIsInstance<MathBlock>().single()
        assertEquals("\\frac{1}{2}", math.latex)
    }

    @Test
    fun `闭栏行剩余文字保留为段落`() {
        val blocks = parseBlocks("\$\$\na+b\n\$\$ 以上")
        assertEquals(2, blocks.size)
        assertEquals("a+b", (blocks[0] as MathBlock).latex)
        assertEquals("以上", (blocks[1] as Paragraph).text)
    }

    @Test
    fun `未闭合的起栏行按段落渲染`() {
        val blocks = parseBlocks("\$\$x = y")
        assertTrue(blocks.single() is Paragraph)
    }

    @Test
    fun `代码块里的美元符保持原样`() {
        val code = parseBlocks("```\n成本 \$x\$ 与 \$\$y\$\$\n```").filterIsInstance<CodeBlock>().single()
        assertEquals("成本 \$x\$ 与 \$\$y\$\$", code.code)
    }

    @Test
    fun `mermaid 围栏解析为代码块`() {
        val code = parseBlocks("```mermaid\ngraph TD; A-->B;\n```").filterIsInstance<CodeBlock>().single()
        assertEquals("mermaid", code.language)
        assertEquals("graph TD; A-->B;", code.code)
    }
}
