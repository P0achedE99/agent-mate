package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// openaiClient 实现 OpenAI 兼容协议的对话、向量、重排序三种能力。
// 实测行为（智谱 GLM 系列）已覆盖：流式必带 stream_options.include_usage、
// 推理增量走 reasoning_content、工具调用按 index 分片、用量在最后一个数据块。
type openaiClient struct {
	ep   Endpoint
	obs  Observer
	http *http.Client
}

// ---- 请求体与响应体的 JSON 形状（OpenAI 兼容协议） ----

type wireMessage struct {
	Role             string         `json:"role"`
	Content          any            `json:"content,omitempty"` // 字符串或内容块数组
	ToolCalls        []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	ReasoningContent string         `json:"reasoning_content,omitempty"` // 带工具的下一轮要原样带回，部分厂商校验必填
}

type wireToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type wireTool struct {
	Type     string `json:"type"` // 恒为 "function"
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	} `json:"function"`
}

type chatRequest struct {
	Model         string        `json:"model"`
	Messages      []wireMessage `json:"messages"`
	Stream        bool          `json:"stream,omitempty"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options,omitempty"`
	Temperature *float64   `json:"temperature,omitempty"`
	TopP        *float64   `json:"top_p,omitempty"`
	MaxTokens   int        `json:"max_tokens,omitempty"`
	Stop        []string   `json:"stop,omitempty"`
	Tools       []wireTool `json:"tools,omitempty"`
	ToolChoice  any        `json:"tool_choice,omitempty"`
}

type wireDelta struct {
	Role             string `json:"role,omitempty"`
	Content          string `json:"content,omitempty"`
	ReasoningContent string `json:"reasoning_content,omitempty"`
	Reasoning        string `json:"reasoning,omitempty"` // 部分厂商用短字段名下发推理增量
	ToolCalls        []struct {
		Index    int    `json:"index"`
		ID       string `json:"id,omitempty"`
		Type     string `json:"type,omitempty"`
		Function struct {
			Name      string `json:"name,omitempty"`
			Arguments string `json:"arguments,omitempty"`
		} `json:"function"`
	} `json:"tool_calls,omitempty"`
}

type wireChoice struct {
	Index        int        `json:"index"`
	Delta        *wireDelta `json:"delta,omitempty"`
	Message      *wireDelta `json:"message,omitempty"`
	FinishReason string     `json:"finish_reason,omitempty"`
}

type wireUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details,omitempty"`
}

type chatResponse struct {
	Model   string       `json:"model"`
	Choices []wireChoice `json:"choices"`
	Usage   *wireUsage   `json:"usage"`
	Error   *wireError   `json:"error,omitempty"`
}

type wireError struct {
	Message string `json:"message"`
	Code    any    `json:"code"`
}

type embeddingsRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embeddingsResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
	Usage *wireUsage `json:"usage"`
	Error *wireError `json:"error,omitempty"`
}

type rerankRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n,omitempty"`
}

type rerankResponse struct {
	Results []struct {
		Index          int     `json:"index"`
		RelevanceScore float64 `json:"relevance_score"`
	} `json:"results"`
	Usage *wireUsage `json:"usage"`
	Error *wireError `json:"error,omitempty"`
}

// ---- 对话：流式 ----

// ChatStream 实现 Adapter。流开始前可重试（网络错误、429、5xx，至多 2 次）；
// 流开始后任何失败只发错误事件并返回错误，绝不重放已下发的内容。
func (c *openaiClient) ChatStream(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
	start := time.Now()
	body := c.buildChatRequest(msgs, opts, true)
	call, err := c.doWithRetry(ctx, pathChat, body)
	if err != nil {
		c.observe(ctx, KindChat, opts.Model, start, nil, err)
		return nil, err
	}
	// 流式阶段：读空闲超时到点会经 cancel 终止整个请求
	usage, err := c.consumeStream(ctx, call, opts, emit)
	c.observe(ctx, KindChat, opts.Model, start, usage, err)
	return usage, err
}

// Chat 实现 Adapter 的非流式对话。
func (c *openaiClient) Chat(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error) {
	start := time.Now()
	body := c.buildChatRequest(msgs, opts, false)
	usage, msg, err := c.chatOnce(ctx, body, opts.Model)
	c.observe(ctx, KindChat, opts.Model, start, usage, err)
	return msg, usage, err
}

