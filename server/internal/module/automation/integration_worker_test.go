package automation

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// integration_worker_test.go：Worker 侧（调度器与消费者）在真实 PostgreSQL
// 上的语义用例——条件更新的幂等、事务推进、历史修剪这些内存假仓储测不到
// 的 SQL 行为。环境变量与 setupIntDB 相同（AGENTMATE_TEST_PG_DSN，一次性
// 容器，不要占用开发库的 5433）；不连任何外部服务（运行器/事件用假实现）。
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55432/agentmate_t8_auto?sslmode=disable' \
//	  go test ./internal/module/automation -run TestRealWorker
func TestRealWorkerRepoSemantics(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	a := intAutomation(userID, "worker-"+idgen.NewID())
	a.NextRunAt = ptrTime(time.Now().UTC().Add(-time.Minute))
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("写入自动化失败: %v", err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, userID, a.ID) })
	now := time.Now().UTC()

	// ListDue：到期的定时自动化被取到
	due, err := repo.ListDue(ctx, now, 100)
	if err != nil {
		t.Fatalf("查询到期失败: %v", err)
	}
	found := false
	for i := range due {
		if due[i].ID == a.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("到期的自动化应被 ListDue 取到")
	}

	// AdvanceWithRun：运行记录与推进在同一事务里落库
	run := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
		Status: RunStatusQueued, TriggerType: RunTriggerSchedule, CreatedAt: now}
	next := now.Add(time.Hour)
	advanced, err := repo.AdvanceWithRun(ctx, a, run, &next)
	if err != nil || !advanced {
		t.Fatalf("事务推进失败: %v %v", advanced, err)
	}
	stored, err := repo.GetRun(ctx, run.ID)
	if err != nil || stored == nil || stored.Status != RunStatusQueued {
		t.Fatalf("运行记录应已落库: %v %v", stored, err)
	}
	reloaded, err := repo.GetByID(ctx, userID, a.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("回读自动化失败: %v", err)
	}
	if reloaded.NextRunAt == nil || !reloaded.NextRunAt.Equal(next.Truncate(time.Microsecond)) {
		t.Fatalf("next_run_at 应推进到 %v，得到 %v", next, reloaded.NextRunAt)
	}
	if reloaded.LastRunAt == nil {
		t.Fatal("last_run_at 应被刷新")
	}

	// ClaimRun：重复认领只有第一次成功
	ok1, err := repo.ClaimRun(ctx, run.ID, userID, now, maxConcurrentRuns)
	if err != nil || !ok1 {
		t.Fatalf("首次认领应成功: %v %v", ok1, err)
	}
	ok2, err := repo.ClaimRun(ctx, run.ID, userID, now, maxConcurrentRuns)
	if err != nil || ok2 {
		t.Fatalf("重复认领应失败（幂等）: %v %v", ok2, err)
	}
	stored, _ = repo.GetRun(ctx, run.ID)
	if stored.Status != RunStatusRunning || stored.StartedAt == nil {
		t.Fatalf("认领后应为 running 且带 started_at: %+v", stored)
	}

	// FinishRun：条件写回 + 幂等
	finish := &AutomationRun{Status: RunStatusSuccess, Output: strPtr("第一份输出"),
		FinishedAt: &now}
	written, err := repo.FinishRun(ctx, run.ID, finish)
	if err != nil || !written {
		t.Fatalf("写回结果失败: %v %v", written, err)
	}
	stored, _ = repo.GetRun(ctx, run.ID)
	if stored.Status != RunStatusSuccess || stored.Output == nil || *stored.Output != "第一份输出" {
		t.Fatalf("结果应写回: %+v", stored)
	}
	late := &AutomationRun{Status: RunStatusFailed, Output: strPtr("迟到的覆盖")}
	written, err = repo.FinishRun(ctx, run.ID, late)
	if err != nil || written {
		t.Fatalf("迟到写回应为 0 行: %v %v", written, err)
	}
	stored, _ = repo.GetRun(ctx, run.ID)
	if stored.Status != RunStatusSuccess || *stored.Output != "第一份输出" {
		t.Fatal("非 running 状态的迟到写回不得覆盖终态")
	}

	// SaveActionResults：只在终态且未写过时生效
	results := ActionResults{{Type: ActionNotify, OK: true}}
	if err := repo.SaveActionResults(ctx, run.ID, results); err != nil {
		t.Fatalf("写回动作结果失败: %v", err)
	}
	second := ActionResults{{Type: ActionNotify, OK: false, Error: "迟到的第二份"}}
	if err := repo.SaveActionResults(ctx, run.ID, second); err != nil {
		t.Fatalf("第二次写回不应报错: %v", err)
	}
	stored, _ = repo.GetRun(ctx, run.ID)
	var got ActionResults
	if err := json.Unmarshal(stored.ActionResults, &got); err != nil {
		t.Fatalf("action_results 应是数组: %v (%s)", err, stored.ActionResults)
	}
	if len(got) != 1 || !got[0].OK {
		t.Fatalf("action_results 应保留第一份: %+v", got)
	}

	// CountScheduledRunsSince / CountRunningRuns
	n, err := repo.CountScheduledRunsSince(ctx, userID, now.Add(-time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("定时触发计数应为 1: %d %v", n, err)
	}
	running := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
		Status: RunStatusRunning, TriggerType: RunTriggerManual, CreatedAt: now}
	if err := repo.CreateRun(ctx, running); err != nil {
		t.Fatalf("写入运行记录失败: %v", err)
	}
	n, err = repo.CountRunningRuns(ctx, userID)
	if err != nil || n != 1 {
		t.Fatalf("running 计数应为 1: %d %v", n, err)
	}

	// ListQueuedRunsOlderThan / ListRunningRunsOlderThan
	older := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
		Status: RunStatusQueued, TriggerType: RunTriggerManual, CreatedAt: now.Add(-5 * time.Minute)}
	if err := repo.CreateRun(ctx, older); err != nil {
		t.Fatalf("写入滞留运行失败: %v", err)
	}
	staleQueued, err := repo.ListQueuedRunsOlderThan(ctx, now.Add(-2*time.Minute), 100)
	if err != nil {
		t.Fatalf("查询滞留运行失败: %v", err)
	}
	if len(staleQueued) != 1 || staleQueued[0].ID != older.ID {
		t.Fatalf("应只取到创建超 2 分钟的 queued 运行: %+v", staleQueued)
	}
	// running 记录直接按终态建，started_at 用列更新补上（模拟执行中途）
	if err := db.Exec(`UPDATE automation_runs SET started_at = ? WHERE id = ?`,
		now.Add(-15*time.Minute), running.ID).Error; err != nil {
		t.Fatalf("设置 started_at 失败: %v", err)
	}
	zombies, err := repo.ListRunningRunsOlderThan(ctx, now.Add(-10*time.Minute), 50)
	if err != nil {
		t.Fatalf("查询僵尸失败: %v", err)
	}
	if len(zombies) != 1 || zombies[0].ID != running.ID {
		t.Fatalf("应只取到 running 超过 10 分钟的记录: %+v", zombies)
	}

	// ReapRun：条件落终态 + 幂等
	reaped, err := repo.ReapRun(ctx, running.ID, reapedMessage, now)
	if err != nil || !reaped {
		t.Fatalf("僵尸清理应生效: %v %v", reaped, err)
	}
	reaped2, err := repo.ReapRun(ctx, running.ID, reapedMessage, now)
	if err != nil || reaped2 {
		t.Fatalf("重复清理应返回 false: %v %v", reaped2, err)
	}

	// TrimRuns：只保留最近 keep 条（按创建时间倒序）
	for i := 0; i < runHistoryKeep+5; i++ {
		r := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
			Status: RunStatusSuccess, TriggerType: RunTriggerSchedule,
			CreatedAt: now.Add(time.Duration(i) * time.Second)}
		if err := repo.CreateRun(ctx, r); err != nil {
			t.Fatalf("批量写入运行记录失败: %v", err)
		}
	}
	if _, err := repo.TrimRuns(ctx, a.ID, runHistoryKeep); err != nil {
		t.Fatalf("修剪运行记录失败: %v", err)
	}
	_, total, err := repo.ListRuns(ctx, userID, a.ID, 0, 1)
	if err != nil {
		t.Fatalf("统计运行记录失败: %v", err)
	}
	if total != int64(runHistoryKeep) {
		t.Fatalf("修剪后应保留 %d 条，得到 %d", runHistoryKeep, total)
	}
}

