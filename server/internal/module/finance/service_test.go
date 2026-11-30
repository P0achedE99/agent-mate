package finance

import (
	"strings"
	"testing"
	"time"
)

// 月份归属（UTC+8）、按天补零、分类校验与创建默认值的单元测试。

// TestMonthKeyUTC8Boundary 月份按 UTC+8 归属：北京时间的月首/月末分界。
func TestMonthKeyUTC8Boundary(t *testing.T) {
	cases := []struct {
		at   time.Time
		want string
	}{
		// 2026-10-31T16:30Z = 2026-11-01 00:30 +08 → 11 月
		{time.Date(2026, 10, 31, 16, 30, 0, 0, time.UTC), "2026-11"},
		// 2026-11-30T16:00Z = 2026-12-01 00:00 +08 → 12 月
		{time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC), "2026-12"},
		// 2026-11-01T15:59Z = 2026-11-01 23:59 +08 → 还是 11 月
		{time.Date(2026, 11, 1, 15, 59, 59, 0, time.UTC), "2026-11"},
		// 2026-12-31T16:00Z = 2027-01-01 00:00 +08 → 跨年
		{time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC), "2027-01"},
	}
	for _, c := range cases {
		if got := monthKey(c.at); got != c.want {
			t.Fatalf("monthKey(%v) = %s，期望 %s", c.at, got, c.want)
		}
	}
}

// TestMonthRange 月范围是 UTC+8 自然月，左闭右开。
func TestMonthRange(t *testing.T) {
	from, to, err := monthRange("2026-11")
	if err != nil {
		t.Fatalf("monthRange 失败: %v", err)
	}
	wantFrom := time.Date(2026, 11, 1, 0, 0, 0, 0, tzCN)
	wantTo := time.Date(2026, 12, 1, 0, 0, 0, 0, tzCN)
	if !from.Equal(wantFrom) || !to.Equal(wantTo) {
		t.Fatalf("月范围不符: %v ~ %v", from, to)
	}
	if _, _, err := monthRange("2026-13"); err == nil {
		t.Fatal("非法月份键应报错")
	}
}

// TestParseMonthKey 只接受真实月份的 YYYY-MM。
func TestParseMonthKey(t *testing.T) {
	valid := []string{"2026-01", "2026-11", "2027-12"}
	invalid := []string{"2026-13", "2026-00", "2026-1", "26-11", "202611", "", "2026-MAY", "2026-11 "}
	for _, s := range valid {
		if !parseMonthKey(s) {
			t.Fatalf("%q 应合法", s)
		}
	}
	for _, s := range invalid {
		if parseMonthKey(s) {
			t.Fatalf("%q 应不合法", s)
		}
	}
}

// TestDayNumToDate 日序号换回日期串（与 SQL 的桶公式一致）。
func TestDayNumToDate(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 30, 0, 0, tzCN) // UTC+8 的 11 月 1 日凌晨
	dayNum := (at.UTC().Unix() + 28800) / 86400
	if got := dayNumToDate(dayNum); got != "2026-11-01" {
		t.Fatalf("dayNumToDate = %s，期望 2026-11-01", got)
	}
	// 2026-10-31T16:30Z（北京 11-01 00:30）也应归到 11-01
	dayNum = (time.Date(2026, 10, 31, 16, 30, 0, 0, time.UTC).Unix() + 28800) / 86400
	if got := dayNumToDate(dayNum); got != "2026-11-01" {
		t.Fatalf("跨时区边界归日错误: %s", got)
	}
}

