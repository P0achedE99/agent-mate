// export_word_md.go：对话导出专用的轻量 Markdown 解析。
//
// 只覆盖助手回答里常见的结构（标题、列表、引用、围栏代码块、表格、行内
// 加粗 / 斜体 / 删除线 / 行内代码 / 链接 / 图片 / 裸 URL），目标是把 Markdown
// 标记转成 Word 结构而不是保真还原 CommonMark——嵌套强调、脚注等罕见结构
// 按「剥掉标记、保留文字」兜底，不让符号原样出现在导出文档里。技术回答里
// 的 ->、=>、>=、a < b、泛型尖括号是正文不是标记：标签剥离只针对形态完整
// 的 HTML 标签，且从不作用于行内代码跨度。
package chat

import (
	"regexp"
	"strings"
)

// mdBlock 是解析出的一个块级结构。
type mdBlock struct {
	Kind   string // heading / paragraph / list / quote / code / table
	Level  int    // heading 的级别（1-4，更深按 4 处理）
	Lang   string // code 块的语言名（围栏标记后缀）
	Text   string // code 块的原始正文
	Runs   []docxRun
	Items  []mdListItem
	Header []string
	Rows   [][]string
}

// mdListItem 是列表项：Level 为缩进层级（0 起）；Ordered 时 No 用源序号
// （标记里写的数字），嵌套异类子列表不打乱外层编号。
type mdListItem struct {
	Level   int
	Ordered bool
	No      int
	Runs    []docxRun
}

// inlineScanWindow 是行内标记（成对符号）的回溯扫描上限（字节）：缺少
// 闭合符号时不再扫到行尾，防止病态输入退化成 O(n²)。
const inlineScanWindow = 2048

// parseMarkdownBlocks 把 Markdown 文本切成块级结构。整段不认识的输入按
// 段落兜底，保证内容不丢。CRLF 先归一成 LF，代码块与列表续行都不受影响。
func parseMarkdownBlocks(content string) []mdBlock {
	lines := strings.Split(normalizeNewlines(content), "\n")
	var blocks []mdBlock
	i := 0
	for i < len(lines) {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			i++
			continue
		}
		// 围栏代码块（未闭合时读到文末）
		if strings.HasPrefix(trimmed, "```") {
			lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			i++
			var code []string
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
				code = append(code, lines[i])
				i++
			}
			if i < len(lines) {
				i++ // 跳过闭合围栏
			}
			blocks = append(blocks, mdBlock{Kind: "code", Lang: lang, Text: strings.Join(code, "\n")})
			continue
		}
		// ATX 标题（# 到 ######，超过 4 级按 4 级渲染）
		if level, text := headingOf(line); level > 0 {
			if level > 4 {
				level = 4
			}
			blocks = append(blocks, mdBlock{Kind: "heading", Level: level, Runs: parseInline(text)})
			i++
			continue
		}
		// 引用块：合并连续的 > 行，行间用段内换行衔接
		if strings.HasPrefix(trimmed, ">") {
			var texts []string
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				if !strings.HasPrefix(t, ">") {
					break
				}
				texts = append(texts, strings.TrimPrefix(strings.TrimPrefix(t, ">"), " "))
				i++
			}
			blocks = append(blocks, mdBlock{Kind: "quote", Runs: inlineLines(texts)})
			continue
		}
		// 表格：表头行 + 下一行分隔行（| --- |），随后收集连续的数据行
		if cells, ok := tableRowOf(line); ok && i+1 < len(lines) && isTableSeparator(lines[i+1]) {
			header := cells
			i += 2
			var rows [][]string
			for i < len(lines) {
				c, ok := tableRowOf(lines[i])
				if !ok {
					break
				}
				rows = append(rows, c)
				i++
			}
			blocks = append(blocks, mdBlock{Kind: "table", Header: header, Rows: rows})
			continue
		}
		// 列表（含嵌套与异类子列表）：收集连续的列表行
		if _, _, _, _, ok := listItemOf(line); ok {
			items, next := collectListItems(lines, i)
			i = next
			blocks = append(blocks, mdBlock{Kind: "list", Items: items})
			continue
		}
		// 水平线：转成空档（内容无信息量，不值得造一条 Word 分隔段）
		if isHorizontalRule(trimmed) {
			i++
			continue
		}
		// 段落：收集到空行或下一个块标记为止；行间保留硬换行
		var para []string
		for i < len(lines) {
			t := lines[i]
			tt := strings.TrimSpace(t)
			if tt == "" || strings.HasPrefix(tt, "```") || strings.HasPrefix(tt, ">") ||
				strings.HasPrefix(tt, "#") {
				break
			}
			if _, _, _, _, ok := listItemOf(t); ok {
				break
			}
			if _, ok := tableRowOf(t); ok {
				break
			}
			if isHorizontalRule(tt) {
				break
			}
			para = append(para, t)
			i++
		}
		if len(para) > 0 {
			blocks = append(blocks, mdBlock{Kind: "paragraph", Runs: inlineLines(para)})
		}
	}
	return blocks
}

