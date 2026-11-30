package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"github.com/rs/zerolog"
)

func zerologNop() zerolog.Logger { return zerolog.Nop() }

// msgs2List 把假仓储里的消息拍成切片（并发安全副本）。
func (f *fakeStore) msgs2List() []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Message, 0, len(f.msgs))
	for _, m := range f.msgs {
		out = append(out, *m)
	}
	return out
}

// 这里覆盖审查修复的收尾健壮性（panic/落库失败/数据库挂起/整体超时）、
// E7 接入进行中的回答、P1-3 编辑首条后的上下文、构链性能与事件中枢并发。

// collectSink 把流式帧收进带缓冲通道的 Sink，供后台生成与 E7 接入的断言。
type collectSink struct {
	ch     chan sseFrame
	gone   chan struct{}
	closed bool
	mu     sync.Mutex
}

func newCollectSink() *collectSink {
	return &collectSink{ch: make(chan sseFrame, 256), gone: make(chan struct{})}
}

func (s *collectSink) Event(id uint64, name string, data any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.ch <- sseFrame{ID: id, Name: name, Data: func() json.RawMessage {
		b, _ := json.Marshal(data)
		return b
	}()}
	return nil
}

func (s *collectSink) ClientGone() <-chan struct{} { return s.gone }

func (s *collectSink) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	close(s.gone)
}

// drainFrames 在限时内读取 sink 通道直到终止事件或 EOF。
func drainFrames(t *testing.T, ch chan sseFrame, terminal string, d time.Duration) []sseFrame {
	t.Helper()
	var out []sseFrame
	deadline := time.After(d)
	for {
		select {
		case f, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, f)
			if f.Name == terminal {
				return out
			}
		case <-deadline:
			return out
		}
	}
}

// ---- P1-3：编辑首条消息重发后继续追问，旧问答不进上下文 ----

func TestEditFirstMessageContextIsolation(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	// 旧问答：u1 → a1（u1 无父消息、未标记根——存量数据形态）
	u1 := Message{ID: testID(5001), ConversationID: conv.ID, Role: RoleUser, Content: "旧问题", UserID: testUserID, Status: StatusCompleted}
	a1 := Message{ID: testID(5002), ConversationID: conv.ID, Role: RoleAssistant, Content: "旧回答", UserID: testUserID, Status: StatusCompleted, ParentMessageID: strPtrOf(u1.ID)}
	// 编辑首条重发产生的新根：u2（无父消息、is_root=true）→ a2
	u2 := Message{ID: testID(5003), ConversationID: conv.ID, Role: RoleUser, Content: "新问题", UserID: testUserID, Status: StatusCompleted, IsRoot: true}
	a2 := Message{ID: testID(5004), ConversationID: conv.ID, Role: RoleAssistant, Content: "新回答", UserID: testUserID, Status: StatusCompleted, ParentMessageID: strPtrOf(u2.ID)}
	// 追问：u3 → a2
	u3 := Message{ID: testID(5005), ConversationID: conv.ID, Role: RoleUser, Content: "追问", UserID: testUserID, Status: StatusCompleted, ParentMessageID: strPtrOf(a2.ID)}
	for _, m := range []Message{u1, a1, u2, a2, u3} {
		_ = st.InsertMessage(ctx, &m)
	}

	p := genParams{
		userID:         testUserID,
		conversationID: conv.ID,
		anchorID:       u3.ID,
		agent:          &ag.profile,
	}
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	// 期望：system + 新问题 + 新回答 + 追问（不含旧问答）
	var got []string
	for _, m := range msgs[1:] {
		got = append(got, m.Content)
	}
	want := []string{"新问题", "新回答", "追问"}
	if len(got) != len(want) {
		t.Fatalf("上下文应为 %v，得到 %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("上下文应为 %v，得到 %v", want, got)
		}
	}
}

