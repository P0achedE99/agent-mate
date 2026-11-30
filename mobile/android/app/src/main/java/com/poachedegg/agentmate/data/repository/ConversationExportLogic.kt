package com.poachedegg.agentmate.data.repository

import java.io.File

/**
 * 对话导出 Word 的落盘辅助（纯 JVM，无 Android 依赖，便于单测）：
 * Content-Disposition 文件名解析（filename* 优先，回退 filename，再回退兜底名）、
 * 文件名清洗（路径分隔符 / 各平台非法字符 / 超长截断）与导出目录里
 * 超 24 小时旧文件的清理。写文件与上限控制由 ConversationRepositoryImpl 做。
 */
object ConversationExportLogic {

    /** 单次导出的产物上限（字节），与后端 64 MB 的产物上限对齐；超出中断写盘 */
    const val MAX_EXPORT_BYTES: Long = 64L * 1024 * 1024

    /** 导出目录里旧文件的保留时长（毫秒）：超过即清理，避免缓存目录无限膨胀 */
    const val EXPORT_MAX_AGE_MILLIS: Long = 24L * 60 * 60 * 1000

    /** 会话标题拿不到 / 清洗后为空时的 ASCII 兜底名（与后端 filename 兜底一致） */
    const val FALLBACK_BASENAME = "conversation-export"

    /** 导出文件的扩展名 */
    const val DOCX_EXTENSION = ".docx"

    /** 文件名基部的最大长度（字符，不含扩展名）：中文标题过长的兜底截断 */
    const val MAX_BASE_LENGTH = 80

    /**
     * 整个导出的文件名兜底链：响应头解析不到时用「会话标题.docx」，
     * 标题也没有时用固定 ASCII 名（与后端 filename 兜底一致）。
     */
    fun fallbackFilename(title: String?): String {
        val cleaned = sanitize(title.orEmpty().trim())
        return if (cleaned.isEmpty()) "$FALLBACK_BASENAME$DOCX_EXTENSION" else "$cleaned$DOCX_EXTENSION"
    }

    /**
     * 解析出（或兜底）的文件名统一再过一遍清洗，保留扩展名：契约里响应头
     * 是后端清洗过的标题，这里做纵深防御——异常头（路径分隔符、超长）不能
     * 把文件写进子目录或造出超长名。基部洗空时回退 ASCII 兜底名；没有
     * 扩展名时补 .docx（本接口产物恒为 Word）。
     */
    fun safeFilename(rawName: String): String {
        val dot = rawName.lastIndexOf('.')
        val base = sanitize(if (dot > 0) rawName.substring(0, dot) else rawName)
        if (base.isEmpty()) return "$FALLBACK_BASENAME$DOCX_EXTENSION"
        val ext = if (dot > 0) sanitize(rawName.substring(dot + 1)) else ""
        return if (ext.isEmpty()) "$base$DOCX_EXTENSION" else "$base.$ext"
    }

    /**
     * 解析 Content-Disposition 里的下载文件名（RFC 6266/5987）：
     * 优先 filename*（UTF-8 百分号编码，解码失败落回 filename），
     * 再回退 filename（可带引号），都没有用调用方的 [fallback]。
     */
    fun parseDownloadFilename(disposition: String?, fallback: String): String {
        if (disposition != null) {
            // filename*=UTF-8''%E9%A2%98...（值到分号或结尾为止）
            val star = Regex("filename\\*=(?:UTF-8|utf-8)''([^;]+)").find(disposition)
            val starValue = star?.groupValues?.get(1)
            if (!starValue.isNullOrEmpty()) {
                val decoded = runCatching { percentDecodeUtf8(starValue) }.getOrNull()
                if (!decoded.isNullOrBlank()) return decoded.trim()
            }
            // filename="title.docx" 或 filename=title.docx
            val plain = Regex("filename=\"?([^\";]+)\"?").find(disposition)
            val plainValue = plain?.groupValues?.get(1)?.trim()
            if (!plainValue.isNullOrEmpty()) return plainValue
        }
        return fallback
    }

    /**
     * 文件名清洗：剥掉路径分隔符与各平台非法字符（/ \\ : * ? " < > | 与控制符）、
     * 去掉首尾空白与首尾的点（Windows 目录项不允许结尾点，首点只会造成
     * 「....etcpasswd」式的怪名），超长按码点截断到 [maxBaseLength]（不劈开
     * 代理对）。空结果返回空串，由调用方给兜底名。
     */
    fun sanitize(name: String, maxBaseLength: Int = MAX_BASE_LENGTH): String {
        // 逐字符过滤：非法字符直接丢弃（不做替换，避免「a/b」变「a-b」的歧义）
        val filtered = name.filter { c -> c.code >= 32 && c !in "/\\:*?\"<>|" }
            .trim()
            .trim('.')
        if (filtered.isEmpty() || filtered.length <= maxBaseLength) return filtered
        // 按码点截断：中文标题超长时不能把代理对劈成半个字符
        val sb = StringBuilder()
        filtered.codePoints().limit(maxBaseLength.toLong()).forEach { sb.appendCodePoint(it) }
        return sb.toString().trimEnd()
    }

    /**
     * 清理导出目录里 [maxAgeMillis] 以前写过的旧文件，返回删除的个数。
     * 目录不存在按空处理；正在写的新文件（mtime 在窗口内）不动。
     */
    fun purgeExpiredExports(dir: File, nowMillis: Long, maxAgeMillis: Long = EXPORT_MAX_AGE_MILLIS): Int {
        val files = dir.listFiles() ?: return 0
        var deleted = 0
        for (f in files) {
            if (!f.isFile) continue
            if (nowMillis - f.lastModified() > maxAgeMillis) {
                if (f.delete()) deleted++
            }
        }
        return deleted
    }

    /**
     * 手写百分号解码（只认 %XX 十六进制序列，按 UTF-8 组装）：不用
     * java.net.URLDecoder，因为它把「+」当空格——而文件名里的加号是字面字符。
     * 出现孤立的 % 或非法十六进制位时返回 null（整段视为编码异常，
     * 调用方回退 filename），与网站端 decodeURIComponent 抛错回退同口径。
     */
    private fun percentDecodeUtf8(value: String): String? {
        val bytes = ArrayList<Byte>(value.length)
        var i = 0
        while (i < value.length) {
            val c = value[i]
            if (c == '%') {
                // %XX 需要后面恰好还有两个字符且都是十六进制位
                if (i + 2 >= value.length) return null
                val hi = hexValue(value[i + 1]) ?: return null
                val lo = hexValue(value[i + 2]) ?: return null
                bytes.add(((hi shl 4) or lo).toByte())
                i += 3
            } else {
                // 非转义字符：按 ASCII 落地（多字节字符只能经 %XX 到来）
                bytes.add(c.code.toByte())
                i++
            }
        }
        return String(bytes.toByteArray(), Charsets.UTF_8)
    }

    /** 单个十六进制位 → 数值；非法字符返回 null */
    private fun hexValue(c: Char): Int? = when (c) {
        in '0'..'9' -> c - '0'
        in 'a'..'f' -> c - 'a' + 10
        in 'A'..'F' -> c - 'A' + 10
        else -> null
    }
}
