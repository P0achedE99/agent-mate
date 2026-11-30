package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// reqCapture 记录请求路径、请求体与协议头，按预设回 200+SSE 输出。
// 与 openai_test 的 captureRequest 分开：这里还要断言 x-api-key 与路径。
type reqCapture struct {
	body    strings.Builder
	headers http.Header
	uri     string
	output  string
	hits    int
}

func (c *reqCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.hits++
	buf, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	c.body.Write(buf)
	c.headers = r.Header.Clone()
	c.uri = r.URL.RequestURI()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(c.output))
}

func (c *reqCapture) bodyStr() string { return c.body.String() }

// newAnthropicUpstream 起一个假 anthropic 上游，返回端点与请求记录。
func newAnthropicUpstream(t *testing.T, output string) (Endpoint, *reqCapture) {
	t.Helper()
	cap := &reqCapture{output: output}
	ts := httptest.NewServer(cap)
	t.Cleanup(ts.Close)
	return Endpoint{Type: TypeAnthropic, BaseURL: ts.URL, APIKey: testAPIKey}, cap
}

// anthropicSSE 把若干（事件名，data JSON）拼成 SSE 响应体。
func anthropicSSE(pairs ...[2]string) string {
	var b strings.Builder
	for _, p := range pairs {
		b.WriteString("event: " + p[0] + "\ndata: " + p[1] + "\n\n")
	}
	return b.String()
}

// ---- 1. 分发：anthropic 类型进入自家适配器，且不实现向量/重排序 ----

