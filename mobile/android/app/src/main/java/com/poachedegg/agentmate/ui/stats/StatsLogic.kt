package com.poachedegg.agentmate.ui.stats

import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.temporal.ChronoUnit

/**
 * 统计页的展示换算（纯函数，无 Android 依赖，便于 JVM 单测）：UTC+8 日历日
 * 的日期分桶与统计区间、活跃热力图的周排列与颜色分档、时段刻度抽稀、
 * 连续活跃天数与最活跃的一天、占比与数字 / 金额格式化。
 * 与网站端 components/stats/profile.ts 同一规则；日期一律 YYYY-MM-DD，
 * 星期从日期本身推出（不做时区换算）。
 */
object StatsLogic {

    /** 统计口径时区：UTC+8（Asia/Shanghai 无夏令时，日界稳定） */
    val UTC8: ZoneId = ZoneId.of("Asia/Shanghai")

    /** 档位上限：格子颜色分 5 档（0 无消息 + 4 档深浅） */
    const val HEATMAP_LEVELS = 5

    /** 热力图格子边长上下限（dp）：太小结不了色也点不中，太大整图又放不下 */
    const val HEATMAP_CELL_MIN_DP = 20
    const val HEATMAP_CELL_MAX_DP = 36

    /** 热力图行标（周一 ~ 周日）列的预留宽度与格子间距（dp），同 profile.ts */
    const val HEATMAP_ROW_LABEL_DP = 32
    const val HEATMAP_SPACING_DP = 4

    /** 一行热力图数据：日期 + 当日消息数 */
    data class DayCount(val date: String, val count: Int)

    /** 热力图的一格：日期、消息数与 0-4 的颜色档位（0 表示无消息） */
    data class HeatmapCell(val date: String, val count: Int, val level: Int)

    /** 热力图的一句话摘要素材：活跃天数与消息总数 */
    data class HeatmapSummary(val activeDays: Int, val totalMessages: Int)

    /** 连续活跃天数：当前（截止今天）与区间内最长 */
    data class Streak(val current: Int, val longest: Int)

    /** 最活跃的一天：日期与当日消息数 */
    data class BusiestDay(val date: String, val count: Int)

    private val ISO_DATE: DateTimeFormatter = DateTimeFormatter.ofPattern("yyyy-MM-dd")

    private fun format(date: LocalDate): String = ISO_DATE.format(date)

    // ---- 日期分桶（UTC+8 日历日） ----

    /** 时刻 → UTC+8 日历日（ISO 字符串）；跨月 / 跨年 / 零点边界都靠时区换算兜住 */
    fun utc8DateIso(instant: Instant, zone: ZoneId = UTC8): String = format(utc8Date(instant, zone))

    /** 时刻 → UTC+8 日历日的 LocalDate；分桶计算（加减天、求星期）用它 */
    fun utc8Date(instant: Instant, zone: ZoneId = UTC8): LocalDate =
        // 不用 LocalDate.ofInstant（API 34 才有）：minSdk 26 走 atZone 换算
        instant.atZone(zone).toLocalDate()

    /** 今天（UTC+8 日历日）；调用方传 [now] 以便测试钉住日期 */
    fun today(now: Instant, zone: ZoneId = UTC8): LocalDate = utc8Date(now, zone)

    /**
     * 最近 [days] 天的统计区间（含今天，今天按 UTC+8）：
     * end = 今天，start = 今天 − (days − 1)，与网站统计页同一取法。
     */
    fun windowFor(days: Int, today: LocalDate): Pair<String, String> =
        format(today.minusDays((days - 1).toLong())) to format(today)

    /** ISO 日期加减整天；跨月 / 跨年由 LocalDate 归一化 */
    fun addDaysIso(iso: String, days: Long): String =
        format(LocalDate.parse(iso, ISO_DATE).plusDays(days))

    /** 两个 ISO 日期之间的天数（含两端） */
    fun daysBetweenInclusive(startIso: String, endIso: String): Long =
        ChronoUnit.DAYS.between(LocalDate.parse(startIso, ISO_DATE), LocalDate.parse(endIso, ISO_DATE)) + 1

    /** ISO 日期的星期序（ISO：1=周一 … 7=周日） */
    fun isoWeekday(iso: String): Int = LocalDate.parse(iso, ISO_DATE).dayOfWeek.value

    // ---- 活跃热力图 ----

