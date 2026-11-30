package agents

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// memory_scope_migrate_test.go：审查修复项的复现用例——记忆范围从 isolated
// 切到 global 时迁移独立池（经窄接口 MemoryPoolMigrator，由记忆模块实现）：
//   - isolated → global：触发迁移（参数是本人与该智能体）；
//   - global → isolated：不迁移（全局池是共享的，别人的记忆不搬）；
//   - 网关报错只记日志，不阻断范围切换；
//   - 未接线（nil）：不迁移也不报错（等每日整理兜底）。

type fakePoolMigrator struct {
	calls   int
	userID  string
	agentID string
	err     error
}

func (f *fakePoolMigrator) MigrateIsolatedPoolToGlobal(_ context.Context, userID, agentID string) (int64, error) {
	f.calls++
	f.userID, f.agentID = userID, agentID
	if f.err != nil {
		return 0, f.err
	}
	return 3, nil
}

func TestMemoryScopeSwitchMigratesPool(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv()
	user := idgen.NewID()
	mig := &fakePoolMigrator{}
	env.svc.SetMemoryPoolMigrator(mig)

	a, err := env.svc.Create(ctx, user, CreateRequest{Name: "独立", MemoryScope: MemoryScopeIsolated})
	if err != nil {
		t.Fatal(err)
	}
	if mig.calls != 0 {
		t.Fatalf("创建不得触发迁移: %d", mig.calls)
	}

	// isolated → global：迁移被调用
	if _, err := env.svc.Update(ctx, user, a.ID, UpdateRequest{MemoryScope: ptrScope(MemoryScopeGlobal)}); err != nil {
		t.Fatalf("切 global 失败: %v", err)
	}
	if mig.calls != 1 || mig.userID != user || mig.agentID != a.ID {
		t.Fatalf("切 global 应触发一次迁移（user/agent 对准）: %+v", mig)
	}

	// global → isolated：不迁移
	if _, err := env.svc.Update(ctx, user, a.ID, UpdateRequest{MemoryScope: ptrScope(MemoryScopeIsolated)}); err != nil {
		t.Fatal(err)
	}
	if mig.calls != 1 {
		t.Fatalf("global → isolated 不得迁移: %d", mig.calls)
	}

	// 与范围无关的更新：不触发迁移
	if _, err := env.svc.Update(ctx, user, a.ID, UpdateRequest{Description: strScopePtr("改描述")}); err != nil {
		t.Fatal(err)
	}
	if mig.calls != 1 {
		t.Fatalf("无关更新不得触发迁移: %d", mig.calls)
	}
}

func TestMemoryScopeMigrateFailureNotBlocking(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv()
	user := idgen.NewID()
	mig := &fakePoolMigrator{err: context.DeadlineExceeded}
	env.svc.SetMemoryPoolMigrator(mig)

	a, err := env.svc.Create(ctx, user, CreateRequest{Name: "独立", MemoryScope: MemoryScopeIsolated})
	if err != nil {
		t.Fatal(err)
	}
	// 迁移失败：范围切换本身照常生效（残留由每日整理兜底）
	dto, err := env.svc.Update(ctx, user, a.ID, UpdateRequest{MemoryScope: ptrScope(MemoryScopeGlobal)})
	if err != nil {
		t.Fatalf("迁移失败不得阻断范围切换: %v", err)
	}
	if dto.MemoryScope != MemoryScopeGlobal {
		t.Fatalf("范围应已切到 global: %q", dto.MemoryScope)
	}
	// 未接线（nil）：同样不报错
	env2 := newTestEnv()
	a2, err := env2.svc.Create(ctx, user, CreateRequest{Name: "独立2", MemoryScope: MemoryScopeIsolated})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env2.svc.Update(ctx, user, a2.ID, UpdateRequest{MemoryScope: ptrScope(MemoryScopeGlobal)}); err != nil {
		t.Fatalf("未接线时切换不得报错: %v", err)
	}
}

func ptrScope(s string) *string { return &s }

func strScopePtr(s string) *string { return &s }
