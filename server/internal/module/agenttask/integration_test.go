package agenttask

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// integration_test.go：真 PostgreSQL 上的语义用例——条件更新的幂等、并发
// 认领的限额、唯一键、僵尸回收与迁移 up/down 互逆，这些内存假仓储测不到
// 的 SQL 行为。环境变量 AGENTMATE_TEST_PG_DSN 指向一次性容器（自建新库，
// 不要占用开发库的 5433）；不连任何外部服务（运行器用假实现，消息用假
// 生产者）。示例：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:unit-test-secret@127.0.0.1:55432/agentmate_t36_agenttask?sslmode=disable' \
//	  go test ./internal/module/agenttask -run Real
//
// 迁移 up/down 互逆的验证（TestRealMigrationUpDown）在库上做 up 到最新 →
// down 一级（000036 的 down 等价语句 + schema_migrations 回退）→ 再 up，
// 与 memory 包 intRollbackOne 的手法一致。

// migDir 返回 server/migrations 目录（测试工作目录是本包目录，上溯三级）。
func migDir() string {
	return filepath.Join("..", "..", "..", "migrations")
}

// setupIntDB 打开测试库连接并把迁移跑到最新。共享工作区的迁移目录会被
// 并行任务实时写入：半成品的迁移文件会把库标脏，这里带一个尽力修复——
// 按脏版本自己的 down 文件回退一级再重放（最多三轮；修复只用于把共享
// 一次性库拉回一致状态，真正的迁移错误会在重放里复现）。
func setupIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过子 agent 任务集成测试")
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
	for attempt := 0; ; attempt++ {
		err := migrations.Up(sqlDB)
		if err == nil {
			break
		}
		if attempt >= 2 || !repairDirty(t, db) {
			t.Fatalf("迁移失败: %v", err)
		}
		t.Logf("迁移标脏，已按脏版本 down 回退一级并重放（第 %d 次）", attempt+1)
	}
	return db
}

// repairDirty 尽力把脏库回退一级：执行脏版本自己的 down 文件（语句逐条
// 尽力而为——半成品的迁移只落了一部分对象，down 里没有 IF EXISTS 的语句
// 可能扑空），再把 schema_migrations 退回上一版本。返回是否执行了修复。
func repairDirty(t *testing.T, db *gorm.DB) bool {
	t.Helper()
	var version int
	var dirty bool
	if err := db.Raw(`SELECT version, dirty FROM schema_migrations`).Row().
		Scan(&version, &dirty); err != nil {
		return false
	}
	if !dirty || version <= 1 {
		return false
	}
	path := ""
	prefix := fmt.Sprintf("%06d_", version)
	entries, err := os.ReadDir(migDir())
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".down.sql") {
			path = filepath.Join(migDir(), name)
			break
		}
	}
	if path == "" {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, stmt := range strings.Split(string(raw), ";") {
		if strings.TrimSpace(stripSQLComments(stmt)) == "" {
			continue
		}
		_ = db.Exec(stmt).Error // 尽力而为：半成品状态下部分语句允许扑空
	}
	if err := db.Exec(`UPDATE schema_migrations SET version = ?, dirty = false`,
		version-1).Error; err != nil {
		return false
	}
	return true
}

// tableExists 判断表（或带 schema 的对象）是否存在。
func tableExists(t *testing.T, db *gorm.DB, name string) bool {
	t.Helper()
	var exists bool
	if err := db.Raw("SELECT to_regclass(?) IS NOT NULL", name).Scan(&exists).Error; err != nil {
		t.Fatal(err)
	}
	return exists
}

// columnExists 判断列是否存在。
func columnExists(t *testing.T, db *gorm.DB, table, column string) bool {
	t.Helper()
	var exists bool
	err := db.Raw(`SELECT count(*) > 0 FROM information_schema.columns
	                WHERE table_name = ? AND column_name = ?`, table, column).Scan(&exists).Error
	if err != nil {
		t.Fatal(err)
	}
	return exists
}

