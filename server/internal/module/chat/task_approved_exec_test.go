// task_approved_exec_test.go 是第三轮审查 P1-A 的会话侧用例：已批准的调用
// 由服务端在续跑开始时按原参数直接执行（走与正常工具调用相同的执行器），
// 执行结果作为续跑上下文交给模型（不再依赖模型复现参数，也不再弹确认）。
package chat

import (
	"context"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// TestRunHeadlessExecutesApprovedCall 续跑携带已批准调用：服务端按原参数
// 执行（假网关收到原始参数），执行结果注入最后一条用户消息（模型上下文里
// 能看到「已执行 + 结果 + 不要重复调用」的指示），工具步骤有开始与结束。
func TestRunHeadlessExecutesApprovedCall(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	customGW := newFakeCustomTools()
	svc.customTools = customGW
	spec := customSpecFixture(testID(520), "send_email", true)
	customGW.add(spec)
	customGW.setResult(spec.ID, CustomToolResult{Success: true, StatusCode: 200, BodyPreview: "邮件已发送"})
	ag.profile.EnabledTools = []string{customToolRefPrefix + spec.ID}

	model := &fakeModel{usage: llmtypes.Usage{InputTokens: 1, OutputTokens: 1}}
	model.script = [][]llmtypes.StreamEvent{
		{llmtypes.ContentDelta("好的，邮件已发出"), llmtypes.FinishEvent(llmtypes.FinishStop, nil)},
	}
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	var toolSteps []HeadlessStep
	res, err := svc.RunHeadless(context.Background(), testUserID, HeadlessRunInput{
		AgentID:     testAgentID,
		Title:       "子任务 · 已批准调用执行",
		Prompt:      "继续完成任务",
		Headless:    true,
		Confirmable: true,
		ExecApproved: &ExecApprovedCall{
			ToolName: "send_email",
			ArgsJSON: `{"city":"上海","to":"user@example.com","api_key":"sk-unit-test-secret"}`,
			Summary:  "调用工具 send_email",
		},
		OnStep: func(s HeadlessStep) { toolSteps = append(toolSteps, s) },
	})
	if err != nil {
		t.Fatalf("无头运行失败: %v", err)
	}
	if res.Status != StatusCompleted {
		t.Fatalf("应 completed: %s (%s)", res.Status, res.ErrorMessage)
	}
	// 服务端真的执行了那次调用（原始参数透传给网关执行器）
	if customGW.execCount() != 1 {
		t.Fatalf("已批准调用应被执行一次: %d", customGW.execCount())
	}
	// 模型上下文带执行结果指示（含结果正文与「不要重复调用」），且不带敏感参数值
	seen := model.seenMsgs[len(model.seenMsgs)-1]
	last := seen[len(seen)-1]
	if last.Role != llmtypes.RoleUser {
		t.Fatalf("指示应接在最后的用户消息上: %+v", last.Role)
	}
	if !strings.Contains(last.Content, "已按用户的批准执行了工具 send_email") ||
		!strings.Contains(last.Content, "邮件已发送") ||
		!strings.Contains(last.Content, "不要重复调用") {
		t.Fatalf("续跑上下文应带执行结果指示: %q", last.Content)
	}
	if strings.Contains(last.Content, "sk-unit-test-secret") {
		t.Fatalf("步骤摘要不得携带参数原值（含密钥形态的值）: %q", last.Content)
	}
	// 工具步骤有开始与结束（步骤事件与正常工具调用同形状：开始带工具名与
	// 输入摘要，结束带结果摘要——任务侧按 (task_id, seq) upsert 合并）
	var begins, ends int
	for _, s := range toolSteps {
		if s.Type != StepTypeTool || s.Index != 1 {
			continue
		}
		if s.Status == StepStatusRunning && s.Title == "send_email" {
			begins++
		}
		if s.Status == StepStatusDone && s.OutputSummary != "" {
			ends++
		}
	}
	if begins != 1 || ends != 1 {
		t.Fatalf("已批准调用的工具步骤应有开始与结束: begins=%d ends=%d (%+v)", begins, ends, toolSteps)
	}
}

// TestRunHeadlessApprovedCallToolMissing 已批准的工具本次运行不可用：失败
// 原因也注入续跑上下文，让模型据此调整（不再次弹出确认）。
func TestRunHeadlessApprovedCallToolMissing(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	model := &fakeModel{usage: llmtypes.Usage{InputTokens: 1, OutputTokens: 1}}
	model.script = [][]llmtypes.StreamEvent{
		{llmtypes.ContentDelta("换个方式完成"), llmtypes.FinishEvent(llmtypes.FinishStop, nil)},
	}
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	_, err := svc.RunHeadless(context.Background(), testUserID, HeadlessRunInput{
		AgentID:     testAgentID,
		Title:       "子任务 · 工具不可用",
		Prompt:      "继续完成任务",
		Headless:    true,
		Confirmable: true,
		ExecApproved: &ExecApprovedCall{
			ToolName: "send_email",
			ArgsJSON: `{"city":"上海"}`,
		},
	})
	if err != nil {
		t.Fatalf("无头运行失败: %v", err)
	}
	seen := model.seenMsgs[len(model.seenMsgs)-1]
	last := seen[len(seen)-1]
	if !strings.Contains(last.Content, "不可用") {
		t.Fatalf("失败原因应注入续跑上下文: %q", last.Content)
	}
}
