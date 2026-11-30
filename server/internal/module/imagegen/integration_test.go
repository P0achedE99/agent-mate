package imagegen

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（验证手写 SQL 的领取互斥与条件更新语义，
// FOR UPDATE SKIP LOCKED 在假实现上无从覆盖）。设置以下环境变量后才会执行：
//
//	AGENTMATE_IMAGEGEN_TEST_PG_DSN='postgres://agentmate:agentmate_dev@127.0.0.1:5433/agentmate_test_imagegen?sslmode=disable'
//	go test ./internal/module/imagegen -run Integration
//
// 数据库用专用的 agentmate_test_imagegen（与开发库隔离），不连开发库，
// 也不要自行设置环境变量去连开发库（18090 上可能有正在运行的服务）。
const envIntPGDSN = "AGENTMATE_IMAGEGEN_TEST_PG_DSN"

// intUserIDs 是两个固定测试用户（与业务数据无交集的保留段 UUID）。
var (
	intUserA = "01960000-0000-7000-8000-000000000301"
	intUserB = "01960000-0000-7000-8000-000000000302"
)

// setupIntegration 连测试库并跑迁移，返回 GORM 句柄。
func setupIntegration(t *testing.T) (*gorm.DB, *Repo) {
	t.Helper()
	dsn := os.Getenv(envIntPGDSN)
	if dsn == "" {
		t.Skipf("未设置 %s，跳过生图模块集成测试", envIntPGDSN)
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	assertImageJobsColumns(t, db, "conversation_id", "message_id", "provider_id")
	t.Cleanup(func() { sqlDB.Close() })
	// 测试数据自清理：本模块的表只有集成测试在专用库上写
	t.Cleanup(func() {
		db.Exec(`DELETE FROM image_jobs WHERE user_id IN (?, ?)`, intUserA, intUserB)
	})
	return db, NewRepo(db)
}

// TestIntegrationImageJobsMigration 建表与回滚：Up 后表存在、约束生效；
// 执行 000024 的 down 脚本后表消失，再 Up 恢复（up/down 成对）。
func TestIntegrationImageJobsMigration(t *testing.T) {
	db, _ := setupIntegration(t)
	ctx := context.Background()

	var n int64
	if err := db.WithContext(ctx).Raw(
		`SELECT count(*) FROM information_schema.tables WHERE table_name = 'image_jobs'`).
		Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("迁移后 image_jobs 表应存在（count=%d, err=%v）", n, err)
	}

	// CHECK 约束生效：非法状态拒绝
	if err := db.Exec(
		`INSERT INTO image_jobs (id, user_id, status, prompt, model, size, quality, background, created_at, updated_at)
		 VALUES (?, ?, 'bogus', 'p', 'm', 'auto', 'auto', 'auto', now(), now())`, testID(1), intUserA).
		Error; err == nil {
		t.Fatal("非法状态应被 CHECK 约束拒绝")
	}

	// 回滚与恢复放在一个事务里做完再 Rollback：验证的是 down / up 脚本的真实内容
	//（从仓库文件原样读取；包目录 internal/module/imagegen 到 server/migrations 要往上
	// 三级）。事务回滚后库结构回到迁移后的最新状态，不需要再手工重放「之后给
	// image_jobs 加过列的每一个迁移」——原先维护过这样一张重放清单，新迁移
	//（000062 给 image_jobs 加了 agent_id）加入后清单漏项，同库的后续用例因缺列
	// 全部失败。用例中途 Fatally 时连接随 Cleanup 关闭，事务同样不会提交。
	tx := db.Begin()
	defer tx.Rollback()
	downSQL, err := os.ReadFile("../../../migrations/000024_image_jobs.down.sql")
	if err != nil {
		t.Fatalf("读取 down 脚本失败: %v", err)
	}
	if err := tx.Exec(string(downSQL)).Error; err != nil {
		t.Fatalf("down 脚本执行失败: %v", err)
	}
	if err := tx.WithContext(ctx).Raw(
		`SELECT count(*) FROM information_schema.tables WHERE table_name = 'image_jobs'`).
		Scan(&n).Error; err != nil || n != 0 {
		t.Fatalf("回滚后 image_jobs 表应消失（count=%d, err=%v）", n, err)
	}
	// 恢复：用仓库的 up 脚本原样重建（up/down 成对）
	upSQL, err := os.ReadFile("../../../migrations/000024_image_jobs.up.sql")
	if err != nil {
		t.Fatalf("读取 up 脚本失败: %v", err)
	}
	execSQLScript(t, tx, string(upSQL))
	if err := tx.WithContext(ctx).Raw(
		`SELECT count(*) FROM information_schema.tables WHERE table_name = 'image_jobs'`).
		Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("重新执行 up 脚本后 image_jobs 表应恢复（count=%d, err=%v）", n, err)
	}
}

