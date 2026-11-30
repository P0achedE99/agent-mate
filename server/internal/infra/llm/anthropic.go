package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// anthropicClient 实现 Anthropic Messages 协议的对话能力（只实现 Adapter，
// 不做向量与重排序）。流式事件按官方 SSE 语义映射到统一内部事件：
// message_start 带模型与输入用量，content_block_delta 按 delta.type 分流
// 文本/思考/工具参数分片，message_delta 给累计输出用量与结束原因。
// 未连真实接口验证，行为以 httptest 契约测试为准。
type anthropicClient struct {
	ep   Endpoint
	obs  Observer
	http *http.Client
}

// anthropicMaxTokensDefault 是 max_tokens 的兜底值：该字段在 Anthropic 协议
// 必填，调用方没给上限时取一个保守值，兼容各代模型的输出上限。
const anthropicMaxTokensDefault = 4096

// anthropicPathMessages 是对话接口路径。base_url 的版本前缀在构造时已按
// 渠道类型规范好（以 /v1 结尾或补上 /v1），这里只拼资源路径，避免出现
// /v1/v1/messages 这类重复段。
const anthropicPathMessages = "/messages"

// anthropicVersionHeader 是协议要求的 API 版本头。
const anthropicVersionHeader = "2023-06-01"

// ---- 请求体的 JSON 形状（Anthropic Messages） ----

type anthropicRequest struct {
	Model         string               `json:"model"`
	MaxTokens     int                  `json:"max_tokens"`
	Messages      []anthropicMsg       `json:"messages"`
	System        string               `json:"system,omitempty"`
	Stream        bool                 `json:"stream,omitempty"`
	Temperature   *float64             `json:"temperature,omitempty"`
	TopP          *float64             `json:"top_p,omitempty"`
	StopSequences []string             `json:"stop_sequences,omitempty"`
	Tools         []anthropicTool      `json:"tools,omitempty"`
	ToolChoice    *anthropicToolChoice `json:"tool_choice,omitempty"`
}

type anthropicMsg struct {
	Role    string `json:"role"` // user / assistant
	Content any    `json:"content"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type anthropicToolChoice struct {
	Type string `json:"type"` // auto / any / none / tool
	Name string `json:"name,omitempty"`
}

// ---- 响应与流式事件的 JSON 形状 ----

type anthropicContentBlock struct {
	Type     string          `json:"type"` // text / tool_use / thinking
	Text     string          `json:"text,omitempty"`
	Thinking string          `json:"thinking,omitempty"`
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name,omitempty"`
	Input    json.RawMessage `json:"input,omitempty"`
}

type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
}

type anthropicMessageHeader struct {
	Model string          `json:"model,omitempty"`
	Usage *anthropicUsage `json:"usage,omitempty"`
}

type anthropicDelta struct {
	Type        string `json:"type,omitempty"` // text_delta / input_json_delta / thinking_delta / signature_delta
	Text        string `json:"text,omitempty"`
	Thinking    string `json:"thinking,omitempty"`
	PartialJSON string `json:"partial_json,omitempty"`
	StopReason  string `json:"stop_reason,omitempty"`
}

type anthropicStreamEvent struct {
	Type         string                  `json:"type"` // message_start / content_block_start / content_block_delta / content_block_stop / message_delta / message_stop / ping / error
	Index        int                     `json:"index"`
	Message      *anthropicMessageHeader `json:"message,omitempty"`
	ContentBlock *anthropicContentBlock  `json:"content_block,omitempty"`
	Delta        *anthropicDelta         `json:"delta,omitempty"`
	Usage        *anthropicUsage         `json:"usage,omitempty"`
	Error        *wireError              `json:"error,omitempty"`
}

type anthropicChatResponse struct {
	Type       string                  `json:"type"`
	Model      string                  `json:"model"`
	Content    []anthropicContentBlock `json:"content"`
	StopReason string                  `json:"stop_reason"`
	Usage      *anthropicUsage         `json:"usage"`
	Error      *wireError              `json:"error,omitempty"`
}

// setHeaders 补 Anthropic 协议头：密钥走 x-api-key，另带固定的 API 版本。
func (c *anthropicClient) setHeaders(r *http.Request) {
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("x-api-key", c.ep.APIKey)
	r.Header.Set("anthropic-version", anthropicVersionHeader)
}

// ---- 对话 ----

