package agentkit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- 脚本化假模型：按轮次返回预设的流式事件，不连任何真实服务 ----

// fakeRound 是假模型一轮的脚本：一个流式函数。
type fakeRound struct {
	stream func(ctx context.Context, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error)
}

// fakeCall 记录一次模型调用的入参，供断言使用。
type fakeCall struct {
	msgs []llmtypes.Message
	opts llmtypes.RequestOptions
}

type fakeModel struct {
	mu     sync.Mutex
	rounds []fakeRound
	n      int
	calls  []fakeCall
}

func (f *fakeModel) ChatStream(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
	f.mu.Lock()
	i := f.n
	f.n++
	cp := make([]llmtypes.Message, len(msgs))
	copy(cp, msgs)
	f.calls = append(f.calls, fakeCall{msgs: cp, opts: opts})
	f.mu.Unlock()
	if i >= len(f.rounds) {
		return nil, errors.New("fake model: 没有更多脚本轮次")
	}
	return f.rounds[i].stream(ctx, emit)
}

func (f *fakeModel) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

func (f *fakeModel) call(i int) fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[i]
}

// streamOf 把静态事件列表包成一轮脚本；流式过程中 ctx 取消则提前返回。
func streamOf(evs []llmtypes.StreamEvent, usage *llmtypes.Usage) fakeRound {
	return fakeRound{stream: func(ctx context.Context, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
		for _, ev := range evs {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			emit(ev)
		}
		return usage, nil
	}}
}

// textRound 是纯文本回答的一轮。
func textRound(text string, u *llmtypes.Usage) fakeRound {
	return streamOf([]llmtypes.StreamEvent{
		llmtypes.MessageStart("fake-model"),
		llmtypes.ContentDelta(text),
		llmtypes.FinishEvent(llmtypes.FinishStop, nil),
	}, u)
}

// reasoningRound 是带推理过程的回答。
func reasoningRound(reasoning, text string) fakeRound {
	return streamOf([]llmtypes.StreamEvent{
		llmtypes.MessageStart("fake-model"),
		llmtypes.ReasoningDelta(reasoning),
		llmtypes.ContentDelta(text),
		llmtypes.FinishEvent(llmtypes.FinishStop, nil),
	}, nil)
}

// toolRound 是模型要求调用工具的一轮。
func toolRound(calls ...llmtypes.ToolCall) fakeRound {
	evs := []llmtypes.StreamEvent{llmtypes.MessageStart("fake-model")}
	for i, c := range calls {
		evs = append(evs, llmtypes.ToolCallComplete(i, c))
	}
	evs = append(evs, llmtypes.FinishEvent(llmtypes.FinishToolCalls, nil))
	return streamOf(evs, nil)
}

// ---- 测试用工具与事件记录 ----

// stubTool 是可编程的测试工具。
type stubTool struct {
	name  string
	desc  string
	sens  bool
	fn    func(ctx context.Context, args json.RawMessage) (ToolResult, error)
	calls atomic.Int32
}

func (t *stubTool) Name() string { return t.name }
func (t *stubTool) Description() string {
	if t.desc != "" {
		return t.desc
	}
	return "测试工具 " + t.name
}
func (t *stubTool) Parameters() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *stubTool) Sensitive() bool             { return t.sens }
func (t *stubTool) Execute(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	t.calls.Add(1)
	if t.fn == nil {
		return ToolResult{Content: t.name + " 的结果"}, nil
	}
	return t.fn(ctx, args)
}

// eventLog 记录运行时发出的全部事件。
type eventLog struct {
	mu     sync.Mutex
	events []Event
}

func (l *eventLog) emit(ev Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, ev)
}

func (l *eventLog) types() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.events))
	for i, ev := range l.events {
		out[i] = ev.Type
	}
	return out
}

func (l *eventLog) count(t string) int {
	n := 0
	for _, ty := range l.types() {
		if ty == t {
			n++
		}
	}
	return n
}

func (l *eventLog) snapshot() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Event, len(l.events))
	copy(out, l.events)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// waitFor 轮询等待条件成立，超时则失败。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待 %s 超时", what)
}

// ---- 运行场景测试 ----

func TestRunPlainText(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{textRound("你好，有什么可以帮你？", nil)}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Options:  llmtypes.RequestOptions{Model: "m-1"},
		Emit:     log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if res.Message.Content != "你好，有什么可以帮你？" {
		t.Fatalf("正文 = %q", res.Message.Content)
	}
	if res.Message.Reasoning != "" {
		t.Fatalf("不应有推理内容，得到 %q", res.Message.Reasoning)
	}
	if res.FinishReason != ReasonStop {
		t.Fatalf("FinishReason = %q", res.FinishReason)
	}
	if res.Rounds != 1 {
		t.Fatalf("Rounds = %d", res.Rounds)
	}
	// 选项透传：Stream 置 true，模型名透传
	call := fm.call(0)
	if !call.opts.Stream {
		t.Fatal("opts.Stream 应为 true")
	}
	if call.opts.Model != "m-1" {
		t.Fatalf("opts.Model = %q", call.opts.Model)
	}
	if len(call.opts.Tools) != 0 {
		t.Fatalf("不应有工具定义，得到 %d 个", len(call.opts.Tools))
	}
	// 事件：一个 message_start、一个 message_done，usage 在 message_done 之前
	if log.count(EventMessageStart) != 1 {
		t.Fatalf("message_start 数量 = %d", log.count(EventMessageStart))
	}
	if log.count(EventMessageDone) != 1 {
		t.Fatalf("message_done 数量 = %d", log.count(EventMessageDone))
	}
	types := log.types()
	want := []string{EventMessageStart, EventMessageDelta, EventUsage, EventMessageDone}
	if !equalStrings(types, want) {
		t.Fatalf("事件顺序 = %v，期望 %v", types, want)
	}
	if ev := log.snapshot()[1]; ev.Text != "你好，有什么可以帮你？" {
		t.Fatalf("message_delta 文本 = %q", ev.Text)
	}
}

