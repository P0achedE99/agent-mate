package com.poachedegg.agentmate.widgets

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 「问智能体」小组件的推荐问题逻辑（纯函数）固化测试：入缓存前的整备
 * （去空白、丢空行、去重、限量 3 条）与缓存线格式的往返 / 容错。
 */
class WidgetSuggestionLogicTest {

    @Test
    fun `推荐问题整备去空白去重限量`() {
        assertEquals(
            listOf("一", "二", "三"),
            selectWidgetSuggestions(listOf(" 一 ", "", "一", "二", "三", "四")),
        )
    }

    @Test
    fun `全部空白时得到空列表`() {
        assertTrue(selectWidgetSuggestions(listOf("  ", "", "\n")).isEmpty())
        assertTrue(selectWidgetSuggestions(emptyList()).isEmpty())
    }

    @Test
    fun `推荐问题线格式往返一致`() {
        val questions = listOf("你好吗", "写一首诗")
        assertEquals(questions, WidgetSuggestionCodec.decode(WidgetSuggestionCodec.encode(questions)))
    }

    @Test
    fun `损坏的线格式回退空列表`() {
        assertTrue(WidgetSuggestionCodec.decode(null).isEmpty())
        assertTrue(WidgetSuggestionCodec.decode("").isEmpty())
        assertTrue(WidgetSuggestionCodec.decode("broken").isEmpty())
    }

    @Test
    fun `编码端就限量不把小组件塞爆`() {
        // 旧数据或手改数据超长也只保留前 3 条
        assertEquals(
            3,
            WidgetSuggestionCodec.decode(WidgetSuggestionCodec.encode(listOf("a", "b", "c", "d"))).size,
        )
    }

    @Test
    fun `按小组件高度决定推荐问题行数`() {
        // 拿不到高度（0 或更小）按保守值 0 处理（首绑定期无尺寸信息，宁缺勿裁）
        assertEquals(0, visibleSuggestionRows(0))
        assertEquals(0, visibleSuggestionRows(-1))
        // 固定开销 104dp、单条步长 36dp（30 胶囊 + 6 间距）：1/2/3 条临界 134/170/206
        assertEquals(0, visibleSuggestionRows(76))
        assertEquals(0, visibleSuggestionRows(110))
        assertEquals(0, visibleSuggestionRows(133))
        assertEquals(1, visibleSuggestionRows(134))
        assertEquals(1, visibleSuggestionRows(169))
        assertEquals(2, visibleSuggestionRows(170))
        assertEquals(2, visibleSuggestionRows(205))
        assertEquals(3, visibleSuggestionRows(206))
        assertEquals(3, visibleSuggestionRows(240))
    }

    @Test
    fun `按小组件宽高选择问智能体排版档位`() {
        // 拿不到尺寸按默认 2×2 处理
        assertEquals(AskAgentTier.COMPACT, askAgentTier(0, 0))
        // 1 行高度一律走矮条（含 2×1 与 4×1，单行放不下竖排推荐问题）
        assertEquals(AskAgentTier.BAR, askAgentTier(150, 72))
        assertEquals(AskAgentTier.BAR, askAgentTier(300, 80))
        // 2×2 走默认档：MuMu（约 135dp 格）2×2 实测 268×222dp，不再误判宽条
        assertEquals(AskAgentTier.COMPACT, askAgentTier(160, 150))
        assertEquals(AskAgentTier.COMPACT, askAgentTier(268, 222))
        // 宽条阈值 300dp：内容区 260dp 才容得下左右分列
        assertEquals(AskAgentTier.WIDE, askAgentTier(300, 105))
        assertEquals(AskAgentTier.COMPACT, askAgentTier(280, 150))
        // 宽条右列只算内边距，140dp 高度可放下 3 条推荐问题
        assertEquals(3, visibleSuggestionRows(140, fixedOverheadDp = ASK_WIDE_FIXED_DP))
    }

    @Test
    fun `矮条标签按宽度显隐`() {
        // 拿不到宽度按显示处理
        assertTrue(askAgentBarShowsLabel(0))
        assertTrue(askAgentBarShowsLabel(-1))
        // 矮条布局固定开销约 116dp，标签「问智能体」约 56dp：宽度 < 172dp 时标签
        // 会被挤成 0dp 或截断，只留「提问」按钮
        assertFalse(askAgentBarShowsLabel(110))
        assertFalse(askAgentBarShowsLabel(149))
        assertFalse(askAgentBarShowsLabel(171))
        assertTrue(askAgentBarShowsLabel(172))
        assertTrue(askAgentBarShowsLabel(270))
    }
}