// ChatStream 实现 Adapter。发送与重试走共享底座；流开始后任何失败只发
// 错误事件并返回错误，绝不重放已下发的内容。
func (c *anthropicClient) ChatStream(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
	start := time.Now()
	payload, err := json.Marshal(c.buildChatRequest(msgs, opts, true))
	if err != nil {
		err = errs.ErrInternal.WithDetail("对话请求序列化失败: " + err.Error())
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, err
	}
	call, err := postWithRetry(ctx, c.http, c.ep.BaseURL+anthropicPathMessages, payload, c.setHeaders, c.ep.APIKey, false)
	if err != nil {
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, err
	}
	usage, err := c.consumeStream(call, opts, emit)
	observeCall(c.obs, ctx, KindChat, opts.Model, start, usage, err)
	return usage, err
}

// Chat 实现 Adapter 的非流式对话。
func (c *anthropicClient) Chat(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error) {
	start := time.Now()
	payload, err := json.Marshal(c.buildChatRequest(msgs, opts, false))
	if err != nil {
		err = errs.ErrInternal.WithDetail("对话请求序列化失败: " + err.Error())
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, nil, err
	}
	call, err := postWithRetry(ctx, c.http, c.ep.BaseURL+anthropicPathMessages, payload, c.setHeaders, c.ep.APIKey, false)
	if err != nil {
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, nil, err
	}
	defer call.cancel()
	data, err := readAllLimited(newIdleReader(call.resp.Body, idleReadTimeout, call.cancel))
	if err != nil {
		err = mapReadErr(err)
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, nil, err
	}
	var out anthropicChatResponse
	if err := json.Unmarshal(data, &out); err != nil {
		err = errUpstreamBad.WithDetail("响应不是合法 JSON: " + trimDetail(maskSecrets(string(data), c.ep.APIKey)))
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, nil, err
	}
	if out.Error != nil {
		err = upstreamBodyErr(c.ep.APIKey, wireErrText(out.Error))
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, nil, err
	}
	usage := out.Usage.toUsage()
	observeCall(c.obs, ctx, KindChat, opts.Model, start, usage, nil)
	return out.toMessage(), usage, nil
}

// consumeStream 消费 SSE 流：逐事件泵读经共享 pumpSSE，正常结束经
// streamSession.endOfStream 统一发工具完成、用量与 finish 事件。
func (c *anthropicClient) consumeStream(call *httpCall, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
	defer call.cancel()
	body := newIdleReader(call.resp.Body, idleReadTimeout, call.cancel)
	defer body.Close()
	s := &streamSession{opts: opts, emit: emit, tools: map[int]*toolAccum{}, apiKey: c.ep.APIKey}
	if err := pumpSSE(body, emit, func(p []byte) error { return handleAnthropicEvent(s, p) }); err != nil {
		return s.usage, err
	}
	return s.endOfStream()
}

// handleAnthropicEvent 处理一个 SSE 事件（data JSON 自带 type 字段）。
func handleAnthropicEvent(s *streamSession, payload []byte) error {
	var ev anthropicStreamEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return errStreamBroken.WithDetail("流式数据块不是合法 JSON: " + trimDetail(maskSecrets(string(payload), s.apiKey)))
	}
	s.sawChunk = true
	switch ev.Type {
	case "message_start":
		if !s.started {
			s.started = true
			model := s.opts.Model
			if ev.Message != nil && ev.Message.Model != "" {
				model = ev.Message.Model
			}
			s.emit(llmtypes.MessageStart(model))
		}
		if ev.Message != nil {
			applyAnthropicUsage(s, ev.Message.Usage)
		}
	case "content_block_start":
		if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" {
			acc := &toolAccum{seen: true, id: ev.ContentBlock.ID, name: ev.ContentBlock.Name}
			s.tools[ev.Index] = acc
			s.emit(llmtypes.ToolCallDelta(ev.Index, acc.id, acc.name, ""))
		}
	case "content_block_delta":
		if ev.Delta == nil {
			return nil
		}
		switch ev.Delta.Type {
		case "text_delta":
			if ev.Delta.Text != "" {
				s.emit(llmtypes.ContentDelta(ev.Delta.Text))
			}
		case "thinking_delta":
			if ev.Delta.Thinking != "" {
				s.emit(llmtypes.ReasoningDelta(ev.Delta.Thinking))
			}
		case "input_json_delta":
			// 工具参数按分片到达：累积到对应块，分片原样外发
			if ev.Delta.PartialJSON != "" {
				if acc := s.tools[ev.Index]; acc != nil {
					acc.args.WriteString(ev.Delta.PartialJSON)
				}
				s.emit(llmtypes.ToolCallDelta(ev.Index, "", "", ev.Delta.PartialJSON))
			}
		}
	case "content_block_stop":
		// 分片到此收齐，累积状态留待流结束统一发完成事件
	case "message_delta":
		if ev.Delta != nil && ev.Delta.StopReason != "" {
			s.finish = mapAnthropicStopReason(ev.Delta.StopReason)
		}
		// message_delta 的 output_tokens 是累计值，直接覆盖
		applyAnthropicUsage(s, ev.Usage)
	case "message_stop":
		// 流正常收尾的标记，EOF 后统一收尾
	case "ping":
		// 心跳，忽略
	case "error":
		msg := "未知错误"
		if ev.Error != nil && ev.Error.Message != "" {
			msg = ev.Error.Message
		}
		// 上游原文脱敏后透出给用户（余额不足、鉴权失败等要对得上号），
		// 错误细节与用户文案用同一份脱敏结果（日志里不落密钥）
		shown := upstreamErrText(msg, s.apiKey)
		s.emitError(ErrKindUpstream, shown)
		return errUpstreamBad.WithUserMsg(shown).WithDetail("流中收到上游错误: " + shown)
	default:
		// 未知事件类型：容错跳过，不影响已下发的内容
	}
	return nil
}

