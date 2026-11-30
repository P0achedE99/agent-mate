package com.poachedegg.agentmate.ui.stats

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneOffset

/**
 * 统计页纯逻辑单测：UTC+8 日期分桶（跨月 / 跨年 / 零点边界）、统计区间、
 * 热力图分档与周排列、格子尺寸、时段刻度抽稀、连续活跃（含跨空洞）、
 * 最活跃的一天（并列取最近）、占比与数字 / 金额格式化。
 */
class StatsLogicTest {

    /** 用固定时刻构造测试输入（直接给 UTC 时刻，断言按 UTC+8 的日历日） */
    private fun utc(year: Int, month: Int, day: Int, hour: Int, minute: Int = 0): Instant =
        Instant.ofEpochSecond(((LocalDate.of(year, month, day).toEpochDay() * 86400) + hour * 3600 + minute * 60) - 8 * 3600)

    // ---- 日期分桶（UTC+8 日历日） ----

    @Test
    fun `utc8 日期分桶 - 零点边界前后属于不同日历日`() {
        // UTC+8 的 23:59 还是 03-08；一分钟之后（UTC+8 零点整）跨到 03-09
        val before = StatsLogic.utc8DateIso(utc(2026, 3, 8, 23, 59))
        assertEquals("2026-03-08", before)
        val after = StatsLogic.utc8DateIso(Instant.ofEpochSecond(utc(2026, 3, 8, 23, 59).epochSecond + 60))
        assertEquals("2026-03-09", after)
    }

    @Test
    fun `utc8 日期分桶 - 跨月与跨年`() {
        // 2026-03-31T16:00Z = UTC+8 的 2026-04-01T00:00（跨月）
        assertEquals("2026-04-01", StatsLogic.utc8DateIso(utc(2026, 3, 31, 24)))
        // 2025-12-31T16:00Z = UTC+8 的 2026-01-01T00:00（跨年）
        assertEquals("2026-01-01", StatsLogic.utc8DateIso(utc(2025, 12, 31, 24)))
    }

    @Test
    fun `统计区间 - 最近 N 天含今天且跨年归一化`() {
        assertEquals(
            "2026-02-14" to "2026-03-15",
            StatsLogic.windowFor(30, LocalDate.of(2026, 3, 15)),
        )
        // days=1：区间只有今天
        assertEquals(
            "2026-03-15" to "2026-03-15",
            StatsLogic.windowFor(1, LocalDate.of(2026, 3, 15)),
        )
        // 今天 2026-01-05 的最近 7 天跨回 2025 年
        assertEquals(
            "2025-12-30" to "2026-01-05",
            StatsLogic.windowFor(7, LocalDate.of(2026, 1, 5)),
        )
    }

    @Test
    fun `ISO 日期加减整天 - 跨月跨年闰年`() {
        assertEquals("2026-02-01", StatsLogic.addDaysIso("2026-01-31", 1))
        assertEquals("2026-01-01", StatsLogic.addDaysIso("2025-12-31", 1))
        assertEquals("2024-02-29", StatsLogic.addDaysIso("2024-02-28", 1))
        assertEquals("2026-01-31", StatsLogic.addDaysIso("2026-03-01", -29))
    }

    @Test
    fun `星期序与区间天数`() {
        // 2026-03-09 是周一（ISO 序 1）
        assertEquals(1, StatsLogic.isoWeekday("2026-03-09"))
        assertEquals(7, StatsLogic.isoWeekday("2026-03-15"))
        assertEquals(7, StatsLogic.daysBetweenInclusive("2026-03-09", "2026-03-15"))
        assertEquals(1, StatsLogic.daysBetweenInclusive("2026-03-09", "2026-03-09"))
    }

    // ---- 热力图 ----

    @Test
    fun `热力图分档 - 零值与最大值边界`() {
        assertEquals(0, StatsLogic.levelOf(0, 10))
        assertEquals(0, StatsLogic.levelOf(5, 0)) // 区间无任何消息
        assertEquals(4, StatsLogic.levelOf(10, 10))
        assertEquals(1, StatsLogic.levelOf(1, 10))
        assertEquals(2, StatsLogic.levelOf(5, 10)) // ceil(0.5 * 4) = 2
        assertEquals(4, StatsLogic.levelOf(8, 10)) // ceil(0.8 * 4) = ceil(3.2) = 4
    }