func TestNewDispatchesAnthropic(t *testing.T) {
	ad, err := New(Endpoint{Type: TypeAnthropic, BaseURL: "https://example.com", APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("anthropic 渠道应可构造: %v", err)
	}
	if _, ok := ad.(*anthropicClient); !ok {
		t.Fatalf("应返回 anthropic 适配器，得到 %T", ad)
	}
	if _, ok := ad.(Embedder); ok {
		t.Fatal("anthropic 适配器不应实现 Embedder")
	}
	if _, ok := ad.(Reranker); ok {
		t.Fatal("anthropic 适配器不应实现 Reranker")
	}
}

// ---- 2. 纯文本流：事件序列、用量、路径与协议头 ----

func TestAnthropicChatStreamText(t *testing.T) {
	shortenDelays(t)
	out := anthropicSSE(
		[2]string{"message_start", `{"type":"message_start","message":{"id":"msg_1","model":"claude-sonnet-x","usage":{"input_tokens":10,"output_tokens":1}}}`},
		[2]string{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你"}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"好"}}`},
		[2]string{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		[2]string{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`},
		[2]string{"message_stop", `{"type":"message_stop"}`},
	)
	ep, cap := newAnthropicUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	usage, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleSystem, Content: "你是助手"}, {Role: llmtypes.RoleUser, Content: "你好"}},
		llmtypes.RequestOptions{Model: "claude-sonnet-x"}, rec.emit)
	if err != nil {
		t.Fatalf("纯文本流应成功: %v", err)
	}
	if usage == nil || usage.InputTokens != 10 || usage.OutputTokens != 5 || usage.TotalTokens != 15 {
		t.Fatalf("用量映射不对: %+v", usage)
	}
	got := rec.types()
	want := []llmtypes.StreamEventType{
		llmtypes.EventMessageStart, llmtypes.EventContentDelta, llmtypes.EventContentDelta,
		llmtypes.EventUsage, llmtypes.EventFinish,
	}
	if len(got) != len(want) {
		t.Fatalf("事件数不对: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 个事件应为 %s，得到 %s", i, want[i], got[i])
		}
	}
	if rec.events[0].Model != "claude-sonnet-x" {
		t.Fatalf("message_start 应带模型名，得到 %q", rec.events[0].Model)
	}
	if rec.events[1].ContentDelta != "你" || rec.events[2].ContentDelta != "好" {
		t.Fatalf("正文增量不对: %+v", rec.events[1:3])
	}
	if fin := rec.last(); fin.FinishReason != llmtypes.FinishStop || fin.Usage == nil || fin.Usage.TotalTokens != 15 {
		t.Fatalf("finish 事件不对: %+v", fin)
	}
	// 路径与协议头：POST {base}/v1/messages，x-api-key 携带密钥、无 Bearer 头
	if cap.uri != "/v1/messages" {
		t.Fatalf("对话应打到 /v1/messages，得到 %s", cap.uri)
	}
	if got := cap.headers.Get("x-api-key"); got != testAPIKey {
		t.Fatalf("x-api-key 头不对: %q", got)
	}
	if got := cap.headers.Get("anthropic-version"); got != "2023-06-01" {
		t.Fatalf("anthropic-version 头不对: %q", got)
	}
	if cap.headers.Get("Authorization") != "" {
		t.Fatal("anthropic 协议不应带 Authorization 头")
	}
	// 请求体：system 提到独立字段，max_tokens 必填，流式标记
	body := cap.bodyStr()
	if !strings.Contains(body, `"stream":true`) {
		t.Fatalf("请求体应带 stream:true: %s", body)
	}
	if !strings.Contains(body, `"max_tokens":4096`) {
		t.Fatalf("请求体应带兜底 max_tokens: %s", body)
	}
	if !strings.Contains(body, `"system":"你是助手"`) {
		t.Fatalf("system 提示应提为独立字段: %s", body)
	}
	if !strings.Contains(body, `"messages":[{"role":"user","content":"你好"}]`) {
		t.Fatalf("消息序列化不对: %s", body)
	}
}

// ---- 3. 思考增量：thinking_delta → reasoning_delta ----

func TestAnthropicChatStreamThinking(t *testing.T) {
	shortenDelays(t)
	out := anthropicSSE(
		[2]string{"message_start", `{"type":"message_start","message":{"model":"claude-x","usage":{"input_tokens":5}}}`},
		[2]string{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"先想"}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"一步"}}`},
		[2]string{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		[2]string{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"答案"}}`},
		[2]string{"content_block_stop", `{"type":"content_block_stop","index":1}`},
		[2]string{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":6}}`},
		[2]string{"message_stop", `{"type":"message_stop"}`},
	)
	ep, _ := newAnthropicUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "想一下"}},
		llmtypes.RequestOptions{Model: "claude-x"}, rec.emit); err != nil {
		t.Fatal(err)
	}
	var reasoning, content strings.Builder
	for _, e := range rec.events {
		switch e.Type {
		case llmtypes.EventReasoningDelta:
			reasoning.WriteString(e.ReasoningDelta)
		case llmtypes.EventContentDelta:
			content.WriteString(e.ContentDelta)
		}
	}
	if reasoning.String() != "先想一步" {
		t.Fatalf("思考增量不对: %q", reasoning.String())
	}
	if content.String() != "答案" {
		t.Fatalf("正文增量不对: %q", content.String())
	}
}

// ---- 4. 工具调用：两个调用、参数分片、stop_reason=tool_use ----

