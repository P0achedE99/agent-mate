package providers

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

// 集成测试：删除渠道的引用保护，走真实 PostgreSQL
// （AGENTMATE_TEST_PG_DSN_PROVIDERS，model_config->>'provider_id' 查询）。

// agentUsageAdapter 是注册文件 agentUsageGateway 的测试内复制品：
// 把智能体模块的 service 适配成本模块的 AgentUsage 窄接口。
type agentUsageAdapter struct{ inner *agents.Service }

func (a agentUsageAdapter) CountByProvider(ctx context.Context, userID, providerID string) (int64, error) {
	return a.inner.CountByProvider(ctx, userID, providerID)
}

// seedReferencingAgent 直接往 agents 表插一条模型配置引用指定渠道的智能体
// （跨模块不建外键，引用只存在于 model_config jsonb 里）。
func seedReferencingAgent(t *testing.T, db *gorm.DB, userID, providerID, name string) {
	t.Helper()
	mustExec(t, db,
		`INSERT INTO agents (id, user_id, name, description, system_prompt, model_config,
		   greeting, suggested_questions, enabled_tools, is_builtin, created_at, updated_at)
		 VALUES (gen_random_uuid(), ?, ?, '集成测试', '你是集成测试用的助手。',
		   jsonb_build_object('provider_id', ?::text, 'model_id', 'glm-test',
		     'temperature', 0.7, 'top_p', 1, 'max_output_tokens', 4096),
		   '', '[]'::jsonb, '[]'::jsonb, false, now(), now())`,
		userID, name, providerID)
}

func TestRealDeleteProviderReferenced(t *testing.T) {
	e := newIntEnv(t)
	ctx := context.Background()

	// 本用例会往 providers 测试库的 agents 表插数据（其他用例不涉及），
	// 结束时清掉，不留垃圾行（cleanup 里不能用 Fatalf，用 Errorf）
	cleanAgents := func() {
		if err := e.db.Exec(`DELETE FROM agents WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB).Error; err != nil {
			t.Errorf("清理 agents 测试数据失败: %v", err)
		}
	}
	cleanAgents()
	t.Cleanup(cleanAgents)

	// 建渠道并让两条自建智能体的模型配置引用它
	var providerID string
	t.Run("被引用时 409", func(t *testing.T) {
		dto, err := e.svc.Create(ctx, intUserIDA, sampleCreate("被引用渠道"))
		if err != nil {
			t.Fatalf("建渠道失败: %v", err)
		}
		providerID = dto.ID
		seedReferencingAgent(t, e.db, intUserIDA, providerID, "引用智能体一")
		seedReferencingAgent(t, e.db, intUserIDA, providerID, "引用智能体二")
		// 其他用户引用同名渠道 ID 的智能体不计入（归属过滤）
		seedReferencingAgent(t, e.db, intUserIDB, providerID, "别人的引用")

		// 注入智能体引用统计（与注册文件同一适配方式）
		e.svc.SetAgentUsage(agentUsageAdapter{inner: agents.NewService(agents.NewRepo(e.db), nil, nil, zerolog.Nop())})

		gin.SetMode(gin.TestMode)
		r := gin.New()
		h := NewHandler(e.svc, stubVerifier{userID: intUserIDA}, zerolog.Nop())
		if err := h.Mount(r.Group("/api/v1")); err != nil {
			t.Fatal(err)
		}
		code, env := doJSON(t, r, http.MethodDelete, "/api/v1/providers/"+providerID, nil)
		if code != http.StatusConflict {
			t.Fatalf("被引用删除应 409，得到 %d: %v", code, env)
		}
		if c, _ := env["code"].(float64); int(c) != 11206 {
			t.Fatalf("业务码应 11206: %v", env)
		}
		if msg, _ := env["message"].(string); !strings.Contains(msg, "2 个智能体") {
			t.Fatalf("提示应含引用数: %q", msg)
		}
		data, ok := env["data"].(map[string]any)
		if !ok {
			t.Fatalf("409 的 data 应是对象: %v", env)
		}
		if n, _ := data["agent_count"].(float64); n != 2 {
			t.Fatalf("agent_count 应为 2，得到 %v", data["agent_count"])
		}
		var cn int64
		e.db.Raw(`SELECT COUNT(*) FROM providers WHERE id = ?`, providerID).Scan(&cn)
		if cn != 1 {
			t.Fatal("被引用的渠道不应被删除")
		}
	})

	t.Run("改掉引用后可删除", func(t *testing.T) {
		mustExec(t, e.db,
			`UPDATE agents SET model_config = jsonb_set(model_config, '{provider_id}', '""') WHERE user_id = ? AND name LIKE '引用智能体%'`,
			intUserIDA)
		gin.SetMode(gin.TestMode)
		r := gin.New()
		h := NewHandler(e.svc, stubVerifier{userID: intUserIDA}, zerolog.Nop())
		if err := h.Mount(r.Group("/api/v1")); err != nil {
			t.Fatal(err)
		}
		code, env := doJSON(t, r, http.MethodDelete, "/api/v1/providers/"+providerID, nil)
		if code != http.StatusOK {
			t.Fatalf("引用清空后删除应 200，得到 %d: %v", code, env)
		}
		var cn int64
		e.db.Raw(`SELECT COUNT(*) FROM providers WHERE id = ?`, providerID).Scan(&cn)
		if cn != 0 {
			t.Fatal("渠道应已删除")
		}
	})
}

// 编译期防呆：与注册文件一致的校验器形状（占位，保持与既有文件风格一致）。
var _ authmw.TokenVerifier = stubVerifier{}
