package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"github.com/rs/zerolog"
)

// geminiSSE 把若干数据块拼成 Gemini alt=sse 响应体（每个 data 行是一个
// 完整的 GenerateContentResponse JSON）。
func geminiSSE(chunks ...string) string {
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString("data: " + c + "\n\n")
	}
	return b.String()
}

// newGeminiUpstream 起一个假 Gemini 上游，返回端点与请求记录。
func newGeminiUpstream(t *testing.T, output string) (Endpoint, *reqCapture) {
	t.Helper()
	cap := &reqCapture{output: output}
	ts := httptest.NewServer(cap)
	t.Cleanup(ts.Close)
	return Endpoint{Type: TypeGemini, BaseURL: ts.URL, APIKey: testAPIKey}, cap
}

// ---- 1. 分发：gemini 类型进入自家适配器，且不实现向量/重排序 ----

func TestNewDispatchesGemini(t *testing.T) {
	ad, err := New(Endpoint{Type: TypeGemini, BaseURL: "https://example.com", APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("gemini 渠道应可构造: %v", err)
	}
	if _, ok := ad.(*geminiClient); !ok {
		t.Fatalf("应返回 gemini 适配器，得到 %T", ad)
	}
	if _, ok := ad.(Embedder); ok {
		t.Fatal("gemini 适配器不应实现 Embedder")
	}
	if _, ok := ad.(Reranker); ok {
		t.Fatal("gemini 适配器不应实现 Reranker")
	}
}

// ---- 2. 纯文本流：事件序列、累计用量、路径与协议头 ----

func TestGeminiChatStreamText(t *testing.T) {
	shortenDelays(t)
	out := geminiSSE(
		`{"candidates":[{"content":{"parts":[{"text":"你"}],"role":"model"}}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`,
		`{"candidates":[{"content":{"parts":[{"text":"好"}],"role":"model"}}]}`,
		`{"candidates":[{"content":{"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4,"totalTokenCount":7,"thoughtsTokenCount":2}}`,
	)
	ep, cap := newGeminiUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	usage, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "你好"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit)
	if err != nil {
		t.Fatalf("纯文本流应成功: %v", err)
	}
	if usage == nil || usage.InputTokens != 3 || usage.OutputTokens != 4 || usage.TotalTokens != 7 || usage.ReasoningTokens != 2 {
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
	if rec.events[0].Model != "gemini-x" {
		t.Fatalf("message_start 应带模型名，得到 %q", rec.events[0].Model)
	}
	if rec.events[1].ContentDelta != "你" || rec.events[2].ContentDelta != "好" {
		t.Fatalf("正文增量不对: %+v", rec.events[1:3])
	}
	if fin := rec.last(); fin.FinishReason != llmtypes.FinishStop {
		t.Fatalf("结束原因应为 stop，得到 %s", fin.FinishReason)
	}
	// 路径与协议头：POST {base}/v1beta/models/{model}:streamGenerateContent?alt=sse
	if cap.uri != "/v1beta/models/gemini-x:streamGenerateContent?alt=sse" {
		t.Fatalf("流式路径不对: %s", cap.uri)
	}
	if got := cap.headers.Get("x-goog-api-key"); got != testAPIKey {
		t.Fatalf("x-goog-api-key 头不对: %q", got)
	}
	if cap.headers.Get("Authorization") != "" {
		t.Fatal("gemini 协议不应带 Authorization 头")
	}
	if !strings.Contains(cap.bodyStr(), `"contents":[{"role":"user","parts":[{"text":"你好"}]}]`) {
		t.Fatalf("消息序列化不对: %s", cap.bodyStr())
	}
}

// ---- 3. 思考内容：thought 部件 → reasoning_delta ----

func TestGeminiChatStreamThought(t *testing.T) {
	shortenDelays(t)
	out := geminiSSE(
		`{"candidates":[{"content":{"parts":[{"thought":true,"text":"想一想"},{"text":"答案"}],"role":"model"}}]}`,
		`{"candidates":[{"content":{"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3,"totalTokenCount":5,"thoughtsTokenCount":1}}`,
	)
	ep, _ := newGeminiUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "想一下"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit); err != nil {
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
	if reasoning.String() != "想一想" {
		t.Fatalf("思考增量不对: %q", reasoning.String())
	}
	if content.String() != "答案" {
		t.Fatalf("正文增量不对: %q", content.String())
	}
}

// ---- 4. 工具调用：一个响应里多个 functionCall、完整参数、合成调用 ID ----

func TestGeminiChatStreamFunctionCalls(t *testing.T) {
	shortenDelays(t)
	out := geminiSSE(
		`{"candidates":[{"content":{"parts":[{"text":"查一下"},{"functionCall":{"name":"get_weather","args":{"city":"北京"}}},{"functionCall":{"name":"get_time","args":{}}}],"role":"model"}}]}`,
		`{"candidates":[{"content":{"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15}}`,
	)
	ep, _ := newGeminiUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "天气"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit); err != nil {
		t.Fatal(err)
	}
	var completes []llmtypes.StreamEvent
	var deltas []llmtypes.StreamEvent
	for _, e := range rec.events {
		switch e.Type {
		case llmtypes.EventToolCallComplete:
			completes = append(completes, e)
		case llmtypes.EventToolCallDelta:
			deltas = append(deltas, e)
		}
	}
	if len(completes) != 2 {
		t.Fatalf("应有 2 个 tool_call_complete，得到 %d", len(completes))
	}
	// 占位 ID 是全局唯一的合成 UUID（Gemini 不回传 ID），两个调用不得重名
	if completes[0].ToolIndex != 0 || completes[0].ToolCall.ID == "" ||
		completes[0].ToolCall.Name != "get_weather" || completes[0].ToolCall.Arguments != `{"city":"北京"}` {
		t.Fatalf("第一个工具调用不对: %+v", completes[0])
	}
	if completes[1].ToolIndex != 1 || completes[1].ToolCall.ID == "" ||
		completes[1].ToolCall.ID == completes[0].ToolCall.ID ||
		completes[1].ToolCall.Name != "get_time" || completes[1].ToolCall.Arguments != "{}" {
		t.Fatalf("第二个工具调用不对: %+v", completes[1])
	}
	// 上游不分片，但内部契约仍先发增量（带完整参数与同一 ID）再发完成
	if len(deltas) != 2 || deltas[0].ToolCall.Arguments != `{"city":"北京"}` ||
		deltas[0].ToolCall.ID != completes[0].ToolCall.ID {
		t.Fatalf("工具调用增量不对: %+v", deltas)
	}
	if rec.last().FinishReason != llmtypes.FinishStop {
		t.Fatalf("结束原因应为 stop，得到 %s", rec.last().FinishReason)
	}
}

