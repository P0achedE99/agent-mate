package docparse

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// ooxmlWalker 是 docx（w: 前缀）与 pptx（a: 前缀）共用的流式状态机：
// 只关心段落、表格、文本这几类元素，按正文顺序输出段落与表格行。
// 用 encoding/xml 的 token 流而不是整棵树，是为了满足「不整份读进内存」的防护要求。
type ooxmlWalker struct {
	// p/t/tbl/tr/tc/tab/br 是两种格式里同名不同前缀的元素 local name。
	pElem, tElem, tblElem, trElem, tcElem, tabElem, brElem string

	// onElement 每遇到一个开始元素都会回调（含属性），供两种格式各自的
	// 标题逻辑挂载：docx 看 pStyle，pptx 看 ph 占位符。
	onElement func(w *ooxmlWalker, name string, attrs []xml.Attr)

	// stylePrefix 在段落结束时算标题前缀：docx 按样式名映射井号层级，
	// pptx 只给标题占位符的第一段加「# 」。
	stylePrefix func(w *ooxmlWalker) string

	emit func(line string) // 输出一行（正文段落或表格记录）

	// budget 是输出侧的增量字符预算（nil 表示调用方另行统计）：emitLine
	// 逐行累计，超限后记入 budgetErr，walk 立即中断——不再把剩余 XML 走完。
	budget    *charBudget
	budgetErr error

	stack []string // 元素名栈，用于判断文本归属
	// 段落状态
	paraBuf  strings.Builder
	curStyle string // docx：当前段落的 pStyle
	// pptx：当前形状是否标题占位符、已输出多少个正文段落
	shapeTitle bool
	paraSeq    int
	// 表格状态
	tblDepth int
	curRow   []string
	curCell  strings.Builder
}

// walk 流式消费一份 OOXML XML。
func (w *ooxmlWalker) walk(ctx context.Context, r io.Reader) error {
	d := xml.NewDecoder(r)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w.budgetErr != nil {
			return w.budgetErr
		}
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return classifyXMLErr(err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := t.Name.Local
			w.stack = append(w.stack, name)
			switch name {
			case w.tblElem:
				w.tblDepth++
				if w.tblDepth == 1 {
					w.curRow = w.curRow[:0]
				}
			case w.trElem:
				if w.tblDepth == 1 {
					w.curRow = w.curRow[:0]
				}
			case w.tcElem:
				if w.tblDepth == 1 {
					w.curCell.Reset()
				}
			case w.pElem:
				w.paraBuf.Reset()
				w.curStyle = ""
			case w.tabElem, w.brElem:
				// 制表符/换行在提取文本里都退化成空格，交由收尾规整统一处理。
				if w.paraOpen() {
					w.paraBuf.WriteByte(' ')
				}
			}
			if w.onElement != nil {
				w.onElement(w, name, t.Attr)
			}
		case xml.EndElement:
			name := t.Name.Local
			switch name {
			case w.pElem:
				w.endParagraph()
			case w.tcElem:
				if w.tblDepth == 1 {
					w.curRow = append(w.curRow, w.curCell.String())
				}
			case w.trElem:
				if w.tblDepth == 1 && len(w.curRow) > 0 {
					w.emitLine(joinRecord(w.curRow))
				}
			case w.tblElem:
				w.tblDepth--
			}
			w.stack = w.stack[:len(w.stack)-1]
		case xml.CharData:
			// 文本只可能出现在段落内的 t 元素里；其余 CharData（样式空白、指令文本）一律忽略。
			if w.top() == w.tElem && w.paraOpen() {
				w.paraBuf.Write(t)
			}
		}
	}
}

// emitLine 输出一行并计入增量字符预算（换行符一并计）；超限记录到
// budgetErr，由 walk 在下一个 token 前中断。
func (w *ooxmlWalker) emitLine(line string) {
	w.emit(line)
	if w.budget != nil && w.budgetErr == nil {
		w.budgetErr = w.budget.add(utf8.RuneCountInString(line) + 1)
	}
}

// paraOpen 最近是否打开了段落元素（文本只落在段落里）。
func (w *ooxmlWalker) paraOpen() bool {
	for i := len(w.stack) - 1; i >= 0; i-- {
		switch w.stack[i] {
		case w.pElem:
			return true
		case w.tblElem, w.tcElem:
			// 段落总是先于外层表格/单元格闭合，扫到它们说明文本不在段落里。
			return false
		}
	}
	return false
}

// endParagraph 段落结束：表格里归入当前单元格，正文直接成行（标题加前缀）。
func (w *ooxmlWalker) endParagraph() {
	text := w.paraBuf.String()
	w.paraBuf.Reset()
	if w.tblDepth > 0 {
		// 单元格里的多个段落用空格连接，保证一条记录始终一行。
		if w.curCell.Len() > 0 {
			w.curCell.WriteByte(' ')
		}
		w.curCell.WriteString(text)
		return
	}
	// 先算前缀再自增：pptx 标题占位符只给第一段（paraSeq==0）加井号。
	prefix := ""
	if w.stylePrefix != nil {
		prefix = w.stylePrefix(w)
	}
	w.paraSeq++
	if strings.TrimSpace(text) == "" {
		// 空段落输出空行（Word 里常用来做视觉间隔），连续空行由收尾规整压成一个；
		// 不能带上井号前缀，否则规整后会残留「#」孤行。
		w.emitLine("")
		return
	}
	w.emitLine(prefix + text)
}

// top / stackTop 取栈顶第 d 层的元素名。
func (w *ooxmlWalker) top() string { return w.stackTop(0) }

func (w *ooxmlWalker) stackTop(d int) string {
	if len(w.stack)-1-d < 0 {
		return ""
	}
	return w.stack[len(w.stack)-1-d]
}

// attrVal 取局部名为 key 的属性值。
func attrVal(attrs []xml.Attr, key string) string {
	for _, a := range attrs {
		if a.Name.Local == key {
			return a.Value
		}
	}
	return ""
}

// attrRelID 取 r:id（OOXML 关系命名空间）的属性值：sldId 之类元素同时有
// 普通 id 属性和 r:id，按局部名取会拿错。
func attrRelID(attrs []xml.Attr) string {
	for _, a := range attrs {
		if a.Name.Local == "id" && strings.Contains(a.Name.Space, "relationships") {
			return a.Value
		}
	}
	return ""
}

// stackTopIs 元素栈顶是否是指定元素名。
func stackTopIs(stack []string, name string) bool {
	return len(stack) > 0 && stack[len(stack)-1] == name
}

// stackHas 元素栈里是否出现过指定元素名。
func stackHas(stack []string, name string) bool {
	for _, n := range stack {
		if n == name {
			return true
		}
	}
	return false
}

// classifyXMLErr 把 XML 解码错误分类：防护上限错误原样透传，
// 其余（格式坏损）统一按损坏处理。
func classifyXMLErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrTooLarge), errors.Is(err, ErrCorrupted),
		errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	default:
		return fmt.Errorf("%w：XML 内容无法解析", ErrCorrupted)
	}
}