// TestRealMigrationUpDown 迁移 000036 的 up / down 成对互逆：up 到最新 →
// 逐级 down 到 35（000036 也回退）→ 断言对象消失 → 再 up → 断言对象回来。
// 并行开发会往 migrations 目录加新迁移，所以 down 从「当前最新版本」逐级
// 执行各迁移自己的 down 文件，不写死只回退一级；版本按迁移目录里实际
// 存在的清单走（版本号有永久空档，19、21、27 与被砍功能的 37 等）。
func TestRealMigrationUpDown(t *testing.T) {
	db := setupIntDB(t)
	dir := migDir()

	var version int
	if err := db.Raw(`SELECT version FROM schema_migrations`).Scan(&version).Error; err != nil {
		t.Fatal(err)
	}
	var dirty bool
	if err := db.Raw(`SELECT dirty FROM schema_migrations`).Scan(&dirty).Error; err != nil {
		t.Fatal(err)
	}
	if dirty {
		// 共享一次性库可能被并行测试留脏：按已落对象与版本一致处理，
		// 交由随后的 Up 收口（真正失败的迁移会在 Up 里复现）
		t.Logf("schema_migrations 处于 dirty（version=%d），按现状清理后重放", version)
		if err := db.Exec(`UPDATE schema_migrations SET dirty = false`).Error; err != nil {
			t.Fatal(err)
		}
	}

	// up 到最新：两张表与 messages.task_id 都在
	if !tableExists(t, db, "agent_tasks") || !tableExists(t, db, "agent_task_steps") {
		t.Fatal("up 后应有 agent_tasks 与 agent_task_steps")
	}
	if !columnExists(t, db, "messages", "task_id") {
		t.Fatal("up 后 messages 应有 task_id 列")
	}

	// 逐级 down 到 35：按实际存在的版本倒序执行各迁移的 down 文件
	versions := migrationVersions(t, dir)
	for i := len(versions) - 1; i >= 0 && versions[i] > 35; i-- {
		v := versions[i]
		path := migrationDownFile(t, dir, v)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读取 down 迁移 %d 失败: %v", v, err)
		}
		for _, stmt := range strings.Split(string(raw), ";") {
			if strings.TrimSpace(stripSQLComments(stmt)) == "" {
				continue
			}
			if err := db.Exec(stmt).Error; err != nil {
				t.Fatalf("down 语句执行失败（v=%d）: %v: %s", v, err, stmt)
			}
		}
		if v == 36 {
			// 000036 回退后的断言：对象消失
			if tableExists(t, db, "agent_tasks") || tableExists(t, db, "agent_task_steps") {
				t.Fatal("down 后两张表应消失")
			}
			if columnExists(t, db, "messages", "task_id") {
				t.Fatal("down 后 messages.task_id 应消失")
			}
		}
	}
	if err := db.Exec(`UPDATE schema_migrations SET version = 35, dirty = false`).Error; err != nil {
		t.Fatal(err)
	}

	// 再 up：对象回来，版本回到起点
	sqlDB, _ := db.DB()
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("再次 up 失败: %v", err)
	}
	if !tableExists(t, db, "agent_tasks") || !columnExists(t, db, "messages", "task_id") {
		t.Fatal("再 up 后对象应恢复")
	}
	var back int
	if err := db.Raw(`SELECT version FROM schema_migrations`).Scan(&back).Error; err != nil {
		t.Fatal(err)
	}
	top := versions[len(versions)-1]
	if back != top {
		t.Fatalf("再 up 后版本应回到 %d，得到 %d", top, back)
	}
}

// migrationVersions 列出迁移目录里实际存在的版本号（升序、去重），
// *.up.sql 成对出现是版本的事实来源。
func migrationVersions(t *testing.T, dir string) []int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取迁移目录失败: %v", err)
	}
	seen := map[int]struct{}{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".up.sql") || len(name) < 7 {
			continue
		}
		var v int
		if _, err := fmt.Sscanf(name[:6], "%d", &v); err != nil {
			t.Fatalf("迁移文件名前缀不是六位序号: %s", name)
		}
		seen[v] = struct{}{}
	}
	out := make([]int, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

// migrationDownFile 找某版本的 down 迁移文件（066d 序号前缀匹配）。
func migrationDownFile(t *testing.T, dir string, v int) string {
	t.Helper()
	prefix := fmt.Sprintf("%06d_", v)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取迁移目录失败: %v", err)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".down.sql") {
			return filepath.Join(dir, name)
		}
	}
	t.Fatalf("找不到版本 %d 的 down 迁移", v)
	return ""
}

