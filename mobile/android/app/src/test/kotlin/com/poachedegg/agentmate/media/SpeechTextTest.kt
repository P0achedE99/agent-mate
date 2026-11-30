package com.poachedegg.agentmate.media

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/**
 * 朗读文本切分（G4）：中英终止标点与换行断句、小数/缩写不误切、
 * 围栏代码块整块跳过（含跨增量）、表格行与图片/链接修饰剥离、超长硬切、
 * 流式 Feeder 与 flush 的口径。
 */
class SpeechTextTest {

    @Test
    fun `中文终止标点断句`() {
        val sentences = SpeechText.splitIntoSentences("第一句。第二句！第三句；第四句？完了")
        assertEquals(listOf("第一句。", "第二句！", "第三句；", "第四句？", "完了"), sentences)
    }

    @Test
    fun `英文句点只在词边界断句`() {
        assertEquals(
            listOf("Third sentence.", "Another one?"),
            SpeechText.splitIntoSentences("Third sentence. Another one?"),
        )
    }

    @Test
    fun `小数与缩写不误切`() {
        assertEquals(
            listOf("圆周率是 3.14159，例如 e.g. 这样。"),
            SpeechText.splitIntoSentences("圆周率是 3.14159，例如 e.g. 这样。"),
        )
    }

    @Test
    fun `换行断句且空行被丢弃`() {
        assertEquals(
            listOf("第一段", "第二段"),
            SpeechText.splitIntoSentences("第一段\n\n第二段\n"),
        )
    }

    @Test
    fun `围栏代码块整块跳过`() {
        val text = """
            看这个例子：
            ```kotlin
            val x = 1
            println(x)
            ```
            完了吗？完了吧
        """.trimIndent()
        assertEquals(listOf("看这个例子：", "完了吗？", "完了吧"), SpeechText.splitIntoSentences(text))
    }

    @Test
    fun `未闭合的围栏在整段切分时被丢弃`() {
        assertEquals(
            listOf("开头。"),
            SpeechText.splitIntoSentences("开头。\n```python\nprint('没闭合')"),
        )
    }

    @Test
    fun `围栏跨增量喂入不泄漏代码内容`() {
        val feeder = SpeechText.Feeder()
        assertEquals(listOf("开头。"), feeder.feed("开头。```kotlin\nval "))
        assertEquals(emptyList<String>(), feeder.feed("x = 1\n"))
        assertEquals(listOf("后续。"), feeder.feed("```\n后续。"))
        assertEquals(emptyList<String>(), feeder.flush())
    }

    @Test
    fun `句子跨增量喂入按终止标点吐出`() {
        val feeder = SpeechText.Feeder()
        assertEquals(emptyList<String>(), feeder.feed("第一"))
        assertEquals(listOf("第一句。"), feeder.feed("句。第二"))
        assertEquals(listOf("第二句！"), feeder.feed("句！"))
        assertEquals(emptyList<String>(), feeder.flush())
    }

    @Test
    fun `表格行与分隔行不朗读`() {
        val text = """
            结论如下：
            | 名称 | 数量 |
            |---|---|
            | 甲 | 1 |
            正文继续。
        """.trimIndent()
        assertEquals(listOf("结论如下：", "正文继续。"), SpeechText.splitIntoSentences(text))
    }

    @Test
    fun `图片与链接剥离修饰只读正文`() {
        assertEquals(
            listOf("看文档和。"),
            SpeechText.splitIntoSentences("看[文档](https://x.example/a)和![图](https://y.example/b.png)。"),
        )
    }

    @Test
    fun `行首 Markdown 记号剥离`() {
        assertEquals(
            listOf("标题文字", "列表项一", "数字项"),
            SpeechText.splitIntoSentences("## 标题文字\n- 列表项一\n1. 数字项"),
        )
    }

    @Test
    fun `超长句硬切保证低延迟`() {
        val long = "字".repeat(SpeechText.MAX_SENTENCE_CHARS * 3)
        val sentences = SpeechText.splitIntoSentences(long)
        assertEquals(3, sentences.size)
        sentences.forEach { assertEquals(SpeechText.MAX_SENTENCE_CHARS, it.length) }
    }

    @Test
    fun `只剩符号的残句被丢弃`() {
        assertEquals(emptyList<String>(), SpeechText.splitIntoSentences("。。。！？***"))
    }

    @Test
    fun `行内代码保留文字`() {
        assertEquals(
            listOf("用 val 声明变量。"),
            SpeechText.splitIntoSentences("用 `val` 声明变量。"),
        )
    }

    @Test
    fun `引用标记不朗读`() {
        // 知识库 / 附件 / 联网检索留下的 [数字] 标记（句末、句中、连续多个）
        assertEquals("结论如下。", SpeechText.cleanForSpeech("结论如下。[1]"))
        assertEquals("根据资料，天气晴。", SpeechText.cleanForSpeech("根据资料[1]，天气晴。"))
        assertEquals(
            listOf("结论如下。"),
            SpeechText.splitIntoSentences("结论如下。[1][2][3]"),
        )
    }

    @Test
    fun `清理纯符号行返回空`() {
        assertNull(SpeechText.cleanForSpeech("|---|---|"))
        assertNull(SpeechText.cleanForSpeech("。。。"))
        assertEquals("普通句子", SpeechText.cleanForSpeech("  普通句子 "))
    }
}