func TestAnthropicChatStreamToolCalls(t *testing.T) {
	shortenDelays(t)
	out := anthropicSSE(
		[2]string{"message_start", `{"type":"message_start","message":{"model":"claude-x","usage":{"input_tokens":20}}}`},
		[2]string{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather"}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"北京\"}"}}`},
		[2]string{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		[2]string{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_2","name":"get_time"}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{}"}}`},
		[2]string{"content_block_stop", `{"type":"content_block_stop","index":1}`},
		[2]string{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`},
		[2]string{"message_stop", `{"type":"message_stop"}`},
	)
	ep, cap := newAnthropicUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	opts := llmtypes.RequestOptions{Model: "claude-x", Tools: []llmtypes.ToolDefinition{
		{Name: "get_weather", Description: "查天气", Parameters: json.RawMessage(`{"type":"object"}`)},
	}}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "天气"}},
		opts, rec.emit); err != nil {
		t.Fatal(err)
	}
	var completes []llmtypes.StreamEvent
	var partials int
	for _, e := range rec.events {
		switch e.Type {
		case llmtypes.EventToolCallComplete:
			completes = append(completes, e)
		case llmtypes.EventToolCallDelta:
			if e.ToolCall.Arguments != "" {
				partials++
			}
		}
	}
	if len(completes) != 2 {
		t.Fatalf("应有 2 个 tool_call_complete，得到 %d", len(completes))
	}
	if completes[0].ToolIndex != 0 || completes[0].ToolCall.ID != "toolu_1" ||
		completes[0].ToolCall.Name != "get_weather" || completes[0].ToolCall.Arguments != `{"city":"北京"}` {
		t.Fatalf("第一个工具调用拼接不对: %+v", completes[0])
	}
	if completes[1].ToolIndex != 1 || completes[1].ToolCall.ID != "toolu_2" ||
		completes[1].ToolCall.Name != "get_time" || completes[1].ToolCall.Arguments != "{}" {
		t.Fatalf("第二个工具调用拼接不对: %+v", completes[1])
	}
	if partials != 3 {
		t.Fatalf("参数分片增量应有 3 个，得到 %d", partials)
	}
	if rec.last().FinishReason != llmtypes.FinishToolCalls {
		t.Fatalf("结束原因应为 tool_calls，得到 %s", rec.last().FinishReason)
	}
	body := cap.bodyStr()
	if !strings.Contains(body, `"tools":[{"name":"get_weather","description":"查天气","input_schema":{"type":"object"}}]`) {
		t.Fatalf("工具定义应转成 input_schema: %s", body)
	}
}

// ---- 5. 流中途出错：不重试，错误事件为固定中文说明 ----

func TestAnthropicChatStreamMidStreamError(t *testing.T) {
	shortenDelays(t)
	out := anthropicSSE(
		[2]string{"message_start", `{"type":"message_start","message":{"model":"m","usage":{"input_tokens":1}}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"前半"}}`},
		[2]string{"error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`},
	)
	ep, cap := newAnthropicUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	usage, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err == nil {
		t.Fatal("流中途出错应返回错误")
	}
	// message_start 已带输入用量（token 已实际消耗），与 openai 路径一样
	// 允许把错误前收到的部分用量随错误返回
	if usage == nil || usage.InputTokens != 1 {
		t.Fatalf("错误前收到的输入用量应保留: %+v", usage)
	}
	if cap.hits != 1 {
		t.Fatalf("流开始后不应重试，实际请求 %d 次", cap.hits)
	}
	var errEvents []llmtypes.StreamEvent
	for _, e := range rec.events {
		if e.Type == llmtypes.EventError {
			errEvents = append(errEvents, e)
		}
	}
	if len(errEvents) != 1 || errEvents[0].Error == nil ||
		!strings.HasPrefix(errEvents[0].Error.Message, "模型服务返回错误：") {
		t.Fatalf("应有一个错误事件且带「模型服务返回错误：」前缀: %+v", errEvents)
	}
	// 上游原文（脱敏后）现在透出给用户
	if !strings.Contains(errEvents[0].Error.Message, "Overloaded") {
		t.Fatal("脱敏后的上游原文应出现在错误事件里")
	}
	if strings.Contains(func() string {
		b, _ := json.Marshal(rec.events)
		return string(b)
	}(), testAPIKey) {
		t.Fatal("外发事件里不得出现密钥")
	}
	be := errs.From(err)
	if be.HTTP != http.StatusBadGateway || !strings.Contains(be.Detail(), "Overloaded") {
		t.Fatalf("上游错误应映射为 502 且原文只进错误细节: %v", err)
	}
}

// ---- 6. 非流式对话 ----

