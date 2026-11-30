package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 测试一律用明显的假密钥，与任何真实渠道无关。
const testAPIKey = "unit-test-upstream-key"

// shortenDelays 把重试退避调到毫秒级，测试不必等真实的 500ms/1s。
func shortenDelays(t *testing.T) {
	t.Helper()
	old := retryBaseDelay
	retryBaseDelay = time.Millisecond
	t.Cleanup(func() { retryBaseDelay = old })
}

// sseBody 把若干数据块拼成 SSE 响应体（每个块一个 data 事件 + 空行，最后 [DONE]）。
func sseBody(chunks ...string) string {
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString("data: " + c + "\n\n")
	}
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

// recorder 收集流式事件，便于按序断言。
type recorder struct{ events []llmtypes.StreamEvent }

func (r *recorder) emit(e llmtypes.StreamEvent) { r.events = append(r.events, e) }

func (r *recorder) types() []llmtypes.StreamEventType {
	out := make([]llmtypes.StreamEventType, len(r.events))
	for i, e := range r.events {
		out[i] = e.Type
	}
	return out
}

func (r *recorder) last() llmtypes.StreamEvent { return r.events[len(r.events)-1] }

// captureRequest 是假上游：按序返回预设状态码（耗尽后回 200+output），
// 200 时记录请求体与 Authorization 头。
type captureRequest struct {
	body   strings.Builder
	auth   string
	output string
	hits   int
}

func (c *captureRequest) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.hits++
	buf, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	c.body.Write(buf)
	c.auth = r.Header.Get("Authorization")
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(c.output))
}

func (c *captureRequest) bodyStr() string { return c.body.String() }

// statusServer 起一个按序返回状态码的假上游（不带 200 响应体）。
type statusServer struct {
	hits     int
	statuses []int
}

func (s *statusServer) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.hits++
	i := s.hits - 1
	if i >= len(s.statuses) {
		i = len(s.statuses) - 1
	}
	w.WriteHeader(s.statuses[i])
}

// newStreamServer 起一个假 OpenAI 兼容上游（流式输出），返回端点与记录器。
func newStreamServer(t *testing.T, output string) (Endpoint, *captureRequest) {
	t.Helper()
	cap := &captureRequest{output: output}
	ts := httptest.NewServer(cap)
	t.Cleanup(ts.Close)
	return Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: testAPIKey}, cap
}

// newStatusServer 起一个按序回状态码的假上游，返回端点。
func newStatusServer(t *testing.T, statuses ...int) (Endpoint, *statusServer) {
	t.Helper()
	s := &statusServer{statuses: statuses}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: testAPIKey}, s
}

// ---- 1. 纯文本流 ----

func TestChatStreamPlainText(t *testing.T) {
	shortenDelays(t)
	out := sseBody(
		`{"model":"glm-5.4","choices":[{"index":0,"delta":{"role":"assistant","content":"你"},"finish_reason":null}]}`,
		`{"model":"glm-5.4","choices":[{"index":0,"delta":{"content":"好"},"finish_reason":null}]}`,
		`{"model":"glm-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":0}}}`,
	)
	ep, cap := newStreamServer(t, out)
	ad, err := New(ep)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	usage, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "你好"}},
		llmtypes.RequestOptions{Model: "glm-5.4"}, rec.emit)
	if err != nil {
		t.Fatalf("纯文本流应成功: %v", err)
	}
	if usage == nil || usage.InputTokens != 10 || usage.OutputTokens != 5 || usage.TotalTokens != 15 || usage.CachedTokens != 3 {
		t.Fatalf("用量映射不对: %+v", usage)
	}
	// 事件序列：message_start → content_delta×2 → usage → finish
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
	if rec.events[0].Model != "glm-5.4" {
		t.Fatalf("message_start 应带模型名，得到 %q", rec.events[0].Model)
	}
	if rec.events[1].ContentDelta != "你" || rec.events[2].ContentDelta != "好" {
		t.Fatalf("正文增量不对: %+v", rec.events[1:3])
	}
	fin := rec.last()
	if fin.FinishReason != llmtypes.FinishStop || fin.Usage == nil || fin.Usage.TotalTokens != 15 {
		t.Fatalf("finish 事件不对: %+v", fin)
	}
	// 请求体必带 stream 与 stream_options.include_usage，头必带 Bearer 密钥
	body := cap.bodyStr()
	if !strings.Contains(body, `"stream":true`) {
		t.Fatalf("请求体应带 stream:true: %s", body)
	}
	if !strings.Contains(body, `"stream_options":{"include_usage":true}`) {
		t.Fatalf("请求体应带 stream_options.include_usage: %s", body)
	}
	if !strings.Contains(body, `"model":"glm-5.4"`) {
		t.Fatalf("请求体应带模型名: %s", body)
	}
	if cap.auth != "Bearer "+testAPIKey {
		t.Fatalf("Authorization 头不对: %q", cap.auth)
	}
}

