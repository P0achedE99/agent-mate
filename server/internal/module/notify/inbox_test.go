package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// inbox_test.go：收件箱的业务规则用例（内存假实现，不连数据库）。分类
// 映射、动作清单、排序置顶、summary 口径、归档语义与动作分发在这里钉死；
// SQL 行为（CASE 排序、FILTER 计数、NOT 归档条件）在 integration_test.go
// 的真库用例里验证。

// ---- 假网关：记录调用并按注入返回错误 ----

type snoozeCall struct {
	taskID  string
	minutes int
}

type fakeReminders struct {
	completed []string
	snoozed   []snoozeCall
	err       error
}

func (f *fakeReminders) CompleteTask(_ context.Context, _, taskID string) error {
	if f.err != nil {
		return f.err
	}
	f.completed = append(f.completed, taskID)
	return nil
}

func (f *fakeReminders) SnoozeReminder(_ context.Context, _, taskID string, minutes int) error {
	if f.err != nil {
		return f.err
	}
	f.snoozed = append(f.snoozed, snoozeCall{taskID: taskID, minutes: minutes})
	return nil
}

type confirmCall struct {
	conversationID string
	callID         string
	approve        bool
}

type fakeConfirms struct {
	calls []confirmCall
	err   error
}

func (f *fakeConfirms) Confirm(_ context.Context, _, conversationID, callID string, approve bool) error {
	if f.err != nil {
		return f.err
	}
	f.calls = append(f.calls, confirmCall{conversationID: conversationID, callID: callID, approve: approve})
	return nil
}

// newInboxService 组装带假网关的收件箱服务。
func newInboxService(st store, r *fakeReminders, c *fakeConfirms) *Service {
	svc := newTestService(st, nil)
	if r != nil {
		svc.SetReminderGateway(r)
	}
	if c != nil {
		svc.SetConfirmGateway(c)
	}
	return svc
}

// putInboxRow 直插一条通知（绕过软上限统计，测试只关心行本身）。
func putInboxRow(t *testing.T, st store, n Notification) Notification {
	t.Helper()
	if n.ID == "" {
		n.ID = newTestID(t)
	}
	if n.CreatedAt.IsZero() {
		n.CreatedAt = fixedNow
	}
	if err := st.Create(context.Background(), &n); err != nil {
		t.Fatalf("写入测试通知失败: %v", err)
	}
	return n
}

// newTestID 生成不重复的 ID（uuid v7）。
func newTestID(t *testing.T) string {
	t.Helper()
	return idgen.NewID()
}

// ---- 分类映射 ----

func TestKindOfMapsKnownTypes(t *testing.T) {
	cases := map[string]string{
		TypeReminderDue:        KindReminder,
		TypeConfirmRequired:    KindConfirm,
		TypeAutomationFinished: KindAutomation,
		TypeSubagentReport:     KindFeed,
		TypeBudgetAlert:        KindNotice, // 未登记映射的已知类型按通用通知
		TypeSystem:             KindNotice,
		"something_new":        KindNotice, // 开放字符串：未知类型一律通用通知
	}
	for typ, want := range cases {
		if got := KindOf(typ); got != want {
			t.Fatalf("KindOf(%q) = %q，想要 %q", typ, got, want)
		}
	}
}

// ---- 动作清单 ----

