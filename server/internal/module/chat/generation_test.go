package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- 测试装置：进程内挂载路由 + 脚本化假模型 ----

// sseFrame 是解析出来的一帧 SSE 事件。
type sseFrame struct {
	ID   uint64
	Name string
	Data json.RawMessage
}

// sseStream 封装一次流式响应的读取。
type sseStream struct {
	resp *http.Response
	rd   *bufio.Reader
}

func (s *sseStream) next(t *testing.T) (sseFrame, bool) {
	t.Helper()
	f := sseFrame{}
	var event string
	var data bytes.Buffer
	for {
		line, err := s.rd.ReadString('\n')
		if err != nil {
			return sseFrame{}, false
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if event == "" && data.Len() == 0 {
				continue
			}
			f.Name = event
			f.Data = json.RawMessage(data.String())
			return f, true
		case strings.HasPrefix(line, "id: "):
			fmt.Sscanf(line[4:], "%d", &f.ID)
		case strings.HasPrefix(line, "event: "):
			event = line[7:]
		case strings.HasPrefix(line, "data: "):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(line[6:])
		}
	}
}

// readUntil 读到指定事件名（含）为止，返回全部帧。
func (s *sseStream) readUntil(t *testing.T, names ...string) []sseFrame {
	t.Helper()
	var out []sseFrame
	for {
		f, ok := s.next(t)
		if !ok {
			return out
		}
		out = append(out, f)
		for _, n := range names {
			if f.Name == n {
				return out
			}
		}
	}
}

// streamHarness 是一次流式接口测试的完整装置。
type streamHarness struct {
	srv   *httptest.Server
	store *fakeStore
	model *fakeModel
	mq    *fakeMQ
	svc   *Service
}

func newStreamHarness(t *testing.T, model *fakeModel) *streamHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, ag, ch, fl, mq := defaultFakes()
	h := &streamHarness{store: st, model: model, mq: mq}
	h.svc = newTestService(st, ag, ch, fl, mq, nil)
	h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	engine := gin.New()
	api := engine.Group("/api/v1")
	handler := NewHandler(h.svc, streamStubVerifier{userID: testUserID}, zerolog.Nop())
	if err := handler.Mount(api); err != nil {
		t.Fatal(err)
	}
	h.srv = httptest.NewServer(engine)
	t.Cleanup(h.srv.Close)
	return h
}

// stubVerifier 永远通过，身份固定为测试用户。
type streamStubVerifier struct{ userID string }

func (v streamStubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: testID(4000)}, nil
}

// sendPOST 发送流式请求并返回响应与读取器；header 由调用方补充。
func (h *streamHarness) sendPOST(t *testing.T, path, body string, header map[string]string) (*http.Response, *sseStream) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer unit-test-token")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("流式请求失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("流式请求应 200，得到 %d", resp.StatusCode)
	}
	return resp, &sseStream{resp: resp, rd: bufio.NewReader(resp.Body)}
}

// postJSON 发普通 JSON 请求，返回解析后的 code。
func (h *streamHarness) postJSON(t *testing.T, method, path, body string) (int, int, string) {
	return h.postJSONWith(t, method, path, body, nil)
}

// postJSONWith 发普通 JSON 请求并可附带自定义请求头。
func (h *streamHarness) postJSONWith(t *testing.T, method, path, body string, header map[string]string) (int, int, string) {
	t.Helper()
	req, err := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-token")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var env struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&env)
	return resp.StatusCode, env.Code, env.Message
}

