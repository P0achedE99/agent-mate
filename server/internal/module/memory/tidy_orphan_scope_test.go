package memory

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// tidy_orphan_scope_test.go：审查修复项的复现用例——
//   - 记忆范围 isolated → global 切换（经窄接口 MigrateIsolatedPoolToGlobal，
//     agents 模块调用）：内容哈希在全局池已存在的跳过，其余迁入并清空独立池；
//   - 每日整理的孤儿兜底：只有「智能体仍是本人自建且 isolated」的池保留；
//     切成 global 后残留的独立池先补迁移再清掉；已删 / 内置智能体的池照旧
//     直接清除。

func seedPoolMemory(t *testing.T, st *fakeStore, userID string, agentID *string, content string) {
	t.Helper()
	m := &Memory{
		ID: idgen.NewID(), UserID: userID, AgentID: agentID,
		Type: TypePreference, Content: content, ContentHash: ContentHash(content),
		Status: StatusActive, Importance: 0.5, Confidence: 0.8, MentionCount: 1,
	}
	if err := st.Create(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateIsolatedPoolToGlobal(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	user := idgen.NewID()
	agent := idgen.NewID()
	aid := agent

	// 独立池两条：一条与全局池重复，一条独有
	seedPoolMemory(t, st, user, &aid, "喜欢清淡饮食")
	seedPoolMemory(t, st, user, &aid, "每周三夜跑")
	seedPoolMemory(t, st, user, nil, "喜欢清淡饮食")

	moved, err := svc.MigrateIsolatedPoolToGlobal(context.Background(), user, agent)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if moved != 1 {
		t.Fatalf("应只迁入独有的一条: %d", moved)
	}
	// 独立池清空；全局池两条（原有一条 + 迁入的一条）
	for _, m := range st.memories {
		if m.AgentID != nil && *m.AgentID == agent {
			t.Fatalf("独立池应已清空，仍有 %+v", m.Content)
		}
	}
	globals := 0
	for _, m := range st.memories {
		if m.AgentID == nil {
			globals++
		}
	}
	if globals != 2 {
		t.Fatalf("全局池应两条: %d", globals)
	}
}

func TestDailyTidyCleansOrphansBeyondDeletedAgents(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	ag := newFakeAgents()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	svc.SetAgentGateway(ag)
	user := idgen.NewID()

	// 三类池：
	//   isolated 仍在 → 保留
	//   已切成 global（切换迁移失败残留）→ 兜底迁移后清掉
	//   已删智能体 → 直接清掉
	keep := idgen.NewID()
	switched := idgen.NewID()
	deleted := idgen.NewID()
	seedPoolMemory(t, st, user, &keep, "保留池的记忆")
	seedPoolMemory(t, st, user, &switched, "切全局残留的记忆")
	seedPoolMemory(t, st, user, &deleted, "已删智能体的记忆")
	ag.addCustom(user, keep, MemoryScopeIsolated)
	ag.addCustom(user, switched, MemoryScopeGlobal)
	// deleted 未登记 → GetAgent 返回 (nil, nil)

	svc.cleanOrphanedAgentPools(ctx)

	kept, switchedGone, deletedGone := false, true, true
	for _, m := range st.memories {
		if m.AgentID == nil {
			continue
		}
		switch *m.AgentID {
		case keep:
			kept = true // 仍在用的 isolated 池保留
		case switched:
			switchedGone = false
		case deleted:
			deletedGone = false
		}
	}
	if !kept {
		t.Fatal("仍在用的 isolated 池不得清理")
	}
	if !switchedGone {
		t.Fatal("切全局后的残留池应被清理")
	}
	if !deletedGone {
		t.Fatal("已删智能体的池应被清理")
	}
	// 残留池的记忆应已迁入全局池；已删智能体的记忆不迁（全局池只有 1 条）
	globals := 0
	for _, m := range st.memories {
		if m.AgentID == nil {
			globals++
		}
	}
	if globals != 1 {
		t.Fatalf("全局池应只有迁入的 1 条: %d", globals)
	}
}
