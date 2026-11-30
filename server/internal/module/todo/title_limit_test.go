package todo

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// 接线审查修复的投递用例：超长标题的提醒能发出去（通知标题投递前裁剪）。

// strictNotifier 模拟通知模块的校验：标题超过上限直接拒绝（与真实
// notify.Service 的 title ≤200 校验一致）。裁剪修复前，198–200 字的任务
// 标题加「提醒：」前缀必然超限，退避重试 5 次后放弃、提醒永远发不出。
type strictNotifier struct {
	mu    sync.Mutex
	calls []NotificationIn
}

func (n *strictNotifier) Notify(_ context.Context, _ string, in NotificationIn) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if utf8.RuneCountInString(in.Title) > MaxNotifyTitleRunes {
		return errTitleTooLong{}
	}
	n.calls = append(n.calls, in)
	return nil
}

func (n *strictNotifier) delivered() []NotificationIn {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]NotificationIn(nil), n.calls...)
}

// errTitleTooLong 是通知模块超长标题的拒绝错误。
type errTitleTooLong struct{}

func (errTitleTooLong) Error() string { return "title 必填且不超过 200 字符" }

// TestDeliverTruncatesLongTitle 标题 200 字的任务（通知标题上限也是 200，
// 加「提醒：」前缀必然超限）能正常投递：标题裁到上限以内、前缀保留、
// 不再进入无休止的重试。
func TestDeliverTruncatesLongTitle(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &strictNotifier{}
	s := newTestService(st, notify, nil, now)
	longTitle := strings.Repeat("长", MaxNotifyTitleRunes) // 200 字，任务标题的合法上限
	task := pendingTask("user-a", longTitle, now.Add(-time.Minute))
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByIDAny(context.Background(), task.ID)
	if got.DeliveryStatus != DeliverySent || got.DeliveredCount != 1 {
		t.Fatalf("超长标题的提醒应一次投递成功: status=%s delivered=%d", got.DeliveryStatus, got.DeliveredCount)
	}
	calls := notify.delivered()
	if len(calls) != 1 {
		t.Fatalf("应恰好投递一次，得到 %d", len(calls))
	}
	in := calls[0]
	if n := utf8.RuneCountInString(in.Title); n > MaxNotifyTitleRunes {
		t.Fatalf("通知标题应不超过 %d 字，得到 %d", MaxNotifyTitleRunes, n)
	}
	if !strings.HasPrefix(in.Title, "提醒：") {
		t.Fatalf("前缀应保留: %q", in.Title)
	}
	// 裁掉的是任务标题的尾部，前缀加裁后标题仍是完整内容的前缀
	if in.Title != "提醒："+string([]rune(longTitle)[:MaxNotifyTitleRunes-len([]rune("提醒："))]) {
		t.Fatalf("裁剪应保留任务标题的前缀: %q", in.Title)
	}
}

// TestDeliverFailureLogCarriesReason 投递失败的原因要传给失败记录
// （recordFailure 的 cause 进日志）：这里只验证带原因的失败同样按退避
// 排期、任务不丢，日志内容由 zerolog 输出侧保证。
func TestDeliverFailureLogCarriesReason(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{err: errTitleTooLong{}}
	s := newTestService(st, notify, nil, now)
	task := pendingTask("user-a", "交报告", now.Add(-time.Minute))
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByIDAny(context.Background(), task.ID)
	if got.DeliveryStatus != DeliveryFailed && got.DeliveryStatus != DeliveryScheduled {
		t.Fatalf("失败投递应保持可重试状态: %s", got.DeliveryStatus)
	}
	if got.DeliveryAttempts != 1 || got.NextAttemptAt == nil {
		t.Fatalf("应记一次失败并排期重试: attempts=%d next=%v", got.DeliveryAttempts, got.NextAttemptAt)
	}
}
