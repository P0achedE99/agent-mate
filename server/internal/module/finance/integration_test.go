package finance

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（含 pgvector，从零跑全量迁移）。
// 设置环境变量 AGENTMATE_TEST_PG_DSN 才会执行，数据库用一次性专用库
//（不要指向 5433 上的开发库）。例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:agentmate@127.0.0.1:15444/agentmate_test_finance?sslmode=disable' \
//	  go test ./internal/module/finance -run Int
//
// 不连任何真实模型与外部服务；预算告警的通知用记录调用的假实现。

var (
	intOnce sync.Once
	intDB   *gorm.DB
	intSQL  *sql.DB
	intErr  error
	intMu   sync.Mutex
)

func setupInt(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过记账集成测试")
	}
	intMu.Lock()
	defer intMu.Unlock()
	intOnce.Do(func() {
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
		if err != nil {
			intErr = fmt.Errorf("连接测试库失败: %w", err)
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			intErr = err
			return
		}
		if err := migrations.Up(sqlDB); err != nil {
			intErr = fmt.Errorf("迁移失败: %w", err)
			return
		}
		intDB = db
		intSQL = sqlDB
	})
	if intErr != nil {
		t.Fatalf("集成装置初始化失败: %v", intErr)
	}
	return intDB
}

// intRunSQLFile 从磁盘读迁移 SQL 并整段执行（pgx 对无参 Exec 走 simple
// 协议，支持多语句与 $$ 函数体）。路径相对本包目录到 server/migrations。
func intRunSQLFile(t *testing.T, name string) {
	t.Helper()
	raw, err := os.ReadFile("../../../migrations/" + name)
	if err != nil {
		t.Fatalf("读取迁移文件失败: %v", err)
	}
	if _, err := intSQL.ExecContext(context.Background(), string(raw)); err != nil {
		t.Fatalf("执行 %s 失败: %v", name, err)
	}
}

// TestIntMigrateUpDown 迁移 up/down 成对：down 后两张表与辅助函数消失，
// 重新 up 后表与约束恢复可用。
func TestIntMigrateUpDown(t *testing.T) {
	setupInt(t)
	// down：000030 的回滚
	intRunSQLFile(t, "000030_finance.down.sql")
	for _, table := range []string{"expenses", "budgets"} {
		var n int64
		if err := intDB.Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_name = ?", table).
			Scan(&n).Error; err != nil || n != 0 {
			t.Fatalf("回滚后 %s 应不存在 (count=%d err=%v)", table, n, err)
		}
	}
	// up：恢复建表
	intRunSQLFile(t, "000030_finance.up.sql")
	for _, table := range []string{"expenses", "budgets"} {
		var n int64
		if err := intDB.Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_name = ?", table).
			Scan(&n).Error; err != nil || n != 1 {
			t.Fatalf("重建后 %s 应存在 (count=%d err=%v)", table, n, err)
		}
	}
	// 重建后的 budgets 能插一行（jsonb 数组约束放行合法值）
	b := Budget{
		ID: idgen.NewID(), UserID: idgen.NewID(), Period: PeriodMonth,
		LimitMinor: 10000, AlertThresholds: ThresholdList{0.8},
		Enabled: true, Alerted: AlertedEntries{},
	}
	if err := intDB.Create(&b).Error; err != nil {
		t.Fatalf("重建后写入预算失败: %v", err)
	}
	// jsonb 约束拦截非法值：alert_thresholds 放对象数组应被 CHECK 拒绝
	bad := Budget{
		ID: idgen.NewID(), UserID: b.UserID, Period: PeriodMonth,
		LimitMinor: 10000, AlertThresholds: ThresholdList{0.9},
		Enabled: true, Alerted: AlertedEntries{{Period: "2026-11"}},
	}
	// alerted 里塞一个非对象元素（直接改库绕过应用层校验）
	if err := intDB.Create(&bad).Error; err == nil {
		if err := intDB.Exec(`UPDATE budgets SET alerted = '[1]'::jsonb WHERE id = ?`, bad.ID).Error; err == nil {
			t.Fatal("alerted 非对象数组应被 CHECK 约束拒绝")
		}
	}
}