// normalizeNewlines 把 CRLF 与孤立 CR 归一成 LF，后续按行切分不受换行
// 风格影响（代码块里也不会残留 \r）。
func normalizeNewlines(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// headingOf 识别 ATX 标题，返回级别（1-6）与去标记后的文本；非标题返回 0。
func headingOf(line string) (int, string) {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "#") {
		return 0, ""
	}
	n := 0
	for n < len(t) && t[n] == '#' {
		n++
	}
	// 全是 #（无空格分隔）不是标题
	if n > 6 || n >= len(t) || (t[n] != ' ' && t[n] != '\t') {
		return 0, ""
	}
	return n, strings.TrimSpace(t[n:])
}

// tableRowOf 识别一行表格行（| a | b |），拆出单元格；\| 是字面竖线不拆
// 列。非表格行返回 false。
func tableRowOf(line string) ([]string, bool) {
	t := strings.TrimSpace(line)
	if len(t) < 2 || !strings.HasPrefix(t, "|") || !strings.HasSuffix(t, "|") {
		return nil, false
	}
	cells := splitTableCells(t[1 : len(t)-1])
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells, true
}

// splitTableCells 按未转义的 | 拆单元格：\| 还原成字面 |，其他反斜杠
// 原样保留。
func splitTableCells(inner string) []string {
	cells := []string{}
	var b strings.Builder
	escaped := false
	for _, r := range inner {
		switch {
		case escaped:
			if r != '|' {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == '|':
			cells = append(cells, strings.TrimSpace(b.String()))
			b.Reset()
		default:
			b.WriteRune(r)
		}
	}
	if escaped {
		b.WriteByte('\\') // 行尾孤立的 \ 按字面保留
	}
	cells = append(cells, strings.TrimSpace(b.String()))
	return cells
}

// isTableSeparator 判断表格的分隔行（| --- | :---: |）。
func isTableSeparator(line string) bool {
	t := strings.TrimSpace(line)
	hasDash, hasBar := false, false
	for _, r := range t {
		switch r {
		case '-':
			hasDash = true
		case '|', ':', ' ':
			if r == '|' {
				hasBar = true
			}
		default:
			return false
		}
	}
	return hasDash && hasBar
}

// listItemOf 识别列表行：返回去掉标记后的内容、缩进层级、是否有序与
// 源序号（有序标记里写的数字，导出文档直接用它，嵌套不打乱外层编号）。
// 缩进每 2 个空格算一层，最深 4 层。
func listItemOf(line string) (content string, level int, ordered bool, no int, ok bool) {
	rest := line
	indent := 0
	for strings.HasPrefix(rest, " ") {
		indent++
		rest = rest[1:]
	}
	switch {
	case strings.HasPrefix(rest, "- "), strings.HasPrefix(rest, "* "), strings.HasPrefix(rest, "+ "):
		return strings.TrimSpace(rest[2:]), indent / 2, false, 0, true
	default:
		// 有序标记：数字 + . 或 )
		j := 0
		for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
			j++
		}
		if j == 0 || j >= len(rest) || (rest[j] != '.' && rest[j] != ')') {
			return "", 0, false, 0, false
		}
		if j+1 >= len(rest) || (rest[j+1] != ' ' && rest[j+1] != '\t') {
			return "", 0, false, 0, false
		}
		no = 0
		for k := 0; k < j; k++ {
			no = no*10 + int(rest[k]-'0')
		}
		if no <= 0 {
			return "", 0, false, 0, false
		}
		return strings.TrimSpace(rest[j+2:]), indent / 2, true, no, true
	}
}

