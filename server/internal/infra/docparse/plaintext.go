package docparse

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// extractTXT 解析纯文本：整份文档算第 1 页；编码按 BOM 与 GB18030 兜底处理。
func extractTXT(ctx context.Context, r io.ReaderAt, size int64) (*Document, error) {
	return extractSimpleDoc(ctx, KindTXT, r, size)
}

// extractMD 解析 Markdown：整份文档算第 1 页，井号标题原样保留。
func extractMD(ctx context.Context, r io.ReaderAt, size int64) (*Document, error) {
	return extractSimpleDoc(ctx, KindMD, r, size)
}

// extractSimpleDoc TXT/MD 共用：读入（带上限、分块检查 ctx）、解码、单页输出。
// 解码后按字符数判限：字节读取上限是 maxTotalChars 的 4 倍（多字节编码的单字符
// 上限），全单字节编码的输入仍可能折出超限字符数，这里立即拒绝。
func extractSimpleDoc(ctx context.Context, kind Kind, r io.ReaderAt, size int64) (*Document, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := readCappedBytes(ctx, r, size)
	if err != nil {
		return nil, err
	}
	text := decodeText(raw)
	if utf8.RuneCountInString(text) > maxTotalChars {
		return nil, fmt.Errorf("%w：提取文本超过 %d 字符", ErrTooLarge, maxTotalChars)
	}
	return &Document{Kind: kind, Pages: []Page{{Text: text}}}, nil
}

// extractCSV 解析 CSV：每条记录一行、单元格用「 | 」连接；整份文档算第 1 页。
// 记录逐条计入增量字符预算，超限立即拒绝。
func extractCSV(ctx context.Context, r io.ReaderAt, size int64) (*Document, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := readCappedBytes(ctx, r, size)
	if err != nil {
		return nil, err
	}
	cr := csv.NewReader(bytes.NewReader([]byte(decodeText(raw))))
	cr.FieldsPerRecord = -1 // 各行列数允许不同
	cr.LazyQuotes = true    // 旧系统导出的 CSV 引号常不规范，宽松处理
	budget := &charBudget{}
	var lines []string
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				return nil, fmt.Errorf("%w：CSV 第 %d 行无法解析", ErrCorrupted, pe.Line)
			}
			return nil, fmt.Errorf("%w：CSV 无法解析", ErrCorrupted)
		}
		line := joinRecord(rec)
		if err := budget.add(utf8.RuneCountInString(line) + 1); err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	return &Document{Kind: KindCSV, Pages: []Page{{Text: strings.Join(lines, "\n")}}}, nil
}

// readCappedBytes 把整份文本读进内存。字节上限取 maxTotalChars*4：
// UTF-8/GB18030 单字符最多 4 字节，不超过字符上限的文档必然完整读入，
// 只有可能超限的文档才会被截断（随后在字符数检查处报 ErrTooLarge）。
// 分块读取，每块检查一次 ctx：入口处的单次检查拦不住超大文件的读取过程。
func readCappedBytes(ctx context.Context, r io.ReaderAt, size int64) ([]byte, error) {
	rs := &readerAtSeeker{r: r}
	lr := io.LimitReader(rs, int64(maxTotalChars)*4)
	buf := make([]byte, 0, 64<<10)
	chunk := make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := lr.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w：文件内容无法读取", ErrCorrupted)
		}
	}
}
