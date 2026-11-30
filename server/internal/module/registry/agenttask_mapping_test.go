// agenttask_mapping_test.go 是第三轮审查 P2-H 的适配器用例：chat 无头运行
// 结果 → agenttask.RunOutput 的字段映射走的是生产适配的同一个纯函数——
// ElapsedMS（runtime_ms 累计的依据）与 ToolRounds（rounds_used 口径，总结
// 轮不计入）在真实适配路径上真的被映射，而不是只在假运行器上填好。
package registry

import (
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/module/agenttask"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
)

func TestHeadlessResultToRunOutput(t *testing.T) {
	res := chat.HeadlessRunResult{
		ConversationID:     "conv-1",
		AssistantMessageID: "msg-1",
		Content:            "结果",
		DurationMS:         12345,
		Status:             "completed",
		FinishReason:       "stop",
		ToolRounds:         2, // 执行过工具的轮数（不含总结轮）
		Usage:              nil,
	}
	out := headlessResultToRunOutput(res)
	if out.ConversationID != "conv-1" || out.Content != "结果" {
		t.Fatalf("基础字段应透传: %+v", out)
	}
	// P2-H：耗时必须映射到 ElapsedMS（runtime_ms 累加的依据；修复前恒 0）
	if out.ElapsedMS != 12345 {
		t.Fatalf("ElapsedMS 应映射自运行耗时: %d", out.ElapsedMS)
	}
	// P3-N：rounds_used 口径不含总结轮
	if out.Rounds != 2 {
		t.Fatalf("Rounds 应取执行过工具的轮数: %d", out.Rounds)
	}

	// 放行凭证要素（暂停收口兜底用）随映射透传
	res.PausedForConfirm = &chat.HeadlessConfirm{
		ConversationID: "conv-1",
		CallID:         "call_1",
		ToolName:       "custom_http",
		Summary:        "调用工具 custom_http",
		ArgsDigest:     "d1",
	}
	out = headlessResultToRunOutput(res)
	if out.PausedForConfirm == nil ||
		out.PausedForConfirm.ToolName != "custom_http" ||
		out.PausedForConfirm.ArgsDigest != "d1" {
		t.Fatalf("待确认要素应透传: %+v", out.PausedForConfirm)
	}
	_ = agenttask.RunOutput{} // 引用保持（映射签名稳定性）
}