func TestInboxActionsByTypeAndState(t *testing.T) {
	st := newFakeStore()
	svc := newInboxService(st, nil, nil)
	ctx := context.Background()

	reminder := putInboxRow(t, st, Notification{UserID: "u1", Type: TypeReminderDue,
		Title: "提醒", Data: Payload{"task_id": "t-1"}})
	confirm := putInboxRow(t, st, Notification{UserID: "u1", Type: TypeConfirmRequired,
		Title: "确认", Data: Payload{"conversation_id": "c-1", "call_id": "k-1"}})
	plain := putInboxRow(t, st, Notification{UserID: "u1", Type: TypeBudgetAlert, Title: "预算"})

	got, err := svc.ListInbox(ctx, "u1", InboxFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("列表失败: %v", err)
	}
	for _, item := range got.List {
		switch item.ID {
		case reminder.ID:
			if item.Kind != KindReminder || item.State != InboxStateOpen ||
				item.Actions[0] != InboxActionComplete || item.Actions[1] != InboxActionSnooze {
				t.Fatalf("提醒项形状不对: %+v", item)
			}
		case confirm.ID:
			if item.Kind != KindConfirm || item.State != InboxStateOpen ||
				item.Actions[0] != InboxActionApprove || item.Actions[1] != InboxActionReject {
				t.Fatalf("待确认项形状不对: %+v", item)
			}
		case plain.ID:
			if item.Kind != KindNotice || len(item.Actions) != 0 {
				t.Fatalf("普通通知没有动作: %+v", item)
			}
		}
	}

	// 已处理的没有动作
	if _, err := st.Resolve(ctx, "u1", reminder.ID, fixedNow, ResolutionDone); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.ListInbox(ctx, "u1", InboxFilter{State: InboxStateResolved}, 1, 20)
	if len(got.List) != 1 || got.List[0].ID != reminder.ID || len(got.List[0].Actions) != 0 {
		t.Fatalf("已处理的项没有动作: %+v", got.List)
	}
}

// ---- 列表排序与筛选 ----

func TestInboxListPutsUrgentFirst(t *testing.T) {
	st := newFakeStore()
	svc := newInboxService(st, nil, nil)
	uid := "u1"
	// 旧提醒、更旧的系统通知、新的自动化结果、最新确认；确认与提醒置顶
	putInboxRow(t, st, Notification{ID: "id-reminder", UserID: uid, Type: TypeReminderDue,
		Title: "提醒", CreatedAt: fixedNow.Add(-3 * time.Hour)})
	putInboxRow(t, st, Notification{ID: "id-system", UserID: uid, Type: TypeSystem,
		Title: "系统", CreatedAt: fixedNow.Add(-4 * time.Hour)})
	putInboxRow(t, st, Notification{ID: "id-auto", UserID: uid, Type: TypeAutomationFinished,
		Title: "自动化", CreatedAt: fixedNow.Add(-1 * time.Hour)})
	putInboxRow(t, st, Notification{ID: "id-confirm", UserID: uid, Type: TypeConfirmRequired,
		Title: "确认", CreatedAt: fixedNow.Add(-2 * time.Hour)})

	got, err := svc.ListInbox(context.Background(), uid, InboxFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("列表失败: %v", err)
	}
	want := []string{"id-confirm", "id-reminder", "id-auto", "id-system"}
	for i, id := range want {
		if got.List[i].ID != id {
			t.Fatalf("第 %d 项应是 %s，得到 %s（全列表 %v）", i, id, got.List[i].ID, got.List)
		}
	}

	// kind=notice 只含映射表没登记的类型
	got, _ = svc.ListInbox(context.Background(), uid, InboxFilter{Kind: KindNotice}, 1, 20)
	if got.Total != 1 || got.List[0].Type != TypeSystem {
		t.Fatalf("notice 只应含未登记映射的 system，got %d", got.Total)
	}
	for _, item := range got.List {
		if _, mapped := typeKinds[item.Type]; mapped {
			t.Fatalf("notice 不应含已登记类型 %s", item.Type)
		}
	}
	// kind=confirm 只看待确认；state=archived 只看已归档
	got, _ = svc.ListInbox(context.Background(), uid, InboxFilter{Kind: KindConfirm}, 1, 20)
	if got.Total != 1 || got.List[0].Type != TypeConfirmRequired {
		t.Fatalf("kind=confirm 应 1 条: %+v", got.List)
	}
	// unread_count 与筛选无关（口径与 /notifications 一致）
	if got.UnreadCount != 4 {
		t.Fatalf("unread_count 应是全量未读 4，got %d", got.UnreadCount)
	}
}

// ---- summary ----