func TestAnthropicChatNonStream(t *testing.T) {
	shortenDelays(t)
	out := `{"type":"message","id":"msg_9","model":"claude-x","role":"assistant",` +
		`"content":[{"type":"text","text":"答案"},{"type":"tool_use","id":"toolu_9","name":"get_weather","input":{"city":"北京"}}],` +
		`"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":4}}`
	ep, cap := newAnthropicUpstream(t, out)
	ad, _ := New(ep)
	msg, usage, err := ad.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "问"}},
		llmtypes.RequestOptions{Model: "claude-x", MaxOutputTokens: 1})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "答案" {
		t.Fatalf("正文映射不对: %+v", msg)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "toolu_9" || msg.ToolCalls[0].Name != "get_weather" ||
		msg.ToolCalls[0].Arguments != `{"city":"北京"}` {
		t.Fatalf("工具调用映射不对: %+v", msg.ToolCalls)
	}
	if usage == nil || usage.InputTokens != 3 || usage.OutputTokens != 4 || usage.TotalTokens != 7 {
		t.Fatalf("用量映射不对: %+v", usage)
	}
	if cap.uri != "/v1/messages" {
		t.Fatalf("路径不对: %s", cap.uri)
	}
	body := cap.bodyStr()
	if strings.Contains(body, `"stream"`) {
		t.Fatalf("非流式请求不应带 stream 字段: %s", body)
	}
	if !strings.Contains(body, `"max_tokens":1`) {
		t.Fatalf("调用方给的上限应透传: %s", body)
	}
}

// ---- 7. 401：不重试，提示密钥问题且不泄密钥 ----

func TestAnthropicAuthErrorNoRetry(t *testing.T) {
	shortenDelays(t)
	ep, st := newStatusServer(t, http.StatusUnauthorized, http.StatusUnauthorized)
	ep.Type = TypeAnthropic
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err == nil {
		t.Fatal("401 应返回错误")
	}
	if st.hits != 1 {
		t.Fatalf("401 不应重试，实际请求 %d 次", st.hits)
	}
	be := errs.From(err)
	if be.UserMsg == "" || !strings.Contains(be.UserMsg, "模型服务返回 401") {
		t.Fatalf("用户提示应说明密钥无效: %q", be.UserMsg)
	}
	// 错误链文本只含业务码与对外说明；真正会携带上游原文的是 Detail()，
	// 密钥纪律要对着它断言才有意义
	if strings.Contains(be.UserMsg, testAPIKey) || strings.Contains(be.Detail(), testAPIKey) {
		t.Fatal("错误信息与内部细节里不得出现密钥")
	}
}

// ---- 8. 503 重试：流开始前可重试并成功 ----

