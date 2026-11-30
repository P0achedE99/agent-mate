package chat

import (
	"context"
	"sync"
	"testing"
	"time"

	agentkit "gitee.com/poached-egg666/agentmate/server/internal/agentkit"
)

// confirm_test.go：敏感确认登记（sensitiveConfirms）与确认回调
// （confirmSensitiveTool）的直接单测——并发回答只生效一次、终态后的回答
// 按失效处理、墓碑清理，以及「到期瞬间回答」与「停止与回答同时到达」
// 两条裁决口径。不连任何外部服务。

// settleConfirm 强制把条目落成指定终态（生产里这些终态由确认回调在锁内
// 写入；直接操作是为了覆盖「条目已超时/已停止后回答才到」的时序）。
func settleConfirm(e *pendingConfirm, st confirmStatus) {
	e.mu.Lock()
	e.status = st
	e.settledAt = time.Now()
	e.mu.Unlock()
}

// newConfirmEnv 构造可直接调用的确认回调环境：返回会话 ID、生成参数与回调。
func newConfirmEnv(svc *Service) (string, *genParams, func(context.Context, agentkit.Event) (bool, error)) {
	conv := testID(404)
	p := &genParams{
		conversationID: conv,
		confirms:       newConfirmTracker(),
		act:            &activeGen{conversationID: conv, userID: testUserID, stop: make(chan struct{})},
	}
	return conv, p, svc.confirmSensitiveTool(p)
}

// TestSensitiveConfirmsAnswerLifecycle 正常生命周期：begin 幂等复用在途条目
// → 回答 OK → 重复回答 409。
func TestSensitiveConfirmsAnswerLifecycle(t *testing.T) {
	sc := newSensitiveConfirms()
	conv, call := testID(400), "call-life-1"

	e := sc.begin(conv, call)
	// 事件映射与确认回调都会 begin 同一次确认：pending 时幂等复用同一条目
	if again := sc.begin(conv, call); again != e {
		t.Fatal("pending 状态的重复 begin 应复用现有条目")
	}
	if sc.get(conv, "call-other") != nil {
		t.Fatal("callID 对不上应返回 nil")
	}
	if got := sc.answer(conv, call, true); got != confirmAnswerOK {
		t.Fatalf("首次回答应 OK，得到 %v", got)
	}
	if got := sc.answer(conv, call, false); got != confirmAnswerRepeated {
		t.Fatalf("重复回答应 409（confirmAnswerRepeated），得到 %v", got)
	}
}

// TestSensitiveConfirmsConcurrentAnswer 并发回答只生效一次：其余全部 409。
func TestSensitiveConfirmsConcurrentAnswer(t *testing.T) {
	sc := newSensitiveConfirms()
	conv, call := testID(401), "call-race-1"
	sc.begin(conv, call)

	const n = 16
	results := make([]confirmAnswerResult, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = sc.answer(conv, call, i%2 == 0)
		}(i)
	}
	wg.Wait()
	ok, repeated := 0, 0
	for _, r := range results {
		switch r {
		case confirmAnswerOK:
			ok++
		case confirmAnswerRepeated:
			repeated++
		default:
			t.Fatalf("并发回答不应出现失效结论: %v", r)
		}
	}
	if ok != 1 || repeated != n-1 {
		t.Fatalf("应恰好一次 OK、其余 409，得到 ok=%d repeated=%d", ok, repeated)
	}
}

// TestSensitiveConfirmsSettledAnswerGone 已落终态（超时/停止）的回答按失效
// 处理（HTTP 层转 404/11521），不再接受决定。
func TestSensitiveConfirmsSettledAnswerGone(t *testing.T) {
	sc := newSensitiveConfirms()
	conv := testID(402)

	e := sc.begin(conv, "call-gone-1")
	settleConfirm(e, confirmExpired)
	if got := sc.answer(conv, "call-gone-1", true); got != confirmAnswerGone {
		t.Fatalf("已超时的回答应失效（confirmAnswerGone），得到 %v", got)
	}

	e2 := sc.begin(conv, "call-gone-2")
	settleConfirm(e2, confirmStopped)
	if got := sc.answer(conv, "call-gone-2", false); got != confirmAnswerGone {
		t.Fatalf("已停止的回答应失效（confirmAnswerGone），得到 %v", got)
	}
}

