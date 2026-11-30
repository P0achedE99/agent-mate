package automation

// once_int_test.go：一次性触发（迁移 000054）在真实 PostgreSQL 上的调度
// 往返——ListDue 收录 once、AdvanceWithRun 在同一事务里建记录 + 清空
// next_run_at + 停用，第二次调度不再触发。环境变量与 setupIntDB 相同
// （一次性容器，不要占用开发库的 5433）。

import (
	"context"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

func TestRealOnceScheduleLifecycle(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	runAt := time.Now().UTC().Add(-30 * time.Second)
	a := intAutomation(userID, "once-"+idgen.NewID())
	a.Trigger = TriggerColumn{Type: TriggerOnce}
	a.RunAt = ptrTime(runAt)
	a.NextRunAt = ptrTime(runAt)
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("写入自动化失败: %v", err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, userID, a.ID) })
	now := time.Now().UTC()

	// ListDue 收录 once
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
		t.Fatal("到期的 once 自动化应被 ListDue 取到")
	}

	// 推进：同一事务里建 queued 记录、清空 next_run_at、停用
	run := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
		Status: RunStatusQueued, TriggerType: RunTriggerSchedule, CreatedAt: now}
	advanced, err := repo.AdvanceWithRun(ctx, a, run, nil)
	if err != nil || !advanced {
		t.Fatalf("推进失败: %v %v", advanced, err)
	}
	reloaded, err := repo.GetByID(ctx, userID, a.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("回读失败: %v", err)
	}
	if reloaded.Enabled {
		t.Fatal("once 触发后应自动停用")
	}
	if reloaded.NextRunAt != nil {
		t.Fatalf("next_run_at 应清空: %v", reloaded.NextRunAt)
	}
	if reloaded.RunAt == nil || !reloaded.RunAt.Equal(runAt.Truncate(time.Microsecond)) {
		t.Fatalf("run_at 应保留: %v", reloaded.RunAt)
	}
	stored, err := repo.GetRun(ctx, run.ID)
	if err != nil || stored == nil || stored.Status != RunStatusQueued {
		t.Fatalf("运行记录应已落库: %v %v", stored, err)
	}

	// 第二轮：已停用（enabled=false），ListDue 不再取到、CAS 推进 0 行
	due, err = repo.ListDue(ctx, now, 100)
	if err != nil {
		t.Fatalf("二轮查询失败: %v", err)
	}
	for i := range due {
		if due[i].ID == a.ID {
			t.Fatal("停用后不应再被调度扫描到")
		}
	}
	again := &AutomationRun{ID: idgen.NewID(), AutomationID: a.ID, UserID: userID,
		Status: RunStatusQueued, TriggerType: RunTriggerSchedule, CreatedAt: now}
	advanced, err = repo.AdvanceWithRun(ctx, reloaded, again, nil)
	if err != nil || advanced {
		t.Fatalf("停用后推进应 0 行: %v %v", advanced, err)
	}
}
