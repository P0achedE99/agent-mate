package docparse

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/ledongthuc/pdf"
)

// extractPDF 逐页提取 PDF 文本：按真实页码分页；标题无法可靠判断，不加井号前缀。
// 结构解析用 ledongthuc/pdf（xref/加密/流解压），文本解码自己实现：
// Chromium/Edge 导出的 PDF 用「简单字体 + Differences 字形名 + ToUnicode」组合，
// 库自带的编码器在这类文件上会忽略 ToUnicode 导致乱码，因此这里 ToUnicode 优先。
func extractPDF(ctx context.Context, r io.ReaderAt, size int64) (*Document, error) {
	if size <= 0 {
		return nil, fmt.Errorf("%w：文件内容为空", ErrCorrupted)
	}
	rd, err := pdf.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("%w：不是有效的 PDF 文档", ErrCorrupted)
	}
	n := rd.NumPage()
	if n > maxPages {
		return nil, fmt.Errorf("%w：PDF 页数超过 %d 页上限", ErrTooLarge, maxPages)
	}
	doc := &Document{Kind: KindPDF, Pages: make([]Page, 0, n)}
	budget := &charBudget{} // 逐页累计输出预算，超限立即中断
	for i := 1; i <= n; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		text := pdfPageText(rd.Page(i))
		if err := budget.add(utf8.RuneCountInString(text) + 1); err != nil {
			return nil, err
		}
		doc.Pages = append(doc.Pages, Page{Number: i, Text: text})
	}
	return doc, nil
}

// pdfPageText 提取一页文本：解释内容流得到带坐标的字符，按 Y 聚类分行（从上到下）、
// 行内按 X 排序拼成一行。内容流畸形时由 Extract 的 recover 统一转成 ErrCorrupted。
func pdfPageText(p pdf.Page) string {
	chars := pdfPageChars(p)
	if len(chars) == 0 {
		return ""
	}
	// 同一视觉行的基线可能有零点几 pt 的抖动（Chromium 的亚像素定位）：
	// 按 2.5pt 容差聚类，避免把一行拆成两行；正文行距远大于该容差，不会误并。
	sort.Slice(chars, func(i, j int) bool { return chars[i].y > chars[j].y })
	var lines [][]pdfChar
	var lineTop []float64
	for _, t := range chars {
		if n := len(lines); n > 0 && lineTop[n-1]-t.y < 2.5 {
			lines[n-1] = append(lines[n-1], t)
			continue
		}
		lines = append(lines, []pdfChar{t})
		lineTop = append(lineTop, t.y)
	}
	var b strings.Builder
	for _, line := range lines {
		text := joinPDFChars(line)
		if strings.TrimSpace(text) == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(text)
	}
	return b.String()
}

// pdfChar 一个字符（或字形成串）的文本与位置。
type pdfChar struct {
	s        string
	x, y     float64
	fontSize float64
	w        float64
}

// joinPDFChars 把同一行的字符拼起来：字符间距明显时补空格（TJ 字距造成的词间隙；
// PDF 里的显式空格本身是字符，会自然带过来）。中文字符之间的小间隙不补，
// 但间距大到接近半个字宽（表格单元格边界、版式分栏）时即使 CJK 相邻也补。
func joinPDFChars(chars []pdfChar) string {
	sort.Slice(chars, func(i, j int) bool { return chars[i].x < chars[j].x })
	var b strings.Builder
	first := true
	var prev pdfChar
	for _, t := range chars {
		if !first {
			gap := t.x - (prev.x + effCharWidth(prev))
			if gap > 0.8 && gap > 0.25*prev.fontSize {
				if !cjkBoundary(prev.s, t.s) || gap > 0.45*prev.fontSize {
					b.WriteByte(' ')
				}
			}
		}
		b.WriteString(t.s)
		prev = t
		first = false
	}
	return b.String()
}

// effCharWidth 字符宽度：宽度缺失时按 0.5em 估（Helvetica 的平均字宽），
// 否则相邻字符的间隙会把每个字符都误判成词边界。
func effCharWidth(t pdfChar) float64 {
	if t.w > 0 {
		return t.w
	}
	if t.fontSize > 0 {
		return 0.5 * t.fontSize
	}
	return 0
}