// ---- 5. 流中途出错：不重试，错误事件为固定中文说明 ----

func TestGeminiChatStreamMidStreamError(t *testing.T) {
	shortenDelays(t)
	out := geminiSSE(
		`{"candidates":[{"content":{"parts":[{"text":"前半"}],"role":"model"}}]}`,
		`{"error":{"code":429,"message":"quota exceeded","status":"RESOURCE_EXHAUSTED"}}`,
	)
	ep, cap := newGeminiUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	usage, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit)
	if err == nil {
		t.Fatal("流中途出错应返回错误")
	}
	if usage != nil {
		t.Fatalf("中途出错不应有用量: %+v", usage)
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
		t.Fatalf("应有一个错误事件且为固定中文说明: %+v", errEvents)
	}
	if !strings.Contains(func() string {
		b, _ := json.Marshal(rec.events)
		return string(b)
	}(), "quota exceeded") {
		t.Fatal("脱敏后的上游原文应出现在错误事件里")
	}
	if strings.Contains(func() string {
		b, _ := json.Marshal(rec.events)
		return string(b)
	}(), testAPIKey) {
		t.Fatal("外发事件里不得出现密钥")
	}
	be := errs.From(err)
	if be.HTTP != http.StatusBadGateway || !strings.Contains(be.Detail(), "quota exceeded") {
		t.Fatalf("上游错误应映射为 502 且原文只进错误细节: %v", err)
	}
}

// ---- 6. 提示被安全策略拦截：无候选，按 content_filter 收尾 ----

