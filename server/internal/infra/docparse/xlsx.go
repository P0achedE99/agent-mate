package docparse

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// excelEpoch 1900 日期系统的序列值 0：Excel 把虚构的 1900-02-29 编成序列 60，
// 用 1899-12-30 做纪元可让序列 ≥ 61 与 ≤ 59 的日期全部正确；1904 系统的序列 0 是 1904-01-01。
var (
	excelEpoch1900 = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	excelEpoch1904 = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
)

// xlsxStyles 是判定「单元格数值是否要按日期渲染」的材料。
type xlsxStyles struct {
	date1904  bool           // workbook.xml 的日期系统
	numFmtIDs []int          // cellXfs 里第 i 个 xf 的 numFmtId
	customFmt map[int]string // 自定义数字格式（id ≥ 164）的格式串
}

// sheetRef 一个工作表：显示名 + zip 里的 XML 路径。
type sheetRef struct {
	Name string
	Path string
}

// extractXLSX 解析 xlsx：每个工作表算一页，每行一条记录、单元格用「 | 」连接；
// 单元格取显示值，日期格式的数字按日期渲染而不是输出序列号。
func extractXLSX(ctx context.Context, r io.ReaderAt, size int64) (*Document, error) {
	zr, err := openZip(r, size)
	if err != nil {
		return nil, err
	}
	g := &zipGuard{}
	styles, err := readXLSXStyles(zr, g)
	if err != nil {
		return nil, err
	}
	shared, err := readSharedStrings(zr, g)
	if err != nil {
		return nil, err
	}
	sheets, err := readWorkbookSheets(zr, g)
	if err != nil {
		return nil, err
	}
	if len(sheets) == 0 {
		// workbook.xml 缺失或为空：退回按文件序号枚举工作表。
		sheets = fallbackSheets(zr)
	}
	if len(sheets) > maxPages {
		return nil, fmt.Errorf("%w：工作表数量超过 %d 页上限", ErrTooLarge, maxPages)
	}
	doc := &Document{Kind: KindXLSX}
	budget := &charBudget{} // 各工作表共用一份输出预算，逐行累计超限即断
	for i, s := range sheets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page := Page{}
		f := zipEntry(zr, s.Path)
		if f == nil {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("第 %d 个工作表无法读取", i+1))
		} else {
			text, err := sheetText(ctx, g, f, shared, styles, budget)
			if err != nil {
				return nil, err
			}
			page.Text = text
		}
		doc.Pages = append(doc.Pages, page)
	}
	return doc, nil
}

// readXLSXStyles 读 workbook.xml（日期系统）与 styles.xml（numFmt 与 cellXfs）。
// 任一文件缺失只影响日期渲染，不算文档损坏。
func readXLSXStyles(zr *zip.Reader, g *zipGuard) (*xlsxStyles, error) {
	st := &xlsxStyles{customFmt: make(map[int]string)}
	if f := zipEntry(zr, "xl/workbook.xml"); f != nil {
		rc, err := g.open(f)
		if err != nil {
			return nil, err
		}
		d := xml.NewDecoder(rc)
		for {
			tok, err := d.Token()
			if err != nil {
				rc.Close()
				if isGuardErr(err) {
					return nil, err
				}
				break
			}
			if t, ok := tok.(xml.StartElement); ok && t.Name.Local == "workbookPr" {
				v := attrVal(t.Attr, "date1904")
				st.date1904 = v == "1" || v == "true"
			}
		}
		rc.Close()
	}
	f := zipEntry(zr, "xl/styles.xml")
	if f == nil {
		return st, nil
	}
	rc, err := g.open(f)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	d := xml.NewDecoder(rc)
	inCellXfs := false
	for {
		tok, err := d.Token()
		if err != nil {
			if isGuardErr(err) {
				return nil, err
			}
			return st, nil // 样式表解析到一半失败只影响日期渲染，不算文档损坏
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "numFmt":
				if id, err := strconv.Atoi(attrVal(t.Attr, "numFmtId")); err == nil {
					st.customFmt[id] = attrVal(t.Attr, "formatCode")
				}
			case "cellXfs":
				inCellXfs = true
			case "xf":
				if inCellXfs {
					// 无效 numFmtId 记 0（General），该样式按普通数字处理。
					id, err := strconv.Atoi(attrVal(t.Attr, "numFmtId"))
					if err != nil {
						id = 0
					}
					st.numFmtIDs = append(st.numFmtIDs, id)
				}
			}
		case xml.EndElement:
			if t.Name.Local == "cellXfs" {
				inCellXfs = false
			}
		}
	}
}

