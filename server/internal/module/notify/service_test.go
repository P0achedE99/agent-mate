package notify

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

const testUserID = "01962000-0000-7000-8000-000000000001"

// seedRow 直插一条通知（绕过 Notify 的校验与发布），forArrange 用。
func seedRow(t *testing.T, st *fakeStore, userID, typ string, createdAt time.Time, read *time.Time) Notification {
	t.Helper()
	n := Notification{
		ID: idgen.NewID(), UserID: userID, Type: typ,
		Title: "标题-" + typ, Body: "", CreatedAt: createdAt, ReadAt: read,
	}
	if err := st.Create(context.Background(), &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestNotifyValidation Notify 入参校验：必填、长度上限、data 大小与可序列化。
func TestNotifyValidation(t *testing.T) {
	svc := newTestService(newFakeStore(), nil)
	ctx := context.Background()

	cases := []struct {
		name string
		in   In
	}{
		{"type 缺失", In{Type: "  ", Title: "标题"}},
		{"type 超长", In{Type: strings.Repeat("a", MaxTypeLen+1), Title: "标题"}},
		{"title 缺失", In{Type: TypeSystem, Title: " "}},
		{"title 超长", In{Type: TypeSystem, Title: strings.Repeat("标", MaxTitleLen+1)}},
		{"body 超长", In{Type: TypeSystem, Title: "标题", Body: strings.Repeat("正", MaxBodyLen+1)}},
		{"data 超过 8KiB", In{Type: TypeSystem, Title: "标题", Data: map[string]any{"blob": strings.Repeat("x", MaxDataBytes+1)}}},
		{"data 无法序列化", In{Type: TypeSystem, Title: "标题", Data: map[string]any{"ch": make(chan int)}}},
	}
	for _, tc := range cases {
		_, err := svc.Notify(ctx, testUserID, tc.in)
		if err == nil {
			t.Fatalf("%s 应被拒绝", tc.name)
		}
		be := errs.From(err)
		if be.Code != 13902 || be.HTTP != 422 {
			t.Fatalf("%s 应是 13902/422，got %d/%d", tc.name, be.Code, be.HTTP)
		}
	}
}

// TestNotifyPublishAfterCreate 落库后发布：发布器收到该用户与完整通知对象，
// 行内有 ID 与创建时间。
func TestNotifyPublishAfterCreate(t *testing.T) {
	st := newFakeStore()
	pub := &fakePublisher{}
	svc := newTestService(st, pub)
	ctx := context.Background()

	dto, err := svc.Notify(ctx, testUserID, In{
		Type:  TypeReminderDue,
		Title: "  开会提醒  ",
		Body:  " 15:00 在三楼会议室 ",
		Data:  map[string]any{"reminder_id": "r-1"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 落库：行存在且字段修剪过
	row, err := st.GetByID(ctx, testUserID, dto.ID)
	if err != nil || row == nil {
		t.Fatalf("通知应落库: %v", err)
	}
	if row.Type != TypeReminderDue || row.Title != "开会提醒" || row.Body != "15:00 在三楼会议室" {
		t.Fatalf("入库前应做空白修剪：%+v", row)
	}
	if row.Data["reminder_id"] != "r-1" {
		t.Fatalf("data 应原样落库：%v", row.Data)
	}
	if row.ReadAt != nil {
		t.Fatal("新通知应是未读")
	}

	// 发布：恰好一次，对象与落库内容一致
	if pub.callCount() != 1 {
		t.Fatalf("应恰好发布一次，got %d", pub.callCount())
	}
	if pub.calls[0] != testUserID {
		t.Fatalf("应发给该用户：%s", pub.calls[0])
	}
	sent := pub.payloads[0]
	if sent.ID != dto.ID || sent.Type != TypeReminderDue || sent.Title != "开会提醒" {
		t.Fatalf("发布的通知对象与落库不一致：%+v", sent)
	}
	if sent.Data["reminder_id"] != "r-1" {
		t.Fatalf("发布的 data 应原样透传：%+v", sent.Data)
	}
}

// TestNotifyPublishFailureNoError 发布失败不影响返回：落库成功即送达，
// 事件只记日志。
func TestNotifyPublishFailureNoError(t *testing.T) {
	st := newFakeStore()
	pub := &fakePublisher{publishErr: fmt.Errorf("redis 抖动")}
	svc := newTestService(st, pub)

	dto, err := svc.Notify(context.Background(), testUserID, In{Type: TypeSystem, Title: "系统通知"})
	if err != nil {
		t.Fatalf("发布失败不应让 Notify 报错: %v", err)
	}
	if row, _ := st.GetByID(context.Background(), testUserID, dto.ID); row == nil {
		t.Fatal("发布失败时通知也应已落库")
	}
	if pub.callCount() != 1 {
		t.Fatalf("发布应被尝试过一次，got %d", pub.callCount())
	}
}

// TestNotifyUnwiredOnlyPersist 未接线只落库：events 为 nil 不发布也不报错。
func TestNotifyUnwiredOnlyPersist(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, nil)

	dto, err := svc.Notify(context.Background(), testUserID, In{Type: TypeBudgetAlert, Title: "预算告警"})
	if err != nil {
		t.Fatalf("未接线应照常成功: %v", err)
	}
	if row, _ := st.GetByID(context.Background(), testUserID, dto.ID); row == nil {
		t.Fatal("通知应落库")
	}
	if st.countFor(testUserID) != 1 {
		t.Fatalf("应恰好一条，got %d", st.countFor(testUserID))
	}
}

// TestNotifySoftCapTrimsOldestRead 软上限：总量到上限时删最旧的已读腾位，
// 未读不受影响。
func TestNotifySoftCapTrimsOldestRead(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, nil)
	ctx := context.Background()

	// 预置上限条：一半已读（更旧）、一半未读
	readAt := fixedNow.Add(-time.Hour)
	for i := 0; i < SoftCapPerUser/2; i++ {
		seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-time.Duration(SoftCapPerUser-i)*time.Minute), &readAt)
	}
	for i := 0; i < SoftCapPerUser/2; i++ {
		seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-time.Duration(SoftCapPerUser/2-i)*time.Minute), nil)
	}
	if total, _ := st.Count(ctx, testUserID); int(total) != SoftCapPerUser {
		t.Fatalf("预置应恰好 %d 条，got %d", SoftCapPerUser, total)
	}

	if _, err := svc.Notify(ctx, testUserID, In{Type: TypeSystem, Title: "挤一位"}); err != nil {
		t.Fatal(err)
	}

	// 总量回到上限内（新通知占位），修剪只发生在已读行上
	total, _ := st.Count(ctx, testUserID)
	if int(total) != SoftCapPerUser {
		t.Fatalf("写入后总量应为 %d（删最旧已读腾位），got %d", SoftCapPerUser, total)
	}
	if unread, _ := st.CountUnread(ctx, testUserID); unread != SoftCapPerUser/2+1 {
		t.Fatalf("未读应原样保留并新增一条，got %d", unread)
	}
	if len(st.trimKeeps) != 1 || st.trimKeeps[0] != SoftCapPerUser-1 {
		t.Fatalf("应恰好修剪一次且 keep=%d，got %v", SoftCapPerUser-1, st.trimKeeps)
	}
}