// ---- 2. 带推理的流（reasoning_content 与 reasoning 兼容） ----

func TestChatStreamReasoning(t *testing.T) {
	shortenDelays(t)
	out := sseBody(
		`{"choices":[{"index":0,"delta":{"reasoning_content":"先想"}}]}`,
		`{"choices":[{"index":0,"delta":{"reasoning_content":"一步"}}]}`,
		`{"choices":[{"index":0,"delta":{"reasoning":"，再补一句"}}]}`,
		`{"choices":[{"index":0,"delta":{"content":"答案"},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":6,"total_tokens":14}}`,
	)
	ep, _ := newStreamServer(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "想一下"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit); err != nil {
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
	if reasoning.String() != "先想一步，再补一句" {
		t.Fatalf("推理增量不对: %q", reasoning.String())
	}
	if content.String() != "答案" {
		t.Fatalf("正文增量不对: %q", content.String())
	}
}

// ---- 3. 参数分片的工具调用 ----

func TestChatStreamToolCallFragmented(t *testing.T) {
	shortenDelays(t)
	out := sseBody(
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"北京\"}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":9,"total_tokens":29}}`,
	)
	ep, _ := newStreamServer(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "天气"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit); err != nil {
		t.Fatal(err)
	}
	var completes []llmtypes.StreamEvent
	for _, e := range rec.events {
		if e.Type == llmtypes.EventToolCallComplete {
			completes = append(completes, e)
		}
	}
	if len(completes) != 1 {
		t.Fatalf("应有 1 个 tool_call_complete，得到 %d", len(completes))
	}
	tc := completes[0].ToolCall
	if completes[0].ToolIndex != 0 || tc.ID != "call_1" || tc.Name != "get_weather" || tc.Arguments != `{"city":"北京"}` {
		t.Fatalf("工具调用拼接不对: %+v", tc)
	}
	if rec.last().FinishReason != llmtypes.FinishToolCalls {
		t.Fatalf("结束原因应为 tool_calls，得到 %s", rec.last().FinishReason)
	}
}

// TestNextRoundCarriesReasoning 带工具的下一轮请求里，assistant 消息
// 必须原样带回 reasoning_content，否则部分厂商拒绝。
func TestNextRoundCarriesReasoning(t *testing.T) {
	msgs := []llmtypes.Message{
		{Role: llmtypes.RoleUser, Content: "天气"},
		{Role: llmtypes.RoleAssistant, Reasoning: "思考过程", ToolCalls: []llmtypes.ToolCall{{ID: "call_1", Name: "get_weather", Arguments: `{"city":"北京"}`}}},
		{Role: llmtypes.RoleTool, ToolCallID: "call_1", Content: "晴"},
	}
	wire := toWireMessages(msgs)
	if len(wire) != 3 {
		t.Fatalf("应序列化 3 条消息，得到 %d", len(wire))
	}
	asst := wire[1]
	if asst.ReasoningContent != "思考过程" {
		t.Fatalf("assistant 消息必须带回 reasoning_content，得到 %q", asst.ReasoningContent)
	}
	if len(asst.ToolCalls) != 1 || asst.ToolCalls[0].ID != "call_1" || asst.ToolCalls[0].Function.Name != "get_weather" ||
		asst.ToolCalls[0].Function.Arguments != `{"city":"北京"}` || asst.ToolCalls[0].Type != "function" {
		t.Fatalf("assistant 工具调用序列化不对: %+v", asst.ToolCalls)
	}
	tool := wire[2]
	if tool.ToolCallID != "call_1" || tool.Content != "晴" {
		t.Fatalf("tool 消息序列化不对: %+v", tool)
	}
}

// ---- 4. 只有用量的收尾块（choices 为空数组） ----

func TestChatStreamUsageOnlyTailChunk(t *testing.T) {
	shortenDelays(t)
	out := sseBody(
		`{"choices":[{"index":0,"delta":{"content":"好"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9,"prompt_tokens_details":{"cached_tokens":1},"completion_tokens_details":{"reasoning_tokens":1}}}`,
	)
	ep, _ := newStreamServer(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	usage, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err != nil {
		t.Fatalf("只有用量的收尾块不应报错: %v", err)
	}
	if usage == nil || usage.InputTokens != 7 || usage.OutputTokens != 2 || usage.CachedTokens != 1 || usage.ReasoningTokens != 1 {
		t.Fatalf("收尾块用量应被采用: %+v", usage)
	}
	found := false
	for _, e := range rec.events {
		if e.Type == llmtypes.EventUsage && e.Usage != nil && e.Usage.TotalTokens == 9 {
			found = true
		}
	}
	if !found {
		t.Fatal("应发出用量事件")
	}
}

// ---- 5. 流中途出错：不重试，错误事件上报 ----

func TestChatStreamMidStreamError(t *testing.T) {
	shortenDelays(t)
	out := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"前半\"}}]}\n\n" +
		"data: {\"error\":{\"message\":\"上下文超长\",\"code\":1001}}\n\n"
	ep, cap := newStreamServer(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	usage, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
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
	// 流内错误事件透出中文前缀 + 脱敏后的上游原文（余额不足等要对得上号）
	if len(errEvents) != 1 || errEvents[0].Error == nil ||
		!strings.HasPrefix(errEvents[0].Error.Message, "模型服务返回错误：") {
		t.Fatalf("应有一个错误事件且带「模型服务返回错误：」前缀: %+v", errEvents)
	}
	// 上游原文（脱敏后）现在透出给用户，错误细节里也保留原文供排查
	if !strings.Contains(func() string {
		b, _ := json.Marshal(errEvents)
		return string(b)
	}(), "上下文超长") {
		t.Fatal("脱敏后的上游原文应出现在错误事件里")
	}
	if strings.Contains(func() string {
		b, _ := json.Marshal(errEvents)
		return string(b)
	}(), testAPIKey) {
		t.Fatal("外发事件里不得出现密钥")
	}
	if be := errs.From(err); !strings.Contains(be.Detail(), "上下文超长") {
		t.Fatalf("上游原文应进错误细节（只落日志）: %v", be)
	}
	be := errs.From(err)
	if be.HTTP != http.StatusBadGateway {
		t.Fatalf("上游错误应映射为 502 业务错误，得到 %d", be.HTTP)
	}
}

// ---- 6. [DONE] 正常收尾 ----

func TestChatStreamDoneTerminates(t *testing.T) {
	shortenDelays(t)
	out := sseBody(`{"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`)
	ep, _ := newStreamServer(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit); err != nil {
		t.Fatalf("[DONE] 应正常收尾: %v", err)
	}
	if got := rec.last().Type; got != llmtypes.EventFinish {
		t.Fatalf("最后一个事件应是 finish，得到 %s", got)
	}
}

// ---- 7. 多行 data（一个事件的 JSON 分成两个 data: 行） ----

func TestChatStreamMultiLineData(t *testing.T) {
	shortenDelays(t)
	raw := "data: {\"choices\":[{\"index\":0,\n" +
		"data: \"delta\":{\"content\":\"跨行\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	ep, _ := newStreamServer(t, raw)
	ad, _ := New(ep)
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit); err != nil {
		t.Fatalf("多行 data 应拼接解析: %v", err)
	}
	var content strings.Builder
	for _, e := range rec.events {
		if e.Type == llmtypes.EventContentDelta {
			content.WriteString(e.ContentDelta)
		}
	}
	if content.String() != "跨行" {
		t.Fatalf("多行 data 应还原为一个数据块: %q", content.String())
	}
}

// ---- 8. 非流式对话 ----

func TestChatNonStream(t *testing.T) {
	shortenDelays(t)
	out := `{"model":"glm-5.4","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"答案","reasoning_content":"思路","tool_calls":[{"id":"call_9","type":"function","function":{"name":"f","arguments":"{}"}}]}}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`
	ep, cap := newStreamServer(t, out)
	ad, err := New(ep)
	if err != nil {
		t.Fatal(err)
	}
	msg, usage, err := ad.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "问"}},
		llmtypes.RequestOptions{Model: "glm-5.4"})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "答案" || msg.Reasoning != "思路" {
		t.Fatalf("消息映射不对: %+v", msg)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "call_9" || msg.ToolCalls[0].Name != "f" {
		t.Fatalf("工具调用映射不对: %+v", msg.ToolCalls)
	}
	if usage == nil || usage.TotalTokens != 7 {
		t.Fatalf("用量映射不对: %+v", usage)
	}
	body := cap.bodyStr()
	if strings.Contains(body, `"stream"`) {
		t.Fatalf("非流式请求不应带 stream 字段: %s", body)
	}
}

