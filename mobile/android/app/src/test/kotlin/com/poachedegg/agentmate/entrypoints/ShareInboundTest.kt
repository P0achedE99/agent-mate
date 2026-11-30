package com.poachedegg.agentmate.entrypoints

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 系统分享 → 输入框草稿的换算（四种形态与归一化规则）与进程内暂存流转
 * （暂存 → 带入 → 清空，未登录场景靠同一套暂存跨过登录流程）。
 */
class ShareInboundTest {

    // ---- 换算四形态 ----

    @Test
    fun `纯链接带前后空白时预填链接本身一行`() {
        val draft = buildSharedDraft(null, "  https://example.com/a?b=1&c=2  \n")
        assertEquals("https://example.com/a?b=1&c=2", draft)
    }

    @Test
    fun `标题加正文预填标题换行正文`() {
        val draft = buildSharedDraft("页面标题", "正文内容")
        assertEquals("页面标题\n正文内容", draft)
    }

    @Test
    fun `仅正文预填正文`() {
        val draft = buildSharedDraft(null, "  正文内容  ")
        assertEquals("正文内容", draft)
    }

    @Test
    fun `超长内容截断并保留前4000字`() {
        val long = "啊".repeat(4500)
        val draft = buildSharedDraft(null, long)!!
        assertEquals(MAX_SHARED_DRAFT_LENGTH, draft.length)
        assertEquals(long.take(MAX_SHARED_DRAFT_LENGTH), draft)
    }

    @Test
    fun `纯链接超长时同样截断`() {
        val long = "https://example.com/" + "a".repeat(4500)
        val draft = buildSharedDraft(null, long)!!
        assertEquals(MAX_SHARED_DRAFT_LENGTH, draft.length)
        assertTrue(draft.startsWith("https://example.com/"))
    }

    @Test
    fun `截断不切代理对回退到上一个完整码点`() {
        val text = "x".repeat(MAX_SHARED_DRAFT_LENGTH - 1) + "😀" // 4000 字符 + 2 个代理字符
        assertEquals(MAX_SHARED_DRAFT_LENGTH + 1, text.length)
        val draft = buildSharedDraft(null, text)!!
        // 断点落在高代理上时回退一位，不切出半个字符
        assertEquals(MAX_SHARED_DRAFT_LENGTH - 1, draft.length)
        assertEquals("x".repeat(MAX_SHARED_DRAFT_LENGTH - 1), draft)
    }

    // ---- 归一化与边界 ----

    @Test
    fun `标题与正文皆空时不产生带入内容`() {
        assertNull(buildSharedDraft(null, null))
        assertNull(buildSharedDraft("", "   "))
        assertNull(buildSharedDraft("   ", ""))
    }

    @Test
    fun `标题空白时退化为仅正文`() {
        assertEquals("正文内容", buildSharedDraft("   ", "正文内容"))
    }

    @Test
    fun `正文空白时退化为仅标题`() {
        assertEquals("只有标题", buildSharedDraft("只有标题", ""))
    }

    @Test
    fun `连续空行压成一个`() {
        assertEquals("第一段\n\n第二段", buildSharedDraft(null, "第一段\n\n\n\n第二段"))
    }

    @Test
    fun `只含空白的空行也压成一个`() {
        assertEquals("第一段\n\n第二段", buildSharedDraft(null, "第一段\n   \n\t\n第二段"))
    }

    @Test
    fun `非ASCII空白字符构成的空行也压成一个`() {
        // 全角空格 U+3000 在 Char.isWhitespace 下是空白；\s 在 JVM 上不认它
        assertEquals("第一段\n\n第二段", buildSharedDraft(null, "第一段\n\u3000\n第二段"))
    }

    @Test
    fun `标题与正文相同时按仅正文去重`() {
        assertEquals("同一段文字", buildSharedDraft("同一段文字", "同一段文字"))
    }