// applyAnthropicUsage 合并流式用量：message_start 给输入侧与模型名，
// message_delta 的 output_tokens 是累计值直接覆盖，Total 随之重算。
func applyAnthropicUsage(s *streamSession, u *anthropicUsage) {
	if u == nil {
		return
	}
	if s.usage == nil {
		s.usage = &llmtypes.Usage{}
	}
	if u.InputTokens > 0 {
		s.usage.InputTokens = u.InputTokens
	}
	s.usage.OutputTokens = u.OutputTokens
	if u.CacheReadInputTokens > 0 {
		s.usage.CachedTokens = u.CacheReadInputTokens
	}
	s.usage.TotalTokens = s.usage.InputTokens + s.usage.OutputTokens
}

// toUsage 把非流式响应的用量换算成统一结构。
func (u *anthropicUsage) toUsage() *llmtypes.Usage {
	if u == nil {
		return nil
	}
	out := &llmtypes.Usage{
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
		TotalTokens:  u.InputTokens + u.OutputTokens,
	}
	if u.CacheReadInputTokens > 0 {
		out.CachedTokens = u.CacheReadInputTokens
	}
	return out
}

// toMessage 把非流式响应转回统一消息结构：文本块拼正文，thinking 块归
// 推理文本，tool_use 块转工具调用（input 是对象，转回 JSON 字符串）。
func (r *anthropicChatResponse) toMessage() *llmtypes.Message {
	msg := &llmtypes.Message{Role: llmtypes.RoleAssistant}
	var content, reasoning strings.Builder
	for _, b := range r.Content {
		switch b.Type {
		case "text":
			content.WriteString(b.Text)
		case "thinking":
			reasoning.WriteString(b.Thinking)
		case "tool_use":
			args := string(b.Input)
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			msg.ToolCalls = append(msg.ToolCalls, llmtypes.ToolCall{ID: b.ID, Name: b.Name, Arguments: args})
		}
	}
	msg.Content = content.String()
	msg.Reasoning = reasoning.String()
	return msg
}

// mapAnthropicStopReason 把 Anthropic 的 stop_reason 映射成统一结束原因。
func mapAnthropicStopReason(r string) llmtypes.FinishReason {
	switch r {
	case "tool_use":
		return llmtypes.FinishToolCalls
	case "max_tokens":
		return llmtypes.FinishLength
	case "refusal":
		return llmtypes.FinishContentFilter
	default: // end_turn / stop_sequence 等按正常结束处理
		return llmtypes.FinishStop
	}
}

