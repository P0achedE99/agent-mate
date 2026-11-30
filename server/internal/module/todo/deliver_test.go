package todo

import (
	"context"
	"sync"
	"testing"
	"time"
)

// TestDeliverClaimMutex 领取互斥：同一到期任务被两个实例（两轮并发投递）
// 竞争时只能被领取一次，通知只发一条。
func TestDeliverClaimMutex(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now)
	task := pendingTask("user-a", "交报告", now.Add(-time.Minute))
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.RunDeliveryPass(context.Background()); err != nil {
				t.Errorf("投递轮失败: %v", err)
			}
		}()
	}
	wg.Wait()

	if notify.count() != 1 {
		t.Fatalf("通知次数 = %d, 期望 1（领取互斥）", notify.count())
	}
	got, _ := st.GetByIDAny(context.Background(), task.ID)
	if got.DeliveryStatus != DeliverySent || got.DeliveredCount != 1 {
		t.Fatalf("投递状态 = %s/%d, 期望 sent/1", got.DeliveryStatus, got.DeliveredCount)
	}
	if got.LastDeliveredAt == nil {
		t.Fatal("成功投递后 last_delivered_at 应有值")
	}
}

// TestDeliverNotificationContent 通知的标题、正文与 data 字段；超过 10 分钟
// 的到期任务标记 missed=true，10 分钟内为 false。
func TestDeliverNotificationContent(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	due := now.Add(-time.Hour) // 到期 1 小时：错过
	st := newFakeStore()
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now)
	task := pendingTask("user-a", "交报告", due)
	task.DueAt = &due
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if notify.count() != 1 {
		t.Fatalf("通知次数 = %d, 期望 1", notify.count())
	}
	in := notify.calls[0]
	if in.Type != "reminder_due" {
		t.Fatalf("通知 type = %s, 期望 reminder_due", in.Type)
	}
	if in.Title != "提醒：交报告" {
		t.Fatalf("通知 title = %s", in.Title)
	}
	if in.Body != "备注内容" {
		t.Fatalf("通知 body = %s", in.Body)
	}
	if in.Data["task_id"] != task.ID {
		t.Fatalf("通知 task_id = %v", in.Data["task_id"])
	}
	if missed, _ := in.Data["missed"].(bool); !missed {
		t.Fatal("超过 10 分钟的提醒应标记 missed=true")
	}
	if id := in.Data["due_at"]; id != due.Format(time.RFC3339) {
		t.Fatalf("通知 due_at = %v", in.Data["due_at"])
	}

	// 10 分钟内：missed=false
	st2 := newFakeStore()
	notify2 := &fakeNotifier{}
	s2 := newTestService(st2, notify2, nil, now)
	task2 := pendingTask("user-a", "喝水", now.Add(-5*time.Minute))
	if err := st2.Create(context.Background(), task2); err != nil {
		t.Fatal(err)
	}
	if err := s2.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if missed, _ := notify2.calls[0].Data["missed"].(bool); missed {
		t.Fatal("10 分钟内的提醒不应标记 missed")
	}
}

// TestDeliverNotWiredMarkedFailed Notifier 未接线：投递记为失败走重试，
// 任务不丢（第一次失败退避 1 分钟）。
func TestDeliverNotWiredMarkedFailed(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	s := newTestService(st, nil, nil, now) // notify 为 nil
	task := pendingTask("user-a", "交报告", now.Add(-time.Minute))
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByIDAny(context.Background(), task.ID)
	if got.DeliveryStatus != DeliveryFailed {
		t.Fatalf("投递状态 = %s, 期望 failed", got.DeliveryStatus)
	}
	if got.DeliveryAttempts != 1 {
		t.Fatalf("尝试次数 = %d, 期望 1", got.DeliveryAttempts)
	}
	if got.NextAttemptAt == nil || !got.NextAttemptAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("下次重试 = %v, 期望 %s", got.NextAttemptAt, now.Add(time.Minute))
	}
	// 退避到期后重试：任务没有丢，第二次仍会尝试
	s.now = func() time.Time { return now.Add(time.Minute) }
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetByIDAny(context.Background(), task.ID)
	if got.DeliveryAttempts != 2 {
		t.Fatalf("退避到期后未重试，尝试次数 = %d", got.DeliveryAttempts)
	}
}