    @Test
    fun `带标题的链接不走纯链接分支`() {
        // 浏览器分享常见形态：标题 + 链接正文，保留两行方便智能体分别理解
        assertEquals("Example\nhttps://e.com/x", buildSharedDraft("Example", "https://e.com/x"))
    }

    @Test
    fun `截断发生在空行折叠之后`() {
        // 折叠后恰好 4000（1999 + 2 + 1999）：不再截断
        val half = "x".repeat(1999)
        val draft = buildSharedDraft(null, "$half\n\n\n\n$half")!!
        assertEquals(MAX_SHARED_DRAFT_LENGTH, draft.length)
        assertEquals("$half\n\n$half", draft)
    }

    // ---- 纯链接判定 ----

    @Test
    fun `常见链接形态判定为纯链接`() {
        assertTrue(isPureLink("https://example.com"))
        assertTrue(isPureLink("http://example.com/a/b?x=1#frag"))
        assertTrue(isPureLink("  https://example.com/path  "))
        assertTrue(isPureLink("ftp://files.example.com/pub"))
    }

    @Test
    fun `非纯链接判定为否`() {
        assertFalse(isPureLink("看看这个 https://example.com"))
        assertFalse(isPureLink("example.com/no-scheme"))
        assertFalse(isPureLink("https://example.com 后面还有一句话"))
        assertFalse(isPureLink(""))
    }

    // ---- 暂存流转（未登录时收到的分享同样先进暂存，登录后带入） ----

    @Test
    fun `暂存后带入一次即清空`() {
        val bus = ShareInboundBus()
        assertNull(bus.pending.value)
        bus.post("分享的草稿")
        assertEquals("分享的草稿", bus.pending.value?.draft)
        // 登录成功进入主对话后带入
        assertEquals("分享的草稿", bus.take())
        // 带入后清掉暂存
        assertNull(bus.take())
        assertNull(bus.pending.value)
    }

    @Test
    fun `多个订阅者竞争时只有一个拿到内容`() {
        val bus = ShareInboundBus()
        bus.post("唯一一份")
        assertEquals("唯一一份", bus.take())
        assertNull(bus.take())
    }

    @Test
    fun `内容相同的连续两次分享各触发一次`() {
        val bus = ShareInboundBus()
        bus.post("相同内容")
        bus.post("相同内容")
        assertEquals(2L, bus.pending.value?.seq)
        assertEquals("相同内容", bus.take())
        assertNull(bus.take())
    }

    @Test
    fun `新分享覆盖未消费的旧暂存`() {
        val bus = ShareInboundBus()
        bus.post("旧内容")
        bus.post("新内容")
        assertEquals("新内容", bus.take())
    }

    @Test
    fun `clear直接丢弃未带入的暂存`() {
        val bus = ShareInboundBus()
        bus.post("未带入的内容")
        bus.clear()
        assertNull(bus.take())
        assertNull(bus.pending.value)
    }

    // ---- 与输入框现有草稿的合并（带入不覆盖用户正在输入的内容） ----

    @Test
    fun `原草稿为空时直接带入`() {
        assertEquals("分享内容", mergeSharedDraft("", "分享内容"))
        assertEquals("分享内容", mergeSharedDraft("   ", "分享内容"))
    }

    @Test
    fun `原草稿非空时空一行追加`() {
        assertEquals("正在写的\n\n分享内容", mergeSharedDraft("正在写的", "分享内容"))
    }

    @Test
    fun `合并后总长超限与单条同口径截断`() {
        val current = "旧".repeat(2000)
        val incoming = "新".repeat(3000)
        val merged = mergeSharedDraft(current, incoming)
        assertEquals(MAX_SHARED_DRAFT_LENGTH, merged.length)
        assertEquals(current, merged.take(2000))
        // 接缝处的空行保留在前缀里
        assertEquals("\n\n", merged.substring(2000, 2002))
    }
}
