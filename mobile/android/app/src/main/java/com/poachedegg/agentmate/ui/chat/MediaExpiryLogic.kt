package com.poachedegg.agentmate.ui.chat

/**
 * 对话文件（图片 / 视频 / 语音 / 文档附件）的 7 天有效期纯逻辑（与网页端
 * lib/media-expiry 同口径，JVM 单测直接覆盖）：距过期不足 48 小时提醒、
 * 过期判定。契约：对话里的附件 expires_at 为上传/生成时刻 + 7 天——文档
 * 附件自服务端 v49 起同样带值；知识库引用的文档与头像长期保留，expires_at
 * 为 null（无有效期即无提醒、不按时刻判过期，服务端 expired 标记仍生效）。
 */

/** 提醒窗口：距过期不足 48 小时开始提醒 */
const val MEDIA_EXPIRY_WARN_WINDOW_MS = 48L * 60 * 60 * 1000

/** 一天的毫秒数（徽标文案的剩余天数按整天 floor） */
private const val DAY_MS = 24L * 60 * 60 * 1000

/**
 * 解析过期时刻为毫秒时间戳；缺失或非法返回 null。带时区/偏移的按偏移折算，
 * 无时区的按本地时区兜底（与 ui.components 的 parseApiDateTime 同口径）。
 */
fun parseExpiryAtMs(expiresAt: String?): Long? {
    if (expiresAt.isNullOrBlank()) return null
    val withOffset = runCatching {
        java.time.OffsetDateTime.parse(expiresAt).toInstant().toEpochMilli()
    }.getOrNull()
    if (withOffset != null) return withOffset
    return runCatching {
        java.time.LocalDateTime.parse(expiresAt)
            .atZone(java.time.ZoneId.systemDefault())
            .toInstant().toEpochMilli()
    }.getOrNull()
}

/** 是否按过期占位渲染：服务端已标 expired 优先，expires_at 时刻已过兜底 */
fun isMediaExpired(expired: Boolean, expiresAt: String?, nowMs: Long): Boolean {
    if (expired) return true
    val expiry = parseExpiryAtMs(expiresAt) ?: return false
    return expiry <= nowMs
}

/** 距过期不足 48 小时且尚未过期：出「N 天后过期」徽标；已过期不出提醒 */
fun isMediaExpiringSoon(expired: Boolean, expiresAt: String?, nowMs: Long): Boolean {
    if (expired) return false
    val expiry = parseExpiryAtMs(expiresAt) ?: return false
    return expiry > nowMs && expiry - nowMs < MEDIA_EXPIRY_WARN_WINDOW_MS
}

/**
 * 徽标文案的剩余天数：整天数向下取整（剩 25 小时 → 1 天），不足 24 小时
 * 返回 null（用「24 小时内过期」文案，不区分是否跨过日历上的明天）；
 * 无有效期或已过期返回 null（不出徽标）。
 */
fun daysUntilMediaExpiry(expired: Boolean, expiresAt: String?, nowMs: Long): Int? {
    if (expired) return null
    val expiry = parseExpiryAtMs(expiresAt) ?: return null
    if (expiry <= nowMs) return null
    val days = ((expiry - nowMs) / DAY_MS).toInt()
    return days.takeIf { it >= 1 }
}
