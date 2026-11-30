package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.appendInlineContent
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.ContentCopy
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 对话正文用的轻量 Markdown 渲染（结构自研，公式与图按需引库）。
 *
 * 结构渲染自研的理由不变：代码块要带语言标签和复制按钮、表格要贴合品牌令牌，
 * 第三方 Compose Markdown 库做这类定制都要深度侵入其渲染管线。在自研骨架上，
 * 行内/块级公式与 ```mermaid 围栏代码块一样交给 WebView + assets 内置脚本
 * （KaTeX）离线渲染成位图，失败回退源文本；mermaid 失败回退普通代码块。
 * 其余支持：代码块、行内代码、粗体、斜体、链接、有序/无序列表（含嵌套缩进
 * 与连续编号）、标题、表格（横向滚动）、引用、分隔线；图片语法仍不支持，
 * 剥掉标记保留替代文字。
 */
@Composable
fun MarkdownText(
    content: String,
    modifier: Modifier = Modifier,
) {
    val blocks = remember(content) { parseBlocks(sanitizeUnsupported(content)) }
    Column(modifier = modifier, verticalArrangement = Arrangement.spacedBy(Spacing.xs)) {
        blocks.forEach { block -> RenderBlock(block) }
    }
}

// ---- 块级模型 ----

internal sealed interface Block
internal data class Paragraph(val text: String) : Block
internal data class Heading(val level: Int, val text: String) : Block
internal data class CodeBlock(val language: String, val code: String) : Block
internal data class Quote(val text: String) : Block

/** 块级公式：`$$` 起栏（同行闭合或多行） */
internal data class MathBlock(val latex: String) : Block

/** 列表：条目保留缩进层级与显式编号，被段落隔断后编号也不会从 1 重排 */
internal data class ListBlock(val entries: List<Entry>) : Block {
    data class Entry(
        /** 缩进层级（每 2 个空格一级，0 为顶层） */
        val indentLevel: Int,
        val ordered: Boolean,
        /** 有序条目的显式编号；无序条目为 0 */
        val number: Int,
        val text: String,
    )
}

internal data class TableBlock(val header: List<String>, val rows: List<List<String>>) : Block
internal data object Rule : Block

private val HEADING_REGEX = Regex("^(#{1,6})\\s+(.*)$")
private val LIST_ITEM_REGEX = Regex("^(\\s*)([-*+]|\\d+[.)])\\s+(.*)$")
private val TABLE_DIVIDER_REGEX = Regex("^\\s*\\|?\\s*:?-{2,}[-:|\\s]*$")

// 图片暂不渲染：只剥语法标记、保留替代文字（公式与 mermaid 已真渲染，不再清洗）
private val IMAGE_SYNTAX_REGEX = Regex("!\\[([^\\]]*)\\]\\([^)\\s]*\\)")

/** 不支持语法的清洗：图片只留替代文字 */
internal fun sanitizeUnsupported(content: String): String =
    content.replace(IMAGE_SYNTAX_REGEX) { m -> m.groupValues[1].trim() }

/** 行级解析：把 Markdown 文本拆成块序列 */
internal fun parseBlocks(content: String): List<Block> {
    val lines = content.lines()
    val blocks = mutableListOf<Block>()
    var i = 0
    while (i < lines.size) {
        val line = lines[i]
        when {
            // 围栏代码块
            line.trimStart().startsWith("```") -> {
                val language = line.trim().removePrefix("```").trim()
                val code = StringBuilder()
                i++
                while (i < lines.size && !lines[i].trimStart().startsWith("```")) {
                    code.appendLine(lines[i])
                    i++
                }
                blocks += CodeBlock(language, code.toString().trimEnd('\n'))
                i++ // 跳过收尾 ```
            }
            // 块级公式：$$ 起栏，同行或后续行闭栏；流式中未闭合的按普通段落
            // 显示（与网站端一致），闭合后自动变成渲染图
            isMathBlockStart(line) -> {
                val scan = parseMathBlock(
                    openLineRemainder = line.trimStart().removePrefix(MATH_BLOCK_DELIMITER),
                    followingLines = lines.subList(i + 1, lines.size),
                )
                if (scan != null && scan.latex.isNotBlank()) {
                    blocks += MathBlock(scan.latex)
                    i += 1 + scan.consumedLines
                    if (scan.tail.isNotEmpty()) blocks += Paragraph(scan.tail)
                } else {
                    blocks += Paragraph(line.trim())
                    i++
                }
            }
            HEADING_REGEX.matches(line.trim()) -> {
                val m = HEADING_REGEX.matchEntire(line.trim())!!
                blocks += Heading(m.groupValues[1].length, m.groupValues[2])
                i++
            }
            line.trim().matches(Regex("(-{3,}|\\*{3,}|_{3,})")) -> {
                blocks += Rule
                i++
            }
            // 表格：当前行含 | 且下一行是分隔行
            line.contains('|') && i + 1 < lines.size && TABLE_DIVIDER_REGEX.matches(lines[i + 1]) -> {
                val header = splitTableRow(line)
                i += 2
                val rows = mutableListOf<List<String>>()
                while (i < lines.size && lines[i].contains('|') && lines[i].trim().isNotEmpty()) {
                    rows += splitTableRow(lines[i])
                    i++
                }
                blocks += TableBlock(header, rows)
            }
            // 列表：连续的列表行收进一个块；缩进层级与显式编号逐条保留
            LIST_ITEM_REGEX.matches(line) -> {
                val entries = mutableListOf<ListBlock.Entry>()
                while (i < lines.size) {
                    val m = LIST_ITEM_REGEX.matchEntire(lines[i]) ?: break
                    val marker = m.groupValues[2]
                    val ordered = marker.first().isDigit()
                    entries += ListBlock.Entry(
                        indentLevel = m.groupValues[1].length / 2,
                        ordered = ordered,
                        number = if (ordered) marker.takeWhile { it.isDigit() }.toInt() else 0,
                        text = m.groupValues[3],
                    )
                    i++
                }
                blocks += ListBlock(entries)
            }
            line.trimStart().startsWith(">") -> {
                val quote = StringBuilder()
                while (i < lines.size && lines[i].trimStart().startsWith(">")) {
                    quote.appendLine(lines[i].trimStart().removePrefix(">").trim())
                    i++
                }
                blocks += Quote(quote.toString().trimEnd('\n'))
            }
            line.trim().isEmpty() -> i++
            else -> {
                val para = StringBuilder(line.trim())
                i++
                while (i < lines.size && lines[i].trim().isNotEmpty() &&
                    !lines[i].trimStart().startsWith("```") &&
                    !isMathBlockStart(lines[i]) &&
                    !HEADING_REGEX.matches(lines[i].trim()) &&
                    !LIST_ITEM_REGEX.matches(lines[i]) &&
                    !lines[i].trimStart().startsWith(">")
                ) {
                    para.append('\n').append(lines[i].trim())
                    i++
                }
                blocks += Paragraph(para.toString())
            }
        }
    }
    return blocks
}