// TestNotifySoftCapAllUnreadKeepsWriting 全是未读时不删照常写入。
func TestNotifySoftCapAllUnreadKeepsWriting(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, nil)
	ctx := context.Background()

	for i := 0; i < SoftCapPerUser; i++ {
		seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-time.Duration(SoftCapPerUser-i)*time.Minute), nil)
	}
	if _, err := svc.Notify(ctx, testUserID, In{Type: TypeSystem, Title: "照常写入"}); err != nil {
		t.Fatal(err)
	}
	total, _ := st.Count(ctx, testUserID)
	if int(total) != SoftCapPerUser+1 {
		t.Fatalf("全是未读不应删除，应照常写入成 %d 条，got %d", SoftCapPerUser+1, total)
	}
	if unread, _ := st.CountUnread(ctx, testUserID); unread != SoftCapPerUser+1 {
		t.Fatalf("未读数应不变多不少：%d", unread)
	}
}

// TestNotifyBelowCapNoTrim 未到上限不触发修剪。
func TestNotifyBelowCapNoTrim(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, nil)
	seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-time.Hour), nil)
	if _, err := svc.Notify(context.Background(), testUserID, In{Type: TypeSystem, Title: "第二条"}); err != nil {
		t.Fatal(err)
	}
	if len(st.trimKeeps) != 0 {
		t.Fatalf("未到上限不应修剪：%v", st.trimKeeps)
	}
}