func TestRunWithReasoning(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{reasoningRound("先想一想", "答案是这样")}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "问"}},
		Emit:     log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if res.Message.Reasoning != "先想一想" {
		t.Fatalf("推理内容 = %q", res.Message.Reasoning)
	}
	if res.Message.Content != "答案是这样" {
		t.Fatalf("正文 = %q", res.Message.Content)
	}
	evs := log.snapshot()
	sawThinking := false
	for _, ev := range evs {
		if ev.Type == EventThinkingDelta && ev.Text == "先想一想" {
			sawThinking = true
		}
	}
	if !sawThinking {
		t.Fatalf("缺少 thinking_delta 事件，事件序列 = %v", log.types())
	}
}

func TestRunSingleToolRound(t *testing.T) {
	echo := &stubTool{name: "echo"}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "call-1", Name: "echo", Arguments: `{"x":1}`}),
		textRound("完成", nil),
	}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "调一下工具"}},
		Tools:    []Tool{echo},
		Emit:     log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if res.Message.Content != "完成" {
		t.Fatalf("最终正文 = %q", res.Message.Content)
	}
	if res.Rounds != 2 {
		t.Fatalf("Rounds = %d", res.Rounds)
	}
	if echo.calls.Load() != 1 {
		t.Fatalf("工具执行次数 = %d", echo.calls.Load())
	}
	// 工具定义放进了模型选项
	defs := fm.call(0).opts.Tools
	if len(defs) != 1 || defs[0].Name != "echo" {
		t.Fatalf("opts.Tools = %+v", defs)
	}
	// 第二轮请求的上下文：assistant（带 tool_calls）+ tool 结果
	msgs := fm.call(1).msgs
	if len(msgs) != 3 {
		t.Fatalf("第二轮消息数 = %d", len(msgs))
	}
	if msgs[1].Role != llmtypes.RoleAssistant || len(msgs[1].ToolCalls) != 1 || msgs[1].ToolCalls[0].ID != "call-1" {
		t.Fatalf("assistant 消息不对：role=%s toolCalls=%+v", msgs[1].Role, msgs[1].ToolCalls)
	}
	if msgs[2].Role != llmtypes.RoleTool || msgs[2].ToolCallID != "call-1" || msgs[2].Content != "echo 的结果" {
		t.Fatalf("tool 消息不对：role=%s id=%q content=%q", msgs[2].Role, msgs[2].ToolCallID, msgs[2].Content)
	}
	// 记录与事件
	if len(res.ToolCalls) != 1 {
		t.Fatalf("ToolCalls 数量 = %d", len(res.ToolCalls))
	}
	rec := res.ToolCalls[0]
	if rec.CallID != "call-1" || rec.ToolName != "echo" || rec.Success == nil || !*rec.Success || rec.ResultSummary != "echo 的结果" {
		t.Fatalf("工具记录 = %+v", rec)
	}
	if string(rec.Arguments) != `{"x":1}` {
		t.Fatalf("记录参数 = %s", rec.Arguments)
	}
	evs := log.snapshot()
	var callEv, resultEv *Event
	for i := range evs {
		ev := evs[i]
		if ev.Type == EventToolCall {
			callEv = &evs[i]
		}
		if ev.Type == EventToolResult {
			resultEv = &evs[i]
		}
	}
	if callEv == nil || callEv.CallID != "call-1" || string(callEv.Arguments) != `{"x":1}` {
		t.Fatalf("tool_call 事件不对：%+v", callEv)
	}
	if resultEv == nil || resultEv.Success == nil || !*resultEv.Success {
		t.Fatalf("tool_result 事件不对：%+v", resultEv)
	}
}