internal fun splitTableRow(line: String): List<String> =
    line.trim().trim('|').split('|').map { it.trim() }

@Composable
private fun RenderBlock(block: Block) {
    when (block) {
        is Paragraph -> InlineText(
            text = block.text,
            style = MaterialTheme.typography.bodyLarge,
        )
        is Heading -> InlineText(
            text = block.text,
            style = when (block.level) {
                1 -> MaterialTheme.typography.titleLarge
                2 -> MaterialTheme.typography.titleMedium
                else -> MaterialTheme.typography.titleSmall
            },
        )
        is CodeBlock ->
            if (isMermaidLanguage(block.language)) {
                // mermaid 围栏：离线渲染成图，失败回退普通代码块显示
                MermaidDiagramView(code = block.code, fallback = { CodeBlockView(block) })
            } else {
                CodeBlockView(block)
            }
        is MathBlock -> MathBlockView(latex = block.latex)
        is Quote -> Surface(
            shape = RoundedCornerShape(Radii.control),
            color = MaterialTheme.colorScheme.surfaceContainerHighest,
            modifier = Modifier.fillMaxWidth(),
        ) {
            InlineText(
                text = block.text,
                style = MaterialTheme.typography.bodyMedium,
                modifier = Modifier.padding(horizontal = Spacing.sm, vertical = Spacing.xs),
            )
        }
        is ListBlock -> Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
            block.entries.forEach { entry ->
                Row {
                    // 嵌套层级用固定步进缩进保留
                    Spacer(Modifier.width(Spacing.md * entry.indentLevel))
                    Text(
                        text = if (entry.ordered) "${entry.number}." else "•",
                        style = MaterialTheme.typography.bodyLarge,
                        modifier = Modifier.padding(end = Spacing.xs),
                    )
                    InlineText(text = entry.text, style = MaterialTheme.typography.bodyLarge)
                }
            }
        }
        is TableBlock -> TableView(block)
        Rule -> HorizontalDivider(
            modifier = Modifier.padding(vertical = Spacing.xxs),
            color = MaterialTheme.colorScheme.outlineVariant,
        )
    }
}

