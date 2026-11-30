// Package docparse 把常见办公与文本格式解析成「按页或按单元组织的纯文本」，
// 供知识库摄取流水线与对话附件问答共用；同时判断是否疑似扫描件（文字量可疑地少）。
// 解析全部在本地完成，纯 Go 不依赖 CGO，并对 zip 炸弹、超长文本等畸形输入设上限防护。
package docparse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

// Kind 文档类型。
type Kind string

const (
	KindPDF  Kind = "pdf"
	KindDOCX Kind = "docx"
	KindXLSX Kind = "xlsx"
	KindPPTX Kind = "pptx"
	KindTXT  Kind = "txt"
	KindMD   Kind = "md"
	KindHTML Kind = "html"
	KindCSV  Kind = "csv"
)

// Page 一页（或一个分页单元）的文本，Number 从 1 开始。
type Page struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
}

// Document 一份解析结果。分页约定：PDF 按真实页码；pptx 每张幻灯片一页；
// xlsx 每个工作表一页；docx/txt/md/html/csv 整份文档算第 1 页。
type Document struct {
	Kind      Kind
	Pages     []Page
	CharCount int      // 提取到的总字符数（去首尾空白后）
	Warnings  []string // 中文说明，例如「第 3 页没有提取到文字」
}

var (
	// ErrUnsupportedKind 不支持的文件类型。
	ErrUnsupportedKind = errors.New("不支持的文件类型")
	// ErrCorrupted 文件损坏或无法解析。
	ErrCorrupted = errors.New("文件损坏或无法解析")
	// ErrTooLarge 超过页数或体积上限。
	ErrTooLarge = errors.New("超过页数或体积上限")
)

// MinCharsPerPage 平均每页字符数下限，低于它视为疑似扫描件。
// 用变量而非常量，是为了让包内测试能临时调小后构造「字数可疑」的样本。
var MinCharsPerPage = 100

// 上限防护。用变量而非常量，是为了让包内测试能临时调小后构造越界样本。
var (
	// maxPages 页数上限：与 OCR 接口一次能处理的页数上限对齐。
	maxPages = 1000
	// maxTotalChars 提取文本的总字符数上限，防止超大文档把内存与下游打爆。
	maxTotalChars = 8_000_000
)

// charBudget 是输出侧的增量字符预算：每产出一行/一页就累计一次，累计超过
// maxTotalChars 立即返回 ErrTooLarge。只在解析完的终点检查拦不住 zip 炸弹式
// 的输入——20 MB 的 docx 可能解压出数百 MB 文本，走完全程才被拒等于白烧
// 内存与 CPU。
type charBudget struct{ used int }

// add 累计 n 个字符并判断是否超限；超限后继续调用仍返回超限错误。
func (b *charBudget) add(n int) error {
	b.used += n
	if b.used > maxTotalChars {
		return fmt.Errorf("%w：提取文本超过 %d 字符", ErrTooLarge, maxTotalChars)
	}
	return nil
}

// DetectKind 依据文件名扩展名（优先）与 Content-Type 判断类型；不认识返回 ErrUnsupportedKind。
func DetectKind(filename, contentType string) (Kind, error) {
	return detectKind(filename, contentType)
}

// Extract 从只读随机访问源提取文本（r 可以是 *os.File 或内存字节切片）。
func Extract(ctx context.Context, kind Kind, r io.ReaderAt, size int64) (*Document, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	doc, err := extractGuarded(ctx, kind, r, size)
	if err != nil {
		return nil, err
	}
	finalize(doc)
	// 终点检查仍是权威口径（各提取路径的增量预算按规整前的文本计，只多不少），
	// 正常情况下增量预算已先触发，这里兜住遗漏的路径。
	if doc.CharCount > maxTotalChars {
		return nil, fmt.Errorf("%w：提取文本超过 %d 字符", ErrTooLarge, maxTotalChars)
	}
	return doc, nil
}

// extractGuarded 按类型分发，并把解析库在畸形输入下可能抛出的 panic 统一转成 ErrCorrupted。
func extractGuarded(ctx context.Context, kind Kind, r io.ReaderAt, size int64) (doc *Document, err error) {
	defer func() {
		if p := recover(); p != nil {
			doc, err = nil, fmt.Errorf("%w：解析过程中遇到异常内容", ErrCorrupted)
		}
	}()
	switch kind {
	case KindPDF:
		return extractPDF(ctx, r, size)
	case KindDOCX:
		return extractDOCX(ctx, r, size)
	case KindXLSX:
		return extractXLSX(ctx, r, size)
	case KindPPTX:
		return extractPPTX(ctx, r, size)
	case KindTXT:
		return extractTXT(ctx, r, size)
	case KindMD:
		return extractMD(ctx, r, size)
	case KindHTML:
		return extractHTML(ctx, r, size)
	case KindCSV:
		return extractCSV(ctx, r, size)
	default:
		return nil, ErrUnsupportedKind
	}
}

// finalize 统一收尾：规整每页文本、编号、统计字符数并给空页加警告。
func finalize(doc *Document) {
	total := 0
	for i := range doc.Pages {
		doc.Pages[i].Number = i + 1
		doc.Pages[i].Text = tidyText(doc.Pages[i].Text)
		n := utf8.RuneCountInString(doc.Pages[i].Text)
		total += n
		// 单页格式的空文档由 Suspicious 上报，不算页级警告。
		if n == 0 && len(doc.Pages) > 1 {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("第 %d 页没有提取到文字", i+1))
		}
	}
	doc.CharCount = total
}

// Suspicious 是否疑似扫描件/图片型文档：调用方据此决定改走 OCR。
// 规则：pdf/docx/pptx —— 页数大于 0 且平均每页字符数低于 MinCharsPerPage，或总字符数为 0；
// 其余格式 —— 仅当总字符数为 0。
func (d *Document) Suspicious() bool {
	if d.CharCount == 0 {
		return true
	}
	switch d.Kind {
	case KindPDF, KindDOCX, KindPPTX:
		if len(d.Pages) > 0 && d.CharCount/len(d.Pages) < MinCharsPerPage {
			return true
		}
	}
	return false
}

// readerAtSeeker 把 io.ReaderAt 适配成 io.ReadSeeker：Seek 只改内部游标，
// 不会移动底层源的共享读位置，因此对同一个 *os.File 的并发解析是安全的。
type readerAtSeeker struct {
	r   io.ReaderAt
	pos int64
}

func (s *readerAtSeeker) Read(p []byte) (int, error) {
	n, err := s.r.ReadAt(p, s.pos)
	s.pos += int64(n)
	return n, err
}

func (s *readerAtSeeker) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		s.pos = offset
	case io.SeekCurrent:
		s.pos += offset
	case io.SeekEnd:
		s.pos = offset
	default:
		return s.pos, fmt.Errorf("未知的定位方式 %d", whence)
	}
	return s.pos, nil
}
