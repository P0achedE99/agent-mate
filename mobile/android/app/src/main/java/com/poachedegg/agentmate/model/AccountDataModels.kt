package com.poachedegg.agentmate.model

import java.time.LocalDate

/**
 * 账号与数据（数据自主权）的纯逻辑：导出文件名解析与默认名。
 * 不依赖 Android，JVM 单测直接覆盖。
 */

/** 导出文件的缺省名（响应头缺 Content-Disposition 或解析不出时兜底） */
fun defaultExportFileName(date: LocalDate): String =
    "agentmate-export-" + date.toString() + ".json"

/**
 * 解析 Content-Disposition 里的 filename：`attachment; filename="agentmate-export-<日期>.json"`。
 * 兼容无引号、大小写与引号内的分号（引号串取到配对引号为止）；`filename*=RFC5987`
 * 编码形式不是契约形状，不误取；解析不出返回 null 由调用方兜底。手工解析而不用
 * 正则：安卓 ICU 正则与桌面 JVM 行为有差异（见 RegexPortabilityTest 的说明），
 * 也不用 lowercase 整串找下标——部分大小写映射会改变串长导致下标错位。
 */
fun contentDispositionFileName(disposition: String?): String? {
    if (disposition == null) return null
    val token = "filename"
    var from = 0
    while (from <= disposition.length - token.length) {
        if (!disposition.regionMatches(from, token, 0, token.length, ignoreCase = true)) {
            from++
            continue
        }
        var at = from + token.length
        // filename*=RFC5987 编码形式：跳过整个出现位置，不按普通文件名解析
        val extended = at < disposition.length && disposition[at] == '*'
        if (extended) at++
        if (at >= disposition.length || disposition[at] != '=') {
            from = at.coerceAtLeast(from + 1)
            continue
        }
        var valueStart = at + 1
        while (valueStart < disposition.length && disposition[valueStart] == ' ') valueStart++
        if (valueStart >= disposition.length) return null
        val value: String = if (disposition[valueStart] == '"') {
            val close = disposition.indexOf('"', valueStart + 1)
            if (close < 0) return null
            // 引号内的分号不属于参数分隔符，取到配对引号为止
            disposition.substring(valueStart + 1, close)
        } else {
            var end = valueStart
            while (end < disposition.length && disposition[end] != ';') end++
            disposition.substring(valueStart, end).trim()
        }
        if (extended) return null
        return sanitizeFileName(value)
    }
    return null
}

/** 文件名交给系统文件选择器前清洗：剥掉路径分隔符与不可见控制字符 */
private fun sanitizeFileName(name: String): String? {
    val cleaned = StringBuilder(name.length)
    for (ch in name) {
        if (ch != '/' && ch != '\\' && ch >= ' ') cleaned.append(ch)
    }
    val trimmed = cleaned.toString().trim()
    return trimmed.ifEmpty { null }
}