func TestRunTwoToolRounds(t *testing.T) {
	add := &stubTool{name: "add", fn: func(_ context.Context, args json.RawMessage) (ToolResult, error) {
		var a struct {
			N int `json:"n"`
		}
		_ = json.Unmarshal(args, &a)
		return ToolResult{Content: "n=" + jsonInt(a.N+1)}, nil
	}}
	c1 := llmtypes.ToolCall{ID: "c1", Name: "add", Arguments: `{"n":1}`}
	c2 := llmtypes.ToolCall{ID: "c2", Name: "add", Arguments: `{"n":2}`}
	fm := &fakeModel{rounds: []fakeRound{toolRound(c1), toolRound(c2), textRound("两轮结束", nil)}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "连调两次"}},
		Tools:    []Tool{add},
		Emit:     log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if res.Rounds != 3 {
		t.Fatalf("Rounds = %d", res.Rounds)
	}
	if len(res.ToolCalls) != 2 || *res.ToolCalls[0].Success != true || *res.ToolCalls[1].Success != true {
		t.Fatalf("工具记录 = %+v", res.ToolCalls)
	}
	// 第三轮请求的上下文顺序：user, asst, tool, asst, tool
	msgs := fm.call(2).msgs
	wantRoles := []llmtypes.Role{llmtypes.RoleUser, llmtypes.RoleAssistant, llmtypes.RoleTool, llmtypes.RoleAssistant, llmtypes.RoleTool}
	if len(msgs) != len(wantRoles) {
		t.Fatalf("第三轮消息数 = %d", len(msgs))
	}
	for i, role := range wantRoles {
		if msgs[i].Role != role {
			t.Fatalf("消息 %d 角色 = %s，期望 %s", i, msgs[i].Role, role)
		}
	}
	if msgs[2].ToolCallID != "c1" || msgs[4].ToolCallID != "c2" {
		t.Fatalf("tool 消息顺序不对：%q, %q", msgs[2].ToolCallID, msgs[4].ToolCallID)
	}
	// 多轮时 message_start 每轮一个，message_done 仍只有一个
	if log.count(EventMessageStart) != 3 {
		t.Fatalf("message_start 数量 = %d", log.count(EventMessageStart))
	}
	if log.count(EventMessageDone) != 1 {
		t.Fatalf("message_done 数量 = %d", log.count(EventMessageDone))
	}
	types := log.types()
	usageIdx, doneIdx := -1, -1
	for i, ty := range types {
		if ty == EventUsage {
			usageIdx = i
		}
		if ty == EventMessageDone {
			doneIdx = i
		}
	}
	if usageIdx == -1 || doneIdx == -1 || usageIdx > doneIdx {
		t.Fatalf("usage 必须在 message_done 之前：序列 %v", types)
	}
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestRunConcurrentTools(t *testing.T) {
	var entered atomic.Int32
	mk := func(id string) *stubTool {
		return &stubTool{name: id, fn: func(_ context.Context, _ json.RawMessage) (ToolResult, error) {
			entered.Add(1)
			// 等三个工具全部进入执行，证明它们是并发跑的
			deadline := time.Now().Add(2 * time.Second)
			for entered.Load() < 3 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			return ToolResult{Content: "结果-" + id}, nil
		}}
	}
	tools := []*stubTool{mk("t1"), mk("t2"), mk("t3")}
	calls := []llmtypes.ToolCall{
		{ID: "c1", Name: "t1", Arguments: `{}`},
		{ID: "c2", Name: "t2", Arguments: `{}`},
		{ID: "c3", Name: "t3", Arguments: `{}`},
	}
	fm := &fakeModel{rounds: []fakeRound{toolRound(calls...), textRound("汇总", nil)}}
	r := NewRunner(fm, RunnerOptions{})
	done := make(chan error, 1)
	var res *RunResult
	go func() {
		var err error
		res, err = r.Run(context.Background(), RunRequest{
			Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "并发"}},
			Tools:    []Tool{tools[0], tools[1], tools[2]},
		})
		done <- err
	}()
	waitFor(t, "三个工具同时进入执行", func() bool { return entered.Load() == 3 })
	waitFor(t, "Run 结束", func() bool { return len(done) > 0 })
	if err := <-done; err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	// 回填顺序与调用顺序一致
	msgs := fm.call(1).msgs
	if len(msgs) != 5 {
		t.Fatalf("第二轮消息数 = %d", len(msgs))
	}
	for i, id := range []string{"c1", "c2", "c3"} {
		m := msgs[2+i]
		if m.Role != llmtypes.RoleTool || m.ToolCallID != id || m.Content != "结果-t"+id[1:] {
			t.Fatalf("回填消息 %d = %+v", i, m)
		}
	}
	if len(res.ToolCalls) != 3 {
		t.Fatalf("工具记录数 = %d", len(res.ToolCalls))
	}
}

func TestRunToolConcurrencyLimit(t *testing.T) {
	var (
		mu   sync.Mutex
		cur  int
		maxC int
	)
	mk := func(id string) *stubTool {
		return &stubTool{name: id, fn: func(_ context.Context, _ json.RawMessage) (ToolResult, error) {
			mu.Lock()
			cur++
			if cur > maxC {
				maxC = cur
			}
			mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			cur--
			mu.Unlock()
			return ToolResult{Content: "结果-" + id}, nil
		}}
	}
	tools := []*stubTool{mk("t1"), mk("t2"), mk("t3")}
	calls := []llmtypes.ToolCall{
		{ID: "c1", Name: "t1", Arguments: `{}`},
		{ID: "c2", Name: "t2", Arguments: `{}`},
		{ID: "c3", Name: "t3", Arguments: `{}`},
	}
	fm := &fakeModel{rounds: []fakeRound{toolRound(calls...), textRound("汇总", nil)}}
	r := NewRunner(fm, RunnerOptions{MaxToolConcurrency: 1})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "限并发"}},
		Tools:    []Tool{tools[0], tools[1], tools[2]},
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	mu.Lock()
	got := maxC
	mu.Unlock()
	if got != 1 {
		t.Fatalf("最大并发 = %d，期望 1", got)
	}
	if len(res.ToolCalls) != 3 {
		t.Fatalf("工具记录数 = %d", len(res.ToolCalls))
	}
	for i, rec := range res.ToolCalls {
		if rec.Success == nil || !*rec.Success {
			t.Fatalf("记录 %d 未成功：%+v", i, rec)
		}
	}
}

// ---- 敏感工具确认 ----