// collectListItems 从 start 行起收集连续的列表行：异类标记的嵌套子列表
// 属于同一块（有序项直接用源序号，不从 1 重排）；缩进的非列表续行并入
// 上一个列表项；隔一个空行的松散列表也算同块。
func collectListItems(lines []string, start int) ([]mdListItem, int) {
	items := []mdListItem{}
	i := start
	for i < len(lines) {
		content, level, ordered, no, ok := listItemOf(lines[i])
		if !ok {
			break
		}
		if level > 4 {
			level = 4
		}
		runs := parseInline(content)
		i++
		// 续行：空行（下一行仍是列表项或缩进续行时）与缩进的非列表行
		// 都并入本项，行间用段内换行衔接
		for i < len(lines) {
			t := lines[i]
			if strings.TrimSpace(t) == "" {
				if i+1 < len(lines) {
					nt := lines[i+1]
					if _, _, _, _, ok2 := listItemOf(nt); ok2 || strings.HasPrefix(nt, " ") {
						runs = append(runs, docxRun{Break: true})
						i++
						continue
					}
				}
				break
			}
			if !strings.HasPrefix(t, " ") {
				break
			}
			if _, _, _, _, ok2 := listItemOf(t); ok2 {
				break // 缩进的列表行：新的一项，交回外层
			}
			runs = append(runs, docxRun{Break: true})
			runs = append(runs, parseInline(strings.TrimSpace(t))...)
			i++
		}
		items = append(items, mdListItem{Level: level, Ordered: ordered, No: no, Runs: runs})
	}
	return items, i
}

// isHorizontalRule 判断水平线（---、***、___，允许夹空格）。
func isHorizontalRule(t string) bool {
	if len(t) < 3 {
		return false
	}
	var mark byte
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c == ' ' {
			continue
		}
		if c != '-' && c != '*' && c != '_' {
			return false
		}
		if mark == 0 {
			mark = c
		} else if c != mark {
			return false
		}
	}
	return mark != 0
}

// inlineLines 把多行文本合成一组行内 run：行间用段内硬换行衔接。
func inlineLines(lines []string) []docxRun {
	var runs []docxRun
	for i, line := range lines {
		if i > 0 {
			runs = append(runs, docxRun{Break: true})
		}
		runs = append(runs, parseInline(line)...)
	}
	return runs
}

// parseInline 把一行 Markdown 行内标记解析成带样式的 run 序列。行内代码
// 跨度先切分出来（内容原样保留：不剥标签、不解实体、不解析标记），其余
// 片段再做标签剥离、实体解码与标记解析；链接保留文字、URL 加括号附后。
func parseInline(s string) []docxRun {
	runs := []docxRun{}
	for {
		start := strings.IndexByte(s, '`')
		if start < 0 {
			return append(runs, parseInlineSegment(s)...)
		}
		end := indexByteWithin(s, start+1, '`', inlineScanWindow)
		if end < 0 {
			// 未闭合的反引号按普通文字处理
			return append(runs, parseInlineSegment(s)...)
		}
		runs = append(runs, parseInlineSegment(s[:start])...)
		runs = append(runs, docxRun{Text: s[start+1 : end], Code: true})
		s = s[end+1:]
	}
}