// createConv 直接建一个会话。
func (h *streamHarness) createConv(t *testing.T) string {
	t.Helper()
	svc := h.svc
	c, err := svc.Create(context.Background(), testUserID, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// ---- 假模型的几种脚本 ----
// （fakeModel 的挂起语义：先发完脚本事件再挂起，适合续传与断线场景）

// scriptNormal 是一次正常回答：两段正文后结束（正文即传入文本）。
func scriptNormal(text string) *fakeModel {
	m := &fakeModel{usage: llmTypesUsage(12, 34)}
	rs := []rune(text)
	if len(rs) == 0 {
		rs = []rune("你好")
	}
	half := len(rs) / 2
	if half == 0 {
		half = 1
	}
	m.script = [][]llmtypes.StreamEvent{{
		llmtypes.MessageStart("fake-chat-model"),
		llmtypes.ContentDelta(string(rs[:half])),
		llmtypes.ContentDelta(string(rs[half:])),
		llmtypes.FinishEvent(llmtypes.FinishStop, nil),
	}}
	return m
}

// ---- 正常回答：事件顺序与字段 ----

func TestStreamNormalAnswer(t *testing.T) {
	model := scriptNormal("你好")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"打个招呼"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	// 恰好一个 message.start，且在第一帧
	if len(frames) < 3 {
		t.Fatalf("事件数量不对: %d", len(frames))
	}
	if frames[0].Name != "message.start" {
		t.Fatalf("第一帧应是 message.start: %+v", frames[0])
	}
	startCount := 0
	usageCount := 0
	doneCount := 0
	for _, f := range frames {
		switch f.Name {
		case "message.start":
			startCount++
		case "usage":
			usageCount++
		case "message.done":
			doneCount++
		}
	}
	// 逐轮用量事件只对无头任务运行开启：交互式流保持恰好一个累计 usage
	// 事件，start / done 各一次不变
	if startCount != 1 || usageCount != 1 || doneCount != 1 {
		t.Fatalf("事件计数不对: start=%d usage=%d done=%d", startCount, usageCount, doneCount)
	}
	if frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("message.done 应是最后一帧: %+v", frames[len(frames)-1])
	}

	// message.start 的字段：助手消息 ID + 模型
	var startData struct {
		MessageID string `json:"message_id"`
		Model     string `json:"model"`
	}
	if err := json.Unmarshal(frames[0].Data, &startData); err != nil {
		t.Fatalf("message.start 解析失败: %v", err)
	}
	if startData.Model != "fake-chat-model" {
		t.Fatalf("model 字段不对: %q", startData.Model)
	}

	// 正文增量映射到 message.delta {delta}
	var sawDelta bool
	for _, f := range frames {
		if f.Name == "message.delta" {
			var d struct {
				Delta string `json:"delta"`
			}
			_ = json.Unmarshal(f.Data, &d)
			sawDelta = true
		}
	}
	if !sawDelta {
		t.Fatal("应有 message.delta 事件")
	}

	// usage 字段
	var usageData struct {
		InputTokens  int     `json:"input_tokens"`
		OutputTokens int     `json:"output_tokens"`
		Cost         *string `json:"cost"`
	}
	for _, f := range frames {
		if f.Name == "usage" {
			if err := json.Unmarshal(f.Data, &usageData); err != nil {
				t.Fatalf("usage 解析失败: %v", err)
			}
		}
	}
	if usageData.InputTokens != 12 || usageData.OutputTokens != 34 || usageData.Cost != nil {
		t.Fatalf("usage 数据不对: %+v", usageData)
	}

	// message.done 字段
	var doneData struct {
		MessageID    string `json:"message_id"`
		FinishReason string `json:"finish_reason"`
	}
	if err := json.Unmarshal(frames[len(frames)-1].Data, &doneData); err != nil {
		t.Fatal(err)
	}
	if doneData.FinishReason != "stop" || doneData.MessageID != startData.MessageID {
		t.Fatalf("message.done 不对: %+v", doneData)
	}

	// 落库：状态 completed、正文、用量
	waitFor(t, time.Second, func() bool {
		m := h.store.msg(startData.MessageID)
		return m != nil && m.Status == StatusCompleted
	})
	m := h.store.msg(startData.MessageID)
	if m.Content != "你好" {
		t.Fatalf("正文不对: %q", m.Content)
	}
	if m.Usage == nil || m.Usage.InputTokens != 12 || m.Usage.OutputTokens != 34 {
		t.Fatalf("用量没落库: %+v", m.Usage)
	}
	if m.FinishReason != "stop" {
		t.Fatalf("结束原因没落库: %q", m.FinishReason)
	}
	// 用户消息与助手消息都进同步通道（进程内 hub），这里只断言事件 ID 递增
	for i := 1; i < len(frames); i++ {
		if frames[i].ID <= frames[i-1].ID {
			t.Fatalf("事件 ID 应递增: %v", frames)
		}
	}
}

// ---- 带推理的回答 ----

func TestStreamReasoningAnswer(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(5, 9)}
	model.script = [][]llmtypes.StreamEvent{{
		llmtypes.ReasoningDelta("想一想"),
		llmtypes.ContentDelta("答"),
	}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"问题"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	var sawThinking bool
	for _, f := range frames {
		if f.Name == "thinking.delta" {
			var d struct {
				Delta string `json:"delta"`
			}
			if err := json.Unmarshal(f.Data, &d); err != nil || d.Delta != "想一想" {
				t.Fatalf("thinking.delta 不对: %s %v", f.Data, err)
			}
			sawThinking = true
		}
	}
	if !sawThinking {
		t.Fatal("应有 thinking.delta 事件")
	}
	waitFor(t, time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.ReasoningContent == "想一想" && m.Content == "答"
	})
}

