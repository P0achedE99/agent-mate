package finance

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 预算与告警的单元测试：档位只发最高一档、重复运行不重发、新周期清零、
// 通知未接线时跳过、usage 与展示换算。

func categoryPtr(c string) *string { return &c }

// seedBudget 往假存储里放一条启用中的预算（period=month）。
func seedBudget(t *testing.T, st *fakeStore, userID, id string, category *string, limit int64, thresholds []float64, alerted AlertedEntries) *Budget {
	t.Helper()
	now := time.Now().UTC()
	b := &Budget{
		ID: id, UserID: userID, Period: PeriodMonth, Category: category,
		LimitMinor: limit, AlertThresholds: ThresholdList(thresholds),
		Enabled: true, Alerted: alerted, CreatedAt: now, UpdatedAt: now,
	}
	st.budgets[id] = b
	return b
}

// seedExpense 放一笔支出，occurredAt 是 UTC+8 墙上时间。
func seedExpense(t *testing.T, st *fakeStore, userID string, amountMinor int64, category string, occurredAt time.Time) {
	t.Helper()
	id := idgen.NewID()
	st.expenses[id] = &Expense{
		ID: id, UserID: userID, AmountMinor: amountMinor, Currency: CurrencyCNY,
		Direction: DirectionExpense, Category: category, OccurredAt: occurredAt.UTC(),
	}
}

// TestAlertOnlyHighestThreshold 同一次运行只发满足条件里最高的一档。
func TestAlertOnlyHighestThreshold(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	notifier := &fakeNotifier{}
	svc := newTestService(st, nil, notifier, now)
	seedBudget(t, st, "u1", "b1", categoryPtr(CategoryFood), 10000, []float64{0.5, 0.8, 1.0}, nil)
	// usage = 0.82：0.5 与 0.8 都满足，但只发 0.8
	seedExpense(t, st, "u1", 8200, CategoryFood, testClock(t, 2026, time.November, 10, 12, 0))

	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("预算检查失败: %v", err)
	}
	if len(notifier.got) != 1 {
		t.Fatalf("应只发一条通知，实际 %d 条", len(notifier.got))
	}
	in := notifier.got[0]
	if in.Type != budgetAlertType {
		t.Fatalf("通知类型应为 budget_alert: %v", in.Type)
	}
	if in.Title != "本月餐饮预算已用 82%" {
		t.Fatalf("标题不符: %q", in.Title)
	}
	if in.Body != "已用 82.00 元，额度 100.00 元，剩余 18.00 元" {
		t.Fatalf("正文不符: %q", in.Body)
	}
	if in.Data["budget_id"] != "b1" || in.Data["period"] != "2026-11" || in.Data["category"] != CategoryFood {
		t.Fatalf("data 字段不符: %v", in.Data)
	}
	if usage, ok := in.Data["usage"].(float64); !ok || usage != 0.82 {
		t.Fatalf("usage 应为 0.82: %v", in.Data["usage"])
	}
	// 只记录 0.8 这一档
	if len(st.mergeCalls) != 1 || st.mergeCalls[0].Threshold != 0.8 || st.mergeCalls[0].Period != "2026-11" {
		t.Fatalf("应只记录 0.8 档: %+v", st.mergeCalls)
	}
}

// TestAlertNoResendOnRerun 重复运行不重发：已记录的档位不再触发。
func TestAlertNoResendOnRerun(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	notifier := &fakeNotifier{}
	svc := newTestService(st, nil, notifier, now)
	seedBudget(t, st, "u1", "b1", nil, 10000, []float64{0.5}, nil)
	seedExpense(t, st, "u1", 6000, CategoryFood, testClock(t, 2026, time.November, 10, 12, 0))

	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("预算检查失败: %v", err)
	}
	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("第二次预算检查失败: %v", err)
	}
	if len(notifier.got) != 1 || len(st.mergeCalls) != 1 {
		t.Fatalf("重复运行不应重发: 通知 %d 条，记录 %d 次", len(notifier.got), len(st.mergeCalls))
	}
}