// parseInlineSegment 解析一个不含完整代码跨度的片段。
func parseInlineSegment(s string) []docxRun {
	s = decodeEntities(stripHTMLTags(s))
	rs := []rune(s)
	runs := []docxRun{}
	var buf []rune
	flush := func() {
		if len(buf) > 0 {
			runs = append(runs, docxRun{Text: string(buf)})
			buf = buf[:0]
		}
	}
	i := 0
	for i < len(rs) {
		matched := false
		switch rs[i] {
		case '~':
			if runeHasPrefix(rs, i, "~~") {
				if end := runeIndexSeqWithin(rs, i+2, "~~", inlineScanWindow); end > i {
					flush()
					runs = append(runs, docxRun{Text: string(rs[i+2 : end]), Strike: true})
					i = end + 2
					matched = true
				}
			}
		case '*':
			if runeHasPrefix(rs, i, "**") {
				if end := runeIndexSeqWithin(rs, i+2, "**", inlineScanWindow); end > i && !isSpaceRune(rs[i+2]) {
					flush()
					runs = append(runs, docxRun{Text: string(rs[i+2 : end]), Bold: true})
					i = end + 2
					matched = true
				}
			} else if i+1 < len(rs) && !isSpaceRune(rs[i+1]) {
				if end := runeIndexRuneWithin(rs, i+1, '*', inlineScanWindow); end > i && !isSpaceRune(rs[end-1]) {
					flush()
					runs = append(runs, docxRun{Text: string(rs[i+1 : end]), Italic: true})
					i = end + 1
					matched = true
				}
			}
		case '_':
			// 下划线强调要求词边界（snake_case_file 不当成斜体）
			if i+1 < len(rs) && !isSpaceRune(rs[i+1]) && (i == 0 || !isAlnumRune(rs[i-1])) {
				if end := runeIndexRuneWithin(rs, i+1, '_', inlineScanWindow); end > i && !isSpaceRune(rs[end-1]) &&
					(end+1 >= len(rs) || !isAlnumRune(rs[end+1])) {
					flush()
					runs = append(runs, docxRun{Text: string(rs[i+1 : end]), Italic: true})
					i = end + 1
					matched = true
				}
			}
		case '!':
			if image, end, ok := imageOf(rs, i); ok {
				flush()
				runs = append(runs, docxRun{Text: "[图片: " + image.text + "]", Meta: true})
				if image.url != "" {
					runs = append(runs, docxRun{Text: " (" + image.url + ")", Link: true})
				}
				i = end
				matched = true
			}
		case '[':
			if link, end, ok := linkOf(rs, i); ok {
				flush()
				runs = append(runs, docxRun{Text: link.text, Link: true})
				if link.url != "" {
					runs = append(runs, docxRun{Text: " (" + link.url + ")", Link: true})
				}
				i = end
				matched = true
			}
		case 'h':
			if end, ok := autoLinkOf(rs, i); ok {
				flush()
				runs = append(runs, docxRun{Text: string(rs[i:end]), Link: true})
				i = end
				matched = true
			}
		}
		if !matched {
			buf = append(buf, rs[i])
			i++
		}
	}
	flush()
	return runs
}

// inlineRef 是行内链接 / 图片解析出的「文字 + URL」。
type inlineRef struct {
	text string
	url  string
}

// linkOf 解析 [文字](URL)，返回 end 为消费后的下一个下标。闭合符号的
// 搜索都限幅：缺 ] 或 ) 的病态输入不会退化成 O(n²)。
func linkOf(rs []rune, i int) (inlineRef, int, bool) {
	closeIdx := runeIndexRuneWithin(rs, i+1, ']', inlineScanWindow)
	if closeIdx <= i {
		return inlineRef{}, 0, false
	}
	if closeIdx+1 >= len(rs) || rs[closeIdx+1] != '(' {
		return inlineRef{}, 0, false
	}
	end := runeIndexRuneWithin(rs, closeIdx+2, ')', inlineScanWindow)
	if end <= closeIdx+1 {
		return inlineRef{}, 0, false
	}
	return inlineRef{string(rs[i+1 : closeIdx]), string(rs[closeIdx+2 : end])}, end + 1, true
}

