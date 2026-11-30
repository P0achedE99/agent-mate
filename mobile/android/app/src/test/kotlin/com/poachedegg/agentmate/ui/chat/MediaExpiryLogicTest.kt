package com.poachedegg.agentmate.ui.chat

import java.time.Instant
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 对话文件 7 天有效期的纯逻辑（与网页端 lib/media-expiry 同口径）：
 * expires_at 解析（含无时区兜底）、过期判定（服务端标记优先）、
 * 距过期不足 48 小时提醒、徽标剩余天数 floor 口径。
 */
class MediaExpiryLogicTest {

    private val now: Long = Instant.parse("2026-01-08T12:00:00Z").toEpochMilli()

    private fun iso(daysFromNow: Long, hoursFromNow: Long = 0): String =
        Instant.parse("2026-01-08T12:00:00Z")
            .plusSeconds(daysFromNow * 24 * 3600 + hoursFromNow * 3600)
            .toString()

    // ---- parseExpiryAtMs ----

    @Test
    fun `解析带偏移与 Z 后缀的时刻`() {
        assertEquals(
            Instant.parse("2026-01-08T00:00:00Z").toEpochMilli(),
            parseExpiryAtMs("2026-01-08T00:00:00Z"),
        )
        assertEquals(
            Instant.parse("2026-01-08T00:00:00Z").toEpochMilli(),
            parseExpiryAtMs("2026-01-08T08:00:00+08:00"),
        )
    }

    @Test
    fun `缺失与非法与无时区兜底`() {
        assertNull(parseExpiryAtMs(null))
        assertNull(parseExpiryAtMs(""))
        assertNull(parseExpiryAtMs("not-a-time"))
        // 无时区按本地时区兜底：结果非空即可（时区随测试机，绝对值不固定）
        assertTrue(parseExpiryAtMs("2026-01-08T00:00:00") != null)
    }

    // ---- isMediaExpired ----

    @Test
    fun `服务端标记优先于时刻`() {
        // 标记为 true 即使时刻未到也按过期占位
        assertTrue(isMediaExpired(expired = true, expiresAt = iso(daysFromNow = 3), nowMs = now))
        // 时刻已过即过期（快照标记未翻转的兜底）
        assertTrue(isMediaExpired(expired = false, expiresAt = iso(daysFromNow = -1), nowMs = now))
        assertFalse(isMediaExpired(expired = false, expiresAt = iso(daysFromNow = 3), nowMs = now))
    }

    @Test
    fun `无有效期不按时刻判过期`() {
        // 头像 / 知识库引用的文档长期保留：expires_at 为 null，永不因时刻过期
        assertFalse(isMediaExpired(expired = false, expiresAt = null, nowMs = now))
        // 但服务端显式标记仍生效
        assertTrue(isMediaExpired(expired = true, expiresAt = null, nowMs = now))
    }

    // ---- isMediaExpiringSoon ----

    @Test
    fun `不足48小时才提醒`() {
        // 47 小时：提醒
        assertTrue(isMediaExpiringSoon(false, iso(0, hoursFromNow = 47), now))
        // 48 小时整点及以上：不提醒
        assertFalse(isMediaExpiringSoon(false, iso(2), now))
        // 无有效期：不提醒
        assertFalse(isMediaExpiringSoon(false, null, now))
        // 已过期：不出提醒（直接占位）
        assertFalse(isMediaExpiringSoon(true, iso(0, hoursFromNow = 1), now))
    }

    // ---- daysUntilMediaExpiry ----

    @Test
    fun `剩余天数向下取整`() {
        // 剩 1 天零 23 小时 → 1 天
        assertEquals(1, daysUntilMediaExpiry(false, iso(daysFromNow = 1, hoursFromNow = 23), now))
        // 剩 25 小时 → 1 天（「1 天后过期」）
        assertEquals(1, daysUntilMediaExpiry(false, iso(0, hoursFromNow = 25), now))
        // 不足 24 小时 → null（用「24 小时内过期」文案）
        assertNull(daysUntilMediaExpiry(false, iso(0, hoursFromNow = 23), now))
        // 已过期 / 无有效期 → null（不出徽标）
        assertNull(daysUntilMediaExpiry(false, iso(-1), now))
        assertNull(daysUntilMediaExpiry(false, null, now))
    }
}