// TestSensitiveConfirmsTombstoneCleanup 墓碑清理：已结束条目超过保留期后，
// begin/answer 触发的清理把它删掉，此后的回答按「不存在」失效。
func TestSensitiveConfirmsTombstoneCleanup(t *testing.T) {
	sc := newSensitiveConfirms()
	conv, call := testID(403), "call-tomb-1"
	e := sc.begin(conv, call)
	sc.answer(conv, call, true)

	// 保留期内：条目还在，重复回答稳定 409
	if sc.get(conv, call) == nil {
		t.Fatal("保留期内墓碑应保留")
	}
	if got := sc.answer(conv, call, false); got != confirmAnswerRepeated {
		t.Fatalf("保留期内重复回答应 409，得到 %v", got)
	}

	// 推进到保留期之外：下一次触发清理的 begin 把它删掉
	e.mu.Lock()
	e.settledAt = time.Now().Add(-confirmTombstoneTTL - time.Minute)
	e.mu.Unlock()
	sc.begin(conv, "call-tomb-2")
	if sc.get(conv, call) != nil {
		t.Fatal("超过保留期的墓碑应被清理")
	}
	if got := sc.answer(conv, call, false); got != confirmAnswerGone {
		t.Fatalf("清理后的回答应按不存在失效，得到 %v", got)
	}
}

// TestConfirmCallbackAnswerBeatsTimeout 到期瞬间回答（回答先落登记、等待方
// 随后才察觉超时）：按用户的决定执行，登记项的裁决不被超时覆盖。
func TestConfirmCallbackAnswerBeatsTimeout(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	conv, p, cb := newConfirmEnv(svc)
	call := "call-expiry-1"

	svc.confirms.begin(conv, call)
	// 回答先于回调的 select 察觉超时送达：登记落「已回答（同意）」
	if got := svc.confirms.answer(conv, call, true); got != confirmAnswerOK {
		t.Fatalf("回答应送达: %v", got)
	}
	approved, err := cb(context.Background(), agentkit.Event{CallID: call})
	if err != nil {
		t.Fatalf("回调不应报错: %v", err)
	}
	if !approved {
		t.Fatal("回答竞态时应以已回答（同意）为准，工具应执行")
	}
	if st := svc.confirms.get(conv, call); st == nil || st.status != confirmAnswered || !st.approved {
		t.Fatalf("登记项应保持已回答状态: %+v", st)
	}
	if got := p.confirms.outcomes[call]; got != confirmApproved {
		t.Fatalf("结果登记应为同意: %v", got)
	}
}

// TestConfirmCallbackAnswerAfterExpiryGone 超时落终态后的迟到回答按失效
// 处理（HTTP 层转 404/11521），工具不被执行。
func TestConfirmCallbackAnswerAfterExpiryGone(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	conv, _, cb := newConfirmEnv(svc)
	call := "call-expiry-2"
	svc.confirms.begin(conv, call)

	// 等待方先察觉超时：ctx 已取消，回调落「已超时」并按拒绝返回
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	approved, err := cb(ctx, agentkit.Event{CallID: call})
	if err != nil {
		t.Fatalf("回调不应报错: %v", err)
	}
	if approved {
		t.Fatal("超时后回调应拒绝执行")
	}
	// 迟到的回答：确认接口必须按失效 404/11521 处理，不能改成接受决定
	if got := svc.confirms.answer(conv, call, true); got != confirmAnswerGone {
		t.Fatalf("超时后的迟到回答应失效（404 口径），得到 %v", got)
	}
}

// TestConfirmCallbackStopAndAnswerRaces 停止与回答同时到达的两种先后：
// 回答先落 → 按用户的决定执行；停止先落 → 按拒绝返回（运行器侧由停止
// 兜底统一回填「已停止」），随后的回答失效、登记项落「已停止」终态。
func TestConfirmCallbackStopAndAnswerRaces(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	conv, p, cb := newConfirmEnv(svc)

	// 回答先落，停止后到：仍按用户的决定执行
	call1 := "call-stop-race-1"
	svc.confirms.begin(conv, call1)
	svc.confirms.answer(conv, call1, true)
	approved, err := cb(context.Background(), agentkit.Event{CallID: call1})
	if err != nil || !approved {
		t.Fatalf("回答先落时应按同意执行: %v %v", approved, err)
	}

	// 停止先落：一律按拒绝返回；随后（迟到的）回答失效
	call2 := "call-stop-race-2"
	svc.confirms.begin(conv, call2)
	p.act.triggerStop()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 生产里停止必然取消运行上下文（回调按 ctx 结束解除等待）
	approved2, err := cb(ctx, agentkit.Event{CallID: call2})
	if err != nil {
		t.Fatalf("回调不应报错: %v", err)
	}
	if approved2 {
		t.Fatal("停止先落时应拒绝执行")
	}
	if got := svc.confirms.answer(conv, call2, true); got != confirmAnswerGone {
		t.Fatalf("停止后的回答应失效，得到 %v", got)
	}
	if st := svc.confirms.get(conv, call2); st == nil || st.status != confirmStopped {
		t.Fatalf("登记项应落「已停止」终态: %+v", st)
	}
}