// TestIntBudgetUniqueNULLS 唯一约束含 NULL：总预算（category NULL）也唯一。
func TestIntBudgetUniqueNULLS(t *testing.T) {
	db := setupInt(t)
	repo := NewRepo(db)
	userA, userB := idgen.NewID(), idgen.NewID()
	mk := func(userID string, category *string) *Budget {
		now := time.Now().UTC()
		return &Budget{
			ID: idgen.NewID(), UserID: userID, Period: PeriodMonth, Category: category,
			LimitMinor: 10000, AlertThresholds: ThresholdList{0.8},
			Enabled: true, Alerted: AlertedEntries{}, CreatedAt: now, UpdatedAt: now,
		}
	}
	// 同一用户两个总预算（category 均 NULL）→ 冲突
	if err := repo.InsertBudget(context.Background(), mk(userA, nil)); err != nil {
		t.Fatalf("写入第一个总预算失败: %v", err)
	}
	err := repo.InsertBudget(context.Background(), mk(userA, nil))
	if !isUniqueViolation(err) {
		t.Fatalf("第二个总预算应触发唯一约束，得到 %v", err)
	}
	// 同一用户总预算 + 分类预算 → 不冲突
	food := CategoryFood
	if err := repo.InsertBudget(context.Background(), mk(userA, &food)); err != nil {
		t.Fatalf("同用户分类预算不应冲突: %v", err)
	}
	// 不同用户的总预算 → 不冲突
	if err := repo.InsertBudget(context.Background(), mk(userB, nil)); err != nil {
		t.Fatalf("不同用户总预算不应冲突: %v", err)
	}
	// 服务层把约束冲突映射成 409
	now := testClock(t, 2026, time.November, 15, 10, 0)
	svc := newTestService(repo, nil, nil, now)
	_, err = svc.CreateBudget(context.Background(), userA, BudgetCreateRequest{
		Period: PeriodMonth, LimitMinor: 20000,
	})
	if be := errs.From(err); be == nil || be.HTTP != 409 {
		t.Fatalf("重复创建应 409，得到 %v", err)
	}
}

