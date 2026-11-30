package com.poachedegg.agentmate.ui.settings

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import java.time.LocalDateTime
import java.time.ZoneId

/**
 * 设备页时间解析的固化测试（问题清单 #35）：
 * 服务端给 RFC 3339 带时区偏移的时间，旧实现截字符串把偏移丢掉，显示快了 8 小时；
 * parseDeviceTime 必须按偏移换算到目标时区再展示。
 */
class DevicesScreenTimeTest {

    private val shanghai = ZoneId.of("Asia/Shanghai")
    private val utc = ZoneId.of("UTC")

    @Test
    fun `带偏移的写法按偏移换算到目标时区`() {
        // 复现审查时的实际样例：服务端 08:56（+08:00），旧实现显示 16:56
        val parsed = parseDeviceTime("2026-11-27T08:56:21+08:00", shanghai)
        assertEquals(LocalDateTime.of(2026, 11, 27, 8, 56, 21), parsed)
    }

    @Test
    fun `换算到其它时区要减去偏移`() {
        val parsed = parseDeviceTime("2026-11-27T08:56:21+08:00", utc)
        assertEquals(LocalDateTime.of(2026, 11, 27, 0, 56, 21), parsed)
    }

    @Test
    fun `Z 结尾按零偏移处理`() {
        val parsed = parseDeviceTime("2026-11-27T00:56:21Z", shanghai)
        assertEquals(LocalDateTime.of(2026, 11, 27, 8, 56, 21), parsed)
    }

    @Test
    fun `不带偏移的写法按目标时区解释`() {
        val parsed = parseDeviceTime("2026-11-27T08:56:21", shanghai)
        assertEquals(LocalDateTime.of(2026, 11, 27, 8, 56, 21), parsed)
    }

    @Test
    fun `非法串返回 null 而不是抛异常`() {
        assertNull(parseDeviceTime("not-a-time", shanghai))
        assertNull(parseDeviceTime("", shanghai))
    }

    @Test
    fun `格式化到分钟`() {
        val formatted = formatDeviceClock("2026-11-27T08:56:21+08:00", shanghai)
        assertEquals("2026-11-27 08:56", formatted)
    }

    @Test
    fun `跨日的偏移换算不错位`() {
        // +08:00 的 11-28 01:30 在 UTC 是 11-27 17:30
        val formatted = formatDeviceClock("2026-11-28T01:30:00+08:00", utc)
        assertEquals("2026-11-27 17:30", formatted)
    }

    @Test
    fun `解析失败退回原始串显示`() {
        assertEquals("garbled", formatDeviceClock("garbled", shanghai))
    }
}
