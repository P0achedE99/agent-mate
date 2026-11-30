package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"github.com/rs/zerolog"
)

// geminiClient 实现 Gemini generateContent 协议的对话能力（只实现 Adapter，
// 不做向量与重排序）。流式走 {base}/v1beta/models/{model}:streamGenerateContent?alt=sse，
// 每个 SSE data 行是一个完整的 GenerateContentResponse；工具调用以完整
// functionCall 部分出现（不分片），映射时仍按内部契约发增量与完成事件。
// 未连真实接口验证，行为以 httptest 契约测试为准。
type geminiClient struct {
	ep   Endpoint
	obs  Observer
	http *http.Client
	// log 是内部提示日志器，经构造注入（默认 Nop 静默丢弃），见 WithLogger。
	log zerolog.Logger
}

// ---- 请求体的 JSON 形状（Gemini generateContent） ----

type geminiRequest struct {
	Contents          []geminiContent   `json:"contents"`
	SystemInstruction *geminiContent    `json:"systemInstruction,omitempty"`
	Tools             []geminiToolSet   `json:"tools,omitempty"`
	GenerationConfig  *geminiGenConfig  `json:"generationConfig,omitempty"`
	ToolConfig        *geminiToolConfig `json:"toolConfig,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"` // user / model
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text             string        `json:"text,omitempty"`
	Thought          bool          `json:"thought,omitempty"` // true 表示这是思考内容
	InlineData       *geminiInline `json:"inlineData,omitempty"`
	FunctionCall     *geminiFnCall `json:"functionCall,omitempty"`
	FunctionResponse *geminiFnResp `json:"functionResponse,omitempty"`
}

type geminiInline struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"` // base64
}