// TestIntExpenseIsolationAndList 越权访问与筛选合计（真实 SQL）。
func TestIntExpenseIsolationAndList(t *testing.T) {
	db := setupInt(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userA, userB := idgen.NewID(), idgen.NewID()

	seed := func(userID string, amount int64, category string, direction string, at time.Time) string {
		e := &Expense{
			ID: idgen.NewID(), UserID: userID, AmountMinor: amount, Currency: CurrencyCNY,
			Direction: direction, Category: category, OccurredAt: at.UTC(), Source: SourceManual,
		}
		if err := repo.InsertExpense(ctx, e); err != nil {
			t.Fatalf("造数失败: %v", err)
		}
		return e.ID
	}
	nov := func(d, hh int) time.Time {
		return time.Date(2026, 11, d, hh, 0, 0, 0, tzCN)
	}
	idFood1 := seed(userA, 3500, CategoryFood, DirectionExpense, nov(1, 12))
	seed(userA, 2000, CategoryFood, DirectionExpense, nov(3, 12))
	seed(userA, 2350, CategoryTransport, DirectionExpense, nov(2, 9))
	seed(userA, 1200000, CategorySalary, DirectionIncome, nov(5, 10))
	seed(userB, 99999, CategoryFood, DirectionExpense, nov(1, 12))

	// 越权：他人读不到、改不了、删不掉
	if e, err := repo.GetExpense(ctx, userB, idFood1); err != nil || e != nil {
		t.Fatalf("越权读取应返回 nil: %v %v", e, err)
	}
	own, err := repo.GetExpense(ctx, userA, idFood1)
	if err != nil || own == nil {
		t.Fatalf("本人读取失败: %v %v", own, err)
	}
	// userB 冒持 userA 的行 ID 修改：WHERE 带归属，不应生效
	forged := *own
	forged.UserID = userB
	forged.AmountMinor = 1
	if changed, err := repo.UpdateExpense(ctx, &forged); err != nil || changed {
		t.Fatalf("越权更新不应生效: %v %v", changed, err)
	}
	if deleted, err := repo.DeleteExpense(ctx, userB, idFood1); err != nil || deleted {
		t.Fatalf("越权删除不应生效: %v %v", deleted, err)
	}

	// 筛选与合计（已知数据）
	f := ListFilter{Category: CategoryFood}
	rows, total, err := repo.ListExpenses(ctx, userA, f, 0, 10)
	if err != nil || total != 2 || len(rows) != 2 {
		t.Fatalf("餐饮筛选不符: total=%d err=%v", total, err)
	}
	sum, err := repo.SumExpenses(ctx, userA, ListFilter{})
	if err != nil || sum.ExpenseMinor != 7850 || sum.IncomeMinor != 1200000 {
		t.Fatalf("合计不符: %+v err=%v", sum, err)
	}
	// 只看本人数据
	sumB, err := repo.SumExpenses(ctx, userB, ListFilter{})
	if err != nil || sumB.ExpenseMinor != 99999 || sumB.IncomeMinor != 0 {
		t.Fatalf("他人合计不符: %+v err=%v", sumB, err)
	}
	// q 搜索备注（含 % 的输入按字面匹配）
	note := "含%的备注"
	seed(userA, 500, CategoryOther, DirectionExpense, nov(6, 12))
	if changed, err := repo.UpdateExpense(ctx, &Expense{
		ID: idFood1, UserID: userA, AmountMinor: 3500, Direction: DirectionExpense,
		Category: CategoryFood, OccurredAt: nov(1, 12).UTC(), Note: note, UpdatedAt: time.Now().UTC(),
	}); err != nil || !changed {
		t.Fatalf("写备注失败: %v %v", changed, err)
	}
	rows, _, err = repo.ListExpenses(ctx, userA, ListFilter{Q: "%的备注"}, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].Note != note {
		t.Fatalf("q 搜索不符: %v %v", rows, err)
	}
	// 更新生效
	got, _ := repo.GetExpense(ctx, userA, idFood1)
	if got.Note != note {
		t.Fatalf("备注应已更新: %+v", got)
	}
}

// TestIntStatsUTC8Boundary 按天统计的 UTC+8 归日与整月补零。
func TestIntStatsUTC8Boundary(t *testing.T) {
	db := setupInt(t)
	repo := NewRepo(db)
	ctx := context.Background()
	user := idgen.NewID()
	// 北京时间 2026-11-01 00:30（UTC 10-31 16:30）→ 归 11-01
	inMonthStart := time.Date(2026, 10, 31, 16, 30, 0, 0, time.UTC)
	// 北京时间 2026-11-30 23:30（UTC 11-30 15:30）→ 归 11-30
	inMonthEnd := time.Date(2026, 11, 30, 15, 30, 0, 0, time.UTC)
	// 北京时间 2026-12-01 00:30 → 不在 11 月范围
	nextMonth := time.Date(2026, 11, 30, 16, 30, 0, 0, time.UTC)
	for _, at := range []struct {
		amount int64
		dir    string
		at     time.Time
	}{
		{100, DirectionExpense, inMonthStart},
		{200, DirectionExpense, inMonthEnd},
		{50, DirectionIncome, inMonthEnd},
		{999, DirectionExpense, nextMonth},
	} {
		e := &Expense{
			ID: idgen.NewID(), UserID: user, AmountMinor: at.amount, Currency: CurrencyCNY,
			Direction: at.dir, Category: CategoryOther, OccurredAt: at.at.UTC(), Source: SourceManual,
		}
		if err := repo.InsertExpense(ctx, e); err != nil {
			t.Fatalf("造数失败: %v", err)
		}
	}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, tzCN)
	to := time.Date(2026, 12, 1, 0, 0, 0, 0, tzCN)
	dayRows, err := repo.StatsByDay(ctx, user, from, to)
	if err != nil {
		t.Fatalf("按天统计失败: %v", err)
	}
	days := fillDays("2026-11", dayRows)
	if len(days) != 30 {
		t.Fatalf("应补齐 30 天: %d", len(days))
	}
	if days[0].Date != "2026-11-01" || days[0].ExpenseMinor != 100 {
		t.Fatalf("月首 UTC+8 边界归日错误: %+v", days[0])
	}
	if days[29].Date != "2026-11-30" || days[29].ExpenseMinor != 200 || days[29].IncomeMinor != 50 {
		t.Fatalf("月末数据不符: %+v", days[29])
	}
	if days[1].ExpenseMinor != 0 || days[14].ExpenseMinor != 0 {
		t.Fatalf("无数据的日子应补零: %+v %+v", days[1], days[14])
	}
	// 预算已用（总预算，无分类过滤）只算 11 月支出 300
	spent, err := repo.SumExpenseInRange(ctx, user, from, to, nil)
	if err != nil || spent != 300 {
		t.Fatalf("预算已用不符: %d err=%v", spent, err)
	}
	food := CategoryFood
	spent, err = repo.SumExpenseInRange(ctx, user, from, to, &food)
	if err != nil || spent != 0 {
		t.Fatalf("分类过滤的已用不符: %d err=%v", spent, err)
	}
}

