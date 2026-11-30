package chat

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 续传回归：生成结束后带 Last-Event-ID 重连必须立即关流，不能挂着等
// 不会到来的事件（安卓端 90 秒读超时由该缺陷触发）。

// readAllWithDeadline 在限时内读完整个流直到 EOF。
// 返回 (帧列表, 是否在限时内读到 EOF)；超时说明服务端没有关流。
func readAllWithDeadline(t *testing.T, s *sseStream, d time.Duration) ([]sseFrame, bool) {
	t.Helper()
	type outcome struct {
		frames []sseFrame
		eof    bool
	}
	ch := make(chan outcome, 1)
	go func() {
		var frames []sseFrame
		for {
			f, ok := s.next(t)
			if !ok {
				ch <- outcome{frames, true}
				return
			}
			frames = append(frames, f)
		}
	}()
	select {
	case r := <-ch:
		return r.frames, true
	case <-time.After(d):
		return nil, false
	}
}

func TestRegenerateResumeMidGeneration(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(6, 7), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("重新生成的第一段")}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	ctx := context.Background()

	// 预置一轮历史：u1 → a1，对 a1 做重新生成
	u1 := Message{ID: testID(3200), ConversationID: conv, Role: RoleUser, Content: "第一问", UserID: testUserID, Status: StatusCompleted}
	a1 := Message{ID: testID(3201), Role: RoleAssistant, Content: "第一答", UserID: testUserID, Status: StatusCompleted, ParentMessageID: strPtrOf(u1.ID), ConversationID: conv}
	_ = h.store.InsertMessage(ctx, &u1)
	_ = h.store.InsertMessage(ctx, &a1)

	path := fmt.Sprintf("/api/v1/conversations/%s/messages/%s/regenerate", conv, a1.ID)
	resp, stream := h.sendPOST(t, path, "", nil)
	first := stream.readUntil(t, "message.delta")
	if len(first) < 2 {
		t.Fatalf("首连事件太少: %+v", first)
	}
	lastID := first[len(first)-1].ID
	resp.Body.Close()

	// 中途带游标重连，随后放行模型
	resp2, stream2 := h.sendPOST(t, path, "", map[string]string{"Last-Event-ID": fmt.Sprintf("%d", lastID)})
	defer resp2.Body.Close()
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()
	replayed := stream2.readUntil(t, "message.done")
	if len(replayed) == 0 || replayed[len(replayed)-1].Name != "message.done" {
		t.Fatalf("重新生成的续传应以 message.done 结束: %+v", replayed)
	}
	for _, f := range replayed {
		if f.ID <= lastID {
			t.Fatalf("补发了已收到的事件: %+v", f)
		}
	}
	waitFor(t, time.Second, func() bool { return model.calls.Load() == 1 })
}

func TestResumeAfterFinishExactlyLastEvent(t *testing.T) {
	model := scriptNormal("完整的一次回答")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"读完"}`, nil)
	frames := stream.readUntil(t, "message.done")
	if len(frames) == 0 || frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("首连应以 message.done 结束: %+v", frames)
	}
	doneID := frames[len(frames)-1].ID
	resp.Body.Close()

	// 游标取最后一个事件（客户端其实已读完）：必须立即关流，且不重发 done
	resp2, stream2 := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", "",
		map[string]string{"Last-Event-ID": fmt.Sprintf("%d", doneID)})
	got, closed := readAllWithDeadline(t, stream2, 3*time.Second)
	resp2.Body.Close()
	if !closed {
		t.Fatalf("生成已结束且游标在末尾时应立即关流，实际 3 秒内未结束，收到 %+v", got)
	}
	for _, f := range got {
		if f.Name == "message.done" {
			t.Fatalf("客户端已读过终止事件时不应重发: %+v", f)
		}
	}
	// 无 Redis 的单测环境：流不在，走「事件过期」收尾，应给出中文说明
	if len(got) == 0 || got[0].Name != "error" || !strings.Contains(string(got[0].Data), "生成事件已过期") {
		t.Fatalf("过期收尾应发一句中文 error 说明: %+v", got)
	}

	// 游标格式非法：立即按普通错误结束（不挂流）
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/api/v1/conversations/"+conv+"/messages", strings.NewReader(""))
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer unit-test-token")
	req.Header.Set("Last-Event-ID", "not-a-number")
	badResp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer badResp.Body.Close()
	if badResp.StatusCode == http.StatusOK {
		t.Fatal("非法游标不应按 200 开流")
	}
}

func TestResumeBeyondEndClosesPromptly(t *testing.T) {
	model := scriptNormal("又一次完整回答")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"读完"}`, nil)
	frames := stream.readUntil(t, "message.done")
	resp.Body.Close()
	doneID := frames[len(frames)-1].ID

	// 游标远超保留范围：同样必须立即关流
	resp2, stream2 := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", "",
		map[string]string{"Last-Event-ID": fmt.Sprintf("%d", doneID+1000)})
	got, closed := readAllWithDeadline(t, stream2, 3*time.Second)
	resp2.Body.Close()
	if !closed {
		t.Fatalf("游标超出保留范围时应立即关流，实际 3 秒内未结束，收到 %+v", got)
	}
	for _, f := range got {
		if f.Name == "message.done" {
			t.Fatalf("游标超出末尾时不应重发 message.done: %+v", f)
		}
	}
}
