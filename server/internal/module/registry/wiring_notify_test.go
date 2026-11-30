package registry

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/module/notify"
	todo "gitee.com/poached-egg666/agentmate/server/internal/module/todo"
)

// 装配层用例（接线点 5）：todo.Notifier ↔ notify.Service 的适配器接上后，
// 到期的待办经一轮投递真的产生一条 reminder_due 站内通知。两侧的 store 都
// 用内存假实现（接口方法名全是导出的，装配层可以实现），不连数据库。

// ---- 假 notify.store：只记录写入 ----

type fakeNotifyStore struct {
	created []notify.Notification
}

func (f *fakeNotifyStore) Create(_ context.Context, n *notify.Notification) error {
	f.created = append(f.created, *n)
	return nil
}

func (f *fakeNotifyStore) FindMergable(_ context.Context, _, _, _ string) (*notify.Notification, error) {
	return nil, nil
}

func (f *fakeNotifyStore) ApplyMerge(_ context.Context, _ string, _, _ string, _ notify.Payload, _ time.Time) error {
	return nil
}

func (f *fakeNotifyStore) GetByID(_ context.Context, _, _ string) (*notify.Notification, error) {
	return nil, nil
}

func (f *fakeNotifyStore) Count(_ context.Context, _ string) (int64, error) { return 0, nil }

func (f *fakeNotifyStore) CountUnread(_ context.Context, _ string) (int64, error) { return 0, nil }

func (f *fakeNotifyStore) List(_ context.Context, _ string, _ bool, _, _ int) ([]notify.Notification, int64, error) {
	return nil, 0, nil
}

func (f *fakeNotifyStore) MarkRead(_ context.Context, _, _ string, _ time.Time) (bool, error) {
	return false, nil
}

func (f *fakeNotifyStore) MarkAllRead(_ context.Context, _ string, _ time.Time) (int64, error) {
	return 0, nil
}

func (f *fakeNotifyStore) Delete(_ context.Context, _, _ string) (bool, error) { return false, nil }

func (f *fakeNotifyStore) Clear(_ context.Context, _ string, _ *time.Time, _ bool) (int64, error) {
	return 0, nil
}

func (f *fakeNotifyStore) TrimOldestRead(_ context.Context, _ string, _ int) (int64, error) {
	return 0, nil
}

func (f *fakeNotifyStore) Cleanup(_ context.Context, _, _, _ time.Time) (int64, error) {
	return 0, nil
}

// ---- 收件箱的 store 方法：装配用例不触达数据，返回零值即可 ----

func (f *fakeNotifyStore) ListInbox(_ context.Context, _ string, _ notify.InboxFilter, _, _ int) ([]notify.Notification, int64, error) {
	return nil, 0, nil
}

func (f *fakeNotifyStore) CountUnarchivedByType(_ context.Context, _ string) ([]notify.TypeCount, error) {
	return nil, nil
}

func (f *fakeNotifyStore) MarkAllInboxRead(_ context.Context, _ string, _ time.Time) (int64, error) {
	return 0, nil
}

func (f *fakeNotifyStore) Archive(_ context.Context, _, _ string, _ time.Time) (bool, error) {
	return false, nil
}

func (f *fakeNotifyStore) Restore(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}

func (f *fakeNotifyStore) Resolve(_ context.Context, _, _ string, _ time.Time, _ string) (bool, error) {
	return false, nil
}

func (f *fakeNotifyStore) ArchiveAll(_ context.Context, _ string, _ notify.InboxFilter, _ time.Time) (int64, error) {
	return 0, nil
}

// ---- 假 todo.store：一条到期任务的最小状态机 ----

type fakeTodoStore struct {
	task    *todo.Task
	claimed bool
}

func (f *fakeTodoStore) Create(_ context.Context, _ *todo.Task) error { return nil }

func (f *fakeTodoStore) GetByID(_ context.Context, _, _ string) (*todo.Task, error) {
	return nil, nil
}

func (f *fakeTodoStore) GetByIDAny(_ context.Context, _ string) (*todo.Task, error) {
	cp := *f.task
	return &cp, nil
}

