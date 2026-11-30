// Package promptvars 是提示词变量占位符（{{变量名}}）的解析、校验与渲染，
// 由 agents（系统提示词）与 chat（生成回答时的变量替换）共用。原先
// agents 与 chat 各有一份逐字相同的实现，违反「跨模块只走 service 接口」；
// 纯函数下沉到本包（internal/pkg，允许各模块直接导入），两处统一调用
// 这里，改一处即可同步。
//
// 语法：{{变量名}}。变量名 1 到 32 个字符，可用字母（含中文）、数字、
// 下划线，不允许空格与符号。
package promptvars

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 占位符校验失败的业务码与 HTTP 状态（11407/422，沿用 agents 原来的号段；
// agents 与 prompt 的对外错误行为不变）。
const (
	errCodeInvalidPlaceholder = 11407
	errHTTPInvalidPlaceholder = 422
)

// 变量名的长度上下限（按字符数，即 rune 数）。
const (
	minVariableNameRunes = 1
	maxVariableNameRunes = 32
)

// placeholder 是扫描到的一个 {{...}} 片段。
type placeholder struct {
	raw    string // 含花括号的整段原文
	name   string // 花括号里的变量名
	ok     bool   // 变量名是否符合语法
	closed bool   // 是否找到了闭合的 }}（false 表示「{{」悬空）
}

// scanPlaceholders 顺序扫描提示词里的 {{...}} 片段并逐个交给 fn；
// 扫到没有闭合的「{{」时以 closed=false 交出剩余文本后结束。
func scanPlaceholders(prompt string, fn func(p placeholder)) {
	for i := 0; i < len(prompt); {
		j := strings.Index(prompt[i:], "{{")
		if j < 0 {
			return
		}
		start := i + j
		k := strings.Index(prompt[start+2:], "}}")
		if k < 0 {
			fn(placeholder{raw: prompt[start:], closed: false})
			return
		}
		end := start + 2 + k
		fn(placeholder{
			raw:    prompt[start : end+2],
			name:   prompt[start+2 : end],
			ok:     validVariableName(prompt[start+2 : end]),
			closed: true,
		})
		i = end + 2
	}
}

// ParseVariables 按首次出现的顺序解析提示词里的变量名并去重。
// 格式不合法的片段一律跳过：合法性是写路径（ValidatePlaceholders）的职责，
// 读取路径不因历史脏数据失败。
func ParseVariables(prompt string) []string {
	out := make([]string, 0, 4)
	seen := make(map[string]struct{}, 4)
	scanPlaceholders(prompt, func(p placeholder) {
		if !p.closed || !p.ok {
			return
		}
		if _, dup := seen[p.name]; dup {
			return
		}
		seen[p.name] = struct{}{}
		out = append(out, p.name)
	})
	return out
}

// ValidatePlaceholders 校验提示词里的占位符格式。出现变量名不合法
// （如 {{a b}}、{{}}）或没有闭合的「{{」时返回 422，说明里指出是哪一段。
func ValidatePlaceholders(prompt string) error {
	var bad error
	scanPlaceholders(prompt, func(p placeholder) {
		if bad != nil {
			return
		}
		switch {
		case !p.closed:
			bad = invalidPlaceholder(fmt.Sprintf(
				"系统提示词里的占位符「%s」没有闭合，需要写成 {{变量名}} 的形式", QuoteSegment(p.raw)))
		case !p.ok:
			bad = invalidPlaceholder(fmt.Sprintf(
				"系统提示词里的占位符 %s 不合法：变量名需要 %d 到 %d 个字符，只能用字母、数字、下划线与中文，不允许空格",
				QuoteSegment(p.raw), minVariableNameRunes, maxVariableNameRunes))
		}
	})
	return bad
}

// RenderPlaceholders 把提示词里语法合法的 {{变量名}} 片段替换成 vars 里
// 的值（agents 系统提示词与 chat 生成回答共用同一语义）：
//   - 只扫描原文一遍，值里即使含有 {{...}} 也不再展开；
//   - 没给的变量替换成空字符串，不保留花括号；是否允许缺变量由调用方
//     先用 ParseVariables 校验，本函数只负责替换；
//   - 语法不合法或没有闭合的片段原样保留。
func RenderPlaceholders(prompt string, vars map[string]string) string {
	if !strings.Contains(prompt, "{{") {
		return prompt
	}
	var b strings.Builder
	for i := 0; i < len(prompt); {
		j := strings.Index(prompt[i:], "{{")
		if j < 0 {
			b.WriteString(prompt[i:])
			return b.String()
		}
		start := i + j
		k := strings.Index(prompt[start+2:], "}}")
		if k < 0 {
			// 没有闭合的「{{」：连同其后原文整体保留
			b.WriteString(prompt[i:])
			return b.String()
		}
		end := start + 2 + k
		b.WriteString(prompt[i:start])
		name := prompt[start+2 : end]
		if validVariableName(name) {
			b.WriteString(vars[name]) // 没给的变量取零值空串
		} else {
			b.WriteString(prompt[start : end+2])
		}
		i = end + 2
	}
	return b.String()
}

// invalidPlaceholder 用统一业务码构造带具体说明的 422 错误。
func invalidPlaceholder(msg string) *errs.Error {
	return errs.New(errCodeInvalidPlaceholder, errHTTPInvalidPlaceholder, msg)
}

// ValidVariableName 变量名是否合法：1 到 32 个字符，字母（含中文）、数字、
// 下划线，不允许空格与符号。chat 模块的既有用例直接钉住这个判定，导出
// 让各模块的单测共用同一入口。
func ValidVariableName(name string) bool {
	return validVariableName(name)
}

// validVariableName 变量名是否合法：1 到 32 个字符，字母（含中文）、数字、
// 下划线，不允许空格与符号。
func validVariableName(name string) bool {
	n := utf8.RuneCountInString(name)
	if n < minVariableNameRunes || n > maxVariableNameRunes {
		return false
	}
	for _, r := range name {
		if r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue
		}
		return false
	}
	return true
}

// QuoteSegment 截取片段用于错误说明：太长时截断并加省略号，避免超长提示词
// 把错误信息撑爆。导出供 agents 的同语义函数复用（行为逐字不变）。
func QuoteSegment(raw string) string {
	const maxSegRunes = 40
	if utf8.RuneCountInString(raw) <= maxSegRunes {
		return raw
	}
	return TrimRunes(raw, maxSegRunes) + "…"
}

// TrimRunes 按字符数截断字符串（QuoteSegment 的内部实现，导出仅为保持
// agents 原有同名小工具的行为不变）。
func TrimRunes(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