func TestAnthropicRetryOn503(t *testing.T) {
	shortenDelays(t)
	cap := &reqCapture{output: anthropicSSE(
		[2]string{"message_start", `{"type":"message_start","message":{"model":"m","usage":{"input_tokens":1}}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"恢复了"}}`},
		[2]string{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`},
		[2]string{"message_stop", `{"type":"message_stop"}`},
	)}
	st := &statusServer{statuses: []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if st.hits < 2 {
			st.ServeHTTP(w, r)
			return
		}
		cap.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	ad, _ := New(Endpoint{Type: TypeAnthropic, BaseURL: ts.URL, APIKey: testAPIKey})
	rec := &recorder{}
	usage, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err != nil {
		t.Fatalf("两次 503 后第三次应成功: %v", err)
	}
	if st.hits != 2 || cap.hits != 1 {
		t.Fatalf("应请求 3 次（两次 503 + 一次成功），实际 %d+%d", st.hits, cap.hits)
	}
	if usage == nil || usage.TotalTokens != 2 {
		t.Fatalf("重试成功后用量不对: %+v", usage)
	}
}

// ---- 9. 消息序列化：system 提取、工具历史、同角色合并、图片块 ----

func TestAnthropicMessageSerialization(t *testing.T) {
	msgs := []llmtypes.Message{
		{Role: llmtypes.RoleSystem, Content: "你是助手"},
		{Role: llmtypes.RoleUser, Blocks: []llmtypes.ContentBlock{
			{Type: llmtypes.BlockTypeText, Text: "看图"},
			{Type: llmtypes.BlockTypeImageURL, ImageURL: &llmtypes.ImageURL{URL: "data:image/png;base64,aGVsbG8="}},
		}},
		{Role: llmtypes.RoleUser, Content: "天气如何"},
		{Role: llmtypes.RoleAssistant, ToolCalls: []llmtypes.ToolCall{
			{ID: "call_1", Name: "get_weather", Arguments: `{"city":"北京"}`},
			{ID: "call_2", Name: "get_time", Arguments: ""},
		}},
		{Role: llmtypes.RoleTool, ToolCallID: "call_1", Content: "晴"},
		{Role: llmtypes.RoleTool, ToolCallID: "call_2", Content: "12点"},
	}
	sys, wire := toAnthropicMessages(msgs)
	if sys != "你是助手" {
		t.Fatalf("system 应提到独立字段: %q", sys)
	}
	// user（图片轮）→ assistant（工具调用）→ user（两个工具结果合并）
	if len(wire) != 3 {
		t.Fatalf("应合并为 3 条消息，得到 %d: %+v", len(wire), wire)
	}
	if wire[0].Role != "user" {
		t.Fatalf("第一条应为 user: %+v", wire[0])
	}
	blocks, ok := wire[0].Content.([]map[string]any)
	if !ok || len(blocks) != 3 {
		t.Fatalf("多模态与连续 user 应合并成块数组: %+v", wire[0].Content)
	}
	img, ok := blocks[1]["source"].(map[string]any)
	if !ok || blocks[1]["type"] != "image" || img["type"] != "base64" ||
		img["media_type"] != "image/png" || img["data"] != "aGVsbG8=" {
		t.Fatalf("data URI 图片应转 base64 源: %v", blocks[1])
	}
	if wire[1].Role != "assistant" {
		t.Fatalf("第二条应为 assistant: %+v", wire[1])
	}
	ab, err := json.Marshal(wire[1].Content)
	if err != nil {
		t.Fatal(err)
	}
	var acalls []map[string]any
	if json.Unmarshal(ab, &acalls) != nil || len(acalls) != 2 {
		t.Fatalf("assistant 应带 2 个 tool_use 块: %s", ab)
	}
	if acalls[0]["id"] != "call_1" || acalls[0]["name"] != "get_weather" {
		t.Fatalf("tool_use 块不对: %v", acalls[0])
	}
	input, ok := acalls[0]["input"].(map[string]any)
	if !ok || input["city"] != "北京" {
		t.Fatalf("工具参数应为对象形态: %v", acalls[0]["input"])
	}
	if input2, ok := acalls[1]["input"].(map[string]any); !ok || len(input2) != 0 {
		t.Fatalf("空参数应给空对象: %v", acalls[1]["input"])
	}
	results, ok := wire[2].Content.([]map[string]any)
	if !ok || wire[2].Role != "user" || len(results) != 2 {
		t.Fatalf("两个工具结果应并入同一条 user 消息: %+v", wire[2])
	}
	if results[0]["type"] != "tool_result" || results[0]["tool_use_id"] != "call_1" || results[0]["content"] != "晴" {
		t.Fatalf("tool_result 块不对: %v", results[0])
	}
	if results[1]["tool_use_id"] != "call_2" {
		t.Fatalf("第二个 tool_result 不对: %v", results[1])
	}
}

// ---- 10. 历史裁剪后首条是 assistant：补非空 user 占位（空内容会被上游拒绝） ----

func TestAnthropicPrependsUserWhenHistoryStartsWithAssistant(t *testing.T) {
	msgs := []llmtypes.Message{
		{Role: llmtypes.RoleAssistant, Content: "上一轮的回答"},
		{Role: llmtypes.RoleUser, Content: "继续"},
	}
	_, wire := toAnthropicMessages(msgs)
	if len(wire) != 3 {
		t.Fatalf("首条 assistant 前应补一条 user 占位，共 3 条，得到 %d: %+v", len(wire), wire)
	}
	// 补位消息必须是非空中性文本：Anthropic 的文本内容块要求非空，空串大概率被拒
	if wire[0].Role != "user" || wire[0].Content != rolePadText {
		t.Fatalf("首条应为内容为 %q 的 user 占位: %+v", rolePadText, wire[0])
	}
	// 原首条消息紧随其后且内容不变
	if wire[1].Role != "assistant" || wire[1].Content != "上一轮的回答" {
		t.Fatalf("原 assistant 消息应紧随其后且内容不变: %+v", wire[1])
	}
	if wire[2].Role != "user" || wire[2].Content != "继续" {
		t.Fatalf("原 user 消息应保持不变: %+v", wire[2])
	}
	// 首条本来就是 user 时不加占位
	_, plain := toAnthropicMessages([]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "你好"}})
	if len(plain) != 1 || plain[0].Role != "user" {
		t.Fatalf("user 开头的历史不应加占位: %+v", plain)
	}
}

// ---- 11. base_url 已含 /v1 时不重复拼版本段 ----

func TestAnthropicBaseURLVersionPrefix(t *testing.T) {
	cases := []struct {
		name    string
		base    string
		wantURI string
	}{
		{"带 /v1 前缀", "/v1", "/v1/messages"},
		{"不带前缀", "", "/v1/messages"},
		{"带 /v1 与尾部斜杠", "/v1/", "/v1/messages"},
	}
	for _, c := range cases {
		cap := &reqCapture{output: anthropicSSE(
			[2]string{"message_start", `{"type":"message_start","message":{"model":"m","usage":{"input_tokens":1}}}`},
			[2]string{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`},
			[2]string{"message_stop", `{"type":"message_stop"}`},
		)}
		ts := httptest.NewServer(cap)
		ad, err := New(Endpoint{Type: TypeAnthropic, BaseURL: ts.URL + c.base, APIKey: testAPIKey})
		if err != nil {
			t.Fatalf("%s: 构造失败: %v", c.name, err)
		}
		if _, err := ad.ChatStream(context.Background(),
			[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
			llmtypes.RequestOptions{Model: "m"}, func(llmtypes.StreamEvent) {}); err != nil {
			t.Fatalf("%s: 请求失败: %v", c.name, err)
		}
		ts.Close()
		if cap.uri != c.wantURI {
			t.Fatalf("%s: 应打到 %s，得到 %s（base_url 不得拼出重复版本段）", c.name, c.wantURI, cap.uri)
		}
	}
}

