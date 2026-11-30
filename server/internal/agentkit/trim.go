package agentkit

import (
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// EstimateTokens 粗略估算一条消息占用的 token 数：中日韩字符每个约 1 个 token，
// 其他字符每 4 个约 1 个 token。只用于上下文窗口预算，不追求精确。
func EstimateTokens(msg llmtypes.Message) int {
	n := countTokens(msg.TextContent())
	n += countTokens(msg.Reasoning)
	for _, tc := range msg.ToolCalls {
		n += countTokens(tc.Name)
		n += countTokens(tc.Arguments)
	}
	return n
}

func countTokens(s string) int {
	cjk, other := 0, 0
	for _, r := range s {
		if isCJK(r) {
			cjk++
		} else {
			other++
		}
	}
	return cjk + (other+3)/4
}

// isCJK 判断一个字符是否属于中日韩文字及其配套符号范围。
func isCJK(r rune) bool {
	switch {
	case r >= 0x2E80 && r <= 0x2EFF: // 汉字部首
	case r >= 0x3000 && r <= 0x303F: // CJK 符号与标点
	case r >= 0x3040 && r <= 0x30FF: // 平假名、片假名
	case r >= 0x3130 && r <= 0x318F: // 谚文字母（兼容）
	case r >= 0x3400 && r <= 0x4DBF: // 汉字扩展 A
	case r >= 0x4E00 && r <= 0x9FFF: // 汉字
	case r >= 0xAC00 && r <= 0xD7AF: // 谚文音节
	case r >= 0xF900 && r <= 0xFAFF: // 汉字兼容表意
	case r >= 0xFF00 && r <= 0xFFEF: // 全角形式
	default:
		return false
	}
	return true
}

// TrimHistory 按 token 预算裁剪历史消息：从最新往回保留，超出预算的更早历史丢弃；
// 系统消息始终保留；带工具调用的 assistant 消息与它后面的 tool 结果消息作为一个
// 整体，不会被拆开；即使预算再小，最后一条消息所在的那一组也始终保留。
func TrimHistory(msgs []llmtypes.Message, maxTokens int) []llmtypes.Message {
	n := len(msgs)
	if n == 0 {
		return nil
	}
	// 分组：组头是非 tool 消息，其后连续的 tool 结果消息与它绑定
	type msgGroup struct{ start, end int }
	groups := make([]msgGroup, 0, n)
	for i := 0; i < n; {
		j := i + 1
		for j < n && msgs[j].Role == llmtypes.RoleTool {
			j++
		}
		groups = append(groups, msgGroup{start: i, end: j})
		i = j
	}
	keep := make([]bool, n)
	groupCost := func(g msgGroup) int {
		cost := 0
		for k := g.start; k < g.end; k++ {
			cost += EstimateTokens(msgs[k])
		}
		return cost
	}
	// 最后一组无条件保留：至少保住最后一条消息，同时不拆散工具调用与结果
	last := groups[len(groups)-1]
	total := groupCost(last)
	for k := last.start; k < last.end; k++ {
		keep[k] = true
	}
	// 从倒数第二组向前，装得下就保留；一旦放不下就停止，更早的历史整体丢弃
	for gi := len(groups) - 2; gi >= 0; gi-- {
		cost := groupCost(groups[gi])
		if total+cost > maxTokens {
			break
		}
		for k := groups[gi].start; k < groups[gi].end; k++ {
			keep[k] = true
		}
		total += cost
	}
	// 系统消息无论出现在哪里都保留
	for i, m := range msgs {
		if m.Role == llmtypes.RoleSystem {
			keep[i] = true
		}
	}
	out := make([]llmtypes.Message, 0, n)
	for i, m := range msgs {
		if keep[i] {
			out = append(out, m)
		}
	}
	return out
}