// cjkBoundary 两个片段贴合时是否可以不加空格：任一侧是 CJK 字符就不加。
func cjkBoundary(a, b string) bool {
	if a != "" {
		r, _ := utf8.DecodeLastRuneInString(a)
		if isCJK(r) {
			return true
		}
	}
	if b != "" {
		r, _ := utf8.DecodeRuneInString(b)
		if isCJK(r) {
			return true
		}
	}
	return false
}

// isCJK 判断是否中文/日文/韩文字符或中文标点：这些字符之间不加空格。
func isCJK(r rune) bool {
	switch {
	case unicode.Is(unicode.Han, r),
		unicode.Is(unicode.Hangul, r),
		unicode.Is(unicode.Hiragana, r),
		unicode.Is(unicode.Katakana, r):
		return true
	case r >= 0x2E80 && r <= 0x2FD5: // 部首区（同形字归一化前的形态也算 CJK）
		return true
	case r >= 0x3000 && r <= 0x303F: // CJK 标点
		return true
	case r >= 0xFF00 && r <= 0xFFEF: // 全角字符
		return true
	case r == 0x00B7 || r == 0x2018 || r == 0x2019 || r == 0x201C || r == 0x201D || r == 0x2026:
		return true // 中文排版常见的间隔号、弯引号、省略号
	}
	return false
}

// ---- 部首同形字归一化 ----

// kangxiToHan 康熙部首区(U+2F00–U+2FD5) → 同形 CJK 汉字：Chromium 系 PDF 的
// ToUnicode 会把「一」「文」等字映射成字形相同的部首码点；NFKC 兼容分解恰好
// 给出这 214 个部首的标准对应（如 ⼀ U+2F00 → 一 U+4E00）。
var kangxiToHan = func() map[rune]rune {
	m := make(map[rune]rune, 214)
	for r := rune(0x2F00); r <= 0x2FD5; r++ {
		rs := []rune(norm.NFKC.String(string(r)))
		if len(rs) == 1 && rs[0] != r {
			m[r] = rs[0]
		}
	}
	return m
}()

// radicalSupplementToHan CJK 部首补完区(U+2E80–U+2EFF)里与简体汉字同形的码点
// （无兼容分解，逐个人工核对字形后建的表；其余是偏旁构件，不做映射）。
var radicalSupplementToHan = map[rune]rune{
	0x2E9F: '母', 0x2EC5: '见', 0x2EC6: '角', 0x2EC9: '贝',
	0x2ED3: '长', 0x2ED4: '门', 0x2ED8: '青', 0x2ED9: '韦',
	0x2EDA: '页', 0x2EDB: '风', 0x2EDC: '飞', 0x2EDD: '食',
	0x2EE2: '马', 0x2EE3: '骨', 0x2EE4: '鬼', 0x2EE5: '鱼',
	0x2EE8: '麦', 0x2EF0: '龙', 0x2EF1: '龟',
}

// normalizePDFText 把部首同形码点归一化成常规汉字。
func normalizePDFText(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 0x2F00 && r <= 0x2FD5 {
			if m, ok := kangxiToHan[r]; ok {
				return m
			}
		}
		if m, ok := radicalSupplementToHan[r]; ok {
			return m
		}
		return r
	}, s)
}

// ---- 内容流解释器 ----

// pdfMatrix 3x3 仿射矩阵（PDF 文本矩阵约定，行向量右乘）。
type pdfMatrix [3][3]float64

var pdfIdentMatrix = pdfMatrix{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}

func (m pdfMatrix) mul(n pdfMatrix) pdfMatrix {
	var out pdfMatrix
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			for k := 0; k < 3; k++ {
				out[i][j] += m[i][k] * n[k][j]
			}
		}
	}
	return out
}

// pdfTranslate 平移矩阵。
func pdfTranslate(tx, ty float64) pdfMatrix {
	return pdfMatrix{{1, 0, 0}, {0, 1, 0}, {tx, ty, 1}}
}

// pdfMatrix6 六个操作数（a b c d e f）构造成仿射矩阵。
func pdfMatrix6(args []pdf.Value) pdfMatrix {
	return pdfMatrix{
		{args[0].Float64(), args[1].Float64(), 0},
		{args[2].Float64(), args[3].Float64(), 0},
		{args[4].Float64(), args[5].Float64(), 1},
	}
}

// pdfTextState 文本状态机。
type pdfTextState struct {
	tm, tlm pdfMatrix
	ctm     pdfMatrix
	tl      float64 // leading
	tfs     float64 // 字号
	th      float64 // 水平缩放（比例）
	tc      float64 // 字符间距
	font    *pdfFontInfo
}

