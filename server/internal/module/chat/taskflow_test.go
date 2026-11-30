// taskflow_test.go 是步骤发射器的单元用例：步骤按「开始 / 结束」两次回报、
// 同序号覆盖落库，收口那次必须带回开始时的标题与输入摘要。
package chat

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// collectSteps 用一个收集器构造发射器。
func collectSteps(offset int) (*stepEmitter, *[]HeadlessStep) {
	var got []HeadlessStep
	return newStepEmitter(func(s HeadlessStep) { got = append(got, s) }, offset), &got
}

// 收口工具步骤与思考步骤时，标题与输入摘要不被清空。
func TestStepEmitterKeepsTitleOnClose(t *testing.T) {
	e, got := collectSteps(0)

	e.beginThink("分析思考")
	e.endThink(true)
	e.beginTool("c1", "联网搜索", "关键词：科技新闻")
	e.beginTool("c2", "读取网页", "https://example.com")
	e.endTool("c1", true, "找到 3 条")
	e.finish() // c2 没有明确终态：按 skipped 收口

	byKey := map[string]HeadlessStep{}
	for _, s := range *got {
		byKey[s.Title+"/"+s.Status] = s
	}
	toolDone, ok := byKey["联网搜索/done"]
	if !ok {
		t.Fatalf("联网搜索应有 done 的收口回报: %+v", *got)
	}
	if toolDone.InputSummary != "关键词：科技新闻" || toolDone.OutputSummary != "找到 3 条" {
		t.Fatalf("收口时应带回输入摘要并带上输出摘要: %+v", toolDone)
	}
	toolSkipped, ok := byKey["读取网页/skipped"]
	if !ok {
		t.Fatalf("未收口的工具应由 finish 按 skipped 收口: %+v", *got)
	}
	if toolSkipped.InputSummary != "https://example.com" {
		t.Fatalf("兜底收口时也应带回输入摘要: %+v", toolSkipped)
	}
	if _, ok := byKey["分析思考/done"]; !ok {
		t.Fatalf("思考步骤收口时应带回标题: %+v", *got)
	}
	// 两个工具步骤的序号互不相同，且都紧跟在思考步骤（序号 1）之后
	if toolDone.Index == toolSkipped.Index || toolDone.Index <= 1 || toolSkipped.Index <= 1 {
		t.Fatalf("步骤序号应各不相同且连续: done=%d skipped=%d", toolDone.Index, toolSkipped.Index)
	}
}

// 续跑时序号从偏移量接着排，与已落库步骤连续。
func TestStepEmitterOffsetContinuesSequence(t *testing.T) {
	e, got := collectSteps(5)
	e.beginTool("c1", "读取网页", "x")
	e.endTool("c1", false, "失败")
	if len(*got) != 2 {
		t.Fatalf("应有开始与结束两次回报: %+v", *got)
	}
	for _, s := range *got {
		if s.Index != 6 {
			t.Fatalf("续跑的首个步骤序号应为 6，得到 %d", s.Index)
		}
	}
	if (*got)[1].Status != StepStatusFailed || (*got)[1].Title != "读取网页" {
		t.Fatalf("失败的收口应带状态与标题: %+v", (*got)[1])
	}
}

// 走真实运行器（假模型脚本）到达轮数上限：上限为 1 时第一轮的两个工具照常
// 执行（done），第二轮没执行的工具是「跳过」而不是「失败」，最后一步是
// message 类型的「汇报结果」。修复前上限为 1 时第一轮就不执行、这些步骤落成
// 失败、最后一步是 tool 类型（浏览器实测发现）。
func TestRunHeadlessLimitStepsAreSkipped(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	ag.profile.EnabledTools = []string{"get_current_time"}
	svc := newTestService(st, ag, ch, fl, mq, nil)
	model := &fakeModel{usage: llmTypesUsage(1, 1)}
	model.script = [][]llmtypes.StreamEvent{
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-1", Name: "get_current_time", Arguments: `{"timezone":"Asia/Shanghai"}`}),
			llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-2", Name: "get_current_time", Arguments: `{"timezone":"Asia/Shanghai"}`})},
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-3", Name: "get_current_time", Arguments: `{"timezone":"Asia/Shanghai"}`})},
		{llmtypes.ContentDelta("答完"), llmtypes.FinishEvent(llmtypes.FinishStop, nil)},
	}
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	latest := map[int]HeadlessStep{}
	res, err := svc.RunHeadless(context.Background(), testUserID, HeadlessRunInput{
		AgentID:   testAgentID,
		Title:     "子任务 · 上限处的步骤",
		Prompt:    "连查三次时间",
		Headless:  true,
		MaxRounds: 1,
		OnStep:    func(s HeadlessStep) { latest[s.Index] = s },
	})
	if err != nil {
		t.Fatalf("无头运行失败: %v", err)
	}
	if res.Rounds != 1 {
		t.Fatalf("上限为 1 时应恰好记一轮工具，实际 %d", res.Rounds)
	}
	byStatus := map[string]HeadlessStep{}
	var last HeadlessStep
	for _, s := range latest {
		if s.Index > last.Index {
			last = s
		}
		byStatus[s.Title+"/"+s.Status] = s
	}
	skipped, ok := byStatus["get_current_time/skipped"]
	if !ok {
		t.Fatalf("上限处没执行的工具步骤应是 skipped: %+v", latest)
	}
	if skipped.OutputSummary == "" {
		t.Fatalf("跳过的步骤应带说明: %+v", skipped)
	}
	if _, ok := byStatus["get_current_time/done"]; !ok {
		t.Fatalf("第一轮执行过的工具步骤应是 done: %+v", latest)
	}
	if _, ok := byStatus["get_current_time/failed"]; ok {
		t.Fatalf("没有执行的工具不应记成失败: %+v", latest)
	}
	if last.Type != StepTypeMessage || last.Title != stepTitleMessage || last.Status != StepStatusDone || last.OutputSummary != "答完" {
		t.Fatalf("最后一步应是 message 类型的汇报结果: %+v", last)
	}
}
