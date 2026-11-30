package agents

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（表见迁移 000006，跑全量迁移到最新）。
// 设置环境变量 AGENTMATE_TEST_PG_DSN_AGENTS 才会执行，指向本模块的专用
// 测试库 agentmate_test_agents，例如：
//
//	AGENTMATE_TEST_PG_DSN_AGENTS='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_agents?sslmode=disable' \
//	  go test ./internal/module/agents -run Real
//
// 渠道解析只读库与解密，不连任何真实模型服务。

// testCodecKeyBase64 是 32 字节的明显假密钥（base64），仅用于测试。
const testCodecKeyBase64 = "dW5pdC10ZXN0LXNlY3JldC0wMTIzNDU2Nzg5YWJjZGU="

const intEmail = "admin-agents-test@example.com"

// 测试用户 ID：固定的合法 uuid 字面量。
var (
	intUserIDA = "01960000-0000-7000-8000-00000000001a"
	intUserIDB = "01960000-0000-7000-8000-00000000001b"
)

// setupIntDB 打开测试库连接并把迁移跑到最新。
func setupIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN_AGENTS")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN_AGENTS，跳过智能体集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

// cleanIntData 清掉测试用户的智能体、渠道与管理员账号（幂等准备）。
func cleanIntData(t *testing.T, db *gorm.DB) {
	t.Helper()
	mustExec(t, db, `DELETE FROM agents WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB)
	mustExec(t, db, `DELETE FROM providers WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB)
	mustExec(t, db, `DELETE FROM users WHERE email IN (?, ?)`, intEmail, intEmail+"-b")
}

func mustExec(t *testing.T, db *gorm.DB, q string, args ...any) {
	t.Helper()
	if err := db.Exec(q, args...).Error; err != nil {
		t.Fatalf("执行 %q 失败: %v", q, err)
	}
}

func insertUser(t *testing.T, db *gorm.DB, id, email string) {
	t.Helper()
	mustExec(t, db,
		`INSERT INTO users (id, email, password_hash, nickname, role, status, preferences, created_at, updated_at)
		 VALUES (?, ?, ?, ?, 'admin', 'active', '{}', now(), now())`,
		id, email, "hash-not-a-real-password", "智能体集成测试管理员")
}

// stubVerifier 是集成测试用的登录校验器：永远通过，身份固定。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: "01960000-0000-7000-8000-00000000d002"}, nil
}

// denyVerifier 永远拒绝，模拟未登录。
type denyVerifier struct{}

func (denyVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{}, errs.ErrUnauthorized
}

// dbChannels 是注册文件 channelGateway 的测试内复制品：把渠道模块的
// 解析结果适配成本模块的窄接口（顺带覆盖了同一套转换逻辑的形状）。
type dbChannels struct{ inner *providers.Service }

func (g dbChannels) Resolve(ctx context.Context, userID, providerID string) (*Channel, error) {
	r, err := g.inner.Resolve(ctx, userID, providerID)
	if err != nil {
		return nil, err
	}
	return resolvedToChannel(r), nil
}

func (g dbChannels) ResolveDefault(ctx context.Context, userID, capability string) (*Channel, error) {
	r, err := g.inner.ResolveDefault(ctx, userID, capability)
	if err != nil {
		return nil, err
	}
	return resolvedToChannel(r), nil
}

func resolvedToChannel(r *providers.Resolved) *Channel {
	models := make([]ChannelModel, 0, len(r.Models))
	for _, m := range r.Models {
		models = append(models, ChannelModel{ID: m.ID, Capabilities: m.Capabilities})
	}
	caps := make([]string, 0, len(r.Capabilities))
	caps = append(caps, r.Capabilities...)
	return &Channel{ID: r.ID, Capabilities: caps, Models: models}
}

// intEnv 是一轮集成测试的完整环境：数据库、渠道服务、智能体服务、路由引擎。
type intEnv struct {
	db  *gorm.DB
	svc *Service
}