func TestGeminiChatStreamSafetyBlock(t *testing.T) {
	shortenDelays(t)
	out := geminiSSE(`{"promptFeedback":{"blockReason":"SAFETY"}}`)
	ep, _ := newGeminiUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	usage, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit)
	if err != nil {
		t.Fatalf("安全拦截应按 content_filter 正常收尾: %v", err)
	}
	if usage != nil {
		t.Fatalf("被拦截不应有用量: %+v", usage)
	}
	for _, e := range rec.events {
		if e.Type == llmtypes.EventContentDelta {
			t.Fatalf("被拦截不应有正文增量: %+v", e)
		}
	}
	if rec.last().Type != llmtypes.EventFinish || rec.last().FinishReason != llmtypes.FinishContentFilter {
		t.Fatalf("结束原因应为 content_filter，得到 %+v", rec.last())
	}
}

// ---- 7. 非流式对话 ----

func TestGeminiChatNonStream(t *testing.T) {
	shortenDelays(t)
	out := `{"candidates":[{"content":{"parts":[{"text":"答案"},{"functionCall":{"name":"f","args":{"x":1}}}],"role":"model"},"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4,"totalTokenCount":7}}`
	ep, cap := newGeminiUpstream(t, out)
	ad, _ := New(ep)
	msg, usage, err := ad.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleSystem, Content: "你是助手"}, {Role: llmtypes.RoleUser, Content: "问"}},
		llmtypes.RequestOptions{Model: "gemini-x", MaxOutputTokens: 16})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "答案" {
		t.Fatalf("正文映射不对: %+v", msg)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Name != "f" || msg.ToolCalls[0].Arguments != `{"x":1}` {
		t.Fatalf("工具调用映射不对: %+v", msg.ToolCalls)
	}
	if usage == nil || usage.InputTokens != 3 || usage.OutputTokens != 4 || usage.TotalTokens != 7 {
		t.Fatalf("用量映射不对: %+v", usage)
	}
	if cap.uri != "/v1beta/models/gemini-x:generateContent" {
		t.Fatalf("非流式路径不对: %s", cap.uri)
	}
	body := cap.bodyStr()
	if strings.Contains(body, "stream") {
		t.Fatalf("非流式请求不应涉及 stream: %s", body)
	}
	if !strings.Contains(body, `"systemInstruction":{"parts":[{"text":"你是助手"}]}`) {
		t.Fatalf("system 应提到 systemInstruction: %s", body)
	}
	if !strings.Contains(body, `"generationConfig":{"maxOutputTokens":16}`) {
		t.Fatalf("调用方给的上限应透传: %s", body)
	}
}

// ---- 8. 401：不重试，提示密钥问题且不泄密钥 ----

