package registry

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 对话侧待办与记账网关的集成用例（F7 / P5 验收里的跨用户隔离）：适配器接
// 真实服务与真实 PostgreSQL，证明「另一个用户的 task_id 完成失败、列表里
// 看不到别人的数据」。设置 AGENTMATE_TEST_PG_DSN 才执行（一次性容器，
// 不要占用开发库的 5433）；不连任何模型与外部服务。
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55432/agentmate_t4_chat?sslmode=disable' \
//	  go test ./internal/module/registry -run TestIntChatGateway
func chatGatewayIntContainer(t *testing.T) *app.Container {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过对话网关集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return &app.Container{Logger: zerolog.Nop(), DB: db, Cfg: &config.Config{}}
}

// TestIntChatGatewayTodoIsolation 待办网关：创建/完成/列表都按 userID 隔离，
// 另一个用户完成他人的任务返回 404（与非存在同口径，不泄露存在性）；
// 「提醒三态」「没有提醒不能带重复规则」等语义沿用待办模块的现有校验。
func TestIntChatGatewayTodoIsolation(t *testing.T) {
	gw := &todoChatGateway{c: chatGatewayIntContainer(t)}
	ctx := context.Background()
	userA, userB := idgen.NewID(), idgen.NewID()
	due := time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60))

	// 甲创建带截止时间的待办：提醒缺席 → 服务默认在截止时间提醒
	created, err := gw.Create(ctx, userA, chat.TodoCreateInput{Title: "甲的任务", DueAt: &due})
	if err != nil {
		t.Fatal(err)
	}
	if created.Status != "pending" || created.RemindAt == nil || !created.RemindAt.Equal(due) {
		t.Fatalf("创建结果不对: %+v", created)
	}
	if created.RepeatRule != nil {
		t.Fatalf("未带重复规则时不应出现: %+v", created.RepeatRule)
	}

	// 没有提醒时间却带重复规则：沿用待办模块的校验（对话侧不复刻规则）
	_, err = gw.Create(ctx, userA, chat.TodoCreateInput{
		Title:      "不该创建成功",
		RepeatRule: &chat.TodoRepeatRule{Freq: "daily"},
	})
	if err == nil || !strings.Contains(err.Error(), "重复规则") {
		t.Fatalf("无提醒的重复规则应被待办模块拒绝: %v", err)
	}

	// 列表隔离：乙看不到甲的待办
	listB, totalB, err := gw.List(ctx, userB, "pending", 20)
	if err != nil {
		t.Fatal(err)
	}
	if totalB != 0 || len(listB) != 0 {
		t.Fatalf("乙不应看到甲的待办: total=%d list=%+v", totalB, listB)
	}
	listA, totalA, err := gw.List(ctx, userA, "pending", 20)
	if err != nil {
		t.Fatal(err)
	}
	if totalA != 1 || len(listA) != 1 || listA[0].ID != created.ID {
		t.Fatalf("甲应看到自己的待办: total=%d list=%+v", totalA, listA)
	}

	// 乙完成甲的任务：404（与非存在同口径）
	if _, err := gw.Complete(ctx, userB, created.ID); err == nil ||
		errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("乙完成甲的任务应 404: %v", err)
	}
	// 甲自己完成：成功且幂等
	done, err := gw.Complete(ctx, userA, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != "done" || done.CompletedAt == nil {
		t.Fatalf("完成结果不对: %+v", done)
	}
	if _, err := gw.Complete(ctx, userA, created.ID); err != nil {
		t.Fatalf("重复完成应幂等: %v", err)
	}
}

