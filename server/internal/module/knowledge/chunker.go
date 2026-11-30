package knowledge

import (
	"strings"
)

// chunkUnit 是分块的基本单位：一段不会被拆开的文本（一行、一个段落或
// 超长行的硬切片段）。
type chunkUnit struct {
	text  string // 参与拼接的文本
	start int    // 在全文里的起始偏移（用于映射页码）
	// cont 为真表示本片段是前一个片段的连续内容（硬切分的后续段），
	// 拼接时不加分隔符；为假表示新起一段，按策略加分隔符。
	cont bool
	// title 为真表示这是标题行（以 # 开头）。
	title bool
}

// Chunk 是一个分块结果（不落库：预览与摄取共用）。
type Chunk struct {
	Index      int
	Content    string
	Page       *int
	Section    string
	TokenCount int
}

// pageSpan 记录一个页在全文里的字节偏移区间（页码从 1 开始）。
type pageSpan struct {
	start int
	end   int
	page  int
}

// SplitPages 按库的分块配置把带页码的解析结果切成分块（契约 ChunkingConfig：
// chunk_size 与 overlap 的单位是字符）：
//   - 标题行（以 # 开头的行）作为整体不切断；正文达到块大小 40% 后遇到
//     标题行就在标题前结块，让分块以章节为单位（不足 40% 继续合并，避免
//     小章节产生碎块）；
//   - 续切或携带重叠导致块不从所属标题行开始时，块首补一行所属标题
//     （计入预算，允许超出预算最多 10%）；
//   - 块的 section 取它之前最近的标题；page 取块起始字符所在的页；
//   - fixed 按行累积，separator 按分隔串切段后累积，重叠按整行对齐携带；
//   - 块大小与重叠用字符数计量；token_count 用 EstimateTokens 估算（仅展示）。
func SplitPages(cfg ChunkingConfig, pages []ParsedPage) []Chunk {
	cfg, _ = cfg.Normalize()
	full, spans := joinPages(pages)
	if strings.TrimSpace(full) == "" {
		return nil
	}
	units := buildUnits(full, cfg)
	return assembleChunks(cfg, units, spans)
}

// joinPages 把逐页文本连成全文并记录每页的字节偏移区间（页间以空行分隔，
// 分隔字节归属前一页）。
func joinPages(pages []ParsedPage) (string, []pageSpan) {
	var b strings.Builder
	spans := make([]pageSpan, 0, len(pages))
	for _, p := range pages {
		text := normalizeNewlines(p.Text)
		text = strings.TrimLeft(text, "\n")
		if text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		start := b.Len()
		b.WriteString(text)
		spans = append(spans, pageSpan{start: start, end: b.Len(), page: p.Number})
	}
	return b.String(), spans
}

// buildUnits 把全文切成基本单位：separator 策略按分隔串切段（找不到分隔
// 串时整篇是一个段），fixed 策略按行切段；超过字符预算的段再硬切
// （标题行超预算时同样硬切——单标题超过整块上限属于病态输入，保序优先）。
func buildUnits(full string, cfg ChunkingConfig) []chunkUnit {
	sep := "\n"
	if cfg.Strategy == StrategySeparator {
		sep = cfg.Separator
	}
	units := make([]chunkUnit, 0, 64)
	pos := 0
	for pos < len(full) {
		end := strings.Index(full[pos:], sep)
		var piece string
		if end < 0 {
			piece = full[pos:]
			end = len(full) - pos
		} else {
			piece = full[pos : pos+end]
		}
		emitUnit(&units, piece, pos, cfg.ChunkSize)
		pos += end + len(sep)
	}
	return units
}

// emitUnit 把一个段放单位列表：短段整段放入；超字符预算的段按预算硬切
// （后续片段 cont=true，拼接不再加分隔符）。
func emitUnit(units *[]chunkUnit, piece string, start, chunkSize int) {
	isTitle := isTitleLine(piece)
	runes := []rune(piece)
	if len(runes) <= chunkSize {
		*units = append(*units, chunkUnit{text: piece, start: start, title: isTitle})
		return
	}
	// 硬切：按字符预算切段；字节偏移增量推进，避免超长单行输入上的
	// 平方级重算
	bytePos := start
	for offset := 0; offset < len(runes); {
		end := min(offset+chunkSize, len(runes))
		text := string(runes[offset:end])
		*units = append(*units, chunkUnit{
			text:  text,
			start: bytePos,
			cont:  offset > 0,
			title: isTitle && offset == 0,
		})
		bytePos += len(text)
		offset = end
	}
}

// isTitleLine 判断一行是否标题行：以 # 开头（Markdown 风格，允许前导空白）。
func isTitleLine(line string) bool {
	t := strings.TrimLeft(line, " \t")
	return strings.HasPrefix(t, "#")
}

// firstLine 取文本的第一行（标题单位可能是标题带正文的段落，只看首行）。
func firstLine(text string) string {
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		return text[:i]
	}
	return text
}

// titleText 从标题单位里取标题正文：只看单位的第一行（段落单位可能
// 带正文行），去掉 # 与空白。
func titleText(text string) string {
	t := strings.TrimLeft(firstLine(text), " \t#")
	return strings.TrimSpace(t)
}