// imageOf 解析 ![替代文字](URL)，结构与链接一致（text 是替代文字）。
func imageOf(rs []rune, i int) (inlineRef, int, bool) {
	if i+1 >= len(rs) || rs[i+1] != '[' {
		return inlineRef{}, 0, false
	}
	return linkOf(rs, i+1)
}

// autoLinkOf 识别裸 URL（http:// / https://），到空白或右括号为止。
func autoLinkOf(rs []rune, i int) (int, bool) {
	if !runeHasPrefix(rs, i, "http://") && !runeHasPrefix(rs, i, "https://") {
		return 0, false
	}
	end := i
	for end < len(rs) && !isSpaceRune(rs[end]) && rs[end] != ')' && rs[end] != ']' {
		end++
	}
	if end == i {
		return 0, false
	}
	return end, true
}

// htmlTagPattern 只匹配形态完整的 HTML 标签（< 或 </ 后紧跟字母、到 >
// 结束）。孤立的 < / >、a < b、->、>= 这类正文不会被当成标签。
var htmlTagPattern = regexp.MustCompile(`</?[A-Za-z][^<>]*>`)

// stripHTMLTags 剥掉行内 HTML 标签（模型偶尔会夹 <b> 之类的标记），标签
// 之间的文字保留；形态不完整或不成对的尖括号一律原样保留。
func stripHTMLTags(s string) string {
	if !strings.ContainsAny(s, "<>") {
		return s
	}
	return htmlTagPattern.ReplaceAllString(s, "")
}

// htmlEntities 把常见命名 / 数字实体还原成字符（导出时 xmlEscape 还会按需
// 再转义，不会破坏 XML）；&nbsp; 归一成普通空格，文档里不留不可见字符。
var htmlEntities = strings.NewReplacer(
	"&lt;", "<",
	"&gt;", ">",
	"&quot;", "\"",
	"&apos;", "'",
	"&#39;", "'",
	"&nbsp;", " ",
	"&amp;", "&",
)

// decodeEntities 还原正文里的 HTML 实体。
func decodeEntities(s string) string {
	if !strings.ContainsRune(s, '&') {
		return s
	}
	return htmlEntities.Replace(s)
}

// indexByteWithin 在 from 起的 window 字节内找 ASCII 字符，找不到返回 -1。
func indexByteWithin(s string, from int, mark byte, window int) int {
	limit := from + window
	if limit > len(s) || limit < from {
		limit = len(s)
	}
	if idx := strings.IndexByte(s[from:limit], mark); idx >= 0 {
		return from + idx
	}
	return -1
}

// runeIndexRuneWithin 在 from 起的 window 个 rune 内找单个 rune。
func runeIndexRuneWithin(rs []rune, from int, mark rune, window int) int {
	limit := from + window
	if limit > len(rs) || limit < from {
		limit = len(rs)
	}
	for i := from; i < limit; i++ {
		if rs[i] == mark {
			return i
		}
	}
	return -1
}

// runeIndexSeqWithin 在 from 起的 window 个 rune 内找一段连续 rune 序列。
func runeIndexSeqWithin(rs []rune, from int, seq string, window int) int {
	pattern := []rune(seq)
	limit := from + window
	if limit > len(rs) || limit < from {
		limit = len(rs)
	}
	for i := from; i+len(pattern) <= limit; i++ {
		found := true
		for j, p := range pattern {
			if rs[i+j] != p {
				found = false
				break
			}
		}
		if found {
			return i
		}
	}
	return -1
}

// runeHasPrefix 判断 rs[from:] 是否以 seq 开头。
func runeHasPrefix(rs []rune, from int, seq string) bool {
	pattern := []rune(seq)
	if from+len(pattern) > len(rs) {
		return false
	}
	for j, p := range pattern {
		if rs[from+j] != p {
			return false
		}
	}
	return true
}

func isSpaceRune(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r'
}

func isAlnumRune(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r > 127
}