func TestInboxSummaryCounts(t *testing.T) {
	st := newFakeStore()
	svc := newInboxService(st, nil, nil)
	uid := "u1"
	// 2 条提醒（1 条已处理）、2 条待确认（1 条已归档）、1 条自动化、1 条系统（已读）
	resolvedAt := fixedNow
	putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue, Title: "r1"})
	putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue, Title: "r2",
		ResolvedAt: &resolvedAt, Resolution: strPtr(ResolutionDone)})
	putInboxRow(t, st, Notification{UserID: uid, Type: TypeConfirmRequired, Title: "c1"})
	putInboxRow(t, st, Notification{UserID: uid, Type: TypeConfirmRequired, Title: "c2",
		ArchivedAt: &resolvedAt})
	putInboxRow(t, st, Notification{UserID: uid, Type: TypeAutomationFinished, Title: "a1"})
	putInboxRow(t, st, Notification{UserID: uid, Type: TypeSystem, Title: "s1",
		ReadAt: &resolvedAt})
	// 别人的不算
	putInboxRow(t, st, Notification{UserID: "u2", Type: TypeReminderDue, Title: "别人的"})

	sum, err := svc.InboxSummary(context.Background(), uid)
	if err != nil {
		t.Fatalf("summary 失败: %v", err)
	}
	if sum.Unread != 4 { // 未归档行里未读的是 r1、r2、c1、a1（s1 已读，c2 已归档不计）
		t.Fatalf("unread 应是 4（未归档未读），got %d", sum.Unread)
	}
	if sum.OpenTotal != 4 { // 未收口（resolved_at 为空）的 r1、c1、a1、s1；已读不是已处理
		t.Fatalf("open_total 应是 4，got %d", sum.OpenTotal)
	}
	if sum.OpenConfirms != 1 || sum.OpenReminders != 1 {
		t.Fatalf("open_confirms/open_reminders 应各 1，got %d/%d", sum.OpenConfirms, sum.OpenReminders)
	}
	if sum.ByKind[KindReminder] != 2 || sum.ByKind[KindConfirm] != 1 ||
		sum.ByKind[KindAutomation] != 1 || sum.ByKind[KindNotice] != 1 {
		t.Fatalf("by_kind 口径不对: %+v", sum.ByKind)
	}
}

// ---- 归档与移回 ----

func TestArchiveRestoreIdempotentAndScoped(t *testing.T) {
	st := newFakeStore()
	svc := newInboxService(st, nil, nil)
	ctx := context.Background()
	mine := putInboxRow(t, st, Notification{UserID: "u1", Type: TypeSystem, Title: "我的"})
	others := putInboxRow(t, st, Notification{UserID: "u2", Type: TypeSystem, Title: "别人的"})

	// 别人的通知动不了（404）
	if _, err := svc.ArchiveInboxItem(ctx, "u1", others.ID); errs.From(err).Code != errs.ErrNotFound.Code {
		t.Fatalf("归档别人的通知应 404，got %v", err)
	}
	item, err := svc.ArchiveInboxItem(ctx, "u1", mine.ID)
	if err != nil || item.State != InboxStateArchived || item.ArchivedAt == nil {
		t.Fatalf("归档后应是 archived: %+v %v", item, err)
	}
	again, err := svc.ArchiveInboxItem(ctx, "u1", mine.ID)
	if err != nil || again.State != InboxStateArchived {
		t.Fatalf("重复归档幂等: %+v %v", again, err)
	}
	back, err := svc.RestoreInboxItem(ctx, "u1", mine.ID)
	if err != nil || back.State != InboxStateOpen || back.ArchivedAt != nil {
		t.Fatalf("移回后应是 open: %+v %v", back, err)
	}
	if _, err := svc.RestoreInboxItem(ctx, "u1", mine.ID); err != nil {
		t.Fatalf("重复移回幂等: %v", err)
	}
}

// ---- archive-all：不藏该办的事 ----

