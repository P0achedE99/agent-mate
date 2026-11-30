package com.poachedegg.agentmate.ui.home

import java.time.LocalDateTime
import java.time.ZoneId
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/** 会话时间解析与相对时间文案单测：时区偏移不得丢、旧格式兼容、各相对时间段 */
class HomeTimeFormatTest {

    private val zone = ZoneId.of("Asia/Shanghai")

    // ---- 解析：带偏移的时间必须按偏移换算，不能丢偏移当 UTC ----

    @Test
    fun `带加八偏移的时间在东八区保持原墙上时间`() {
        val parsed = parseApiTime("2026-11-27T08:56:21.228097+08:00", zone)
        assertEquals(LocalDateTime.of(2026, 11, 27, 8, 56, 21, 228_097_000), parsed)
    }

    @Test
    fun `带偏移的时间换算到其他时区得到正确的本地时间`() {
        // 同一时刻在纽约是前一天 19:56，证明 +08:00 偏移没有被丢掉
        val parsed = parseApiTime("2026-11-27T08:56:21+08:00", ZoneId.of("America/New_York"))
        assertEquals(LocalDateTime.of(2026, 11, 26, 19, 56, 21), parsed)
    }

    @Test
    fun `带 Z 结尾的 UTC 时间换算到东八区加八小时`() {
        val parsed = parseApiTime("2026-11-27T00:56:21Z", zone)
        assertEquals(LocalDateTime.of(2026, 11, 27, 8, 56, 21), parsed)
    }

    @Test
    fun `不带偏移的旧写法按本地墙上时间兼容解析`() {
        val parsed = parseApiTime("2026-11-27T08:56:21", zone)
        assertEquals(LocalDateTime.of(2026, 11, 27, 8, 56, 21), parsed)
    }

    @Test
    fun `无法解析的字符串返回 null`() {
        assertNull(parseApiTime("not-a-time", zone))
        assertNull(parseApiTime("", zone))
    }

    // ---- 相对时间（now 固定在 2026-11-27 10:00，星期五） ----

    private val now = LocalDateTime.of(2026, 11, 27, 10, 0, 0)

    @Test
    fun `一分钟内显示刚刚`() {
        assertEquals("刚刚", formatRelativeTime(now.minusSeconds(30), now))
    }

    @Test
    fun `一小时内显示 N 分钟前`() {
        assertEquals("5 分钟前", formatRelativeTime(now.minusMinutes(5), now))
        assertEquals("59 分钟前", formatRelativeTime(now.minusMinutes(59), now))
    }

    @Test
    fun `当天显示时分`() {
        // 验收场景：服务端 2026-11-27T08:56:21+08:00 在东八区显示为 08:56，而不是 16:56
        val parsed = parseApiTime("2026-11-27T08:56:21+08:00", zone)!!
        assertEquals("08:56", formatRelativeTime(parsed, now))
    }

    @Test
    fun `跨日后昨天显示昨天`() {
        // 前一天晚上 23 点，今天上午看是「昨天」
        assertEquals("昨天", formatRelativeTime(LocalDateTime.of(2026, 11, 26, 23, 0), now))
    }

    @Test
    fun `一周内显示星期几`() {
        // 2026-11-24 是星期二
        assertEquals("星期二", formatRelativeTime(LocalDateTime.of(2026, 11, 24, 9, 0), now))
    }

    @Test
    fun `满一周回落到月日`() {
        assertEquals("11月20日", formatRelativeTime(LocalDateTime.of(2026, 11, 20, 9, 0), now))
    }

    @Test
    fun `同年更早显示月日`() {
        assertEquals("11月1日", formatRelativeTime(LocalDateTime.of(2026, 11, 1, 9, 0), now))
    }

    @Test
    fun `跨年显示带年份的日期`() {
        assertEquals("2025年12月31日", formatRelativeTime(LocalDateTime.of(2025, 12, 31, 9, 0), now))
    }
}