func TestSensitiveToolApproved(t *testing.T) {
	del := &stubTool{name: "del", sens: true, fn: func(_ context.Context, _ json.RawMessage) (ToolResult, error) {
		return ToolResult{Content: "已删除"}, nil
	}}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "cd1", Name: "del", Arguments: `{"id":7}`}),
		textRound("删除完成", nil),
	}}
	var gotConfirm Event
	r := NewRunner(fm, RunnerOptions{})
	log := &eventLog{}
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "删掉"}},
		Tools:    []Tool{del},
		Confirm: func(_ context.Context, call Event) (bool, error) {
			gotConfirm = call
			return true, nil
		},
		Emit: log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if del.calls.Load() != 1 {
		t.Fatalf("敏感工具应被执行一次，实际 %d", del.calls.Load())
	}
	if gotConfirm.Type != EventConfirmRequired || gotConfirm.ToolName != "del" || string(gotConfirm.Arguments) != `{"id":7}` {
		t.Fatalf("确认回调收到的事件 = %+v", gotConfirm)
	}
	// 顺序：tool_call → confirm_required → tool_result
	pos := map[string]int{}
	for i, ev := range log.snapshot() {
		if _, ok := pos[ev.Type]; !ok {
			pos[ev.Type] = i
		}
	}
	if !(pos[EventToolCall] < pos[EventConfirmRequired] && pos[EventConfirmRequired] < pos[EventToolResult]) {
		t.Fatalf("敏感工具事件顺序不对：%v", log.types())
	}
	if res.FinishReason != ReasonStop {
		t.Fatalf("FinishReason = %q", res.FinishReason)
	}
}

func TestSensitiveToolRefused(t *testing.T) {
	del := &stubTool{name: "del", sens: true}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "cd1", Name: "del", Arguments: `{}`}),
		textRound("没有删除", nil),
	}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "删掉"}},
		Tools:    []Tool{del},
		Confirm:  func(_ context.Context, _ Event) (bool, error) { return false, nil },
		Emit:     log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if del.calls.Load() != 0 {
		t.Fatalf("被拒绝的工具不应执行，实际执行 %d 次", del.calls.Load())
	}
	// 回填内容固定为「用户拒绝了这次操作」
	msgs := fm.call(1).msgs
	if msgs[2].Content != "用户拒绝了这次操作" {
		t.Fatalf("回填内容 = %q", msgs[2].Content)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Success == nil || *res.ToolCalls[0].Success {
		t.Fatalf("工具记录 = %+v", res.ToolCalls)
	}
	for _, ev := range log.snapshot() {
		if ev.Type == EventToolResult && ev.Success != nil && *ev.Success {
			t.Fatalf("被拒绝的 tool_result 不应为 success：%+v", ev)
		}
	}
}

func TestSensitiveConfirmTimeout(t *testing.T) {
	del := &stubTool{name: "del", sens: true}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "cd1", Name: "del", Arguments: `{}`}),
		textRound("超时未执行", nil),
	}}
	r := NewRunner(fm, RunnerOptions{ConfirmTimeout: 60 * time.Millisecond})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "删掉"}},
		Tools:    []Tool{del},
		Confirm: func(ctx context.Context, _ Event) (bool, error) {
			<-ctx.Done() // 一直不确认，直到确认上下文超时
			return true, ctx.Err()
		},
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if del.calls.Load() != 0 {
		t.Fatalf("确认超时应视为拒绝，工具不应执行")
	}
	if res.ToolCalls[0].Success == nil || *res.ToolCalls[0].Success {
		t.Fatalf("确认超时的记录 success 应为 false：%+v", res.ToolCalls[0])
	}
	if res.FinishReason != ReasonStop {
		t.Fatalf("FinishReason = %q", res.FinishReason)
	}
}

// TestSensitiveConfirmAnswerWinsAtExpiry 到期瞬间的用户回答：确认窗口到期
// 时回调已拿到回答（裁决点在登记项），运行器必须等回调的结论再回填，
// 不能在超时分支抢先按拒绝处理、把用户的同意丢掉。
func TestSensitiveConfirmAnswerWinsAtExpiry(t *testing.T) {
	del := &stubTool{name: "del", sens: true}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "cd1", Name: "del", Arguments: `{}`}),
		textRound("按用户的决定执行完成", nil),
	}}
	r := NewRunner(fm, RunnerOptions{ConfirmTimeout: 80 * time.Millisecond})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "删掉"}},
		Tools:    []Tool{del},
		Confirm: func(ctx context.Context, _ Event) (bool, error) {
			<-ctx.Done() // 一直等，直到确认窗口到期（回答与到期同时到达）
			return true, nil
		},
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if del.calls.Load() != 1 {
		t.Fatalf("到期瞬间的回答应按用户同意执行工具，实际 %d 次", del.calls.Load())
	}
	if res.ToolCalls[0].Success == nil || !*res.ToolCalls[0].Success {
		t.Fatalf("按回答执行的记录应为成功：%+v", res.ToolCalls[0])
	}
}

// TestSensitiveConfirmStopOverridesRejection 确认等待期间用户点了停止：
// 即使回调先返回拒绝、停止信号同时已落下，回填的摘要也必须是「已停止」，
// 不能把在途确认记成「用户拒绝」。
func TestSensitiveConfirmStopOverridesRejection(t *testing.T) {
	stop := make(chan struct{})
	del := &stubTool{name: "del", sens: true}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "cd1", Name: "del", Arguments: `{}`}),
		textRound("不应到达", nil),
	}}
	r := NewRunner(fm, RunnerOptions{})
	log := &eventLog{}
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "删掉"}},
		Tools:    []Tool{del},
		Stop:     stop,
		Confirm: func(_ context.Context, _ Event) (bool, error) {
			close(stop) // 确认等待期间用户点停止，回调随即返回拒绝
			return false, nil
		},
		Emit: log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if del.calls.Load() != 0 {
		t.Fatalf("停止后工具不应执行")
	}
	if res.FinishReason != ReasonStopped {
		t.Fatalf("FinishReason = %q，应为 stopped", res.FinishReason)
	}
	if res.ToolCalls[0].ResultSummary != "已停止" {
		t.Fatalf("停止的摘要应为「已停止」，得到 %q", res.ToolCalls[0].ResultSummary)
	}
}