func TestArchiveAllSkipsOpenUrgent(t *testing.T) {
	st := newFakeStore()
	svc := newInboxService(st, nil, nil)
	ctx := context.Background()
	uid := "u1"
	openReminder := putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue, Title: "待办提醒"})
	openConfirm := putInboxRow(t, st, Notification{UserID: uid, Type: TypeConfirmRequired, Title: "待确认"})
	doneReminder := putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue, Title: "已处理提醒"})
	auto := putInboxRow(t, st, Notification{UserID: uid, Type: TypeAutomationFinished, Title: "自动化"})
	if _, err := st.Resolve(ctx, uid, doneReminder.ID, fixedNow, ResolutionDone); err != nil {
		t.Fatal(err)
	}

	res, err := svc.ArchiveAllInbox(ctx, uid, InboxFilter{})
	if err != nil {
		t.Fatalf("批量归档失败: %v", err)
	}
	if res.ArchivedCount != 2 {
		t.Fatalf("只应归档已处理与无动作的 2 条，got %d", res.ArchivedCount)
	}
	for _, id := range []string{openReminder.ID, openConfirm.ID} {
		row, _ := st.GetByID(ctx, uid, id)
		if row.ArchivedAt != nil {
			t.Fatalf("未处理的 %s 不得被批量归档", id)
		}
	}
	if row, _ := st.GetByID(ctx, uid, doneReminder.ID); row.ArchivedAt == nil {
		t.Fatal("已处理的提醒应被归档")
	}
	if row, _ := st.GetByID(ctx, uid, auto.ID); row.ArchivedAt == nil {
		t.Fatal("无后续动作的自动化结果应被归档")
	}

	// kind 筛选生效：只动提醒（open 的仍被挡住 → 一条也不动）
	res, err = svc.ArchiveAllInbox(ctx, uid, InboxFilter{Kind: KindReminder})
	if err != nil || res.ArchivedCount != 0 {
		t.Fatalf("kind 筛选下未处理提醒仍不得归档: %d %v", res.ArchivedCount, err)
	}
}

// ---- act：提醒 ----