/** 代码块：语言标签 + 复制按钮 + 等宽正文，横向可滚动 */
@Composable
private fun CodeBlockView(block: CodeBlock) {
    val context = androidx.compose.ui.platform.LocalContext.current
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(start = Spacing.sm, end = Spacing.xxs, top = Spacing.xxs),
                verticalAlignment = androidx.compose.ui.Alignment.CenterVertically,
            ) {
                Text(
                    text = block.language.ifEmpty { "text" },
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.weight(1f),
                )
                IconButton(onClick = {
                    val cm = context.getSystemService(android.content.Context.CLIPBOARD_SERVICE)
                        as android.content.ClipboardManager
                    cm.setPrimaryClip(
                        android.content.ClipData.newPlainText("code", block.code),
                    )
                }) {
                    Icon(
                        Icons.Outlined.ContentCopy,
                        contentDescription = androidx.compose.ui.res.stringResource(R.string.common_copy),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.height(18.dp),
                    )
                }
            }
            Text(
                text = block.code,
                style = MaterialTheme.typography.bodySmall.copy(
                    fontFamily = FontFamily.Monospace,
                    lineHeight = 18.sp,
                ),
                modifier = Modifier
                    .fillMaxWidth()
                    .horizontalScroll(rememberScrollState())
                    .padding(horizontal = Spacing.sm, vertical = Spacing.xs),
            )
        }
    }
}

/** 单元格统一的最小/最大宽度：窄了保住列感，超长折行不至于把表撑到天宽 */
private val TABLE_CELL_MIN_WIDTH = 88.dp
private val TABLE_CELL_MAX_WIDTH = 280.dp

/** 表格：列宽随内容、整体横向滚动（等分挤压的长表格在手机上读不了） */
@Composable
private fun TableView(block: TableBlock) {
    val dividerColor = MaterialTheme.colorScheme.outlineVariant
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier
                .horizontalScroll(rememberScrollState())
                .padding(Spacing.xs),
        ) {
            Row(
                modifier = Modifier.drawBehind {
                    // 滚动容器里 fillMaxWidth 会被无限宽度约束吞掉，分隔线画在行自身宽度上
                    drawLine(
                        color = dividerColor,
                        start = Offset(0f, size.height - 0.5f),
                        end = Offset(size.width, size.height - 0.5f),
                        strokeWidth = 1.dp.toPx(),
                    )
                },
            ) {
                block.header.forEach { cell ->
                    InlineText(
                        text = cell,
                        style = MaterialTheme.typography.labelMedium,
                        modifier = Modifier
                            .widthIn(min = TABLE_CELL_MIN_WIDTH, max = TABLE_CELL_MAX_WIDTH)
                            .padding(horizontal = Spacing.xxs, vertical = 2.dp),
                    )
                }
            }
            block.rows.forEachIndexed { rowIndex, row ->
                Row(
                    modifier = if (rowIndex < block.rows.lastIndex) {
                        Modifier.drawBehind {
                            drawLine(
                                color = dividerColor.copy(alpha = 0.5f),
                                start = Offset(0f, size.height - 0.5f),
                                end = Offset(size.width, size.height - 0.5f),
                                strokeWidth = 1.dp.toPx(),
                            )
                        }
                    } else {
                        Modifier
                    },
                ) {
                    row.forEach { cell ->
                        InlineText(
                            text = cell,
                            style = MaterialTheme.typography.bodySmall,
                            modifier = Modifier
                                .widthIn(min = TABLE_CELL_MIN_WIDTH, max = TABLE_CELL_MAX_WIDTH)
                                .padding(horizontal = Spacing.xxs, vertical = 2.dp),
                        )
                    }
                }
            }
        }
    }
}


// ---- 行内渲染 ----

/**
 * 裸链接候选的字符集：空白、引号、右中括号与中文标点不进候选（中文标点与后文
 * 不算进网址）；右圆括号允许进候选，配对与否交给 resolveBareUrlLength 精修。
 */
private const val BARE_LINK_CHARS = """[^\s<>"'，。、；：！？…）》」』】\]]"""

/** 裸链接候选（顶层与粗体/斜体内扫描共用同一份正则，口径一致） */
private val BARE_LINK_REGEX = Regex("https?://$BARE_LINK_CHARS+")