// TestNotifyCreateFailure 落库失败时返回错误且不发布。
func TestNotifyCreateFailure(t *testing.T) {
	st := newFakeStore()
	st.createErr = fmt.Errorf("数据库断连")
	pub := &fakePublisher{}
	svc := newTestService(st, pub)

	_, err := svc.Notify(context.Background(), testUserID, In{Type: TypeSystem, Title: "标题"})
	if err == nil {
		t.Fatal("落库失败应报错")
	}
	if errs.From(err).Code != errs.CodeInternal {
		t.Fatalf("落库失败应归一为内部错误，got %d", errs.From(err).Code)
	}
	if pub.callCount() != 0 {
		t.Fatal("落库失败不应发布事件")
	}
}

// TestListUnreadCountIndependentOfFilter unread_count 始终是全部未读数，
// 不受 unread_only 筛选影响。
func TestListUnreadCountIndependentOfFilter(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, nil)
	ctx := context.Background()

	readAt := fixedNow.Add(-time.Minute)
	seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-3*time.Hour), &readAt)       // 已读
	seedRow(t, st, testUserID, TypeReminderDue, fixedNow.Add(-2*time.Hour), nil)      // 未读
	seedRow(t, st, testUserID, TypeAutomationFinished, fixedNow.Add(-time.Hour), nil) // 未读

	all, err := svc.List(ctx, testUserID, false, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 3 || len(all.List) != 3 {
		t.Fatalf("全部列表应 3 条：total=%d len=%d", all.Total, len(all.List))
	}
	if all.UnreadCount != 2 {
		t.Fatalf("unread_count 应是 2，got %d", all.UnreadCount)
	}
	if all.List[0].CreatedAt.Before(all.List[1].CreatedAt) {
		t.Fatal("列表应按创建时间倒序")
	}

	unread, err := svc.List(ctx, testUserID, true, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if unread.Total != 2 || len(unread.List) != 2 {
		t.Fatalf("未读筛选应 2 条：total=%d len=%d", unread.Total, len(unread.List))
	}
	if unread.UnreadCount != 2 {
		t.Fatalf("未读筛选下 unread_count 仍是全部未读数 2，got %d", unread.UnreadCount)
	}
}

// TestMarkReadIdempotent 幂等已读：重复标记成功且不覆盖第一次的已读时间。
func TestMarkReadIdempotent(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, nil)
	ctx := context.Background()

	n := seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-time.Hour), nil)

	first, err := svc.MarkRead(ctx, testUserID, n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.ReadAt == nil {
		t.Fatal("第一次标记应写已读时间")
	}

	second, err := svc.MarkRead(ctx, testUserID, n.ID)
	if err != nil {
		t.Fatalf("重复标记应幂等成功: %v", err)
	}
	if !second.ReadAt.Equal(*first.ReadAt) {
		t.Fatalf("已读时间不应被覆盖：%v vs %v", second.ReadAt, first.ReadAt)
	}
}

// TestCrossUserNotFound 越权：别人的通知按不存在处理（404），已读、删除、
// 查询三条路径都取不到。
func TestCrossUserNotFound(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, nil)
	ctx := context.Background()
	other := "01962000-0000-7000-8000-000000000002"

	n := seedRow(t, st, other, TypeSystem, fixedNow.Add(-time.Hour), nil)

	if _, err := svc.MarkRead(ctx, testUserID, n.ID); errs.From(err) != errNotificationNotFound {
		t.Fatalf("越权已读应 404，got %v", err)
	}
	if err := svc.Delete(ctx, testUserID, n.ID); errs.From(err) != errNotificationNotFound {
		t.Fatalf("越权删除应 404，got %v", err)
	}
	list, err := svc.List(ctx, testUserID, false, 1, 20)
	if err != nil || list.Total != 0 {
		t.Fatalf("别人的通知不应出现在列表里: %v %d", err, list.Total)
	}
	if row, _ := st.GetByID(ctx, other, n.ID); row == nil {
		t.Fatal("本人的通知应原样保留")
	}
}