// TestRealScheduleConsumeEndToEnd 真库上的调度器 → 消费者全链路：到期扫描
// 入队并推进 → 用发布的消息驱动消费者 → 运行成功并写回全部字段。
func TestRealScheduleConsumeEndToEnd(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	a := intAutomation(userID, "e2e-"+idgen.NewID())
	a.NextRunAt = ptrTime(time.Now().UTC().Add(-30 * time.Second))
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("写入自动化失败: %v", err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, userID, a.ID) })

	pub := &fakePublisher{}
	svc := NewService(repo, testCodec, pub, zerolog.Nop())
	runner := &fakeRunner{out: RunOutput{
		ConversationID:     idgen.NewID(),
		AssistantMessageID: idgen.NewID(),
		Content:            "端到端输出",
		Usage:              json.RawMessage(`{"input_tokens":7,"output_tokens":9}`),
		Status:             RunOutcomeCompleted,
	}}
	svc.SetRunner(runner)
	events := &fakeEvents{}
	svc.SetEventPublisher(events)

	// 调度一轮：入队 + 推进 + 发布
	if err := svc.RunSchedulePass(ctx); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	if len(pub.bodies) != 1 {
		t.Fatalf("应发布一条运行消息，得到 %d", len(pub.bodies))
	}
	reloaded, _ := repo.GetByID(ctx, userID, a.ID)
	if reloaded.NextRunAt == nil || !reloaded.NextRunAt.After(time.Now().UTC()) {
		t.Fatalf("next_run_at 应被推进到将来，得到 %v", reloaded.NextRunAt)
	}

	// 用发布出的消息驱动消费者（真库 + 假运行器）
	if err := svc.HandleRunDelivery(ctx, pub.bodies[0]); err != nil {
		t.Fatalf("消费失败: %v", err)
	}
	var msg RunMessage
	if err := json.Unmarshal(pub.bodies[0], &msg); err != nil {
		t.Fatalf("消息应是合法 JSON: %v", err)
	}
	run, err := repo.GetRun(ctx, msg.RunID)
	if err != nil || run == nil {
		t.Fatalf("运行记录应存在: %v", err)
	}
	if run.Status != RunStatusSuccess || run.Output == nil || *run.Output != "端到端输出" {
		t.Fatalf("运行应成功且写回输出: %+v", run)
	}
	if run.FinishedAt == nil || run.DurationMs == nil {
		t.Fatal("结束时间与耗时应有值")
	}
	if len(run.ActionResults) == 0 {
		t.Fatal("动作结果应有值（notify 动作未接线记为失败，但有记录）")
	}
	if len(events.events) != 1 || !events.events[0].Done {
		t.Fatalf("应发一条成功事件: %+v", events.events)
	}
}

