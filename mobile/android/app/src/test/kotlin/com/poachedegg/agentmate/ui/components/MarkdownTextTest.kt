package com.poachedegg.agentmate.ui.components

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 轻量 Markdown 解析口径：嵌套列表保留缩进、有序编号跨段落连续、
 * 表格行列切分、公式与图片语法清洗（不支持也要显示干净）。
 */
class MarkdownTextTest {

    // ---- 列表 ----

    @Test
    fun `嵌套列表保留缩进层级`() {
        val blocks = parseBlocks("- 甲\n  - 乙\n    - 丙")
        val list = blocks.filterIsInstance<ListBlock>().single()
        assertEquals(listOf(0, 1, 2), list.entries.map { it.indentLevel })
        assertTrue(list.entries.none { it.ordered })
    }

    @Test
    fun `段落隔断后有序列表编号不重排`() {
        val blocks = parseBlocks("1. 一\n2. 二\n\n中间还有一段\n\n3. 三")
        val lists = blocks.filterIsInstance<ListBlock>()
        assertEquals(2, lists.size)
        assertTrue(lists[1].entries[0].ordered)
        assertEquals(3, lists[1].entries[0].number)
    }

    @Test
    fun `有序条目保留显式编号`() {
        val blocks = parseBlocks("2) 直接从二开始\n3. 接着三")
        val list = blocks.filterIsInstance<ListBlock>().single()
        assertEquals(listOf(2, 3), list.entries.map { it.number })
    }

    // ---- 公式与图片清洗 ----

    @Test
    fun `图片语法只留替代文字`() {
        assertEquals("一只猫", sanitizeUnsupported("![一只猫](https://example.com/cat.png)"))
        assertEquals("前图后", sanitizeUnsupported("前![图](https://x/y.png)后"))
        assertEquals("", sanitizeUnsupported("![](https://x/y.png)"))
    }

    @Test
    fun `公式语法不再被清洗`() {
        // 公式改为真渲染，清洗不再剥 $ 定界符
        assertEquals("\$E=mc^2\$", sanitizeUnsupported("\$E=mc^2\$"))
        assertEquals("\$\$a+b\$\$", sanitizeUnsupported("\$\$a+b\$\$"))
    }

    @Test
    fun `普通文本不受清洗影响`() {
        assertEquals("就是普通文本", sanitizeUnsupported("就是普通文本"))
        assertEquals("价格是 5 元", sanitizeUnsupported("价格是 5 元"))
    }

    // ---- 表格 ----

    @Test
    fun `表格行列切分正确`() {
        assertEquals(listOf("列一", "列二", "列三"), splitTableRow("| 列一 | 列二 | 列三 |"))
        assertEquals(listOf("a", "b"), splitTableRow("a | b"))
    }

    // ---- 行内构建（buildInline）：外层标记里的公式与先到先得规则 ----

    @Test
    fun `粗体里的公式渲染为占位而不是带美元符的原文`() {
        val result = buildInline("**\$E=mc^2\$**", androidx.compose.ui.graphics.Color.Black, androidx.compose.ui.text.SpanStyle())
        // 外层星号被粗体片段吃掉，公式以占位兜底文本出现
        assertEquals("E=mc^2", result.annotated.text)
        assertEquals(1, inlineContentIds(result).size)
        assertTrue(result.mathSpans.any { it.formula == "E=mc^2" })
    }

    @Test
    fun `斜体里的公式渲染为占位`() {
        val result = buildInline("*\$a\$*", androidx.compose.ui.graphics.Color.Black, androidx.compose.ui.text.SpanStyle())
        assertEquals("a", result.annotated.text)
        assertEquals(1, inlineContentIds(result).size)
    }

    @Test
    fun `粗体公式与前后文字共存`() {
        val result = buildInline("**粗 \$x\$ 细**", androidx.compose.ui.graphics.Color.Black, androidx.compose.ui.text.SpanStyle())
        assertEquals("粗 x 细", result.annotated.text)
        assertEquals(1, inlineContentIds(result).size)
    }

    @Test
    fun `链接文字里的公式渲染为占位且链接区间登记`() {
        val result = buildInline("[看 \$a+b\$ 图](https://x.y)", androidx.compose.ui.graphics.Color.Black, androidx.compose.ui.text.SpanStyle())
        assertEquals("看 a+b 图", result.annotated.text)
        assertEquals(1, inlineContentIds(result).size)
        // 公式占位把链接文字切成两段，各自登记一个区间，指向同一个网址
        assertEquals(listOf("https://x.y", "https://x.y"), result.links.map { it.url })
        assertEquals("落在文字段可解析出网址", "https://x.y", resolveLinkAt(result.links, 0))
        assertEquals("后半段同样可解析", "https://x.y", resolveLinkAt(result.links, result.annotated.text.length - 1))
    }