// readWorkbookSheets 读 workbook.xml 的工作表名列表，经 rels 把 r:id 解析成 XML 路径。
func readWorkbookSheets(zr *zip.Reader, g *zipGuard) ([]sheetRef, error) {
	f := zipEntry(zr, "xl/workbook.xml")
	if f == nil {
		return nil, nil
	}
	rc, err := g.open(f)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	type sheetID struct {
		Name string
		RID  string
	}
	var ids []sheetID
	d := xml.NewDecoder(rc)
	for {
		tok, err := d.Token()
		if err != nil {
			if isGuardErr(err) {
				return nil, err
			}
			break // workbook.xml 半路损坏：用已解析的工作表继续
		}
		if t, ok := tok.(xml.StartElement); ok && t.Name.Local == "sheet" {
			ids = append(ids, sheetID{Name: attrVal(t.Attr, "name"), RID: attrRelID(t.Attr)})
		}
	}
	rels, err := readRels(zr, g, "xl/_rels/workbook.xml.rels")
	if err != nil {
		return nil, err
	}
	out := make([]sheetRef, 0, len(ids))
	for _, s := range ids {
		ref := sheetRef{Name: s.Name}
		if t, ok := rels[s.RID]; ok {
			ref.Path = resolvePkgPath("xl", t)
		} else {
			// rels 缺项时按约定布局猜路径，猜错会在读条目时降级为警告。
			ref.Path = fmt.Sprintf("xl/worksheets/sheet%d.xml", len(out)+1)
		}
		out = append(out, ref)
	}
	return out, nil
}

// sheetNumRe 从条目名取工作表序号，兜底排序用。
var sheetNumRe = regexp.MustCompile(`^xl/worksheets/sheet(\d+)\.xml$`)

// fallbackSheets workbook.xml 拿不到时，直接按文件序号枚举工作表。
func fallbackSheets(zr *zip.Reader) []sheetRef {
	type sn struct {
		n    int
		name string
	}
	var list []sn
	for _, f := range zr.File {
		if m := sheetNumRe.FindStringSubmatch(f.Name); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				list = append(list, sn{n, f.Name})
			}
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].n < list[j].n })
	out := make([]sheetRef, 0, len(list))
	for _, it := range list {
		out = append(out, sheetRef{Name: it.name, Path: it.name})
	}
	return out
}

// readSharedStrings 读共享字符串表（按 si 出现顺序）；文件缺失返回 nil。
func readSharedStrings(zr *zip.Reader, g *zipGuard) ([]string, error) {
	f := zipEntry(zr, "xl/sharedStrings.xml")
	if f == nil {
		return nil, nil
	}
	rc, err := g.open(f)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	var out []string
	var cur strings.Builder
	inT := false
	rphDepth := 0 // rPh（拼音备注）里的文本不该进正文
	d := xml.NewDecoder(rc)
	for {
		tok, err := d.Token()
		if err != nil {
			if isGuardErr(err) {
				return nil, err
			}
			return out, nil // 半路损坏：已解析的部分照常用，单元格最多降级为空
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				cur.Reset()
			case "rPh":
				rphDepth++
			case "t":
				inT = rphDepth == 0
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				out = append(out, cur.String())
			case "rPh":
				rphDepth--
			case "t":
				inT = false
			}
		case xml.CharData:
			if inT {
				cur.Write(t)
			}
		}
	}
}

// sheetText 流式解析一个工作表，输出每行一条的记录文本；每条记录计入
// budget（增量字符预算，超限立即返回 ErrTooLarge）。
func sheetText(ctx context.Context, g *zipGuard, f *zip.File, shared []string, styles *xlsxStyles, budget *charBudget) (string, error) {
	rc, err := g.open(f)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	d := xml.NewDecoder(rc)
	var records []string
	var row []string
	nextCol := 0 // 没有 r 属性的单元格按出现顺序落位
	cellType := ""
	cellXF := -1
	col := 0
	var cellRaw, cellInline strings.Builder
	var stack []string

	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		tok, err := d.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return "", classifyXMLErr(err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := t.Name.Local
			stack = append(stack, name)
			switch name {
			case "row":
				row = row[:0]
				nextCol = 0
			case "c":
				cellType = attrVal(t.Attr, "t")
				cellXF = -1
				if v := attrVal(t.Attr, "r"); hasColLetters(v) {
					col = colIndex(v)
				} else {
					col = nextCol
				}
				if v := attrVal(t.Attr, "s"); v != "" {
					if n, err := strconv.Atoi(v); err == nil {
						cellXF = n
					}
				}
				cellRaw.Reset()
				cellInline.Reset()
			}
		case xml.EndElement:
			name := t.Name.Local
			switch name {
			case "c":
				display := xlsxCellDisplay(cellType, cellRaw.String(), cellInline.String(), cellXF, shared, styles)
				for len(row) <= col {
					row = append(row, "")
				}
				row[col] = display
				nextCol = col + 1
			case "row":
				// 去掉行尾空单元格；全空行不产生记录。
				for len(row) > 0 && strings.TrimSpace(row[len(row)-1]) == "" {
					row = row[:len(row)-1]
				}
				if len(row) > 0 {
					rec := joinRecord(row)
					if err := budget.add(utf8.RuneCountInString(rec) + 1); err != nil {
						return "", err
					}
					records = append(records, rec)
				}
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			// v 是单元格原始值；inlineStr 里 is>t 是内嵌文本。
			if stackTopIs(stack, "v") {
				cellRaw.Write(t)
			} else if stackTopIs(stack, "t") && stackHas(stack, "is") {
				cellInline.Write(t)
			}
		}
	}
	return strings.Join(records, "\n"), nil
}

