// 提醒回到对话（T1）的投递测试：投递成功后经窄接口发主动消息（模板正文、
// 卡片、幂等键）、错过的提醒文案不同、未接线与网关失败都不影响投递结论、
// 重复提醒每次的幂等键不同。全部用假网关与假时钟，不连外部服务。
package todo

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeProactiveGateway 记录 Post 的全部调用。
type fakeProactiveGateway struct {
	calls []ProactiveMessage
	err   error
}

func (g *fakeProactiveGateway) Post(_ context.Context, _ string, in ProactiveMessage) error {
	if g.err != nil {
		return g.err
	}
	g.calls = append(g.calls, in)
	return nil
}

// proactiveHarness 构造带假主动消息网关的投递服务。
func proactiveHarness(st *fakeStore, now time.Time) (*Service, *fakeNotifier, *fakeProactiveGateway) {
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now)
	gw := &fakeProactiveGateway{}
	s.SetProactive(gw)
	return s, notify, gw
}

// TestDeliverProactiveToSourceConversation 提醒送回创建它的会话：正文用
// 固定模板、卡片字段齐全、幂等键 = reminder:<task_id>:<remind_at 毫秒>。
func TestDeliverProactiveToSourceConversation(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	due := now.Add(-time.Minute)
	st := newFakeStore()
	s, notify, gw := proactiveHarness(st, now)
	task := pendingTask("user-a", "交报告", due)
	source := "01970000-0000-7000-8000-00000000c001"
	task.SourceConversationID = &source
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if notify.count() != 1 {
		t.Fatalf("站内通知次数 = %d, 期望 1", notify.count())
	}
	if len(gw.calls) != 1 {
		t.Fatalf("主动消息条数 = %d, 期望 1", len(gw.calls))
	}
	msg := gw.calls[0]
	if msg.ConversationID != source {
		t.Fatalf("落点会话 = %s, 期望来源会话 %s", msg.ConversationID, source)
	}
	if !strings.HasPrefix(msg.Content, "⏰ 提醒：交报告") || !strings.Contains(msg.Content, "备注内容") {
		t.Fatalf("正文模板不对: %q", msg.Content)
	}
	if msg.Card["type"] != "reminder" || msg.Card["task_id"] != task.ID || msg.Card["title"] != "交报告" {
		t.Fatalf("卡片字段不对: %v", msg.Card)
	}
	if missed, _ := msg.Card["missed"].(bool); missed {
		t.Fatal("10 分钟内的提醒卡片 missed 应为 false")
	}
	if msg.Card["repeat"] != false {
		t.Fatalf("卡片 repeat = %v, 期望 false", msg.Card["repeat"])
	}
	actions, _ := msg.Card["actions"].([]string)
	if len(actions) != 3 || actions[0] != "complete" || actions[1] != "snooze_1h" || actions[2] != "snooze_tomorrow" {
		t.Fatalf("卡片 actions 不对: %v", msg.Card["actions"])
	}
	wantKey := "reminder:" + task.ID + ":" + strconv.FormatInt(due.UnixMilli(), 10)
	if msg.DedupeKey != wantKey {
		t.Fatalf("幂等键 = %s, 期望 %s", msg.DedupeKey, wantKey)
	}
	// 投递状态不受主动消息影响
	got, _ := st.GetByIDAny(context.Background(), task.ID)
	if got.DeliveryStatus != DeliverySent {
		t.Fatalf("投递状态 = %s, 期望 sent", got.DeliveryStatus)
	}
}

// TestDeliverProactiveMissedContent 错过的提醒文案带「原定」与人话时间，
// 卡片 missed=true。
func TestDeliverProactiveMissedContent(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	due := now.Add(-time.Hour)
	st := newFakeStore()
	s, _, gw := proactiveHarness(st, now)
	task := pendingTask("user-a", "交报告", due)
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(gw.calls) != 1 {
		t.Fatalf("主动消息条数 = %d, 期望 1", len(gw.calls))
	}
	msg := gw.calls[0]
	if !strings.HasPrefix(msg.Content, "⏰ 错过的提醒：交报告（原定 ") {
		t.Fatalf("错过的提醒文案不对: %q", msg.Content)
	}
	if missed, _ := msg.Card["missed"].(bool); !missed {
		t.Fatal("错过的提醒卡片 missed 应为 true")
	}
}

// TestDeliverProactiveGatewayFailureNoRetry 网关失败不回滚投递结论：站内
// 通知已成功，投递记 sent、不进重试。
func TestDeliverProactiveGatewayFailureNoRetry(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now)
	s.SetProactive(&fakeProactiveGateway{err: errors.New("对话模块不可用")})
	task := pendingTask("user-a", "交报告", now.Add(-time.Minute))
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatalf("投递轮不应因主动消息失败而报错: %v", err)
	}
	got, _ := st.GetByIDAny(context.Background(), task.ID)
	if got.DeliveryStatus != DeliverySent || got.DeliveryAttempts != 0 {
		t.Fatalf("投递状态 = %s/%d, 期望 sent/0（主动消息失败不重试）", got.DeliveryStatus, got.DeliveryAttempts)
	}
}

// TestDeliverProactiveNotWired 未接线：只发站内通知，投递照常成功。
func TestDeliverProactiveNotWired(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{}
	s := newTestService(st, notify, nil, now) // proactive 未接线
	task := pendingTask("user-a", "交报告", now.Add(-time.Minute))
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if notify.count() != 1 {
		t.Fatalf("站内通知次数 = %d, 期望 1", notify.count())
	}
}

// TestDeliverProactiveRepeatDistinctKeys 重复提醒每次到点都发，幂等键随
// remind_at 变化；同一轮重试（同 remind_at）键不变。
func TestDeliverProactiveRepeatDistinctKeys(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	due := now.Add(-time.Minute)
	st := newFakeStore()
	s, notify, gw := proactiveHarness(st, now)
	task := pendingTask("user-a", "晨会", due)
	count := 3
	task.RepeatRule = &RepeatRule{Freq: FreqDaily, Interval: 1, Count: &count}
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	// 第一轮：remind_at = due
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByIDAny(context.Background(), task.ID)
	if got.DeliveryStatus != DeliveryScheduled || got.RemindAt == nil || !got.RemindAt.Equal(due.AddDate(0, 0, 1)) {
		t.Fatalf("重复任务应排期下一轮: status=%s remind=%v", got.DeliveryStatus, got.RemindAt)
	}
	// 第二轮：时间推进到下一轮提醒之后
	s.now = func() time.Time { return due.AddDate(0, 0, 1).Add(time.Minute) }
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if notify.count() != 2 {
		t.Fatalf("站内通知次数 = %d, 期望 2（每次到点都发）", notify.count())
	}
	if len(gw.calls) != 2 {
		t.Fatalf("主动消息条数 = %d, 期望 2", len(gw.calls))
	}
	firstKey := "reminder:" + task.ID + ":" + strconv.FormatInt(due.UnixMilli(), 10)
	secondKey := "reminder:" + task.ID + ":" + strconv.FormatInt(due.AddDate(0, 0, 1).UnixMilli(), 10)
	if gw.calls[0].DedupeKey != firstKey {
		t.Fatalf("第一次幂等键 = %s, 期望 %s", gw.calls[0].DedupeKey, firstKey)
	}
	if gw.calls[1].DedupeKey != secondKey {
		t.Fatalf("第二次幂等键 = %s, 期望 %s（每次到点键不同）", gw.calls[1].DedupeKey, secondKey)
	}
}