// TestClearRules clear 的拒绝条件：默认只清已读；read_only=false 必须带
// before；before 不能是未来。
func TestClearRules(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, nil)
	ctx := context.Background()

	readAt := fixedNow.Add(-time.Minute)
	read := seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-3*time.Hour), &readAt)
	unread := seedRow(t, st, testUserID, TypeReminderDue, fixedNow.Add(-2*time.Hour), nil)

	// read_only=false 且没给 before → 拒绝（不允许一键清空全部未读）
	err := svc.Clear(ctx, testUserID, ClearRequest{ReadOnly: boolPtr(false)})
	if err == nil {
		t.Fatal("read_only=false 且无 before 应被拒绝")
	}
	if errs.From(err).Code != 13901 || errs.From(err).HTTP != 422 {
		t.Fatalf("应是 13901/422，got %d/%d", errs.From(err).Code, errs.From(err).HTTP)
	}
	if st.countFor(testUserID) != 2 {
		t.Fatalf("拒绝时不应删任何行，got %d", st.countFor(testUserID))
	}

	// 默认（read_only 缺省）：只清已读，未读保留
	if err := svc.Clear(ctx, testUserID, ClearRequest{}); err != nil {
		t.Fatal(err)
	}
	if st.countFor(testUserID) != 1 {
		t.Fatalf("默认只应清掉已读，剩 1 条，got %d", st.countFor(testUserID))
	}
	if row, _ := st.GetByID(ctx, testUserID, unread.ID); row == nil {
		t.Fatal("未读不应被默认清理删掉")
	}
	_ = read

	// read_only=false + before：可删未读，但只限 before 之前
	future := fixedNow.Add(time.Hour)
	if err := svc.Clear(ctx, testUserID, ClearRequest{ReadOnly: boolPtr(false), Before: &future}); err == nil {
		t.Fatal("before 是未来时间应被拒绝")
	}
	past := fixedNow.Add(-time.Hour)
	if err := svc.Clear(ctx, testUserID, ClearRequest{ReadOnly: boolPtr(false), Before: &past}); err != nil {
		t.Fatal(err)
	}
	if st.countFor(testUserID) != 0 {
		t.Fatalf("before 之前的未读也应被清掉，剩 %d", st.countFor(testUserID))
	}
}

// TestRunDailyCleanup 每日清理：已读超 90 天、全部超 180 天两类都删，
// 未满期的不删，重复跑幂等。
func TestRunDailyCleanup(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, nil)
	ctx := context.Background()

	readAt := fixedNow.Add(-91 * 24 * time.Hour)
	oldRead := seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-200*24*time.Hour), &readAt) // 双条件命中
	freshReadAt := fixedNow.Add(-time.Hour)
	seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-100*24*time.Hour), &freshReadAt) // 已读但未满 90 天
	seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-181*24*time.Hour), nil)          // 未读但超 180 天
	seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-time.Hour), nil)                 // 新通知

	if err := svc.RunDailyCleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if row, _ := st.GetByID(ctx, testUserID, oldRead.ID); row != nil {
		t.Fatal("已读超 90 天且创建超 180 天的通知应被删除")
	}
	// 剩下：已读未满 90 天的、未读未满 180 天的、新通知
	if n := st.countFor(testUserID); n != 2 {
		t.Fatalf("应剩 2 条（未满期的不删），got %d", n)
	}
	// 幂等：再跑一遍无变化、无错误
	if err := svc.RunDailyCleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if n := st.countFor(testUserID); n != 2 {
		t.Fatalf("重复清理不应再删，got %d", n)
	}
}

func boolPtr(b bool) *bool { return &b }

