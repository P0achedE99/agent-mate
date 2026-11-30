package com.poachedegg.agentmate.entrypoints

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 系统分享（ACTION_SEND 文本）→ 对话输入框草稿的换算（纯函数，无 Android 依赖，
 * 供 JVM 单测固化）。MainActivity 只做薄接线：从 intent 取出
 * EXTRA_SUBJECT / EXTRA_TEXT（CharSequence 在接线层转 String），换算在这里完成。
 *
 * 形态：
 * - 去掉首尾空白后整段是纯链接：预填链接本身一行（同样受截断约束）；
 * - 标题 + 正文（EXTRA_SUBJECT + EXTRA_TEXT）：预填「标题」换行「正文」；
 * - 标题与正文相同（不少应用把同一段文字放两处）：按仅正文处理，不重复两行；
 * - 只有正文：预填正文；标题与正文皆空：无可带入内容（返回 null）。
 * 统一去首尾空白、把连续空行压成一个、超过 4000 字截断保留前 4000 字。
 */

/** 分享草稿的最大长度（字符）：超长只保留前缀，输入框里仍可编辑不卡顿 */
const val MAX_SHARED_DRAFT_LENGTH = 4000

/**
 * 纯链接判定：带协议头且整段不含空白。只要求协议头是「字母开头、字母数字与
 * +.- 组成」，避免只在部分平台可用的正则写法（如环视）。
 */
private val pureLinkRegex = Regex("[A-Za-z][A-Za-z0-9+.-]*://\\S+")

/** 整段（去首尾空白后）是不是一个纯链接 */
fun isPureLink(text: String): Boolean = pureLinkRegex.matches(text.trim())

/** 空白行：整行只含空白字符（逐字符判定，不用 \s——它在 JVM 与安卓 ICU 语义不同） */
private fun isBlankLine(line: String): Boolean = line.all { it.isWhitespace() }

/** 连续空行（含只含空白字符的行）压成一个空行；首尾空行随折叠丢弃 */
fun collapseBlankLines(text: String): String {
    val out = StringBuilder()
    var blankRun = 0
    for (line in text.split('\n')) {
        if (isBlankLine(line)) {
            blankRun++
        } else {
            if (out.isNotEmpty()) {
                out.append('\n')
                // 与上一段内容之间有过空行：压成一个空行（即两个换行）
                if (blankRun > 0) out.append('\n')
            }
            out.append(line)
            blankRun = 0
        }
    }
    return out.toString()
}

/** 超长截断保留前缀；断点落在代理对中间时回退到上一个完整码点，不切出半个字符 */
fun truncateSharedDraft(text: String): String {
    if (text.length <= MAX_SHARED_DRAFT_LENGTH) return text
    var end = MAX_SHARED_DRAFT_LENGTH
    if (Character.isHighSurrogate(text[end - 1])) end -= 1
    return text.substring(0, end)
}

/** 去首尾空白、连续空行压成一个、超过上限截断保留前缀 */
fun normalizeSharedText(text: String): String = truncateSharedDraft(collapseBlankLines(text).trim())

/**
 * 分享内容 → 输入框草稿。subject / text 与 Intent.EXTRA_SUBJECT / EXTRA_TEXT
 * 对应（可空）；无可带入内容时返回 null，接线层据此不产生任何暂存。
 */
fun buildSharedDraft(subject: String?, text: String?): String? {
    val body = text?.trim().orEmpty()
    val title = subject?.trim().orEmpty()
    if (body.isEmpty() && title.isEmpty()) return null
    // 标题与正文相同：去重，按仅正文处理
    val duplicated = title.isNotEmpty() && title == body
    // 只有一段纯链接：预填链接本身一行（链接不含空行，跳过折叠，但同样截断）
    if (!duplicated && title.isEmpty() && isPureLink(body)) return truncateSharedDraft(body)
    val joined = when {
        title.isEmpty() || duplicated -> body
        body.isEmpty() -> title
        else -> "$title\n$body"
    }
    return normalizeSharedText(joined)
}

/** 已有草稿非空时把分享内容空一行追加在后（不覆盖用户正在输入的内容）；总长与单条同口径截断 */
fun mergeSharedDraft(current: String, incoming: String): String {
    val trimmedCurrent = current.trim()
    val merged = if (trimmedCurrent.isEmpty()) incoming else "$trimmedCurrent\n\n$incoming"
    return truncateSharedDraft(merged)
}

/** 待带入的分享草稿：自增序号让内容相同的连续两次分享也各自触发一次带入 */
data class PendingShareDraft(
    val draft: String,
    val seq: Long,
)

/**
 * 分享内容的进程内暂存：MainActivity 收到 ACTION_SEND 时入队，主对话页
 * 在界面可见时取走写进输入框。只在内存（进程被杀即丢）。未登录时收到分享
 * 同样先暂存，登录成功进入主对话后带入，带入（take）即清空。
 */
@Singleton
class ShareInboundBus @Inject constructor() {
    private val _pending = MutableStateFlow<PendingShareDraft?>(null)
    val pending: StateFlow<PendingShareDraft?> = _pending.asStateFlow()

    private var seq = 0L

    fun post(draft: String) {
        _pending.value = PendingShareDraft(draft, ++seq)
    }

    /** 取走并清空（一次性：多个订阅者同时收到通知时只有一个拿到内容） */
    @Synchronized
    fun take(): String? {
        val current = _pending.value ?: return null
        _pending.value = null
        return current.draft
    }

    /** 不带入直接丢弃（登出换账号时清理，不跨账号复用） */
    @Synchronized
    fun clear() {
        _pending.value = null
    }
}