func newIntEnv(t *testing.T) *intEnv {
	t.Helper()
	db := setupIntDB(t)
	cleanIntData(t, db)
	insertUser(t, db, intUserIDA, intEmail)
	insertUser(t, db, intUserIDB, intEmail+"-b")

	codec := mustCodec(t)
	rec := usagex.NewRecorder(db, zerolog.Nop())
	t.Cleanup(func() { rec.Close() })
	prov := providers.NewService(providers.NewRepo(db), codec, rec, zerolog.Nop())
	svc := NewService(NewRepo(db), dbChannels{inner: prov}, nil, zerolog.Nop())
	return &intEnv{db: db, svc: svc}
}

func mustCodec(t *testing.T) *crypto.Codec {
	t.Helper()
	c, err := crypto.NewCodec(testCodecKeyBase64)
	if err != nil {
		t.Fatalf("构造测试 Codec 失败: %v", err)
	}
	return c
}

// mount 构造 gin 引擎并挂上指定用户身份的路由（校验器用假实现）。
func (e *intEnv) mount(t *testing.T, userID string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewHandler(e.svc, stubVerifier{userID: userID}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r
}

// doJSON 发一个 JSON 请求并返回状态码与响应体。
func doJSON(t *testing.T, r *gin.Engine, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body == nil {
		rd = bytes.NewReader(nil)
	} else {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是 JSON: %s", w.Body.String())
	}
	return w.Code, env
}

func dataOf(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	d, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 应是对象: %v", env)
	}
	return d
}

// createChatProvider 给测试用户建一个具备对话能力的渠道，返回渠道 ID。
func createChatProvider(t *testing.T, e *intEnv, userID, name string) string {
	t.Helper()
	prov := e.svc.channels.(dbChannels).inner
	dto, err := prov.Create(context.Background(), userID, providers.CreateRequest{
		Name:         name,
		Type:         "openai_compatible",
		BaseURL:      "https://agents-int-test.example.com/v1",
		APIKey:       "sk-agents-integration-test-key-0000",
		Capabilities: []string{providers.CapChat},
		Models: []providers.ModelDTO{{
			ModelID:      "glm-test",
			DisplayName:  "GLM 测试模型",
			Capabilities: []string{providers.CapChat},
		}},
	})
	if err != nil {
		t.Fatalf("建渠道失败: %v", err)
	}
	return dto.ID
}

// agentPayload 是合法的新建智能体请求。
func agentPayload(name, providerID string) map[string]any {
	return map[string]any{
		"name":          name,
		"description":   "集成测试建的自建智能体",
		"system_prompt": "你是集成测试用的助手。",
		"model_config": map[string]any{
			"provider_id":       providerID,
			"model_id":          "glm-test",
			"temperature":       0.5,
			"top_p":             0.9,
			"max_output_tokens": 2048,
		},
		"greeting":            "你好呀",
		"suggested_questions": []string{"问题一", "问题二", "问题三"},
		"enabled_tools":       []string{ToolWebSearch, ToolCalculator},
	}
}

