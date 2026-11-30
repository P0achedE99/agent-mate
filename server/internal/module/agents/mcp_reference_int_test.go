package agents

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// MCP 服务器引用保护的真库回归：CountMcpReferences 走分页扫描，而
// UnreferenceMcp 是一条 starts_with 前缀匹配的 jsonb SQL——内存假仓储测不到
// SQL 语义（前缀匹配、jsonb_agg 重建数组、只动目标服务器）。与同包其他集成
// 测试同一开关：设置 AGENTMATE_TEST_PG_DSN_AGENTS 才执行。
//
//	AGENTMATE_TEST_PG_DSN_AGENTS='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_agents?sslmode=disable' \
//	  go test ./internal/module/agents -run RealMcpReference
func TestRealMcpReferenceCountAndUnreference(t *testing.T) {
	e := newIntEnv(t)
	ctx := context.Background()

	serverID := uuid.Must(uuid.NewV7()).String()
	otherServer := uuid.Must(uuid.NewV7()).String()
	toolRef := "custom:" + uuid.Must(uuid.NewV7()).String()

	mk := func(userID, name string, tools []string) string {
		// nil 切片会 marshal 成 null，撞数组的 CHECK 约束：统一成空数组
		if tools == nil {
			tools = []string{}
		}
		raw, _ := json.Marshal(tools)
		id := uuid.Must(uuid.NewV7()).String()
		if err := e.db.Exec(`INSERT INTO agents
			(id, user_id, name, enabled_tools, created_at, updated_at)
			VALUES (?, ?, ?, ?::jsonb, now(), now())`,
			id, userID, name, string(raw)).Error; err != nil {
			t.Fatalf("插智能体失败: %v", err)
		}
		return id
	}
	a1 := mk(intUserIDA, "甲", []string{"mcp:" + serverID + ":read_file", toolRef})
	a2 := mk(intUserIDA, "乙", []string{"mcp:" + serverID + ":旧工具名", "mcp:" + otherServer + ":read_file"})
	a3 := mk(intUserIDB, "丙", []string{"mcp:" + serverID + ":read_file"})
	a4 := mk(intUserIDA, "丁", nil)
	t.Cleanup(func() {
		for _, id := range []string{a1, a2, a3, a4} {
			_ = e.db.Exec(`DELETE FROM agents WHERE id = ?`, id).Error
		}
	})

	// ---- 统计：按服务器 ID 前缀，跨工具名 ----
	if n, err := e.svc.CountMcpReferences(ctx, intUserIDA, serverID); err != nil || n != 2 {
		t.Fatalf("userA 应有 2 个引用者: %d %v", n, err)
	}
	if n, _ := e.svc.CountMcpReferences(ctx, intUserIDB, serverID); n != 1 {
		t.Fatalf("userB 应有 1 个引用者")
	}
	if n, _ := e.svc.CountMcpReferences(ctx, intUserIDA, otherServer); n != 1 {
		t.Fatalf("另一台服务器的统计应独立")
	}

	// ---- 级联取消：一条 SQL 原子移除，只动目标前缀 ----
	removed, err := e.svc.UnreferenceMcp(ctx, intUserIDA, serverID)
	if err != nil || removed != 2 {
		t.Fatalf("应移除 2 个智能体的引用: %d %v", removed, err)
	}
	// 复查落库形状：必须先把 jsonb 列 Scan 成 JSON 文本再 Unmarshal。
	// 直接 Scan 进 []string（或 GORM 对切片目标逐行追加首列）会把整段
	// JSON 文本当成一个元素，测不到「级联取消后数组形状正确」这件事。
	readTools := func(id string) []string {
		var raw string
		if err := e.db.Raw(`SELECT enabled_tools FROM agents WHERE id = ?`, id).Row().Scan(&raw); err != nil {
			t.Fatalf("读回失败: %v", err)
		}
		var got []string
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("enabled_tools 反序列化失败: %v", err)
		}
		return got
	}
	assert := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s 的清单应为 %v，实际 %v", name, want, got)
		}
		m := map[string]int{}
		for _, s := range want {
			m[s]++
		}
		for _, s := range got {
			m[s]--
			if m[s] < 0 {
				t.Fatalf("%s 的清单应为 %v，实际 %v", name, want, got)
			}
		}
	}
	assert("甲", readTools(a1), toolRef)
	assert("乙", readTools(a2), "mcp:"+otherServer+":read_file")
	assert("丁", readTools(a4))
	// userB 的引用保留
	assert("丙", readTools(a3), "mcp:"+serverID+":read_file")
	// 统计归零
	if n, _ := e.svc.CountMcpReferences(ctx, intUserIDA, serverID); n != 0 {
		t.Fatalf("移除后 userA 统计应为 0: %d", n)
	}
}
