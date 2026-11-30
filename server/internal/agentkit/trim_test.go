package agentkit

import (
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 每条消息固定 40 个 ASCII 字符，估算 10 个 token。
func asciiMsg(role llmtypes.Role, content string) llmtypes.Message {
	if content == "" {
		content = strings.Repeat("a", 40)
	}
	return llmtypes.Message{Role: role, Content: content}
}

func TestEstimateTokens(t *testing.T) {
	if n := EstimateTokens(asciiMsg(llmtypes.RoleUser, strings.Repeat("a", 100))); n != 25 {
		t.Fatalf("100 个 ASCII 字符 = %d，期望 25", n)
	}
	if n := EstimateTokens(asciiMsg(llmtypes.RoleUser, "你好世界")); n != 4 {
		t.Fatalf("4 个汉字 = %d，期望 4", n)
	}
	// 混合：3 个其他字符按 1 个 token 计
	if n := EstimateTokens(asciiMsg(llmtypes.RoleUser, "abc你")); n != 2 {
		t.Fatalf("abc你 = %d，期望 2", n)
	}
	// 推理与工具调用也计入
	m := llmtypes.Message{
		Role:      llmtypes.RoleAssistant,
		Content:   strings.Repeat("a", 8),
		Reasoning: strings.Repeat("b", 8),
		ToolCalls: []llmtypes.ToolCall{{ID: "x", Name: "calculator", Arguments: `{"x":1}`}},
	}
	// 正文 8/4=2，推理 2，工具名 10 字符 = 3，参数 7 字符 = 2 → 共 9
	if n := EstimateTokens(m); n != 9 {
		t.Fatalf("混合消息 = %d，期望 9", n)
	}
	// 多模态：文本块参与估算
	mb := llmtypes.Message{Role: llmtypes.RoleUser, Blocks: []llmtypes.ContentBlock{
		{Type: llmtypes.BlockTypeText, Text: strings.Repeat("c", 8)},
	}}
	if n := EstimateTokens(mb); n != 2 {
		t.Fatalf("文本块 = %d，期望 2", n)
	}
	if n := EstimateTokens(llmtypes.Message{}); n != 0 {
		t.Fatalf("空消息 = %d，期望 0", n)
	}
}

func TestTrimHistoryKeepsEverythingWhenBudgetFits(t *testing.T) {
	msgs := []llmtypes.Message{
		asciiMsg(llmtypes.RoleSystem, ""),
		asciiMsg(llmtypes.RoleUser, ""),
		asciiMsg(llmtypes.RoleAssistant, ""),
		asciiMsg(llmtypes.RoleUser, ""),
	}
	got := TrimHistory(msgs, 1000)
	if len(got) != len(msgs) {
		t.Fatalf("预算充足时应全部保留：保留 %d / %d", len(got), len(msgs))
	}
}

func TestTrimHistoryDropsOldMessages(t *testing.T) {
	msgs := []llmtypes.Message{
		asciiMsg(llmtypes.RoleUser, ""),      // 10
		asciiMsg(llmtypes.RoleAssistant, ""), // 10
		asciiMsg(llmtypes.RoleUser, ""),      // 10
	}
	// 预算 20：保住最新两组，最旧的丢弃
	got := TrimHistory(msgs, 20)
	if len(got) != 2 {
		t.Fatalf("保留数 = %d，期望 2", len(got))
	}
	if got[0].Role != llmtypes.RoleAssistant || got[1].Role != llmtypes.RoleUser {
		t.Fatalf("保留的内容不对：%s, %s", got[0].Role, got[1].Role)
	}
	// 顺序必须与原顺序一致
	got2 := TrimHistory(msgs, 10)
	if len(got2) != 1 || got2[0].Role != llmtypes.RoleUser {
		t.Fatalf("预算紧张时应只留最后一组：%+v", got2)
	}
}

func TestTrimHistoryKeepsSystemMessages(t *testing.T) {
	sys := asciiMsg(llmtypes.RoleSystem, "")
	msgs := []llmtypes.Message{
		sys,
		asciiMsg(llmtypes.RoleUser, ""),
		asciiMsg(llmtypes.RoleUser, ""),
	}
	got := TrimHistory(msgs, 10)
	if len(got) != 2 || got[0].Role != llmtypes.RoleSystem || got[1].Role != llmtypes.RoleUser {
		t.Fatalf("系统消息应始终保留：%+v", got)
	}
	// 中间的系统消息也保留，且顺序不变
	msgs2 := []llmtypes.Message{
		asciiMsg(llmtypes.RoleSystem, "s1"),
		asciiMsg(llmtypes.RoleUser, ""),
		asciiMsg(llmtypes.RoleSystem, "s2"),
		asciiMsg(llmtypes.RoleUser, "last"),
	}
	got2 := TrimHistory(msgs2, 10)
	if len(got2) != 3 || got2[0].Content != "s1" || got2[1].Content != "s2" || got2[2].Content != "last" {
		t.Fatalf("中间系统消息应按原顺序保留：%+v", got2)
	}
}

func TestTrimHistoryKeepsToolGroupTogether(t *testing.T) {
	asst := llmtypes.Message{
		Role:      llmtypes.RoleAssistant,
		Content:   strings.Repeat("a", 40),
		ToolCalls: []llmtypes.ToolCall{{ID: "t1", Name: "x", Arguments: `{}`}},
	}
	toolMsg1 := llmtypes.Message{Role: llmtypes.RoleTool, Content: strings.Repeat("b", 40), ToolCallID: "t1"}
	toolMsg2 := llmtypes.Message{Role: llmtypes.RoleTool, Content: strings.Repeat("c", 40), ToolCallID: "t1"}
	msgs := []llmtypes.Message{
		asciiMsg(llmtypes.RoleUser, ""), // 10
		asst, toolMsg1, toolMsg2,        // 组：30
		asciiMsg(llmtypes.RoleUser, ""), // 10
	}
	// 预算 45：最后一组(10) + 工具组(32，含工具调用的开销) 放得下，最旧的丢弃
	got := TrimHistory(msgs, 45)
	if len(got) != 4 {
		t.Fatalf("保留数 = %d，期望 4", len(got))
	}
	if got[0].Role != llmtypes.RoleAssistant || got[1].ToolCallID != "t1" || got[2].ToolCallID != "t1" {
		t.Fatalf("工具组不完整：%+v", got)
	}
	// 预算只有 20：工具组放不下就整组丢弃，绝不允许留下孤立的 tool 结果
	got2 := TrimHistory(msgs, 20)
	if len(got2) != 1 || got2[0].Role != llmtypes.RoleUser {
		t.Fatalf("工具组应整组丢弃：%+v", got2)
	}
}

func TestTrimHistoryKeepsLastGroupEvenOverBudget(t *testing.T) {
	asst := llmtypes.Message{
		Role:      llmtypes.RoleAssistant,
		Content:   strings.Repeat("a", 40),
		ToolCalls: []llmtypes.ToolCall{{ID: "t1", Name: "x", Arguments: `{}`}},
	}
	toolMsg := llmtypes.Message{Role: llmtypes.RoleTool, Content: strings.Repeat("b", 40), ToolCallID: "t1"}
	msgs := []llmtypes.Message{asst, toolMsg}
	// 预算再小，最后一组（含最后一条消息）也必须保留
	got := TrimHistory(msgs, 1)
	if len(got) != 2 || got[1].ToolCallID != "t1" {
		t.Fatalf("最后一组应完整保留：%+v", got)
	}
	// 最后一条消息是孤立消息时同样保留
	got2 := TrimHistory([]llmtypes.Message{asciiMsg(llmtypes.RoleUser, ""), asciiMsg(llmtypes.RoleUser, "最后")}, 1)
	if len(got2) != 1 || got2[0].Content != "最后" {
		t.Fatalf("至少应保留最后一条消息：%+v", got2)
	}
}

func TestTrimHistoryEdges(t *testing.T) {
	if got := TrimHistory(nil, 100); len(got) != 0 {
		t.Fatalf("空输入应返回空：%+v", got)
	}
	one := []llmtypes.Message{asciiMsg(llmtypes.RoleUser, "唯一")}
	if got := TrimHistory(one, 1); len(got) != 1 || got[0].Content != "唯一" {
		t.Fatalf("单条消息应保留：%+v", got)
	}
	// 预算非正数：只保留最后一组（加系统消息）
	msgs := []llmtypes.Message{
		asciiMsg(llmtypes.RoleSystem, ""),
		asciiMsg(llmtypes.RoleUser, ""),
		asciiMsg(llmtypes.RoleUser, ""),
	}
	got := TrimHistory(msgs, 0)
	if len(got) != 2 || got[0].Role != llmtypes.RoleSystem || got[1].Role != llmtypes.RoleUser {
		t.Fatalf("预算为 0 时应只留系统与最后一组：%+v", got)
	}
	// 不修改输入切片
	before := msgs[1].Content
	_ = TrimHistory(msgs, 0)
	if msgs[1].Content != before {
		t.Fatal("输入切片不应被修改")
	}
}
