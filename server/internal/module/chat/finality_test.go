package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// F2 回归：客户端收到 message.done / error 的那一刻，落库、会话时间、
// 进程内登记与锁必须已经是最终状态，同一会话立刻再发不会被 409 拒绝。

// assertFinalAtDone 在读到结束事件的那一刻断言库里已是最终态（确定性：
// 结束事件在全部收尾动作之后才发布，读到即意味着收尾已完成）。
func assertFinalAtDone(t *testing.T, h *streamHarness, conv string, done sseFrame, wantStatus, wantContent string) {
	t.Helper()
	var d struct {
		MessageID    string `json:"message_id"`
		FinishReason string `json:"finish_reason"`
	}
	if err := json.Unmarshal(done.Data, &d); err != nil {
		t.Fatalf("结束事件解析失败: %v", err)
	}
	m := h.store.msg(d.MessageID)
	if m == nil {
		t.Fatal("收到结束事件时消息还没落库")
	}
	if m.Status != wantStatus {
		t.Fatalf("收到结束事件时状态应为 %s，得到 %s", wantStatus, m.Status)
	}
	if m.Content != wantContent {
		t.Fatalf("收到结束事件时正文不完整: %q", m.Content)
	}
	if wantStatus == StatusCompleted {
		if m.Usage == nil || m.Usage.InputTokens == 0 || m.Usage.OutputTokens == 0 {
			t.Fatalf("收到 message.done 时用量应已落库: %+v", m.Usage)
		}
		if m.FinishReason == "" {
			t.Fatal("收到 message.done 时结束原因应已落库")
		}
	}
	c := h.store.conv(conv)
	if c == nil || c.LastMessageAt == nil {
		t.Fatal("收到结束事件时会话最近消息时间应已刷新")
	}
	if h.svc.actives.has(conv) {
		t.Fatal("收到结束事件时进程内登记应已释放")
	}
	if v := h.svc.genLockValue(context.Background(), conv); v != "" {
		t.Fatal("收到结束事件时 Redis 会话锁应已释放（单测无 Redis，读到的值应为空）")
	}
}

// assertImmediateResend 立刻再发一条消息，断言没有被 409 拒绝。
func assertImmediateResend(t *testing.T, h *streamHarness, conv string) {
	t.Helper()
	model2 := scriptNormal("追问的回答")
	h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model2, nil }
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"追问"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.start")
	if len(frames) == 0 || frames[0].Name != "message.start" {
		t.Fatalf("结束事件后立刻再发应能开流（不得 409），得到: %+v", frames)
	}
	// 读完这个流，避免残留生成干扰后续断言
	for {
		f, ok := stream.next(t)
		if !ok || f.Name == "message.done" || f.Name == "error" {
			break
		}
	}
}

// ---- 正常结束路径 ----

func TestF2FinalStateAtDoneNormal(t *testing.T) {
	model := scriptNormal("完整回答正文")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"问题"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	doneCount := 0
	for _, f := range frames {
		if f.Name == "message.done" {
			doneCount++
		}
	}
	if doneCount != 1 {
		t.Fatalf("message.done 应只发一次: %d", doneCount)
	}
	done := frames[len(frames)-1]
	if done.Name != "message.done" {
		t.Fatalf("message.done 应是流的最后一帧: %+v", done)
	}
	assertFinalAtDone(t, h, conv, done, StatusCompleted, "完整回答正文")
	assertImmediateResend(t, h, conv)
}

// ---- 用户停止路径 ----

func TestF2FinalStateAtDoneStopped(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(4, 2), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("停前的部分内容")}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"长回答"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.delta")

	if code, _, _ := h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/stop", `{}`); code != http.StatusOK {
		t.Fatalf("停止应 200，得到 %d", code)
	}
	// 这里不能 close(release)：运行器在独立 goroutine 里把停止信号转成运行
	// ctx 的取消，与测试的放行存在调度竞争，放行先到时假模型会按正常结束
	// 返回，结束原因落成 stop 而非 cancelled（CI 偶发失败的根因）。挂起的
	// 假模型只由取消唤醒并返回 ctx.Err()——真实模型被停止时正是这个行为，
	// 与 trace_test.go 的 TestStreamTraceStopped 写法一致。
	frames := stream.readUntil(t, "message.done")
	done := frames[len(frames)-1]
	if done.Name != "message.done" {
		t.Fatalf("停止后应以 message.done 收尾: %+v", done)
	}
	var d struct {
		FinishReason string `json:"finish_reason"`
	}
	if err := json.Unmarshal(done.Data, &d); err != nil || d.FinishReason != "cancelled" {
		t.Fatalf("停止的结束原因应是 cancelled: %s", done.Data)
	}
	assertFinalAtDone(t, h, conv, done, StatusStopped, "停前的部分内容")
	assertImmediateResend(t, h, conv)
}

