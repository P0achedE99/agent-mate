package automation

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// integration_test.go：需要真实 PostgreSQL（表见迁移 000035）。设置环境
// 变量 AGENTMATE_TEST_PG_DSN 才会执行，指向专用测试库，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:unit-test-secret@127.0.0.1:55432/agentmate_t6_automation?sslmode=disable' \
//	  go test ./internal/module/automation -run Real
//
// 内存假仓储测不到 jsonb 的 Value/Scan、唯一索引的 23505、列级更新与
// 事务级联删除的 SQL 语义；这里补齐。不连任何外部服务，webhook 动作
// 只存不发。

// setupIntDB 打开测试库连接并把迁移跑到最新。
func setupIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过自动化集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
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
	return db
}

// intAutomation 建一条入库用的自动化（schedule + webhook 动作带密文）。
func intAutomation(userID, name string) *Automation {
	desc := "集成测试自动化"
	tmpl := "简报：{{output}}"
	enc := "unit-test-ciphertext"
	masked := "un****it"
	next := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return &Automation{
		ID:          idgen.NewID(),
		UserID:      userID,
		Name:        name,
		Description: desc,
		Enabled:     true,
		AgentID:     idgen.NewID(),
		Prompt:      "写一份简报",
		Trigger:     TriggerColumn{Type: TriggerSchedule, Cron: "0 9 * * 1-5"},
		Actions: ActionList{
			{Type: ActionNotify},
			{Type: ActionCreateTodo, TitleTemplate: &tmpl},
			{Type: ActionWebhook, URL: strPtr("https://hooks.example.com/x"), SecretEncrypted: &enc, SecretMasked: &masked},
		},
		NextRunAt: &next,
	}
}