// TestRealAgentContractCRUD 契约主链路：新建 201 → 列表 200（含内置）→
// 详情 200 → 修改 200（部分更新 + avatar 置 null）→ 删除 200 → 再删 404。
func TestRealAgentContractCRUD(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)
	providerID := createChatProvider(t, e, intUserIDA, "主渠道")

	// 新建 → 201
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/agents", agentPayload("测试智能体", providerID))
	if code != http.StatusCreated {
		t.Fatalf("创建应 201，得到 %d: %v", code, env)
	}
	created := dataOf(t, env)
	agentID, _ := created["id"].(string)
	if agentID == "" {
		t.Fatal("创建响应应有 id")
	}
	if created["is_builtin"] != false {
		t.Fatal("自建智能体 is_builtin 应为 false")
	}
	mc, _ := created["model_config"].(map[string]any)
	if mc["provider_id"] != providerID || mc["model_id"] != "glm-test" {
		t.Fatalf("模型配置没按请求落库: %v", mc)
	}
	if mc["temperature"] != 0.5 || mc["max_output_tokens"] != float64(2048) {
		t.Fatalf("采样参数没按请求落库: %v", mc)
	}

	// 列表 → 200，包含 8 个内置 + 自建
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/agents?page=1&page_size=20", nil)
	if code != http.StatusOK {
		t.Fatalf("列表应 200，得到 %d", code)
	}
	page := dataOf(t, env)
	total, _ := page["total"].(float64)
	if total < float64(BuiltinCount())+1 {
		t.Fatalf("总数应至少是内置+1: %v", page)
	}
	list, _ := page["list"].([]any)
	if len(list) < BuiltinCount()+1 {
		t.Fatalf("第一页应包含内置与自建: %d", len(list))
	}
	builtinCount := 0
	var createdItem map[string]any
	for _, item := range list {
		m, _ := item.(map[string]any)
		if m["is_builtin"] == true {
			builtinCount++
			if pm, _ := m["model_config"].(map[string]any); pm["provider_id"] != "" {
				t.Fatalf("内置智能体的 provider_id 应为空串: %v", pm)
			}
		}
		if m["id"] == agentID {
			createdItem = m
		}
	}
	if builtinCount != BuiltinCount() {
		t.Fatalf("列表应有 8 个内置智能体: %d", builtinCount)
	}
	if createdItem == nil {
		t.Fatal("列表应包含刚创建的智能体")
	}

	// 详情 → 200
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/agents/"+agentID, nil)
	if code != http.StatusOK || dataOf(t, env)["name"] != "测试智能体" {
		t.Fatalf("详情应 200 且名称正确: %d %v", code, env)
	}

	// 内置详情任何登录用户可见
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/agents/"+BuiltinSocraticID, nil)
	if code != http.StatusOK || dataOf(t, env)["is_builtin"] != true {
		t.Fatalf("内置详情应 200: %d %v", code, env)
	}

	// 修改（部分更新）：只改 greeting
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/agents/"+agentID,
		map[string]any{"greeting": "改过的开场白"})
	if code != http.StatusOK {
		t.Fatalf("修改应 200，得到 %d: %v", code, env)
	}
	updated := dataOf(t, env)
	if updated["greeting"] != "改过的开场白" {
		t.Fatalf("开场白没更新: %v", updated["greeting"])
	}
	if updated["name"] != "测试智能体" {
		t.Fatalf("未出现的字段不应变化: %v", updated["name"])
	}

	// avatar 置 null 的三态语义：先设置再清除
	code, _ = doJSON(t, r, http.MethodPatch, "/api/v1/agents/"+agentID,
		map[string]any{"avatar_file_id": "01960000-0000-7000-8000-00000000a111"})
	if code != http.StatusOK {
		t.Fatalf("设置头像应 200: %d", code)
	}
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/agents/"+agentID,
		map[string]any{"avatar_file_id": nil})
	if code != http.StatusOK {
		t.Fatalf("清除头像应 200: %d", code)
	}
	if av := dataOf(t, env)["avatar_file_id"]; av != nil {
		t.Fatalf("头像应被清为 null: %v", av)
	}

	// 修改内置 → 403/11401
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/agents/"+BuiltinGeneralID,
		map[string]any{"name": "改名"})
	if code != http.StatusForbidden || env["code"].(float64) != 11401 {
		t.Fatalf("改内置应 403/11401: %d %v", code, env)
	}

	// 他人详情 → 404
	code, _ = doJSON(t, e.mount(t, intUserIDB), http.MethodGet, "/api/v1/agents/"+agentID, nil)
	if code != http.StatusNotFound {
		t.Fatalf("他人详情应 404，得到 %d", code)
	}

	// 删除 → 200 且 data 为 null；再删 → 404
	code, env = doJSON(t, r, http.MethodDelete, "/api/v1/agents/"+agentID, nil)
	if code != http.StatusOK || env["data"] != nil {
		t.Fatalf("删除应 200 且 data 为 null: %d %v", code, env)
	}
	code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/agents/"+agentID, nil)
	if code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，得到 %d", code)
	}

	// 删除内置 → 403/11402
	code, env = doJSON(t, r, http.MethodDelete, "/api/v1/agents/"+BuiltinWriterID, nil)
	if code != http.StatusForbidden || env["code"].(float64) != 11402 {
		t.Fatalf("删内置应 403/11402: %d %v", code, env)
	}
}