// ---- 一轮工具调用 ----

func TestStreamToolCallRound(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(20, 10)}
	model.script = [][]llmtypes.StreamEvent{
		{ // 第一轮：要求调用计算器
			llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"expression":"1+2"}`}),
		},
		{ // 第二轮：给出最终回答
			llmtypes.ContentDelta("等于 3"),
			llmtypes.FinishEvent(llmtypes.FinishStop, nil),
		},
	}
	ag := defaultAgentsWithTools("calculator")
	h := newStreamHarnessWithAgents(t, model, ag)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"1+2 等于几"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	startCount, callCount, resultCount := 0, 0, 0
	for _, f := range frames {
		switch f.Name {
		case "message.start":
			startCount++
		case "tool.call":
			callCount++
			var d struct {
				CallID    string          `json:"call_id"`
				ToolName  string          `json:"tool_name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(f.Data, &d); err != nil {
				t.Fatalf("tool.call 解析失败: %v", err)
			}
			if d.CallID != "call-1" || d.ToolName != "calculator" {
				t.Fatalf("tool.call 字段不对: %+v", d)
			}
		case "tool.result":
			resultCount++
			var d struct {
				CallID  string `json:"call_id"`
				Success bool   `json:"success"`
				Summary string `json:"summary"`
			}
			if err := json.Unmarshal(f.Data, &d); err != nil {
				t.Fatalf("tool.result 解析失败: %v", err)
			}
			if !d.Success || d.CallID != "call-1" {
				t.Fatalf("tool.result 不对: %+v", d)
			}
		}
	}
	if startCount != 1 {
		t.Fatalf("message.start 应只有一个: %d", startCount)
	}
	if callCount != 1 || resultCount != 1 {
		t.Fatalf("tool.call 与 tool.result 应成对: %d/%d", callCount, resultCount)
	}
	// 工具调用记录落库
	waitFor(t, time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusCompleted && len(m.ToolCalls) == 1 && m.ToolCalls[0].ToolName == "calculator"
	})
}

// defaultAgentsWithTools 构造启用指定工具的假智能体。
func defaultAgentsWithTools(tools ...string) *fakeAgents {
	return &fakeAgents{
		profile: AgentProfile{
			ID: testAgentID, Name: "工具助手", SystemPrompt: "你是测试助手。",
			Temperature: 0.5, TopP: 0.9, MaxOutputTokens: 512,
			EnabledTools: tools,
		},
		brief: AgentBriefDTO{ID: testAgentID, Name: "工具助手"},
	}
}

// newStreamHarnessWithAgents 用指定智能体装配流式测试环境。
func newStreamHarnessWithAgents(t *testing.T, model *fakeModel, ag *fakeAgents) *streamHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, _, ch, fl, mq := defaultFakes()
	h := &streamHarness{store: st, model: model, mq: mq}
	h.svc = newTestService(st, ag, ch, fl, mq, nil)
	h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }
	engine := gin.New()
	handler := NewHandler(h.svc, streamStubVerifier{userID: testUserID}, zerolog.Nop())
	if err := handler.Mount(engine.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	h.srv = httptest.NewServer(engine)
	t.Cleanup(h.srv.Close)
	return h
}