func TestEditFirstMessageViaSendMessageMarksRoot(t *testing.T) {
	model := scriptNormal("编辑后的回答")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	ctx := context.Background()
	// 预置首条问答
	u1 := Message{ID: testID(5101), ConversationID: conv, Role: RoleUser, Content: "第一问", UserID: testUserID, Status: StatusCompleted}
	a1 := Message{ID: testID(5102), ConversationID: conv, Role: RoleAssistant, Content: "第一答", UserID: testUserID, Status: StatusCompleted, ParentMessageID: strPtrOf(u1.ID)}
	_ = h.store.InsertMessage(ctx, &u1)
	_ = h.store.InsertMessage(ctx, &a1)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		fmt.Sprintf(`{"content":"编辑后的第一问","edit_of":%q}`, u1.ID), nil)
	frames := stream.readUntil(t, "message.done")
	resp.Body.Close()
	if len(frames) == 0 {
		t.Fatal("编辑重发应有完整事件流")
	}
	// 新用户消息应是根（无父消息且 is_root=true）
	var newUserID string
	for _, m := range h.store.msgs2List() {
		if m.Role == RoleUser && m.Content == "编辑后的第一问" {
			newUserID = m.ID
		}
	}
	if newUserID == "" {
		t.Fatal("编辑后的用户消息没落库")
	}
	nu := h.store.msg(newUserID)
	if nu.ParentMessageID != nil || !nu.IsRoot {
		t.Fatalf("编辑首条重发的新消息应标记为根: %+v", nu)
	}
	// 之后追问的上下文不含旧问答
	seen := model.lastSeenMsgs()
	for _, m := range seen {
		if m.Role == llmtypes.RoleUser && m.Content == "第一问" {
			t.Fatal("上下文不应包含被替换的旧问题")
		}
	}
}

// ---- 收尾健壮性：panic / 落库失败 / 数据库挂起 / 整体超时 ----

func TestGenerationPanicMarksMessageFailed(t *testing.T) {
	model := &fakeModel{panicOnCall: "注入的模型异常"}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"会炸"}`, nil)
	frames := stream.readUntil(t, "error")
	resp.Body.Close()
	if len(frames) == 0 || frames[len(frames)-1].Name != "error" {
		t.Fatalf("panic 后应以 error 事件收尾: %+v", frames)
	}
	if !strings.Contains(string(frames[len(frames)-1].Data), "生成过程出现异常") {
		t.Fatalf("错误说明不符: %+v", frames)
	}
	waitFor(t, 2*time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusFailed
	})
}

func TestGenerationPersistFailureSendsError(t *testing.T) {
	model := scriptNormal("保存会失败")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	h.store.failUpdateMsg = true
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"内容"}`, nil)
	frames := stream.readUntil(t, "error")
	resp.Body.Close()
	if len(frames) == 0 || frames[len(frames)-1].Name != "error" {
		t.Fatalf("落库失败应以 error 收尾: %+v", frames)
	}
	if !strings.Contains(string(frames[len(frames)-1].Data), "生成结果保存失败") {
		t.Fatalf("错误说明不符: %+v", frames)
	}
	for _, f := range frames {
		if f.Name == "message.done" {
			t.Fatal("落库失败不应发 message.done")
		}
	}
}

