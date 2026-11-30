package agentkit

import (
	"context"
	"encoding/json"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 流式事件名，与会话模块的流式契约保持一致。
const (
	EventMessageStart    = "message_start"
	EventThinkingDelta   = "thinking_delta"
	EventMessageDelta    = "message_delta"
	EventToolCall        = "tool_call"
	EventConfirmRequired = "confirm_required"
	EventToolResult      = "tool_result"
	EventUsage           = "usage"
	EventMessageDone     = "message_done"
	EventError           = "error"
)

// 结束原因取值。
const (
	ReasonStop    = "stop"    // 模型正常给出最终回答
	ReasonLength  = "length"  // 达到输出长度上限或工具调用轮数上限
	ReasonStopped = "stopped" // 用户停止或上下文取消
)

// Event 是运行时对外发出的事件，传输层把它写成流式响应。
// JSON 字段名与流式契约里对应事件的 data 一致；字段按 Type 取用，注释标明了归属。
type Event struct {
	Type          string          `json:"type"`
	Model         string          `json:"model,omitempty"`          // message_start
	Text          string          `json:"text,omitempty"`           // thinking_delta / message_delta
	CallID        string          `json:"call_id,omitempty"`        // tool_call / confirm_required / tool_result
	ToolName      string          `json:"tool_name,omitempty"`      // tool_call / confirm_required / tool_result
	Arguments     json.RawMessage `json:"arguments,omitempty"`      // tool_call / confirm_required，JSON 对象
	Success       *bool           `json:"success,omitempty"`        // tool_result
	Skipped       bool            `json:"skipped,omitempty"`        // tool_result：没有执行（轮数上限 / 运行被停止），不是执行失败
	ResultSummary string          `json:"result_summary,omitempty"` // tool_result，给用户看的一句话
	Usage         *Usage          `json:"usage,omitempty"`          // usage
	FinishReason  string          `json:"finish_reason,omitempty"`  // message_done：stop / length / stopped
	Code          string          `json:"code,omitempty"`           // error
	Message       string          `json:"message,omitempty"`        // error，可以直接给用户看的中文
}

// Usage 与契约的 MessageUsage 对应，Cost 无法计算时为 null。
type Usage struct {
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	Cost         *string `json:"cost"`
}

// ChatModel 是运行时对模型网关的全部依赖；infra/llm 的 Adapter 满足它。
// 运行时只依赖这个窄接口，以便用脚本化的假模型做单元测试。
type ChatModel interface {
	ChatStream(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error)
}

// safeEmit 调用事件回调并兜住 panic：Emit 是外部传入的回调，
// 它里面的异常不能拖垮运行时所在的进程。
func safeEmit(emit func(Event), ev Event) {
	if emit == nil {
		return
	}
	defer func() { _ = recover() }()
	emit(ev)
}
