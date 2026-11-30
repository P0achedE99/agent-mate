// Package llmtypes 是模型网关、智能体运行时与流式传输三方共用的公共类型契约。
// 以 OpenAI 兼容协议为基准建模，字段一旦发布尽量不再变动；扩展只加不改。
package llmtypes

import (
	"encoding/json"
	"fmt"
)

// Role 消息角色。
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// 多模态内容块类型。
const (
	BlockTypeText     = "text"
	BlockTypeImageURL = "image_url"
)

// ImageURL 描述一个图片地址内容块。
type ImageURL struct {
	URL    string `json:"url"`              // http(s) 地址或 data URI
	Detail string `json:"detail,omitempty"` // auto / low / high
}

// ContentBlock 多模态内容块：文本或图片地址。后续类型（音频等）只加不改。
type ContentBlock struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ToolCall 工具调用。Arguments 是 JSON 字符串（流式增量阶段可能是局部 JSON）。
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Message 是网关统一的消息结构。
// Content 为纯文本；多模态时用 Blocks，两者互斥。
// ToolCallID 仅 Role=tool 时有值，对应被回应的工具调用 ID。
// Reasoning 是推理过程文本（ assistant 消息，来自模型的思考字段）。
type Message struct {
	Role       Role           `json:"role"`
	Content    string         `json:"content,omitempty"`
	Blocks     []ContentBlock `json:"blocks,omitempty"`
	ToolCalls  []ToolCall     `json:"tool_calls,omitempty"`   // assistant 发起的调用
	ToolCallID string         `json:"tool_call_id,omitempty"` // tool 结果对应的调用 ID
	Reasoning  string         `json:"reasoning,omitempty"`
}

// TextContent 返回纯文本视图：有 Blocks 时拼接文本块，否则返回 Content。
func (m Message) TextContent() string {
	if len(m.Blocks) == 0 {
		return m.Content
	}
	out := ""
	for _, b := range m.Blocks {
		if b.Type == BlockTypeText {
			if out != "" {
				out += "\n"
			}
			out += b.Text
		}
	}
	return out
}

// ToolDefinition 工具定义，Parameters 是 JSON Schema 对象。
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Usage 令牌用量。Cached 是输入中命中缓存的部分，Reasoning 是输出中推理的部分。
type Usage struct {
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	TotalTokens     int `json:"total_tokens"`
	CachedTokens    int `json:"cached_tokens,omitempty"`
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
}

// ToolChoiceMode 工具选择模式。
type ToolChoiceMode string

const (
	ToolChoiceAuto     ToolChoiceMode = "auto"
	ToolChoiceNone     ToolChoiceMode = "none"
	ToolChoiceRequired ToolChoiceMode = "required"
	ToolChoiceFunction ToolChoiceMode = "function"
)

// ToolChoice 指定工具选择；Mode 为 function 时 FunctionName 必填。
type ToolChoice struct {
	Mode         ToolChoiceMode `json:"mode"`
	FunctionName string         `json:"function_name,omitempty"`
}

// RequestOptions 一次模型调用的选项。
type RequestOptions struct {
	Model           string
	Temperature     *float64
	TopP            *float64
	MaxOutputTokens int
	Stop            []string
	Stream          bool
	Tools           []ToolDefinition
	ToolChoice      *ToolChoice
}

// FinishReason 结束原因。
type FinishReason string

const (
	FinishStop          FinishReason = "stop"
	FinishToolCalls     FinishReason = "tool_calls"
	FinishLength        FinishReason = "length"
	FinishContentFilter FinishReason = "content_filter"
)

// StreamEventType 流式事件类型。
type StreamEventType string

const (
	EventMessageStart     StreamEventType = "message_start"
	EventContentDelta     StreamEventType = "content_delta"
	EventReasoningDelta   StreamEventType = "reasoning_delta"
	EventToolCallDelta    StreamEventType = "tool_call_delta" // Arguments 为局部 JSON
	EventToolCallComplete StreamEventType = "tool_call_complete"
	EventUsage            StreamEventType = "usage"
	EventFinish           StreamEventType = "finish"
	EventError            StreamEventType = "error"
)

// StreamError 流式过程中的错误事件负载。
type StreamError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

// StreamEvent 流式事件。Type 决定哪些字段有值；接收方按 Type 取用。
type StreamEvent struct {
	Type StreamEventType `json:"type"`

	Model string `json:"model,omitempty"` // message_start

	ContentDelta   string `json:"content_delta,omitempty"`
	ReasoningDelta string `json:"reasoning_delta,omitempty"`

	ToolIndex int      `json:"tool_index"`          // 工具调用的序号，工具类事件必有
	ToolCall  ToolCall `json:"tool_call,omitempty"` // tool_call_delta / tool_call_complete

	Usage *Usage `json:"usage,omitempty"` // usage / finish

	FinishReason FinishReason `json:"finish_reason,omitempty"` // finish
	Error        *StreamError `json:"error,omitempty"`         // error
}

// ---- 流式事件构造函数：保证事件字段语义一致 ----

// MessageStart 消息开始事件。
func MessageStart(model string) StreamEvent {
	return StreamEvent{Type: EventMessageStart, Model: model}
}

// ContentDelta 正文增量事件。
func ContentDelta(text string) StreamEvent {
	return StreamEvent{Type: EventContentDelta, ContentDelta: text}
}

// ReasoningDelta 推理增量事件。
func ReasoningDelta(text string) StreamEvent {
	return StreamEvent{Type: EventReasoningDelta, ReasoningDelta: text}
}

// ToolCallDelta 工具调用增量事件，partialArgs 是参数的局部 JSON。
func ToolCallDelta(index int, callID, name, partialArgs string) StreamEvent {
	return StreamEvent{Type: EventToolCallDelta, ToolIndex: index, ToolCall: ToolCall{ID: callID, Name: name, Arguments: partialArgs}}
}

// ToolCallComplete 工具调用完成事件，携带完整的调用。
func ToolCallComplete(index int, call ToolCall) StreamEvent {
	return StreamEvent{Type: EventToolCallComplete, ToolIndex: index, ToolCall: call}
}

// UsageEvent 用量事件。
func UsageEvent(u Usage) StreamEvent {
	return StreamEvent{Type: EventUsage, Usage: &u}
}

// FinishEvent 结束事件，可带最终用量。
func FinishEvent(reason FinishReason, u *Usage) StreamEvent {
	return StreamEvent{Type: EventFinish, FinishReason: reason, Usage: u}
}

// ErrorEvent 错误事件。
func ErrorEvent(code, message string) StreamEvent {
	return StreamEvent{Type: EventError, Error: &StreamError{Code: code, Message: message}}
}

// String 便于日志输出。
func (e StreamEvent) String() string {
	b, _ := json.Marshal(e)
	return fmt.Sprintf("%s", b)
}