    /**
     * 颜色档位（0-4）：按当天消息数相对区间最大值的占比分 4 档深浅，
     * 0 条为第 0 档（空格子）。maxOf 为 0（区间无任何消息）时全部第 0 档。
     */
    fun levelOf(count: Int, maxOf: Int): Int {
        if (count <= 0 || maxOf <= 0) return 0
        val level = Math.ceil(count.toDouble() / maxOf * (HEATMAP_LEVELS - 1)).toInt()
        return level.coerceIn(1, HEATMAP_LEVELS - 1)
    }

    /** 第 [level] 档（0-4）格子底色的主题主色透明度；第 0 档无消息为全透明 */
    fun cellAlpha(level: Int): Float = when (level) {
        1 -> 0.25f
        2 -> 0.45f
        3 -> 0.7f
        4 -> 1f
        else -> 0f
    }

    /**
     * 把补零后的按日序列排成「按周排列」的列（GitHub 贡献图同款）：第一列从
     * 区间第一天的星期开始（之前的行用 null 补齐），往后每 7 天一列，最后一列
     * 不足 7 天同样用 null 补齐。30 天排 5 列、90 天排 13 列。
     */
    fun heatmapColumns(days: List<DayCount>): List<List<HeatmapCell?>> {
        if (days.isEmpty()) return emptyList()
        val maxOf = days.maxOf { it.count }
        val lead = isoWeekday(days.first().date) - 1
        val columns = mutableListOf<List<HeatmapCell?>>()
        var current = mutableListOf<HeatmapCell?>()
        repeat(lead) { current.add(null) }
        for (day in days) {
            current.add(HeatmapCell(day.date, day.count, levelOf(day.count, maxOf)))
            if (current.size == 7) {
                columns.add(current)
                current = mutableListOf()
            }
        }
        if (current.isNotEmpty()) {
            while (current.size < 7) current.add(null)
            columns.add(current)
        }
        return columns
    }

    /** 热力图的一句话摘要：区间内活跃天数与消息总数（空数据全为 0） */
    fun heatmapSummary(days: List<DayCount>): HeatmapSummary =
        HeatmapSummary(
            activeDays = days.count { it.count > 0 },
            totalMessages = days.sumOf { it.count },
        )

    /**
     * 热力图格子边长：在容器宽度内按列数均分（扣除行标与格子间距，
     * 间距按 列数+2 份算，两端各留一份），夹在 [20, 36] dp。向下取整避免
     * 合计超出容器宽触发横向滚动；容器未测量（宽度 ≤0）时取最小边长。
     */
    fun heatmapCellSize(containerWidthDp: Int, columnCount: Int): Int {
        if (columnCount <= 0) return HEATMAP_CELL_MIN_DP
        val available = containerWidthDp - HEATMAP_ROW_LABEL_DP - HEATMAP_SPACING_DP * (columnCount + 2)
        val per = available / columnCount
        return per.toInt().coerceIn(HEATMAP_CELL_MIN_DP, HEATMAP_CELL_MAX_DP)
    }

    // ---- 时段刻度抽稀 ----

    /**
     * 时段图（24 根柱）的刻度步长（小时）：窄屏只标 0 / 6 / 12 / 18，
     * 宽一点（≥480dp）3 小时一档。宽度未知（≤0）按最保守的 6 小时兜底。
     */
    fun hourTickStep(widthDp: Int): Int = when {
        widthDp <= 0 -> 6
        widthDp >= 480 -> 3
        else -> 6
    }

    /** 给定容器宽度，返回需要显示标签的小时刻度（0-23 的升序子集） */
    fun hourTicks(widthDp: Int): List<Int> {
        val stride = hourTickStep(widthDp)
        return (0 until 24 step stride).toList()
    }

    // ---- 连续活跃与最活跃的一天 ----

    /** 区间里 count > 0 的日期集合（连续活跃计算只看它） */
    fun activeDates(days: List<DayCount>): Set<String> =
        days.filter { it.count > 0 }.map { it.date }.toSet()

    /**
     * 当前连续活跃天数：从 [todayIso] 往回数连续的活跃日；今天还没有消息时
     * 回看一天（昨天的连续活跃仍在计，今天补上即续上）。跨空洞即断
     * （空洞次日的连续性重新起算）。
     */
    fun currentStreak(activeDates: Set<String>, todayIso: String): Int {
        var cursor = LocalDate.parse(todayIso, ISO_DATE)
        // 今天不活跃：从昨天开始数（昨天的连续仍在计）
        if (todayIso !in activeDates) cursor = cursor.minusDays(1)
        var streak = 0
        while (format(cursor) in activeDates) {
            streak++
            cursor = cursor.minusDays(1)
        }
        return streak
    }