func TestSensitiveNoConfirmCallback(t *testing.T) {
	del := &stubTool{name: "del", sens: true}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "cd1", Name: "del", Arguments: `{}`}),
		textRound("没有回调，不执行", nil),
	}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "删掉"}},
		Tools:    []Tool{del},
		Confirm:  nil, // 一律拒绝
		Emit:     log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if del.calls.Load() != 0 {
		t.Fatalf("没有确认回调时工具不应执行")
	}
	if log.count(EventConfirmRequired) != 1 {
		t.Fatalf("confirm_required 数量 = %d", log.count(EventConfirmRequired))
	}
	if res.ToolCalls[0].Success == nil || *res.ToolCalls[0].Success {
		t.Fatalf("记录 success 应为 false：%+v", res.ToolCalls[0])
	}
}

// ---- 工具失败与未知工具 ----

func TestToolErrorContinues(t *testing.T) {
	broken := &stubTool{name: "broken", fn: func(_ context.Context, _ json.RawMessage) (ToolResult, error) {
		return ToolResult{}, errors.New("磁盘已满")
	}}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "cb", Name: "broken", Arguments: `{}`}),
		textRound("错误已处理", nil),
	}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "跑"}},
		Tools:    []Tool{broken},
		Emit:     log.emit,
	})
	if err != nil {
		t.Fatalf("工具出错不应中断运行，得到错误：%v", err)
	}
	// 回填给模型的中文错误说明
	msgs := fm.call(1).msgs
	if !strings.Contains(msgs[2].Content, "工具执行失败") || !strings.Contains(msgs[2].Content, "磁盘已满") {
		t.Fatalf("回填内容 = %q", msgs[2].Content)
	}
	if res.ToolCalls[0].Success == nil || *res.ToolCalls[0].Success {
		t.Fatalf("失败工具的记录 success 应为 false")
	}
	for _, ev := range log.snapshot() {
		if ev.Type == EventToolResult && ev.ResultSummary != "磁盘已满" {
			t.Fatalf("失败摘要 = %q", ev.ResultSummary)
		}
	}
	if res.Message.Content != "错误已处理" {
		t.Fatalf("最终正文 = %q", res.Message.Content)
	}
}

func TestUnknownTool(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "cx", Name: "nope", Arguments: `{}`}),
		textRound("没有这个工具", nil),
	}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "跑"}},
		Tools:    []Tool{&stubTool{name: "echo"}},
		Emit:     log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	msgs := fm.call(1).msgs
	if !strings.Contains(msgs[2].Content, "未知工具") || !strings.Contains(msgs[2].Content, "nope") {
		t.Fatalf("回填内容 = %q", msgs[2].Content)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Success == nil || *res.ToolCalls[0].Success {
		t.Fatalf("未知工具的记录 = %+v", res.ToolCalls)
	}
	if log.count(EventToolResult) != 1 {
		t.Fatalf("tool_result 数量 = %d", log.count(EventToolResult))
	}
}

// ---- 轮数上限 ----

func TestMaxRoundsSummary(t *testing.T) {
	echo := &stubTool{name: "echo"}
	call := llmtypes.ToolCall{ID: "c1", Name: "echo", Arguments: `{}`}
	call2 := llmtypes.ToolCall{ID: "c2", Name: "echo", Arguments: `{}`}
	// 模型连续两轮都要调工具：上限为 1 时第一轮照常执行，第二轮不再执行
	fm := &fakeModel{rounds: []fakeRound{toolRound(call), toolRound(call2), textRound("这是总结", nil)}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages:  []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "一直调工具"}},
		Tools:     []Tool{echo},
		MaxRounds: 1,
		Emit:      log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	// 上限的含义是「最多执行几轮工具」：上限为 1 也要做满一轮
	if echo.calls.Load() != 1 {
		t.Fatalf("上限为 1 时应恰好执行一轮工具，实际执行 %d 次", echo.calls.Load())
	}
	if res.Rounds != 3 {
		t.Fatalf("Rounds = %d（执行的一轮 + 到上限未执行的一轮 + 总结轮）", res.Rounds)
	}
	if res.ToolRounds != 1 {
		t.Fatalf("ToolRounds = %d，应为实际执行的工具轮数 1", res.ToolRounds)
	}
	if res.FinishReason != ReasonLength {
		t.Fatalf("FinishReason = %q，期望 length", res.FinishReason)
	}
	if res.Message.Content != "这是总结" {
		t.Fatalf("总结正文 = %q", res.Message.Content)
	}
	// 总结轮不带工具
	summary := fm.call(2)
	if len(summary.opts.Tools) != 0 {
		t.Fatalf("总结轮不应带工具定义：%+v", summary.opts.Tools)
	}
	if summary.opts.ToolChoice == nil || summary.opts.ToolChoice.Mode != llmtypes.ToolChoiceNone {
		t.Fatalf("总结轮 ToolChoice 应为 none：%+v", summary.opts.ToolChoice)
	}
	// 第一轮执行成功、第二轮未执行：各有记录与 tool_result 事件
	if len(res.ToolCalls) != 2 || res.ToolCalls[0].Success == nil || !*res.ToolCalls[0].Success {
		t.Fatalf("执行过的记录 = %+v", res.ToolCalls)
	}
	if res.ToolCalls[1].Success == nil || *res.ToolCalls[1].Success {
		t.Fatalf("未执行的记录 = %+v", res.ToolCalls[1])
	}
	msgs := summary.msgs
	if len(msgs) != 5 || msgs[4].Role != llmtypes.RoleTool || !strings.Contains(msgs[4].Content, "轮数上限") {
		t.Fatalf("未执行的回填消息 = %+v", msgs)
	}
	if log.count(EventToolResult) != 2 {
		t.Fatalf("tool_result 数量 = %d", log.count(EventToolResult))
	}
}

