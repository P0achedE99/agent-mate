package docparse

import (
	"strings"
	"testing"
)

func TestExtractXLSTwoSheets(t *testing.T) {
	doc, err := extractBytes(t, KindXLSX, buildXLSX())
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Pages) != 2 {
		t.Fatalf("工作表页数 = %d，期望 2", len(doc.Pages))
	}
	// 每行一条记录、单元格「 | 」连接、日期显示成日期而非序列号 45344/45357。
	want1 := strings.Join([]string{
		"名称 | 入库日期",
		"苹果 | 42 | 2024-02-22",
		"香蕉 | 7.5 | 2024-03-06",
	}, "\n")
	if got := doc.Pages[0].Text; got != want1 {
		t.Fatalf("工作表 1 文本 =\n%q\n期望\n%q", got, want1)
	}
	want2 := strings.Join([]string{
		"区域 | TRUE",
		"华东 | #DIV/0!",
	}, "\n")
	if got := doc.Pages[1].Text; got != want2 {
		t.Fatalf("工作表 2 文本 =\n%q\n期望\n%q", got, want2)
	}
}

func TestExtractXLSXDateNotSerial(t *testing.T) {
	doc, err := extractBytes(t, KindXLSX, buildXLSX())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(doc.Pages[0].Text, "45344") || strings.Contains(doc.Pages[0].Text, "45357") {
		t.Fatalf("日期不应输出序列号：%q", doc.Pages[0].Text)
	}
}

func TestExtractXLSXSheetLimit(t *testing.T) {
	old := maxPages
	maxPages = 1
	defer func() { maxPages = old }()
	_, err := extractBytes(t, KindXLSX, buildXLSX())
	if !isTooLarge(err) {
		t.Fatalf("工作表数超限期望 ErrTooLarge，得到 %v", err)
	}
}

func TestExtractXLSXCorrupted(t *testing.T) {
	raw := buildXLSX()
	_, err := extractBytes(t, KindXLSX, raw[:len(raw)/3])
	if !isCorruptedOrTooLarge(err) {
		t.Fatalf("截断 xlsx 期望 ErrCorrupted，得到 %v", err)
	}
}

func TestColIndex(t *testing.T) {
	cases := []struct {
		ref  string
		want int
	}{
		{"A1", 0}, {"B3", 1}, {"Z9", 25}, {"AA2", 26}, {"AC", 28},
	}
	for _, c := range cases {
		if got := colIndex(c.ref); got != c.want {
			t.Fatalf("colIndex(%q) = %d，期望 %d", c.ref, got, c.want)
		}
	}
}

func TestFormatSerialCustomFormat(t *testing.T) {
	// 自定义格式 yyyy"年"m"月"d"日"：引号字面量保留，token 渲染。
	got := formatSerial(45344, `yyyy"年"m"月"d"日"`, false)
	if got != "2024年2月22日" {
		t.Fatalf("formatSerial = %q", got)
	}
	// 时间格式：h:mm 分支的 m 是分钟。
	if got := formatSerial(0.5, "h:mm", false); got != "12:00" {
		t.Fatalf("formatSerial(0.5) = %q", got)
	}
}
