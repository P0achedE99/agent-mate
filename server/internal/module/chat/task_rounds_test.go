// task_rounds_test.go 是子 agent 任务链路在会话侧的审查修复用例：走真实
// 运行器（假模型脚本）验证「MaxRounds 确实传到了运行器」与 tool_limit 只
// 认运行器的上限信号；taskflow 的放行凭证摘要与确认摘要为纯函数用例。
package chat

import (
	"context"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// TestRunHeadlessMaxRoundsReachesRunner 无头任务运行把任务给定的轮数上限
// 传到运行器：脚本让模型连续发起工具调用，MaxRounds=2 时运行器执行两轮后
// 进入总结轮（模型调用 4 次）并以 tool_limit 收口；上限没接到时（修复前）
// 会跑到脚本自然结束（4 次调用、stop 收口），用例失败。
func TestRunHeadlessMaxRoundsReachesRunner(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	model := &fakeModel{usage: llmTypesUsage(1, 1)}
	model.script = [][]llmtypes.StreamEvent{
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"expression":"1+1"}`})},
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-2", Name: "calculator", Arguments: `{"expression":"2+2"}`})},
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-3", Name: "calculator", Arguments: `{"expression":"3+3"}`})},
		{llmtypes.ContentDelta("全部算完"), llmtypes.FinishEvent(llmtypes.FinishStop, nil)},
	}
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	res, err := svc.RunHeadless(context.Background(), testUserID, HeadlessRunInput{
		AgentID:   testAgentID,
		Title:     "子任务 · 轮数上限",
		Prompt:    "连算三题",
		Headless:  true,
		MaxRounds: 2,
	})
	if err != nil {
		t.Fatalf("无头运行失败: %v", err)
	}
	if got := model.calls.Load(); got != 4 {
		t.Fatalf("MaxRounds=2 应执行两轮工具后进入总结轮（4 次模型调用），实际 %d", got)
	}
	if res.FinishReason != "tool_limit" {
		t.Fatalf("运行器的上限信号应映射成 tool_limit: %q (status=%s)", res.FinishReason, res.Status)
	}
}

// TestRunHeadlessNaturalFinishAtLimit 恰好在最后一轮自然收尾：模型不再发起
// 工具调用、以 stop 收口——不得被误判成 tool_limit（恢复后会 1≥1 永远
// 完不成的那个回归）。
func TestRunHeadlessNaturalFinishAtLimit(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	model := &fakeModel{usage: llmTypesUsage(1, 1)}
	model.script = [][]llmtypes.StreamEvent{
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"expression":"1+1"}`})},
		{llmtypes.ContentDelta("直接答完"), llmtypes.FinishEvent(llmtypes.FinishStop, nil)},
	}
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	res, err := svc.RunHeadless(context.Background(), testUserID, HeadlessRunInput{
		AgentID:   testAgentID,
		Title:     "子任务 · 最后一轮自然结束",
		Prompt:    "算一题",
		Headless:  true,
		MaxRounds: 2,
	})
	if err != nil {
		t.Fatalf("无头运行失败: %v", err)
	}
	if res.FinishReason == "tool_limit" || res.Status != StatusCompleted {
		t.Fatalf("最后一轮自然收尾不应判成上限暂停: finish=%q status=%s", res.FinishReason, res.Status)
	}
}

// TestArgsDigestAndMatch 放行凭证的指纹与匹配：键序不同的同一参数同指纹；
// 工具名或参数任一不同都不放行。
func TestArgsDigestAndMatch(t *testing.T) {
	a := argsDigest([]byte(`{"url":"https://example.com","method":"GET"}`))
	b := argsDigest([]byte(`{"method":"GET","url":"https://example.com"}`))
	if a == "" || a != b {
		t.Fatalf("键序不同的同一参数应同指纹: %q vs %q", a, b)
	}
	c := argsDigest([]byte(`{"url":"https://other.com","method":"GET"}`))
	if c == a {
		t.Fatal("参数实质变化应得到不同指纹")
	}
	approved := &HeadlessApprovedCall{ToolName: "custom_http", ArgsDigest: a}
	if !matchApprovedCall(approved, "custom_http", []byte(`{"method":"GET","url":"https://example.com"}`)) {
		t.Fatal("同工具同参数应命中放行凭证")
	}
	if matchApprovedCall(approved, "custom_http", []byte(`{"url":"https://other.com"}`)) {
		t.Fatal("参数不一致不应放行（那是另一次操作）")
	}
	if matchApprovedCall(approved, "mcp_write", []byte(`{"url":"https://example.com"}`)) {
		t.Fatal("工具名不一致不应放行")
	}
	if matchApprovedCall(nil, "custom_http", []byte(`{}`)) {
		t.Fatal("无凭证不应放行")
	}
}

// TestConfirmSummary 确认摘要可读且不泄露敏感参数值：白名单字段的值截断
// 带出，敏感 / 未白名单字段只报键名。
func TestConfirmSummary(t *testing.T) {
	s := confirmSummary("custom_http", []byte(`{"url":"https://example.com/api","method":"POST","api_key":"sk-secret-value","body":{"a":1}}`))
	if !strings.Contains(s, "custom_http") || !strings.Contains(s, "url=https://example.com/api") {
		t.Fatalf("摘要应带工具名与白名单字段值: %q", s)
	}
	if strings.Contains(s, "sk-secret-value") {
		t.Fatalf("敏感参数值不得进摘要: %q", s)
	}
	if !strings.Contains(s, "api_key=…") {
		t.Fatalf("敏感字段应只报键名: %q", s)
	}
}