func TestStopDuringStream(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{fakeRound{stream: func(ctx context.Context, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
		emit(llmtypes.MessageStart("fake-model"))
		emit(llmtypes.ContentDelta("开头"))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			emit(llmtypes.ContentDelta("结尾"))
			return nil, nil
		}
	}}}}
	stop := make(chan struct{})
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	done := make(chan struct{})
	var res *RunResult
	var runErr error
	go func() {
		res, runErr = r.Run(context.Background(), RunRequest{
			Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
			Emit:     log.emit,
			Stop:     stop,
		})
		close(done)
	}()
	waitFor(t, "首个增量", func() bool { return log.count(EventMessageDelta) > 0 })
	close(stop)
	waitFor(t, "Run 结束", func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
	if runErr != nil {
		t.Fatalf("停止不应返回错误，得到：%v", runErr)
	}
	if res.FinishReason != ReasonStopped {
		t.Fatalf("FinishReason = %q", res.FinishReason)
	}
	if res.Message.Content != "开头" {
		t.Fatalf("已产生的内容应保留，得到 %q", res.Message.Content)
	}
	if log.count(EventError) != 0 {
		t.Fatal("停止不应发 error 事件")
	}
	for _, ev := range log.snapshot() {
		if ev.Type == EventMessageDone && ev.FinishReason != ReasonStopped {
			t.Fatalf("message_done 结束原因 = %q", ev.FinishReason)
		}
	}
}

func TestStopDuringTool(t *testing.T) {
	slow := &stubTool{name: "slow", fn: func(ctx context.Context, _ json.RawMessage) (ToolResult, error) {
		<-ctx.Done() // 工具响应取消
		return ToolResult{}, ctx.Err()
	}}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "cs", Name: "slow", Arguments: `{}`}),
	}}
	stop := make(chan struct{})
	r := NewRunner(fm, RunnerOptions{})
	done := make(chan struct{})
	var res *RunResult
	var runErr error
	go func() {
		res, runErr = r.Run(context.Background(), RunRequest{
			Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
			Tools:    []Tool{slow},
			Stop:     stop,
		})
		close(done)
	}()
	waitFor(t, "工具开始执行", func() bool { return slow.calls.Load() == 1 })
	close(stop)
	waitFor(t, "Run 结束", func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
	if runErr != nil {
		t.Fatalf("停止不应返回错误，得到：%v", runErr)
	}
	if res.FinishReason != ReasonStopped {
		t.Fatalf("FinishReason = %q", res.FinishReason)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Success == nil || *res.ToolCalls[0].Success {
		t.Fatalf("被取消的工具记录 = %+v", res.ToolCalls)
	}
	if fm.callCount() != 1 {
		t.Fatalf("停止后不应再调用模型，调用次数 = %d", fm.callCount())
	}
}

func TestContextCancel(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{fakeRound{stream: func(ctx context.Context, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
		emit(llmtypes.MessageStart("fake-model"))
		emit(llmtypes.ContentDelta("部分"))
		<-ctx.Done()
		return nil, ctx.Err()
	}}}}
	ctx, cancel := context.WithCancel(context.Background())
	r := NewRunner(fm, RunnerOptions{})
	done := make(chan struct{})
	var res *RunResult
	var runErr error
	go func() {
		res, runErr = r.Run(ctx, RunRequest{
			Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		})
		close(done)
	}()
	waitFor(t, "首轮开始产出", func() bool { return fm.callCount() == 1 })
	time.Sleep(20 * time.Millisecond) // 等流进入阻塞段
	cancel()
	waitFor(t, "Run 结束", func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
	if runErr != nil {
		t.Fatalf("ctx 取消不应返回错误，得到：%v", runErr)
	}
	if res.FinishReason != ReasonStopped {
		t.Fatalf("FinishReason = %q", res.FinishReason)
	}
	if res.Message.Content != "部分" {
		t.Fatalf("已产生的内容应保留，得到 %q", res.Message.Content)
	}
}

// ---- 模型调用出错 ----

func TestModelErrorFirstRound(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{fakeRound{stream: func(_ context.Context, _ func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
		return nil, errors.New("boom：上游 500")
	}}}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Emit:     log.emit,
	})
	if err == nil {
		t.Fatal("模型出错应返回错误")
	}
	var re *RunError
	if !errors.As(err, &re) {
		t.Fatalf("错误类型 = %T", err)
	}
	if re.Category != ErrCatModel {
		t.Fatalf("错误类别 = %q", re.Category)
	}
	if !errors.Is(err, ErrModelService) {
		t.Fatal("应与哨兵 ErrModelService 匹配")
	}
	// error 事件的说明与 Error() 都是面向用户的中文；上游原文只在 Detail()
	// 里，供日志排查
	if !strings.Contains(err.(*RunError).Detail(), "boom") {
		t.Fatal("底层原因应保留在 Detail 供日志排查")
	}
	if strings.Contains(err.Error(), "boom") {
		t.Fatal("Error() 不应携带上游原始响应")
	}
	var errEv *Event
	for _, ev := range log.snapshot() {
		if ev.Type == EventError {
			errEv = &ev
		}
	}
	if errEv == nil {
		t.Fatal("缺少 error 事件")
	}
	if errEv.Code != ErrCatModel || errEv.Message != ErrModelService.Message {
		t.Fatalf("error 事件 = %+v", errEv)
	}
	if strings.Contains(errEv.Message, "boom") || strings.Contains(errEv.Message, "500") {
		t.Fatalf("error 事件不应带上游细节：%q", errEv.Message)
	}
	if log.count(EventMessageDone) != 0 {
		t.Fatal("出错后不应发 message_done")
	}
	if res == nil || res.Message.Content != "" {
		t.Fatalf("首轮出错时结果正文应为空：%+v", res)
	}
	if res.Rounds != 1 {
		t.Fatalf("Rounds = %d", res.Rounds)
	}
}