private val INLINE_REGEX = Regex(
    "`([^`\\n]+)`" + // 行内代码
        "|\\*\\*([^*\\n]+)\\*\\*" + // 粗体
        "|\\*([^*\\n]+)\\*" + // 斜体
        "|\\[([^\\]]+)\\]\\(([^)\\s]+)\\)" + // [文字](链接)：分组 4 = 文字，5 = 链接
        "|(https?://$BARE_LINK_CHARS+)", // 裸链接：分组 6
)

/** 行内片段种类：与 INLINE_REGEX 的分组顺序和公式的对应关系 */
private const val PIECE_CODE = 0
private const val PIECE_BOLD = 1
private const val PIECE_ITALIC = 2
private const val PIECE_LINK = 3
private const val PIECE_MATH = 4

/** 结尾这些 ASCII 标点不进网址（句点、逗号等收尾符号） */
private const val TRAILING_URL_PUNCTUATION = ".,;:!?"

/**
 * 裸链接候选精修：返回真实网址的长度（候选从 https:// 起）。
 * - 未配对的收尾 `)` 直接结束网址，配对内的 `)` 保留（…/Foo_(bar) 不被截断）；
 * - 结尾悬空的 `(` 连同其后内容回退（括号不配对就不算网址的一部分）；
 * - 结尾的 ASCII 标点不算进网址；
 * - scheme 之后剩不下实质内容的候选返回 0（整个候选当普通文本）。
 * 中文标点已在候选字符集里排除，这里无需再处理。
 */
internal fun resolveBareUrlLength(candidate: String): Int {
    var depth = 0
    val openPositions = mutableListOf<Int>()
    var end = candidate.length
    scan@ for (i in candidate.indices) {
        when (candidate[i]) {
            '(' -> {
                depth += 1
                openPositions += i
            }
            ')' -> {
                if (depth == 0) {
                    end = i
                    break@scan
                }
                depth -= 1
                openPositions.removeAt(openPositions.size - 1)
            }
        }
    }
    var length = if (depth > 0 && openPositions.isNotEmpty()) openPositions.last() else end
    while (length > 0 && candidate[length - 1] in TRAILING_URL_PUNCTUATION) length -= 1
    val schemeEnd = candidate.indexOf("//")
    val minimum = if (schemeEnd >= 0) schemeEnd + 2 else 0
    return if (length > minimum) length else 0
}

/** 行内标记（样式或公式）在原文里占的一段区间 */
private data class InlinePiece(
    val range: IntRange,
    val kind: Int,
    val match: MatchResult? = null,
    val mathIndex: Int = -1,
    /** 裸链接片段精修后的真实网址；非裸链接片段为 null */
    val bareUrl: String? = null,
)

/** 可点击的链接区间：构建时记录区间与网址，点击手势在显示层按落点查表 */
internal data class InlineLink(
    /** 链接文字在 AnnotatedString 里的区间（含两端） */
    val range: IntRange,
    val url: String,
)

/** 行内构建结果：AnnotatedString、全部公式（含外层标记里的嵌套公式）与链接区间 */
internal class InlineBuildResult(
    val annotated: AnnotatedString,
    val mathSpans: List<MathSpan>,
    val links: List<InlineLink>,
)

/** 落点字符偏移落在哪个链接区间里；不在任何链接里返回 null（纯函数，便于单测） */
internal fun resolveLinkAt(links: List<InlineLink>, offset: Int): String? =
    links.firstOrNull { offset >= it.range.first && offset <= it.range.last }?.url

