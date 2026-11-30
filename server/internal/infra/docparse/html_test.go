package docparse

import (
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

const htmlFixture = `<!DOCTYPE html>
<html><head><title>页面标题</title><script>var shouldIgnore = "ignore";</script><style>.x { color: red; }</style></head>
<body>
<h1>标题一</h1>
<p>段落<span>续接</span>文字</p>
<h2>标题二</h2>
<table><tr><td>A</td><td>B</td></tr><tr><td><p>C1</p></td><td>C2</td></tr></table>
<p>表格后段落</p>
</body></html>`

func TestExtractHTML(t *testing.T) {
	doc, err := extractBytes(t, KindHTML, []byte(htmlFixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Pages) != 1 {
		t.Fatalf("HTML 应整份算 1 页，得到 %d", len(doc.Pages))
	}
	want := strings.Join([]string{
		"# 标题一",
		"段落续接文字", // 行内元素之间不插空格（中文排版）
		"## 标题二",
		"A | B",
		"C1 | C2", // 单元格内的块级元素拍平，记录仍是一行
		"表格后段落",
	}, "\n")
	if got := doc.Pages[0].Text; got != want {
		t.Fatalf("HTML 文本 =\n%q\n期望\n%q", got, want)
	}
	if strings.Contains(doc.Pages[0].Text, "ignore") || strings.Contains(doc.Pages[0].Text, "color") {
		t.Fatalf("脚本与样式应被忽略：%q", doc.Pages[0].Text)
	}
	if strings.Contains(doc.Pages[0].Text, "页面标题") {
		t.Fatalf("head 区内容（title）应被忽略：%q", doc.Pages[0].Text)
	}
}

func TestExtractHTMLGB18030(t *testing.T) {
	enc := simplifiedchinese.GB18030.NewEncoder()
	raw, err := enc.Bytes([]byte(`<html><body><p>中文正文内容</p></body></html>`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := extractBytes(t, KindHTML, raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.Pages[0].Text, "中文正文内容") {
		t.Fatalf("GB18030 HTML 应正确解码：%q", doc.Pages[0].Text)
	}
}

func TestExtractHTMLParagraphSplit(t *testing.T) {
	raw := []byte(`<div>第一段</div><div>第二段</div>`)
	doc, err := extractBytes(t, KindHTML, raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Pages[0].Text; got != "第一段\n第二段" {
		t.Fatalf("块级元素应换行：%q", got)
	}
}