// assertImageJobsColumns 断言 image_jobs 表上指定的列都存在；缺列时直接
// 报出缺了哪些，而不是让后续用例撞上难懂的「column does not exist」。
func assertImageJobsColumns(t *testing.T, db *gorm.DB, cols ...string) {
	t.Helper()
	var missing []string
	for _, col := range cols {
		var n int64
		if err := db.Raw(`SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'image_jobs' AND column_name = ?`, col).Scan(&n).Error; err != nil {
			t.Fatalf("查询 image_jobs 的列 %s 失败: %v", col, err)
		}
		if n != 1 {
			missing = append(missing, col)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("image_jobs 表缺少列 %v：库结构不完整（迁移恢复逻辑可能只回放了 000024），请重建测试库后重跑", missing)
	}
}

// execSQLScript 逐条执行迁移脚本（按分号切分语句、跳过注释行）。000024 的
// 脚本不含需要事务包裹的内容，逐条执行即可。
func execSQLScript(t *testing.T, db *gorm.DB, script string) {
	t.Helper()
	for _, stmt := range splitSQLStatements(script) {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("执行迁移脚本语句 %q 失败: %v", stmt, err)
		}
	}
}

// splitSQLStatements 把迁移脚本切成可执行语句：按分号切分，去掉空行与注释行。
func splitSQLStatements(text string) []string {
	var out []string
	var cur []rune
	inDollar := false
	for _, r := range text {
		cur = append(cur, r)
		if r == '$' {
			inDollar = !inDollar
		}
		if r == ';' && !inDollar {
			out = append(out, trimSQLStmt(cur))
			cur = nil
		}
	}
	if s := trimSQLStmt(cur); s != "" {
		out = append(out, s)
	}
	return out
}

// trimSQLStmt 去掉语句里的空行与注释行。
func trimSQLStmt(rs []rune) string {
	var lines []string
	for _, line := range strings.Split(string(rs), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		lines = append(lines, trimmed)
	}
	return strings.Join(lines, "\n")
}