func TestModelErrorSecondRound(t *testing.T) {
	echo := &stubTool{name: "echo"}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "c1", Name: "echo", Arguments: `{}`}),
		fakeRound{stream: func(_ context.Context, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
			emit(llmtypes.MessageStart("fake-model"))
			emit(llmtypes.ContentDelta("部分回答"))
			return nil, errors.New("流断了")
		}},
	}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Tools:    []Tool{echo},
		Emit:     log.emit,
	})
	if err == nil {
		t.Fatal("第二轮出错应返回错误")
	}
	var re *RunError
	if !errors.As(err, &re) || re.Category != ErrCatModel {
		t.Fatalf("错误 = %v", err)
	}
	// 已经产生的正文保留在结果里
	if res.Message.Content != "部分回答" {
		t.Fatalf("部分正文 = %q", res.Message.Content)
	}
	// 第一轮的工具记录保留
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Success == nil || !*res.ToolCalls[0].Success {
		t.Fatalf("工具记录 = %+v", res.ToolCalls)
	}
	if log.count(EventMessageDone) != 0 {
		t.Fatal("出错后不应发 message_done")
	}
}

func TestModelErrorFromStreamEvent(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{fakeRound{stream: func(_ context.Context, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
		emit(llmtypes.MessageStart("fake-model"))
		emit(llmtypes.ErrorEvent("rate_limited", "模型服务限流中，请稍后再试"))
		return nil, nil
	}}}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	_, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Emit:     log.emit,
	})
	if err == nil {
		t.Fatal("流内错误事件应导致返回错误")
	}
	var re *RunError
	if !errors.As(err, &re) || re.Category != "rate_limited" || re.Message != "模型服务限流中，请稍后再试" {
		t.Fatalf("错误 = %v", err)
	}
}

// ---- 用量 ----

func TestUsageAccumulated(t *testing.T) {
	u1 := llmtypes.Usage{InputTokens: 10, OutputTokens: 5}
	u2 := llmtypes.Usage{InputTokens: 20, OutputTokens: 8}
	fm := &fakeModel{rounds: []fakeRound{
		// 第一轮：用量从收尾事件里取
		streamOf([]llmtypes.StreamEvent{
			llmtypes.MessageStart("fake-model"),
			llmtypes.ContentDelta("工具前"),
			llmtypes.FinishEvent(llmtypes.FinishToolCalls, &u1),
			llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "c1", Name: "echo", Arguments: `{}`}),
		}, nil),
		textRound("好", &u2), // 第二轮：用量从返回值取
	}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages:      []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Tools:         []Tool{&stubTool{name: "echo"}},
		Emit:          log.emit,
		PerRoundUsage: true,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if res.Usage.InputTokens != 30 || res.Usage.OutputTokens != 13 {
		t.Fatalf("累计用量 = %+v", res.Usage)
	}
	if res.Usage.Cost != nil {
		t.Fatal("无法计费时 Cost 应为 nil")
	}
	// 事件形状：每轮发一次「单轮」用量（金额在途为空），整次运行结束再发
	// 一次累计口径（finalizeRun）——轮间判定用单轮，结果统计用累计
	var usageEvents []Event
	for _, ev := range log.snapshot() {
		if ev.Type == EventUsage {
			usageEvents = append(usageEvents, ev)
		}
	}
	if len(usageEvents) < 2 {
		t.Fatalf("应有单轮与累计两类 usage 事件: %d", len(usageEvents))
	}
	last := usageEvents[len(usageEvents)-1]
	if last.Usage == nil || last.Usage.InputTokens != 30 || last.Usage.OutputTokens != 13 {
		t.Fatalf("累计 usage 事件 = %+v", last.Usage)
	}
	for _, ev := range usageEvents[:len(usageEvents)-1] {
		if ev.Usage == nil || ev.Usage.Cost != nil {
			t.Fatalf("单轮 usage 事件应不带金额: %+v", ev.Usage)
		}
		if ev.Usage.InputTokens+ev.Usage.OutputTokens > 30+13 {
			t.Fatalf("单轮用量不应超过累计: %+v", ev.Usage)
		}
	}
}

func TestUsageMissing(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{textRound("没有用量", nil)}}
	log := &eventLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Emit:     log.emit,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if res.Usage.InputTokens != 0 || res.Usage.OutputTokens != 0 {
		t.Fatalf("缺失用量应按 0 处理：%+v", res.Usage)
	}
	sawUsage := false
	for _, ev := range log.snapshot() {
		if ev.Type == EventUsage {
			sawUsage = true
			if ev.Usage == nil || ev.Usage.InputTokens != 0 || ev.Usage.OutputTokens != 0 || ev.Usage.Cost != nil {
				t.Fatalf("usage 事件 = %+v", ev.Usage)
			}
		}
	}
	if !sawUsage {
		t.Fatal("缺少 usage 事件")
	}
}

// ---- Emit 的边界 ----

func TestEmitNil(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{textRound("无回调也能跑", nil)}}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Emit:     nil,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if res.Message.Content != "无回调也能跑" {
		t.Fatalf("正文 = %q", res.Message.Content)
	}
}