// xlsxCellDisplay 单元格取显示值：共享字符串、内嵌文本、公式结果、布尔、错误值与数字/日期。
func xlsxCellDisplay(cellType, raw, inline string, xfIdx int, shared []string, styles *xlsxStyles) string {
	switch cellType {
	case "s": // 共享字符串
		idx, err := strconv.Atoi(raw)
		if err != nil || idx < 0 || idx >= len(shared) {
			return ""
		}
		return shared[idx]
	case "inlineStr":
		return inline
	case "str": // 公式的字符串结果
		return raw
	case "b":
		if raw == "1" {
			return "TRUE"
		}
		return "FALSE"
	case "e": // 错误值，如 #DIV/0!
		return raw
	default: // 数字：套用样式判断是否日期
		if xfIdx >= 0 && xfIdx < len(styles.numFmtIDs) {
			id := styles.numFmtIDs[xfIdx]
			if isDateFormat(id, styles.customFmt[id]) {
				if v, err := strconv.ParseFloat(raw, 64); err == nil {
					return formatSerial(v, styles.customFmt[id], styles.date1904)
				}
			}
		}
		return raw
	}
}

// hasColLetters 单元格引用是否带列字母（"B3" 有，"3" 没有）。
func hasColLetters(ref string) bool {
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			return true
		}
		if c >= '0' && c <= '9' {
			return false
		}
	}
	return false
}

// colIndex 把单元格引用里的列字母（A、AA…）转成 0 起始的列号。
func colIndex(ref string) int {
	col := 0
	for i := 0; i < len(ref); i++ {
		c := unicode.ToUpper(rune(ref[i]))
		if c < 'A' || c > 'Z' {
			break
		}
		col = col*26 + int(c-'A') + 1
	}
	return col - 1
}

// builtinDateIDs 内置日期/时间数字格式（Excel 规范）。
func builtinDateID(id int) bool {
	switch {
	case id >= 14 && id <= 22,
		id >= 27 && id <= 36, // 东亚日期格式
		id >= 45 && id <= 47,
		id >= 50 && id <= 58: // 东亚时间格式
		return true
	}
	return false
}

// isDateFormat 判断数字格式是否日期类：内置 id 查表，自定义格式看格式串里的日期 token。
func isDateFormat(id int, code string) bool {
	if builtinDateID(id) {
		return true
	}
	date, timed := classifyCode(code)
	return date || timed
}

// formatSerial 把 Excel 序列值渲染成日期/时间文本：先尝试按格式串还原显示，
// 失败再退到标准化的 ISO 式表示（对分块与问答更友好）。
func formatSerial(serial float64, code string, date1904 bool) string {
	epoch := excelEpoch1900
	if date1904 {
		epoch = excelEpoch1904
	}
	secs := int64(math.Round(serial * 86400))
	t := epoch.Add(time.Duration(secs) * time.Second)
	if code != "" {
		if s, ok := renderFormat(t, code); ok {
			return s
		}
	}
	date, timed := classifyCode(code)
	switch {
	case date && timed:
		return t.Format("2006-01-02 15:04:05")
	case timed:
		return t.Format("15:04:05")
	default:
		return t.Format("2006-01-02")
	}
}