func TestGeminiAuthErrorNoRetry(t *testing.T) {
	shortenDelays(t)
	ep, st := newStatusServer(t, http.StatusUnauthorized, http.StatusUnauthorized)
	ep.Type = TypeGemini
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

// ---- 9. 消息序列化：systemInstruction、functionResponse 按 name 对齐 ----

func TestGeminiMessageSerialization(t *testing.T) {
	msgs := []llmtypes.Message{
		{Role: llmtypes.RoleSystem, Content: "你是助手"},
		{Role: llmtypes.RoleUser, Blocks: []llmtypes.ContentBlock{
			{Type: llmtypes.BlockTypeText, Text: "看图"},
			{Type: llmtypes.BlockTypeImageURL, ImageURL: &llmtypes.ImageURL{URL: "data:image/png;base64,aGVsbG8="}},
			{Type: llmtypes.BlockTypeImageURL, ImageURL: &llmtypes.ImageURL{URL: "https://x/img.png"}},
		}},
		{Role: llmtypes.RoleAssistant, ToolCalls: []llmtypes.ToolCall{
			{ID: "call_1", Name: "get_weather", Arguments: `{"city":"北京"}`},
		}},
		{Role: llmtypes.RoleTool, ToolCallID: "call_1", Content: `{"weather":"晴"}`},
		{Role: llmtypes.RoleAssistant, ToolCalls: []llmtypes.ToolCall{
			{ID: "", Name: "get_time", Arguments: `{}`},
		}},
		{Role: llmtypes.RoleTool, Content: "12点"},
	}
	sys, contents := toGeminiContents(msgs, zerolog.Nop())
	if sys != "你是助手" {
		t.Fatalf("system 应提到 systemInstruction: %q", sys)
	}
	// user(图片轮) → model(调用) → user(结果) → model(调用) → user(结果)
	if len(contents) != 5 {
		t.Fatalf("应序列化为 5 条内容，得到 %d: %+v", len(contents), contents)
	}
	if contents[0].Role != "user" || len(contents[0].Parts) != 2 {
		t.Fatalf("多模态 user 应合并为一个 content 的两个部件: %+v", contents[0])
	}
	if contents[0].Parts[0].Text != "看图" {
		t.Fatalf("文本部件不对: %+v", contents[0].Parts[0])
	}
	inl := contents[0].Parts[1].InlineData
	if inl == nil || inl.MimeType != "image/png" || inl.Data != "aGVsbG8=" {
		t.Fatalf("data URI 图片应转 inlineData: %+v", contents[0].Parts[1])
	}
	// http 地址图片没有 inlineData 部件（需 Files API 上传，网关不代传）
	fc := contents[1].Parts[0].FunctionCall
	if contents[1].Role != "model" || fc == nil || fc.Name != "get_weather" || string(fc.Args) != `{"city":"北京"}` {
		t.Fatalf("functionCall 部件不对: %+v", contents[1])
	}
	fr := contents[2].Parts[0].FunctionResponse
	if contents[2].Role != "user" || fr == nil || fr.Name != "get_weather" || fr.Response["weather"] != "晴" {
		t.Fatalf("JSON 对象结果应按 name 原样回传: %+v", contents[2])
	}
	fc2 := contents[3].Parts[0].FunctionCall
	if fc2 == nil || fc2.Name != "get_time" || string(fc2.Args) != "{}" {
		t.Fatalf("无 ID 调用的 functionCall 不对: %+v", contents[3])
	}
	fr2 := contents[4].Parts[0].FunctionResponse
	// 无调用 ID 时按发起顺序对齐工具名；纯文本结果包一层 result
	if fr2 == nil || fr2.Name != "get_time" || fr2.Response["result"] != "12点" {
		t.Fatalf("纯文本结果应包成 result 对象并按序对齐: %+v", contents[4])
	}
}

// ---- 10. toolConfig 必须是 functionCallingConfig 的嵌套结构 ----

func TestGeminiToolConfigModes(t *testing.T) {
	cases := []struct {
		name       string
		toolChoice *llmtypes.ToolChoice
		want       string // 请求体应包含的 toolConfig 片段
		notWant    string // 请求体不应出现的片段
	}{
		{"auto", &llmtypes.ToolChoice{Mode: llmtypes.ToolChoiceAuto}, `"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}}`, ""},
		{"none（总结轮）", &llmtypes.ToolChoice{Mode: llmtypes.ToolChoiceNone}, `"toolConfig":{"functionCallingConfig":{"mode":"NONE"}}`, `"toolConfig":{"mode"`},
		{"any", &llmtypes.ToolChoice{Mode: llmtypes.ToolChoiceRequired}, `"toolConfig":{"functionCallingConfig":{"mode":"ANY"}}`, ""},
		{"指定函数", &llmtypes.ToolChoice{Mode: llmtypes.ToolChoiceFunction, FunctionName: "get_weather"},
			`"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["get_weather"]}}`, ""},
		{"未指定不下发", nil, "", `"toolConfig"`},
		{"未知模式不下发（对齐 OpenAI/Anthropic，不发空值）", &llmtypes.ToolChoice{Mode: "bogus"}, "", `"toolConfig"`},
	}
	tools := []llmtypes.ToolDefinition{{Name: "get_weather", Description: "查天气", Parameters: json.RawMessage(`{"type":"object"}`)}}
	for _, c := range cases {
		cap := &reqCapture{output: geminiSSE(
			`{"candidates":[{"content":{"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`,
		)}
		ts := httptest.NewServer(cap)
		ad, err := New(Endpoint{Type: TypeGemini, BaseURL: ts.URL, APIKey: testAPIKey})
		if err != nil {
			t.Fatalf("%s: 构造失败: %v", c.name, err)
		}
		rec := &recorder{}
		opts := llmtypes.RequestOptions{Model: "gemini-x", Tools: tools, ToolChoice: c.toolChoice}
		if _, err := ad.ChatStream(context.Background(),
			[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}}, opts, rec.emit); err != nil {
			t.Fatalf("%s: 请求失败: %v", c.name, err)
		}
		ts.Close()
		body := cap.bodyStr()
		if c.want != "" && !strings.Contains(body, c.want) {
			t.Fatalf("%s: 请求体应含 %s: %s", c.name, c.want, body)
		}
		if c.notWant != "" && strings.Contains(body, c.notWant) {
			t.Fatalf("%s: 请求体不应含 %s: %s", c.name, c.notWant, body)
		}
	}
}