// pdfPageChars 解释一页的内容流，产出带坐标的字符序列。
// 参照 PDF 规范 9.4 节的文本定位算子实现，只处理文本相关算子。
func pdfPageChars(p pdf.Page) []pdfChar {
	contents := p.V.Key("Contents")
	if contents.Kind() != pdf.Stream && contents.Kind() != pdf.Array {
		return nil
	}
	fonts := pdfPageFonts(p)
	st := pdfTextState{ctm: pdfIdentMatrix, th: 1}
	var gsStack []pdfTextState
	var chars []pdfChar

	// emit 发射一个字形成串并按其字宽（1/1000 em 单位）推进文本矩阵。
	emit := func(text string, glyphWidth float64) {
		trm := pdfMatrix{{st.tfs * st.th, 0, 0}, {0, st.tfs, 0}, {0, 0, 1}}.mul(st.tm).mul(st.ctm)
		if text != "" {
			chars = append(chars, pdfChar{
				s:        normalizePDFText(text),
				x:        trm[2][0],
				y:        trm[2][1],
				fontSize: trm[0][0],
				w:        glyphWidth / 1000 * trm[0][0],
			})
		}
		tx := (glyphWidth/1000*st.tfs + st.tc) * st.th
		st.tm = pdfTranslate(tx, 0).mul(st.tm)
	}
	showText := func(s string) {
		if st.font == nil {
			return
		}
		switch {
		case st.font.toUni != nil && st.font.codeLen == 1:
			// 1 字节码 + ToUnicode（Edge/Chromium 简单字体的典型形态）：
			// 逐码解码并用 /Widths 的真实字宽推进，TJ 字距补偿后位置才不会漂移。
			for i := 0; i < len(s); i++ {
				emit(st.font.toUni.decode(s[i:i+1]), st.font.width(int(s[i])))
			}
		case st.font.toUni != nil:
			// 多字节码（Type0/Identity-H）：整串交给 CMap 解码，按近似字宽推进，
			// 行的 Y 与行内顺序不受影响。
			for _, r := range st.font.toUni.decode(s) {
				emit(string(r), 500)
			}
		default:
			for i := 0; i < len(s); i++ {
				emit(st.font.decode(s[i:i+1]), st.font.width(int(s[i])))
			}
		}
	}
	nextLine := func() {
		st.tlm = pdfTranslate(0, -st.tl).mul(st.tlm)
		st.tm = st.tlm
	}

	pdf.Interpret(contents, func(stk *pdf.Stack, op string) {
		args := popAll(stk)
		switch op {
		case "q":
			gsStack = append(gsStack, st)
		case "Q":
			if len(gsStack) > 0 {
				st = gsStack[len(gsStack)-1]
				gsStack = gsStack[:len(gsStack)-1]
			}
		case "cm":
			if len(args) == 6 {
				st.ctm = pdfMatrix6(args).mul(st.ctm)
			}
		case "BT":
			st.tm, st.tlm = pdfIdentMatrix, pdfIdentMatrix
		case "Tc":
			if len(args) == 1 {
				st.tc = args[0].Float64()
			}
		case "Tz":
			if len(args) == 1 {
				st.th = args[0].Float64() / 100
			}
		case "TL":
			if len(args) == 1 {
				st.tl = args[0].Float64()
			}
		case "Tr", "Ts":
			// 渲染模式与上标偏移：不影响文本内容与位置分组，忽略。
		case "Tf":
			if len(args) == 2 {
				st.font = fonts[args[0].Name()]
				st.tfs = args[1].Float64()
			}
		case "Td":
			if len(args) == 2 {
				st.tlm = pdfTranslate(args[0].Float64(), args[1].Float64()).mul(st.tlm)
				st.tm = st.tlm
			}
		case "TD":
			if len(args) == 2 {
				st.tl = -args[1].Float64()
				st.tlm = pdfTranslate(args[0].Float64(), args[1].Float64()).mul(st.tlm)
				st.tm = st.tlm
			}
		case "T*":
			nextLine()
		case "Tm":
			if len(args) == 6 {
				st.tm = pdfMatrix6(args)
				st.tlm = st.tm
			}
		case "Tj":
			if len(args) == 1 {
				showText(args[0].RawString())
			}
		case "'":
			if len(args) == 1 {
				nextLine()
				showText(args[0].RawString())
			}
		case "\"":
			if len(args) == 3 {
				nextLine()
				showText(args[2].RawString())
			}
		case "TJ":
			if len(args) == 1 && args[0].Kind() == pdf.Array {
				arr := args[0]
				for i := 0; i < arr.Len(); i++ {
					v := arr.Index(i)
					switch v.Kind() {
					case pdf.String:
						showText(v.RawString())
					case pdf.Integer, pdf.Real:
						// 字距调整：把当前位置反向移动 num/1000*Tfs。
						tx := -v.Float64() / 1000 * st.tfs * st.th
						st.tm = pdfTranslate(tx, 0).mul(st.tm)
					}
				}
			}
		}
	})
	return chars
}

