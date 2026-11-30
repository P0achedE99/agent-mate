package todo

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// TestCreateValidation 创建请求的校验与字段语义：
//   - remind_at 缺席等于 due_at、显式 null 不提醒；
//   - 没有提醒时间不能带重复规则；
//   - 重复规则非法（until 与 count 同给）拒绝。
func TestCreateValidation(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	s := newTestService(newFakeStore(), nil, nil, now)
	due := now.Add(2 * time.Hour)

	// remind_at 缺席：等于 due_at，delivery=scheduled
	omit, err := json.Marshal(map[string]any{"title": "开会", "due_at": due.Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	var req TaskCreateRequest
	if err := json.Unmarshal(omit, &req); err != nil {
		t.Fatal(err)
	}
	dto, err := s.Create(context.Background(), "user-a", req, SourceManual)
	if err != nil {
		t.Fatalf("remind_at 缺席应等于 due_at: %v", err)
	}
	if dto.RemindAt == nil || !dto.RemindAt.Equal(due) {
		t.Fatalf("remind_at = %v, 期望等于 due_at %s", dto.RemindAt, due)
	}
	if dto.DeliveryStatus != DeliveryScheduled {
		t.Fatalf("delivery_status = %s, 期望 scheduled", dto.DeliveryStatus)
	}

	// remind_at 显式 null：不提醒，delivery=none
	var nullReq TaskCreateRequest
	if err := json.Unmarshal([]byte(`{"title":"整理","due_at":"2026-03-01T18:00:00+08:00","remind_at":null}`), &nullReq); err != nil {
		t.Fatal(err)
	}
	dto, err = s.Create(context.Background(), "user-a", nullReq, SourceManual)
	if err != nil {
		t.Fatalf("显式 null 应表示不提醒: %v", err)
	}
	if dto.RemindAt != nil || dto.DeliveryStatus != DeliveryNone {
		t.Fatalf("remind_at/delivery = %v/%s, 期望 nil/none", dto.RemindAt, dto.DeliveryStatus)
	}

	// 没有提醒时间不能带重复规则
	var badRepeat TaskCreateRequest
	if err := json.Unmarshal([]byte(`{"title":"整理","remind_at":null,"repeat_rule":{"freq":"daily"}}`), &badRepeat); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(context.Background(), "user-a", badRepeat, SourceManual); err == nil {
		t.Fatal("不提醒的任务带重复规则应被拒绝")
	}

	// until 与 count 同时出现：非法
	both := TaskCreateRequest{
		Title:      "买菜",
		RemindAt:   flexTime{Set: true, Value: now.Add(time.Hour)},
		RepeatRule: &RepeatRule{Freq: FreqDaily, Until: tp(now.Add(48 * time.Hour)), Count: intPtr(3)},
	}
	if _, err := s.Create(context.Background(), "user-a", both, SourceManual); err == nil {
		t.Fatal("until 与 count 同时出现应被拒绝")
	}

	// 标题为空：非法
	if _, err := s.Create(context.Background(), "user-a", TaskCreateRequest{Title: "   "}, SourceManual); err == nil {
		t.Fatal("空标题应被拒绝")
	}

	// source 非法：拒绝
	if _, err := s.Create(context.Background(), "user-a", TaskCreateRequest{Title: "x"}, "robot"); err == nil {
		t.Fatal("非法 source 应被拒绝")
	}
}

// TestOwnership 读写别人的任务一律 404。
func TestOwnership(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	s := newTestService(newFakeStore(), nil, nil, now)
	dto := mustCreate(t, s, "user-a", TaskCreateRequest{Title: "我的任务"})

	if _, err := s.Get(context.Background(), "user-b", dto.ID); errsHTTP(err) != 404 {
		t.Fatalf("别人读任务 = %v, 期望 404", errsHTTP(err))
	}
	if _, err := s.Update(context.Background(), "user-b", dto.ID, TaskUpdateRequest{Title: strPtr("偷改")}); errsHTTP(err) != 404 {
		t.Fatalf("别人改任务 = %v, 期望 404", errsHTTP(err))
	}
	if _, err := s.Complete(context.Background(), "user-b", dto.ID); errsHTTP(err) != 404 {
		t.Fatalf("别人完成任务 = %v, 期望 404", errsHTTP(err))
	}
	if _, err := s.Reopen(context.Background(), "user-b", dto.ID); errsHTTP(err) != 404 {
		t.Fatalf("别人重开任务 = %v, 期望 404", errsHTTP(err))
	}
	if _, err := s.Snooze(context.Background(), "user-b", dto.ID, 10); errsHTTP(err) != 404 {
		t.Fatalf("别人推迟任务 = %v, 期望 404", errsHTTP(err))
	}
	if err := s.Delete(context.Background(), "user-b", dto.ID); errsHTTP(err) != 404 {
		t.Fatalf("别人删任务 = %v, 期望 404", errsHTTP(err))
	}
	// 不存在的 ID 同样 404
	if _, err := s.Get(context.Background(), "user-a", "00000000-0000-0000-0000-000000000001"); errsHTTP(err) != 404 {
		t.Fatalf("不存在的任务 = %v, 期望 404", errsHTTP(err))
	}
}

// TestCompleteIdempotent 完成可重复调用；重新打开后可再完成。
func TestCompleteIdempotent(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	s := newTestService(newFakeStore(), nil, nil, now)
	dto := mustCreate(t, s, "user-a", TaskCreateRequest{Title: "任务", RemindAt: flexTime{Set: true, Value: now.Add(time.Hour)}})

	first, err := s.Complete(context.Background(), "user-a", dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != StatusDone || first.CompletedAt == nil {
		t.Fatalf("完成状态 = %s/%v", first.Status, first.CompletedAt)
	}
	second, err := s.Complete(context.Background(), "user-a", dto.ID)
	if err != nil {
		t.Fatalf("重复完成应幂等: %v", err)
	}
	if !first.CompletedAt.Equal(*second.CompletedAt) {
		t.Fatal("重复完成不应改完成时间")
	}
	reopened, err := s.Reopen(context.Background(), "user-a", dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Status != StatusPending || reopened.CompletedAt != nil {
		t.Fatalf("重开状态 = %s/%v, 期望 pending/<nil>", reopened.Status, reopened.CompletedAt)
	}
}

// TestSnooze 推迟的校验与语义：范围 1-10080、remind_at 与 due_at 同步后移、
// 投递状态回 scheduled、失败计数清零；完成或无提醒的任务不能推迟。
func TestSnooze(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	st := newFakeStore()
	notify := &fakeNotifier{err: context.DeadlineExceeded}
	s := newTestService(st, notify, nil, now)
	dto := mustCreate(t, s, "user-a", TaskCreateRequest{
		Title:    "交报告",
		DueAt:    tp(now.Add(time.Hour)),
		RemindAt: flexTime{Set: true, Value: now.Add(30 * time.Minute)},
	})

	// 范围外
	if _, err := s.Snooze(context.Background(), "user-a", dto.ID, 0); errsHTTP(err) != 422 {
		t.Fatalf("minutes=0 = %v, 期望 422", errsHTTP(err))
	}
	if _, err := s.Snooze(context.Background(), "user-a", dto.ID, 10081); errsHTTP(err) != 422 {
		t.Fatalf("minutes=10081 = %v, 期望 422", errsHTTP(err))
	}

	// 让任务先失败一次（attempts=1）
	r, _ := st.GetByID(context.Background(), "user-a", dto.ID)
	r.RemindAt = tp(now.Add(-time.Minute))
	if err := st.Save(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, _ = st.GetByID(context.Background(), "user-a", dto.ID)
	if r.DeliveryStatus != DeliveryFailed || r.DeliveryAttempts != 1 {
		t.Fatalf("前置失败未生效: %s/%d", r.DeliveryStatus, r.DeliveryAttempts)
	}

	// snooze 90 分钟：remind_at 从当前值（now-1min）后移，due_at 保持提前量
	sn, err := s.Snooze(context.Background(), "user-a", dto.ID, 90)
	if err != nil {
		t.Fatal(err)
	}
	if sn.RemindAt == nil || !sn.RemindAt.Equal(now.Add(-time.Minute+90*time.Minute)) {
		t.Fatalf("snooze 后 remind_at = %v", sn.RemindAt)
	}
	if sn.DueAt == nil || !sn.DueAt.Equal(now.Add(90*time.Minute+time.Hour)) {
		t.Fatalf("snooze 后 due_at = %v, 期望保持提前量", sn.DueAt)
	}
	if sn.DeliveryStatus != DeliveryScheduled {
		t.Fatalf("snooze 后 delivery_status = %s, 期望 scheduled", sn.DeliveryStatus)
	}
	r, _ = st.GetByID(context.Background(), "user-a", dto.ID)
	if r.DeliveryAttempts != 0 || r.NextAttemptAt != nil {
		t.Fatalf("snooze 后 attempts/next = %d/%v, 期望 0/<nil>", r.DeliveryAttempts, r.NextAttemptAt)
	}

	// 没有提醒时间的任务不能推迟
	none := mustCreate(t, s, "user-a", TaskCreateRequest{Title: "不提醒"})
	if _, err := s.Snooze(context.Background(), "user-a", none.ID, 10); errsHTTP(err) != 422 {
		t.Fatalf("无提醒任务 snooze = %v, 期望 422", errsHTTP(err))
	}
	// 完成的任务不能推迟
	if _, err := s.Complete(context.Background(), "user-a", none.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Snooze(context.Background(), "user-a", none.ID, 10); errsHTTP(err) != 409 {
		t.Fatalf("完成任务 snooze = %v, 期望 409", errsHTTP(err))
	}
}

// TestUpdate 更新语义：至少一项、显式 null 清除、时间先后校验、
// 修改提醒时间后重新排期。
func TestUpdate(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	s := newTestService(newFakeStore(), nil, nil, now)
	dto := mustCreate(t, s, "user-a", TaskCreateRequest{
		Title:      "写周报",
		Notes:      "旧备注",
		RemindAt:   flexTime{Set: true, Value: now.Add(time.Hour)},
		RepeatRule: &RepeatRule{Freq: FreqWeekly},
	})

	// 空更新
	if _, err := s.Update(context.Background(), "user-a", dto.ID, TaskUpdateRequest{}); errsHTTP(err) != 422 {
		t.Fatalf("空更新 = %v, 期望 422", errsHTTP(err))
	}
	// due_at 早于 remind_at
	bad := TaskUpdateRequest{DueAt: flexTime{Set: true, Value: now.Add(30 * time.Minute)}, RemindAt: flexTime{Set: true, Value: now.Add(time.Hour)}}
	if _, err := s.Update(context.Background(), "user-a", dto.ID, bad); errsHTTP(err) != 422 {
		t.Fatalf("due_at 早于 remind_at = %v, 期望 422", errsHTTP(err))
	}
	// 正常更新：改标题、清备注、清重复规则
	upd := TaskUpdateRequest{
		Title:      strPtr("写月报"),
		Notes:      flexString{Set: true, Null: true},
		RepeatRule: flexRepeat{Set: true, Null: true},
	}
	got, err := s.Update(context.Background(), "user-a", dto.ID, upd)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "写月报" || got.Notes != "" || got.RepeatRule != nil {
		t.Fatalf("更新结果 = %s/%q/%v", got.Title, got.Notes, got.RepeatRule)
	}
	// remind_at 显式 null 清除后 delivery=none、repeat 一并清掉
	var clr TaskUpdateRequest
	if err := json.Unmarshal([]byte(`{"remind_at":null}`), &clr); err != nil {
		t.Fatal(err)
	}
	got, err = s.Update(context.Background(), "user-a", dto.ID, clr)
	if err != nil {
		t.Fatal(err)
	}
	if got.RemindAt != nil || got.DeliveryStatus != DeliveryNone || got.RepeatRule != nil {
		t.Fatalf("清除 remind_at 后 = %v/%s/%v", got.RemindAt, got.DeliveryStatus, got.RepeatRule)
	}
	// 失败退避中的任务改提醒时间：回到 scheduled、计数清零
	st2 := newFakeStore()
	notify := &fakeNotifier{err: context.DeadlineExceeded}
	s2 := newTestService(st2, notify, nil, now)
	t2 := mustCreate(t, s2, "user-a", TaskCreateRequest{Title: "交房租", RemindAt: flexTime{Set: true, Value: now.Add(-time.Minute)}})
	if err := s2.RunDeliveryPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	var reRemind TaskUpdateRequest
	if err := json.Unmarshal([]byte(`{"remind_at":"`+now.Add(3*time.Hour).Format(time.RFC3339)+`"}`), &reRemind); err != nil {
		t.Fatal(err)
	}
	got2, err := s2.Update(context.Background(), "user-a", t2.ID, reRemind)
	if err != nil {
		t.Fatal(err)
	}
	if got2.DeliveryStatus != DeliveryScheduled {
		t.Fatalf("改时间后 delivery_status = %s, 期望 scheduled", got2.DeliveryStatus)
	}
	row, _ := st2.GetByID(context.Background(), "user-a", t2.ID)
	if row.DeliveryAttempts != 0 || row.NextAttemptAt != nil {
		t.Fatalf("改时间后 attempts/next = %d/%v, 期望 0/<nil>", row.DeliveryAttempts, row.NextAttemptAt)
	}
}

// TestListFilterAndOrder 列表过滤：状态过滤与默认 pending、q 匹配标题与备注、
// 无提醒时间的排最后。
func TestListFilterAndOrder(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)
	s := newTestService(newFakeStore(), nil, nil, now)
	base := now.Add(-24 * time.Hour)
	// 造三条 pending + 一条 done
	a := mustCreate(t, s, "user-a", TaskCreateRequest{Title: "买牛奶", Notes: "超市", RemindAt: flexTime{Set: true, Value: base.Add(3 * time.Hour)}})
	b := mustCreate(t, s, "user-a", TaskCreateRequest{Title: "跑步", Notes: "记得带牛奶卡", RemindAt: flexTime{Set: true, Value: base.Add(time.Hour)}})
	c := mustCreate(t, s, "user-a", TaskCreateRequest{Title: "无提醒的事"})
	d := mustCreate(t, s, "user-a", TaskCreateRequest{Title: "已完成的", RemindAt: flexTime{Set: true, Value: base.Add(2 * time.Hour)}})
	if _, err := s.Complete(context.Background(), "user-a", d.ID); err != nil {
		t.Fatal(err)
	}

	// 默认 pending：无提醒的排最后，其余按 remind_at 升序
	list, total, err := s.List(context.Background(), "user-a", ListTasksFilter{}, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(list) != 3 {
		t.Fatalf("默认过滤 total = %d/%d, 期望 3 条 pending", total, len(list))
	}
	if list[0].ID != b.ID || list[1].ID != a.ID || list[2].ID != c.ID {
		t.Fatalf("排序错误: %s %s %s", list[0].Title, list[1].Title, list[2].Title)
	}
	// all 包含 done
	_, total, err = s.List(context.Background(), "user-a", ListTasksFilter{Status: "all"}, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("all total = %d, 期望 4", total)
	}
	// q 命中标题或备注
	_, total, _ = s.List(context.Background(), "user-a", ListTasksFilter{Status: "all", Q: "牛"}, 1, 20)
	if total != 2 {
		t.Fatalf("q 匹配 total = %d, 期望 2（标题或备注）", total)
	}
	// 非法状态
	if _, _, err := s.List(context.Background(), "user-a", ListTasksFilter{Status: "bogus"}, 1, 20); errsHTTP(err) != 422 {
		t.Fatalf("非法 status = %v, 期望 422", errsHTTP(err))
	}
	// user-b 看不到 user-a 的任务
	_, total, _ = s.List(context.Background(), "user-b", ListTasksFilter{Status: "all"}, 1, 20)
	if total != 0 {
		t.Fatalf("user-b total = %d, 期望 0", total)
	}
}

// errsHTTP 取业务错误的 HTTP 状态码，未知错误按 500。
func errsHTTP(err error) int {
	if err == nil {
		return 200
	}
	return errs.From(err).HTTP
}

func strPtr(s string) *string { return &s }
