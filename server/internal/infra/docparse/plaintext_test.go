package docparse

import (
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func gb18030Bytes(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestExtractTXT(t *testing.T) {
	raw := []byte("第一行\n\n\n\n第二行  \n")
	doc, err := extractBytes(t, KindTXT, raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Pages) != 1 {
		t.Fatalf("txt 应整份算 1 页，得到 %d", len(doc.Pages))
	}
	if got := doc.Pages[0].Text; got != "第一行\n\n第二行" {
		t.Fatalf("txt 文本 = %q", got)
	}
}

func TestExtractTXTWithBOM(t *testing.T) {
	raw := []byte("\xEF\xBB\xBF带 BOM 的内容")
	doc, err := extractBytes(t, KindTXT, raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Pages[0].Text; got != "带 BOM 的内容" {
		t.Fatalf("BOM 应被剥掉：%q", got)
	}
}

func TestExtractTXTGB18030(t *testing.T) {
	doc, err := extractBytes(t, KindTXT, gb18030Bytes(t, "旧编码文档\n第二行"))
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Pages[0].Text; got != "旧编码文档\n第二行" {
		t.Fatalf("GB18030 txt 解码错误：%q", got)
	}
}

func TestExtractMDKeepsHeadings(t *testing.T) {
	raw := []byte("# 一级标题\n\n## 二级标题\n\n正文段落。")
	doc, err := extractBytes(t, KindMD, raw)
	if err != nil {
		t.Fatal(err)
	}
	want := "# 一级标题\n\n## 二级标题\n\n正文段落。"
	if got := doc.Pages[0].Text; got != want {
		t.Fatalf("md 应原样保留井号标题：%q", got)
	}
}

func TestExtractCSV(t *testing.T) {
	raw := []byte("名称,数量,备注\n苹果,3,\"含,逗号\"\n香蕉,5,\"多\n行备注\"\n")
	doc, err := extractBytes(t, KindCSV, raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Pages) != 1 {
		t.Fatalf("csv 应整份算 1 页，得到 %d", len(doc.Pages))
	}
	lines := strings.Split(doc.Pages[0].Text, "\n")
	if len(lines) != 3 {
		t.Fatalf("引号内的换行不应拆行：%q", doc.Pages[0].Text)
	}
	want := []string{
		"名称 | 数量 | 备注",
		"苹果 | 3 | 含,逗号",
		"香蕉 | 5 | 多 行备注", // 单元格内换行压成空格，记录保持一行
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("第 %d 行 = %q，期望 %q", i+1, lines[i], want[i])
		}
	}
}

func TestExtractCSVGB18030(t *testing.T) {
	doc, err := extractBytes(t, KindCSV, gb18030Bytes(t, "地区,销售额\n华东,1200\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := "地区 | 销售额\n华东 | 1200"
	if got := doc.Pages[0].Text; got != want {
		t.Fatalf("GB18030 csv 解码错误：%q", got)
	}
}