// TestAlertOverLimitTitle 超支时标题写超支比例、正文写超出金额。
func TestAlertOverLimitTitle(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	notifier := &fakeNotifier{}
	svc := newTestService(st, nil, notifier, now)
	seedBudget(t, st, "u1", "b1", nil, 10000, []float64{0.5, 1.0}, nil)
	seedExpense(t, st, "u1", 11200, CategoryFood, testClock(t, 2026, time.November, 10, 12, 0))

	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("预算检查失败: %v", err)
	}
	if len(notifier.got) != 1 {
		t.Fatalf("应只发一条通知，实际 %d 条", len(notifier.got))
	}
	in := notifier.got[0]
	if in.Title != "本月总预算已超支 12%" {
		t.Fatalf("超支标题不符: %q", in.Title)
	}
	if in.Body != "已用 112.00 元，额度 100.00 元，已超出 12.00 元" {
		t.Fatalf("超支正文不符: %q", in.Body)
	}
	if st.mergeCalls[0].Threshold != 1.0 {
		t.Fatalf("超支时应记录 1.0 档: %+v", st.mergeCalls)
	}
}

// TestAlertPreviousPeriodIgnored 老周期的告警记录不阻塞当前周期。
func TestAlertPreviousPeriodIgnored(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	notifier := &fakeNotifier{}
	svc := newTestService(st, nil, notifier, now)
	seedBudget(t, st, "u1", "b1", nil, 10000, []float64{1.0},
		AlertedEntries{{Period: "2026-10", Threshold: 1.0}})
	seedExpense(t, st, "u1", 11000, CategoryFood, testClock(t, 2026, time.November, 3, 9, 0))

	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("预算检查失败: %v", err)
	}
	if len(notifier.got) != 1 {
		t.Fatalf("新周期应重新告警，实际 %d 条", len(notifier.got))
	}
}

// TestAlertNewPeriodResets 新周期开始 alerted 自动视为空（周期键过滤）。
func TestAlertNewPeriodResets(t *testing.T) {
	st := newFakeStore()
	notifier := &fakeNotifier{}
	// 11 月已告警 1.0 档
	nov := testClock(t, 2026, time.November, 15, 10, 0)
	svc := newTestService(st, nil, notifier, nov)
	seedBudget(t, st, "u1", "b1", nil, 10000, []float64{0.8, 1.0},
		AlertedEntries{{Period: "2026-11", Threshold: 0.8}, {Period: "2026-11", Threshold: 1.0}})
	seedExpense(t, st, "u1", 9900, CategoryFood, testClock(t, 2026, time.November, 3, 9, 0))
	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("预算检查失败: %v", err)
	}
	if len(notifier.got) != 0 {
		t.Fatalf("同周期同档位不应重发，实际 %d 条", len(notifier.got))
	}
	// 时钟走到 12 月：同样一笔已记录的档位不再拦，重新按 12 月比例告警
	dec := testClock(t, 2026, time.December, 2, 9, 0)
	svc2 := newTestService(st, nil, notifier, dec)
	seedExpense(t, st, "u1", 8100, CategoryFood, testClock(t, 2026, time.December, 1, 8, 0))
	if err := svc2.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("12 月预算检查失败: %v", err)
	}
	if len(notifier.got) != 1 || notifier.got[0].Data["period"] != "2026-12" {
		t.Fatalf("新周期应重新告警: %+v", notifier.got)
	}
}

// TestAlertSkipWhenNotifierNotWired 通知未接线：跳过发送且不记档位。
func TestAlertSkipWhenNotifierNotWired(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	svc := newTestService(st, nil, nil, now) // notifier = nil
	seedBudget(t, st, "u1", "b1", nil, 10000, []float64{0.5}, nil)
	seedExpense(t, st, "u1", 6000, CategoryFood, testClock(t, 2026, time.November, 10, 12, 0))

	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("预算检查失败: %v", err)
	}
	if len(st.mergeCalls) != 0 {
		t.Fatalf("未接线不应记档位: %+v", st.mergeCalls)
	}
	if b := st.budgets["b1"]; len(b.Alerted) != 0 {
		t.Fatalf("预算的 alerted 应保持为空: %+v", b.Alerted)
	}
}

