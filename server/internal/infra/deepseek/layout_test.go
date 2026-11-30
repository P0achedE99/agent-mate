package deepseek

import "testing"

func TestStripLayoutMarks(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"空串", "", ""},
		{"纯文本不动", "这是一段普通正文，含标点与数字 42。", "这是一段普通正文，含标点与数字 42。"},
		{
			"全角标签加坐标",
			"<｜ref｜>公司 logo<｜/ref｜><｜box｜>(12,34,567,890)\n正文内容",
			"公司 logo\n正文内容",
		},
		{
			"半角标签加方括号坐标",
			"<|ref|>Title<|/ref|><|box|>[1, 2, 3, 4]\nBody",
			"Title\nBody",
		},
		{
			"det 标记",
			"<｜det｜>(0,0,1000,1000)\n识别的表格文字",
			"识别的表格文字",
		},
		{
			"剥除后多余空行收敛",
			"第一段\n<｜box｜>(1,2,3,4)\n\n\n\n第二段",
			"第一段\n\n第二段",
		},
		{
			"首尾空白收敛",
			// ref 标签内的「开头标记」按设计保留（标签剥掉、内文留下）
			"\n\n<｜ref｜>开头标记<｜/ref｜>开头\n结尾\n",
			"开头标记开头\n结尾",
		},
		{
			"含斜杠的标签名",
			"<|section_header|>章节<|/section_header|>内容",
			"章节内容",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripLayoutMarks(tc.in); got != tc.want {
				t.Fatalf("StripLayoutMarks(%q) = %q, 期望 %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestStripLayoutMarksKeepsPlainText(t *testing.T) {
	// 无标记的长文应逐字保留
	text := "第一章 引言\n\n本方法采用深度学习模型，准确率达 98.7%。\n\n第二章 方法"
	if got := StripLayoutMarks(text); got != text {
		t.Fatalf("纯文本不应被改动: %q", got)
	}
}