// TestNotifyMergesByMergeKey 高频自动化不再刷屏：同一个自动化（同 type +
// 同 merge_key）连续「运行」20 次，未读通知只有 1 条，内容是最后一次的；
// 每次都照样推 notification.received 事件。
func TestNotifyMergesByMergeKey(t *testing.T) {
	st := newFakeStore()
	pub := &fakePublisher{}
	svc := newTestService(st, pub)
	ctx := context.Background()

	const runs = 20
	for i := 0; i < runs; i++ {
		_, err := svc.Notify(ctx, testUserID, In{
			Type:     TypeAutomationFinished,
			Title:    "日报 运行成功",
			Body:     fmt.Sprintf("第 %d 次运行结果", i+1),
			Data:     map[string]any{"run_id": fmt.Sprintf("run-%d", i+1)},
			MergeKey: "automation:01962000-0000-7000-8000-0000000000aa",
		})
		if err != nil {
			t.Fatalf("第 %d 次通知失败: %v", i+1, err)
		}
	}
	if got := st.countFor(testUserID); got != 1 {
		t.Fatalf("连续运行 %d 次后应只有 1 条通知，得到 %d", runs, got)
	}
	unread, err := st.CountUnread(ctx, testUserID)
	if err != nil || unread != 1 {
		t.Fatalf("未读应只有 1 条: %d %v", unread, err)
	}
	rows, total, err := st.List(ctx, testUserID, false, 0, 10)
	if err != nil || total != 1 {
		t.Fatalf("列表应只有 1 条: %d %v", total, err)
	}
	if rows[0].Body != fmt.Sprintf("第 %d 次运行结果", runs) ||
		rows[0].Data["run_id"] != fmt.Sprintf("run-%d", runs) {
		t.Fatalf("内容应是最后一次的: %+v", rows[0])
	}
	if !rows[0].CreatedAt.Equal(fixedNow) {
		t.Fatalf("合并应刷新 created_at: %+v", rows[0].CreatedAt)
	}
	if pub.callCount() != runs {
		t.Fatalf("每次合并后都应推事件，得到 %d 次", pub.callCount())
	}
	if pub.payloads[runs-1].Body != rows[0].Body {
		t.Fatalf("事件内容应是最新结果: %+v", pub.payloads[runs-1])
	}
}

// TestNotifyMergeBoundaries 合并的边界：已读的不合并（新插）；已处理的
// 不合并；merge_key 不同互不影响；不 merge_key 的调用每次都新插。
func TestNotifyMergeBoundaries(t *testing.T) {
	st := newFakeStore()
	pub := &fakePublisher{}
	svc := newTestService(st, pub)
	ctx := context.Background()
	key := "automation:01962000-0000-7000-8000-0000000000bb"

	// 已读的行不是合并目标 → 新插
	readAt := fixedNow.Add(-time.Hour)
	read := seedRow(t, st, testUserID, TypeAutomationFinished, readAt, &readAt)
	seedRow := read
	_ = seedRow
	// 给已读行补 merge_key（直插绕过了 Notify）
	st.mu.Lock()
	r0 := st.rows[read.ID]
	r0.MergeKey = key
	st.rows[read.ID] = r0
	st.mu.Unlock()
	if _, err := svc.Notify(ctx, testUserID, In{Type: TypeAutomationFinished,
		Title: "t", Body: "b", MergeKey: key}); err != nil {
		t.Fatal(err)
	}
	if st.countFor(testUserID) != 2 {
		t.Fatalf("已读的行不应被合并，应新插一条: %d", st.countFor(testUserID))
	}
	// 新插的那条是合并目标：第二次调用合并进它
	second, err := svc.Notify(ctx, testUserID, In{Type: TypeAutomationFinished,
		Title: "t2", Body: "b2", MergeKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if st.countFor(testUserID) != 2 {
		t.Fatalf("未读未处理时应合并成一条: %d", st.countFor(testUserID))
	}
	// 已处理（resolved）的不合并
	st.mu.Lock()
	r1 := st.rows[second.ID]
	done := fixedNow.Add(time.Minute)
	r1.ResolvedAt = &done
	st.rows[second.ID] = r1
	st.mu.Unlock()
	if _, err := svc.Notify(ctx, testUserID, In{Type: TypeAutomationFinished,
		Title: "t3", Body: "b3", MergeKey: key}); err != nil {
		t.Fatal(err)
	}
	if st.countFor(testUserID) != 3 {
		t.Fatalf("已处理的行不应被合并: %d", st.countFor(testUserID))
	}
	// 不同 merge_key 各自一条
	if _, err := svc.Notify(ctx, testUserID, In{Type: TypeAutomationFinished,
		Title: "x", Body: "y", MergeKey: key + "-2"}); err != nil {
		t.Fatal(err)
	}
	if st.countFor(testUserID) != 4 {
		t.Fatalf("不同 merge_key 应各占一条: %d", st.countFor(testUserID))
	}
	// 无 merge_key 每次新插
	if _, err := svc.Notify(ctx, testUserID, In{Type: TypeAutomationFinished,
		Title: "n1", Body: ""}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Notify(ctx, testUserID, In{Type: TypeAutomationFinished,
		Title: "n2", Body: ""}); err != nil {
		t.Fatal(err)
	}
	if st.countFor(testUserID) != 6 {
		t.Fatalf("无 merge_key 应每次新插: %d", st.countFor(testUserID))
	}
}