/** 行内样式文本：粗体/斜体/行内代码/链接/公式；链接只做样式，点击由显示层手势处理 */
@Composable
private fun InlineText(
    text: String,
    style: androidx.compose.ui.text.TextStyle,
    modifier: Modifier = Modifier,
) {
    val codeBackground = MaterialTheme.colorScheme.surfaceContainerHighest
    val linkStyle = SpanStyle(
        color = MaterialTheme.colorScheme.primary,
        textDecoration = TextDecoration.Underline,
    )
    val uriHandler = LocalUriHandler.current
    val openLinkTemplate = stringResource(R.string.markdown_link_open_action)
    val built = remember(text, codeBackground, linkStyle) {
        buildInline(text, codeBackground, linkStyle)
    }
    val inlineContent = if (built.mathSpans.isEmpty()) {
        emptyMap()
    } else {
        rememberMathInlineContents(built.mathSpans, style)
    }
    var layoutResult by remember { mutableStateOf<androidx.compose.ui.text.TextLayoutResult?>(null) }
    androidx.compose.foundation.text.BasicText(
        text = built.annotated,
        style = style.copy(
            color = style.color.takeIf { it != androidx.compose.ui.graphics.Color.Unspecified }
                ?: MaterialTheme.colorScheme.onSurface,
        ),
        onTextLayout = { layoutResult = it },
        modifier = modifier
            .pointerInput(built.links) {
                // 只响应点击：detectTapGestures 的 onTap 在长按后不触发，长按留给
                // 消息级操作（复制/编辑菜单），不再顺带打开浏览器
                detectTapGestures { position ->
                    val layout = layoutResult ?: return@detectTapGestures
                    val offset = layout.getOffsetForPosition(position)
                    resolveLinkAt(built.links, offset)?.let { url ->
                        runCatching { uriHandler.openUri(url) }
                    }
                }
            }
            .semantics {
                // 读屏用户没有落点手势，链接只剩样式时对读屏不可用：把每条链接
                // 登记成可激活的无障碍动作（同一网址只登记一次）
                customActions = built.links.map { it.url }.distinct().map { url ->
                    CustomAccessibilityAction(openLinkTemplate.format(url)) {
                        runCatching { uriHandler.openUri(url) }.isSuccess
                    }
                }
            },
        inlineContent = inlineContent,
    )
}

/**
 * 把行内标记编译成带样式与公式占位的 AnnotatedString。
 * 粗体、斜体、链接的外层片段吃掉整个区间后，在其内部再扫一遍公式——否则
 * `**$E=mc^2$**` 会显示成带 `$` 的原文。
 */
internal fun buildInline(
    text: String,
    codeBackground: androidx.compose.ui.graphics.Color,
    linkStyle: SpanStyle,
): InlineBuildResult {
    val allSpans = extractInlineMath(text).toMutableList()
    val links = mutableListOf<InlineLink>()
    val regexPieces = mutableListOf<InlinePiece>()
    INLINE_REGEX.findAll(text).forEach { match ->
        val kind = when {
            match.groupValues[1].isNotEmpty() -> PIECE_CODE
            match.groupValues[2].isNotEmpty() -> PIECE_BOLD
            match.groupValues[3].isNotEmpty() -> PIECE_ITALIC
            else -> PIECE_LINK
        }
        regexPieces += InlinePiece(match.range, kind, match = match)
    }
    // 裸链接候选先精修成真实网址再进片段序列：括号按配对收尾、结尾 ASCII 标点与
    // 中文标点不算进网址（精修掉的尾巴自然留在候选之后的普通文本里）；剩不下
    // 实质内容的候选整个撤掉片段，按普通文本流出
    val pieces = mutableListOf<InlinePiece>()
    for (piece in regexPieces) {
        val match = piece.match
        if (piece.kind != PIECE_LINK || match == null || match.groupValues[4].isNotEmpty()) {
            pieces += piece
            continue
        }
        val candidate = match.groupValues[6]
        val take = resolveBareUrlLength(candidate)
        if (take > 0) {
            pieces += piece.copy(
                range = piece.range.first until (piece.range.first + take),
                bareUrl = candidate.substring(0, take),
            )
        }
    }
    allSpans.forEachIndexed { index, span ->
        pieces += InlinePiece(span.range, PIECE_MATH, mathIndex = index)
    }
    // 按起点排序、先到先得：公式嵌在粗体/代码等外层标记里时，外层片段让位，
    // 保证同一区间只按一种规则解释（扫描顺序与网站端一致）
    pieces.sortBy { it.range.first }
    val annotated = buildAnnotatedString {
        var cursor = 0
        for (piece in pieces) {
            if (piece.range.first < cursor) continue
            if (piece.range.first > cursor) append(text.substring(cursor, piece.range.first))
            val groups = piece.match?.groupValues
            when (piece.kind) {
                PIECE_CODE -> {
                    // 行内代码：等宽 + 面板底色；代码整体吃掉区间，内部不再扫公式
                    pushStyle(SpanStyle(fontFamily = FontFamily.Monospace, background = codeBackground))
                    append(groups!![1])
                    pop()
                }
                PIECE_BOLD -> appendStyledWithMath(
                    groups!![2],
                    SpanStyle(fontWeight = FontWeight.Bold),
                    linkStyle,
                    allSpans,
                    links,
                )
                PIECE_ITALIC -> appendStyledWithMath(
                    groups!![3],
                    SpanStyle(fontStyle = FontStyle.Italic),
                    linkStyle,
                    allSpans,
                    links,
                )
                PIECE_LINK -> {
                    // [文字](链接)：文字分组 4、链接分组 5；裸链接走精修后的
                    // bareUrl（候选的结尾标点不进区间，自然留在后续文本里）
                    val label = groups!![4]
                    if (label.isNotEmpty()) {
                        appendLinkedWithMath(label, groups[5], linkStyle, allSpans, links)
                    } else {
                        piece.bareUrl?.let { url -> appendStyledSegment(url, linkStyle, links, url) }
                    }
                }
                else -> {
                    // 公式：占位符交给 inlineContent 渲成位图；位图未就绪时显示公式源文本
                    appendInlineContent(MATH_INLINE_ID_PREFIX + piece.mathIndex, allSpans[piece.mathIndex].formula)
                }
            }
            cursor = piece.range.last + 1
        }
        if (cursor < text.length) append(text.substring(cursor))
    }
    return InlineBuildResult(annotated, allSpans, links)
}