// ---- 9. 向量 ----

func TestEmbed(t *testing.T) {
	shortenDelays(t)
	out := `{"data":[{"index":1,"embedding":[0.5,0.25]},{"index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":5,"completion_tokens":0,"total_tokens":5}}`
	ep, cap := newStreamServer(t, out)
	ad, _ := New(ep)
	embedder, ok := ad.(Embedder)
	if !ok {
		t.Fatal("openai_compatible 适配器应实现 Embedder")
	}
	vecs, usage, err := embedder.Embed(context.Background(), "emb-1", []string{"甲", "乙"})
	if err != nil {
		t.Fatal(err)
	}
	// 上游乱序返回，按 index 恢复输入顺序
	if len(vecs) != 2 || vecs[0][0] != 0.1 || vecs[0][1] != 0.2 || vecs[1][0] != 0.5 {
		t.Fatalf("向量顺序或数值不对: %v", vecs)
	}
	if usage == nil || usage.TotalTokens != 5 {
		t.Fatalf("向量用量不对: %+v", usage)
	}
	var req struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}
	if err := json.Unmarshal([]byte(cap.bodyStr()), &req); err != nil {
		t.Fatal(err)
	}
	if req.Model != "emb-1" || len(req.Input) != 2 || req.Input[0] != "甲" {
		t.Fatalf("向量请求体不对: %+v", req)
	}
}