// ---- 11. base_url 已含 /v1beta 或 /v1 时沿用，不重复拼版本段 ----

func TestGeminiBaseURLVersionPrefix(t *testing.T) {
	out := `{"candidates":[{"content":{"parts":[{"text":"好"}],"role":"model"},"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`
	cases := []struct {
		name    string
		base    string
		wantURI string
	}{
		{"带 /v1beta", "/v1beta", "/v1beta/models/gemini-x:generateContent"},
		{"带 /v1 沿用", "/v1", "/v1/models/gemini-x:generateContent"},
		{"不带前缀补 v1beta", "", "/v1beta/models/gemini-x:generateContent"},
		{"带 /v1beta 与尾部斜杠", "/v1beta/", "/v1beta/models/gemini-x:generateContent"},
	}
	for _, c := range cases {
		cap := &reqCapture{output: out}
		ts := httptest.NewServer(cap)
		ad, err := New(Endpoint{Type: TypeGemini, BaseURL: ts.URL + c.base, APIKey: testAPIKey})
		if err != nil {
			t.Fatalf("%s: 构造失败: %v", c.name, err)
		}
		if _, _, err := ad.Chat(context.Background(),
			[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
			llmtypes.RequestOptions{Model: "gemini-x"}); err != nil {
			t.Fatalf("%s: 请求失败: %v", c.name, err)
		}
		ts.Close()
		if cap.uri != c.wantURI {
			t.Fatalf("%s: 应打到 %s，得到 %s（base_url 不得拼出重复版本段）", c.name, c.wantURI, cap.uri)
		}
	}
}

// ---- 12. 上游 3xx 重定向：不跟随，认证头不流向新主机 ----

func TestGeminiRedirectNotFollowed(t *testing.T) {
	shortenDelays(t)
	ep, evil := newRedirectUpstream(t)
	ep.Type = TypeGemini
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
	for _, k := range evil.googKeys {
		if k == testAPIKey {
			t.Fatal("认证头不得流向重定向目标")
		}
	}
	be := errs.From(err)
	if be.HTTP != http.StatusBadGateway || !strings.Contains(be.Detail(), "302") {
		t.Fatalf("302 应归为上游错误并保留状态码细节: %v", err)
	}
}

// ---- 13. 历史裁剪后首条是 model：保守补一条非空 user 占位（空内容会被上游拒绝） ----

func TestGeminiPrependsUserWhenHistoryStartsWithModel(t *testing.T) {
	msgs := []llmtypes.Message{
		{Role: llmtypes.RoleAssistant, Content: "上一轮的回答"},
		{Role: llmtypes.RoleUser, Content: "继续"},
	}
	_, contents := toGeminiContents(msgs, zerolog.Nop())
	if len(contents) != 3 {
		t.Fatalf("首条 model 前应补一条 user 占位，共 3 条，得到 %d: %+v", len(contents), contents)
	}
	// 补位部件必须是非空中性文本：空部件的合法性未核实，空内容大概率被上游拒绝
	if contents[0].Role != "user" || len(contents[0].Parts) != 1 || contents[0].Parts[0].Text != rolePadText {
		t.Fatalf("首条应为文本为 %q 的 user 占位: %+v", rolePadText, contents[0])
	}
	// 原首条消息紧随其后且内容不变
	if contents[1].Role != "model" || len(contents[1].Parts) != 1 || contents[1].Parts[0].Text != "上一轮的回答" {
		t.Fatalf("原 model 消息应紧随其后且内容不变: %+v", contents[1])
	}
	if contents[2].Role != "user" || contents[2].Parts[0].Text != "继续" {
		t.Fatalf("原 user 消息应保持不变: %+v", contents[2])
	}
	// 首条本来就是 user 时不加占位
	_, plain := toGeminiContents([]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "你好"}}, zerolog.Nop())
	if len(plain) != 1 || plain[0].Role != "user" {
		t.Fatalf("user 开头的历史不应加占位: %+v", plain)
	}
}