// Embed 实现 Embedder。上游按 data[].index 打乱顺序返回时恢复输入顺序。
func (c *openaiClient) Embed(ctx context.Context, model string, input []string) ([][]float32, *llmtypes.Usage, error) {
	start := time.Now()
	payload, err := json.Marshal(embeddingsRequest{Model: model, Input: input})
	if err != nil {
		return nil, nil, errs.ErrInternal.WithDetail("向量请求序列化失败: " + err.Error())
	}
	call, err := c.doWithRetry(ctx, pathEmbeddings, payload)
	if err != nil {
		c.observe(ctx, KindEmbedding, model, start, nil, err)
		return nil, nil, err
	}
	defer call.cancel()
	data, err := readAllLimited(newIdleReader(call.resp.Body, idleReadTimeout, call.cancel))
	if err != nil {
		err = mapReadErr(err)
		c.observe(ctx, KindEmbedding, model, start, nil, err)
		return nil, nil, err
	}
	var out embeddingsResponse
	if err := json.Unmarshal(data, &out); err != nil {
		err = errUpstreamBad.WithDetail("向量响应不是合法 JSON: " + trimDetail(maskSecrets(string(data), c.ep.APIKey)))
		c.observe(ctx, KindEmbedding, model, start, nil, err)
		return nil, nil, err
	}
	if out.Error != nil {
		err = upstreamBodyErr(c.ep.APIKey, wireErrText(out.Error))
		c.observe(ctx, KindEmbedding, model, start, nil, err)
		return nil, nil, err
	}
	vectors := make([][]float32, len(input))
	for _, item := range out.Data {
		if item.Index < 0 || item.Index >= len(vectors) {
			continue
		}
		vec := make([]float32, len(item.Embedding))
		for i, v := range item.Embedding {
			vec[i] = float32(v)
		}
		vectors[item.Index] = vec
	}
	for i, v := range vectors {
		if v == nil {
			err = errUpstreamBad.WithDetail(fmt.Sprintf("向量响应缺少第 %d 项", i))
			c.observe(ctx, KindEmbedding, model, start, nil, err)
			return nil, nil, err
		}
	}
	usage := out.Usage.toUsage()
	c.observe(ctx, KindEmbedding, model, start, usage, nil)
	return vectors, usage, nil
}

// Rerank 实现 Reranker，调用硅基流动风格的 POST /rerank，按分从高到低排序返回。
func (c *openaiClient) Rerank(ctx context.Context, model, query string, documents []string, topN int) ([]ScoredDoc, error) {
	start := time.Now()
	req := rerankRequest{Model: model, Query: query, Documents: documents}
	if topN > 0 {
		req.TopN = topN
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("重排序请求序列化失败: " + err.Error())
	}
	call, err := c.doWithRetry(ctx, pathRerank, payload)
	if err != nil {
		c.observe(ctx, KindRerank, model, start, nil, err)
		return nil, err
	}
	defer call.cancel()
	data, err := readAllLimited(newIdleReader(call.resp.Body, idleReadTimeout, call.cancel))
	if err != nil {
		err = mapReadErr(err)
		c.observe(ctx, KindRerank, model, start, nil, err)
		return nil, err
	}
	var out rerankResponse
	if err := json.Unmarshal(data, &out); err != nil {
		err = errUpstreamBad.WithDetail("重排序响应不是合法 JSON: " + trimDetail(maskSecrets(string(data), c.ep.APIKey)))
		c.observe(ctx, KindRerank, model, start, nil, err)
		return nil, err
	}
	if out.Error != nil {
		err = upstreamBodyErr(c.ep.APIKey, wireErrText(out.Error))
		c.observe(ctx, KindRerank, model, start, nil, err)
		return nil, err
	}
	docs := make([]ScoredDoc, 0, len(out.Results))
	for _, r := range out.Results {
		doc := ""
		if r.Index >= 0 && r.Index < len(documents) {
			doc = documents[r.Index]
		}
		docs = append(docs, ScoredDoc{Index: r.Index, Score: r.RelevanceScore, Document: doc})
	}
	// 上游一般已按分排序，这里兜底保证契约（相关度从高到低）
	for i := 1; i < len(docs); i++ {
		for j := i; j > 0 && docs[j].Score > docs[j-1].Score; j-- {
			docs[j], docs[j-1] = docs[j-1], docs[j]
		}
	}
	c.observe(ctx, KindRerank, model, start, out.Usage.toUsage(), nil)
	return docs, nil
}