func TestActReminderCompleteAndSnooze(t *testing.T) {
	st := newFakeStore()
	rem := &fakeReminders{}
	svc := newInboxService(st, rem, nil)
	ctx := context.Background()
	uid := "u1"
	reminder := putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue,
		Title: "提醒", Data: Payload{"task_id": "t-1"}})

	item, err := svc.ActOnInboxItem(ctx, uid, reminder.ID, ActRequest{Action: InboxActionComplete})
	if err != nil {
		t.Fatalf("complete 失败: %v", err)
	}
	if len(rem.completed) != 1 || rem.completed[0] != "t-1" {
		t.Fatalf("应完成待办 t-1: %+v", rem.completed)
	}
	if item.State != InboxStateResolved || *item.Resolution != ResolutionDone ||
		item.ResolvedAt == nil || len(item.Actions) != 0 {
		t.Fatalf("complete 后应 resolved/done 且无动作: %+v", item)
	}
	// 已处理后再动 → 409/13903
	if _, err := svc.ActOnInboxItem(ctx, uid, reminder.ID, ActRequest{Action: InboxActionComplete}); errs.From(err).Code != 13903 {
		t.Fatalf("重复动作应 13903，got %v", err)
	}

	// snooze 缺省 60 分钟，dismissed 收口
	r2 := putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue,
		Title: "提醒2", Data: Payload{"task_id": "t-2"}})
	item, err = svc.ActOnInboxItem(ctx, uid, r2.ID, ActRequest{Action: InboxActionSnooze})
	if err != nil {
		t.Fatalf("snooze 失败: %v", err)
	}
	if len(rem.snoozed) != 1 || rem.snoozed[0].minutes != 60 {
		t.Fatalf("snooze 缺省应 60 分钟: %+v", rem.snoozed)
	}
	if *item.Resolution != ResolutionDismissed {
		t.Fatalf("snooze 应按 dismissed 收口: %+v", item.Resolution)
	}

	// 显式分钟数与越界
	r3 := putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue,
		Title: "提醒3", Data: Payload{"task_id": "t-3"}})
	if _, err = svc.ActOnInboxItem(ctx, uid, r3.ID, ActRequest{Action: InboxActionSnooze, SnoozeMinutes: intPtr(90)}); err != nil {
		t.Fatalf("snooze 90 失败: %v", err)
	}
	if rem.snoozed[len(rem.snoozed)-1].minutes != 90 {
		t.Fatalf("应按 90 分钟推迟: %+v", rem.snoozed)
	}
	r4 := putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue,
		Title: "提醒4", Data: Payload{"task_id": "t-4"}})
	if _, err = svc.ActOnInboxItem(ctx, uid, r4.ID, ActRequest{Action: InboxActionSnooze, SnoozeMinutes: intPtr(1441)}); errs.From(err).Code != 13901 {
		t.Fatalf("超过 1440 应 13901，got %v", err)
	}
	if _, err = svc.ActOnInboxItem(ctx, uid, r4.ID, ActRequest{Action: InboxActionSnooze, SnoozeMinutes: intPtr(-5)}); errs.From(err).Code != 13901 {
		t.Fatalf("负数应 13901，got %v", err)
	}
	// 显式 0 不再吞成缺省（契约最小值 1）→ 13901
	if _, err = svc.ActOnInboxItem(ctx, uid, r4.ID, ActRequest{Action: InboxActionSnooze, SnoozeMinutes: intPtr(0)}); errs.From(err).Code != 13901 {
		t.Fatalf("显式 snooze_minutes=0 应 13901，got %v", err)
	}
	if len(rem.snoozed) != 2 {
		t.Fatalf("非法取值不应到达待办网关: %+v", rem.snoozed)
	}
	// 不支持的动作名
	if _, err = svc.ActOnInboxItem(ctx, uid, r4.ID, ActRequest{Action: "approve"}); errs.From(err).Code != 13901 {
		t.Fatalf("提醒上的 approve 应 13901，got %v", err)
	}
	// data 缺 task_id → 409/13904
	r5 := putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue, Title: "无任务"})
	if _, err = svc.ActOnInboxItem(ctx, uid, r5.ID, ActRequest{Action: InboxActionComplete}); errs.From(err).Code != 13904 {
		t.Fatalf("缺 task_id 应 13904，got %v", err)
	}
	// 网关业务错误原样透传
	r6 := putInboxRow(t, st, Notification{UserID: uid, Type: TypeReminderDue,
		Title: "提醒6", Data: Payload{"task_id": "t-6"}})
	gwErr := errs.New(13705, http.StatusUnprocessableEntity, "该任务没有提醒时间，不能推迟提醒")
	svc2 := newInboxService(st, &fakeReminders{err: gwErr}, nil)
	if _, err = svc2.ActOnInboxItem(ctx, uid, r6.ID, ActRequest{Action: InboxActionSnooze}); errs.From(err).Code != 13705 {
		t.Fatalf("网关错误应透传 13705，got %v", err)
	}
	// 透传失败后该条保持未处理
	if row, _ := st.GetByID(ctx, uid, r6.ID); row.ResolvedAt != nil {
		t.Fatal("动作失败不得收口")
	}
}

// ---- act：待确认 ----