func TestGenerationPersistHangTimesOut(t *testing.T) {
	model := scriptNormal("保存会挂起")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	h.store.blockUpdateMsg = make(chan struct{})
	h.svc.finalizeTimeout = 200 * time.Millisecond
	start := time.Now()
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"内容"}`, nil)
	frames := stream.readUntil(t, "error")
	resp.Body.Close()
	if len(frames) == 0 || frames[len(frames)-1].Name != "error" {
		t.Fatalf("收尾挂起超时后应以 error 收尾: %+v", frames)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("收尾超时应快速结束，实际 %v", elapsed)
	}
}

func TestGenerationTimeoutIsFailedNotStopped(t *testing.T) {
	old := genTimeout
	genTimeout = 200 * time.Millisecond
	t.Cleanup(func() { genTimeout = old })

	// 模型挂起到整体上限：收到的应是「生成超时」的失败收尾，不是 cancelled
	model := &fakeModel{block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("慢慢想")}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"慢慢想"}`, nil)
	frames := stream.readUntil(t, "error")
	resp.Body.Close()
	if len(frames) == 0 || frames[len(frames)-1].Name != "error" {
		t.Fatalf("整体超时应以 error 收尾: %+v", frames)
	}
	if !strings.Contains(string(frames[len(frames)-1].Data), "生成超时") {
		t.Fatalf("超时说明不符: %+v", frames)
	}
	waitFor(t, 2*time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusFailed
	})
	// 生成锁已释放：可以再次发起
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()
}

// ---- E7：接入进行中的回答 ----

func TestE7AttachToRunningGeneration(t *testing.T) {
	model := &fakeModel{block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{
		llmtypes.MessageStart("fake-chat-model"),
		llmtypes.ContentDelta("前半"),
		llmtypes.ContentDelta("后半"),
		llmtypes.FinishEvent(llmtypes.FinishStop, nil),
	}}
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	_, first := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"两台设备"}`, nil)
	// 第一台设备读到 message.start 即挂起读取（不关闭连接）
	ctx := context.Background()

	// 等生成登记出现后，第二台设备接入
	assistantID := ""
	waitFor(t, 2*time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		if m != nil {
			assistantID = m.ID
		}
		return assistantID != "" && h.svc.actives.get(conv) != nil
	})
	if assistantID == "" {
		t.Fatal("助手消息应已落库")
	}
	sink2 := newCollectSink()
	done2 := make(chan error, 1)
	go func() {
		done2 <- h.svc.StreamMessage(ctx, testUserID, conv, assistantID, "", func() (Sink, error) { return sink2, nil })
	}()

	// 接入后先确认从 message.start 开始补发（模型还挂着，历史帧应立即到达）
	var frames []sseFrame
	deadline := time.After(3 * time.Second)
for1:
	for {
		select {
		case f := <-sink2.ch:
			frames = append(frames, f)
			if f.Name == "message.start" || len(frames) >= 2 {
				break for1
			}
		case <-deadline:
			t.Fatal("接入应在限时内收到补发帧")
		}
	}
	if frames[0].Name != "message.start" {
		t.Fatalf("接入应从 message.start 开始补发: %+v", frames)
	}
	// 放行模型：两台设备都应尾随到 message.done
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()
for2:
	for {
		select {
		case f := <-sink2.ch:
			frames = append(frames, f)
			if f.Name == "message.done" {
				break for2
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("接入应尾随到 message.done: %+v", frames)
		}
	}
	if err := <-done2; err != nil {
		t.Fatalf("接入流不应报错: %v", err)
	}
	sink2.close()
	first.readUntil(t, "message.done")
}

func TestE7FinishedMessageOnlyTerminal(t *testing.T) {
	model := scriptNormal("已经完成")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"问"}`, nil)
	stream.readUntil(t, "message.done")
	resp.Body.Close()
	m := h.store.firstAssistantMsg()
	if m == nil {
		t.Fatal("助手消息应存在")
	}
	// 单测无 Redis：事件流视为已过期 → 只收到一个 message.done
	sink := newCollectSink()
	err := h.svc.StreamMessage(context.Background(), testUserID, conv, m.ID, "", func() (Sink, error) { return sink, nil })
	if err != nil {
		t.Fatal(err)
	}
	frames := drainFrames(t, sink.ch, "message.done", 2*time.Second)
	if len(frames) != 1 || frames[0].Name != "message.done" {
		t.Fatalf("过期流应只发一个终止事件: %+v", frames)
	}
}