// TestDeliverBackoffAndCap 失败退避：1、5、15、60 分钟递进；第 5 次失败后
// next_attempt_at 清空、不再自动重试。
func TestDeliverBackoffAndCap(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{err: context.DeadlineExceeded}
	s := newTestService(st, notify, nil, now)
	task := pendingTask("user-a", "交报告", now.Add(-time.Minute))
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}

	wantBackoff := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 60 * time.Minute}
	cur := now
	for i, want := range wantBackoff {
		if err := s.RunDeliveryPass(context.Background()); err != nil {
			t.Fatal(err)
		}
		got, _ := st.GetByIDAny(context.Background(), task.ID)
		if got.DeliveryAttempts != i+1 {
			t.Fatalf("第 %d 轮后尝试次数 = %d, 期望 %d", i+1, got.DeliveryAttempts, i+1)
		}
		wantNext := cur.Add(want)
		if got.NextAttemptAt == nil || !got.NextAttemptAt.Equal(wantNext) {
			t.Fatalf("第 %d 次失败的下次重试 = %v, 期望 %s", i+1, got.NextAttemptAt, wantNext)
		}
		cur = wantNext
		// 时间推进到退避到期再跑下一轮
		s.now = func() time.Time { return cur }
	}
	// 第 5 次失败：达到上限，不再排期
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByIDAny(context.Background(), task.ID)
	if got.DeliveryAttempts != 5 || got.NextAttemptAt != nil {
		t.Fatalf("第 5 次失败后 attempts/next = %d/%v, 期望 5/<nil>", got.DeliveryAttempts, got.NextAttemptAt)
	}
	if notify.count() != 5 {
		t.Fatalf("总投递尝试 = %d, 期望 5", notify.count())
	}
	// 时间再走，也不该再被领取（用户手动 snooze 或改时间才重新触发）
	s.now = func() time.Time { return cur.Add(2 * time.Hour) }
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if notify.count() != 5 {
		t.Fatalf("超过上限后仍被投递，次数 = %d", notify.count())
	}
}

// TestDeliverSkipsCompleted 完成、取消或删除的任务不再投递。
func TestDeliverSkipsCompleted(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now)

	done := mustCreate(t, s, "user-a", TaskCreateRequest{
		Title:    "已完成的事",
		RemindAt: flexTime{Set: true, Value: now.Add(-time.Minute)},
	})
	if _, err := s.Complete(context.Background(), "user-a", done.ID); err != nil {
		t.Fatal(err)
	}

	cancelled := pendingTask("user-a", "已取消的事", now.Add(-time.Minute))
	cancelled.Status = StatusCancelled
	if err := st.Create(context.Background(), cancelled); err != nil {
		t.Fatal(err)
	}

	deleted := pendingTask("user-a", "已删除的事", now.Add(-time.Minute))
	if err := st.Create(context.Background(), deleted); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(context.Background(), "user-a", deleted.ID); err != nil {
		t.Fatal(err)
	}

	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if notify.count() != 0 {
		t.Fatalf("完成/取消/删除的任务被投递，次数 = %d", notify.count())
	}
}

// TestDeliverStuckClaimReleased 领取超过 5 分钟未结束由同一任务释放，
// 释放后任务可以被重新领取投递；5 分钟内的领取标记不动。
func TestDeliverStuckClaimReleased(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now)
	task := pendingTask("user-a", "交报告", now.Add(-time.Minute))
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	claimed := now.Add(-6 * time.Minute) // 模拟 6 分钟前领取后崩溃的实例
	task.DeliveryClaimedAt = &claimed
	if err := st.Save(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	fresh := now.Add(-2 * time.Minute) // 5 分钟内的领取标记不该被释放
	task2 := pendingTask("user-a", "喝水", now.Add(-time.Minute))
	task2.DeliveryClaimedAt = &fresh
	if err := st.Create(context.Background(), task2); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if notify.count() != 1 {
		t.Fatalf("通知次数 = %d, 期望 1（只投递被释放的那条）", notify.count())
	}
	if notify.calls[0].Title != "提醒：交报告" {
		t.Fatalf("投递的不是被释放的任务: %s", notify.calls[0].Title)
	}
	got, _ := st.GetByIDAny(context.Background(), task2.ID)
	if got.DeliveryClaimedAt == nil || !got.DeliveryClaimedAt.Equal(fresh) {
		t.Fatalf("5 分钟内的领取标记不应被释放: %v", got.DeliveryClaimedAt)
	}
}