// stripSQLComments 去掉 SQL 里的行注释（down 文件头部有说明注释）。
func stripSQLComments(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") {
			continue
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

// intTask 直建一条入库用的 queued 任务。
func intTask(userID, agentID string) *AgentTask {
	now := time.Now().UTC()
	return &AgentTask{
		ID:           idgen.NewID(),
		UserID:       userID,
		AgentID:      agentID,
		Goal:         "真库任务",
		Status:       TaskStatusQueued,
		ReportStatus: ReportStatusSkipped,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
}

// TestRealAgentTaskRepo 真库上的仓储语义：认领幂等与并发上限、结果写回的
// 条件、总览步骤唯一键、僵尸回收、滞留补投候选、计数。
func TestRealAgentTaskRepo(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	agentID := idgen.NewID()
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM agent_task_steps WHERE task_id IN (SELECT id FROM agent_tasks WHERE user_id = ?)`, userID).Error
		_ = db.Exec(`DELETE FROM agent_tasks WHERE user_id = ?`, userID).Error
	})
	now := time.Now().UTC()

	t1 := intTask(userID, agentID)
	if err := repo.Create(ctx, t1); err != nil {
		t.Fatalf("写入任务失败: %v", err)
	}

	// 认领：首次成功，重复认领失败（幂等），且带 started_at
	ok1, err := repo.ClaimTask(ctx, t1.ID, userID, now, 2)
	if err != nil || !ok1 {
		t.Fatalf("首次认领应成功: %v %v", ok1, err)
	}
	ok2, err := repo.ClaimTask(ctx, t1.ID, userID, now, 2)
	if err != nil || ok2 {
		t.Fatalf("重复认领应失败: %v %v", ok2, err)
	}
	got, err := repo.GetByID(ctx, userID, t1.ID)
	if err != nil || got == nil || got.Status != TaskStatusRunning || got.StartedAt == nil {
		t.Fatalf("认领后应 running 且带 started_at: %+v %v", got, err)
	}

	// 写回：running 条件内生效，迟到写回 0 行
	written, err := repo.FinishTask(ctx, t1.ID, &AgentTask{
		Status:       TaskStatusCompleted,
		Result:       strP("完成"),
		FinishedAt:   &now,
		ReportStatus: ReportStatusSkipped,
	})
	if err != nil || !written {
		t.Fatalf("写回应成功: %v %v", written, err)
	}
	written, err = repo.FinishTask(ctx, t1.ID, &AgentTask{Status: TaskStatusFailed})
	if err != nil || written {
		t.Fatalf("非 running 的迟到写回应 0 行: %v %v", written, err)
	}

	// 总览步骤唯一键：第二条同 seq 插入按幂等返回 false
	s1 := TaskStep{ID: idgen.NewID(), TaskID: t1.ID, Seq: overviewSeq, Type: StepTypeMessage,
		Title: "任务完成", Status: StepStatusDone, CreatedAt: now}
	if ins, err := repo.InsertStep(ctx, &s1); err != nil || !ins {
		t.Fatalf("总览步骤首次写入应成功: %v %v", ins, err)
	}
	s2 := s1
	s2.ID = idgen.NewID()
	if ins, err := repo.InsertStep(ctx, &s2); err != nil || ins {
		t.Fatalf("同 seq 二次写入应幂等: %v %v", ins, err)
	}
	steps, total, err := repo.ListSteps(ctx, t1.ID, 0, 10)
	if err != nil || total != 1 || len(steps) != 1 {
		t.Fatalf("步骤应只有一条: %d %v", total, err)
	}

	// 暂停：queued 直接置 paused（带 user 标记）；非 queued 的暂停 0 行
	t2 := intTask(userID, agentID)
	if err := repo.Create(ctx, t2); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.PauseQueuedTask(ctx, userID, t2.ID, PauseReasonUser); err != nil || !ok {
		t.Fatalf("排队任务应可暂停: %v %v", ok, err)
	}
	if ok, err := repo.PauseQueuedTask(ctx, userID, t2.ID, PauseReasonUser); err != nil || ok {
		t.Fatalf("重复暂停应 0 行: %v %v", ok, err)
	}
	paused, _ := repo.GetByID(ctx, userID, t2.ID)
	if paused == nil || paused.Status != TaskStatusPaused || paused.PauseReason == nil {
		t.Fatalf("暂停后应为 paused 带 user 标记: %+v", paused)
	}
	// 恢复：置回 queued 清标记；再恢复 0 行
	if ok, err := repo.ResumeTask(ctx, userID, t2.ID); err != nil || !ok {
		t.Fatalf("恢复应成功: %v %v", ok, err)
	}
	if ok, err := repo.ResumeTask(ctx, userID, t2.ID); err != nil || ok {
		t.Fatalf("重复恢复应 0 行: %v %v", ok, err)
	}
	if err := repo.AppendGuidance(ctx, userID, t2.ID, "第一句"); err != nil {
		t.Fatal(err)
	}
	if err := repo.AppendGuidance(ctx, userID, t2.ID, "第二句"); err != nil {
		t.Fatal(err)
	}
	got2, _ := repo.GetByID(ctx, userID, t2.ID)
	if got2.UserGuidance == nil || *got2.UserGuidance != "第一句\n第二句" {
		t.Fatalf("guidance 应换行分隔: %v", got2.UserGuidance)
	}

	// 取消：queued 可取消为终态；终态再取消 0 行
	if ok, err := repo.CancelTask(ctx, userID, t2.ID, "任务已被取消", now); err != nil || !ok {
		t.Fatalf("取消应成功: %v %v", ok, err)
	}
	if ok, err := repo.CancelTask(ctx, userID, t2.ID, "任务已被取消", now); err != nil || ok {
		t.Fatalf("终态再取消应 0 行: %v %v", ok, err)
	}

	// 计数：1 running（t1 completed 不算）与 1 cancelled → active 0
	t3 := intTask(userID, agentID)
	if err := repo.Create(ctx, t3); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimTask(ctx, t3.ID, userID, now, 2); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.CountActiveByUser(ctx, userID); err != nil || n != 1 {
		t.Fatalf("active 应为 1: %d %v", n, err)
	}
	if n, err := repo.CountCreatedSince(ctx, userID, now.Add(-time.Hour)); err != nil || n != 3 {
		t.Fatalf("今日新建应为 3: %d %v", n, err)
	}

	// 滞留候选与僵尸候选
	old := now.Add(-3 * time.Minute)
	t4 := intTask(userID, agentID)
	t4.CreatedAt = old
	if err := repo.Create(ctx, t4); err != nil {
		t.Fatal(err)
	}
	stale, err := repo.ListRequeueCandidates(ctx, now.Add(-2*time.Minute), 100)
	if err != nil || len(stale) != 1 || stale[0].ID != t4.ID {
		t.Fatalf("滞留候选应只有 t4: %+v %v", stale, err)
	}
	t5 := intTask(userID, agentID)
	if err := repo.Create(ctx, t5); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimTask(ctx, t5.ID, userID, old, 2); err != nil {
		t.Fatal(err)
	}
	// t5 的 started_at 在 3 分钟前：候选查询（调用方按最小回收窗取，
	// 这里取 2 分钟）应捞到它，逐条判定由消费侧按任务时限做
	zombies, err := repo.ListRunningOlderThan(ctx, now.Add(-2*time.Minute), 50)
	if err != nil || len(zombies) != 1 || zombies[0].ID != t5.ID {
		t.Fatalf("僵尸候选应只有 t5: %+v %v", zombies, err)
	}
	if ok, err := repo.ReapTask(ctx, t5.ID, zombieMessage, now); err != nil || !ok {
		t.Fatalf("僵尸清理应生效: %v %v", ok, err)
	}
	if ok, err := repo.ReapTask(ctx, t5.ID, zombieMessage, now); err != nil || ok {
		t.Fatalf("重复清理应 0 行: %v %v", ok, err)
	}

	// 列表过滤与归属
	t6 := intTask(userID, agentID)
	t6.Status = TaskStatusFailed
	if err := repo.Create(ctx, t6); err != nil {
		t.Fatal(err)
	}
	failed, total, err := repo.List(ctx, userID, TaskStatusFailed, "", 0, 10)
	if err != nil || total != 2 { // t5（僵尸清理成 failed）与 t6
		t.Fatalf("按状态过滤应命中 2 条: %d %v", total, err)
	}
	ids := map[string]bool{}
	for i := range failed {
		ids[failed[i].ID] = true
	}
	if !ids[t5.ID] || !ids[t6.ID] {
		t.Fatalf("失败过滤应含 t5 与 t6: %v", ids)
	}
	other := idgen.NewID()
	if _, total, err := repo.List(ctx, other, "", "", 0, 10); err != nil || total != 0 {
		t.Fatalf("别人的列表应为空: %d %v", total, err)
	}
	if got, err := repo.GetByID(ctx, other, t1.ID); err != nil || got != nil {
		t.Fatalf("别人的任务查不到: %v %v", got, err)
	}
}

// TestRealConcurrentClaimLimit 真库上的并发认领：advisory lock 把同一用户
// 的认领串行化，同时运行上限在竞态下也不被突破。
func TestRealConcurrentClaimLimit(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	agentID := idgen.NewID()
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM agent_task_steps WHERE task_id IN (SELECT id FROM agent_tasks WHERE user_id = ?)`, userID).Error
		_ = db.Exec(`DELETE FROM agent_tasks WHERE user_id = ?`, userID).Error
	})

	newTaskAt := func(status string) *AgentTask {
		a := intTask(userID, agentID)
		a.Status = status
		if err := repo.Create(ctx, a); err != nil {
			t.Fatalf("写入任务失败: %v", err)
		}
		return a
	}
	// 两条 running 占满名额
	r1 := newTaskAt(TaskStatusQueued)
	r2 := newTaskAt(TaskStatusQueued)
	for _, a := range []*AgentTask{r1, r2} {
		if ok, err := repo.ClaimTask(ctx, a.ID, userID, time.Now().UTC(), 2); err != nil || !ok {
			t.Fatalf("认领失败: %v %v", ok, err)
		}
	}
	// 两个并发认领都必须失败
	q1 := newTaskAt(TaskStatusQueued)
	q2 := newTaskAt(TaskStatusQueued)
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]bool, 2)
	for i, id := range []string{q1.ID, q2.ID} {
		wg.Add(1)
		go func(slot int, taskID string) {
			defer wg.Done()
			<-start
			ok, err := repo.ClaimTask(ctx, taskID, userID, time.Now().UTC(), 2)
			if err != nil {
				t.Errorf("并发认领出错: %v", err)
			}
			results[slot] = ok
		}(i, id)
	}
	close(start)
	wg.Wait()
	if results[0] || results[1] {
		t.Fatalf("已有 2 条 running 时并发认领不得越限: %v", results)
	}

	// 释放一个名额后，并发认领恰好成功一个
	if _, err := repo.ReapTask(ctx, r2.ID, zombieMessage, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	results = []bool{false, false}
	start = make(chan struct{})
	wg = sync.WaitGroup{}
	for i, id := range []string{q1.ID, q2.ID} {
		wg.Add(1)
		go func(slot int, taskID string) {
			defer wg.Done()
			<-start
			ok, err := repo.ClaimTask(ctx, taskID, userID, time.Now().UTC(), 2)
			if err != nil {
				t.Errorf("并发认领出错: %v", err)
			}
			results[slot] = ok
		}(i, id)
	}
	close(start)
	wg.Wait()
	if results[0] == results[1] {
		t.Fatalf("最后一个名额的并发认领应恰好成功一个: %v", results)
	}
}