func TestE7OwnershipAndRole(t *testing.T) {
	model := scriptNormal("x")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"问"}`, nil)
	stream.readUntil(t, "message.done")
	resp.Body.Close()
	m := h.store.firstAssistantMsg()

	// 其他用户 → 404
	err := h.svc.StreamMessage(context.Background(), testOtherID, conv, m.ID, "", func() (Sink, error) {
		t.Fatal("不应开流")
		return nil, nil
	})
	if errs.From(err).HTTP != 404 {
		t.Fatalf("非本人会话应 404，得到 %v", err)
	}
	// 用户消息不能接入 → 404
	userMsgs := h.store.msgs2List()
	var uid string
	for _, mm := range userMsgs {
		if mm.Role == RoleUser {
			uid = mm.ID
		}
	}
	err = h.svc.StreamMessage(context.Background(), testUserID, conv, uid, "", func() (Sink, error) {
		t.Fatal("不应开流")
		return nil, nil
	})
	if errs.From(err).HTTP != 404 {
		t.Fatalf("用户消息接入应 404，得到 %v", err)
	}
}

// ---- 构链性能：上千条消息的会话 ----

func TestBranchChainScale(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	const n = 1500
	prev := ""
	for i := 0; i < n; i++ {
		role := RoleUser
		content := fmt.Sprintf("问题 %d", i)
		if i%2 == 1 {
			role = RoleAssistant
			content = fmt.Sprintf("回答 %d", i)
		}
		m := Message{ID: testID(6000 + i), ConversationID: conv.ID, Role: role, Content: content,
			UserID: testUserID, Status: StatusCompleted}
		if prev != "" {
			m.ParentMessageID = strPtrOf(prev)
		}
		_ = st.InsertMessage(ctx, &m)
		prev = m.ID
	}
	start := time.Now()
	p := genParams{userID: testUserID, conversationID: conv.ID, anchorID: prev, agent: &ag.profile}
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	t.Logf("1500 条消息构链+取正文耗时 %v（消息数 %d）", elapsed, len(msgs))
	if elapsed > 2*time.Second {
		t.Fatalf("构链不应超过秒级（内存实现），实际 %v", elapsed)
	}
}

// ---- 事件中枢并发：发布/退订/关闭同时进行，不得 panic 或死锁 ----

func TestHubConcurrentPublishUnsubscribeClose(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 30; i++ {
			hub := newGenHub(nil, "", time.Millisecond, zerologNop())
			var wg sync.WaitGroup
			for w := 0; w < 8; w++ {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					subs := make([]*genSubscriber, 4)
					for j := range subs {
						subs[j] = hub.subscribe()
					}
					// 每个订阅者都要有人消费，否则投递背压（2 秒超时）
					// 会把整个用例拖满
					var readers sync.WaitGroup
					for j := range subs {
						readers.Add(1)
						go func(sub *genSubscriber) {
							defer readers.Done()
							for range sub.ch {
							}
						}(subs[j])
					}
					var inner sync.WaitGroup
					for k := 0; k < 3; k++ {
						inner.Add(1)
						go func() {
							defer inner.Done()
							for f := 0; f < 200; f++ {
								hub.publish("message.delta", textDeltaData{Delta: "x"})
							}
						}()
					}
					for j := range subs {
						if j%2 == 0 {
							hub.unsubscribe(subs[j])
						}
					}
					inner.Wait()
					hub.close()
					hub.close() // 幂等
					for j := 1; j < len(subs); j += 2 {
						hub.unsubscribe(subs[j]) // 关闭后再次退订应安全
					}
					readers.Wait()
					// 已关闭的中枢订阅：返回已关闭通道，不悬挂
					sub := hub.subscribe()
					select {
					case _, ok := <-sub.ch:
						if ok {
							t.Error("已关闭中枢的新订阅通道应立即关闭")
						}
					default:
						t.Error("已关闭中枢的新订阅通道应立即关闭")
					}
				}(w)
			}
			wg.Wait()
		}
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("中枢并发压测超时（疑似死锁）")
	}
}