// TestRealAgentCreateValidation 新建校验：未知工具、渠道不可用、模型不在列表、
// 未提供 model_config 取默认、未登录 401。
func TestRealAgentCreateValidation(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)
	providerID := createChatProvider(t, e, intUserIDA, "校验渠道")

	// 未知工具 → 422/11405
	bad := agentPayload("坏工具", providerID)
	bad["enabled_tools"] = []string{"weather"}
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/agents", bad)
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 11405 {
		t.Fatalf("未知工具应 422/11405: %d %v", code, env)
	}

	// 渠道属于别人 → 422/11404
	otherProvider := createChatProvider(t, e, intUserIDB, "别人的渠道")
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents", agentPayload("偷渠道", otherProvider))
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 11404 {
		t.Fatalf("渠道属于别人应 422/11404: %d %v", code, env)
	}

	// 渠道没有 chat 能力 → 422/11404
	embOnly := createEmbedOnlyProvider(t, e, intUserIDA)
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents", agentPayload("错能力", embOnly))
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 11404 {
		t.Fatalf("渠道无对话能力应 422/11404: %d %v", code, env)
	}

	// 模型不在渠道列表 → 422/11404
	badModel := agentPayload("坏模型", providerID)
	badModel["model_config"].(map[string]any)["model_id"] = "no-such-model"
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/agents", badModel)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("模型不在列表应 422，得到 %d", code)
	}

	// 不提供 model_config → 取默认（空渠道 + 契约默认参数）
	noMC := map[string]any{"name": "零配置智能体"}
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents", noMC)
	if code != http.StatusCreated {
		t.Fatalf("零配置创建应 201，得到 %d: %v", code, env)
	}
	mc := dataOf(t, env)["model_config"].(map[string]any)
	if mc["provider_id"] != "" || mc["model_id"] != "" {
		t.Fatalf("零配置应落空渠道: %v", mc)
	}
	if mc["temperature"] != 0.7 || mc["max_output_tokens"] != float64(4096) {
		t.Fatalf("零配置应取契约默认参数: %v", mc)
	}

	// 空请求体（缺名称）→ 422
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/agents", nil)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("缺名称应 422，得到 %d", code)
	}

	// 未登录 → 401
	gin.SetMode(gin.TestMode)
	anon := gin.New()
	h := NewHandler(e.svc, denyVerifier{}, zerolog.Nop())
	if err := h.Mount(anon.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	code, _ = doJSON(t, anon, http.MethodGet, "/api/v1/agents", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，得到 %d", code)
	}
}

// TestRealAgentClone 契约克隆：克隆自建、克隆内置（落默认渠道）、
// 没有对话渠道时的明确业务错误、克隆未知 → 404。
func TestRealAgentClone(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)
	providerID := createChatProvider(t, e, intUserIDA, "默认渠道")

	// 先建一个自建智能体做来源
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/agents", agentPayload("来源智能体", providerID))
	if code != http.StatusCreated {
		t.Fatalf("建来源应 201: %d %v", code, env)
	}
	sourceID := dataOf(t, env)["id"].(string)

	// 克隆自建 → 201，缺省名「来源智能体 - 副本」，配置原样复制
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents/"+sourceID+"/clone", nil)
	if code != http.StatusCreated {
		t.Fatalf("克隆自建应 201，得到 %d: %v", code, env)
	}
	clone := dataOf(t, env)
	if clone["name"] != "来源智能体 - 副本" {
		t.Fatalf("克隆缺省名不对: %v", clone["name"])
	}
	if clone["is_builtin"] != false {
		t.Fatal("克隆出的不是内置智能体")
	}
	cm := clone["model_config"].(map[string]any)
	if cm["provider_id"] != providerID {
		t.Fatalf("克隆应复制渠道配置: %v", cm)
	}

	// 指定名称克隆
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents/"+sourceID+"/clone",
		map[string]any{"name": "我的翻译"})
	if code != http.StatusCreated || dataOf(t, env)["name"] != "我的翻译" {
		t.Fatalf("指定名克隆不对: %d %v", code, env)
	}

	// 克隆内置 → 201，provider_id 落到该用户的默认对话渠道
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/agents/"+BuiltinTranslatorID+"/clone", nil)
	if code != http.StatusCreated {
		t.Fatalf("克隆内置应 201，得到 %d: %v", code, env)
	}
	bc := dataOf(t, env)
	if bc["name"] != "翻译助手 - 副本" || bc["is_builtin"] != false {
		t.Fatalf("克隆内置的名称与标记不对: %v", bc)
	}
	bmc := bc["model_config"].(map[string]any)
	if bmc["provider_id"] != providerID {
		t.Fatalf("克隆内置应落默认渠道 %s: %v", providerID, bmc)
	}
	if bmc["model_id"] != "glm-test" {
		t.Fatalf("model_id 应取渠道里第一个对话模型: %v", bmc)
	}

	// 克隆未知 → 404
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/agents/01960000-0000-7000-8000-0000000000ff/clone", nil)
	if code != http.StatusNotFound {
		t.Fatalf("克隆未知应 404，得到 %d", code)
	}

	// 没有任何对话渠道的用户克隆内置 → 422/11403
	rB := e.mount(t, intUserIDB)
	code, env = doJSON(t, rB, http.MethodPost, "/api/v1/agents/"+BuiltinGhostwriterID+"/clone", nil)
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 11403 {
		t.Fatalf("无对话渠道应 422/11403: %d %v", code, env)
	}
	if msg, _ := env["message"].(string); !strings.Contains(msg, "对话渠道") {
		t.Fatalf("提示应指向对话渠道: %v", env["message"])
	}
}