// TestRealEndToEnd 真库全链路：创建（带假生产者）→ 用发布的消息驱动消费
// 者（假运行器）→ 状态、结果、用量、费用、耗时与总览步骤落库；重复投递
// 不重复执行。
func TestRealEndToEnd(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	agentID := idgen.NewID()
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM agent_task_steps WHERE task_id IN (SELECT id FROM agent_tasks WHERE user_id = ?)`, userID).Error
		_ = db.Exec(`DELETE FROM agent_tasks WHERE user_id = ?`, userID).Error
	})

	pub := &fakePublisher{}
	svc := NewService(repo, pub, unitLimits(), zerolog.Nop())
	runner := &fakeRunner{outs: []RunOutput{{
		Content: "端到端结果",
		Usage:   json.RawMessage(`{"input_tokens":7,"output_tokens":9,"cost":"0.02"}`),
		Status:  runOutcomeCompleted,
	}}}
	svc.SetRunner(runner)

	dto, err := svc.Create(ctx, userID, createReq(agentID))
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if dto.Status != TaskStatusQueued {
		t.Fatalf("应 queued: %s", dto.Status)
	}
	if len(pub.bodies) != 1 {
		t.Fatalf("应发布一条消息，得到 %d", len(pub.bodies))
	}
	// 消费：真库 + 假运行器
	if err := svc.HandleTaskDelivery(ctx, pub.bodies[0]); err != nil {
		t.Fatalf("消费失败: %v", err)
	}
	got, err := repo.GetByID(ctx, userID, dto.ID)
	if err != nil || got == nil {
		t.Fatalf("任务应存在: %v", err)
	}
	if got.Status != TaskStatusCompleted || got.Result == nil || *got.Result != "端到端结果" {
		t.Fatalf("应完成且写回结果: %+v", got)
	}
	if got.Usage == nil || got.CostAmount == nil || *got.CostAmount != 2 {
		t.Fatalf("用量与费用应写回: %s %v", got.Usage, got.CostAmount)
	}
	if got.StartedAt == nil || got.FinishedAt == nil || got.FinishedAt.Before(*got.StartedAt) {
		t.Fatal("起止时间应成对")
	}
	steps, total, err := repo.ListSteps(ctx, got.ID, 0, 10)
	if err != nil || total != 1 || steps[0].Status != StepStatusDone {
		t.Fatalf("应有一条完成的总览步骤: %d %v %v", total, steps, err)
	}
	// 详情 DTO 的耗时折算
	detail, err := svc.Get(ctx, userID, got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.DurationMs == nil {
		t.Fatal("详情应带耗时")
	}

	// 重复投递：不重复执行
	if err := svc.HandleTaskDelivery(ctx, pub.bodies[0]); err != nil {
		t.Fatalf("重复投递应确认丢弃: %v", err)
	}
	if runner.calls() != 1 {
		t.Fatalf("重复投递不得再次运行: %d", runner.calls())
	}
	if n, _, _ := repo.ListSteps(ctx, got.ID, 0, 10); n != nil {
	} else {
		t.Fatal("步骤查询不应出错")
	}
}

// TestRealDailyLimit 真库上的每日上限：建满 100 个后第 101 个 429/14105。
func TestRealDailyLimit(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	agentID := idgen.NewID()
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM agent_task_steps WHERE task_id IN (SELECT id FROM agent_tasks WHERE user_id = ?)`, userID).Error
		_ = db.Exec(`DELETE FROM agent_tasks WHERE user_id = ?`, userID).Error
	})
	// 每建一个即取消成终态，避免并发上限先挡
	for i := 0; i < 100; i++ {
		a := intTask(userID, agentID)
		if err := repo.Create(ctx, a); err != nil {
			t.Fatalf("第 %d 个任务写入失败: %v", i+1, err)
		}
		if _, err := repo.CancelTask(ctx, userID, a.ID, "", time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	lim := unitLimits()
	svc := NewService(repo, &fakePublisher{}, lim, zerolog.Nop())
	_, err := svc.Create(ctx, userID, createReq(agentID))
	if CodeOf(err) != 14105 {
		t.Fatalf("第 101 个应 429/14105: %v", err)
	}
}

// TestRealZombieRecovery 真库上的僵尸回收：running 超 10 分钟没更新 →
// 周期任务标 failed「执行中断」。
func TestRealZombieRecovery(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	agentID := idgen.NewID()
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM agent_task_steps WHERE task_id IN (SELECT id FROM agent_tasks WHERE user_id = ?)`, userID).Error
		_ = db.Exec(`DELETE FROM agent_tasks WHERE user_id = ?`, userID).Error
	})
	svc := NewService(repo, &fakePublisher{}, unitLimits(), zerolog.Nop())
	svc.setNow(func() time.Time { return time.Now().UTC() })

	zombie := intTask(userID, agentID)
	if err := repo.Create(ctx, zombie); err != nil {
		t.Fatal(err)
	}
	// 用例时限是 30 分钟（unitLimits），回收窗 = 30 分钟 + zombieAfter；
	// started_at 落在窗外 1 分钟
	old := time.Now().UTC().Add(-zombieAfter - 30*time.Minute - time.Minute)
	if ok, err := repo.ClaimTask(ctx, zombie.ID, userID, old, 2); err != nil || !ok {
		t.Fatalf("认领失败: %v %v", ok, err)
	}
	// 正常运行中的任务不受影响
	fresh := intTask(userID, agentID)
	if err := repo.Create(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.ClaimTask(ctx, fresh.ID, userID, time.Now().UTC(), 2); err != nil || !ok {
		t.Fatalf("认领失败: %v %v", ok, err)
	}
	if err := svc.RunSchedulePass(ctx); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	got, _ := repo.GetByID(ctx, userID, zombie.ID)
	if got.Status != TaskStatusFailed || got.ErrorMessage == nil || *got.ErrorMessage != zombieMessage || got.FinishedAt == nil {
		t.Fatalf("僵尸应按「执行中断」失败: %+v", got)
	}
	keep, _ := repo.GetByID(ctx, userID, fresh.ID)
	if keep.Status != TaskStatusRunning {
		t.Fatalf("正常的运行中任务不得被动: %s", keep.Status)
	}
	// 迟到的结果写回不覆盖清理终态
	if written, err := repo.FinishTask(ctx, zombie.ID, &AgentTask{Status: TaskStatusCompleted}); err != nil || written {
		t.Fatalf("迟到写回应 0 行: %v %v", written, err)
	}
}