    @Test
    fun `热力图分档 - 四档分布与透明度`() {
        // max=10：1 → 档1；4 → 档2（1.6 → 2）；6 → 档3（2.4 → 3）；9 → 档4（3.6 → 4）
        assertEquals(1, StatsLogic.levelOf(1, 10))
        assertEquals(2, StatsLogic.levelOf(4, 10))
        assertEquals(3, StatsLogic.levelOf(6, 10))
        assertEquals(4, StatsLogic.levelOf(9, 10))
        assertEquals(0f, StatsLogic.cellAlpha(0), 0f)
        assertEquals(1f, StatsLogic.cellAlpha(4), 0f)
    }

    @Test
    fun `热力图周排列 - 空数据与首尾补齐`() {
        assertTrue(StatsLogic.heatmapColumns(emptyList()).isEmpty())
        // 一整周（周一开始）：1 列 7 格，无补位
        val week = (0 until 7).map { StatsLogic.DayCount(StatsLogic.addDaysIso("2026-03-09", it.toLong()), it) }
        val columns = StatsLogic.heatmapColumns(week)
        assertEquals(1, columns.size)
        assertEquals(7, columns[0].size)
        assertEquals(0, columns[0][0]?.count) // 周一开始，无补位
        // 8 天（周一开始）：2 列，第二列 1 格 + 6 个 null 补齐
        val eightDays = week + StatsLogic.DayCount("2026-03-16", 8)
        val two = StatsLogic.heatmapColumns(eightDays)
        assertEquals(2, two.size)
        assertEquals(7, two[1].size)
        assertNull(two[1][1])
        assertEquals(8, two[1][0]?.count)
        // 首日是周三（lead=2）：第一列前两行补 null
        val wednesday = listOf(StatsLogic.DayCount("2026-03-11", 1))
        val lead = StatsLogic.heatmapColumns(wednesday)
        assertEquals(1, lead.size)
        assertNull(lead[0][0])
        assertNull(lead[0][1])
        assertEquals(1, lead[0][2]?.count)
    }

    @Test
    fun `热力图格子尺寸 - 随列数与容器宽自适应`() {
        // 未测量（宽度 ≤0）或空列：最小边长
        assertEquals(20, StatsLogic.heatmapCellSize(0, 5))
        assertEquals(20, StatsLogic.heatmapCellSize(360, 0))
        // 13 列（90 天）× 360dp 容器：均分后夹在 20
        assertEquals(20, StatsLogic.heatmapCellSize(360, 13))
        // 5 列（30 天）× 360dp 容器：够分到上限 36
        assertEquals(36, StatsLogic.heatmapCellSize(360, 5))
        // 宽容器同样不超过上限
        assertEquals(36, StatsLogic.heatmapCellSize(800, 5))
    }

    @Test
    fun `热力图摘要 - 活跃天数与总数`() {
        val days = listOf(
            StatsLogic.DayCount("2026-03-09", 0),
            StatsLogic.DayCount("2026-03-10", 3),
            StatsLogic.DayCount("2026-03-11", 5),
        )
        val summary = StatsLogic.heatmapSummary(days)
        assertEquals(2, summary.activeDays)
        assertEquals(8, summary.totalMessages)
    }

    // ---- 时段刻度抽稀 ----

    @Test
    fun `时段刻度 - 窄屏只标 0 6 12 18`() {
        assertEquals(6, StatsLogic.hourTickStep(0)) // 宽度未知：最保守兜底
        assertEquals(6, StatsLogic.hourTickStep(360))
        assertEquals(listOf(0, 6, 12, 18), StatsLogic.hourTicks(360))
        assertEquals(3, StatsLogic.hourTickStep(480))
        assertEquals(listOf(0, 3, 6, 9, 12, 15, 18, 21), StatsLogic.hourTicks(480))
    }

    // ---- 连续活跃 ----

    @Test
    fun `连续活跃 - 今天活跃从今天往回数`() {
        val active = setOf("2026-03-06", "2026-03-07", "2026-03-08", "2026-03-09", "2026-03-10")
        assertEquals(5, StatsLogic.currentStreak(active, "2026-03-10"))
    }

