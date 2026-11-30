// 提示词变量的替换：把系统提示词里的 {{变量名}} 按会话变量填值。实现
// 已下沉到共享包 internal/pkg/promptvars（agents、prompt、chat 三处共用
// 同一份，改一处即可同步），这里的 renderSystemPrompt 只是生成链路里的
// 稳定入口，行为逐字不变。
package chat

import (
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/promptvars"
)

// renderSystemPrompt 把系统提示词里的占位符替换成会话变量值：
//   - 只扫描原文一遍，值里即使含有 {{...}} 也不再展开；
//   - 没填的变量替换成空字符串，不保留花括号；
//   - 语法不合法的片段原样保留（写路径已校验占位符，内置提示词不含占位符）。
func renderSystemPrompt(prompt string, vars map[string]string) string {
	return promptvars.RenderPlaceholders(prompt, vars)
}

// validVariableName 变量名是否合法（共享包的同一判定；既有用例钉住行为）。
func validVariableName(name string) bool {
	return promptvars.ValidVariableName(name)
}