// TestIntegrationClaimBatchMutex 领取互斥：SKIP LOCKED 条件更新把 pending
// 置为 running，同一批任务不会被重复领取；多批次恰好各领各的。
func TestIntegrationClaimBatchMutex(t *testing.T) {
	_, repo := setupIntegration(t)
	ctx := context.Background()

	const total = 5
	for i := 0; i < total; i++ {
		j := ImageJob{UserID: intUserA, Status: StatusPending, Prompt: "画", Model: "m",
			Size: "auto", Quality: "auto", Background: "auto",
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		if err := repo.Create(ctx, &j); err != nil {
			t.Fatalf("创建任务失败: %v", err)
		}
	}

	// 第一批领 2 个
	now := time.Now().UTC()
	first, err := repo.ClaimBatch(ctx, now, 2)
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	if len(first) != 2 {
		t.Fatalf("第一批应领到 2 个，得到 %d", len(first))
	}
	for _, j := range first {
		if j.Status != StatusRunning || j.ClaimedAt == nil || j.Attempts != 1 {
			t.Fatalf("领取应置 running/写 claimed_at/attempts=1，得到 %+v", j)
		}
	}

	// 第二批领剩下的 3 个：与前一批不重叠（互斥的核心断言）
	second, err := repo.ClaimBatch(ctx, time.Now().UTC(), 10)
	if err != nil {
		t.Fatalf("二次领取失败: %v", err)
	}
	if len(second) != 3 {
		t.Fatalf("第二批应领到 3 个，得到 %d", len(second))
	}
	seen := map[string]bool{}
	for _, j := range first {
		seen[j.ID] = true
	}
	for _, j := range second {
		if seen[j.ID] {
			t.Fatalf("任务 %s 被重复领取", j.ID)
		}
	}

	// 再次领取：没有 pending 了，返回空
	third, err := repo.ClaimBatch(ctx, time.Now().UTC(), 10)
	if err != nil {
		t.Fatalf("三次领取失败: %v", err)
	}
	if len(third) != 0 {
		t.Fatalf("不应再有可领任务，得到 %d", len(third))
	}
}

// TestIntegrationMarkTimeout 超时判定：领取超时的 running 置失败；
// pending 不受影响；MarkSucceeded 对已取消的任务返回 errRowGone。
func TestIntegrationMarkTimeout(t *testing.T) {
	db, repo := setupIntegration(t)
	ctx := context.Background()

	// 用户 A：先建 stale 并限领 1 个（ClaimBatch 按 created_at 先进先出，
	// 领到的必是先建的它），fresh 在领取之后才建、保持 pending
	stale := ImageJob{UserID: intUserA, Status: StatusPending, Prompt: "超时的", Model: "m",
		Size: "auto", Quality: "auto", Background: "auto",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := repo.Create(ctx, &stale); err != nil {
		t.Fatal(err)
	}
	first, err := repo.ClaimBatch(ctx, time.Now().UTC(), 1)
	if err != nil || len(first) != 1 || first[0].ID != stale.ID {
		t.Fatalf("应恰好领到先建的 stale: n=%d err=%v", len(first), err)
	}
	fresh := ImageJob{UserID: intUserA, Status: StatusPending, Prompt: "还在排队的", Model: "m",
		Size: "auto", Quality: "auto", Background: "auto",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := repo.Create(ctx, &fresh); err != nil {
		t.Fatal(err)
	}
	// 把 stale 的领取时间回拨到 6 分钟前
	if err := db.Exec(`UPDATE image_jobs SET claimed_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-6*time.Minute), stale.ID).Error; err != nil {
		t.Fatal(err)
	}

	n, err := repo.MarkTimeout(ctx, time.Now().UTC().Add(-claimTimeout), timeoutMessage, time.Now().UTC())
	if err != nil {
		t.Fatalf("超时清理失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("应恰好清理 1 个超时任务，得到 %d", n)
	}
	got, err := repo.GetByID(ctx, intUserA, stale.ID)
	if err != nil || got == nil {
		t.Fatalf("查询超时任务失败: %v", err)
	}
	if got.Status != StatusFailed || got.ErrorMessage == nil || *got.ErrorMessage != "处理超时" || got.CompletedAt == nil {
		t.Fatalf("超时任务应为 failed/处理超时/带完成时间，得到 %+v", got)
	}
	// pending 的任务不受影响
	gotFresh, _ := repo.GetByID(ctx, intUserA, fresh.ID)
	if gotFresh.Status != StatusPending {
		t.Fatalf("pending 任务不应被超时清理，得到 %s", gotFresh.Status)
	}

	// 把 fresh 领走（此时唯一的 pending），取消后再写结果：条件更新不命中，
	// 返回 errRowGone
	second, err := repo.ClaimBatch(ctx, time.Now().UTC(), 1)
	if err != nil || len(second) != 1 || second[0].ID != fresh.ID {
		t.Fatalf("应恰好领到 fresh: n=%d err=%v", len(second), err)
	}
	now := time.Now().UTC()
	if ok, err := repo.CancelRunning(ctx, intUserA, fresh.ID, now); err != nil || !ok {
		t.Fatalf("取消失败: ok=%v err=%v", ok, err)
	}
	if err := repo.MarkSucceeded(ctx, fresh.ID, SuccessUpdate{
		ImageFileID: testFileID, DurationMS: 5, CompletedAt: now}); err != errRowGone {
		t.Fatalf("已取消任务的 MarkSucceeded 应返回 errRowGone，得到 %v", err)
	}
	if err := repo.MarkFailed(ctx, fresh.ID, "x", now); err != errRowGone {
		t.Fatalf("已取消任务的 MarkFailed 应返回 errRowGone，得到 %v", err)
	}
}

// TestIntegrationRepoCRUD 常规条件更新：归属过滤、状态过滤列表、
// pending/终态删除分流、在途计数。
func TestIntegrationRepoCRUD(t *testing.T) {
	db, repo := setupIntegration(t)
	ctx := context.Background()
	now := time.Now().UTC()

	mk := func(userID, status string) ImageJob {
		j := ImageJob{UserID: userID, Status: status, Prompt: "画", Model: "m",
			Size: "auto", Quality: "auto", Background: "auto", CreatedAt: now, UpdatedAt: now}
		if err := repo.Create(ctx, &j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	pendingA := mk(intUserA, StatusPending)
	doneA := mk(intUserA, StatusSucceeded)
	doneA2 := mk(intUserA, StatusFailed)
	mk(intUserB, StatusPending) // 别人的，不计入 A 的任何结果

	// 归属与状态过滤
	rows, total, err := repo.List(ctx, intUserA, StatusSucceeded, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].ID != doneA.ID {
		t.Fatalf("按状态过滤结果不对: total=%d rows=%v", total, rows)
	}
	// 别人的任务查不到
	if j, _ := repo.GetByID(ctx, intUserB, pendingA.ID); j != nil {
		t.Fatal("B 不应查到 A 的任务")
	}
	// 在途计数只算 pending+running
	if n, _ := repo.CountActive(ctx, intUserA); n != 1 {
		t.Fatalf("A 的在途任务应只有 1 个，得到 %d", n)
	}
	// DeletePending 只删 pending
	if ok, _ := repo.DeletePending(ctx, intUserA, doneA.ID); ok {
		t.Fatal("终态任务不应被 DeletePending 删除")
	}
	if ok, _ := repo.DeletePending(ctx, intUserA, pendingA.ID); !ok {
		t.Fatal("pending 任务应被 DeletePending 删除")
	}
	// DeleteFinished 只删终态
	if ok, _ := repo.DeleteFinished(ctx, intUserA, doneA2.ID); !ok {
		t.Fatal("终态任务应被 DeleteFinished 删除")
	}
	// 全删后计数归零
	if n, _ := repo.CountActive(ctx, intUserA); n != 0 {
		t.Fatalf("删除后 A 的在途任务应为 0，得到 %d", n)
	}
	// 清理 B 的数据
	db.Exec(`DELETE FROM image_jobs WHERE user_id = ?`, intUserB)
}

// TestIntegrationSuccessUpdate 成功落库写入全部结果字段。
func TestIntegrationSuccessUpdate(t *testing.T) {
	_, repo := setupIntegration(t)
	ctx := context.Background()

	j := ImageJob{UserID: intUserA, Status: StatusPending, Prompt: "画", Model: "m",
		Size: "auto", Quality: "auto", Background: "auto",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := repo.Create(ctx, &j); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimBatch(ctx, time.Now().UTC(), 10); err != nil {
		t.Fatal(err)
	}
	revised := "改写后的提示词"
	now := time.Now().UTC()
	if err := repo.MarkSucceeded(ctx, j.ID, SuccessUpdate{
		ImageFileID: testFileID, RevisedPrompt: &revised, DurationMS: 31234, CompletedAt: now}); err != nil {
		t.Fatalf("成功落库失败: %v", err)
	}
	got, err := repo.GetByID(ctx, intUserA, j.ID)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.Status != StatusSucceeded || got.ImageFileID == nil || *got.ImageFileID != testFileID ||
		got.RevisedPrompt == nil || *got.RevisedPrompt != revised ||
		got.DurationMS == nil || *got.DurationMS != 31234 || got.CompletedAt == nil {
		t.Fatalf("成功字段没写全: %+v", got)
	}
	_ = zerolog.Nop() // 保持与包内日志风格一致（集成路径不打日志）
}
