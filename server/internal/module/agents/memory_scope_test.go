package agents

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// TestMemoryScopeCRUDAndCloneExportImport 验证智能体 memory_scope 的默认值、
// 枚举校验、修改、内置固定值与克隆/导入导出透传。
func TestMemoryScopeCRUDAndCloneExportImport(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv()
	svc := env.svc
	testUserA := idgen.NewID()

	// 1) 新建省略 memory_scope 时默认为 global
	gAgent, err := svc.Create(ctx, testUserA, CreateRequest{Name: "全局智能体"})
	if err != nil {
		t.Fatalf("新建全局智能体失败: %v", err)
	}
	if gAgent.MemoryScope != MemoryScopeGlobal {
		t.Fatalf("缺省 memory_scope 应为 global，got %q", gAgent.MemoryScope)
	}

	// 2) 新建指定 isolated 成功
	isoAgent, err := svc.Create(ctx, testUserA, CreateRequest{
		Name:        "独立记忆智能体",
		MemoryScope: MemoryScopeIsolated,
	})
	if err != nil {
		t.Fatalf("新建独立记忆智能体失败: %v", err)
	}
	if isoAgent.MemoryScope != MemoryScopeIsolated {
		t.Fatalf("memory_scope 应为 isolated，got %q", isoAgent.MemoryScope)
	}

	// 3) 非法枚举拒绝（422/11400）
	if _, err := svc.Create(ctx, testUserA, CreateRequest{Name: "非法", MemoryScope: "shared"}); err == nil {
		t.Fatal("非法 memory_scope 应被拒绝")
	} else if errs.From(err).Code != 11400 {
		t.Fatalf("错误码应为 11400，got %d", errs.From(err).Code)
	}

	// 4) 修改 memory_scope（global -> isolated -> global），非法值拒绝
	iso := MemoryScopeIsolated
	updated, err := svc.Update(ctx, testUserA, gAgent.ID, UpdateRequest{MemoryScope: &iso})
	if err != nil || updated.MemoryScope != MemoryScopeIsolated {
		t.Fatalf("修改为 isolated 失败: err=%v scope=%q", err, updated.MemoryScope)
	}
	bad := "private"
	if _, err := svc.Update(ctx, testUserA, gAgent.ID, UpdateRequest{MemoryScope: &bad}); err == nil {
		t.Fatal("修改为非法 memory_scope 应被拒绝")
	}

	// 5) 内置智能体恒为 global
	builtin, err := svc.GetDTO(ctx, testUserA, BuiltinGeneralID)
	if err != nil || builtin.MemoryScope != MemoryScopeGlobal {
		t.Fatalf("内置智能体 memory_scope 应恒为 global，err=%v scope=%q", err, builtin.MemoryScope)
	}

	// 6) 克隆与导入导出保留 memory_scope；旧导出文档缺省为 global
	cloned, err := svc.Clone(ctx, testUserA, isoAgent.ID, CloneRequest{Name: "独立副本"})
	if err != nil || cloned.MemoryScope != MemoryScopeIsolated {
		t.Fatalf("克隆应保留 isolated，err=%v scope=%q", err, cloned.MemoryScope)
	}
	doc, err := svc.Export(ctx, testUserA, isoAgent.ID)
	if err != nil || doc.Agent.MemoryScope != MemoryScopeIsolated {
		t.Fatalf("导出应带上 isolated，err=%v scope=%q", err, doc.Agent.MemoryScope)
	}
	imported, err := svc.Import(ctx, testUserA, doc)
	if err != nil || imported.MemoryScope != MemoryScopeIsolated {
		t.Fatalf("导入应保留 isolated，err=%v scope=%q", err, imported.MemoryScope)
	}
	doc.Agent.MemoryScope = ""
	importedDefault, err := svc.Import(ctx, testUserA, doc)
	if err != nil || importedDefault.MemoryScope != MemoryScopeGlobal {
		t.Fatalf("旧导出文档缺省 memory_scope 应导入为 global，err=%v scope=%q", err, importedDefault.MemoryScope)
	}
}