// TestRealAutomationRepo 真库上的仓储语义：jsonb 往返、唯一索引归一
// 13801、列级更新不回滚其他列、运行记录列表倒序、级联删除。
func TestRealAutomationRepo(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM automation_runs WHERE user_id = ?`, userID).Error
		_ = db.Exec(`DELETE FROM automations WHERE user_id = ?`, userID).Error
	})

	// ---- 创建 + jsonb 往返 ----
	a := intAutomation(userID, "int-schedule")
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	got, err := repo.GetByID(ctx, userID, a.ID)
	if err != nil || got == nil {
		t.Fatalf("读回失败: %v %v", got, err)
	}
	if got.Trigger.Type != TriggerSchedule || got.Trigger.Cron != "0 9 * * 1-5" {
		t.Fatalf("trigger jsonb 应原样读回: %+v", got.Trigger)
	}
	if len(got.Actions) != 3 || got.Actions[1].TitleTemplate == nil || *got.Actions[1].TitleTemplate != "简报：{{output}}" {
		t.Fatalf("actions jsonb 应原样读回: %+v", got.Actions)
	}
	if got.Actions[2].SecretEncrypted == nil || *got.Actions[2].SecretEncrypted != "unit-test-ciphertext" {
		t.Fatalf("webhook 密钥密文应读回: %+v", got.Actions[2])
	}
	if got.NextRunAt == nil || !got.NextRunAt.Equal(a.NextRunAt.UTC()) {
		t.Fatalf("next_run_at 应读回: %v != %v", got.NextRunAt, a.NextRunAt)
	}

	// ---- 同用户重名：唯一索引 23505 归一成 13801，不是 500 ----
	dup := intAutomation(userID, "int-schedule")
	dup.Trigger = TriggerColumn{Type: TriggerWebhook}
	if err := repo.Create(ctx, dup); err != errNameConflict {
		t.Fatalf("重名应归一成 errNameConflict(13801): %v", err)
	}

	// ---- 不同用户同名：允许 ----
	other := intAutomation(idgen.NewID(), "int-schedule")
	if err := repo.Create(ctx, other); err != nil {
		t.Fatalf("跨用户同名应允许: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM automations WHERE id = ?`, other.ID).Error
	})

	// ---- 令牌哈希：跨用户唯一索引查询；多条 NULL（schedule）不冲突 ----
	tok := "unit-test-token"
	hash := HashWebhookToken(tok)
	wh := intAutomation(userID, "int-webhook")
	wh.Trigger = TriggerColumn{Type: TriggerWebhook}
	wh.NextRunAt = nil
	wh.WebhookTokenHash = &hash
	if err := repo.Create(ctx, wh); err != nil {
		t.Fatalf("webhook 自动化创建失败: %v", err)
	}
	byToken, err := repo.GetByTokenHash(ctx, hash)
	if err != nil || byToken == nil || byToken.ID != wh.ID {
		t.Fatalf("按令牌哈希应查到: %v %v", byToken, err)
	}
	if _, err := repo.GetByTokenHash(ctx, HashWebhookToken("wrong")); err != nil {
		t.Fatalf("错误令牌哈希查询不应报错: %v", err)
	}

	// ---- 列级更新：Save 只写用户可改列（调度列与令牌哈希不被旧值覆盖）----
	// 模拟调度器刚推进 next_run_at：Save（带的是读到的旧 next_run_at）
	// 之后它必须保持推进值——旧值写回会让同一时刻重复触发
	schedulerNext := time.Now().UTC().Add(time.Hour)
	if err := repo.UpdateNextRunAt(ctx, a.ID, &schedulerNext); err != nil {
		t.Fatalf("UpdateNextRunAt 失败: %v", err)
	}
	newName := "int-schedule-renamed"
	got.Name = newName
	if err := repo.Save(ctx, got); err != nil {
		t.Fatalf("Save 失败: %v", err)
	}
	newHash := HashWebhookToken("rotated-token")
	if err := repo.UpdateTokenHash(ctx, userID, wh.ID, &newHash); err != nil {
		t.Fatalf("UpdateTokenHash 失败: %v", err)
	}
	reloaded, _ := repo.GetByID(ctx, userID, a.ID)
	if reloaded.Name != newName || reloaded.NextRunAt == nil ||
		reloaded.NextRunAt.Sub(schedulerNext).Abs() > time.Second {
		// timestamptz 只有微秒精度，与 time.Now() 的纳秒差一截，按秒级容差比
		t.Fatalf("Save 应写用户列且不得覆盖调度列: name=%s next=%v want≈%v", reloaded.Name, reloaded.NextRunAt, schedulerNext)
	}
	wreloaded, _ := repo.GetByID(ctx, userID, wh.ID)
	if wreloaded.WebhookTokenHash == nil || *wreloaded.WebhookTokenHash != newHash {
		t.Fatalf("令牌哈希应更新: %v", wreloaded.WebhookTokenHash)
	}

	// ---- 运行记录：写入与倒序列表 ----
	for i := 0; i < 3; i++ {
		run := &AutomationRun{
			ID:           idgen.NewID(),
			AutomationID: a.ID,
			UserID:       userID,
			Status:       RunStatusQueued,
			TriggerType:  RunTriggerManual,
			CreatedAt:    time.Now().UTC().Add(time.Duration(2-i) * time.Minute), // i=0 最晚
		}
		if err := repo.CreateRun(ctx, run); err != nil {
			t.Fatalf("写入运行记录失败: %v", err)
		}
	}
	runs, total, err := repo.ListRuns(ctx, userID, a.ID, 0, 10)
	if err != nil || total != 3 {
		t.Fatalf("运行记录列表失败: %v %d", err, total)
	}
	if runs[0].CreatedAt.Before(runs[2].CreatedAt) {
		t.Fatalf("应按 created_at 倒序: %v", runs)
	}

	// ---- 限流统计：只数窗口内、只数 webhook ----
	n, err := repo.CountWebhookRuns(ctx, a.ID, time.Now().UTC().Add(-time.Hour))
	if err != nil || n != 0 {
		t.Fatalf("manual 触发不应计入 webhook 限流: %d %v", n, err)
	}
	whRun := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID, Status: RunStatusQueued, TriggerType: RunTriggerWebhook, CreatedAt: time.Now().UTC().Add(-2 * time.Hour)}
	_ = repo.CreateRun(ctx, whRun)
	n, _ = repo.CountWebhookRuns(ctx, a.ID, time.Now().UTC().Add(-time.Hour))
	if n != 0 {
		t.Fatalf("窗口外的 webhook 触发不应计入: %d", n)
	}
	recent := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID, Status: RunStatusQueued, TriggerType: RunTriggerWebhook, CreatedAt: time.Now().UTC()}
	_ = repo.CreateRun(ctx, recent)
	n, _ = repo.CountWebhookRuns(ctx, a.ID, time.Now().UTC().Add(-time.Hour))
	if n != 1 {
		t.Fatalf("窗口内的 webhook 触发应计入: %d", n)
	}

	// ---- 在途互斥：原子插入只在没有 queued/running 时生效 ----
	idleRun := &AutomationRun{ID: idgen.NewID(), AutomationID: wh.ID, UserID: userID,
		Status: RunStatusQueued, TriggerType: RunTriggerManual, CreatedAt: time.Now().UTC()}
	inserted, err := repo.CreateRunIfIdle(ctx, idleRun)
	if err != nil || !inserted {
		t.Fatalf("无在途运行时原子插入应成功: %v %v", inserted, err)
	}
	dupRun := &AutomationRun{ID: idgen.NewID(), AutomationID: wh.ID, UserID: userID,
		Status: RunStatusQueued, TriggerType: RunTriggerManual, CreatedAt: time.Now().UTC()}
	inserted, err = repo.CreateRunIfIdle(ctx, dupRun)
	if err != nil || inserted {
		t.Fatalf("已有在途运行时原子插入应 0 行: %v %v", inserted, err)
	}
	_, _ = repo.DeleteRun(ctx, idleRun.ID) // 清掉第一条后互斥解除
	inserted, err = repo.CreateRunIfIdle(ctx, dupRun)
	if err != nil || !inserted {
		t.Fatalf("在途运行删除后原子插入应成功: %v %v", inserted, err)
	}

	// ---- 级联删除：自动化 + 运行记录一起没 ----
	deleted, err := repo.DeleteCascade(ctx, userID, a.ID)
	if err != nil || !deleted {
		t.Fatalf("级联删除失败: %v %v", deleted, err)
	}
	var autoCount, runCount int64
	_ = db.Model(&Automation{}).Where("id = ?", a.ID).Count(&autoCount).Error
	_ = db.Model(&AutomationRun{}).Where("automation_id = ?", a.ID).Count(&runCount).Error
	if autoCount != 0 || runCount != 0 {
		t.Fatalf("级联删除应清掉运行记录: autos=%d runs=%d", autoCount, runCount)
	}
}

// TestRealAutomationConstraint 真库上的 CHECK 约束：非法触发器类型与
// 非法运行状态会被数据库拒绝（应用层校验失守时的最后防线）。
func TestRealAutomationConstraint(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM automations WHERE user_id = ?`, userID).Error
	})

	bad := intAutomation(userID, "int-bad-trigger")
	bad.Trigger = TriggerColumn{Type: "event"}
	if err := repo.Create(ctx, bad); err == nil {
		t.Fatal("非法触发器类型应被 CHECK 拒绝")
	} else if strings.Contains(err.Error(), "13801") {
		t.Fatalf("不应误报重名: %v", err)
	}

	badState := intAutomation(userID, "int-bad-run")
	badState.Trigger = TriggerColumn{Type: TriggerWebhook}
	if err := repo.Create(ctx, badState); err != nil {
		t.Fatalf("前置创建失败: %v", err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, userID, badState.ID) })
	badRun := &AutomationRun{ID: idgen.NewID(), AutomationID: badState.ID, UserID: userID, Status: "unknown", TriggerType: RunTriggerManual, CreatedAt: time.Now().UTC()}
	if err := repo.CreateRun(ctx, badRun); err == nil {
		t.Fatal("非法运行状态应被 CHECK 拒绝")
	}
}
