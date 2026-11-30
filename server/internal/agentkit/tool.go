package agentkit

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// Tool 是运行时可以调用的工具。Description 与 Parameters 给模型看，
// 其余给运行时用；实现必须是无副作用的纯逻辑或明确的外部服务封装。
type Tool interface {
	Name() string
	Description() string         // 给模型看的说明，中文，写清楚什么时候该用
	Parameters() json.RawMessage // JSON Schema 对象，type 为 object
	Sensitive() bool             // 敏感工具执行前需要用户确认
	Execute(ctx context.Context, args json.RawMessage) (ToolResult, error)
}

// ToolResult 是工具执行的结果。
type ToolResult struct {
	Content   string     // 回填给模型的文本
	Summary   string     // 给用户看的一句话摘要，显示在过程条里；为空时取 Content 的前 80 个字符
	Citations []Citation // 这条结果带来的引用（比如网页来源），会累计到最终结果里
}

// Citation 与契约的 Citation 对应。
type Citation struct {
	Title      string  `json:"title"`
	URL        *string `json:"url"`
	Snippet    *string `json:"snippet"`
	PageNumber *int    `json:"page_number"`
	DocumentID *string `json:"document_id"`
	ChunkID    *string `json:"chunk_id"`
}

// ToolRecord 与契约的 ToolCallRecord 对应。
type ToolRecord struct {
	CallID        string          `json:"call_id"`
	ToolName      string          `json:"tool_name"`
	Arguments     json.RawMessage `json:"arguments"`
	Success       *bool           `json:"success"`
	ResultSummary string          `json:"result_summary"`
}

// ToolContext 通过 context 传给工具执行函数，工具可以用它做权限与日志归属。
type ToolContext struct {
	UserID         string
	RequestID      string
	ConversationID string
}

type toolContextKey struct{}

// WithToolContext 把工具上下文放进 context。
func WithToolContext(ctx context.Context, tc ToolContext) context.Context {
	return context.WithValue(ctx, toolContextKey{}, tc)
}

// ToolContextFrom 取出 context 里的工具上下文；没有时返回零值。
func ToolContextFrom(ctx context.Context) ToolContext {
	if tc, ok := ctx.Value(toolContextKey{}).(ToolContext); ok {
		return tc
	}
	return ToolContext{}
}

// FuncTool 把一个普通函数适配成 Tool 的通用类型，用 NewFuncTool 构造。
type FuncTool struct {
	name      string
	desc      string
	params    json.RawMessage
	sensitive bool
	fn        func(ctx context.Context, args json.RawMessage) (ToolResult, error)
}

// NewFuncTool 用给定的元信息与执行函数构造一个工具。
func NewFuncTool(name, description string, parameters json.RawMessage, sensitive bool, fn func(ctx context.Context, args json.RawMessage) (ToolResult, error)) *FuncTool {
	return &FuncTool{name: name, desc: description, params: parameters, sensitive: sensitive, fn: fn}
}

func (t *FuncTool) Name() string                { return t.name }
func (t *FuncTool) Description() string         { return t.desc }
func (t *FuncTool) Parameters() json.RawMessage { return t.params }
func (t *FuncTool) Sensitive() bool             { return t.sensitive }
func (t *FuncTool) Execute(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	return t.fn(ctx, args)
}

// ToolDefinitions 把工具列表转成放进模型请求选项的工具定义。
func ToolDefinitions(tools []Tool) []llmtypes.ToolDefinition {
	out := make([]llmtypes.ToolDefinition, 0, len(tools))
	for _, t := range tools {
		if t == nil {
			continue
		}
		out = append(out, llmtypes.ToolDefinition{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters:  t.Parameters(),
		})
	}
	return out
}

// citationKey 生成引用去重键：所有字段拼在一起，同一来源的完全相同引用视为重复。
func citationKey(c Citation) string {
	parts := []string{
		c.Title,
		derefStr(c.URL),
		derefStr(c.Snippet),
		derefInt(c.PageNumber),
		derefStr(c.DocumentID),
		derefStr(c.ChunkID),
	}
	return strings.Join(parts, "\x00")
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefInt(p *int) string {
	if p == nil {
		return ""
	}
	return strconv.Itoa(*p)
}

// truncateRunes 按字符数截断（中文按一个字符算）。
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n])
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// sanitizeJSONArgs 把模型给出的参数整理成可以安全放进 JSON 事件的形式：
// 空参数视为空对象，非法 JSON 换成空对象，避免传输层序列化失败。
func sanitizeJSONArgs(s string) json.RawMessage {
	s = strings.TrimSpace(s)
	if s == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	return json.RawMessage("{}")
}

// normalizeArgs 是传给工具执行的参数：空参数视为空对象，其余原样传递，
// 让工具的参数校验对非法 JSON 给出明确的中文错误。
func normalizeArgs(s string) json.RawMessage {
	if strings.TrimSpace(s) == "" {
		return json.RawMessage("{}")
	}
	return json.RawMessage(s)
}