// ---- 14. 占位 ID 跨轮重名时，工具结果按紧邻 assistant 消息匹配 ----

func TestGeminiToolResponseMatchesAdjacentAssistantOnly(t *testing.T) {
	// 两轮工具调用的占位 ID 相同（历史裁剪或上游 ID 重复都可能），全局匹配
	// 会把两轮结果都指到后一个工具；匹配必须限定在紧邻的 assistant 消息内
	msgs := []llmtypes.Message{
		{Role: llmtypes.RoleUser, Content: "天气和时间"},
		{Role: llmtypes.RoleAssistant, ToolCalls: []llmtypes.ToolCall{
			{ID: "call_1", Name: "get_weather", Arguments: `{}`},
		}},
		{Role: llmtypes.RoleTool, ToolCallID: "call_1", Content: `{"w":"晴"}`},
		{Role: llmtypes.RoleAssistant, ToolCalls: []llmtypes.ToolCall{
			{ID: "call_1", Name: "get_time", Arguments: `{}`},
		}},
		{Role: llmtypes.RoleTool, ToolCallID: "call_1", Content: `{"t":"12点"}`},
	}
	_, contents := toGeminiContents(msgs, zerolog.Nop())
	if len(contents) != 5 {
		t.Fatalf("应序列化为 5 条内容，得到 %d: %+v", len(contents), contents)
	}
	fr1 := contents[2].Parts[0].FunctionResponse
	if fr1 == nil || fr1.Name != "get_weather" || fr1.Response["w"] != "晴" {
		t.Fatalf("第一轮结果应回传 get_weather: %+v", contents[2])
	}
	fr2 := contents[4].Parts[0].FunctionResponse
	if fr2 == nil || fr2.Name != "get_time" || fr2.Response["t"] != "12点" {
		t.Fatalf("第二轮结果应回传 get_time，不得被同 ID 的后一轮覆盖: %+v", contents[4])
	}
}

// ---- 15. 占位 ID 全局唯一：同一回答里多轮工具调用不得重名 ----

func TestGeminiToolCallIDsUniqueAcrossRounds(t *testing.T) {
	shortenDelays(t)
	out := geminiSSE(
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"get_weather","args":{"city":"北京"}}}],"role":"model"}}]}`,
		`{"candidates":[{"content":{"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":2,"totalTokenCount":4}}`,
	)
	ep, _ := newGeminiUpstream(t, out)
	ad, _ := New(ep)
	var ids []string
	for i := 0; i < 2; i++ {
		rec := &recorder{}
		if _, err := ad.ChatStream(context.Background(),
			[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "天气"}},
			llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit); err != nil {
			t.Fatal(err)
		}
		for _, e := range rec.events {
			if e.Type == llmtypes.EventToolCallComplete {
				ids = append(ids, e.ToolCall.ID)
			}
		}
	}
	if len(ids) != 2 {
		t.Fatalf("两轮各应有 1 个工具调用，得到 %d", len(ids))
	}
	if ids[0] == "" || ids[0] == ids[1] {
		t.Fatalf("占位 ID 应跨轮全局唯一: %v", ids)
	}
}

// ---- 16. MALFORMED_FUNCTION_CALL 等异常收尾：按上游错误处理 ----

func TestGeminiChatStreamMalformedFunctionCall(t *testing.T) {
	shortenDelays(t)
	out := geminiSSE(
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"get_weather","args":{"city":"北"}}}],"role":"model"},"finishReason":"MALFORMED_FUNCTION_CALL"}]}`,
	)
	ep, cap := newGeminiUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit)
	if err == nil {
		t.Fatal("畸形函数调用收尾应返回错误")
	}
	if cap.hits != 1 {
		t.Fatalf("流开始后不应重试，实际请求 %d 次", cap.hits)
	}
	for _, e := range rec.events {
		switch e.Type {
		case llmtypes.EventToolCallDelta, llmtypes.EventToolCallComplete:
			t.Fatalf("异常收尾不得发工具调用事件: %+v", e)
		}
	}
	var errEvents []llmtypes.StreamEvent
	for _, e := range rec.events {
		if e.Type == llmtypes.EventError {
			errEvents = append(errEvents, e)
		}
	}
	if len(errEvents) != 1 || errEvents[0].Error == nil ||
		!strings.Contains(errEvents[0].Error.Message, "模型服务异常收尾") {
		t.Fatalf("应有一个异常收尾说明的错误事件（含 finishReason）: %+v", errEvents)
	}
	be := errs.From(err)
	if be.HTTP != http.StatusBadGateway || !strings.Contains(be.Detail(), "MALFORMED_FUNCTION_CALL") {
		t.Fatalf("异常收尾应归为 502 且细节带 finishReason: %v", err)
	}
}