// TestAlertNotifyFailureRetry 通知发送失败不记档位，下次任务重试。
func TestAlertNotifyFailureRetry(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	notifier := &fakeNotifier{err: context.DeadlineExceeded}
	svc := newTestService(st, nil, notifier, now)
	seedBudget(t, st, "u1", "b1", nil, 10000, []float64{0.5}, nil)
	seedExpense(t, st, "u1", 6000, CategoryFood, testClock(t, 2026, time.November, 10, 12, 0))

	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("预算检查不应因单条通知失败而失败: %v", err)
	}
	if len(st.mergeCalls) != 0 {
		t.Fatalf("发送失败不应记档位: %+v", st.mergeCalls)
	}
	// 下次任务：通知恢复，成功发送并记录
	notifier.err = nil
	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("重试预算检查失败: %v", err)
	}
	if len(notifier.got) != 1 || len(st.mergeCalls) != 1 {
		t.Fatalf("恢复后应发送并记录一次: %+v %+v", notifier.got, st.mergeCalls)
	}
}

// TestAlertBelowThresholds 未达任何档位不发通知。
func TestAlertBelowThresholds(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	notifier := &fakeNotifier{}
	svc := newTestService(st, nil, notifier, now)
	seedBudget(t, st, "u1", "b1", nil, 10000, []float64{0.5}, nil)
	seedExpense(t, st, "u1", 3000, CategoryFood, testClock(t, 2026, time.November, 10, 12, 0))
	if err := svc.RunBudgetCheck(t.Context()); err != nil {
		t.Fatalf("预算检查失败: %v", err)
	}
	if len(notifier.got) != 0 || len(st.mergeCalls) != 0 {
		t.Fatal("未达档位不应发通知或记录")
	}
}

// TestUsageOf 使用比例保留 4 位小数。
func TestUsageOf(t *testing.T) {
	cases := []struct {
		spent, limit int64
		want         float64
	}{
		{8000, 10000, 0.8},
		{0, 10000, 0},
		{10000, 10000, 1},
		{1, 3, 0.3333},
		{2, 3, 0.6667},
	}
	for _, c := range cases {
		if got := usageOf(c.spent, c.limit); got != c.want {
			t.Fatalf("usageOf(%d,%d) = %v，期望 %v", c.spent, c.limit, got, c.want)
		}
	}
}

// TestYuanStr 整数分转元的显示串（不经浮点）。
func TestYuanStr(t *testing.T) {
	cases := []struct {
		minor int64
		want  string
	}{
		{123456, "1234.56"},
		{5, "0.05"},
		{0, "0.00"},
		{-620, "-6.20"},
		{1, "0.01"},
	}
	for _, c := range cases {
		if got := yuanStr(c.minor); got != c.want {
			t.Fatalf("yuanStr(%d) = %q，期望 %q", c.minor, got, c.want)
		}
	}
}

// TestNormalizeThresholds 档位校验：范围、个数、升序不重复、默认值。
func TestNormalizeThresholds(t *testing.T) {
	// 创建：省略或空 → 默认 [0.8]
	for _, in := range [][]float64{nil, {}} {
		got, err := normalizeCreateThresholds(in)
		if err != nil || len(got) != 1 || got[0] != defaultAlertThreshold {
			t.Fatalf("空档位应默认 [0.8]: %v %v", got, err)
		}
	}
	// 合法
	if _, err := normalizeThresholds([]float64{0.5, 0.8, 1}); err != nil {
		t.Fatalf("0.5/0.8/1 应合法: %v", err)
	}
	// 越界
	for _, bad := range [][]float64{{0.4}, {1.1}, {0.49}} {
		if _, err := normalizeThresholds(bad); errsFromTest(err).HTTP != 422 {
			t.Fatalf("档位 %v 应 422: %v", bad, err)
		}
	}
	// 乱序 / 重复
	for _, bad := range [][]float64{{0.9, 0.8}, {0.8, 0.8}} {
		if _, err := normalizeThresholds(bad); errsFromTest(err).HTTP != 422 {
			t.Fatalf("档位 %v 应 422: %v", bad, err)
		}
	}
	// 超过 3 个
	if _, err := normalizeThresholds([]float64{0.5, 0.7, 0.9, 1}); errsFromTest(err).HTTP != 422 {
		t.Fatal("4 个档位应 422")
	}
}