// TestFillDays 整月每天一条，没有数据的日子补零。
func TestFillDays(t *testing.T) {
	rows := []DayStatRow{
		{DayNum: dayNumOf(2026, 11, 3), Direction: DirectionExpense, TotalMinor: 200},
		{DayNum: dayNumOf(2026, 11, 3), Direction: DirectionIncome, TotalMinor: 500},
		{DayNum: dayNumOf(2026, 11, 15), Direction: DirectionExpense, TotalMinor: 3500},
	}
	days := fillDays("2026-11", rows)
	if len(days) != 30 {
		t.Fatalf("11 月应有 30 天，实际 %d", len(days))
	}
	// 补零
	if days[0] != (DayStatDTO{Date: "2026-11-01"}) {
		t.Fatalf("11-01 应补零: %+v", days[0])
	}
	if days[29].Date != "2026-11-30" || days[29].ExpenseMinor != 0 {
		t.Fatalf("11-30 应补零: %+v", days[29])
	}
	// 同一天两个方向合并
	if days[2].Date != "2026-11-03" || days[2].ExpenseMinor != 200 || days[2].IncomeMinor != 500 {
		t.Fatalf("11-03 应合并两个方向: %+v", days[2])
	}
	if days[14].ExpenseMinor != 3500 || days[14].IncomeMinor != 0 {
		t.Fatalf("11-15 数据不符: %+v", days[14])
	}
}

func dayNumOf(y int, m time.Month, d int) int64 {
	at := time.Date(y, m, d, 12, 0, 0, 0, tzCN) // 当天中午，绝对落在该 UTC+8 日
	return (at.UTC().Unix() + 28800) / 86400
}

// TestIsValidCategory 方向与分类的固定清单校验。
func TestIsValidCategory(t *testing.T) {
	truthy := [][2]string{
		{DirectionExpense, CategoryFood}, {DirectionExpense, CategoryTransport},
		{DirectionExpense, CategorySocial}, {DirectionExpense, CategoryOther},
		{DirectionIncome, CategorySalary}, {DirectionIncome, CategoryBonus},
		{DirectionIncome, CategoryInvestment}, {DirectionIncome, CategoryOther},
	}
	falsy := [][2]string{
		{DirectionIncome, CategoryFood}, {DirectionIncome, CategoryTransport},
		{DirectionExpense, CategorySalary}, {DirectionExpense, CategoryInvestment},
		{"", CategoryFood}, {DirectionExpense, "yacht"}, {DirectionIncome, ""},
	}
	for _, p := range truthy {
		if !isValidCategory(p[0], p[1]) {
			t.Fatalf("%s+%s 应合法", p[0], p[1])
		}
	}
	for _, p := range falsy {
		if isValidCategory(p[0], p[1]) {
			t.Fatalf("%s+%s 应不合法", p[0], p[1])
		}
	}
}

// TestNormalizeExpense 创建默认值与字段校验。
func TestNormalizeExpense(t *testing.T) {
	now := time.Date(2026, 11, 27, 6, 0, 0, 0, time.UTC)
	// 全省略 → expense / other / manual / CNY / 现在
	e, err := normalizeExpense("u1", ExpenseCreateRequest{AmountMinor: 3500}, now)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if e.Direction != DirectionExpense || e.Category != CategoryOther || e.Source != SourceManual ||
		e.Currency != CurrencyCNY || !e.OccurredAt.Equal(now) {
		t.Fatalf("默认值不符: %+v", e)
	}
	if e.ID == "" {
		t.Fatal("ID 应由应用层生成")
	}
	// 指定 occurred_at 保留
	at := time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)
	e, err = normalizeExpense("u1", ExpenseCreateRequest{AmountMinor: 100, OccurredAt: &at}, now)
	if err != nil || !e.OccurredAt.Equal(at) {
		t.Fatalf("occurred_at 应保留: %v %v", e.OccurredAt, err)
	}
	// 方向与分类不匹配 → 422，错误信息指出字段名
	_, err = normalizeExpense("u1", ExpenseCreateRequest{AmountMinor: 100, Direction: DirectionIncome, Category: CategoryFood}, now)
	be := errsFromTest(err)
	if be == nil || be.HTTP != 422 || !containsStr(be.UserMsg, "category") || !containsStr(be.UserMsg, "direction") {
		t.Fatalf("不匹配应 422 并指出字段: %v", err)
	}
	// 金额边界
	_, err = normalizeExpense("u1", ExpenseCreateRequest{AmountMinor: 0}, now)
	if errsFromTest(err).HTTP != 422 {
		t.Fatal("金额 0 应 422")
	}
	_, err = normalizeExpense("u1", ExpenseCreateRequest{AmountMinor: maxAmountMinor + 1}, now)
	if errsFromTest(err).HTTP != 422 {
		t.Fatal("金额超上限应 422")
	}
	_, err = normalizeExpense("u1", ExpenseCreateRequest{AmountMinor: maxAmountMinor}, now)
	if err != nil {
		t.Fatalf("金额恰在上限应通过: %v", err)
	}
	// 币种只支持 CNY
	_, err = normalizeExpense("u1", ExpenseCreateRequest{AmountMinor: 100, Currency: "USD"}, now)
	if errsFromTest(err).HTTP != 422 || !containsStr(errsFromTest(err).UserMsg, "currency") {
		t.Fatalf("非 CNY 应 422 并指出字段: %v", err)
	}
}