/**
 * 外层样式片段（粗体/斜体）内部再扫一遍公式与裸链接：文字段套外层样式、
 * 公式段出占位、裸链接登记可点区间（加粗里的链接也能点击）。
 */
private fun androidx.compose.ui.text.AnnotatedString.Builder.appendStyledWithMath(
    inner: String,
    style: SpanStyle,
    linkStyle: SpanStyle,
    allSpans: MutableList<MathSpan>,
    links: MutableList<InlineLink>,
) {
    pushStyle(style)
    appendSegmentsWithMath(inner, extractInlineMath(inner), allSpans) { segment ->
        appendTextSegmentWithLinks(segment, linkStyle, links)
    }
    pop()
}

/**
 * 在一段纯文本里找裸链接：网址段带链接样式并登记区间，候选精修剩下的尾巴
 * （结尾标点等）按普通文本流出。
 */
private fun androidx.compose.ui.text.AnnotatedString.Builder.appendTextSegmentWithLinks(
    segment: String,
    linkStyle: SpanStyle,
    links: MutableList<InlineLink>,
) {
    var cursor = 0
    for (match in BARE_LINK_REGEX.findAll(segment)) {
        if (match.range.first > cursor) append(segment.substring(cursor, match.range.first))
        val candidate = match.value
        val take = resolveBareUrlLength(candidate)
        if (take > 0) {
            val url = candidate.substring(0, take)
            appendStyledSegment(url, linkStyle, links, url)
            if (take < candidate.length) append(candidate.substring(take))
        } else {
            append(candidate)
        }
        cursor = match.range.last + 1
    }
    if (cursor < segment.length) append(segment.substring(cursor))
}

/** 链接文字内部同样再扫公式：文字段带链接样式并登记可点区间，公式占位不参与点击 */
private fun androidx.compose.ui.text.AnnotatedString.Builder.appendLinkedWithMath(
    label: String,
    url: String,
    linkStyle: SpanStyle,
    allSpans: MutableList<MathSpan>,
    links: MutableList<InlineLink>,
) {
    appendSegmentsWithMath(label, extractInlineMath(label), allSpans) { segment ->
        appendStyledSegment(segment, linkStyle, links, url)
    }
}

/** 输出一段带指定样式的文字并登记它对应的链接区间 */
private fun androidx.compose.ui.text.AnnotatedString.Builder.appendStyledSegment(
    segment: String,
    linkStyle: SpanStyle,
    links: MutableList<InlineLink>,
    url: String,
) {
    val start = length
    pushStyle(linkStyle)
    append(segment)
    pop()
    if (length > start) links += InlineLink(start..(length - 1), url)
}

/** 逐段输出：公式占位（登记进 allSpans）与公式之间的文字段交给 wrapText 装饰 */
private fun androidx.compose.ui.text.AnnotatedString.Builder.appendSegmentsWithMath(
    inner: String,
    spans: List<MathSpan>,
    allSpans: MutableList<MathSpan>,
    wrapText: androidx.compose.ui.text.AnnotatedString.Builder.(String) -> Unit,
) {
    var cursor = 0
    for (span in spans) {
        if (span.range.first > cursor) wrapText(inner.substring(cursor, span.range.first))
        // 全局序号即 inlineContent 的占位 id，与 rememberMathInlineContents 对齐
        appendInlineContent(MATH_INLINE_ID_PREFIX + allSpans.size, span.formula)
        allSpans += span
        cursor = span.range.last + 1
    }
    if (cursor < inner.length) wrapText(inner.substring(cursor))
}
