package docparse

import (
	"errors"
	"strings"
	"testing"
)

func TestExtractDOCXParagraphsAndHeadings(t *testing.T) {
	body := docxP("Heading1", "项目概述") +
		docxP("", "第一段正文。") +
		docxP("Heading2", "背景") +
		docxP("DocTitle", "年度报告") +
		docxP("1", "中文版三级标题") +
		docxP("", "结尾段落。")
	raw := buildDOCX(body)
	doc, err := extractBytes(t, KindDOCX, raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Pages) != 1 {
		t.Fatalf("docx 应整份算 1 页，得到 %d 页", len(doc.Pages))
	}
	want := strings.Join([]string{
		"# 项目概述",
		"第一段正文。",
		"## 背景",
		"# 年度报告",
		"### 中文版三级标题",
		"结尾段落。",
	}, "\n")
	if got := doc.Pages[0].Text; got != want {
		t.Fatalf("docx 文本 =\n%q\n期望\n%q", got, want)
	}
}

func TestExtractDOCXTable(t *testing.T) {
	body := docxTable([][2]string{{"名称", "数量"}, {"苹果", "3"}, {"香蕉", "5"}}) +
		docxP("", "表格后的段落")
	raw := buildDOCX(body)
	doc, err := extractBytes(t, KindDOCX, raw)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"名称 | 数量",
		"苹果 | 3",
		"香蕉 | 5",
		"表格后的段落",
	}, "\n")
	if got := doc.Pages[0].Text; got != want {
		t.Fatalf("docx 表格文本 =\n%q\n期望\n%q", got, want)
	}
}

func TestExtractDOCXTabAndBlankCollapse(t *testing.T) {
	body := docxP("", "段落甲。") + `<w:p/>` + `<w:p/>` + docxP("", "段落乙，") + docxP("", "续行")
	raw := buildDOCX(body)
	doc, err := extractBytes(t, KindDOCX, raw)
	if err != nil {
		t.Fatal(err)
	}
	// 空段落产生的多余空行要被压成一个。
	want := "段落甲。\n\n段落乙，\n续行"
	if got := doc.Pages[0].Text; got != want {
		t.Fatalf("docx 文本 = %q，期望 %q", got, want)
	}
}

func TestExtractDOCXCorrupted(t *testing.T) {
	full := buildDOCX(docxP("", "内容"))
	_, err := extractBytes(t, KindDOCX, full[:len(full)/2])
	if !errors.Is(err, ErrCorrupted) {
		t.Fatalf("截断 docx 期望 ErrCorrupted，得到 %v", err)
	}
	// 缺少 document.xml 的 zip 同样是损坏。
	raw := zipFromFiles(map[string]string{"unrelated.txt": "x"})
	_, err = extractBytes(t, KindDOCX, raw)
	if !errors.Is(err, ErrCorrupted) {
		t.Fatalf("缺正文的 docx 期望 ErrCorrupted，得到 %v", err)
	}
}

func TestExtractDOCXSuspicious(t *testing.T) {
	// 字符数远低于 MinCharsPerPage：docx 单页平均字符数不足，应判疑似扫描件。
	old := MinCharsPerPage
	MinCharsPerPage = 50
	defer func() { MinCharsPerPage = old }()

	sparse := buildDOCX(docxP("", "短文本"))
	doc, err := extractBytes(t, KindDOCX, sparse)
	if err != nil {
		t.Fatal(err)
	}
	if !doc.Suspicious() {
		t.Fatal("字符数过少的 docx 应判为疑似扫描件")
	}
}