    @Test
    fun `连续活跃 - 今天不活跃回看一天`() {
        // 今天（03-10）还没消息：昨天的连续仍在计
        val active = setOf("2026-03-08", "2026-03-09")
        assertEquals(2, StatsLogic.currentStreak(active, "2026-03-10"))
        // 连今天都是空、昨天也空：0
        assertEquals(0, StatsLogic.currentStreak(setOf("2026-03-06"), "2026-03-10"))
    }

    @Test
    fun `连续活跃 - 跨空洞即断`() {
        // 03-07 是空洞：今天往回的连续是 08/09/10 共 3 天；空洞前的 05/06
        // 不与后面相连，最长段也只有 3 天（没有空洞时应为 6 天）
        val active = setOf("2026-03-05", "2026-03-06", "2026-03-08", "2026-03-09", "2026-03-10")
        assertEquals(3, StatsLogic.currentStreak(active, "2026-03-10"))
        assertEquals(3, StatsLogic.longestStreak(active))
    }

    @Test
    fun `连续活跃 - 空数据与完整区间`() {
        assertEquals(0, StatsLogic.currentStreak(emptySet(), "2026-03-10"))
        assertEquals(0, StatsLogic.longestStreak(emptySet()))
        val full = (0 until 30).map { StatsLogic.addDaysIso("2026-02-14", it.toLong()) }.toSet()
        assertEquals(30, StatsLogic.longestStreak(full))
    }

    @Test
    fun `连续活跃 - streak 聚合当前与最长`() {
        val days = listOf(
            StatsLogic.DayCount("2026-03-06", 1),
            StatsLogic.DayCount("2026-03-07", 0),
            StatsLogic.DayCount("2026-03-08", 2),
            StatsLogic.DayCount("2026-03-09", 3),
            StatsLogic.DayCount("2026-03-10", 4),
        )
        val streak = StatsLogic.streak(days, "2026-03-10")
        assertEquals(3, streak.current)
        assertEquals(3, streak.longest)
    }

    // ---- 最活跃的一天 ----

    @Test
    fun `最活跃的一天 - 并列取最近`() {
        val days = listOf(
            StatsLogic.DayCount("2026-03-02", 5),
            StatsLogic.DayCount("2026-03-10", 5),
            StatsLogic.DayCount("2026-03-06", 3),
        )
        assertEquals("2026-03-10", StatsLogic.busiestDay(days)?.date)
        assertEquals(5, StatsLogic.busiestDay(days)?.count)
    }

    @Test
    fun `最活跃的一天 - 单峰与空数据`() {
        val days = listOf(
            StatsLogic.DayCount("2026-03-02", 1),
            StatsLogic.DayCount("2026-03-10", 42),
        )
        assertEquals("2026-03-10", StatsLogic.busiestDay(days)?.date)
        assertNull(StatsLogic.busiestDay(emptyList()))
    }

    // ---- 占比与格式化 ----

    @Test
    fun `占比 - 四舍五入与零分母`() {
        assertEquals(25, StatsLogic.percentOf(50, 200))
        assertEquals(13, StatsLogic.percentOf(25, 200)) // 12.5 → 13
        assertEquals(0, StatsLogic.percentOf(0, 0))
        assertEquals(0, StatsLogic.percentOf(5, 0))
        assertEquals(100, StatsLogic.percentOf(200, 200))
    }

    @Test
    fun `数字格式化 - 千分位分组`() {
        assertEquals("0", StatsLogic.formatInt(0))
        assertEquals("999", StatsLogic.formatInt(999))
        assertEquals("12,345", StatsLogic.formatInt(12345))
        assertEquals("1,234,567", StatsLogic.formatInt(1_234_567L))
    }

    @Test
    fun `金额格式化 - 最多四位小数去尾零且零显示 0`() {
        assertEquals("0", StatsLogic.formatCost("0"))
        assertEquals("0", StatsLogic.formatCost("0.0000"))
        assertEquals("3", StatsLogic.formatCost("3.0000"))
        assertEquals("12.5", StatsLogic.formatCost("12.500"))
        assertEquals("0.045", StatsLogic.formatCost("0.045"))
        assertEquals("12.3456", StatsLogic.formatCost("12.34567")) // 截断不进位
        assertEquals("0", StatsLogic.formatCost("0.00"))
        // 非数字串原样返回（不在展示层造数）
        assertEquals("n/a", StatsLogic.formatCost("n/a"))
    }
}
