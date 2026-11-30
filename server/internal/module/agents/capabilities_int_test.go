package agents

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// 能力配置与导入导出的集成测试：需要真实 PostgreSQL（跑全量迁移，含 000020）。
// 与同包其他集成测试同一开关：设置 AGENTMATE_TEST_PG_DSN_AGENTS 才执行。
//
//	AGENTMATE_TEST_PG_DSN_AGENTS='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_agents?sslmode=disable' \
//	  go test ./internal/module/agents -run RealCapabilities
func TestRealCapabilitiesExportImport(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)
	providerID := createChatProvider(t, e, intUserIDA, "能力渠道")

	// 新列的数据库默认值：裸 INSERT 不带这三列 → knowledge_base_ids='[]'、
	// memory_enabled=true、allow_subagent=false
	rawID := uuid.Must(uuid.NewV7()).String()
	mustExec(t, e.db,
		`INSERT INTO agents (id, user_id, name, created_at, updated_at) VALUES (?, ?, ?, now(), now())`,
		rawID, intUserIDA, "裸行默认值")
	var mem, sub bool
	var kbRaw string
	if err := e.db.Raw(`SELECT knowledge_base_ids::text, memory_enabled, allow_subagent FROM agents WHERE id = ?`, rawID).
		Row().Scan(&kbRaw, &mem, &sub); err != nil {
		t.Fatalf("读裸行失败: %v", err)
	}
	if kbRaw != "[]" || !mem || sub {
		t.Fatalf("新列默认值不对: kb=%s memory=%v sub=%v", kbRaw, mem, sub)
	}

	// jsonb 形状约束：knowledge_base_ids 只能是数组
	if err := e.db.Exec(`UPDATE agents SET knowledge_base_ids = '{"a":1}'::jsonb WHERE id = ?`, rawID).Error; err == nil {
		t.Fatal("knowledge_base_ids 写入对象应被数组约束拒绝")
	}

	// 契约主链路：创建带能力字段 → 详情回显 → 克隆复制 → 导出导入往返
	memoryOff, subOn := false, true
	payload := agentPayload("能力智能体", providerID)
	payload["memory_enabled"] = memoryOff
	payload["allow_subagent"] = subOn
	payload["knowledge_base_ids"] = []string{"01970000-0000-7000-8000-00000000b001"}

	// 知识库模块未接线：非空挂载 → 422/11410，说明尚未就绪
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/agents", payload)
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 11410 {
		t.Fatalf("未接线挂载应 422/11410: %d %v", code, env)
	}
	if msg, _ := env["message"].(string); !strings.Contains(msg, "知识库") {
		t.Fatalf("提示应指向知识库: %v", env["message"])
	}

	// 不带挂载创建 → 201，两个开关按请求落库
	delete(payload, "knowledge_base_ids")
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents", payload)
	if code != http.StatusCreated {
		t.Fatalf("创建应 201: %d %v", code, env)
	}
	created := dataOf(t, env)
	agentID, _ := created["id"].(string)
	if created["memory_enabled"] != false || created["allow_subagent"] != true {
		t.Fatalf("能力开关没按请求落库: %v", created)
	}
	if kb, ok := created["knowledge_base_ids"].([]any); !ok || len(kb) != 0 {
		t.Fatalf("knowledge_base_ids 应为空数组: %v", created["knowledge_base_ids"])
	}

	// 内置详情：三字段取固定值
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/agents/"+BuiltinGeneralID, nil)
	if code != http.StatusOK {
		t.Fatalf("内置详情应 200: %d", code)
	}
	bd := dataOf(t, env)
	if kb, ok := bd["knowledge_base_ids"].([]any); !ok || len(kb) != 0 || bd["memory_enabled"] != true || bd["allow_subagent"] != false {
		t.Fatalf("内置三字段取值不对: %v", bd)
	}

	// 修改：memory_enabled 改回 true、改挂载 422
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/agents/"+agentID,
		map[string]any{"memory_enabled": true, "knowledge_base_ids": []string{"not-a-uuid"}})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("改挂载含非法 UUID 应 422: %d %v", code, env)
	}
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/agents/"+agentID, map[string]any{"memory_enabled": true})
	if code != http.StatusOK || dataOf(t, env)["memory_enabled"] != true {
		t.Fatalf("改开关应 200: %d %v", code, env)
	}

	// 克隆：能力字段一并复制（memory=true、sub=true、挂载空）
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents/"+agentID+"/clone", nil)
	if code != http.StatusCreated {
		t.Fatalf("克隆应 201: %d %v", code, env)
	}
	clone := dataOf(t, env)
	if clone["memory_enabled"] != true || clone["allow_subagent"] != true {
		t.Fatalf("克隆应复制开关: %v", clone)
	}

	// 导出：200 附件，文档含 format/version/agent，且不套统一响应包
	req := httptest.NewRequest(http.MethodGet, "/api/v1/agents/"+agentID+"/export", nil)
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("导出应 200 附件，got %d %q", w.Code, w.Header().Get("Content-Disposition"))
	}
	var doc AgentExportDocument
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatalf("导出体应是文档 JSON: %v %s", err, w.Body.String())
	}
	if doc.Format != ExportFormat || doc.Version != 1 || doc.Agent.Name != "能力智能体" {
		t.Fatalf("导出文档内容不对: %s %d %s", doc.Format, doc.Version, doc.Agent.Name)
	}
	if len(doc.Agent.KnowledgeBaseNames) != 0 {
		t.Fatalf("未接线时导出的知识库名称应为空数组: %v", doc.Agent.KnowledgeBaseNames)
	}
	if doc.Agent.ModelConfig.ModelID != "glm-test" {
		t.Fatalf("导出的模型设置不对: %+v", doc.Agent.ModelConfig)
	}

	// 导入：201 新的自定义智能体，渠道与挂载不恢复
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents/import", doc)
	if code != http.StatusCreated {
		t.Fatalf("导入应 201: %d %v", code, env)
	}
	imported := dataOf(t, env)
	if imported["id"] == agentID || imported["is_builtin"] != false {
		t.Fatalf("导入应生成新的自定义智能体: %v", imported)
	}
	if imported["name"] != "能力智能体" || imported["memory_enabled"] != true || imported["allow_subagent"] != true {
		t.Fatalf("导入内容不一致: %v", imported)
	}
	imc := imported["model_config"].(map[string]any)
	if imc["provider_id"] != "" || imc["model_id"] != "glm-test" {
		t.Fatalf("导入不恢复渠道: %v", imc)
	}

	// 非法文档：format 不匹配 → 422 且指出字段
	bad := map[string]any{"format": "nope", "version": 1, "agent": map[string]any{"name": "x"}}
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents/import", bad)
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 11411 {
		t.Fatalf("坏 format 应 422/11411: %d %v", code, env)
	}
	if msg, _ := env["message"].(string); !strings.Contains(msg, "format") {
		t.Fatalf("错误说明应指出 format: %v", env["message"])
	}
}
