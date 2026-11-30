package com.poachedegg.agentmate.ui.components

import java.time.LocalDateTime
import java.time.OffsetDateTime
import java.time.ZoneId

/**
 * 服务端时间（RFC 3339 / ISO-8601，带时区偏移）到本地时区解析的公共实现。
 * 原先 ui/home（parseApiTime）与 ui/settings（parseDeviceTime）各有一份重复实现
 * （界面审查遗留事项），统一收口到这里。解析规则：带 +08:00 这类偏移或 Z 结尾的
 * 按偏移换算到 [zone]（不能把偏移丢掉当 UTC，否则东八区设备会快 8 小时）；
 * 不带偏移的旧写法按目标时区墙上时间兜底；解析失败返回 null（调用方不显示时间）。
 */
internal fun parseApiDateTime(value: String, zone: ZoneId = ZoneId.systemDefault()): LocalDateTime? {
    val withOffset = runCatching {
        OffsetDateTime.parse(value).atZoneSameInstant(zone).toLocalDateTime()
    }.getOrNull()
    return withOffset ?: runCatching { LocalDateTime.parse(value) }.getOrNull()
}