// ---- 中途停止 ----

func TestStreamStopGeneration(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(4, 2), block: true, release: make(chan struct{})}
	// 先发一段增量再挂起：停止后这段已生成的内容要落库
	model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("停前的部分内容")}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"长回答"}`, nil)
	defer resp.Body.Close()
	// 读到第一段增量后再停止：确保模型已产出部分内容
	frames := stream.readUntil(t, "message.delta")
	if len(frames) == 0 || frames[0].Name != "message.start" {
		t.Fatal("应先收到 message.start")
	}
	var sawDelta bool
	for _, f := range frames {
		if f.Name == "message.delta" {
			sawDelta = true
		}
	}
	if !sawDelta {
		t.Fatal("停止前应收到至少一段增量")
	}
	asstID := func() string {
		var d struct {
			MessageID string `json:"message_id"`
		}
		_ = json.Unmarshal(frames[0].Data, &d)
		return d.MessageID
	}()

	// 停止：模型还挂着。不能 close(release)——运行器在独立 goroutine 里把
	// 停止信号转成运行 ctx 的取消，与放行存在调度竞争，放行先到时假模型会
	// 按正常结束返回，结束原因落成 stop 而非 cancelled；挂起的假模型只由
	// 取消唤醒并返回 ctx.Err()
	if code, _, _ := h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/stop", `{}`); code != http.StatusOK {
		t.Fatalf("停止应 200，得到 %d", code)
	}

	all := stream.readUntil(t, "message.done")
	done := all[len(all)-1]
	if done.Name != "message.done" {
		t.Fatalf("停止后应以 message.done 收尾: %+v", done)
	}
	var d struct {
		FinishReason string `json:"finish_reason"`
	}
	if err := json.Unmarshal(done.Data, &d); err != nil || d.FinishReason != "cancelled" {
		t.Fatalf("停止的结束原因应是 cancelled: %s", done.Data)
	}
	waitFor(t, time.Second, func() bool {
		m := h.store.msg(asstID)
		return m != nil && m.Status == StatusStopped
	})
	if h.store.msg(asstID).FinishReason != "cancelled" {
		t.Fatalf("停止的结束原因没落库: %q", h.store.msg(asstID).FinishReason)
	}
	// 停止前已生成的内容落库
	if got := h.store.msg(asstID).Content; got != "停前的部分内容" {
		t.Fatalf("停止后已有内容应落库，得到 %q", got)
	}
}

// ---- 并发发送 409 ----

func TestStreamConcurrentSend409(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(1, 1), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{{}}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"第一个"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.start")

	// 第二个并发发送 → 409 JSON（流式端点必须带 Accept 头才进业务校验）
	code, biz, msg := h.postJSONWith(t, http.MethodPost, "/api/v1/conversations/"+conv+"/messages", `{"content":"第二个"}`, map[string]string{"Accept": "text/event-stream"})
	if code != http.StatusConflict || biz != errGenerating.Code {
		t.Fatalf("并发第二个应 409/%d，得到 %d/%d", errGenerating.Code, code, biz)
	}
	if msg != errGenerating.UserMsg {
		t.Fatalf("提示语不对: %q", msg)
	}
	// 停止释放
	_, _, _ = h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/stop", `{}`)
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()
}

// ---- 模型出错 ----

func TestStreamModelError(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(1, 1), err: context.DeadlineExceeded}
	model.script = [][]llmtypes.StreamEvent{{{}}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"会失败"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "error")
	var last sseFrame
	if len(frames) > 0 {
		last = frames[len(frames)-1]
	}
	if last.Name != "error" {
		t.Fatalf("应以 error 事件收尾: %+v", frames)
	}
	var d struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(last.Data, &d); err != nil || d.Code == 0 || d.Message == "" {
		t.Fatalf("error 事件字段不对: %s", last.Data)
	}
	waitFor(t, time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusFailed && m.ErrorMessage != nil
	})
}

// ---- 断线续传 ----

func TestStreamResumeWithLastEventID(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(6, 7), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{
		llmtypes.ContentDelta("第一段"),
	}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	// 第一次连接：读到 message.start + 第一段 delta 后断开
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"续传测试"}`, nil)
	first := stream.readUntil(t, "message.delta")
	if len(first) < 2 {
		t.Fatalf("首连事件太少: %+v", first)
	}
	lastID := first[len(first)-1].ID
	resp.Body.Close() // 客户端断开

	// 带上最后的事件 ID 重连（请求体可省略）
	resp2, stream2 := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", "", map[string]string{"Last-Event-ID": fmt.Sprintf("%d", lastID)})
	defer resp2.Body.Close()
	// 放行模型，让生成继续走完
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()
	replayed := stream2.readUntil(t, "message.done")

	// 补发的事件不重复：所有 ID > lastID 且无重复；且没有重新生成
	seen := map[uint64]bool{}
	for _, f := range replayed {
		if f.ID <= lastID {
			t.Fatalf("补发了已收到的事件: %+v", f)
		}
		if seen[f.ID] {
			t.Fatalf("补发事件重复: %+v", f)
		}
		seen[f.ID] = true
		if f.Name == "message.start" {
			t.Fatal("续传不应重新发 message.start")
		}
	}
	if replayed[len(replayed)-1].Name != "message.done" {
		t.Fatalf("续传应以 message.done 结束: %+v", replayed[len(replayed)-1])
	}
	// 模型只被调用过一次（断线不触发重新生成）
	waitFor(t, time.Second, func() bool { return model.calls.Load() == 1 })
}