// popAll 按原始顺序弹出栈里的全部操作数。
func popAll(stk *pdf.Stack) []pdf.Value {
	n := stk.Len()
	args := make([]pdf.Value, n)
	for i := n - 1; i >= 0; i-- {
		args[i] = stk.Pop()
	}
	return args
}

// ---- 字体与 ToUnicode ----

// pdfFontInfo 一个字体的解码材料：ToUnicode 优先，库编码器兜底。
type pdfFontInfo struct {
	enc       pdf.TextEncoding
	toUni     *pdfCmap
	codeLen   int // ToUnicode 的码字节数（1 或 2）
	widths    []float64
	firstChar int
	lastChar  int
}

func (f *pdfFontInfo) width(code int) float64 {
	if code >= f.firstChar && code <= f.lastChar && code-f.firstChar < len(f.widths) {
		if w := f.widths[code-f.firstChar]; w > 0 {
			return w
		}
	}
	return 500 // 宽度信息缺失时的兜底字宽（0.5em，Helvetica 的近似值）
}

func (f *pdfFontInfo) decode(raw string) string {
	if f.toUni != nil {
		return f.toUni.decode(raw)
	}
	if f.enc != nil {
		return f.enc.Decode(raw)
	}
	return raw
}

// pdfPageFonts 收集页面资源里全部字体的解码材料。
func pdfPageFonts(p pdf.Page) map[string]*pdfFontInfo {
	out := make(map[string]*pdfFontInfo)
	for _, name := range p.Fonts() {
		f := p.Font(name)
		info := &pdfFontInfo{enc: f.Encoder()}
		if tu := f.V.Key("ToUnicode"); tu.Kind() == pdf.Stream {
			data, err := io.ReadAll(tu.Reader())
			if err == nil {
				info.toUni = parsePDFCmap(string(data))
				if info.toUni != nil {
					info.codeLen = info.toUni.codeLen
				}
			}
		}
		if fc := f.V.Key("FirstChar"); fc.Kind() == pdf.Integer {
			info.firstChar = int(fc.Int64())
		}
		if lc := f.V.Key("LastChar"); lc.Kind() == pdf.Integer {
			info.lastChar = int(lc.Int64())
		}
		if w := f.V.Key("Widths"); w.Kind() == pdf.Array {
			for i := 0; i < w.Len(); i++ {
				info.widths = append(info.widths, w.Index(i).Float64())
			}
		}
		out[name] = info
	}
	return out
}

// ---- ToUnicode CMap 文本解析 ----

// pdfCmap 是从 ToUnicode CMap 解析出的码表：源码 → UTF-16BE 文本。
// CMap 是一段 PostScript 文本，用正则抽取 codespace/bfchar/bfrange，覆盖常见写法。
type pdfCmap struct {
	codeLen  int               // 每字符码字节数
	bfchar   map[string]string // 源码字节串 → UTF-16BE 字节
	bfranges []pdfBFRange
}

type pdfBFRange struct {
	lo, hi string // 源码字节串
	dst    string // 目标 UTF-16BE 字节（字符串形式）；空表示数组形式
	dstArr []string
}

var (
	reCmapComment  = regexp.MustCompile(`(?m)%[^\n]*`)
	reCodeSpaceSec = regexp.MustCompile(`(?s)begincodespacerange(.*?)endcodespacerange`)
	reBFCharSec    = regexp.MustCompile(`(?s)beginbfchar(.*?)endbfchar`)
	reBFRangeSec   = regexp.MustCompile(`(?s)beginbfrange(.*?)endbfrange`)
	reHexPair      = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>`)
	reBFRangeLine  = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>\s*(<[0-9A-Fa-f]+>|\[[^\]]*\])`)
	reHex          = regexp.MustCompile(`<([0-9A-Fa-f]+)>`)
)