type geminiFnCall struct {
	// 未核实点：Gemini 3 系列可能要求把 functionCall 上的 thoughtSignature
	// 原样带回下一轮，否则上游 400。llmtypes.ToolCall 暂无透传字段，本结构
	// 不记录它；拿到真实密钥后必须连真实上游验证，必要时再补透传字段。
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type geminiFnResp struct {
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type geminiToolSet struct {
	FunctionDeclarations []geminiFnDecl `json:"functionDeclarations"`
}

type geminiFnDecl struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type geminiGenConfig struct {
	Temperature     *float64 `json:"temperature,omitempty"`
	TopP            *float64 `json:"topP,omitempty"`
	MaxOutputTokens int      `json:"maxOutputTokens,omitempty"`
	StopSequences   []string `json:"stopSequences,omitempty"`
}

// geminiToolConfig 对应上游的 toolConfig：模式与允许名单收在
// functionCallingConfig 子对象里（与官方请求结构一致，不能拍平到顶层）。
type geminiToolConfig struct {
	FunctionCallingConfig geminiFnCallingConfig `json:"functionCallingConfig"`
}

type geminiFnCallingConfig struct {
	Mode                 string   `json:"mode"` // AUTO / ANY / NONE
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

// ---- 响应与流式数据块的 JSON 形状 ----

type geminiUsage struct {
	PromptTokenCount     int `json:"promptTokenCount"`
	CandidatesTokenCount int `json:"candidatesTokenCount"`
	TotalTokenCount      int `json:"totalTokenCount"`
	ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
}

type geminiCandidate struct {
	Content *struct {
		Parts []geminiPart `json:"parts"`
	} `json:"content"`
	FinishReason string `json:"finishReason,omitempty"`
}

type geminiResponse struct {
	Candidates     []geminiCandidate `json:"candidates"`
	UsageMetadata  *geminiUsage      `json:"usageMetadata,omitempty"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason,omitempty"`
	} `json:"promptFeedback,omitempty"`
	Error *wireError `json:"error,omitempty"`
}

// setHeaders 补 Gemini 协议头：密钥走 x-goog-api-key。
func (c *geminiClient) setHeaders(r *http.Request) {
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("x-goog-api-key", c.ep.APIKey)
}

// chatURL 拼对话接口地址：动作写在模型名后面的方法后缀里，流式固定
// alt=sse，让上游以 SSE 返回。版本前缀（/v1beta 或 /v1）在构造时已按
// 渠道类型规范进 base_url，这里只拼 models 资源路径。
func (c *geminiClient) chatURL(model string, stream bool) string {
	action := ":generateContent"
	if stream {
		action = ":streamGenerateContent?alt=sse"
	}
	return c.ep.BaseURL + "/models/" + url.PathEscape(model) + action
}

// ---- 对话 ----

// ChatStream 实现 Adapter。发送与重试走共享底座；流开始后任何失败只发
// 错误事件并返回错误，绝不重放已下发的内容。
func (c *geminiClient) ChatStream(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
	start := time.Now()
	payload, err := json.Marshal(c.buildChatRequest(msgs, opts))
	if err != nil {
		err = errs.ErrInternal.WithDetail("对话请求序列化失败: " + err.Error())
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, err
	}
	call, err := postWithRetry(ctx, c.http, c.chatURL(opts.Model, true), payload, c.setHeaders, c.ep.APIKey, false)
	if err != nil {
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, err
	}
	usage, err := c.consumeStream(call, opts, emit)
	observeCall(c.obs, ctx, KindChat, opts.Model, start, usage, err)
	return usage, err
}

// Chat 实现 Adapter 的非流式对话。
func (c *geminiClient) Chat(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error) {
	start := time.Now()
	payload, err := json.Marshal(c.buildChatRequest(msgs, opts))
	if err != nil {
		err = errs.ErrInternal.WithDetail("对话请求序列化失败: " + err.Error())
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, nil, err
	}
	call, err := postWithRetry(ctx, c.http, c.chatURL(opts.Model, false), payload, c.setHeaders, c.ep.APIKey, false)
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
	var out geminiResponse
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
	if len(out.Candidates) == 0 {
		if out.PromptFeedback != nil && out.PromptFeedback.BlockReason != "" {
			err = errUpstreamBad.WithDetail("请求被上游安全策略拦截: " + out.PromptFeedback.BlockReason)
			observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
			return nil, nil, err
		}
		err = errUpstreamBad.WithDetail("上游响应没有 candidates")
		observeCall(c.obs, ctx, KindChat, opts.Model, start, nil, err)
		return nil, nil, err
	}
	// 函数调用畸形等异常收尾与非流式路径同理：不能把残缺的工具调用交给执行器；
	// 已经收到的用量也要记下来，不能因为按错误收尾就丢掉这一轮的消耗
	if fr := out.Candidates[0].FinishReason; geminiAbnormalFinish(fr) {
		err = errUpstreamBad.WithDetail("上游异常收尾（finishReason=" + fr + "）")
		observeCall(c.obs, ctx, KindChat, opts.Model, start, out.UsageMetadata.toUsage(), err)
		return nil, nil, err
	}
	usage := out.UsageMetadata.toUsage()
	observeCall(c.obs, ctx, KindChat, opts.Model, start, usage, nil)
	return geminiCandidateToMessage(out.Candidates[0]), usage, nil
}

// consumeStream 消费 SSE 流：逐数据块泵读经共享 pumpSSE，正常结束经
// streamSession.endOfStream 统一发工具完成、用量与 finish 事件。
func (c *geminiClient) consumeStream(call *httpCall, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
	defer call.cancel()
	body := newIdleReader(call.resp.Body, idleReadTimeout, call.cancel)
	defer body.Close()
	s := &geminiStream{streamSession: &streamSession{opts: opts, emit: emit, tools: map[int]*toolAccum{}, apiKey: c.ep.APIKey}}
	if err := pumpSSE(body, emit, func(p []byte) error { return handleGeminiChunk(s, p) }); err != nil {
		return s.usage, err
	}
	return s.endOfStream()
}

// geminiStream 在共享流会话上追加分片序号：Gemini 不回传工具调用 ID，
// 按 functionCall 部分的出现顺序合成调用序号与占位 ID。
type geminiStream struct {
	*streamSession
	callSeq int
}

// handleGeminiChunk 处理一个流式数据块（一个完整的 GenerateContentResponse）。
func handleGeminiChunk(s *geminiStream, payload []byte) error {
	var ch geminiResponse
	if err := json.Unmarshal(payload, &ch); err != nil {
		return errStreamBroken.WithDetail("流式数据块不是合法 JSON: " + trimDetail(maskSecrets(string(payload), s.apiKey)))
	}
	s.sawChunk = true
	if ch.Error != nil {
		msg := wireErrText(ch.Error)
		// 上游原文脱敏后透出给用户（余额不足、鉴权失败等要对得上号），
		// 错误细节与用户文案用同一份脱敏结果（日志里不落密钥）
		shown := upstreamErrText(msg, s.apiKey)
		s.emitError(ErrKindUpstream, shown)
		return errUpstreamBad.WithUserMsg(shown).WithDetail("流中收到上游错误: " + shown)
	}
	if !s.started {
		s.started = true
		s.emit(llmtypes.MessageStart(s.opts.Model))
	}
	if ch.PromptFeedback != nil && ch.PromptFeedback.BlockReason != "" && s.finish == "" {
		// 请求在提示阶段就被安全策略拦截：按内容过滤收尾，拦截原因不外发
		s.finish = llmtypes.FinishContentFilter
	}
	for _, cand := range ch.Candidates {
		if cand.FinishReason != "" {
			if geminiAbnormalFinish(cand.FinishReason) {
				// 函数调用畸形等异常收尾：当正常结束会把参数不全的工具调用
				// 交给执行器，或没有任何正文地静默收尾。按上游错误处理：
				// 发错误事件、直接报错返回，不再发任何工具调用完成事件。
				// 返回前先把已收到的用量记下来：usageMetadata 是累计值，
				// 本块通常就是最终用量，跳过会让这一轮的消耗不进用量记录。
				if u := ch.UsageMetadata.toUsage(); u != nil {
					s.usage = u
				}
				s.emitError(ErrKindUpstream, "模型服务异常收尾（finishReason="+cand.FinishReason+"），请稍后再试")
				return errUpstreamBad.WithDetail("上游异常收尾（finishReason=" + cand.FinishReason + "）")
			}
			s.finish = mapGeminiFinish(cand.FinishReason)
		}
		if cand.Content == nil {
			continue
		}
		for _, p := range cand.Content.Parts {
			switch {
			case p.FunctionCall != nil:
				idx := s.callSeq
				s.callSeq++
				// 占位 ID 用全局唯一 UUID：Gemini 不回传调用 ID，原来按流内
				// 序号合成会跨轮重名，把工具结果对到错误轮次。ID 只进内部
				// 映射，不进模型的任何字段（functionCall 仍只回传工具名）。
				id := idgen.NewID()
				args := strings.TrimSpace(string(p.FunctionCall.Args))
				if args == "" {
					args = "{}"
				}
				acc := &toolAccum{seen: true, id: id, name: p.FunctionCall.Name}
				acc.args.WriteString(args)
				s.tools[idx] = acc
				s.emit(llmtypes.ToolCallDelta(idx, id, p.FunctionCall.Name, args))
			case p.Thought:
				if p.Text != "" {
					s.emit(llmtypes.ReasoningDelta(p.Text))
				}
			default:
				if p.Text != "" {
					s.emit(llmtypes.ContentDelta(p.Text))
				}
			}
		}
	}
	if u := ch.UsageMetadata.toUsage(); u != nil {
		// usageMetadata 是累计值，最后一个数据块的值即最终用量
		s.usage = u
	}
	return nil
}

// toUsage 把 Gemini 用量换算成统一结构。thoughts 是输出里推理的部分；
// total 上游没给时按输入+输出+推理兜底。
func (u *geminiUsage) toUsage() *llmtypes.Usage {
	if u == nil {
		return nil
	}
	out := &llmtypes.Usage{
		InputTokens:     u.PromptTokenCount,
		OutputTokens:    u.CandidatesTokenCount,
		ReasoningTokens: u.ThoughtsTokenCount,
		TotalTokens:     u.TotalTokenCount,
	}
	if out.TotalTokens <= 0 {
		out.TotalTokens = out.InputTokens + out.OutputTokens + out.ReasoningTokens
	}
	return out
}

// geminiCandidateToMessage 把非流式响应的候选转回统一消息结构。
func geminiCandidateToMessage(cand geminiCandidate) *llmtypes.Message {
	msg := &llmtypes.Message{Role: llmtypes.RoleAssistant}
	var content, reasoning strings.Builder
	if cand.Content != nil {
		for _, p := range cand.Content.Parts {
			switch {
			case p.FunctionCall != nil:
				args := strings.TrimSpace(string(p.FunctionCall.Args))
				if args == "" {
					args = "{}"
				}
				msg.ToolCalls = append(msg.ToolCalls, llmtypes.ToolCall{
					// Gemini 不回传调用 ID，用全局唯一占位 ID 供工具结果对齐
					//（只进内部映射，不进模型可见的任何字段）
					ID:        idgen.NewID(),
					Name:      p.FunctionCall.Name,
					Arguments: args,
				})
			case p.Thought:
				reasoning.WriteString(p.Text)
			default:
				content.WriteString(p.Text)
			}
		}
	}
	msg.Content = content.String()
	msg.Reasoning = reasoning.String()
	return msg
}

// geminiAbnormalFinishes 是按上游错误处理的异常收尾：上游侧的函数调用出了
// 问题（畸形、不该出现、其他未分类故障），当正常结束会把参数不全的工具调用
// 交给执行器，或没有任何正文地静默结束。
var geminiAbnormalFinishes = map[string]bool{
	"MALFORMED_FUNCTION_CALL": true,
	"UNEXPECTED_TOOL_CALL":    true,
	"OTHER":                   true,
}

// geminiAbnormalFinish 判断一个 finishReason 是否为异常收尾。
func geminiAbnormalFinish(reason string) bool { return geminiAbnormalFinishes[reason] }

// mapGeminiFinish 把 Gemini 的 finishReason 映射成统一结束原因。
func mapGeminiFinish(r string) llmtypes.FinishReason {
	switch r {
	case "MAX_TOKENS":
		return llmtypes.FinishLength
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "SEXUALLY_EXPLICIT", "DANGEROUS_CONTENT":
		return llmtypes.FinishContentFilter
	default: // STOP 及其余按正常结束处理
		return llmtypes.FinishStop
	}
}

// buildChatRequest 组装 Gemini 格式请求体。流式差异只在 URL 上，体相同。
func (c *geminiClient) buildChatRequest(msgs []llmtypes.Message, opts llmtypes.RequestOptions) geminiRequest {
	sys, contents := toGeminiContents(msgs, c.log)
	req := geminiRequest{Contents: contents}
	if sys != "" {
		req.SystemInstruction = &geminiContent{Parts: []geminiPart{{Text: sys}}}
	}
	cfg := &geminiGenConfig{}
	if opts.Temperature != nil {
		cfg.Temperature = opts.Temperature
	}
	if opts.TopP != nil {
		cfg.TopP = opts.TopP
	}
	if opts.MaxOutputTokens > 0 {
		cfg.MaxOutputTokens = opts.MaxOutputTokens
	}
	if len(opts.Stop) > 0 {
		cfg.StopSequences = opts.Stop
	}
	req.GenerationConfig = cfg
	if len(opts.Tools) > 0 {
		decls := make([]geminiFnDecl, 0, len(opts.Tools))
		for _, t := range opts.Tools {
			decls = append(decls, geminiFnDecl{Name: t.Name, Description: t.Description, Parameters: t.Parameters})
		}
		req.Tools = []geminiToolSet{{FunctionDeclarations: decls}}
	}
	if opts.ToolChoice != nil {
		var cfg *geminiFnCallingConfig
		switch opts.ToolChoice.Mode {
		case llmtypes.ToolChoiceAuto:
			cfg = &geminiFnCallingConfig{Mode: "AUTO"}
		case llmtypes.ToolChoiceNone:
			// 工具循环轮数用尽后的总结轮走这里：必须发完整的
			// functionCallingConfig 结构，拍平会被上游拒绝
			cfg = &geminiFnCallingConfig{Mode: "NONE"}
		case llmtypes.ToolChoiceRequired:
			cfg = &geminiFnCallingConfig{Mode: "ANY"}
		case llmtypes.ToolChoiceFunction:
			cfg = &geminiFnCallingConfig{Mode: "ANY", AllowedFunctionNames: []string{opts.ToolChoice.FunctionName}}
		}
		// 未知的工具选择模式不下发 toolConfig：与 OpenAI/Anthropic 适配器
		// 对齐，发 {"mode":""} 这样的空值大概率被上游拒绝
		if cfg != nil {
			req.ToolConfig = &geminiToolConfig{FunctionCallingConfig: *cfg}
		}
	}
	return req
}

// toGeminiContents 把统一消息序列化成 Gemini 格式：
// system 提到 systemInstruction；functionResponse 按 name 回传结果（Gemini
// 没有调用 ID），优先按紧邻 assistant 消息里的调用 ID 匹配，缺 ID 时按发起
// 顺序对齐；连续同角色内容合并成一条。log 是丢弃 http 图片时的提示日志器。
func toGeminiContents(msgs []llmtypes.Message, log zerolog.Logger) (string, []geminiContent) {
	var sys []string
	out := make([]geminiContent, 0, len(msgs))
	var pending []string           // 最近一条 model 消息里尚未回应的调用名队列
	var adjacent map[string]string // 紧邻 assistant 消息内的调用 ID → 工具名
	appendPart := func(role string, p geminiPart) {
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Parts = append(out[n-1].Parts, p)
			return
		}
		out = append(out, geminiContent{Role: role, Parts: []geminiPart{p}})
	}
	for _, m := range msgs {
		switch m.Role {
		case llmtypes.RoleSystem:
			sys = append(sys, m.TextContent())
		case llmtypes.RoleAssistant:
			var parts []geminiPart
			if text := m.TextContent(); text != "" {
				parts = append(parts, geminiPart{Text: text})
			}
			names := make([]string, 0, len(m.ToolCalls))
			// ID → 工具名的映射只对紧邻这条 assistant 消息有效：占位 ID 或
			// 上游 ID 可能跨轮重名，全局匹配会把工具结果对到错误轮次。
			// ID 不进 functionCall 部件（模型只认工具名），仅用于此处匹配。
			adjacent = make(map[string]string, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				parts = append(parts, geminiPart{
					FunctionCall: &geminiFnCall{Name: tc.Name, Args: parseToolInputJSON(tc.Arguments)},
				})
				names = append(names, tc.Name)
				if tc.ID != "" {
					adjacent[tc.ID] = tc.Name
				}
			}
			if len(parts) > 0 {
				out = append(out, geminiContent{Role: "model", Parts: parts})
				pending = names
			}
		case llmtypes.RoleTool:
			name := adjacent[m.ToolCallID]
			if name == "" && len(pending) > 0 {
				name, pending = pending[0], pending[1:]
			}
			appendPart("user", geminiPart{FunctionResponse: &geminiFnResp{
				Name:     name,
				Response: geminiResponseObject(m.TextContent()),
			}})
		default:
			if len(m.Blocks) > 0 {
				for _, b := range m.Blocks {
					switch b.Type {
					case llmtypes.BlockTypeText:
						appendPart("user", geminiPart{Text: b.Text})
					case llmtypes.BlockTypeImageURL:
						if b.ImageURL == nil {
							continue
						}
						// 只支持 data URI（转 inlineData）；http 地址需先经
						// Files API 上传，本网关不代传，丢弃该块并经注入的
						// 日志器记一条提示（只记主机，不记带查询串的完整地址）
						if mime, data, ok := splitDataURI(b.ImageURL.URL); ok {
							appendPart("user", geminiPart{InlineData: &geminiInline{MimeType: mime, Data: data}})
						} else if strings.HasPrefix(b.ImageURL.URL, "http://") || strings.HasPrefix(b.ImageURL.URL, "https://") {
							if u, perr := url.Parse(b.ImageURL.URL); perr == nil {
								log.Warn().Str("host", u.Host).Msg("gemini: 忽略 http(s) 图片，需先经 Files API 上传，本次请求不携带该图")
							}
						}
					}
				}
			} else if m.Content != "" {
				appendPart("user", geminiPart{Text: m.Content})
			}
		}
	}
	// 历史裁剪后首条可能是 model（保留的是最新后缀）。Gemini 是否拒绝首条为
	// model 未核实，按 Anthropic 的同款处理做保守兜底：最前面补一条非空
	// user（空部件的合法性同样未核实，非空中性文本最稳妥）。
	if len(out) > 0 && out[0].Role == "model" {
		out = append([]geminiContent{{Role: "user", Parts: []geminiPart{{Text: rolePadText}}}}, out...)
	}
	return strings.Join(sys, "\n\n"), out
}

// geminiResponseObject 把工具结果文本包成 Gemini 要求的对象形态：
// 本身是 JSON 对象就原样用，否则包一层 result 字段。
func geminiResponseObject(content string) map[string]any {
	var v map[string]any
	if json.Unmarshal([]byte(content), &v) == nil && v != nil {
		return v
	}
	return map[string]any{"result": content}
}
