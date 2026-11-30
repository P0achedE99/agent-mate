// 占位符语法与解析的转发层：实现已下沉到共享包 internal/pkg/promptvars
// （agents、prompt、chat 三处共用同一份，改一处即可同步）。本文件保留同名
// 导出函数作为包内调用点与本包既有用例的稳定入口，行为逐字不变。
package agents

import (
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/promptvars"
)

// ParseVariables 按首次出现的顺序解析提示词里的变量名并去重。
// 格式不合法的片段一律跳过：合法性是写路径（ValidatePlaceholders）的职责，
// 读取路径不因历史脏数据失败。
func ParseVariables(prompt string) []string {
	return promptvars.ParseVariables(prompt)
}

// ValidatePlaceholders 校验提示词里的占位符格式。出现变量名不合法
// （如 {{a b}}、{{}}）或没有闭合的「{{」时返回 422，说明里指出是哪一段。
func ValidatePlaceholders(prompt string) error {
	return promptvars.ValidatePlaceholders(prompt)
}

// RenderPlaceholders 把提示词里语法合法的 {{变量名}} 片段替换成 vars 里
// 的值（渲染语义见 promptvars.RenderPlaceholders）。
func RenderPlaceholders(prompt string, vars map[string]string) string {
	return promptvars.RenderPlaceholders(prompt, vars)
}