// parsePDFCmap 解析 ToUnicode CMap 文本；结构完全不对时也返回码表（退回兜底解码）。
func parsePDFCmap(text string) *pdfCmap {
	clean := reCmapComment.ReplaceAllString(text, "")
	c := &pdfCmap{bfchar: make(map[string]string), codeLen: 1}
	if m := reCodeSpaceSec.FindStringSubmatch(clean); m != nil {
		// codespace 决定码字节数；多段时取最大，真实 CMap 基本只有一段。
		for _, h := range reHex.FindAllStringSubmatch(m[1], -1) {
			if n := len(hexToBytes(h[1])); n > c.codeLen {
				c.codeLen = n
			}
		}
	}
	for _, m := range reBFCharSec.FindAllStringSubmatch(clean, -1) {
		for _, line := range reHexPair.FindAllStringSubmatch(m[1], -1) {
			key := hexToBytes(line[1])
			if len(key) == 0 {
				continue
			}
			c.bfchar[string(key)] = string(hexToBytes(line[2]))
		}
	}
	for _, m := range reBFRangeSec.FindAllStringSubmatch(clean, -1) {
		for _, line := range reBFRangeLine.FindAllStringSubmatch(m[1], -1) {
			br := pdfBFRange{lo: string(hexToBytes(line[1])), hi: string(hexToBytes(line[2]))}
			if len(br.lo) == 0 || len(br.lo) != len(br.hi) {
				continue
			}
			dst := line[3]
			if strings.HasPrefix(dst, "[") {
				for _, h := range reHex.FindAllStringSubmatch(dst, -1) {
					br.dstArr = append(br.dstArr, string(hexToBytes(h[1])))
				}
			} else if inner := reHex.FindStringSubmatch(dst); inner != nil {
				br.dst = string(hexToBytes(inner[1]))
			}
			c.bfranges = append(c.bfranges, br)
		}
	}
	return c
}

// decode 把内容流里的原始码流按 CMap 解成 UTF-8。
func (c *pdfCmap) decode(raw string) string {
	if c.codeLen <= 0 {
		c.codeLen = 1
	}
	var r []rune
	for len(raw) >= c.codeLen {
		code := raw[:c.codeLen]
		raw = raw[c.codeLen:]
		if repl, ok := c.bfchar[code]; ok {
			r = append(r, utf16BERunes([]byte(repl))...)
			continue
		}
		done := false
		for _, br := range c.bfranges {
			if len(code) != len(br.lo) || code < br.lo || code > br.hi {
				continue
			}
			if br.dst != "" {
				// 范围形式的字符串目标：目标值按 16 位单位随源码递增。
				off := beUint([]byte(code)) - beUint([]byte(br.lo))
				r = append(r, utf16BEOffset([]byte(br.dst), off)...)
			} else {
				idx := int(code[len(code)-1]) - int(br.lo[len(br.lo)-1])
				if idx >= 0 && idx < len(br.dstArr) {
					r = append(r, utf16BERunes([]byte(br.dstArr[idx]))...)
				} else {
					r = append(r, noRune)
				}
			}
			done = true
			break
		}
		if !done {
			r = append(r, noRune)
		}
	}
	return string(r)
}

const noRune = '\uFFFD'

func beUint(b []byte) int {
	v := 0
	for _, x := range b {
		v = v<<8 | int(x)
	}
	return v
}

// utf16BERunes 把 UTF-16BE 字节流转成 rune（代理对由 utf16.Decode 处理）。
func utf16BERunes(b []byte) []rune {
	if len(b) == 0 {
		return nil
	}
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		units = append(units, uint16(b[i])<<8|uint16(b[i+1]))
	}
	return utf16.Decode(units)
}

// utf16BEOffset 目标 UTF-16BE 序列每个 16 位单元加偏移（bfrange 的字符串形式）。
func utf16BEOffset(b []byte, off int) []rune {
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		units = append(units, uint16(b[i])<<8|uint16(b[i+1])+uint16(off))
	}
	return utf16.Decode(units)
}

// hexToBytes 十六进制字符串转字节（奇数长度按前补 0 处理）。
func hexToBytes(h string) []byte {
	if len(h)%2 == 1 {
		h = "0" + h
	}
	out := make([]byte, 0, len(h)/2)
	for i := 0; i+1 < len(h); i += 2 {
		v, err := strconv.ParseUint(h[i:i+2], 16, 8)
		if err != nil {
			return nil
		}
		out = append(out, byte(v))
	}
	return out
}
