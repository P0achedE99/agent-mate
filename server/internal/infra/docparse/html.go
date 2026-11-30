package docparse

import (
	"context"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// htmlSkip 不产出正文的元素：脚本、样式、页面元信息与表单控件。
var htmlSkip = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true,
	"iframe": true, "svg": true, "canvas": true, "math": true,
	"head": true, "meta": true, "link": true, "title": true,
	"select": true, "option": true, "textarea": true, "button": true,
	"datalist": true, "input": true, "audio": true, "video": true,
	"source": true, "track": true, "object": true, "embed": true, "dialog": true,
}

// htmlBlock 块级元素：前后各换一行（单元格内退化为空格）。
var htmlBlock = map[string]bool{
	"p": true, "div": true, "li": true, "ul": true, "ol": true,
	"dl": true, "dt": true, "dd": true, "blockquote": true, "pre": true,
	"section": true, "article": true, "main": true, "aside": true,
	"header": true, "footer": true, "nav": true, "figure": true,
	"figcaption": true, "hr": true, "form": true, "fieldset": true,
	"address": true, "details": true, "summary": true,
}

// extractHTML 解析 HTML：h1–h6 加井号前缀、表格按行输出「 | 」记录、
// 脚本与样式忽略；整份文档算第 1 页。编码（UTF-8 BOM、GB18030）先在字节层统一处理。
func extractHTML(ctx context.Context, r io.ReaderAt, size int64) (*Document, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := readCappedBytes(ctx, r, size)
	if err != nil {
		return nil, err
	}
	root, err := html.Parse(strings.NewReader(decodeText(raw)))
	if err != nil {
		return nil, fmt.Errorf("%w：HTML 无法解析", ErrCorrupted)
	}
	w := &htmlWalker{budget: &charBudget{}}
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		w.walk(c, false)
		if w.budgetErr != nil {
			return nil, w.budgetErr
		}
	}
	return &Document{Kind: KindHTML, Pages: []Page{{Text: w.b.String()}}}, nil
}

// htmlWalker 按块级规则收集文本：单元格外换行、单元格内拍平。
// 表格用「进入 tr 时重置 cells、td/th 各自收一段文本」的方式处理，
// 嵌套表格整体拍平进当前单元格，不做递归记录。
type htmlWalker struct {
	b         strings.Builder
	lineStart bool // 光标是否已在行首：块级元素前后都换行，靠它去掉重复换行
	cells     []string
	cell      strings.Builder
	// budget/budgetErr 是输出侧增量字符预算：text/单元格写入逐段累计，
	// 超限记入 budgetErr，walk 在下一个节点前中断（HTML 的 DOM 树无法
	// 像流式解析器那样按 token 中断，靠预算把后续遍历变成空转后提前返回）。
	budget    *charBudget
	budgetErr error
}

func (w *htmlWalker) walk(n *html.Node, inCell bool) {
	if w.budgetErr != nil {
		return // 预算超限：剩余子树不再产出文本，extractHTML 统一报错
	}
	if n.Type == html.TextNode {
		// 源码缩进产生的纯空白文本节点不写入：否则块级边界之间会多出空行。
		if strings.TrimSpace(n.Data) == "" {
			return
		}
		if inCell {
			w.writeCell(n.Data)
		} else {
			w.text(n.Data)
		}
		return
	}
	if n.Type != html.ElementNode {
		// 注释、Document 等：不产出文本，继续遍历子节点。
		w.children(n, inCell)
		return
	}
	tag := n.Data
	if htmlSkip[tag] {
		return
	}
	switch tag {
	case "br":
		w.brk(inCell)
		return
	case "h1", "h2", "h3", "h4", "h5", "h6":
		level := int(tag[1] - '0')
		if inCell {
			// 表格单元格里出现标题：降级为普通文本，保持记录一行。
			w.cell.WriteByte(' ')
			w.children(n, true)
			w.cell.WriteByte(' ')
			return
		}
		w.newline()
		w.text(strings.Repeat("#", level) + " ")
		w.children(n, false)
		w.brk(false)
		return
	case "td", "th":
		if !inCell {
			w.cell.Reset()
			w.children(n, true)
			w.cells = append(w.cells, compactInline(w.cell.String()))
			return
		}
		// 嵌套表格的单元格：拍平进当前单元格。
		w.cell.WriteByte(' ')
		w.children(n, true)
		return
	case "tr":
		if !inCell {
			w.cells = nil
			w.children(n, false)
			w.emitRecord()
			return
		}
		w.cell.WriteByte(' ')
		w.children(n, true)
		return
	case "table":
		// 表格行/单元格的逻辑由 tr/td 自己接手，这里只负责前后换行。
		w.brk(inCell)
		w.children(n, inCell)
		w.brk(inCell)
		return
	}
	if htmlBlock[tag] {
		w.brk(inCell)
	}
	w.children(n, inCell)
	if htmlBlock[tag] {
		w.brk(inCell)
	}
}

func (w *htmlWalker) children(n *html.Node, inCell bool) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.walk(c, inCell)
	}
}

// text 向正文写一段文本（计入增量字符预算）；光标离开行首。
func (w *htmlWalker) text(s string) {
	w.b.WriteString(s)
	if w.budget != nil && w.budgetErr == nil {
		w.budgetErr = w.budget.add(utf8.RuneCountInString(s))
	}
	w.lineStart = false
}

// writeCell 向当前表格单元格写一段文本（计入同一份预算：单元格最终会
// 拼进正文）。
func (w *htmlWalker) writeCell(s string) {
	w.cell.WriteString(s)
	if w.budget != nil && w.budgetErr == nil {
		w.budgetErr = w.budget.add(utf8.RuneCountInString(s))
	}
}

// newline 只在不在行首时换行，块级元素「前后各换一行」不会产生空行。
func (w *htmlWalker) newline() {
	if !w.lineStart {
		w.b.WriteByte('\n')
		w.lineStart = true
	}
}

// brk 块级边界：单元格内压成空格（一条记录必须一行），否则换行。
func (w *htmlWalker) brk(inCell bool) {
	if inCell {
		w.cell.WriteByte(' ')
	} else {
		w.newline()
	}
}

// emitRecord 一行表格记录收尾：单元格用「 | 」连接，空记录不输出。
func (w *htmlWalker) emitRecord() {
	record := joinRecord(w.cells)
	w.cells = nil
	if strings.Trim(record, spaceCutset+" |") == "" {
		return
	}
	w.newline()
	w.text(record)
	w.brk(false)
}
