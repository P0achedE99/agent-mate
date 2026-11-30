package docparse

import (
	"errors"
	"strings"
	"testing"
)

func isTooLarge(err error) bool { return errors.Is(err, ErrTooLarge) }

func TestSuspiciousRules(t *testing.T) {
	old := MinCharsPerPage
	defer func() { MinCharsPerPage = old }()
	MinCharsPerPage = 100

	cases := []struct {
		name string
		doc  *Document
		want bool
	}{
		{"总字符为 0 的 PDF", &Document{Kind: KindPDF, Pages: []Page{{Text: ""}}, CharCount: 0}, true},
		{"总字符为 0 的 TXT", &Document{Kind: KindTXT, Pages: []Page{{Text: ""}}, CharCount: 0}, true},
		{"平均每页 150 字的 PDF", &Document{Kind: KindPDF, Pages: []Page{{}, {}}, CharCount: 300}, false},
		{"平均每页 50 字的 PDF", &Document{Kind: KindPDF, Pages: []Page{{}, {}}, CharCount: 100}, true},
		{"平均每页 100 字的 PDF（等于阈值不算低）", &Document{Kind: KindPDF, Pages: []Page{{}, {}}, CharCount: 200}, false},
		{"无页信息的 PDF", &Document{Kind: KindPDF, CharCount: 500}, false},
		{"平均每页 50 字的 DOCX", &Document{Kind: KindDOCX, Pages: []Page{{}}, CharCount: 50}, true},
		{"平均每页 50 字的 PPTX", &Document{Kind: KindPPTX, Pages: []Page{{}, {}}, CharCount: 100}, true},
		// TXT/MD/HTML/CSV 只看总字符数。
		{"平均 50 字的 TXT", &Document{Kind: KindTXT, Pages: []Page{{}}, CharCount: 50}, false},
		{"平均 50 字的 CSV", &Document{Kind: KindCSV, Pages: []Page{{}}, CharCount: 50}, false},
		{"平均 50 字的 HTML", &Document{Kind: KindHTML, Pages: []Page{{}}, CharCount: 50}, false},
	}
	for _, c := range cases {
		if got := c.doc.Suspicious(); got != c.want {
			t.Fatalf("%s：Suspicious() = %v，期望 %v", c.name, got, c.want)
		}
	}
}

func TestSuspiciousRespectsMinCharsPerPageVar(t *testing.T) {
	old := MinCharsPerPage
	defer func() { MinCharsPerPage = old }()
	MinCharsPerPage = 10
	doc := &Document{Kind: KindPDF, Pages: []Page{{}, {}}, CharCount: 100}
	if doc.Suspicious() {
		t.Fatal("调整阈值后平均每页 50 字不应判疑似扫描件")
	}
}

func TestExtractTextCharLimit(t *testing.T) {
	old := maxTotalChars
	maxTotalChars = 10
	defer func() { maxTotalChars = old }()
	raw := []byte(strings.Repeat("x", 20))
	_, err := extractBytes(t, KindTXT, raw)
	if !isTooLarge(err) {
		t.Fatalf("字符数超限期望 ErrTooLarge，得到 %v", err)
	}
}

func TestExtractCharCountRunes(t *testing.T) {
	// CharCount 按字符（rune）计，不是字节：3 个中文字符应计 3。
	doc, err := extractBytes(t, KindTXT, []byte("中文字"))
	if err != nil {
		t.Fatal(err)
	}
	if doc.CharCount != 3 {
		t.Fatalf("CharCount = %d，期望 3", doc.CharCount)
	}
}

func TestExtractKindMismatchIsCorrupted(t *testing.T) {
	// 用 PDF 去解 docx zip：应明确报损坏，而不是 panic 或给出垃圾文本。
	raw := buildDOCX(docxP("", "内容"))
	_, err := extractBytes(t, KindPDF, raw)
	if !errors.Is(err, ErrCorrupted) {
		t.Fatalf("类型不匹配期望 ErrCorrupted，得到 %v", err)
	}
}

func TestDocumentPageNumbersAfterFinalize(t *testing.T) {
	raw := minimalPDF(pdfTextContent("a"), pdfTextContent("b"))
	doc, err := extractBytes(t, KindPDF, raw)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range doc.Pages {
		if p.Number != i+1 {
			t.Fatalf("第 %d 页的 Number = %d", i, p.Number)
		}
	}
}

// TestIncrementalCharBudgetAbortsEarly 增量字符预算要在输出过程中拦截，
// 而不是等整份解析走完才在终点检查：docx 正文超过预算后追加一段会让
// XML 解析报「损坏」的垃圾标记——预算若是增量的，解析根本走不到垃圾
// 就被 ErrTooLarge 中断；若是终点检查，会先得到 ErrCorrupted。
func TestIncrementalCharBudgetAbortsEarly(t *testing.T) {
	old := maxTotalChars
	maxTotalChars = 5
	defer func() { maxTotalChars = old }()

	body := docxP("", "一段文字") + docxP("", "一段文字") + `</w:oops>`
	_, err := extractBytes(t, KindDOCX, buildDOCX(body))
	if !isTooLarge(err) {
		t.Fatalf("超预算的 docx 期望增量预算提前报 ErrTooLarge，得到 %v", err)
	}
}

// TestIncrementalCharBudgetSinglePageFormats 单页格式（txt/csv/html）同样
// 要在超限时得到 ErrTooLarge：txt 靠解码后的字符数检查，csv 靠逐条记录的
// 增量预算，html 靠文本节点的增量预算。html 的输入只用一个长正文段：
// 字节读取上限是 maxTotalChars 的 4 倍，标记过重的输入会被字节上限截断，
// 到不了字符预算。
func TestIncrementalCharBudgetSinglePageFormats(t *testing.T) {
	old := maxTotalChars
	maxTotalChars = 5
	defer func() { maxTotalChars = old }()

	if _, err := extractBytes(t, KindTXT, []byte(strings.Repeat("字", 12))); !isTooLarge(err) {
		t.Fatalf("超限 txt 期望 ErrTooLarge，得到 %v", err)
	}
	csvRaw := []byte("a,b\n1,2\n3,4\n5,6\n7,8\n")
	if _, err := extractBytes(t, KindCSV, csvRaw); !isTooLarge(err) {
		t.Fatalf("超限 csv 期望 ErrTooLarge，得到 %v", err)
	}
	maxTotalChars = 50
	htmlRaw := []byte("<html><body><p>" + strings.Repeat("字", 120) + "</p></body></html>")
	if _, err := extractBytes(t, KindHTML, htmlRaw); !isTooLarge(err) {
		t.Fatalf("超限 html 期望 ErrTooLarge，得到 %v", err)
	}
}