// TestRealAgentListPagination 列表分页：内置在前，翻页不重不漏。
func TestRealAgentListPagination(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)
	providerID := createChatProvider(t, e, intUserIDA, "分页渠道")
	for _, n := range []string{"分页一", "分页二", "分页三"} {
		code, env := doJSON(t, r, http.MethodPost, "/api/v1/agents", agentPayload(n, providerID))
		if code != http.StatusCreated {
			t.Fatalf("建 %s 应 201: %d %v", n, code, env)
		}
	}

	// 第一页 10 条 = 8 内置 + 2 自建
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/agents?page=1&page_size=10", nil)
	if code != http.StatusOK {
		t.Fatalf("第一页应 200: %d", code)
	}
	page := dataOf(t, env)
	if page["total"].(float64) != float64(BuiltinCount())+3 {
		t.Fatalf("total 应为内置+3: %v", page["total"])
	}
	list := page["list"].([]any)
	if len(list) != 10 {
		t.Fatalf("第一页应 10 条: %d", len(list))
	}
	for i := 0; i < BuiltinCount(); i++ {
		m := list[i].(map[string]any)
		if m["is_builtin"] != true {
			t.Fatalf("第 %d 条应是内置: %v", i, m["name"])
		}
	}
	// 第二页剩 1 条自建
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/agents?page=2&page_size=10", nil)
	if code != http.StatusOK {
		t.Fatalf("第二页应 200: %d", code)
	}
	list = dataOf(t, env)["list"].([]any)
	if len(list) != 1 {
		t.Fatalf("第二页应剩 1 条: %d", len(list))
	}
	if list[0].(map[string]any)["name"] != "分页一" {
		t.Fatalf("第二页应是最早创建的自建: %v", list[0])
	}
}

// ---- 辅助 ----

// createEmbedOnlyProvider 建一个只有 embedding 能力的渠道（验证 11404 用）。
func createEmbedOnlyProvider(t *testing.T, e *intEnv, userID string) string {
	t.Helper()
	prov := e.svc.channels.(dbChannels).inner
	dto, err := prov.Create(context.Background(), userID, providers.CreateRequest{
		Name:         "只向量的渠道-" + userID[len(userID)-2:],
		Type:         "openai_compatible",
		BaseURL:      "https://agents-int-test.example.com/v1",
		APIKey:       "sk-agents-integration-test-key-0000",
		Capabilities: []string{providers.CapEmbedding},
		Models: []providers.ModelDTO{{
			ModelID:      "emb-test",
			DisplayName:  "向量测试模型",
			Capabilities: []string{providers.CapEmbedding},
		}},
	})
	if err != nil {
		t.Fatalf("建向量渠道失败: %v", err)
	}
	return dto.ID
}

