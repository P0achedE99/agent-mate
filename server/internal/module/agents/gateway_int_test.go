package agents

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// 汇合接线（接线点 3/4）的真库回归：挂载与引用的统计/移除都写在 jsonb 列上，
// 内存假仓储测不到 SQL 语义（@> 包含判断、jsonb_agg 重建数组）。与同包其他
// 集成测试同一开关：设置 AGENTMATE_TEST_PG_DSN_AGENTS 才执行。
//
//	AGENTMATE_TEST_PG_DSN_AGENTS='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_agents?sslmode=disable' \
//	  go test ./internal/module/agents -run RealGateways
func TestRealKBMountAndToolRefGateways(t *testing.T) {
	e := newIntEnv(t)
	ctx := context.Background()

	// 造数据：userA 两个智能体挂了 kb1（其中一个还挂 kb2），userB 一个挂 kb1；
	// enabled_tools 同理布置。共享知识库场景下挂载者可跨用户。
	kb1, kb2 := uuid.Must(uuid.NewV7()).String(), uuid.Must(uuid.NewV7()).String()
	toolRef := "custom:" + uuid.Must(uuid.NewV7()).String()

	mk := func(userID, name string, kbs, tools []string) string {
		// nil 切片会 marshal 成 null，撞数组的 CHECK 约束：统一成空数组
		if kbs == nil {
			kbs = []string{}
		}
		if tools == nil {
			tools = []string{}
		}
		raw, _ := json.Marshal(kbs)
		toolsRaw, _ := json.Marshal(tools)
		id := uuid.Must(uuid.NewV7()).String()
		if err := e.db.Exec(`INSERT INTO agents
			(id, user_id, name, knowledge_base_ids, enabled_tools, created_at, updated_at)
			VALUES (?, ?, ?, ?::jsonb, ?::jsonb, now(), now())`,
			id, userID, name, string(raw), string(toolsRaw)).Error; err != nil {
			t.Fatalf("插智能体失败: %v", err)
		}
		return id
	}
	a1 := mk(intUserIDA, "甲", []string{kb1, kb2}, []string{"calculator", toolRef})
	a2 := mk(intUserIDA, "乙", []string{kb1}, []string{toolRef})
	a3 := mk(intUserIDB, "丙", []string{kb1}, nil)
	t.Cleanup(func() {
		for _, id := range []string{a1, a2, a3} {
			_ = e.db.Exec(`DELETE FROM agents WHERE id = ?`, id).Error
		}
	})

	// ---- 挂载统计：跨用户计数 ----
	n, err := e.svc.CountMountingAgents(ctx, kb1)
	if err != nil || n != 3 {
		t.Fatalf("kb1 应有 3 个挂载者（跨用户）: %d %v", n, err)
	}
	if n, _ := e.svc.CountMountingAgents(ctx, kb2); n != 1 {
		t.Fatalf("kb2 应有 1 个挂载者")
	}
	// 不存在的库计数为 0
	if n, _ := e.svc.CountMountingAgents(ctx, uuid.Must(uuid.NewV7()).String()); n != 0 {
		t.Fatalf("不存在的库应为 0 个挂载者")
	}

	// ---- 工具引用统计：按用户隔离 ----
	if n, err := e.svc.CountToolReferences(ctx, intUserIDA, toolRef); err != nil || n != 2 {
		t.Fatalf("userA 应有 2 个引用者: %d %v", n, err)
	}
	if n, _ := e.svc.CountToolReferences(ctx, intUserIDB, toolRef); n != 0 {
		t.Fatalf("userB 应没有引用者")
	}

	// ---- 记忆开关排除集 ----
	if err := e.db.Exec(`UPDATE agents SET memory_enabled = FALSE WHERE id IN (?, ?)`, a1, a3).Error; err != nil {
		t.Fatal(err)
	}
	ids, err := e.svc.MemoryDisabledAgentIDs(ctx)
	if err != nil || len(ids) != 2 {
		t.Fatalf("应返回 2 个关闭记忆的智能体: %+v %v", ids, err)
	}

	// ---- 级联取消挂载：只移除目标库，其余挂载与 enabled_tools 不受影响 ----
	removed, err := e.svc.UnmountFromAgents(ctx, kb1)
	if err != nil || removed != 3 {
		t.Fatalf("应取消 3 个挂载: %d %v", removed, err)
	}
	var kbs1, tools1 string
	if err := e.db.Raw(`SELECT knowledge_base_ids::text, enabled_tools::text FROM agents WHERE id = ?`, a1).
		Row().Scan(&kbs1, &tools1); err != nil {
		t.Fatal(err)
	}
	var want []string
	_ = json.Unmarshal([]byte(kbs1), &want)
	if len(want) != 1 || want[0] != kb2 {
		t.Fatalf("甲应只剩 kb2: %s", kbs1)
	}
	var gotTools []string
	_ = json.Unmarshal([]byte(tools1), &gotTools)
	if len(gotTools) != 2 || gotTools[0] != "calculator" || gotTools[1] != toolRef {
		t.Fatalf("取消挂载不应动 enabled_tools: %s", tools1)
	}
	var kbs2 string
	if err := e.db.Raw(`SELECT knowledge_base_ids::text FROM agents WHERE id = ?`, a2).Row().Scan(&kbs2); err != nil {
		t.Fatal(err)
	}
	if kbs2 != "[]" {
		t.Fatalf("乙的挂载应清空: %s", kbs2)
	}

	// ---- 级联取消启用：只动该用户的清单 ----
	removed, err = e.svc.UnreferenceTool(ctx, intUserIDA, toolRef)
	if err != nil || removed != 2 {
		t.Fatalf("userA 应取消 2 个启用: %d %v", removed, err)
	}
	if err := e.db.Raw(`SELECT enabled_tools::text FROM agents WHERE id = ?`, a2).Row().Scan(&tools1); err != nil {
		t.Fatal(err)
	}
	if tools1 != "[]" {
		t.Fatalf("乙的启用清单应清空: %s", tools1)
	}

	// ---- 409 保护的 data.agent_count 口径 ----
	// 删除保护的业务判定（409 与 data）在知识库模块的
	// TestDeleteKBMountProtection 已覆盖，这里只验证计数来源仍然正确。
	if n, _ := e.svc.CountMountingAgents(ctx, kb2); n != 1 {
		t.Fatalf("kb2 应仍有 1 个挂载者（data.agent_count 的来源）")
	}
}
