package docparse

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// extractBytes 便捷入口：从内存字节提取。
func extractBytes(t *testing.T, kind Kind, raw []byte) (*Document, error) {
	t.Helper()
	return Extract(t.Context(), kind, bytes.NewReader(raw), int64(len(raw)))
}

func TestExtractPDFTwoPages(t *testing.T) {
	raw := minimalPDF(
		pdfTextContent("Hello page one", "second line here"),
		pdfTextContent("Page two text"),
	)
	doc, err := extractBytes(t, KindPDF, raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Pages) != 2 {
		t.Fatalf("页数 = %d，期望 2", len(doc.Pages))
	}
	if doc.Pages[0].Number != 1 || doc.Pages[1].Number != 2 {
		t.Fatalf("页码错误：%v", doc.Pages)
	}
	if got := doc.Pages[0].Text; got != "Hello page one\nsecond line here" {
		t.Fatalf("第 1 页文本 = %q", got)
	}
	if got := doc.Pages[1].Text; got != "Page two text" {
		t.Fatalf("第 2 页文本 = %q", got)
	}
	if doc.CharCount != len([]rune("Hello page one\nsecond line here"))+len([]rune("Page two text")) {
		t.Fatalf("CharCount = %d", doc.CharCount)
	}
	// PDF 无法可靠判断标题：不应出现井号前缀。
	if strings.Contains(doc.Pages[0].Text, "#") {
		t.Fatalf("PDF 文本不应有井号前缀：%q", doc.Pages[0].Text)
	}
}

func TestExtractPDFWithoutTextIsSuspicious(t *testing.T) {
	// 页面内容流里没有任何文本操作符（图片型/扫描件的提取结果形态）。
	raw := minimalPDF("1 w\n0 G\n", "1 w\n")
	doc, err := extractBytes(t, KindPDF, raw)
	if err != nil {
		t.Fatal(err)
	}
	if doc.CharCount != 0 {
		t.Fatalf("CharCount = %d，期望 0", doc.CharCount)
	}
	if !doc.Suspicious() {
		t.Fatal("无文本 PDF 应判为疑似扫描件")
	}
}

func TestExtractPDFNormalTextNotSuspicious(t *testing.T) {
	line := strings.Repeat("word ", 30) // 远超 MinCharsPerPage
	raw := minimalPDF(pdfTextContent(line, line), pdfTextContent(line, line))
	doc, err := extractBytes(t, KindPDF, raw)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Suspicious() {
		t.Fatal("正常文本 PDF 不应判为疑似扫描件")
	}
}

func TestExtractPDFCorrupted(t *testing.T) {
	for _, raw := range [][]byte{
		[]byte("definitely not a pdf document"),
		[]byte("%PDF-1.4\nbroken"),
	} {
		_, err := extractBytes(t, KindPDF, raw)
		if !errors.Is(err, ErrCorrupted) {
			t.Fatalf("损坏 PDF 期望 ErrCorrupted，得到 %v", err)
		}
	}
}

func TestExtractPDFPageLimit(t *testing.T) {
	old := maxPages
	maxPages = 2
	defer func() { maxPages = old }()
	raw := minimalPDF(pdfTextContent("p1"), pdfTextContent("p2"), pdfTextContent("p3"))
	_, err := extractBytes(t, KindPDF, raw)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("页数超限期望 ErrTooLarge，得到 %v", err)
	}
}

func TestExtractPDFEmptyPageWarning(t *testing.T) {
	raw := minimalPDF(pdfTextContent("page one text"), "", pdfTextContent("page three text"))
	doc, err := extractBytes(t, KindPDF, raw)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range doc.Warnings {
		if strings.Contains(w, "第 2 页") && strings.Contains(w, "没有提取到文字") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应有「第 2 页没有提取到文字」警告，得到 %v", doc.Warnings)
	}
}

func TestExtractCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw := minimalPDF(pdfTextContent("x"))
	_, err := Extract(ctx, KindPDF, bytes.NewReader(raw), int64(len(raw)))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消的 ctx 期望 context.Canceled，得到 %v", err)
	}
}