// ---- 10. 重排序 ----

func TestRerank(t *testing.T) {
	shortenDelays(t)
	out := `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.4}],"usage":{"prompt_tokens":30,"completion_tokens":0,"total_tokens":30}}`
	ep, cap := newStreamServer(t, out)
	ad, _ := New(ep)
	reranker, ok := ad.(Reranker)
	if !ok {
		t.Fatal("openai_compatible 适配器应实现 Reranker")
	}
	docs, err := reranker.Rerank(context.Background(), "rerank-1", "查询", []string{"文档A", "文档B"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	// 按相关度从高到低
	if len(docs) != 2 || docs[0].Index != 1 || docs[0].Score != 0.9 || docs[0].Document != "文档B" ||
		docs[1].Index != 0 || docs[1].Score != 0.4 {
		t.Fatalf("重排序结果不对: %+v", docs)
	}
	var req struct {
		Model     string   `json:"model"`
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
		TopN      int      `json:"top_n"`
	}
	if err := json.Unmarshal([]byte(cap.bodyStr()), &req); err != nil {
		t.Fatal(err)
	}
	if req.Model != "rerank-1" || req.Query != "查询" || req.TopN != 2 || len(req.Documents) != 2 {
		t.Fatalf("重排序请求体不对: %+v", req)
	}
}

// ---- 11. 带重试的上游 503 ----

func TestRetryOn503(t *testing.T) {
	shortenDelays(t)
	streamOut := sseBody(`{"choices":[{"index":0,"delta":{"content":"恢复了"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	cap := &captureRequest{output: streamOut}
	st := &statusServer{statuses: []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable}}
	// 前两次回 503，第三次转发给 200 上游
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if st.hits < 2 {
			st.ServeHTTP(w, r)
			return
		}
		cap.ServeHTTP(w, r)
	}))
	defer ts.Close()

	ad, _ := New(Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: testAPIKey})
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

// TestRetryExhausted 连续 503 超过重试上限应返回业务错误（最多 2 次重试）。
func TestRetryExhausted(t *testing.T) {
	shortenDelays(t)
	ep, st := newStatusServer(t,
		http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusServiceUnavailable,
		http.StatusServiceUnavailable, http.StatusServiceUnavailable)
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err == nil {
		t.Fatal("重试耗尽应返回错误")
	}
	if st.hits != 3 {
		t.Fatalf("最多重试 2 次（共 3 次请求），实际 %d 次", st.hits)
	}
	be := errs.From(err)
	if be.HTTP != http.StatusBadGateway || be.UserMsg == "" {
		t.Fatalf("应映射为业务错误: %v", err)
	}
}

// ---- 12. 密钥错误（401）：不重试，中文提示不泄密钥 ----

func TestAuthErrorNoRetry(t *testing.T) {
	shortenDelays(t)
	ep, st := newStatusServer(t, http.StatusUnauthorized, http.StatusUnauthorized)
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
	// 上游错误透传：状态码进对外说明；401 无响应体时原文为占位说明
	if be.UserMsg == "" || !strings.Contains(be.UserMsg, "模型服务返回 401") {
		t.Fatalf("用户提示应带上游状态码: %q", be.UserMsg)
	}
	if strings.Contains(be.UserMsg, testAPIKey) || strings.Contains(fmt.Sprintf("%v", err), testAPIKey) {
		t.Fatal("错误信息里不得出现密钥")
	}
}

// ---- 13. 429 带 Retry-After：尊重后重试成功 ----

func TestRetryAfterHeader(t *testing.T) {
	shortenDelays(t)
	hits := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		if hits == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sseBody(`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)))
	}))
	defer ts.Close()
	ad, _ := New(Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: testAPIKey})
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit); err != nil {
		t.Fatalf("429 后应重试成功: %v", err)
	}
	if hits != 2 {
		t.Fatalf("应请求 2 次，实际 %d 次", hits)
	}
}