// ---- 12. 上游 3xx 重定向：不跟随，认证头不流向新主机 ----

func TestAnthropicRedirectNotFollowed(t *testing.T) {
	shortenDelays(t)
	ep, evil := newRedirectUpstream(t)
	ep.Type = TypeAnthropic
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err == nil {
		t.Fatal("上游 302 应按错误处理，不得跟随重定向")
	}
	if evil.hits != 0 {
		t.Fatalf("重定向目标不得被访问，实际命中 %d 次", evil.hits)
	}
	for _, k := range evil.apiKeys {
		if k == testAPIKey {
			t.Fatal("认证头不得流向重定向目标")
		}
	}
	be := errs.From(err)
	if be.HTTP != http.StatusBadGateway || !strings.Contains(be.Detail(), "302") {
		t.Fatalf("302 应归为上游错误并保留状态码细节: %v", err)
	}
}

// ---- 13. 结束原因映射 ----

func TestAnthropicStopReasonMapping(t *testing.T) {
	cases := []struct {
		in   string
		want llmtypes.FinishReason
	}{
		{"tool_use", llmtypes.FinishToolCalls},
		{"max_tokens", llmtypes.FinishLength},
		{"refusal", llmtypes.FinishContentFilter},
		{"end_turn", llmtypes.FinishStop},
		{"stop_sequence", llmtypes.FinishStop},
	}
	for _, c := range cases {
		if got := mapAnthropicStopReason(c.in); got != c.want {
			t.Fatalf("mapAnthropicStopReason(%q) = %s, 期望 %s", c.in, got, c.want)
		}
	}
}

// ---- 14. 流空闲超时：错误事件与超时类别 ----

func TestAnthropicChatStreamIdleTimeout(t *testing.T) {
	shortenIdleTimeout(t)
	ep := newHangServer(t, "event: message_start\ndata: "+`{"type":"message_start","message":{"model":"m","usage":{"input_tokens":1}}}`+"\n\n")
	ep.Type = TypeAnthropic
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err == nil {
		t.Fatal("空闲超时应返回错误")
	}
	if classify(err) != ErrKindTimeout {
		t.Fatalf("应归为超时类别，得到 %s: %v", classify(err), err)
	}
	var errEvents []llmtypes.StreamEvent
	for _, e := range rec.events {
		if e.Type == llmtypes.EventError {
			errEvents = append(errEvents, e)
		}
	}
	if len(errEvents) != 1 || errEvents[0].Error == nil ||
		errEvents[0].Error.Message != "模型服务响应中断（空闲超时），已停止接收" {
		t.Fatalf("应有一个空闲超时错误事件: %+v", errEvents)
	}
}