// TestIntStatsDayBucketMonthEndFraction 按天分桶在秒的小数部分不串日
// （修复回归）：epoch 此前直接 ::bigint 是四舍五入，23:59:59.5 之后的流水
// 被归到次日——月末那天就从相邻两个月的统计里同时消失（行在 11 月的查询
// 范围内却分桶到 12-01，补零输出按日期键认领不到）。修复前本用例会失败。
func TestIntStatsDayBucketMonthEndFraction(t *testing.T) {
	db := setupInt(t)
	repo := NewRepo(db)
	ctx := context.Background()
	user := idgen.NewID()
	// 北京时间 2026-11-30 23:59:59.9：必须归 11-30 当日
	at := time.Date(2026, 11, 30, 23, 59, 59, 900000000, tzCN)
	e := &Expense{
		ID: idgen.NewID(), UserID: user, AmountMinor: 777, Currency: CurrencyCNY,
		Direction: DirectionExpense, Category: CategoryFood, OccurredAt: at.UTC(), Source: SourceManual,
	}
	if err := repo.InsertExpense(ctx, e); err != nil {
		t.Fatalf("造数失败: %v", err)
	}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, tzCN)
	to := time.Date(2026, 12, 1, 0, 0, 0, 0, tzCN)
	dayRows, err := repo.StatsByDay(ctx, user, from, to)
	if err != nil {
		t.Fatalf("按天统计失败: %v", err)
	}
	if len(dayRows) != 1 || dayRows[0].TotalMinor != 777 ||
		dayNumToDate(dayRows[0].DayNum) != "2026-11-30" {
		t.Fatalf("月末 23:59:59.9 应归当日: %+v", dayRows)
	}
	days := fillDays("2026-11", dayRows)
	if days[29].Date != "2026-11-30" || days[29].ExpenseMinor != 777 {
		t.Fatalf("补零输出应认领到这条流水: %+v", days[29])
	}
	// 次月的统计范围查不到它
	decRows, err := repo.StatsByDay(ctx, user, to, time.Date(2027, 1, 1, 0, 0, 0, 0, tzCN))
	if err != nil {
		t.Fatalf("12 月按天统计失败: %v", err)
	}
	if len(decRows) != 0 {
		t.Fatalf("该流水不应出现在 12 月: %+v", decRows)
	}
}