func TestActConfirmDispatchAndUnwired(t *testing.T) {
	st := newFakeStore()
	ctx := context.Background()
	uid := "u1"
	confirm := putInboxRow(t, st, Notification{UserID: uid, Type: TypeConfirmRequired, Title: "确认",
		Data: Payload{"conversation_id": "c-1", "call_id": "k-1", "tool_name": "delete_file",
			"summary": "删除文件", "expires_at": fixedNow.Add(5 * time.Minute).Format(time.RFC3339)}})

	// 未接线：409/13905，提示回对话
	svc := newInboxService(st, nil, nil)
	_, err := svc.ActOnInboxItem(ctx, uid, confirm.ID, ActRequest{Action: InboxActionApprove})
	if errs.From(err).Code != 13905 || !strings.Contains(errs.From(err).UserMsg, "回到对话里重新发起") {
		t.Fatalf("未接线应 13905 且提示回对话，got %v", err)
	}
	// 未接线不收口
	if row, _ := st.GetByID(ctx, uid, confirm.ID); row.ResolvedAt != nil {
		t.Fatal("未接线时不得收口")
	}

	// 接线：批准 / 驳回各一次
	cf := &fakeConfirms{}
	svc = newInboxService(st, nil, cf)
	item, err := svc.ActOnInboxItem(ctx, uid, confirm.ID, ActRequest{Action: InboxActionApprove})
	if err != nil {
		t.Fatalf("approve 失败: %v", err)
	}
	if len(cf.calls) != 1 || cf.calls[0].conversationID != "c-1" || cf.calls[0].callID != "k-1" || !cf.calls[0].approve {
		t.Fatalf("确认参数不对: %+v", cf.calls)
	}
	if *item.Resolution != ResolutionApproved {
		t.Fatalf("approve 应按 approved 收口: %+v", item.Resolution)
	}

	// 驳回
	confirm2 := putInboxRow(t, st, Notification{UserID: uid, Type: TypeConfirmRequired, Title: "确认2",
		Data: Payload{"conversation_id": "c-2", "call_id": "k-2"}})
	item, err = svc.ActOnInboxItem(ctx, uid, confirm2.ID, ActRequest{Action: InboxActionReject})
	if err != nil || *item.Resolution != ResolutionRejected {
		t.Fatalf("reject 应按 rejected 收口: %+v %v", item.Resolution, err)
	}

	// data 缺关联 ID → 409/13904
	confirm3 := putInboxRow(t, st, Notification{UserID: uid, Type: TypeConfirmRequired, Title: "确认3",
		Data: Payload{"conversation_id": "c-3"}})
	if _, err = svc.ActOnInboxItem(ctx, uid, confirm3.ID, ActRequest{Action: InboxActionApprove}); errs.From(err).Code != 13904 {
		t.Fatalf("缺 call_id 应 13904，got %v", err)
	}
	// 不支持的动作名 → 13901
	if _, err = svc.ActOnInboxItem(ctx, uid, confirm3.ID, ActRequest{Action: "snooze"}); errs.From(err).Code != 13901 {
		t.Fatalf("待确认上的 snooze 应 13901，got %v", err)
	}
}

// ---- act：其它类型 ----

func TestActOtherTypesHaveNoAction(t *testing.T) {
	st := newFakeStore()
	svc := newInboxService(st, &fakeReminders{}, &fakeConfirms{})
	ctx := context.Background()
	uid := "u1"
	plain := putInboxRow(t, st, Notification{UserID: uid, Type: TypeAutomationFinished, Title: "自动化"})
	if _, err := svc.ActOnInboxItem(ctx, uid, plain.ID, ActRequest{Action: InboxActionComplete}); errs.From(err).Code != 13904 {
		t.Fatalf("自动化结果上执行动作应 13904，got %v", err)
	}
	// 别人的通知 404
	others := putInboxRow(t, st, Notification{UserID: "u2", Type: TypeReminderDue, Title: "别人的",
		Data: Payload{"task_id": "t-x"}})
	if _, err := svc.ActOnInboxItem(ctx, uid, others.ID, ActRequest{Action: InboxActionComplete}); errs.From(err).Code != errs.ErrNotFound.Code {
		t.Fatalf("别人的通知应 404，got %v", err)
	}
	// 不存在的通知 404
	if _, err := svc.ActOnInboxItem(ctx, uid, "01962000-0000-7000-8000-000000000001", ActRequest{Action: InboxActionComplete}); errs.From(err).Code != errs.ErrNotFound.Code {
		t.Fatalf("不存在的通知应 404，got %v", err)
	}
}

// ---- 每日清理：已归档 30 天删除 ----