// TestIntChatGatewayFinanceIsolation 记账网关：记账/流水/统计都按 userID
// 隔离；分类中文名由适配器取自记账模块；金额整数分落库。
func TestIntChatGatewayFinanceIsolation(t *testing.T) {
	gw := &financeChatGateway{c: chatGatewayIntContainer(t)}
	ctx := context.Background()
	userA, userB := idgen.NewID(), idgen.NewID()

	expense, err := gw.Add(ctx, userA, chat.FinanceAddInput{AmountMinor: 3550, Category: "food", Note: "午饭"})
	if err != nil {
		t.Fatal(err)
	}
	if expense.AmountMinor != 3550 || expense.Direction != "expense" || expense.CategoryLabel != "餐饮" {
		t.Fatalf("记账结果不对: %+v", expense)
	}
	if _, err := gw.Add(ctx, userA, chat.FinanceAddInput{AmountMinor: 1000000, Direction: "income", Category: "salary"}); err != nil {
		t.Fatal(err)
	}

	// 乙的流水与统计都是空的：看不到甲的任何一笔
	pageB, err := gw.List(ctx, userB, chat.FinanceListFilter{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if pageB.Total != 0 || len(pageB.List) != 0 || pageB.SumExpenseMinor != 0 {
		t.Fatalf("乙不应看到甲的流水: %+v", pageB)
	}
	statsB, err := gw.Stats(ctx, userB, "")
	if err != nil {
		t.Fatal(err)
	}
	if statsB.ExpenseTotalMinor != 0 || statsB.IncomeTotalMinor != 0 {
		t.Fatalf("乙的统计应为空: %+v", statsB)
	}

	// 甲的流水与统计完整可见；分类过滤走记账模块的现有筛选
	pageA, err := gw.List(ctx, userA, chat.FinanceListFilter{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if pageA.Total != 2 || pageA.SumExpenseMinor != 3550 || pageA.SumIncomeMinor != 1000000 {
		t.Fatalf("甲的流水不对: %+v", pageA)
	}
	statsA, err := gw.Stats(ctx, userA, "")
	if err != nil {
		t.Fatal(err)
	}
	if statsA.ExpenseTotalMinor != 3550 || statsA.IncomeTotalMinor != 1000000 {
		t.Fatalf("甲的统计不对: %+v", statsA)
	}
	foodOnly, err := gw.List(ctx, userA, chat.FinanceListFilter{Category: "food", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if foodOnly.Total != 1 || len(foodOnly.List) != 1 || foodOnly.List[0].ID != expense.ID {
		t.Fatalf("分类过滤不对: %+v", foodOnly)
	}
}

// TestIntChatGatewayFinanceMonthBoundary 月末边界（修复回归）：列表过滤的
// 上界此前原样透传「下月 1 日 0 点」而 repo 是闭区间，月末 23:59:59.999999
// 与次月 1 日 00:00:00 的流水在相邻两个月的列表里都出现、合计与统计错位。
// 修后工具侧上界收在「下月 1 日减 1 微秒」，两条流水各归各月，列表合计与
// 统计一致。修复前本用例会失败（11 月列表 Total=2）。
func TestIntChatGatewayFinanceMonthBoundary(t *testing.T) {
	gw := &financeChatGateway{c: chatGatewayIntContainer(t)}
	ctx := context.Background()
	user := idgen.NewID()
	tz := time.FixedZone("UTC+8", 8*60*60)
	// 月末最后一微秒与次月零点各记一笔
	novEnd := time.Date(2026, 11, 30, 23, 59, 59, 999999, tz)
	decStart := time.Date(2026, 12, 1, 0, 0, 0, 0, tz)
	for i, at := range []time.Time{novEnd, decStart} {
		if _, err := gw.Add(ctx, user, chat.FinanceAddInput{
			AmountMinor: int64(100 + i), Direction: "expense", OccurredAt: &at,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 11 月：只含月末那条，合计与统计一致
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, tz)
	to := time.Date(2026, 12, 1, 0, 0, 0, 0, tz).Add(-time.Microsecond)
	page, err := gw.List(ctx, user, chat.FinanceListFilter{From: &from, To: &to, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.SumExpenseMinor != 100 {
		t.Fatalf("月末流水应只归 11 月: total=%d sum=%d", page.Total, page.SumExpenseMinor)
	}
	stats, err := gw.Stats(ctx, user, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if stats.ExpenseTotalMinor != page.SumExpenseMinor {
		t.Fatalf("11 月列表合计应与统计一致: list=%d stats=%d", page.SumExpenseMinor, stats.ExpenseTotalMinor)
	}

	// 12 月：只含次月零点那条，合计与统计一致
	from12 := decStart
	to12 := time.Date(2027, 1, 1, 0, 0, 0, 0, tz).Add(-time.Microsecond)
	page12, err := gw.List(ctx, user, chat.FinanceListFilter{From: &from12, To: &to12, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if page12.Total != 1 || page12.SumExpenseMinor != 101 {
		t.Fatalf("次月零点的流水应只归 12 月: total=%d sum=%d", page12.Total, page12.SumExpenseMinor)
	}
	stats12, err := gw.Stats(ctx, user, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if stats12.ExpenseTotalMinor != page12.SumExpenseMinor {
		t.Fatalf("12 月列表合计应与统计一致: list=%d stats=%d", page12.SumExpenseMinor, stats12.ExpenseTotalMinor)
	}
}