// renderFormat 按常见数字格式 token 渲染日期；覆盖不了整个格式串时返回 false 交给兜底。
func renderFormat(t time.Time, code string) (string, bool) {
	// AM/PM 出现与否要在渲染 h 之前确定，否则 12 小时制会先按 24 小时输出。
	hour12 := strings.Contains(strings.ToLower(code), "am/pm") ||
		strings.Contains(strings.ToLower(code), "a/p")
	var b strings.Builder
	prevHour := false // h 后面紧邻的 m 是分钟不是月份
	i := 0
	for i < len(code) {
		c := code[i]
		switch {
		case c == '"': // 引号字面量
			j := strings.IndexByte(code[i+1:], '"')
			if j < 0 {
				return "", false
			}
			b.WriteString(code[i+1 : i+1+j])
			i += j + 2
		case c == '[': // [h] 时长或条件区段：跳过
			j := strings.IndexByte(code[i:], ']')
			if j < 0 {
				return "", false
			}
			i += j + 1
		case c == '\\' && i+1 < len(code): // 转义字面量
			b.WriteByte(code[i+1])
			i += 2
		case c == '_' && i+1 < len(code): // _x 表示「空出 x 的宽度」，取一个空格
			b.WriteByte(' ')
			i += 2
		case c == 'y' || c == 'Y':
			n := runLen(code, i)
			prevHour = false
			if n >= 4 {
				fmt.Fprintf(&b, "%04d", t.Year())
			} else {
				fmt.Fprintf(&b, "%02d", t.Year()%100)
			}
			i += n
		case c == 'm' || c == 'M':
			n := runLen(code, i)
			if prevHour {
				writeNum(&b, t.Minute(), n >= 2)
			} else {
				switch {
				case n >= 4:
					b.WriteString(t.Format("January"))
				case n == 3:
					b.WriteString(t.Format("Jan"))
				default:
					writeNum(&b, int(t.Month()), n == 2)
				}
			}
			i += n
		case c == 'd' || c == 'D':
			n := runLen(code, i)
			prevHour = false
			switch {
			case n >= 4:
				b.WriteString(t.Format("Monday"))
			case n == 3:
				b.WriteString(t.Format("Mon"))
			default:
				writeNum(&b, t.Day(), n == 2)
			}
			i += n
		case c == 'h' || c == 'H':
			n := runLen(code, i)
			h := t.Hour()
			if hour12 {
				h = h % 12
				if h == 0 {
					h = 12
				}
			}
			writeNum(&b, h, n >= 2)
			prevHour = true
			i += n
		case c == 's' || c == 'S':
			n := runLen(code, i)
			prevHour = false
			writeNum(&b, t.Second(), n >= 2)
			i += n
		case (c == 'A' || c == 'a') && hasPrefixFold(code[i:], "AM/PM"):
			b.WriteString(amPM(t, c == 'A'))
			prevHour = false
			i += 5
		case (c == 'A' || c == 'a') && hasPrefixFold(code[i:], "A/P"):
			ap := amPM(t, c == 'A')
			if c == 'A' {
				b.WriteByte(ap[0])
			} else {
				b.WriteByte(ap[0] + 32)
			}
			prevHour = false
			i += 3
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), true
}

// classifyCode 判断格式串偏日期还是偏时间：先剥掉引号字面量与 [] 区段再找 token。
func classifyCode(code string) (date, timed bool) {
	var clean strings.Builder
	i := 0
	for i < len(code) {
		c := code[i]
		switch {
		case c == '"':
			j := strings.IndexByte(code[i+1:], '"')
			if j < 0 {
				i = len(code)
			} else {
				i += j + 2
			}
		case c == '[':
			j := strings.IndexByte(code[i:], ']')
			if j < 0 {
				i = len(code)
			} else {
				i += j + 1
			}
		case c == '\\' && i+1 < len(code):
			i += 2
		default:
			clean.WriteByte(c)
			i++
		}
	}
	l := strings.ToLower(clean.String())
	hasY := strings.ContainsRune(l, 'y')
	hasD := strings.ContainsRune(l, 'd')
	hasH := strings.ContainsRune(l, 'h')
	hasS := strings.ContainsRune(l, 's')
	hasM := strings.ContainsRune(l, 'm')
	timed = hasH || hasS
	date = hasY || hasD || (hasM && !timed)
	return date, timed
}

func runLen(s string, i int) int {
	c := lowerByte(s[i])
	j := i + 1
	for j < len(s) && lowerByte(s[j]) == c {
		j++
	}
	return j - i
}

func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

// writeNum 输出数值；wide 为真时补零到两位（mm/dd/hh 这类 token）。
func writeNum(b *strings.Builder, v int, wide bool) {
	if wide {
		fmt.Fprintf(b, "%02d", v)
	} else {
		fmt.Fprintf(b, "%d", v)
	}
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func amPM(t time.Time, upper bool) string {
	if t.Hour() >= 12 {
		if upper {
			return "PM"
		}
		return "pm"
	}
	if upper {
		return "AM"
	}
	return "am"
}