// ---- 15. 调用方取消：错误类别为 canceled ----

func TestAnthropicChatStreamCanceled(t *testing.T) {
	ep := newHangServer(t, "event: message_start\ndata: "+`{"type":"message_start","message":{"model":"m","usage":{"input_tokens":1}}}`+"\n\n")
	ep.Type = TypeAnthropic
	ad, _ := New(ep)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	rec := &recorder{}
	_, err := ad.ChatStream(ctx,
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	cancel()
	if err == nil {
		t.Fatal("调用方取消应返回错误")
	}
	if classify(err) != ErrKindCanceled {
		t.Fatalf("应归为取消类别，得到 %s: %v", classify(err), err)
	}
}

// ---- 16. 断流：上游提前 EOF，没有结束原因，按流损坏处理 ----

func TestAnthropicChatStreamBrokenEarly(t *testing.T) {
	shortenDelays(t)
	// 有数据、没有 message_delta 的 stop_reason 就断开
	out := anthropicSSE(
		[2]string{"message_start", `{"type":"message_start","message":{"model":"m","usage":{"input_tokens":1}}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"半句"}}`},
	)
	ep, _ := newAnthropicUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err == nil {
		t.Fatal("上游提前断流应返回错误")
	}
	if classify(err) != ErrKindNetwork {
		t.Fatalf("应归为网络类别，得到 %s: %v", classify(err), err)
	}
	if errs.From(err).HTTP != http.StatusBadGateway {
		t.Fatalf("流损坏应为 502: %v", err)
	}
	var errEvents []llmtypes.StreamEvent
	for _, e := range rec.events {
		if e.Type == llmtypes.EventError {
			errEvents = append(errEvents, e)
		}
	}
	if len(errEvents) != 1 || errEvents[0].Error == nil ||
		errEvents[0].Error.Message != "模型服务的响应流提前结束，请稍后再试" {
		t.Fatalf("应有一个断流错误事件: %+v", errEvents)
	}
}

// ---- 17. 非流式错误路径：400 与错误体 ----

func TestAnthropicChatNonStreamErrorPaths(t *testing.T) {
	shortenDelays(t)
	// 400 不重试，归为上游错误（502），细节带状态码
	ep, st := newStatusServer(t, http.StatusBadRequest)
	ep.Type = TypeAnthropic
	ad, _ := New(ep)
	_, _, err := ad.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"})
	if err == nil {
		t.Fatal("400 应返回错误")
	}
	if st.hits != 1 {
		t.Fatalf("400 不应重试，实际请求 %d 次", st.hits)
	}
	be := errs.From(err)
	if be.HTTP != http.StatusBadGateway || !strings.Contains(be.Detail(), "400") {
		t.Fatalf("400 应归为上游错误且细节带状态码: %v", err)
	}
	if classify(err) != ErrKindUpstream {
		t.Fatalf("应归为上游类别，得到 %s", classify(err))
	}
	// 200 但响应体是 error 对象：细节带上游 message，对外只有固定说明
	ep2, cap2 := newAnthropicUpstream(t, `{"type":"error","error":{"type":"invalid_request_error","message":"bad tool config"}}`)
	ad2, _ := New(ep2)
	_, _, err2 := ad2.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"})
	if err2 == nil {
		t.Fatal("错误体应返回错误")
	}
	if cap2.hits != 1 {
		t.Fatalf("错误体路径不应重试，实际请求 %d 次", cap2.hits)
	}
	if !strings.Contains(errs.From(err2).Detail(), "bad tool config") {
		t.Fatalf("上游原文应进错误细节: %v", err2)
	}
	if !strings.Contains(errs.From(err2).UserMsg, "模型服务返回错误：") {
		t.Fatal("对外说明应带中文前缀（上游原文经脱敏后透出）")
	}
}
