package agents

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// 摘要接口（Brief，跨模块供会话模块取 AgentBrief）的真库回归：SQL 查询
// 是否把 theme_color 列原样带出，只有真库能验证。与同包其他集成测试同一
// 开关：设置 AGENTMATE_TEST_PG_DSN_AGENTS 才执行。
//
//	AGENTMATE_TEST_PG_DSN_AGENTS='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_agents?sslmode=disable' \
//	  go test ./internal/module/agents -run RealBriefThemeColor
func TestRealBriefThemeColor(t *testing.T) {
	e := newIntEnv(t)
	ctx := context.Background()

	id := uuid.Must(uuid.NewV7()).String()
	mustExec(t, e.db, `INSERT INTO agents
		(id, user_id, name, theme_color, created_at, updated_at)
		VALUES (?, ?, ?, ?, now(), now())`, id, intUserIDA, "真库主色", "#fdd450")
	t.Cleanup(func() {
		mustExec(t, e.db, `DELETE FROM agents WHERE id = ?`, id)
	})

	brief, err := e.svc.Brief(ctx, id)
	if err != nil {
		t.Fatalf("真库 Brief 失败: %v", err)
	}
	if brief.ID != id || brief.ThemeColor == nil || *brief.ThemeColor != "#fdd450" {
		t.Fatalf("摘要的 theme_color 应为 #fdd450，得到 %v", brief.ThemeColor)
	}

	// 清头像时服务端会把 theme_color 置空（000062 口径）：置空后摘要为 null
	mustExec(t, e.db, `UPDATE agents SET theme_color = NULL WHERE id = ?`, id)
	brief, err = e.svc.Brief(ctx, id)
	if err != nil {
		t.Fatalf("置空后的 Brief 失败: %v", err)
	}
	if brief.ThemeColor != nil {
		t.Fatalf("置空后摘要的 theme_color 应为 null，得到 %v", *brief.ThemeColor)
	}
}
