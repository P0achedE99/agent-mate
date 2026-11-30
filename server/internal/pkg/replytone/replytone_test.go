package replytone

import "testing"

// TestStripInvisible 验证不可见字符清洗：NUL、C0/C1 控制、DEL、零宽字符、
// bidi 覆盖符与 BOM 都被剔除，正常文字（含中文与空格）原样保留；
// 仅由不可见字符组成的文本清洗后为空。
func TestStripInvisible(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"正常文本不动", "像老朋友一样说话", "像老朋友一样说话"},
		{"NUL 剔除", "a\u0000b", "ab"},
		{"C0 控制字符剔除（普通字符保留）", "\u0001\u0002\u0007\u0008x\u000B\u000Cy", "xy"},
		{"DEL 与 C1 剔除", "a\u007Fb\u009Fc", "abc"},
		{"零宽与 bidi 剔除", "\u200B温\u200C柔\u202A耐\u202E心\uFEFF", "温柔耐心"},
		{"仅不可见字符清空", "\u200B\u200B\u0000", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := StripInvisible(c.in); got != c.want {
				t.Fatalf("StripInvisible(%q) = %q，期望 %q", c.in, got, c.want)
			}
		})
	}
}

// TestKnown 清单完整性：七个取值、auto 在列、IsKnown 对脏值返回 false。
func TestKnown(t *testing.T) {
	if len(Known) != 7 {
		t.Fatalf("应有 7 个取值，got %d", len(Known))
	}
	if !IsKnown(Auto) || !IsKnown(Custom) || IsKnown("angry") || IsKnown("") {
		t.Fatalf("IsKnown 判定不对")
	}
}