    /**
     * 区间内最长的连续活跃天数：活跃日期升序排列后扫描相邻差为 1 天的段。
     * 空数据返回 0。
     */
    fun longestStreak(activeDates: Set<String>): Int {
        if (activeDates.isEmpty()) return 0
        val sorted = activeDates.map { LocalDate.parse(it, ISO_DATE) }.sorted()
        var longest = 1
        var run = 1
        for (i in 1 until sorted.size) {
            run = if (sorted[i].toEpochDay() - sorted[i - 1].toEpochDay() == 1L) run + 1 else 1
            if (run > longest) longest = run
        }
        return longest
    }

    fun streak(days: List<DayCount>, todayIso: String): Streak {
        val active = activeDates(days)
        return Streak(current = currentStreak(active, todayIso), longest = longestStreak(active))
    }

    /**
     * 区间内消息最多的一天；并列时取最近的一天（ISO 字典序即时间序，大者为近）。
     * 空数据返回 null。
     */
    fun busiestDay(days: List<DayCount>): BusiestDay? {
        if (days.isEmpty()) return null
        var best = days.first()
        for (day in days.drop(1)) {
            if (day.count > best.count || (day.count == best.count && day.date > best.date)) {
                best = day
            }
        }
        return BusiestDay(best.date, best.count)
    }

    // ---- 占比与格式化 ----

    /**
     * 占比（0-100 整数）：[part] / [total]，四舍五入；total ≤ 0 时为 0。
     * 用于渠道 / 业务类型 / 模型列表的次数占比。
     */
    fun percentOf(part: Int, total: Int): Int {
        if (total <= 0) return 0
        return Math.round(part.toDouble() / total * 100).toInt()
    }

    /** 整数千分位分组（12,345），与网站 Intl.NumberFormat 的展示口径一致 */
    fun formatInt(value: Long): String = String.format("%,d", value)

    fun formatInt(value: Int): String = formatInt(value.toLong())

    /**
     * 费用金额格式化（元，与网站 / 对话页 CostFormat 同一规则）：后端费用是
     * 十进制字符串，只做字符串处理不做浮点运算——最多保留 4 位小数（截断
     * 不进位）再去掉尾零，0 显示「0」；非数字串（异常值）原样返回。
     */
    fun formatCost(raw: String): String {
        val trimmed = raw.trim()
        // 无花括号量词的正则写法（JVM 与 Android ICU 通用，见 RegexPortabilityTest 约定）
        val match = Regex("^(\\d+)(?:\\.(\\d+))?$").find(trimmed) ?: return trimmed
        val whole = match.groupValues[1]
        val frac = match.groupValues[2].take(4).trimEnd('0')
        return if (frac.isEmpty()) whole else "$whole.$frac"
    }

    // ---- 渠道 / 模型维度的展示整理（纯逻辑，界面只负责译名） ----

    /** 渠道维度的一行：展示名（后端兜底「未知渠道」）+ 调用次数 */
    data class ProviderUsageRow(val name: String, val calls: Int)

    /**
     * 渠道维度同名行合并：后端按渠道 ID 分组，被删的渠道 ID 各自成行、
     * 没有渠道的用量没有 ID，名称兜底都是同一个「未知渠道」，展示层只有
     * 名字可辨——同名行合并、次数相加（保留首次出现顺序），否则多行
     * 一模一样分不清。与网站 StatsView.providerRows 同一规则。
     */
    fun mergeProviderRows(rows: List<ProviderUsageRow>): List<ProviderUsageRow> {
        val merged = LinkedHashMap<String, Int>()
        rows.forEach { merged[it.name] = (merged[it.name] ?: 0) + it.calls }
        return merged.map { ProviderUsageRow(it.key, it.value) }
    }

    /**
     * 模型维度是否要在名字后拼业务类型后缀：仅未记录（空名）行需要——
     * 多条「未记录模型」可能对应不同业务类型（搜索 / 语音识别…），加后缀
     * 才分得清；有模型名的行有名字可辨，不拼后缀。
     */
    fun modelNeedsTypeSuffix(model: String): Boolean = model.isBlank()
}