// ---- 模型出错路径 ----

func TestF2FinalStateAtError(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(1, 1), err: context.DeadlineExceeded}
	model.script = [][]llmtypes.StreamEvent{{{}}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"会失败"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "error")
	last := frames[len(frames)-1]
	if last.Name != "error" {
		t.Fatalf("应以 error 事件收尾: %+v", frames)
	}
	// 出错路径的最终态：status=failed、error_message 已落库、锁与登记已释放
	var d struct {
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(last.Data, &d)
	m := h.store.firstAssistantMsg()
	if m == nil || m.Status != StatusFailed || m.ErrorMessage == nil || *m.ErrorMessage == "" {
		t.Fatalf("收到 error 事件时失败状态应已落库: %+v", m)
	}
	c := h.store.conv(conv)
	if c == nil || c.LastMessageAt == nil {
		t.Fatal("收到 error 事件时会话最近消息时间应已刷新")
	}
	if h.svc.actives.has(conv) {
		t.Fatal("收到 error 事件时进程内登记应已释放")
	}
	assertImmediateResend(t, h, conv)
	_ = d
}

// ---- 断线续传的补发路径 ----

func TestF2ResumeReplayFinalState(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(6, 7), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("第一段")}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	// 首连：读一段后断开（生成仍挂起）
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"续传"}`, nil)
	first := stream.readUntil(t, "message.delta")
	if len(first) < 2 {
		t.Fatalf("首连事件太少: %+v", first)
	}
	lastID := first[len(first)-1].ID
	resp.Body.Close()

	// 重连补发（此时生成还在进行中，走进程内补发 + 实时尾随）
	resp2, stream2 := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", "", map[string]string{"Last-Event-ID": fmt.Sprintf("%d", lastID)})
	defer resp2.Body.Close()

	// 放行模型：后台把生成走完（落库、释放锁之后才把 message.done 补发给重连端）
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()

	replayed := stream2.readUntil(t, "message.done")
	if len(replayed) == 0 || replayed[len(replayed)-1].Name != "message.done" {
		t.Fatalf("续传应以补发的 message.done 结束: %+v", replayed)
	}
	assertFinalAtDone(t, h, conv, replayed[len(replayed)-1], StatusCompleted, "第一段")
}

// ---- F1：省略 parent_message_id 时接在会话最新消息之后（落库为父节点） ----

// latestUserMessage 取会话里最新的一条用户消息（断言 F1 落库的父节点用）。
func latestUserMessage(t *testing.T, h *streamHarness, conv string) *Message {
	t.Helper()
	rows, _, err := h.store.ListMessagesDesc(context.Background(), conv, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].Role == RoleUser {
			return &rows[i]
		}
	}
	return nil
}

func TestF1DefaultParentIsLatestMessage(t *testing.T) {
	model := scriptNormal("回答")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	ctx := context.Background()

	// 预置历史：u1 → a1（此时会话最新消息是 a1）
	u1 := Message{ID: testID(3200), ConversationID: conv, Role: RoleUser, Content: "第一问", UserID: testUserID, Status: StatusCompleted}
	a1 := Message{ID: testID(3201), ConversationID: conv, Role: RoleAssistant, Content: "第一答", UserID: testUserID, Status: StatusCompleted, ParentMessageID: strPtr(u1.ID)}
	_ = h.store.InsertMessage(ctx, &u1)
	_ = h.store.InsertMessage(ctx, &a1)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"第二问"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.done")

	// 第二条用户消息的父节点必须落库为发送前的最新消息（a1）
	waitFor(t, time.Second, func() bool {
		m := latestUserMessage(t, h, conv)
		return m != nil && m.ID != u1.ID
	})
	second := latestUserMessage(t, h, conv)
	if second.ParentMessageID == nil || *second.ParentMessageID != a1.ID {
		t.Fatalf("省略父消息 ID 时应落库为会话最新消息 %s，得到 %v", a1.ID, second.ParentMessageID)
	}
}

func TestF1DefaultParentEmptyConversation(t *testing.T) {
	model := scriptNormal("回答")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"首问"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.done")

	// 空会话里省略父消息 ID：落库的父节点为空（根消息）
	first := latestUserMessage(t, h, conv)
	if first == nil {
		t.Fatal("用户消息应已落库")
	}
	if first.ParentMessageID != nil {
		t.Fatalf("空会话首条消息的父节点应为空，得到 %v", *first.ParentMessageID)
	}
}