// ---- 14. 400 提到 stream_options：去掉该字段降级重试一次 ----

func TestStreamOptionsFallback(t *testing.T) {
	shortenDelays(t)
	var bodies []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(buf))
		if len(bodies) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unknown request param: stream_options is not supported","code":"invalid_request_error"}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sseBody(`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)))
	}))
	defer ts.Close()
	ad, _ := New(Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: testAPIKey})
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit); err != nil {
		t.Fatalf("降级重试应成功: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("应请求 2 次，实际 %d 次", len(bodies))
	}
	if !strings.Contains(bodies[0], `"stream_options"`) {
		t.Fatalf("第一次请求应带 stream_options: %s", bodies[0])
	}
	if strings.Contains(bodies[1], `"stream_options"`) {
		t.Fatalf("降级后的请求不应带 stream_options: %s", bodies[1])
	}
	if !strings.Contains(bodies[1], `"stream":true`) {
		t.Fatalf("降级后的请求仍是流式: %s", bodies[1])
	}
}

// TestOther400NoFallback 其他 400 不触发降级，直接报错。
func TestOther400NoFallback(t *testing.T) {
	shortenDelays(t)
	ep, st := newStatusServer(t, http.StatusBadRequest)
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err == nil {
		t.Fatal("普通 400 应返回错误")
	}
	if st.hits != 1 {
		t.Fatalf("普通 400 不应重试，实际请求 %d 次", st.hits)
	}
}

// ---- 15. 不支持的渠道类型与非法地址 ----

func TestUnsupportedTypes(t *testing.T) {
	// anthropic/gemini 已有对话适配器；deepseek_tools 的能力网关由独立切片提供
	for _, typ := range []string{TypeDeepseekTools, "unknown"} {
		ad, err := New(Endpoint{Type: typ, BaseURL: "https://example.com/v1", APIKey: testAPIKey})
		if err == nil || ad != nil {
			t.Fatalf("类型 %s 应返回明确错误", typ)
		}
		if be := errs.From(err); be.UserMsg == "" {
			t.Fatalf("类型 %s 的错误应有中文提示", typ)
		}
	}
}