// TestCreateBudgetConflict 同一周期同一范围重复创建映射成 409/13503。
func TestCreateBudgetConflict(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	svc := newTestService(st, nil, nil, now)
	// 餐饮预算
	_, err := svc.CreateBudget(t.Context(), "u1", BudgetCreateRequest{
		Period: PeriodMonth, Category: categoryPtr(CategoryFood), LimitMinor: 10000,
	})
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	// 同范围重复 → 假存储按唯一约束语义报错 → 409
	st.insertBudgetErr = &pgconn.PgError{Code: "23505"}
	_, err = svc.CreateBudget(t.Context(), "u1", BudgetCreateRequest{
		Period: PeriodMonth, Category: categoryPtr(CategoryFood), LimitMinor: 20000,
	})
	be := errsFromTest(err)
	if be == nil || be.HTTP != 409 || be.Code != 13503 {
		t.Fatalf("重复创建应 409/13503，得到 %v", err)
	}
	// 总预算（category 省略）
	st.insertBudgetErr = nil
	dto, err := svc.CreateBudget(t.Context(), "u1", BudgetCreateRequest{
		Period: PeriodMonth, LimitMinor: 500000,
	})
	if err != nil {
		t.Fatalf("总预算创建失败: %v", err)
	}
	if dto.Category != nil || dto.AlertThresholds[0] != defaultAlertThreshold || dto.Enabled != true {
		t.Fatalf("总预算默认字段不符: %+v", dto)
	}
	// 收入分类不能做预算范围
	if _, err := svc.CreateBudget(t.Context(), "u1", BudgetCreateRequest{
		Period: PeriodMonth, Category: categoryPtr(CategorySalary), LimitMinor: 10000,
	}); errsFromTest(err).HTTP != 422 {
		t.Fatal("收入分类做预算应 422")
	}
	// 空 category 字符串视为总预算
	dto2, err := svc.CreateBudget(t.Context(), "u2", BudgetCreateRequest{
		Period: PeriodMonth, Category: categoryPtr(""), LimitMinor: 10000,
	})
	if err != nil || dto2.Category != nil {
		t.Fatalf("空 category 应视为总预算: %+v %v", dto2, err)
	}
}

// TestUpdateBudgetKeepsAlerted 修改额度或档位后，当前周期已告警档位保留。
func TestUpdateBudgetKeepsAlerted(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	svc := newTestService(st, nil, nil, now)
	b := seedBudget(t, st, "u1", "b1", nil, 10000, []float64{0.8},
		AlertedEntries{{Period: "2026-11", Threshold: 0.8}})
	dto, err := svc.UpdateBudget(t.Context(), "u1", "b1", UpdateBudgetRequest{
		LimitMinor: int64Ptr(20000),
	})
	if err != nil {
		t.Fatalf("修改预算失败: %v", err)
	}
	if dto.LimitMinor != 20000 || dto.SpentMinor != 0 || dto.Usage != 0 {
		t.Fatalf("修改后的实时字段不符: %+v", dto)
	}
	if len(b.Alerted) != 1 || b.Alerted[0].Threshold != 0.8 {
		t.Fatalf("已告警档位应保留: %+v", b.Alerted)
	}
	// 空数组档位 → 422
	if _, err := svc.UpdateBudget(t.Context(), "u1", "b1", UpdateBudgetRequest{
		AlertThresholds: []float64{},
	}); errsFromTest(err).HTTP != 422 {
		t.Fatal("空档位数组应 422")
	}
	// 全空请求 → 422
	if _, err := svc.UpdateBudget(t.Context(), "u1", "b1", UpdateBudgetRequest{}); errsFromTest(err).HTTP != 422 {
		t.Fatal("无字段修改应 422")
	}
	// 越权 → 404
	if _, err := svc.UpdateBudget(t.Context(), "u2", "b1", UpdateBudgetRequest{
		Enabled: boolPtr(true),
	}); errsFromTest(err).HTTP != 404 {
		t.Fatal("越权修改应 404")
	}
}

func int64Ptr(v int64) *int64 { return &v }
func boolPtr(v bool) *bool    { return &v }