// buildChatRequest 组装 Anthropic 格式请求体。max_tokens 必填，缺省取兜底值。
func (c *anthropicClient) buildChatRequest(msgs []llmtypes.Message, opts llmtypes.RequestOptions, stream bool) anthropicRequest {
	req := anthropicRequest{Model: opts.Model, Stream: stream, MaxTokens: opts.MaxOutputTokens}
	if req.MaxTokens <= 0 {
		req.MaxTokens = anthropicMaxTokensDefault
	}
	req.System, req.Messages = toAnthropicMessages(msgs)
	req.Temperature = opts.Temperature
	req.TopP = opts.TopP
	if len(opts.Stop) > 0 {
		req.StopSequences = opts.Stop
	}
	for _, t := range opts.Tools {
		schema := t.Parameters
		if len(schema) == 0 {
			// input_schema 必填：调用方没给 schema 时给一个空对象骨架
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		req.Tools = append(req.Tools, anthropicTool{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	if opts.ToolChoice != nil {
		switch opts.ToolChoice.Mode {
		case llmtypes.ToolChoiceAuto:
			req.ToolChoice = &anthropicToolChoice{Type: "auto"}
		case llmtypes.ToolChoiceNone:
			req.ToolChoice = &anthropicToolChoice{Type: "none"}
		case llmtypes.ToolChoiceRequired:
			req.ToolChoice = &anthropicToolChoice{Type: "any"}
		case llmtypes.ToolChoiceFunction:
			req.ToolChoice = &anthropicToolChoice{Type: "tool", Name: opts.ToolChoice.FunctionName}
		}
	}
	return req
}

// toAnthropicMessages 把统一消息序列化成 Anthropic 格式：
// system 提到独立的 system 字段；工具结果并入 role=user 消息的 tool_result
// 块（连续多条合并成一条）；连续同角色消息合并，保证 user/assistant 交替
// （Anthropic 校验角色交替）。
func toAnthropicMessages(msgs []llmtypes.Message) (string, []anthropicMsg) {
	var sys strings.Builder
	type acc struct {
		role   string
		blocks []map[string]any
	}
	var out []anthropicMsg
	var cur *acc
	flush := func() {
		if cur == nil {
			return
		}
		out = append(out, anthropicMsg{Role: cur.role, Content: normalizeAnthropicContent(cur.blocks)})
		cur = nil
	}
	appendBlock := func(role string, block map[string]any) {
		if cur == nil || cur.role != role {
			flush()
			cur = &acc{role: role}
		}
		cur.blocks = append(cur.blocks, block)
	}
	for _, m := range msgs {
		switch m.Role {
		case llmtypes.RoleSystem:
			if sys.Len() > 0 {
				sys.WriteString("\n\n")
			}
			sys.WriteString(m.TextContent())
		case llmtypes.RoleAssistant:
			flush()
			var blocks []map[string]any
			if text := m.TextContent(); text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
			for _, tc := range m.ToolCalls {
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": parseToolInputJSON(tc.Arguments),
				})
			}
			if len(blocks) > 0 {
				out = append(out, anthropicMsg{Role: "assistant", Content: normalizeAnthropicContent(blocks)})
			}
		case llmtypes.RoleTool:
			appendBlock("user", map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     m.TextContent(),
			})
		default:
			if len(m.Blocks) > 0 {
				for _, b := range m.Blocks {
					switch b.Type {
					case llmtypes.BlockTypeText:
						appendBlock("user", map[string]any{"type": "text", "text": b.Text})
					case llmtypes.BlockTypeImageURL:
						if img := anthropicImageBlock(b.ImageURL); img != nil {
							appendBlock("user", img)
						}
					}
				}
			} else if m.Content != "" {
				appendBlock("user", map[string]any{"type": "text", "text": m.Content})
			}
		}
	}
	flush()
	// 上游要求 messages[0] 必须是 user：工具循环的历史裁剪保留的是最新的
	// 连续后缀，后缀首条可能是 assistant，这里补一条非空 user 占位兜底
	// （文本内容块要求非空，空串大概率被上游整条拒绝）。
	if len(out) > 0 && out[0].Role == "assistant" {
		out = append([]anthropicMsg{{Role: "user", Content: rolePadText}}, out...)
	}
	return sys.String(), out
}

// normalizeAnthropicContent 只有一个文本块时用字符串形式（与官方示例一致），
// 其余用块数组；空块列表回退为空字符串（空 content 数组会被上游拒绝）。
func normalizeAnthropicContent(blocks []map[string]any) any {
	if len(blocks) == 0 {
		return ""
	}
	if len(blocks) == 1 {
		if t, _ := blocks[0]["type"].(string); t == "text" {
			return blocks[0]["text"]
		}
	}
	return blocks
}

// anthropicImageBlock 把统一图片块转成 Anthropic 的 image 块：
// data URI 拆成 base64 源，http(s) 地址用 url 源；其余形态放弃该块。
func anthropicImageBlock(b *llmtypes.ImageURL) map[string]any {
	if b == nil {
		return nil
	}
	if mime, data, ok := splitDataURI(b.URL); ok {
		return map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": mime,
				"data":       data,
			},
		}
	}
	if strings.HasPrefix(b.URL, "http://") || strings.HasPrefix(b.URL, "https://") {
		return map[string]any{
			"type":   "image",
			"source": map[string]any{"type": "url", "url": b.URL},
		}
	}
	return nil
}