func TestNewRequiresHTTPBaseURL(t *testing.T) {
	if _, err := New(Endpoint{Type: TypeOpenAICompatible, BaseURL: "ftp://x", APIKey: testAPIKey}); err == nil {
		t.Fatal("非 http(s) 地址应报错")
	}
}

// ---- 16. 观察者 ----

type fakeObserver struct{ records []CallRecord }

func (f *fakeObserver) OnCall(_ context.Context, rec CallRecord) {
	f.records = append(f.records, rec)
}

func TestObserverRecordsCalls(t *testing.T) {
	shortenDelays(t)
	obs := &fakeObserver{}
	streamOut := sseBody(`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`)
	// 假上游刻意慢一点：Windows 的时钟精度较粗，调用瞬间结束时量到的耗时会是 0，
	// 而这里要断言的正是「耗时被记录下来」
	cr := &captureRequest{output: streamOut}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Millisecond)
		cr.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	ep := Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: testAPIKey}
	ad, err := NewWithObserver(ep, obs)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	if _, err := ad.ChatStream(context.Background(), []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "glm"}, rec.emit); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ad.Chat(context.Background(), []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "glm"}); err == nil {
		// 假上游只回 SSE，非流式解析会失败；这里只关心是否记录
		t.Log("非流式对话按预期解析失败")
	}
	if len(obs.records) < 2 {
		t.Fatalf("应至少记录 2 次调用，实际 %d 次", len(obs.records))
	}
	first := obs.records[0]
	if first.Kind != KindChat || first.Model != "glm" || !first.Success || first.Usage == nil || first.Usage.TotalTokens != 5 {
		t.Fatalf("成功记录不对: %+v", first)
	}
	if first.Duration <= 0 {
		t.Fatal("应记录耗时")
	}
	if obs.records[1].Success {
		t.Fatal("第二次调用（非流式解析失败）应记录为失败")
	}
	if obs.records[1].ErrKind != ErrKindUpstream {
		t.Fatalf("失败类别应为 upstream，得到 %s", obs.records[1].ErrKind)
	}
}

func TestObserverRecordsFailureKind(t *testing.T) {
	shortenDelays(t)
	obs := &fakeObserver{}
	ep, _ := newStatusServer(t, http.StatusUnauthorized, http.StatusUnauthorized)
	ad, _ := NewWithObserver(ep, obs)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(), []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "glm"}, rec.emit)
	if err == nil {
		t.Fatal("应失败")
	}
	if len(obs.records) != 1 {
		t.Fatalf("应记录 1 次失败调用，实际 %d 次", len(obs.records))
	}
	if obs.records[0].Success || obs.records[0].ErrKind != ErrKindAuth {
		t.Fatalf("失败记录应带类别 auth: %+v", obs.records[0])
	}
}

// ---- 17. 消息序列化：多模态内容块 ----

func TestWireMessageMultimodal(t *testing.T) {
	msgs := []llmtypes.Message{{
		Role: llmtypes.RoleUser,
		Blocks: []llmtypes.ContentBlock{
			{Type: llmtypes.BlockTypeText, Text: "看图"},
			{Type: llmtypes.BlockTypeImageURL, ImageURL: &llmtypes.ImageURL{URL: "https://x/img.png", Detail: "low"}},
		},
	}}
	wire := toWireMessages(msgs)
	if len(wire) != 1 {
		t.Fatal("应有一条消息")
	}
	b, err := json.Marshal(wire[0])
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Role    string           `json:"role"`
		Content []map[string]any `json:"content"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Role != "user" || len(out.Content) != 2 {
		t.Fatalf("多模态消息序列化不对: %s", b)
	}
	if out.Content[0]["type"] != "text" || out.Content[0]["text"] != "看图" {
		t.Fatalf("文本块不对: %v", out.Content[0])
	}
	img, ok := out.Content[1]["image_url"].(map[string]any)
	if !ok || out.Content[1]["type"] != "image_url" || img["url"] != "https://x/img.png" || img["detail"] != "low" {
		t.Fatalf("图片块不对: %v", out.Content[1])
	}
}