// rawChunk 是装配中的块。
type rawChunk struct {
	content strings.Builder
	section string
	start   int // 第一个真实单位（不含重叠携带）的偏移
	runes   int // 当前内容的字符数（预算计量）
	hasBody bool
}

// assembleChunks 贪心地把单位装进块：
//   - 正文达到块大小 40% 后遇到标题行，就在标题前结块（新块从标题行开始，
//     不携带重叠——跨节携带会把上一节的尾部混进新一节，正是要修的引用
//     错位来源）；不足 40% 继续合并，避免小章节产生大量碎块；
//   - 正文超预算结块时，把上一块尾部按整行对齐携带进新块，并在块首补
//     所属标题行（补的标题计入预算；携带部分不计入，块大小以新内容为准）；
//   - 页码与 section 仍取新内容首个真实单位。
func assembleChunks(cfg ChunkingConfig, units []chunkUnit, spans []pageSpan) []Chunk {
	out := make([]Chunk, 0, len(units)/4+1)
	var cur rawChunk
	curSection := ""
	curTitleLine := "" // 最近一个标题单位的原始首行（给续切块补上下文标题用）
	flush := func() {
		if !cur.hasBody {
			return
		}
		c := Chunk{
			Content:    strings.TrimRight(cur.content.String(), "\n"),
			Section:    cur.section,
			TokenCount: EstimateTokens(cur.content.String()),
		}
		if p := pageAt(spans, cur.start); p != nil {
			c.Page = p
		}
		out = append(out, c)
	}

	for _, u := range units {
		text := strings.TrimRight(u.text, "\n")
		if strings.TrimSpace(text) == "" && !u.title {
			continue // 纯空白单位不参与分块
		}
		ut := len([]rune(text))
		if u.title {
			// 标题感知结块：正文已达块大小 40%（或标题行放不进剩余预算）
			// 时在标题前结块
			if cur.hasBody && (cur.runes*5 >= cfg.ChunkSize*2 || cur.runes+ut > cfg.ChunkSize) {
				flush()
				cur = rawChunk{}
			}
			curSection = titleText(text)
			curTitleLine = firstLine(text)
		} else if cur.hasBody && cur.runes+ut > cfg.ChunkSize {
			flush()
			cur = rawChunk{}
			// 上下文标题：续切块不从所属标题行开始，块首补一行所属标题
			// （计入块大小预算，允许最终块略超预算）
			if curTitleLine != "" {
				titleJoin := joiner(cfg, false)
				cur.content.WriteString(curTitleLine)
				cur.content.WriteString(titleJoin)
				cur.runes += len([]rune(curTitleLine)) + len([]rune(titleJoin))
			}
			// 重叠：携带上一块正文的尾部（按整行对齐，可能略超 overlap）
			if cfg.Overlap > 0 {
				carry := overlapCarry(out[len(out)-1].Content, cfg.Overlap)
				if carry != "" {
					cur.content.WriteString(carry)
					cur.content.WriteString(joiner(cfg, false))
				}
			}
			// 携带部分不计入 cur.runes：块大小以新内容为准
		}
		if !cur.hasBody {
			cur.start = u.start
			cur.section = curSection
		}
		if cur.content.Len() > 0 {
			cur.content.WriteString(joiner(cfg, u.cont))
		}
		cur.content.WriteString(text)
		cur.runes += ut
		cur.hasBody = true
	}
	flush()
	for i := range out {
		out[i].Index = i
	}
	return out
}

// joiner 返回单位间的连接串：连续片段直接拼接；否则按策略加换行或分隔串。
func joiner(cfg ChunkingConfig, cont bool) string {
	if cont {
		return ""
	}
	if cfg.Strategy == StrategySeparator {
		return cfg.Separator
	}
	return "\n"
}

// overlapCarry 取 prev 的尾部片段作为重叠携带：目标字符数不超过 overlap
// （按 rune 计数，不把 UTF-8 序列劈开），但起点按整行对齐——从包含起点
// 的那一行的行首开始，宁可略超 overlap 也不把一行从中间切断（以半句开头
// 的块，检索命中与阅读定位都差）。
func overlapCarry(prev string, overlap int) string {
	if overlap <= 0 || prev == "" {
		return ""
	}
	runes := []rune(prev)
	best := len(runes) - overlap
	if best < 0 {
		best = 0 // 整块都不足 overlap：全部携带
	}
	for best > 0 && runes[best-1] != '\n' {
		best-- // 退到行首：行首前面要么是换行符，要么是 prev 开头
	}
	return strings.TrimLeft(string(runes[best:]), " \t\n")
}

// pageAt 用顺序扫描找偏移所在的页；偏移落在页间分隔上时归前一页。
// 页数与分块数都有限，线性扫描足够。
func pageAt(spans []pageSpan, offset int) *int {
	var hit *pageSpan
	for i := range spans {
		if spans[i].start <= offset {
			hit = &spans[i]
		} else {
			break
		}
	}
	if hit == nil {
		return nil
	}
	p := hit.page
	return &p
}