// TestIntBudgetCheckIdempotent 告警全链路（真实存储 + 假通知器）：
// 首轮发送并落档位，重复运行不重发，新周期重新计算。
func TestIntBudgetCheckIdempotent(t *testing.T) {
	db := setupInt(t)
	repo := NewRepo(db)
	ctx := context.Background()
	user := idgen.NewID()
	notifier := &fakeNotifier{}

	// 固定时钟在 2026-11；服务指向真实 Repo
	now := testClock(t, 2026, time.November, 20, 10, 0)
	svc := newTestService(repo, nil, notifier, now)
	b := Budget{
		ID: idgen.NewID(), UserID: user, Period: PeriodMonth, Category: nil,
		LimitMinor: 10000, AlertThresholds: ThresholdList{0.5, 1},
		Enabled: true, Alerted: AlertedEntries{},
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := repo.InsertBudget(ctx, &b); err != nil {
		t.Fatalf("写入预算失败: %v", err)
	}
	// 支出 6000 → usage 0.6，达到 0.5 档
	e := &Expense{
		ID: idgen.NewID(), UserID: user, AmountMinor: 6000, Currency: CurrencyCNY,
		Direction: DirectionExpense, Category: CategoryFood, Source: SourceManual,
		OccurredAt: time.Date(2026, 11, 5, 12, 0, 0, 0, tzCN).UTC(),
	}
	if err := repo.InsertExpense(ctx, e); err != nil {
		t.Fatalf("写入支出失败: %v", err)
	}

	if err := svc.RunBudgetCheck(ctx); err != nil {
		t.Fatalf("首轮预算检查失败: %v", err)
	}
	if len(notifier.got) != 1 || notifier.got[0].Title != "本月总预算已用 60%" {
		t.Fatalf("首轮应发一条 60%% 通知: %+v", notifier.got)
	}
	// 档位已落库（当前周期）
	stored, err := repo.GetBudget(ctx, user, b.ID)
	if err != nil || stored == nil || len(stored.Alerted) != 1 || stored.Alerted[0].Threshold != 0.5 {
		t.Fatalf("档位应落库: %+v %v", stored, err)
	}
	// 重复运行不重发
	if err := svc.RunBudgetCheck(ctx); err != nil {
		t.Fatalf("第二轮预算检查失败: %v", err)
	}
	if len(notifier.got) != 1 {
		t.Fatalf("重复运行不应重发: %d 条", len(notifier.got))
	}
	// 用量涨到超支：发 1.0 档（0.5 已记录）
	e2 := &Expense{
		ID: idgen.NewID(), UserID: user, AmountMinor: 6000, Currency: CurrencyCNY,
		Direction: DirectionExpense, Category: CategoryFood, Source: SourceManual,
		OccurredAt: time.Date(2026, 11, 8, 12, 0, 0, 0, tzCN).UTC(),
	}
	if err := repo.InsertExpense(ctx, e2); err != nil {
		t.Fatalf("写入支出失败: %v", err)
	}
	if err := svc.RunBudgetCheck(ctx); err != nil {
		t.Fatalf("第三轮预算检查失败: %v", err)
	}
	if len(notifier.got) != 2 || notifier.got[1].Title != "本月总预算已超支 20%" {
		t.Fatalf("超支档位应告警: %+v", notifier.got)
	}
	// 新周期：时钟拨到 12 月，已用 0 → 无告警
	decSvc := newTestService(repo, nil, notifier, testClock(t, 2026, time.December, 2, 10, 0))
	if err := decSvc.RunBudgetCheck(ctx); err != nil {
		t.Fatalf("新周期预算检查失败: %v", err)
	}
	if len(notifier.got) != 2 {
		t.Fatalf("新周期无新用量不应告警: %d 条", len(notifier.got))
	}
	// DTO 的实时字段（GET /budgets 同口径）
	dtos, err := newTestService(repo, nil, notifier, now).ListBudgets(ctx, user)
	if err != nil || len(dtos) != 1 {
		t.Fatalf("预算列表失败: %v", err)
	}
	dto := dtos[0]
	if dto.SpentMinor != 12000 || dto.Usage != 1.2 || len(dto.AlertedThresholds) != 2 {
		t.Fatalf("实时字段不符: spent=%d usage=%v alerted=%v", dto.SpentMinor, dto.Usage, dto.AlertedThresholds)
	}
}