// ---- 重新生成产生兄弟消息 ----

func TestRegenerateCreatesSibling(t *testing.T) {
	model := scriptNormal("重新生成的回答")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	ctx := context.Background()

	// 预置一轮历史：u1 → a1
	u1 := Message{ID: testID(3100), ConversationID: conv, Role: RoleUser, Content: "第一问", UserID: testUserID, Status: StatusCompleted}
	a1 := Message{ID: testID(3101), ConversationID: conv, Role: RoleAssistant, Content: "第一答", UserID: testUserID, Status: StatusCompleted, ParentMessageID: strPtr(u1.ID)}
	_ = h.store.InsertMessage(ctx, &u1)
	_ = h.store.InsertMessage(ctx, &a1)

	resp, stream := h.sendPOST(t, fmt.Sprintf("/api/v1/conversations/%s/messages/%s/regenerate", conv, a1.ID), "", nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")
	if len(frames) == 0 || frames[0].Name != "message.start" {
		t.Fatal("重新生成应以 message.start 开始")
	}
	var sd struct {
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(frames[0].Data, &sd)
	// 新消息是 a1 的兄弟节点：parent 相同（都是 u1）
	newMsg := h.store.msg(sd.MessageID)
	waitFor(t, time.Second, func() bool {
		return h.store.msg(sd.MessageID) != nil && h.store.msg(sd.MessageID).Status == StatusCompleted
	})
	newMsg = h.store.msg(sd.MessageID)
	if newMsg == nil {
		t.Fatal("新助手消息没落库")
	}
	if newMsg.ParentMessageID == nil || *newMsg.ParentMessageID != u1.ID {
		t.Fatalf("新消息应为 u1 的兄弟节点: %+v", newMsg.ParentMessageID)
	}
	if newMsg.ID == a1.ID {
		t.Fatal("新消息不应复用原消息 ID")
	}
	// 上下文回溯到父消息为止：不包含 a1 的旧内容
	seen := model.lastSeenMsgs()
	for _, m := range seen {
		if m.Role == llmRoleAssistant() && m.Content == "第一答" {
			t.Fatal("重新生成的上下文不应包含旧回答")
		}
	}
}

// ---- 客户端断开后后台继续落库 ----

func TestStreamBackgroundAfterDisconnect(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(3, 3), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{
		llmtypes.ContentDelta("断线后的完整回答"),
	}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/api/v1/conversations/"+conv+"/messages", strings.NewReader(`{"content":"断了也没关系"}`))
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer unit-test-token")
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rd := bufio.NewReader(resp.Body)
	line, _ := rd.ReadString('\n')
	_ = line
	// 直接断开（还没读完事件）
	resp.Body.Close()

	// 放行模型：后台应继续生成并落库
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()

	waitFor(t, 3*time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusCompleted && m.Content == "断线后的完整回答"
	})
	// 会话锁应已释放：再次发送可以成功
	model2 := scriptNormal("再来一次")
	h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model2, nil }
	resp2, stream2 := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"再问一次"}`, nil)
	defer resp2.Body.Close()
	if frames := stream2.readUntil(t, "message.start"); len(frames) == 0 || frames[0].Name != "message.start" {
		t.Fatal("断线后台完成后应能再次生成")
	}
}

// ---- 开流前的校验错误走普通 JSON ----

func TestStreamPreStreamValidation(t *testing.T) {
	model := scriptNormal("x")
	h := newStreamHarness(t, model)

	// Accept 头缺失 → 400
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/api/v1/conversations/00000000-0000-7000-8000-00000000000f/messages", strings.NewReader(`{"content":"x"}`))
	req.Header.Set("Authorization", "Bearer unit-test-token")
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺 Accept 头应 400，得到 %d", resp.StatusCode)
	}

	// 会话不存在 → 404（JSON）
	code, biz, _ := h.postJSONWith(t, http.MethodPost, "/api/v1/conversations/00000000-0000-7000-8000-00000000000f/messages", `{"content":"x"}`, map[string]string{"Accept": "text/event-stream"})
	_ = biz
	if code != http.StatusNotFound {
		t.Fatalf("会话不存在应 404，得到 %d", code)
	}
}

// ---- 渠道未配置的明确业务错误 ----

func TestStreamNoChatChannel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, ag, ch, fl, mq := defaultFakes()
	ch.resolveOK = false
	model := scriptNormal("x")
	h := &streamHarness{store: st, model: model, mq: mq}
	h.svc = newTestService(st, ag, ch, fl, mq, nil)
	h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }
	engine := gin.New()
	handler := NewHandler(h.svc, streamStubVerifier{userID: testUserID}, zerolog.Nop())
	_ = handler.Mount(engine.Group("/api/v1"))
	h.srv = httptest.NewServer(engine)
	t.Cleanup(h.srv.Close)
	conv := h.createConv(t)

	code, biz, msg := h.postJSONWith(t, http.MethodPost, "/api/v1/conversations/"+conv+"/messages", `{"content":"x"}`, map[string]string{"Accept": "text/event-stream"})
	if code != http.StatusUnprocessableEntity || biz != errNoChatChannel.Code {
		t.Fatalf("无渠道应 422/%d，得到 %d/%d", errNoChatChannel.Code, code, biz)
	}
	if msg != errNoChatChannel.UserMsg {
		t.Fatalf("提示应引导用户去设置渠道: %q", msg)
	}
}

// ---- 契约里 Accept 头缺失的停止接口幂等 ----

func TestStopIdempotentWhenNoGeneration(t *testing.T) {
	model := scriptNormal("x")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	code, _, _ := h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/stop", `{}`)
	if code != http.StatusOK {
		t.Fatalf("无生成时停止应幂等 200，得到 %d", code)
	}
	// 他人会话 404
	code, _, _ = h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+testID(7000)+"/stop", `{}`)
	if code != http.StatusNotFound {
		t.Fatalf("他人会话停止应 404，得到 %d", code)
	}
}

// ---- 正在生成的会话不可删除 ----

func TestDeleteConflictWhileGenerating(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(1, 1), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{{}}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"x"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.start")

	code, biz, _ := h.postJSON(t, http.MethodDelete, "/api/v1/conversations/"+conv, "")
	if code != http.StatusConflict || biz != errGenerating.Code {
		t.Fatalf("生成中删除应 409/%d，得到 %d/%d", errGenerating.Code, code, biz)
	}
	_, _, _ = h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/stop", `{}`)
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()
}