    @Test
    fun `先到先得——行内代码整体吃掉其中的美元符`() {
        val result = buildInline("`\$a\$`", androidx.compose.ui.graphics.Color.Black, androidx.compose.ui.text.SpanStyle())
        // 代码片段起点更早，公式让位：没有占位，内容按代码原样显示
        assertEquals("\$a\$", result.annotated.text)
        assertEquals(0, inlineContentIds(result).size)
    }

    @Test
    fun `先到先得——相邻的粗体公式与行内代码各按各的规则处理`() {
        val result = buildInline("**\$a\$** `\$b\$`", androidx.compose.ui.graphics.Color.Black, androidx.compose.ui.text.SpanStyle())
        assertEquals("只有粗体里的公式出占位", 1, inlineContentIds(result).size)
        // 粗体与代码之间的源文本空格原样保留
        assertEquals("a \$b\$", result.annotated.text)
    }

    @Test
    fun `裸链接保留完整网址并登记区间`() {
        val result = buildInline("https://example.com/a", androidx.compose.ui.graphics.Color.Black, androidx.compose.ui.text.SpanStyle())
        assertEquals("裸链接文字不再被吞掉", "https://example.com/a", result.annotated.text)
        assertEquals(1, result.links.size)
        assertEquals("https://example.com/a", result.links[0].url)
        assertEquals("区间内落点解析出网址", "https://example.com/a", resolveLinkAt(result.links, 10))
        assertNull(resolveLinkAt(result.links, -1))
        assertNull("区间外落点没有链接", resolveLinkAt(result.links, 100))
    }

    // ---- 裸链接边界（候选精修 resolveBareUrlLength） ----

    @Test
    fun `配对括号里的裸链接不被截断`() {
        val result = buildInline(
            "见 https://en.wikipedia.org/wiki/Foo_(bar) 末尾",
            androidx.compose.ui.graphics.Color.Black,
            androidx.compose.ui.text.SpanStyle(),
        )
        assertEquals("括号内配对的 (bar) 保留", "https://en.wikipedia.org/wiki/Foo_(bar)", result.links.single().url)
        assertEquals("完整文本保留", "见 https://en.wikipedia.org/wiki/Foo_(bar) 末尾", result.annotated.text)
    }

    @Test
    fun `括号包住的裸链接右括号不进网址`() {
        // 顶层未配对的右括号是包裹符号，不是网址的一部分
        val result = buildInline(
            "(see https://example.com/a)",
            androidx.compose.ui.graphics.Color.Black,
            androidx.compose.ui.text.SpanStyle(),
        )
        assertEquals("https://example.com/a", result.links.single().url)
        assertEquals("(see https://example.com/a)", result.annotated.text)
    }

    @Test
    fun `中文标点与后文不算进裸链接`() {
        val result = buildInline(
            "详见https://example.com/a。完毕",
            androidx.compose.ui.graphics.Color.Black,
            androidx.compose.ui.text.SpanStyle(),
        )
        assertEquals("句号不进网址", "https://example.com/a", result.links.single().url)
        assertEquals("中文标点与后文留在链接之外", "详见https://example.com/a。完毕", result.annotated.text)
        assertNull("句号后的落点不是链接", resolveLinkAt(result.links, result.annotated.text.length - 1))
    }

    @Test
    fun `结尾句点不算进裸链接`() {
        val result = buildInline(
            "访问 https://example.com.",
            androidx.compose.ui.graphics.Color.Black,
            androidx.compose.ui.text.SpanStyle(),
        )
        assertEquals("句尾句点收进普通文本", "https://example.com", result.links.single().url)
        assertEquals("文本不丢字", "访问 https://example.com.", result.annotated.text)
    }

    @Test
    fun `加粗里的裸链接也登记可点区间`() {
        val result = buildInline(
            "**https://example.com**",
            androidx.compose.ui.graphics.Color.Black,
            androidx.compose.ui.text.SpanStyle(),
        )
        assertEquals("外层星号被粗体吃掉", "https://example.com", result.annotated.text)
        assertEquals("粗体内链接登记", "https://example.com", result.links.single().url)
        assertEquals("https://example.com", resolveLinkAt(result.links, 3))
    }
}

/** 收集 AnnotatedString 里全部公式占位符的 id（foundation 的 inlineContent 注解） */
private fun inlineContentIds(result: InlineBuildResult): List<String> =
    result.annotated.getStringAnnotations("androidx.compose.foundation.text.inlineContent", 0, result.annotated.length)
        .map { it.item }