// 保证 base64 测试密钥解码后正好 32 字节（与 providers 模块的做法一致）。
func init() {
	raw, err := base64.StdEncoding.DecodeString(testCodecKeyBase64)
	if err != nil || len(raw) != 32 {
		panic("测试加密密钥长度不对")
	}
}

// TestRealThemeStoreSQL 真库验证 themeStore 的两个回填方法：谓词只捞「有
// 头像、无主题色」的行、补算成功后不再捞出；UpdateThemeColor 只写
// theme_color、不动 updated_at（全局搜索按它倒序，回填不能把存量顶到最前）。
func TestRealThemeStoreSQL(t *testing.T) {
	db := setupIntDB(t)
	cleanIntData(t, db)
	repo := NewRepo(db)
	ctx := context.Background()

	const (
		agentA = "01970000-0000-7000-8000-00000000aa01"
		agentB = "01970000-0000-7000-8000-00000000aa02"
		fileA  = "01970000-0000-7000-8000-00000000aa03"
	)
	mustExec(t, db, `DELETE FROM agents WHERE id IN (?, ?)`, agentA, agentB)
	t.Cleanup(func() {
		mustExec(t, db, `DELETE FROM agents WHERE id IN (?, ?)`, agentA, agentB)
	})
	now := time.Now().UTC().Add(-time.Hour)
	for _, a := range []Agent{
		{ID: agentA, UserID: intUserIDA, Name: "回填A", AvatarFileID: strPtrOf(fileA), MemoryScope: MemoryScopeGlobal, ModelConfig: DefaultModelConfig(), CreatedAt: now, UpdatedAt: now},
		{ID: agentB, UserID: intUserIDA, Name: "无头像", MemoryScope: MemoryScopeGlobal, ModelConfig: DefaultModelConfig(), CreatedAt: now, UpdatedAt: now},
	} {
		row := a
		if err := repo.Create(ctx, &row); err != nil {
			t.Fatalf("准备行失败: %v", err)
		}
	}

	rows, err := repo.ListMissingThemeColors(ctx)
	if err != nil {
		t.Fatalf("列清单失败: %v", err)
	}
	ids := map[string]bool{}
	for _, r := range rows {
		ids[r.ID] = true
	}
	if !ids[agentA] || ids[agentB] {
		t.Fatalf("谓词应只捞有头像无主题色的行：A=%v B=%v", ids[agentA], ids[agentB])
	}

	theme := "#3b82f6"
	if ok, err := repo.UpdateThemeColor(ctx, agentA, &theme); err != nil || !ok {
		t.Fatalf("写主色应命中: ok=%v err=%v", ok, err)
	}
	var got Agent
	if err := db.Where("id = ?", agentA).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.ThemeColor == nil || *got.ThemeColor != "#3b82f6" {
		t.Fatalf("theme_color 应写入，得到 %v", got.ThemeColor)
	}
	// 补算成功后同一行不应再被谓词列出
	rows, err = repo.ListMissingThemeColors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == agentA {
			t.Fatal("补算成功后同一行不应再被列出")
		}
	}
	// GORM 会在 Create 时自动覆写 UpdatedAt，基线以写入后的读回值为准
	baseline := got.UpdatedAt
	if ok, err := repo.UpdateThemeColor(ctx, agentA, nil); err != nil || !ok {
		t.Fatalf("置空应命中: ok=%v err=%v", ok, err)
	}
	var after Agent
	if err := db.Where("id = ?", agentA).First(&after).Error; err != nil {
		t.Fatal(err)
	}
	if !after.UpdatedAt.Equal(baseline) {
		t.Fatalf("回填写库不应刷新 updated_at（应保持 %v），实际 %v", baseline, after.UpdatedAt)
	}
	if after.ThemeColor != nil {
		t.Fatalf("置空后 theme_color 应为 NULL，得到 %v", *after.ThemeColor)
	}
	rows, err = repo.ListMissingThemeColors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.ID == agentA {
			found = true
		}
	}
	if !found {
		t.Fatal("置空后该行应重新被列出（下次启动继续补）")
	}
}