func (f *fakeTodoStore) List(_ context.Context, _ string, _ todo.ListFilter, _, _ int) ([]todo.Task, int64, error) {
	return nil, 0, nil
}

func (f *fakeTodoStore) Save(_ context.Context, t *todo.Task) error {
	cp := *t
	f.task = &cp
	return nil
}

func (f *fakeTodoStore) Delete(_ context.Context, _, _ string) (bool, error) { return false, nil }

func (f *fakeTodoStore) ReleaseStuckClaims(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func (f *fakeTodoStore) ListDueIDs(_ context.Context, _ time.Time, _ int) ([]string, error) {
	return []string{f.task.ID}, nil
}

func (f *fakeTodoStore) ClaimDelivery(_ context.Context, _ string, now time.Time) (bool, error) {
	if f.claimed {
		return false, nil
	}
	f.claimed = true
	f.task.DeliveryClaimedAt = &now
	return true, nil
}

func (f *fakeTodoStore) MarkSent(_ context.Context, t *todo.Task, _ time.Time) error {
	cp := *t
	f.task = &cp
	return nil
}

func (f *fakeTodoStore) MarkFailed(_ context.Context, _ string, _ time.Time, _ int, _ *time.Time) error {
	return nil
}

func (f *fakeTodoStore) ReleaseClaim(_ context.Context, _ string, _ time.Time) error { return nil }

// TestTodoNotifyWiringDeliversReminderDue 到期任务 → 投递 → notify.Service
// 落库一条 reminder_due：适配器的类型换算（todo.NotificationIn → notify.In）
// 与送达路径整条走通。
func TestTodoNotifyWiringDeliversReminderDue(t *testing.T) {
	nst := &fakeNotifyStore{}
	notifySvc := notify.NewService(nst, nil, zerolog.Nop())

	// 提醒时间取相对当前时刻：已到期但远没到「错过」阈值（10 分钟），
	// 测试不依赖固定日期
	due := time.Now().UTC().Add(-3 * time.Minute)
	userID := "01962000-0000-7000-8000-00000000b002"
	tst := &fakeTodoStore{task: &todo.Task{
		ID:             "01962000-0000-7000-8000-00000000b001",
		UserID:         userID,
		Title:          "给花浇水",
		Notes:          "阳台第二盆",
		RemindAt:       &due,
		Status:         todo.StatusPending,
		DeliveryStatus: todo.DeliveryScheduled,
	}}

	svc := todo.NewService(tst, todoNotifyGateway{inner: notifySvc}, nil, zerolog.Nop())
	if err := svc.RunDeliveryPass(context.Background()); err != nil {
		t.Fatalf("投递一轮失败: %v", err)
	}

	if len(nst.created) != 1 {
		t.Fatalf("应产生一条通知，得到 %d 条", len(nst.created))
	}
	n := nst.created[0]
	if n.Type != "reminder_due" {
		t.Fatalf("通知类型应为 reminder_due，得到 %s", n.Type)
	}
	if n.UserID != userID {
		t.Fatalf("通知应发给任务所有者: %s", n.UserID)
	}
	if n.Title != "提醒：给花浇水" || n.Body != "阳台第二盆" {
		t.Fatalf("标题与正文换算不对: %q / %q", n.Title, n.Body)
	}
	if n.Data == nil {
		t.Fatal("通知应带附加数据")
	}
	data := map[string]any(n.Data)
	if _, ok := data["task_id"]; !ok {
		t.Fatalf("data 应带 task_id: %v", data)
	}
	if missed, ok := data["missed"].(bool); !ok || missed {
		t.Fatalf("刚到期的提醒 missed 应为 false: %v", data["missed"])
	}
	// 投递成功：任务推进到 sent、领取标记清掉
	if tst.task.DeliveryStatus != todo.DeliverySent {
		t.Fatalf("投递成功后任务应为 sent，得到 %s", tst.task.DeliveryStatus)
	}
	if tst.task.DeliveryClaimedAt != nil {
		t.Fatalf("投递成功后领取标记应清掉: %+v", tst.task.DeliveryClaimedAt)
	}
}
