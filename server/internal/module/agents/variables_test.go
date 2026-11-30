package agents

import (
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func TestParseVariables(t *testing.T) {
	cases := []struct {
		name   string
		prompt string
		want   []string
	}{
		{"无占位符", "普通提示词，没有变量", []string{}},
		{"单个变量", "请把内容翻译成{{目标语言}}。", []string{"目标语言"}},
		{"按首现顺序", "{{b}} 与 {{a}}，再来一次 {{b}}", []string{"b", "a"}},
		{"去重保序", "{{topic}}-{{目标语言}}-{{topic}}", []string{"topic", "目标语言"}},
		{"下划线与数字", "{{topic_2}} 和 {{v1}}", []string{"topic_2", "v1"}},
		{"中英混合", "用{{lang_en_1}}风格", []string{"lang_en_1"}},
		{"相邻占位符", "{{a}}{{b}}", []string{"a", "b"}},
		{"非法片段跳过", "{{a b}} 和 {{ok}}", []string{"ok"}},
		{"空提示词", "", []string{}},
		{"花括号单边不成对", "只有 { 或 }，{{x}} 正常", []string{"x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseVariables(tc.prompt)
			if len(got) != len(tc.want) {
				t.Fatalf("得到 %v，期望 %v", got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("得到 %v，期望 %v", got, tc.want)
				}
			}
		})
	}
}

func TestParseVariablesNameBoundary(t *testing.T) {
	long32 := strings.Repeat("变", 32)
	if got := ParseVariables("{{" + long32 + "}}"); len(got) != 1 {
		t.Fatalf("32 字变量名应合法: %v", got)
	}
	long33 := strings.Repeat("变", 33)
	if got := ParseVariables("{{" + long33 + "}}"); len(got) != 0 {
		t.Fatalf("33 字变量名应非法被跳过: %v", got)
	}
	if got := ParseVariables("{{}}"); len(got) != 0 {
		t.Fatalf("空变量名应非法被跳过: %v", got)
	}
}

func TestValidatePlaceholders(t *testing.T) {
	// 合法：不报错
	for _, p := range []string{
		"",
		"没有占位符",
		"{{目标语言}}",
		"{{a_1}} 和 {{B}}",
		"{" + strings.Repeat("x", 32) + "}}", // 不构成 {{，是普通文本
	} {
		if err := ValidatePlaceholders(p); err != nil {
			t.Fatalf("提示词 %q 不应报错: %v", p, err)
		}
	}
	// 非法：返回 422，说明里指出是哪一段
	cases := []struct {
		name   string
		prompt string
		quote  string
	}{
		{"含空格", "写 {{a b}} 看看", "{{a b}}"},
		{"空名", "{{}} 在这里", "{{}}"},
		{"括号不成对", "写 {{a b} 看看", "{{a b}"},
		{"没有闭合", "开头 {{unclosed 后面没了", "{{unclosed 后面没了"},
		{"超长变量名", "{{" + strings.Repeat("y", 33) + "}}", ""},
		{"非法符号", "{{a+b}}", "{{a+b}}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePlaceholders(tc.prompt)
			if err == nil {
				t.Fatalf("提示词 %q 应报 422", tc.prompt)
			}
			be := errs.From(err)
			if be.HTTP != 422 {
				t.Fatalf("应映射为 422: %v", err)
			}
			if tc.quote != "" && !strings.Contains(err.Error(), tc.quote) {
				t.Fatalf("说明应指出片段 %s: %v", tc.quote, err)
			}
		})
	}
}