func TestDailyCleanupDeletesOldArchived(t *testing.T) {
	st := newFakeStore()
	svc := newInboxService(st, nil, nil)
	ctx := context.Background()
	uid := "u1"
	old := fixedNow.Add(-31 * 24 * time.Hour)
	fresh := fixedNow.Add(-time.Hour)
	oldArchived := putInboxRow(t, st, Notification{UserID: uid, Type: TypeSystem, Title: "旧归档", ArchivedAt: &old})
	freshArchived := putInboxRow(t, st, Notification{UserID: uid, Type: TypeSystem, Title: "新归档", ArchivedAt: &fresh})
	plain := putInboxRow(t, st, Notification{UserID: uid, Type: TypeSystem, Title: "未归档"})

	if err := svc.RunDailyCleanup(ctx); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if row, _ := st.GetByID(ctx, uid, oldArchived.ID); row != nil {
		t.Fatal("归档超 30 天应被删")
	}
	if row, _ := st.GetByID(ctx, uid, freshArchived.ID); row == nil {
		t.Fatal("归档未满 30 天不应被删")
	}
	if row, _ := st.GetByID(ctx, uid, plain.ID); row == nil {
		t.Fatal("未归档的通知不在本口径内")
	}
}

// strPtr 是字符串指针的简写。
func strPtr(s string) *string { return &s }

// ---- HTTP 层：路由与参数校验（假 store，不连数据库）----

// TestInboxHandlerValidation 查询与请求体的封闭枚举校验：kind / state 取值
// 非法 422；act 请求体缺 action 422。合法路径到 404（空库）。
func TestInboxHandlerValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := newFakeStore()
	svc := newInboxService(st, &fakeReminders{}, &fakeConfirms{})
	h := NewHandler(svc, stubVerifier{userID: "u1"}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) int {
		t.Helper()
		var req *http.Request
		if body == "" {
			req = httptest.NewRequest(method, path, nil)
		} else {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	if code := do(http.MethodGet, "/api/v1/inbox?kind=nope", ""); code != http.StatusUnprocessableEntity {
		t.Fatalf("kind 非法应 422，got %d", code)
	}
	if code := do(http.MethodGet, "/api/v1/inbox?state=nope", ""); code != http.StatusUnprocessableEntity {
		t.Fatalf("state 非法应 422，got %d", code)
	}
	if code := do(http.MethodGet, "/api/v1/inbox?kind=notice", ""); code != http.StatusOK {
		t.Fatalf("kind=notice 合法应 200，got %d", code)
	}
	if code := do(http.MethodGet, "/api/v1/inbox/summary", ""); code != http.StatusOK {
		t.Fatalf("summary 应 200，got %d", code)
	}
	if code := do(http.MethodPost, "/api/v1/inbox/read-all", ""); code != http.StatusNoContent {
		t.Fatalf("read-all 应 204，got %d", code)
	}
	if code := do(http.MethodPost, "/api/v1/inbox/archive-all", `{"kind":"feed"}`); code != http.StatusOK {
		t.Fatalf("archive-all 应 200，got %d", code)
	}
	if code := do(http.MethodPost, "/api/v1/inbox/archive-all", `{"kind":"nope"}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("archive-all kind 非法应 422，got %d", code)
	}
	// act 缺 action → 422；action 非法但 ID 不存在 → 先 404（UUID 预检）或 13901
	if code := do(http.MethodPost, "/api/v1/inbox/01962000-0000-7000-8000-000000000002/act", `{}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("act 缺 action 应 422，got %d", code)
	}
	if code := do(http.MethodPost, "/api/v1/inbox/not-a-uuid/act", `{"action":"complete"}`); code != http.StatusNotFound {
		t.Fatalf("非法 UUID 应 404，got %d", code)
	}
	if code := do(http.MethodPost, "/api/v1/inbox/01962000-0000-7000-8000-000000000002/read", ""); code != http.StatusNotFound {
		t.Fatalf("空库读应 404，got %d", code)
	}
}

// intPtr 便于构造 ActRequest.SnoozeMinutes（指针区分「缺省」与「显式 0」）。
func intPtr(n int) *int { return &n }