func TestEmitPanic(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{textRound("panic 不影响", nil)}}
	panicEmit := func(Event) { panic("回调炸了") }
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Emit:     panicEmit,
	})
	if err != nil {
		t.Fatalf("Emit panic 不应影响运行，得到错误：%v", err)
	}
	if res.Message.Content != "panic 不影响" {
		t.Fatalf("正文 = %q", res.Message.Content)
	}
	if res.FinishReason != ReasonStop {
		t.Fatalf("FinishReason = %q", res.FinishReason)
	}
}

// ---- 引用去重与顺序 ----

func TestCitationsDedupe(t *testing.T) {
	ca := Citation{Title: "A", URL: urlPtr("https://a.example/1")}
	cb := Citation{Title: "B", URL: urlPtr("https://b.example/2")}
	cc := Citation{Title: "C", URL: urlPtr("https://c.example/3")}
	toolA := &stubTool{name: "ta", fn: func(_ context.Context, _ json.RawMessage) (ToolResult, error) {
		return ToolResult{Content: "a", Citations: []Citation{ca, cb}}, nil
	}}
	toolB := &stubTool{name: "tb", fn: func(_ context.Context, _ json.RawMessage) (ToolResult, error) {
		return ToolResult{Content: "b", Citations: []Citation{cb, cc}}, nil // cb 与 A 的重复
	}}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(
			llmtypes.ToolCall{ID: "c1", Name: "ta", Arguments: `{}`},
			llmtypes.ToolCall{ID: "c2", Name: "tb", Arguments: `{}`},
		),
		textRound("带引用的回答", nil),
	}}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Tools:    []Tool{toolA, toolB},
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if len(res.Citations) != 3 {
		t.Fatalf("引用应去重为 3 条，得到 %d：%+v", len(res.Citations), res.Citations)
	}
	wantTitles := []string{"A", "B", "C"}
	for i, w := range wantTitles {
		if res.Citations[i].Title != w {
			t.Fatalf("引用 %d = %s，期望 %s（按出现顺序）", i, res.Citations[i].Title, w)
		}
	}
}

func urlPtr(s string) *string { return &s }

// ---- 事件 JSON 字段名与契约一致 ----

func TestEventJSONShape(t *testing.T) {
	cases := []struct {
		name     string
		ev       Event
		contains []string
	}{
		{"message_start", Event{Type: EventMessageStart, Model: "m1"}, []string{`"type":"message_start"`, `"model":"m1"`}},
		{"thinking_delta", Event{Type: EventThinkingDelta, Text: "推理"}, []string{`"type":"thinking_delta"`, `"text":"推理"`}},
		{"message_delta", Event{Type: EventMessageDelta, Text: "正文"}, []string{`"type":"message_delta"`, `"text":"正文"`}},
		{"tool_call", Event{Type: EventToolCall, CallID: "c1", ToolName: "t", Arguments: json.RawMessage(`{"a":1}`)}, []string{`"type":"tool_call"`, `"call_id":"c1"`, `"tool_name":"t"`, `"arguments":{"a":1}`}},
		{"confirm_required", Event{Type: EventConfirmRequired, CallID: "c1", ToolName: "t", Arguments: json.RawMessage(`{}`)}, []string{`"type":"confirm_required"`, `"call_id":"c1"`}},
		{"tool_result", Event{Type: EventToolResult, CallID: "c1", ToolName: "t", Success: boolPtr(false), ResultSummary: "失败"}, []string{`"type":"tool_result"`, `"call_id":"c1"`, `"success":false`, `"result_summary":"失败"`}},
		{"usage", Event{Type: EventUsage, Usage: &Usage{InputTokens: 1, OutputTokens: 2}}, []string{`"type":"usage"`, `"usage":{"input_tokens":1,"output_tokens":2,"cost":null}`}},
		{"message_done", Event{Type: EventMessageDone, FinishReason: ReasonStop}, []string{`"type":"message_done"`, `"finish_reason":"stop"`}},
		{"error", Event{Type: EventError, Code: ErrCatModel, Message: "出错"}, []string{`"type":"error"`, `"code":"model"`, `"message":"出错"`}},
	}
	for _, tc := range cases {
		b, err := json.Marshal(tc.ev)
		if err != nil {
			t.Fatalf("%s 序列化失败：%v", tc.name, err)
		}
		s := string(b)
		for _, want := range tc.contains {
			if !strings.Contains(s, want) {
				t.Fatalf("%s 的 JSON 缺少 %s：%s", tc.name, want, s)
			}
		}
	}
}

func boolPtr(b bool) *bool { return &b }

// ---- 工具上下文 ----

func TestToolContextPassed(t *testing.T) {
	var got ToolContext
	echo := &stubTool{name: "echo", fn: func(ctx context.Context, _ json.RawMessage) (ToolResult, error) {
		got = ToolContextFrom(ctx)
		return ToolResult{Content: "ok"}, nil
	}}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "c1", Name: "echo", Arguments: `{}`}),
		textRound("完", nil),
	}}
	r := NewRunner(fm, RunnerOptions{})
	ctx := WithToolContext(context.Background(), ToolContext{UserID: "u1", RequestID: "r1", ConversationID: "cv1"})
	if _, err := r.Run(ctx, RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "hi"}},
		Tools:    []Tool{echo},
	}); err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if got.UserID != "u1" || got.RequestID != "r1" || got.ConversationID != "cv1" {
		t.Fatalf("工具收到的上下文 = %+v", got)
	}
	if tc := ToolContextFrom(context.Background()); tc.UserID != "" {
		t.Fatalf("空 context 应返回零值：%+v", tc)
	}
}
