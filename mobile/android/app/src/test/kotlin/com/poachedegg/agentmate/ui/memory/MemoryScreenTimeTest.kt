package com.poachedegg.agentmate.ui.memory

import java.time.ZoneId
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 记忆页时间展示的固化测试：服务端给 RFC 3339 带时区偏移的时间，
 * 必须按偏移换算到目标时区再格式化（解析公共实现 ui/components/ApiTime）。
 */
class MemoryScreenTimeTest {

    private val shanghai = ZoneId.of("Asia/Shanghai")

    @Test
    fun `带偏移的时间按偏移换算后格式化到分钟`() {
        val formatted = formatMemoryTime("2026-11-27T08:56:21+08:00", shanghai)
        assertEquals("2026-11-27 08:56", formatted)
    }

    @Test
    fun `Z 结尾的 UTC 时间换算到东八区加八小时`() {
        val formatted = formatMemoryTime("2026-11-27T00:56:21Z", shanghai)
        assertEquals("2026-11-27 08:56", formatted)
    }

    @Test
    fun `跨日的偏移换算不错位`() {
        // +08:00 的 11-28 01:30 在 UTC 是 11-27 17:30
        val formatted = formatMemoryTime("2026-11-28T01:30:00+08:00", ZoneId.of("UTC"))
        assertEquals("2026-11-27 17:30", formatted)
    }

    @Test
    fun `解析失败退回原始串展示`() {
        assertEquals("garbled", formatMemoryTime("garbled", shanghai))
    }

    @Test
    fun `带纳秒的偏移时间正常截断到分钟`() {
        val formatted = formatMemoryTime("2026-11-27T08:56:21.228097+08:00", shanghai)
        assertEquals("2026-11-27 08:56", formatted)
    }
}