// ---- 16b. 异常收尾也要记录已收到的用量：这一轮的消耗不能不进用量记录 ----

func TestGeminiChatStreamAbnormalFinishStillRecordsUsage(t *testing.T) {
	shortenDelays(t)
	// 最终块的 finishReason 异常，但同一块携带累计 usageMetadata
	out := geminiSSE(
		`{"candidates":[{"content":{"parts":[{"text":"前"}],"role":"model"}}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`,
		`{"candidates":[{"content":{"role":"model"},"finishReason":"MALFORMED_FUNCTION_CALL"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":7,"totalTokenCount":10}}`,
	)
	ep, _ := newGeminiUpstream(t, out)
	obs := &fakeObserver{}
	ad, _ := NewWithObserver(ep, obs)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit)
	if err == nil {
		t.Fatal("畸形函数调用收尾应返回错误")
	}
	if len(obs.records) != 1 {
		t.Fatalf("应有一条观察记录，得到 %d: %+v", len(obs.records), obs.records)
	}
	r := obs.records[0]
	if r.Success || r.ErrKind != ErrKindUpstream {
		t.Fatalf("观察记录应标记为上游失败: %+v", r)
	}
	if r.Usage == nil || r.Usage.InputTokens != 3 || r.Usage.OutputTokens != 7 || r.Usage.TotalTokens != 10 {
		t.Fatalf("异常收尾也应记录已收到的最终用量: %+v", r.Usage)
	}
}

// ---- 17. 非流式响应的异常收尾同样按错误处理，且记录用量 ----

func TestGeminiChatNonStreamMalformedFinish(t *testing.T) {
	out := `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":{}}}],"role":"model"},"finishReason":"UNEXPECTED_TOOL_CALL"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":5,"totalTokenCount":7}}`
	ep, _ := newGeminiUpstream(t, out)
	obs := &fakeObserver{}
	ad, _ := NewWithObserver(ep, obs)
	msg, _, err := ad.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "gemini-x"})
	if err == nil {
		t.Fatal("异常收尾应返回错误")
	}
	if msg != nil {
		t.Fatalf("不应返回残缺的工具调用消息: %+v", msg)
	}
	if errs.From(err).HTTP != http.StatusBadGateway || !strings.Contains(errs.From(err).Detail(), "UNEXPECTED_TOOL_CALL") {
		t.Fatalf("应归为 502 且细节带 finishReason: %v", err)
	}
	if len(obs.records) != 1 || obs.records[0].Usage == nil ||
		obs.records[0].Usage.InputTokens != 2 || obs.records[0].Usage.OutputTokens != 5 {
		t.Fatalf("异常收尾也应记录用量: %+v", obs.records)
	}
}

// ---- 18. 结束原因映射与异常收尾识别 ----

func TestGeminiFinishReasonMapping(t *testing.T) {
	cases := []struct {
		in   string
		want llmtypes.FinishReason
	}{
		{"STOP", llmtypes.FinishStop},
		{"MAX_TOKENS", llmtypes.FinishLength},
		{"SAFETY", llmtypes.FinishContentFilter},
		{"RECITATION", llmtypes.FinishContentFilter},
	}
	for _, c := range cases {
		if got := mapGeminiFinish(c.in); got != c.want {
			t.Fatalf("mapGeminiFinish(%q) = %s, 期望 %s", c.in, got, c.want)
		}
	}
	for _, r := range []string{"MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "OTHER"} {
		if !geminiAbnormalFinish(r) {
			t.Fatalf("%s 应识别为异常收尾", r)
		}
	}
	if geminiAbnormalFinish("STOP") || geminiAbnormalFinish("MAX_TOKENS") {
		t.Fatal("正常结束原因不得识别为异常收尾")
	}
}

