// agenttask_input_mapping_test.go 是联调缺陷 2 的适配器用例：RunInput →
// chat.HeadlessRunInput 的字段映射走生产适配的同一个纯函数——MaxRounds
// （剩余轮数上限）漏传会让会话侧退回默认 8 轮，max_rounds 从未生效。
package registry

import (
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/module/agenttask"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
)

func TestRunInputToHeadlessInput(t *testing.T) {
	conv := "01990000-0000-7000-8000-000000000001"
	in := agenttask.RunInput{
		AgentID:              "agent-1",
		Title:                "子任务 · 对比",
		Prompt:               "继续完成任务",
		Headless:             true,
		Confirmable:          true,
		Timeout:              90 * time.Minute,
		MaxRounds:            3, // 剩余轮数上限（联调缺陷 2：修复前漏传）
		ResumeConversationID: conv,
		StepOffset:           4,
		ExecApproved: &agenttask.ExecApprovedCall{
			ToolName: "custom_http",
			ArgsJSON: `{"url":"https://example.com"}`,
			Summary:  "调用工具 custom_http",
		},
	}
	hin := runInputToHeadlessInput(in)
	if hin.AgentID != in.AgentID || hin.Title != in.Title || hin.Prompt != in.Prompt {
		t.Fatalf("基础字段应逐项映射: %+v", hin)
	}
	if !hin.Headless || !hin.Confirmable {
		t.Fatalf("无头与任务模式开关应映射: %+v", hin)
	}
	if hin.Timeout != in.Timeout {
		t.Fatalf("Timeout 应映射: %v", hin.Timeout)
	}
	if hin.MaxRounds != 3 {
		t.Fatalf("MaxRounds 必须映射到运行器（漏传会退回默认 8 轮）: %d", hin.MaxRounds)
	}
	if hin.ResumeConversationID != conv || hin.StepOffset != 4 {
		t.Fatalf("断点续跑字段应映射: %q %d", hin.ResumeConversationID, hin.StepOffset)
	}
	if hin.ExecApproved == nil || hin.ExecApproved.ToolName != "custom_http" ||
		hin.ExecApproved.ArgsJSON != `{"url":"https://example.com"}` {
		t.Fatalf("已批准调用应映射: %+v", hin.ExecApproved)
	}
	_ = chat.ExecApprovedCall{} // 引用保持（映射目标稳定性）
}