// TestStatsDefaultsAndValidation 月统计的月份参数处理。
func TestStatsDefaultsAndValidation(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	svc := newTestService(newFakeStore(), nil, nil, now)
	// 缺省当月
	stats, err := svc.Stats(t.Context(), "u1", "")
	if err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if stats.Month != "2026-11" || len(stats.ByDay) != 30 || stats.ByCategory == nil || stats.Budgets == nil {
		t.Fatalf("缺省月份统计不符: %+v", stats)
	}
	// 指定月份
	stats, err = svc.Stats(t.Context(), "u1", "2026-02")
	if err != nil || stats.Month != "2026-02" || len(stats.ByDay) != 28 {
		t.Fatalf("2026-02 应 28 天: %+v %v", stats, err)
	}
	// 非法月份 → 422
	if _, err := svc.Stats(t.Context(), "u1", "2026-13"); errsFromTest(err).HTTP != 422 {
		t.Fatal("非法月份应 422")
	}
}

// TestCreateAndDeleteExpense 创建与删除的越权口径。
func TestCreateAndDeleteExpense(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	svc := newTestService(st, nil, nil, now)
	dto, err := svc.Create(t.Context(), "u1", ExpenseCreateRequest{
		AmountMinor: 3500, Direction: DirectionExpense, Category: CategoryFood,
	})
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	// 本人可见
	if got, err := svc.Get(t.Context(), "u1", dto.ID); err != nil || got.ID != dto.ID {
		t.Fatalf("本人查询失败: %v %v", got, err)
	}
	// 他人 404
	if _, err := svc.Get(t.Context(), "u2", dto.ID); errsFromTest(err).HTTP != 404 {
		t.Fatalf("越权查询应 404: %v", err)
	}
	// 他人删除 404，本人删除成功
	if err := svc.Delete(t.Context(), "u2", dto.ID); errsFromTest(err).HTTP != 404 {
		t.Fatalf("越权删除应 404: %v", err)
	}
	if err := svc.Delete(t.Context(), "u1", dto.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if err := svc.Delete(t.Context(), "u1", dto.ID); errsFromTest(err).HTTP != 404 {
		t.Fatal("重复删除应 404")
	}
}

// TestListWithFilterAndSum 列表、筛选与合计（已知数据）。
func TestListWithFilterAndSum(t *testing.T) {
	now := testClock(t, 2026, time.November, 15, 10, 0)
	st := newFakeStore()
	svc := newTestService(st, nil, nil, now)
	// 已知数据：餐饮 3500+2000，交通 2350，工资 1200000
	seed := []ExpenseCreateRequest{
		{AmountMinor: 3500, Direction: DirectionExpense, Category: CategoryFood,
			OccurredAt: atUTC8(t, 2026, 11, 1, 12)},
		{AmountMinor: 2350, Direction: DirectionExpense, Category: CategoryTransport,
			OccurredAt: atUTC8(t, 2026, 11, 2, 9)},
		{AmountMinor: 2000, Direction: DirectionExpense, Category: CategoryFood,
			OccurredAt: atUTC8(t, 2026, 11, 3, 12)},
		{AmountMinor: 1200000, Direction: DirectionIncome, Category: CategorySalary,
			OccurredAt: atUTC8(t, 2026, 11, 5, 10)},
	}
	for _, req := range seed {
		if _, err := svc.Create(t.Context(), "u1", req); err != nil {
			t.Fatalf("造数失败: %v", err)
		}
	}
	// 他人的一笔不进 u1 的统计
	if _, err := svc.Create(t.Context(), "u2", ExpenseCreateRequest{AmountMinor: 99999}); err != nil {
		t.Fatalf("造数失败: %v", err)
	}

	page, err := svc.List(t.Context(), "u1", ListFilter{}, 1, 10)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if page.Total != 4 || len(page.List) != 4 {
		t.Fatalf("总数不符: total=%d len=%d", page.Total, len(page.List))
	}
	// 按发生时间倒序：工资（11-05）在最前
	if page.List[0].Category != CategorySalary {
		t.Fatalf("倒序排序不符: %+v", page.List[0])
	}
	// sum：全部
	if page.Sum.ExpenseMinor != 7850 || page.Sum.IncomeMinor != 1200000 {
		t.Fatalf("sum 不符: %+v", page.Sum)
	}
	// 筛选：只看餐饮 → sum 只算餐饮
	page, err = svc.List(t.Context(), "u1", ListFilter{Category: CategoryFood}, 1, 10)
	if err != nil || page.Total != 2 || page.Sum.ExpenseMinor != 5500 || page.Sum.IncomeMinor != 0 {
		t.Fatalf("餐饮筛选不符: %+v %v", page, err)
	}
	// 筛选 direction=income
	page, err = svc.List(t.Context(), "u1", ListFilter{Direction: DirectionIncome}, 1, 10)
	if err != nil || page.Total != 1 || page.Sum.IncomeMinor != 1200000 {
		t.Fatalf("收入筛选不符: %+v %v", page, err)
	}
	// 分页：page_size=2 的第一页
	page, err = svc.List(t.Context(), "u1", ListFilter{}, 1, 2)
	if err != nil || len(page.List) != 2 || page.Total != 4 {
		t.Fatalf("分页不符: %+v", page)
	}
	// sum 与分页无关：仍是全量合计
	if page.Sum.ExpenseMinor != 7850 {
		t.Fatalf("sum 不应随分页变化: %+v", page.Sum)
	}
	// 月统计与已知数据核对
	stats, err := svc.Stats(t.Context(), "u1", "2026-11")
	if err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if stats.ExpenseTotalMinor != 7850 || stats.IncomeTotalMinor != 1200000 {
		t.Fatalf("月合计不符: %+v", stats)
	}
	if len(stats.ByCategory) != 3 || stats.ByCategory[0].TotalMinor != 1200000 ||
		stats.ByCategory[1].TotalMinor != 5500 || stats.ByCategory[2].TotalMinor != 2350 {
		t.Fatalf("分类统计应按金额降序: %+v", stats.ByCategory)
	}
	// by_day 抽查：11-01 餐饮 3500；11-05 收入 1200000
	for _, d := range stats.ByDay {
		if d.Date == "2026-11-01" && d.ExpenseMinor != 3500 {
			t.Fatalf("11-01 支出应 3500: %+v", d)
		}
		if d.Date == "2026-11-05" && d.IncomeMinor != 1200000 {
			t.Fatalf("11-05 收入应 1200000: %+v", d)
		}
	}
}

func atUTC8(t *testing.T, y int, m time.Month, d, hh int) *time.Time {
	t.Helper()
	at := time.Date(y, m, d, hh, 0, 0, 0, tzCN)
	return &at
}

func containsStr(s, sub string) bool { return strings.Contains(s, sub) }