// TestRealWorkerAdvanceWithRunCAS 真库上的比较并交换推进：ListDue 之后用户
// 删除/停用了自动化或改了 cron 时，推进 0 行、不建运行记录。修复前是无
// 条件更新（留 queued 孤儿、旧 cron 覆盖新值）。
func TestRealWorkerAdvanceWithRunCAS(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()

	newAuto := func(name string, next time.Time) *Automation {
		a := intAutomation(idgen.NewID(), name)
		a.NextRunAt = ptrTime(next)
		if err := repo.Create(ctx, a); err != nil {
			t.Fatalf("写入自动化失败: %v", err)
		}
		return a
	}
	runFor := func(a *Automation) *AutomationRun {
		return &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: a.UserID,
			Status: RunStatusQueued, TriggerType: RunTriggerSchedule, CreatedAt: time.Now().UTC()}
	}

	// ---- 匹配：推进 + 建记录 ----
	a1 := newAuto("cas-ok-"+idgen.NewID(), time.Now().UTC().Add(-time.Minute))
	run1 := runFor(a1)
	advanced, err := repo.AdvanceWithRun(ctx, a1, run1, ptrTime(time.Now().UTC().Add(time.Hour)))
	if err != nil || !advanced {
		t.Fatalf("条件匹配应推进成功: %v %v", advanced, err)
	}
	if got, _ := repo.GetRun(ctx, run1.ID); got == nil {
		t.Fatal("推进成功应建运行记录")
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, a1.UserID, a1.ID) })

	// ---- 删除后：0 行，不建记录 ----
	a2 := newAuto("cas-del-"+idgen.NewID(), time.Now().UTC().Add(-time.Minute))
	if _, err := repo.DeleteCascade(ctx, a2.UserID, a2.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	advanced, err = repo.AdvanceWithRun(ctx, a2, runFor(a2), ptrTime(time.Now().UTC().Add(time.Hour)))
	if err != nil || advanced {
		t.Fatalf("删除后推进应 0 行: %v %v", advanced, err)
	}

	// ---- 停用后：0 行 ----
	a3 := newAuto("cas-dis-"+idgen.NewID(), time.Now().UTC().Add(-time.Minute))
	if err := db.Model(&Automation{}).Where("id = ?", a3.ID).Update("enabled", false).Error; err != nil {
		t.Fatalf("停用失败: %v", err)
	}
	advanced, err = repo.AdvanceWithRun(ctx, a3, runFor(a3), ptrTime(time.Now().UTC().Add(time.Hour)))
	if err != nil || advanced {
		t.Fatalf("停用后推进应 0 行: %v %v", advanced, err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM automations WHERE id = ?`, a3.ID).Error })

	// ---- 改期后（next_run_at 已被用户改新）：0 行，旧 cron 不覆盖新值 ----
	a4 := newAuto("cas-cron-"+idgen.NewID(), time.Now().UTC().Add(-time.Minute))
	userNew := time.Now().UTC().Add(48 * time.Hour)
	if err := repo.UpdateNextRunAt(ctx, a4.ID, &userNew); err != nil {
		t.Fatalf("模拟用户改 cron 失败: %v", err)
	}
	advanced, err = repo.AdvanceWithRun(ctx, a4, runFor(a4), ptrTime(time.Now().UTC().Add(time.Hour)))
	if err != nil || advanced {
		t.Fatalf("改期后推进应 0 行: %v %v", advanced, err)
	}
	reloaded, _ := repo.GetByID(ctx, a4.UserID, a4.ID)
	if reloaded.NextRunAt == nil || !reloaded.NextRunAt.Equal(userNew.Truncate(time.Microsecond)) {
		t.Fatalf("用户新改的 next_run_at 不得被覆盖: %v", reloaded.NextRunAt)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, a4.UserID, a4.ID) })
}

// TestRealWorkerConcurrentClaimRespectsLimit 真库上的并发认领：advisory
// lock 把同一用户的认领串行化，同时运行上限在竞态下也不被突破。修复前
// 预检与认领之间有竞态窗口，两个并发认领会同时通过。
func TestRealWorkerConcurrentClaimRespectsLimit(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	a := intAutomation(userID, "claim-"+idgen.NewID())
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("写入自动化失败: %v", err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, userID, a.ID) })

	newRun := func(status string) *AutomationRun {
		r := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
			Status: status, TriggerType: RunTriggerSchedule, CreatedAt: time.Now().UTC()}
		if err := repo.CreateRun(ctx, r); err != nil {
			t.Fatalf("写入运行记录失败: %v", err)
		}
		return r
	}

	// 场景一：已有 maxConcurrentRuns 条 running，两个并发认领都必须失败
	running1 := newRun(RunStatusRunning)
	running2 := newRun(RunStatusRunning)
	q1 := newRun(RunStatusQueued)
	q2 := newRun(RunStatusQueued)
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]bool, 2)
	for i, runID := range []string{q1.ID, q2.ID} {
		wg.Add(1)
		go func(slot int, id string) {
			defer wg.Done()
			<-start
			ok, err := repo.ClaimRun(ctx, id, userID, time.Now().UTC(), maxConcurrentRuns)
			if err != nil {
				t.Errorf("并发认领出错: %v", err)
			}
			results[slot] = ok
		}(i, runID)
	}
	close(start)
	wg.Wait()
	if results[0] || results[1] {
		t.Fatalf("已有 2 条 running 时并发认领不得越限: %v", results)
	}

	// 场景二：清掉一条 running 后，两个并发认领恰好成功一个
	if _, err := repo.ReapRun(ctx, running2.ID, reapedMessage, time.Now().UTC()); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	results = []bool{false, false}
	start = make(chan struct{})
	wg = sync.WaitGroup{}
	for i, runID := range []string{q1.ID, q2.ID} {
		wg.Add(1)
		go func(slot int, id string) {
			defer wg.Done()
			<-start
			ok, err := repo.ClaimRun(ctx, id, userID, time.Now().UTC(), maxConcurrentRuns)
			if err != nil {
				t.Errorf("并发认领出错: %v", err)
			}
			results[slot] = ok
		}(i, runID)
	}
	close(start)
	wg.Wait()
	if results[0] == results[1] {
		t.Fatalf("最后一个名额的并发认领应恰好成功一个: %v", results)
	}
	_ = running1
}

// TestRealWorkerSkippedNotInDailyLimit skipped 记录不计入每日上限：真库
// 的计数过滤 status <> 'skipped'。修复前 skipped 一并计入。
func TestRealWorkerSkippedNotInDailyLimit(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	a := intAutomation(userID, "skip-"+idgen.NewID())
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("写入自动化失败: %v", err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, userID, a.ID) })
	now := time.Now().UTC()
	for i := 0; i < dailyScheduledLimit; i++ {
		r := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
			Status: RunStatusSkipped, TriggerType: RunTriggerSchedule,
			CreatedAt: now.Add(-time.Minute)}
		if err := repo.CreateRun(ctx, r); err != nil {
			t.Fatalf("写入 skipped 记录失败: %v", err)
		}
	}
	n, err := repo.CountScheduledRunsSince(ctx, userID, now.Add(-time.Hour))
	if err != nil || n != 0 {
		t.Fatalf("skipped 不应计入每日上限: %d %v", n, err)
	}
	executed := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
		Status: RunStatusSuccess, TriggerType: RunTriggerSchedule, CreatedAt: now}
	if err := repo.CreateRun(ctx, executed); err != nil {
		t.Fatalf("写入执行记录失败: %v", err)
	}
	n, err = repo.CountScheduledRunsSince(ctx, userID, now.Add(-time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("已执行的应计入: %d %v", n, err)
	}
}

// TestRealWorkerTrimRunsReturnsTrimmed TrimRuns 返回被删的行（带会话 ID），
// 供调用方把无头会话一并删掉。
func TestRealWorkerTrimRunsReturnsTrimmed(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	a := intAutomation(userID, "trim-"+idgen.NewID())
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("写入自动化失败: %v", err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, userID, a.ID) })
	now := time.Now().UTC()
	oldConv := idgen.NewID()
	for i := 0; i < 5; i++ {
		r := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
			Status: RunStatusSuccess, TriggerType: RunTriggerSchedule,
			CreatedAt: now.Add(-time.Duration(10-i) * time.Minute)}
		if i == 0 { // 最老的一条：会被修剪
			r.ConversationID = &oldConv
		}
		if err := repo.CreateRun(ctx, r); err != nil {
			t.Fatalf("写入运行记录失败: %v", err)
		}
	}
	trimmed, err := repo.TrimRuns(ctx, a.ID, 4)
	if err != nil {
		t.Fatalf("修剪失败: %v", err)
	}
	if len(trimmed) != 1 || trimmed[0].ConversationID == nil || *trimmed[0].ConversationID != oldConv {
		t.Fatalf("应返回被修剪的行且带会话 ID: %+v", trimmed)
	}
}