// ---- 19. 流空闲超时：错误事件与超时类别 ----

func TestGeminiChatStreamIdleTimeout(t *testing.T) {
	shortenIdleTimeout(t)
	ep := newHangServer(t, "data: "+`{"candidates":[{"content":{"parts":[{"text":"前"}],"role":"model"}}]}`+"\n\n")
	ep.Type = TypeGemini
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit)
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

// ---- 20. 调用方取消：错误类别为 canceled ----

func TestGeminiChatStreamCanceled(t *testing.T) {
	ep := newHangServer(t, "data: "+`{"candidates":[{"content":{"parts":[{"text":"前"}],"role":"model"}}]}`+"\n\n")
	ep.Type = TypeGemini
	ad, _ := New(ep)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	rec := &recorder{}
	_, err := ad.ChatStream(ctx,
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit)
	cancel()
	if err == nil {
		t.Fatal("调用方取消应返回错误")
	}
	if classify(err) != ErrKindCanceled {
		t.Fatalf("应归为取消类别，得到 %s: %v", classify(err), err)
	}
}

// ---- 21. 断流：上游提前 EOF，没有结束原因，按流损坏处理 ----

func TestGeminiChatStreamBrokenEarly(t *testing.T) {
	shortenDelays(t)
	out := geminiSSE(`{"candidates":[{"content":{"parts":[{"text":"半句"}],"role":"model"}}]}`)
	ep, _ := newGeminiUpstream(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "gemini-x"}, rec.emit)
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

// ---- 22. 非流式错误路径：429 与提示拦截 ----

func TestGeminiChatNonStreamErrorPaths(t *testing.T) {
	shortenDelays(t)
	// 429 不重试，归为限流
	ep, st := newStatusServer(t, http.StatusTooManyRequests)
	ep.Type = TypeGemini
	ad, _ := New(ep)
	_, _, err := ad.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"})
	if err == nil {
		t.Fatal("429 应返回错误")
	}
	// 429 在流开始前可重试：初始 + 2 次重试后仍失败
	if st.hits != retryMax+1 {
		t.Fatalf("429 应重试到上限，期望 %d 次请求，实际 %d 次", retryMax+1, st.hits)
	}
	be := errs.From(err)
	if be.HTTP != http.StatusTooManyRequests || classify(err) != ErrKindRateLimited {
		t.Fatalf("429 应归为限流: http=%d kind=%s", be.HTTP, classify(err))
	}
	// 200 但无候选且带 promptFeedback.blockReason：安全拦截
	ep2, _ := newGeminiUpstream(t, `{"promptFeedback":{"blockReason":"SAFETY"}}`)
	ad2, _ := New(ep2)
	_, _, err2 := ad2.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "gemini-x"})
	if err2 == nil {
		t.Fatal("提示被拦截应返回错误")
	}
	if !strings.Contains(errs.From(err2).Detail(), "SAFETY") {
		t.Fatalf("拦截原因应进错误细节: %v", err2)
	}
}

// ---- 23. http(s) 图片被丢弃时经注入的日志器记日志，且日志不含地址查询串 ----

func TestGeminiHTTPImageDroppedAndLogged(t *testing.T) {
	var buf bytes.Buffer
	log := zerolog.New(&buf)
	imgURL := "https://img.example.com/pic.png?w=640&sig=secretquery"
	msgs := []llmtypes.Message{
		{Role: llmtypes.RoleUser, Blocks: []llmtypes.ContentBlock{
			{Type: llmtypes.BlockTypeText, Text: "看图"},
			{Type: llmtypes.BlockTypeImageURL, ImageURL: &llmtypes.ImageURL{URL: imgURL}},
		}},
	}
	_, contents := toGeminiContents(msgs, log)
	if len(contents) != 1 || len(contents[0].Parts) != 1 {
		t.Fatalf("http 图片应被丢弃，只剩文本部件: %+v", contents)
	}
	logged := buf.String()
	if !strings.Contains(logged, "忽略") || !strings.Contains(logged, "img.example.com") {
		t.Fatalf("应记录一条含主机的丢弃日志: %q", logged)
	}
	if strings.Contains(logged, imgURL) || strings.Contains(logged, "secretquery") {
		t.Fatalf("丢弃日志不得包含带查询串的完整地址: %q", logged)
	}
}
