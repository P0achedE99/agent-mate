package videogen

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（验证手写 SQL 的领取互斥与条件更新语义，
// FOR UPDATE SKIP LOCKED 在假实现上无从覆盖）。设置以下环境变量后才会执行：
//
//	AGENTMATE_VIDEOGEN_TEST_PG_DSN='postgres://agentmate:unit-test-secret@127.0.0.1:55435/postgres?sslmode=disable'
//	go test ./internal/module/videogen -run Integration
//
// 用一次性容器（与 5433 开发库隔离）：
//
//	docker run -d --name agentmate-int-pg5 \
//	  -e POSTGRES_USER=agentmate -e POSTGRES_PASSWORD=unit-test-secret \
//	  -e POSTGRES_DB=postgres -p 55435:5432 postgres:16
const envIntPGDSN = "AGENTMATE_VIDEOGEN_TEST_PG_DSN"

// intUserIDs 是两个固定测试用户（与业务数据无交集的保留段 UUID）。
var (
	intUserA = "01960000-0000-7000-8000-000000000501"
	intUserB = "01960000-0000-7000-8000-000000000502"
)

// setupIntegration 连测试库并跑迁移，返回 GORM 句柄。
func setupIntegration(t *testing.T) (*gorm.DB, *Repo) {
	t.Helper()
	dsn := os.Getenv(envIntPGDSN)
	if dsn == "" {
		t.Skipf("未设置 %s，跳过生视频模块集成测试", envIntPGDSN)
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
	assertVideoJobsColumns(t, db, "remote_job_id", "next_poll_at", "poll_failures", "submitted_at")
	t.Cleanup(func() { sqlDB.Close() })
	// 测试数据自清理：本模块的表只有集成测试在专用库上写
	t.Cleanup(func() {
		db.Exec(`DELETE FROM video_jobs WHERE user_id IN (?, ?)`, intUserA, intUserB)
	})
	return db, NewRepo(db)
}

// TestIntegrationVideoJobsMigration 建表与回滚：Up 后表存在、约束生效；
// 执行 000039 的 down 脚本后表消失，再执行 up 脚本恢复（up/down 成对）。
func TestIntegrationVideoJobsMigration(t *testing.T) {
	db, _ := setupIntegration(t)
	ctx := context.Background()

	var n int64
	if err := db.WithContext(ctx).Raw(
		`SELECT count(*) FROM information_schema.tables WHERE table_name = 'video_jobs'`).
		Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("迁移后 video_jobs 表应存在（count=%d, err=%v）", n, err)
	}

	// CHECK 约束生效：非法状态拒绝
	if err := db.Exec(
		`INSERT INTO video_jobs (id, user_id, status, prompt, model, seconds, size, created_at, updated_at)
		 VALUES (?, ?, 'bogus', 'p', 'm', 5, '720p', now(), now())`, testID(1), intUserA).
		Error; err == nil {
		t.Fatal("非法状态应被 CHECK 约束拒绝")
	}

	// 回滚：执行 down 脚本（从仓库文件原样读取，验证的是真实内容；
	// 包目录 internal/module/videogen 到 server/migrations 要往上三级）
	downSQL, err := os.ReadFile("../../../migrations/000039_video_jobs.down.sql")
	if err != nil {
		t.Fatalf("读取 down 脚本失败: %v", err)
	}
	if err := db.Exec(string(downSQL)).Error; err != nil {
		t.Fatalf("down 脚本执行失败: %v", err)
	}
	if err := db.WithContext(ctx).Raw(
		`SELECT count(*) FROM information_schema.tables WHERE table_name = 'video_jobs'`).
		Scan(&n).Error; err != nil || n != 0 {
		t.Fatalf("回滚后 video_jobs 表应消失（count=%d, err=%v）", n, err)
	}
	// 恢复：schema_migrations 已把 000039 记为已应用，migrations.Up 在最新库上
	// 是空操作、不会把表建回来，所以同样用仓库的 up 脚本原样恢复（up/down 成对）。
	upSQL, err := os.ReadFile("../../../migrations/000039_video_jobs.up.sql")
	if err != nil {
		t.Fatalf("读取 up 脚本失败: %v", err)
	}
	execSQLScript(t, db, string(upSQL))
	if err := db.WithContext(ctx).Raw(
		`SELECT count(*) FROM information_schema.tables WHERE table_name = 'video_jobs'`).
		Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("重新执行 up 脚本后 video_jobs 表应恢复（count=%d, err=%v）", n, err)
	}
	assertVideoJobsColumns(t, db, "remote_job_id", "next_poll_at", "poll_failures", "submitted_at")
	// 000051 也改了本表（去重换成部分唯一索引）：这里的重放只有 000039 的
	// 形状，把 51 对 video_jobs 的增量以幂等形式补回来，共享测试库才与版本
	// 号一致（以后再改 video_jobs 时在这里续补）。
	for _, stmt := range []string{
		`DROP INDEX IF EXISTS idx_video_jobs_dedup`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_video_jobs_dedup_active
			ON video_jobs (user_id, prompt)
			WHERE status IN ('queued', 'submitted', 'running')`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("补回 video_jobs 的后续迁移增量失败: %v (%s)", err, stmt)
		}
	}
}

// assertVideoJobsColumns 断言 video_jobs 表上指定的列都存在；缺列时直接
// 报出缺了哪些，而不是让后续用例撞上难懂的「column does not exist」。
func assertVideoJobsColumns(t *testing.T, db *gorm.DB, cols ...string) {
	t.Helper()
	var missing []string
	for _, col := range cols {
		var n int64
		if err := db.Raw(`SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'video_jobs' AND column_name = ?`, col).Scan(&n).Error; err != nil {
			t.Fatalf("查询 video_jobs 的列 %s 失败: %v", col, err)
		}
		if n != 1 {
			missing = append(missing, col)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("video_jobs 表缺少列 %v：库结构不完整，请重建测试库后重跑", missing)
	}
}

// execSQLScript 逐条执行迁移脚本（按分号切分语句、跳过注释行）。000039 的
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

// intQueuedJob 落一条指定提示词与状态的集成测试任务（直接写行，绕过提交
// 收口的上限语义——用例要的就是同时存在多条在途）。000051 给 (user_id,
// prompt) 的在途行加了部分唯一索引，同用户同提示词的多条在途任务在这里
// 用不同提示词表达。
func intQueuedJob(t *testing.T, repo *Repo, userID, status, prompt string, created time.Time) VideoJob {
	t.Helper()
	j := VideoJob{ID: idgen.NewID(), UserID: userID, Status: status, Prompt: prompt, Model: "seedance-2.5",
		Seconds: 5, Size: "720p", CreatedAt: created, UpdatedAt: created}
	if err := repo.db.Create(&j).Error; err != nil {
		t.Fatal(err)
	}
	return j
}

// TestIntegrationClaimQueuedMutex 领取互斥：SKIP LOCKED 条件更新把 queued
// 置为 submitted 并写提交时间，同一批任务不会被重复领取；排队超时边缘的
// 行不领（留给超时清理）。
func TestIntegrationClaimQueuedMutex(t *testing.T) {
	_, repo := setupIntegration(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const total = 5
	for i := 0; i < total; i++ {
		intQueuedJob(t, repo, intUserA, StatusQueued, fmt.Sprintf("画一段-%d", i), now)
	}
	// 排队超时边缘：创建于 11 分钟前的行不领
	stale := intQueuedJob(t, repo, intUserA, StatusQueued, "画一段-stale", now.Add(-11*time.Minute))

	// 第一批领 2 个
	first, err := repo.ClaimQueued(ctx, now, now.Add(-queueTimeout), 2)
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	if len(first) != 2 {
		t.Fatalf("第一批应领到 2 个，得到 %d", len(first))
	}
	for _, j := range first {
		if j.Status != StatusSubmitted || j.SubmittedAt == nil {
			t.Fatalf("领取应置 submitted/写 submitted_at，得到 %+v", j)
		}
	}
	// 第二批领剩下的 3 个：与前一批不重叠（互斥的核心断言）
	second, err := repo.ClaimQueued(ctx, now, now.Add(-queueTimeout), 10)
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
	// 再次领取：没有可领的了（stale 太老被排除）
	third, err := repo.ClaimQueued(ctx, now, now.Add(-queueTimeout), 10)
	if err != nil {
		t.Fatalf("三次领取失败: %v", err)
	}
	if len(third) != 0 {
		t.Fatalf("不应再有可领任务，得到 %d", len(third))
	}
	// stale 仍是 queued（等待超时清理）
	got, _ := repo.GetByID(ctx, intUserA, stale.ID)
	if got.Status != StatusQueued {
		t.Fatalf("排队超时边缘的任务不应被领取，得到 %s", got.Status)
	}
}

// TestIntegrationTimeouts 超时清理：排队超时置 failed、生成超时置 timeout；
// 未超时与已取消的行不受影响。
func TestIntegrationTimeouts(t *testing.T) {
	_, repo := setupIntegration(t)
	ctx := context.Background()
	now := time.Now().UTC()

	stale := intQueuedJob(t, repo, intUserA, StatusQueued, "画一段-stale", now.Add(-11*time.Minute))
	running := intQueuedJob(t, repo, intUserA, StatusRunning, "画一段-running", now.Add(-31*time.Minute))
	if err := repo.db.WithContext(ctx).Model(&VideoJob{}).
		Where("id = ?", running.ID).
		Updates(map[string]any{"submitted_at": now.Add(-31 * time.Minute)}).Error; err != nil {
		t.Fatal(err)
	}
	fresh := intQueuedJob(t, repo, intUserA, StatusQueued, "画一段-fresh", now)

	if n, err := repo.MarkQueueTimeout(ctx, now.Add(-queueTimeout), queueTimeoutMessage, now); err != nil || n != 1 {
		t.Fatalf("排队超时清理应命中 1 条: n=%d err=%v", n, err)
	}
	if n, err := repo.MarkRunTimeout(ctx, now.Add(-runTimeout), timeoutMessage, now); err != nil || n != 1 {
		t.Fatalf("生成超时清理应命中 1 条: n=%d err=%v", n, err)
	}
	got, _ := repo.GetByID(ctx, intUserA, stale.ID)
	if got.Status != StatusFailed || got.ErrorMessage == nil || *got.ErrorMessage != queueTimeoutMessage {
		t.Fatalf("排队超时应为 failed/%s，得到 %+v", queueTimeoutMessage, got)
	}
	gotOld, _ := repo.GetByID(ctx, intUserA, running.ID)
	if gotOld.Status != StatusTimeout || gotOld.ErrorMessage == nil || gotOld.CompletedAt == nil {
		t.Fatalf("生成超时应为 timeout/带完成时间，得到 %+v", gotOld)
	}
	gotFresh, _ := repo.GetByID(ctx, intUserA, fresh.ID)
	if gotFresh.Status != StatusQueued {
		t.Fatalf("未超时的任务不受影响，得到 %s", gotFresh.Status)
	}
}

// TestIntegrationConditionalUpdates 条件更新：SetRemoteJob/MarkSubmitFailed
// 只在 submitted 且无远端任务号时命中；取消后写结果返回 errRowGone；
// DuePolls 只回到期的在途任务。
func TestIntegrationConditionalUpdates(t *testing.T) {
	_, repo := setupIntegration(t)
	ctx := context.Background()
	now := time.Now().UTC()

	j := intQueuedJob(t, repo, intUserA, StatusQueued, "画一段", now)
	claimed, err := repo.ClaimQueued(ctx, now, now.Add(-queueTimeout), 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("应领到 1 条: %v", err)
	}
	// SetRemoteJob 命中后不能再写一次（防并发重复写）
	ok, err := repo.SetRemoteJob(ctx, j.ID, "video_abc", now.Add(pollInterval), now)
	if err != nil || !ok {
		t.Fatalf("首次保存远端任务号应命中: ok=%v err=%v", ok, err)
	}
	if ok, _ = repo.SetRemoteJob(ctx, j.ID, "video_dup", now.Add(pollInterval), now); ok {
		t.Fatal("已保存过任务号不应再命中")
	}
	// MarkSubmitFailed 对已有远端任务号的行不命中（绝不覆盖成功提交）
	if err := repo.MarkSubmitFailed(ctx, j.ID, "不该写进去", now); err != errRowGone {
		t.Fatalf("已保存任务号的行 MarkSubmitFailed 应 errRowGone，得到 %v", err)
	}
	// DuePolls：未到期不返回；到期返回
	due, err := repo.DuePolls(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Fatalf("未到期不应出现在待轮询清单，得到 %d", len(due))
	}
	due, err = repo.DuePolls(ctx, now.Add(2*pollInterval), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].ID != j.ID {
		t.Fatalf("到期后应返回待轮询任务，得到 %+v", due)
	}
	// 轮询失败累计与退避
	if err := repo.RecordPollFailure(ctx, j.ID, 1, now.Add(30*time.Second), now); err != nil {
		t.Fatalf("记录轮询失败不应报错: %v", err)
	}
	got, _ := repo.GetByID(ctx, intUserA, j.ID)
	if got.PollFailures != 1 || got.NextPollAt == nil {
		t.Fatalf("轮询失败应累计并排下次轮询: %+v", got)
	}
	// 轮询进度清零失败计数并推进状态
	p := 40
	if err := repo.RecordPollProgress(ctx, j.ID, StatusRunning, "in_progress", &p,
		now.Add(pollInterval), now); err != nil {
		t.Fatalf("记录进度不应报错: %v", err)
	}
	got, _ = repo.GetByID(ctx, intUserA, j.ID)
	if got.Status != StatusRunning || got.PollFailures != 0 || got.Progress == nil || *got.Progress != 40 {
		t.Fatalf("进度落库不对: %+v", got)
	}
	// 取消后写结果：条件更新不命中 → errRowGone
	if ok, err := repo.CancelActive(ctx, intUserA, j.ID, now); err != nil || !ok {
		t.Fatalf("取消失败: ok=%v err=%v", ok, err)
	}
	if err := repo.MarkSucceeded(ctx, j.ID, SuccessUpdate{VideoFileID: testFileID, DurationMS: 5, CompletedAt: now}); err != errRowGone {
		t.Fatalf("已取消任务的 MarkSucceeded 应返回 errRowGone，得到 %v", err)
	}
	if err := repo.MarkPollFailed(ctx, j.ID, "", "x", now); err != errRowGone {
		t.Fatalf("已取消任务的 MarkPollFailed 应返回 errRowGone，得到 %v", err)
	}
	if err := repo.RecordPollFailure(ctx, j.ID, 2, now, now); err != errRowGone {
		t.Fatalf("已取消任务的 RecordPollFailure 应返回 errRowGone，得到 %v", err)
	}
}

// mediaStatusInProgress 返回上游进行中状态的取值（与媒体网关常量同值）。

// TestIntegrationRepoCRUD 常规条件更新：归属过滤、状态过滤列表、去重查询、
// 今日计数、pending/终态删除分流、在途计数。
func TestIntegrationRepoCRUD(t *testing.T) {
	_, repo := setupIntegration(t)
	ctx := context.Background()
	now := time.Now().UTC()

	pendingA := intQueuedJob(t, repo, intUserA, StatusQueued, "画一段", now)
	doneA := intQueuedJob(t, repo, intUserA, StatusSucceeded, "画一段", now)
	doneA2 := intQueuedJob(t, repo, intUserA, StatusTimeout, "画一段", now)
	intQueuedJob(t, repo, intUserB, StatusQueued, "画一段", now) // 别人的，不计入 A 的任何结果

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
	// 60 秒去重：同用户同提示词的在途任务 → 提交收口返回已有任务
	since := now.Add(-time.Minute)
	dayStart := dayStartOf(now)
	newReq2 := func() *VideoJob {
		return &VideoJob{UserID: intUserA, Status: StatusQueued, Prompt: "画一段",
			Model: "seedance-2.5", Seconds: 5, Size: "720p", CreatedAt: now, UpdatedAt: now}
	}
	res, err := repo.CreateJob(ctx, newReq2(), dayStart, since)
	if err != nil || res.Duplicate == nil || res.Duplicate.ID != pendingA.ID {
		t.Fatalf("应返回在途的重复提交: %+v err=%v", res, err)
	}
	// 已结束的任务不算重复提交：先领取并置成功（领取是全局的，会把 B 的
	// 排队任务也领走，所以断言 pendingA 在这批里即可）
	claimed, cerr := repo.ClaimQueued(ctx, now, now.Add(-queueTimeout), 10)
	if cerr != nil || len(claimed) != 2 {
		t.Fatalf("应领到 2 条（含 B 的）: n=%d err=%v", len(claimed), cerr)
	}
	if claimed[0].ID != pendingA.ID && claimed[1].ID != pendingA.ID {
		t.Fatalf("pendingA 应在本批领取中: %+v", claimed)
	}
	if serr := repo.MarkSucceeded(ctx, pendingA.ID, SuccessUpdate{
		VideoFileID: testFileID, DurationMS: 1, CompletedAt: now}); serr != nil {
		t.Fatalf("置成功失败: %v", serr)
	}
	res2, err := repo.CreateJob(ctx, newReq2(), dayStart, since)
	if err != nil || res2.Created == nil || res2.Duplicate != nil {
		t.Fatalf("已结束的任务不算重复提交，应新建: %+v err=%v", res2, err)
	}
	// 每日上限：补到 10 条后提交被拒（并发上限的并发竞态由
	// TestIntegrationCreateJobConcurrentDistinctLimit 覆盖）
	for i := 0; i < 8; i++ {
		intQueuedJob(t, repo, intUserA, StatusSucceeded, "画一段", now)
	}
	_, err = repo.CreateJob(ctx, &VideoJob{UserID: intUserA, Status: StatusQueued, Prompt: "又一段",
		Model: "seedance-2.5", Seconds: 5, Size: "720p", CreatedAt: now, UpdatedAt: now},
		dayStart, since)
	if !errors.Is(err, errDailyLimitReached) {
		t.Fatalf("第 11 条应触发每日上限，得到 %v", err)
	}
	// DeleteQueued 只删排队中的
	q := intQueuedJob(t, repo, intUserA, StatusQueued, "画一段-删除用", now)
	if ok, _ := repo.DeleteQueued(ctx, intUserA, doneA.ID); ok {
		t.Fatal("终态任务不应被 DeleteQueued 删除")
	}
	if ok, _ := repo.DeleteQueued(ctx, intUserA, q.ID); !ok {
		t.Fatal("排队中任务应被 DeleteQueued 删除")
	}
	// DeleteFinished 只删终态
	if ok, _ := repo.DeleteFinished(ctx, intUserA, doneA2.ID); !ok {
		t.Fatal("终态任务应被 DeleteFinished 删除")
	}
	// 清理 B 的数据
	repo.db.WithContext(ctx).Exec(`DELETE FROM video_jobs WHERE user_id = ?`, intUserB)
}

// TestIntegrationCreateJobConcurrentDuplicate 并发提交同一提示词只建一个：
// 去重、上限计数与插入在同一个事务里（advisory lock 串行化同一用户），
// 「先查后插」的并发窗口关掉；撞部分唯一索引的按去重返回。
func TestIntegrationCreateJobConcurrentDuplicate(t *testing.T) {
	db, repo := setupIntegration(t)
	ctx := context.Background()

	const workers = 8
	var mu sync.Mutex
	created, duplicated := 0, 0
	var wg sync.WaitGroup
	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	since := start.Add(-dedupWindow)
	dayStart := dayStartOf(start)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			j := VideoJob{UserID: intUserA, Status: StatusQueued, Prompt: "并发同提示词",
				Model: "seedance-2.5", Seconds: 5, Size: "720p",
				CreatedAt: start, UpdatedAt: start}
			res, err := repo.CreateJob(ctx, &j, dayStart, since)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Errorf("并发提交不应失败: %v", err)
				return
			}
			if res.Created != nil {
				created++
			}
			if res.Duplicate != nil {
				duplicated++
			}
		}(i)
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("并发同提示词应只建一个，建了 %d 个", created)
	}
	if duplicated != workers-1 {
		t.Fatalf("其余应按去重返回，得到 %d/%d", duplicated, workers-1)
	}
	var n int64
	db.Model(&VideoJob{}).Where("user_id = ?", intUserA).Count(&n)
	if n != 1 {
		t.Fatalf("库里应只有一行，得到 %d", n)
	}
}

// TestIntegrationCreateJobConcurrentDistinctLimit 并发提交 N 个不同提示词
// 只有 1 个在途：并发上限的计数与插入同事务，多个并发请求只有一个能通过。
func TestIntegrationCreateJobConcurrentDistinctLimit(t *testing.T) {
	_, repo := setupIntegration(t)
	ctx := context.Background()

	const workers = 6
	var mu sync.Mutex
	created, limited := 0, 0
	var wg sync.WaitGroup
	start := time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC)
	since := start.Add(-dedupWindow)
	dayStart := dayStartOf(start)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			j := VideoJob{UserID: intUserB, Status: StatusQueued,
				Prompt: fmt.Sprintf("并发不同提示词 %d", n),
				Model:  "seedance-2.5", Seconds: 5, Size: "720p",
				CreatedAt: start, UpdatedAt: start}
			res, err := repo.CreateJob(ctx, &j, dayStart, since)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				if res.Duplicate != nil {
					t.Errorf("不同提示词不应命中去重: %+v", res.Duplicate)
				} else if res.Created != nil {
					created++
				}
				return
			}
			if errors.Is(err, errActiveLimitReached) {
				limited++
				return
			}
			t.Errorf("意外错误: %v", err)
		}(i)
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("并发不同提示词应只有 1 个在途，建了 %d 个", created)
	}
	if created+limited != workers {
		t.Fatalf("其余应被并发上限挡下：%d/%d", limited, workers-1)
	}
}
