package opsmon

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestTruncateMessage 按 rune 截断的边界：不超限原样返回、超限切到 n 个、
// 多字节字符不被切成半个、n<=0 返回空。
func TestTruncateMessage(t *testing.T) {
	cases := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"不超限原样返回", "上游超时", 300, "上游超时"},
		{"恰好等于上限", "abcd", 4, "abcd"},
		{"英文超限", strings.Repeat("x", 301), 300, strings.Repeat("x", 300)},
		{"中文按字符切不产生乱码", strings.Repeat("失", 301), 300, strings.Repeat("失", 300)},
		{"空串", "", 300, ""},
		{"上限为零", "abc", 0, ""},
		{"上限为负", "abc", -1, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := TruncateMessage(c.in, c.n)
			if got != c.want {
				t.Fatalf("TruncateMessage(%q, %d) = %d 字符，想要 %d 字符", c.in, c.n, utf8.RuneCountInString(got), utf8.RuneCountInString(c.want))
			}
			if got != "" && !utf8.ValidString(got) {
				t.Fatalf("截断结果不是合法 UTF-8: %q", got)
			}
		})
	}
}
