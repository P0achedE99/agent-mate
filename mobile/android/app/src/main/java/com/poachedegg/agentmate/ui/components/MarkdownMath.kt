package com.poachedegg.agentmate.ui.components

/**
 * 公式识别规则：与网站端（web/client/src/lib/chat/markdown.ts 的 inlineMathRule /
 * blockMathRule）同口径，保证同一份回答在两端渲染一致。
 *
 * 行内公式 `$...$`：不跨行、内容去掉定界符后不能为空、原始内容首尾不能是空白
 * （这条把「100$ 到 200$」这类价格写法挡在公式之外）；`\` 转义的字符在内容里跳过。
 * 与网站端的两处实现差异（渲染口径一致）：
 * - 反斜杠转义过的 `\$` 不作为公式起点。网站端由 markdown-it 的转义规则先消费
 *   `\$`，渲染出的是字面 `$`，不会误判成公式；移动端没有这层预处理，靠扫描时
 *   跳过转义过的 `\$` 达到同样的口径，不是移动端更严；
 * - 同一行内成对的 `$$...$$` 也按公式处理（网站端只认行首的块级公式，
 *   流式输出时块级公式常先以段落形态出现，这里保证不退回纯文本）。
 */
internal data class MathSpan(
    /** 在原文中的区间（闭区间，含定界符） */
    val range: IntRange,
    /** 定界符内的公式源文本 */
    val formula: String,
    /** `$$...$$` 的展示型公式 */
    val display: Boolean,
)

internal const val MATH_BLOCK_DELIMITER = "$$"

/** mermaid 围栏代码块的语言标记：渲染成图，失败回退为普通代码块 */
internal fun isMermaidLanguage(language: String): Boolean =
    language.trim().equals("mermaid", ignoreCase = true)

/** 块级公式开栏：行以 `$$` 起头（同段落的行内 `$$` 由行内扫描处理） */
internal fun isMathBlockStart(line: String): Boolean = line.trimStart().startsWith(MATH_BLOCK_DELIMITER)

/** 两个定界符之间的内容是否成立：非空白且原始首尾无空白（与网站端一致） */
// 已知的两端共同口径问题（刻意不改）：中文里不留空格的价格如「共$100，现$80」
// 会被当成公式（内容首尾都不是空白，通过校验）；网站端口径相同，要改必须两端
// 一起改。现状由 MarkdownMathTest 的用例固化。
private fun isAcceptableMathContent(content: String): Boolean =
    content.isNotEmpty() &&
        content.isNotBlank() &&
        !content.first().isWhitespace() &&
        !content.last().isWhitespace()

/**
 * 扫描一段文本里的行内公式（`$...$` 与同一行内的 `$$...$$`）。
 * 纯字符扫描（与网站端逐字符规则一致，而不是一个正则），返回互不重叠的区间列表。
 */
internal fun extractInlineMath(text: String): List<MathSpan> {
    val spans = mutableListOf<MathSpan>()
    var i = 0
    while (i < text.length) {
        if (text[i] != '$' || (i > 0 && text[i - 1] == '\\')) {
            i++
            continue
        }
        // 块级定界符出现在行内：找同一行内的成对 `$$`，找不到就当普通 `$` 继续
        val isBlock = i + 1 < text.length && text[i + 1] == '$'
        val openerLen = if (isBlock) 2 else 1
        var j = i + openerLen
        var close = -1
        while (j < text.length && text[j] != '\n') {
            if (text[j] == '\\') {
                j += 2
                continue
            }
            if (text[j] == '$') {
                if (isBlock && j + 1 < text.length && text[j + 1] == '$') {
                    close = j
                    break
                }
                if (!isBlock) {
                    close = j
                    break
                }
            }
            j++
        }
        if (close == -1) {
            // 没有闭合：整体跳过开头（单个 `$` 留给下一轮当普通字符）
            i += openerLen
            continue
        }
        val content = text.substring(i + openerLen, close)
        if (isAcceptableMathContent(content)) {
            val end = if (isBlock) close + 2 else close + 1
            spans += MathSpan(i until end.coerceAtMost(text.length), content, isBlock)
            i = end
        } else {
            i += openerLen
        }
    }
    return spans
}

/** 块级公式的扫描结果 */
internal data class MathBlockScan(
    /** 公式源文本 */
    val latex: String,
    /** 起栏行之外消费掉的行数（到闭栏行为止） */
    val consumedLines: Int,
    /** 闭栏行 `$$` 之后的剩余文字（保持不丢，由调用方补回段落） */
    val tail: String,
)

/**
 * 块级公式解析：`$$` 起头行到下一个 `$$` 起头行之间的内容。
 * 找不到闭栏返回 null（流式输出中的半截公式与网站端一致地按普通文本显示，
 * 闭合后自动变成图）。
 */
internal fun parseMathBlock(
    openLineRemainder: String,
    followingLines: List<String>,
): MathBlockScan? {
    if (openLineRemainder.isNotEmpty()) {
        // 同一行就有闭合：`$$x$$` 或 `$$x$$ 后续文字`
        val close = openLineRemainder.indexOf(MATH_BLOCK_DELIMITER)
        if (close != -1) {
            val content = openLineRemainder.substring(0, close).trim()
            val tail = openLineRemainder.substring(close + MATH_BLOCK_DELIMITER.length).trim()
            return MathBlockScan(content, 0, tail)
        }
    }
    val closeIndex = followingLines.indexOfFirst { it.trimStart().startsWith(MATH_BLOCK_DELIMITER) }
    if (closeIndex == -1) return null
    val tail = followingLines[closeIndex].trimStart().substring(MATH_BLOCK_DELIMITER.length).trim()
    return MathBlockScan(followingLines.subList(0, closeIndex).joinToString("\n").trim(), closeIndex + 1, tail)
}