// TestDeliverRepeatAdvancement 重复任务投递成功后按规则推进，due_at 保持
// 原来的提前量。
func TestDeliverRepeatAdvancement(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now)

	// remind 比 due 提前 30 分钟
	daily := mustCreate(t, s, "user-a", TaskCreateRequest{
		Title:      "吃维生素",
		DueAt:      tp(now.Add(time.Hour)),
		RemindAt:   flexTime{Set: true, Value: now.Add(30 * time.Minute)},
		RepeatRule: &RepeatRule{Freq: FreqDaily},
	})
	// 手动把任务拨到已到期（remind 与 due 一起拨，保持 30 分钟提前量）
	r, _ := st.GetByIDAny(context.Background(), daily.ID)
	r.RemindAt = tp(now.Add(-time.Minute))
	r.DueAt = tp(now.Add(29 * time.Minute))
	if err := st.Save(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByIDAny(context.Background(), daily.ID)
	if got.DeliveryStatus != DeliveryScheduled {
		t.Fatalf("重复任务投递后应回到 scheduled, 实际 %s", got.DeliveryStatus)
	}
	// 从当前 remind_at（now-1min）推进一天；due 保持 30 分钟提前量
	wantRemind := now.Add(-time.Minute).Add(24 * time.Hour)
	wantDue := wantRemind.Add(30 * time.Minute)
	if got.RemindAt == nil || !got.RemindAt.Equal(wantRemind) {
		t.Fatalf("下一轮 remind_at = %v, 期望 %s（保持提前量）", got.RemindAt, wantRemind)
	}
	if got.DueAt == nil || !got.DueAt.Equal(wantDue) {
		t.Fatalf("下一轮 due_at = %v, 期望 %s", got.DueAt, wantDue)
	}
	if got.DeliveredCount != 1 || got.LastDeliveredAt == nil {
		t.Fatalf("投递计数 = %d, last = %v", got.DeliveredCount, got.LastDeliveredAt)
	}
	// 尝试计数清零：下一轮是全新的投递
	if got.DeliveryAttempts != 0 || got.NextAttemptAt != nil {
		t.Fatalf("下一轮 attempts/next = %d/%v, 期望 0/<nil>", got.DeliveryAttempts, got.NextAttemptAt)
	}
}

// TestDeliverRepeatCountExhausted count 用尽后不再排期、不再投递。
func TestDeliverRepeatCountExhausted(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now)
	counted := mustCreate(t, s, "user-a", TaskCreateRequest{
		Title:      "只提醒两次",
		RemindAt:   flexTime{Set: true, Value: now.Add(-2 * time.Hour)},
		RepeatRule: &RepeatRule{Freq: FreqDaily, Count: intPtr(2)},
	})
	// 第一次投递（提醒时间 2 小时前，missed 但不影响）
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	row, _ := st.GetByIDAny(context.Background(), counted.ID)
	if row.DeliveryStatus != DeliveryScheduled || row.DeliveredCount != 1 {
		t.Fatalf("第一次投递后 = %s/%d, 期望 scheduled/1", row.DeliveryStatus, row.DeliveredCount)
	}
	// 时间推进一天：第二次投递（第 2 次，恰好用尽 count=2）
	s.now = func() time.Time { return now.Add(24 * time.Hour) }
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	row, _ = st.GetByIDAny(context.Background(), counted.ID)
	if row.DeliveryStatus != DeliverySent || row.DeliveredCount != 2 {
		t.Fatalf("第二次投递后 = %s/%d, 期望 sent/2", row.DeliveryStatus, row.DeliveredCount)
	}
	// 第三次不应再有通知
	before := notify.count()
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if notify.count() != before {
		t.Fatal("count 用尽后不应再投递")
	}
}

// TestDeliverRepeatUntilBlocks 下一次超过 until 时不排期，保持 sent。
func TestDeliverRepeatUntilBlocks(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now)
	until := now.Add(2 * time.Hour)
	limited := mustCreate(t, s, "user-a", TaskCreateRequest{
		Title:      "到今晚为止",
		RemindAt:   flexTime{Set: true, Value: now.Add(-time.Minute)},
		RepeatRule: &RepeatRule{Freq: FreqDaily, Until: tp(until)},
	})
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	row, _ := st.GetByIDAny(context.Background(), limited.ID)
	if row.DeliveryStatus != DeliverySent {
		t.Fatalf("超过 until 后应保持 sent, 实际 %s", row.DeliveryStatus)
	}
	if row.RemindAt == nil || !row.RemindAt.Equal(now.Add(-time.Minute)) {
		t.Fatalf("不排期时 remind_at 不应被推进: %v", row.RemindAt)
	}
	if notify.count() != 1 {
		t.Fatalf("通知次数 = %d, 期望 1", notify.count())
	}
}