// chatOnce 是非流式对话的公共路径（连通性测试也复用）。
func (c *openaiClient) chatOnce(ctx context.Context, body []byte, model string) (*llmtypes.Usage, *llmtypes.Message, error) {
	call, err := c.doWithRetry(ctx, pathChat, body)
	if err != nil {
		return nil, nil, err
	}
	defer call.cancel()
	data, err := readAllLimited(newIdleReader(call.resp.Body, idleReadTimeout, call.cancel))
	if err != nil {
		return nil, nil, mapReadErr(err)
	}
	var out chatResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, nil, errUpstreamBad.WithDetail("响应不是合法 JSON: " + trimDetail(maskSecrets(string(data), c.ep.APIKey)))
	}
	if out.Error != nil {
		return nil, nil, upstreamBodyErr(c.ep.APIKey, wireErrText(out.Error))
	}
	if len(out.Choices) == 0 {
		return out.Usage.toUsage(), nil, errUpstreamBad.WithDetail("上游响应没有 choices")
	}
	return out.Usage.toUsage(), choiceToMessage(out.Choices[0]), nil
}

// ---- 请求构造 ----

// buildChatRequest 组装 OpenAI 格式请求体。流式必带 stream_options.include_usage，
// 让厂商在最后一个数据块回传用量；includeStream 为 false 时不带任何流字段。
func (c *openaiClient) buildChatRequest(msgs []llmtypes.Message, opts llmtypes.RequestOptions, includeStream bool) []byte {
	req := chatRequest{
		Model:    opts.Model,
		Messages: toWireMessages(msgs),
	}
	if opts.Temperature != nil {
		req.Temperature = opts.Temperature
	}
	if opts.TopP != nil {
		req.TopP = opts.TopP
	}
	if opts.MaxOutputTokens > 0 {
		req.MaxTokens = opts.MaxOutputTokens
	}
	if len(opts.Stop) > 0 {
		req.Stop = opts.Stop
	}
	for _, t := range opts.Tools {
		wt := wireTool{Type: "function"}
		wt.Function.Name = t.Name
		wt.Function.Description = t.Description
		wt.Function.Parameters = t.Parameters
		req.Tools = append(req.Tools, wt)
	}
	if opts.ToolChoice != nil {
		switch opts.ToolChoice.Mode {
		case llmtypes.ToolChoiceAuto, llmtypes.ToolChoiceNone, llmtypes.ToolChoiceRequired:
			req.ToolChoice = string(opts.ToolChoice.Mode)
		case llmtypes.ToolChoiceFunction:
			tc := struct {
				Type     string `json:"type"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			}{Type: "function"}
			tc.Function.Name = opts.ToolChoice.FunctionName
			req.ToolChoice = tc
		}
	}
	if includeStream {
		req.Stream = true
		req.StreamOptions = &struct {
			IncludeUsage bool `json:"include_usage"`
		}{IncludeUsage: true}
	}
	payload, _ := json.Marshal(req)
	return payload
}

// toWireMessages 把统一消息结构序列化成 OpenAI 格式：
// 纯文本用 content 字符串，多模态用内容块数组，assistant 原样带回推理文本。
func toWireMessages(msgs []llmtypes.Message) []wireMessage {
	out := make([]wireMessage, 0, len(msgs))
	for _, m := range msgs {
		wm := wireMessage{Role: string(m.Role)}
		switch m.Role {
		case llmtypes.RoleAssistant:
			wm.Content = m.TextContent()
			for _, tc := range m.ToolCalls {
				wtc := wireToolCall{ID: tc.ID, Type: "function"}
				wtc.Function.Name = tc.Name
				wtc.Function.Arguments = tc.Arguments
				wm.ToolCalls = append(wm.ToolCalls, wtc)
			}
			if m.Reasoning != "" {
				wm.ReasoningContent = m.Reasoning
			}
		case llmtypes.RoleTool:
			wm.Content = m.TextContent()
			wm.ToolCallID = m.ToolCallID
		default:
			if len(m.Blocks) > 0 {
				blocks := make([]map[string]any, 0, len(m.Blocks))
				for _, b := range m.Blocks {
					switch b.Type {
					case llmtypes.BlockTypeText:
						blocks = append(blocks, map[string]any{"type": "text", "text": b.Text})
					case llmtypes.BlockTypeImageURL:
						if b.ImageURL != nil {
							img := map[string]any{"url": b.ImageURL.URL}
							if b.ImageURL.Detail != "" {
								img["detail"] = b.ImageURL.Detail
							}
							blocks = append(blocks, map[string]any{"type": "image_url", "image_url": img})
						}
					}
				}
				wm.Content = blocks
			} else {
				wm.Content = m.Content
			}
		}
		out = append(out, wm)
	}
	return out
}

// choiceToMessage 把非流式响应里的 choice 转回统一消息结构。
func choiceToMessage(ch wireChoice) *llmtypes.Message {
	d := ch.Message
	if d == nil {
		d = &wireDelta{}
	}
	msg := &llmtypes.Message{Role: llmtypes.RoleAssistant, Content: d.Content}
	msg.Reasoning = d.ReasoningContent
	if msg.Reasoning == "" {
		msg.Reasoning = d.Reasoning
	}
	for _, tc := range d.ToolCalls {
		msg.ToolCalls = append(msg.ToolCalls, llmtypes.ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
	}
	return msg
}

// toUsage 把上游用量换算成统一结构，含缓存命中与推理 token 明细。
func (u *wireUsage) toUsage() *llmtypes.Usage {
	if u == nil {
		return nil
	}
	out := &llmtypes.Usage{
		InputTokens:  u.PromptTokens,
		OutputTokens: u.CompletionTokens,
		TotalTokens:  u.TotalTokens,
	}
	if u.PromptTokensDetails != nil {
		out.CachedTokens = u.PromptTokensDetails.CachedTokens
	}
	if u.CompletionTokensDetails != nil {
		out.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
	return out
}

// ---- HTTP 执行与重试 ----

// 三类接口共用同一套发送与重试逻辑，只有路径不同。
const (
	pathChat       = "/chat/completions"
	pathEmbeddings = "/embeddings"
	pathRerank     = "/rerank"
)

// doWithRetry 向指定路径发送 POST 并处理重试（网络错误/429/5xx 指数退避，
// stream_options 400 降级），通用机制在 upstream.go，这里只补 OpenAI 协议头。
func (c *openaiClient) doWithRetry(ctx context.Context, path string, payload []byte) (*httpCall, error) {
	return postWithRetry(ctx, c.http, c.ep.BaseURL+path, payload, c.setHeaders, c.ep.APIKey, true)
}

// setHeaders 补 OpenAI 兼容协议的请求头。
func (c *openaiClient) setHeaders(r *http.Request) {
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+c.ep.APIKey)
	r.Header.Set("Accept", "application/json")
}

// removeStreamOptions 从请求体 JSON 里摘除 stream_options 字段（降级重试用）。
// 粗粒度文本手术即可：请求体由本包组装，字段名只出现一次。
func removeStreamOptions(payload []byte) []byte {
	s := string(payload)
	start := strings.Index(s, `"stream_options"`)
	if start < 0 {
		return payload
	}
	// 找到字段值对象的边界
	depth := 0
	end := -1
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		ch := s[i]
		if inStr {
			if esc {
				esc = false
			} else if ch == '\\' {
				esc = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		switch ch {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i + 1
			}
		}
		if end > 0 {
			break
		}
	}
	if end < 0 {
		return payload
	}
	out := s[:start] + s[end:]
	out = strings.Replace(out, ",}", "}", 1)
	out = strings.Replace(out, "{,", "{", 1)
	return []byte(out)
}

// wireErrText 拼出错误体文本。
func wireErrText(e *wireError) string {
	if e == nil || e.Message == "" {
		return "未知错误"
	}
	return e.Message
}

// mentionsStreamOptions 判断上游错误是否明确指向 stream_options 字段。
func mentionsStreamOptions(msg string) bool {
	return strings.Contains(msg, "stream_options") || strings.Contains(msg, "streamOptions")
}

// trimDetail 截断内部细节，避免异常上游的超长报文进日志。按字符截断：
// 字节截断会把多字节字符劈成非法 UTF-8 片段。
func trimDetail(s string) string {
	s = strings.TrimSpace(s)
	const max = 512
	if runes := []rune(s); len(runes) > max {
		return string(runes[:max]) + "…（截断）"
	}
	return s
}

// observe 上报一次调用记录，实现在 upstream.go 的共享底座里。
func (c *openaiClient) observe(ctx context.Context, kind CallKind, model string, start time.Time, usage *llmtypes.Usage, err error) {
	observeCall(c.obs, ctx, kind, model, start, usage, err)
}
