package providers

import (
	"bytes"
	"context"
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

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（表见迁移 000003/000004）。
// 设置环境变量 AGENTMATE_TEST_PG_DSN 才会执行，指向专用测试库，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:agentmate_dev@127.0.0.1:5433/agentmate_test_providers?sslmode=disable' \
//	  go test ./internal/module/providers -run Real
//
// 连通性测试一律打 httptest 假上游，不连真实模型厂商。

const intEmail = "admin-providers-test@example.com"

// 测试用户 ID：固定的合法 uuid 字面量。
var (
	intUserIDA = "01960000-0000-7000-8000-00000000000a"
	intUserIDB = "01960000-0000-7000-8000-00000000000b"
)

// setupIntDB 打开测试库连接并把迁移跑到最新。
func setupIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过服务渠道集成测试")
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

// cleanIntData 清掉测试用户的渠道、全局渠道与管理员账号（幂等准备）。
func cleanIntData(t *testing.T, db *gorm.DB) {
	t.Helper()
	mustExec(t, db, `DELETE FROM providers WHERE user_id IS NULL OR user_id IN (?, ?)`, intUserIDA, intUserIDB)
	mustExec(t, db, `DELETE FROM users WHERE email = ?`, intEmail)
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
		id, email, "hash-not-a-real-password", "集成测试管理员")
}

// stubVerifier 是集成测试用的登录校验器：永远通过，身份固定。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: "01960000-0000-7000-8000-00000000d001"}, nil
}

// denyVerifier 永远拒绝，模拟未登录。
type denyVerifier struct{}

func (denyVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{}, errs.ErrUnauthorized
}

// intEnv 是一轮集成测试的完整环境：数据库、服务、路由引擎。
type intEnv struct {
	db    *gorm.DB
	svc   *Service
	codec *crypto.Codec
}

func newIntEnv(t *testing.T) *intEnv {
	t.Helper()
	db := setupIntDB(t)
	cleanIntData(t, db)
	codec := mustCodec(t)
	rec := usagex.NewRecorder(db, zerolog.Nop())
	svc := NewService(NewRepo(db), codec, rec, zerolog.Nop())
	t.Cleanup(func() { rec.Close() })
	return &intEnv{db: db, svc: svc, codec: codec}
}

// mount 构造 gin 引擎并挂上当前用户身份的路由（校验器用假实现）。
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

// samplePayload 是合法创建请求。
func samplePayload(name string) map[string]any {
	return map[string]any{
		"name":         name,
		"type":         "openai_compatible",
		"base_url":     "https://api.example.com/v1",
		"api_key":      "sk-integration-test-key-1234567890",
		"capabilities": []string{CapChat, CapEmbedding},
		"models": []map[string]any{{
			"model_id":     "glm-5.4",
			"display_name": "GLM-5.4",
			"capabilities": []string{CapChat},
		}},
	}
}

// TestRealProviderCRUDContract 五个契约操作端到端：创建 201、列表分页、
// 更新（不传 api_key 不改密钥）、删除、删除后 404。
// 同时断言列表与详情响应里只有掩码，绝无完整密钥。
func TestRealProviderCRUDContract(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)
	const plainKey = "sk-integration-test-key-1234567890"

	// 创建 → 201
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/providers", samplePayload("主渠道"))
	if code != http.StatusCreated {
		t.Fatalf("创建应 201，得到 %d: %v", code, env)
	}
	created := dataOf(t, env)
	if created["api_key_masked"] != MaskKey(plainKey) {
		t.Fatalf("详情应只返回掩码: %v", created["api_key_masked"])
	}
	if got, ok := created["api_key"]; ok {
		t.Fatalf("响应不得出现 api_key 只写字段: %v", got)
	}
	// 全响应体不得包含明文密钥
	for _, raw := range []map[string]any{env, created} {
		b, _ := json.Marshal(raw)
		if strings.Contains(string(b), plainKey) {
			t.Fatalf("响应里出现了完整密钥: %s", b)
		}
	}
	providerID, _ := created["id"].(string)
	if providerID == "" {
		t.Fatal("创建响应应有 id")
	}

	// 列表 → 200，掩码齐全、无明文
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/providers?page=1&page_size=10", nil)
	if code != http.StatusOK {
		t.Fatalf("列表应 200，得到 %d", code)
	}
	page := dataOf(t, env)
	if total, _ := page["total"].(float64); total != 1 {
		t.Fatalf("总数应为 1: %v", page)
	}
	list, _ := page["list"].([]any)
	if len(list) != 1 {
		t.Fatalf("列表应有 1 条: %v", page)
	}
	item, _ := list[0].(map[string]any)
	if item["api_key_masked"] == "" {
		t.Fatal("列表项应有掩码")
	}
	b, _ := json.Marshal(env)
	if strings.Contains(string(b), plainKey) {
		t.Fatalf("列表响应里出现了完整密钥: %s", b)
	}

	// 更新（不带 api_key）→ 密钥不变
	newName := "改名渠道"
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/providers/"+providerID, map[string]any{"name": newName})
	if code != http.StatusOK {
		t.Fatalf("更新应 200，得到 %d: %v", code, env)
	}
	if dataOf(t, env)["name"] != newName {
		t.Fatalf("更新后的名称不对: %v", dataOf(t, env)["name"])
	}
	row, err := e.svc.Resolve(context.Background(), intUserIDA, providerID)
	if err != nil {
		t.Fatal(err)
	}
	if row.APIKey != plainKey {
		t.Fatalf("不传 api_key 时密钥应保持不变: %q", row.APIKey)
	}

	// 更新换密钥 → 解密后是新值
	newKey := "sk-replaced-in-integration-test-99"
	code, _ = doJSON(t, r, http.MethodPatch, "/api/v1/providers/"+providerID, map[string]any{"api_key": newKey})
	if code != http.StatusOK {
		t.Fatalf("换密钥更新应 200: %v", code)
	}
	row, _ = e.svc.Resolve(context.Background(), intUserIDA, providerID)
	if row.APIKey != newKey {
		t.Fatalf("新密钥应生效: %q", row.APIKey)
	}

	// 名称冲突 → 422 code 11201
	if _, err := e.svc.Create(context.Background(), intUserIDA, CreateRequest{
		Name: newName, Type: "openai_compatible", BaseURL: "https://x.example.com/v1",
		APIKey: plainKey, Capabilities: []string{CapChat},
	}); errs.From(err).Code != 11201 {
		t.Fatalf("同名创建应 11201: %v", err)
	}

	// 删除 → 200 data null；再删 → 404
	code, env = doJSON(t, r, http.MethodDelete, "/api/v1/providers/"+providerID, nil)
	if code != http.StatusOK {
		t.Fatalf("删除应 200，得到 %d", code)
	}
	if env["data"] != nil {
		t.Fatalf("删除响应 data 应为 null: %v", env["data"])
	}
	code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/providers/"+providerID, nil)
	if code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，得到 %d", code)
	}
}

// TestRealCreateValidationErrors 校验失败统一 422。
func TestRealCreateValidationErrors(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)

	// 未知能力 → 422
	bad := samplePayload("坏能力")
	bad["capabilities"] = []string{"nope"}
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/providers", bad)
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 11200 {
		t.Fatalf("未知能力应 422/11200: %d %v", code, env)
	}

	// 缺 api_key → 422
	bad = samplePayload("缺密钥")
	delete(bad, "api_key")
	if code, _ = doJSON(t, r, http.MethodPost, "/api/v1/providers", bad); code != http.StatusUnprocessableEntity {
		t.Fatalf("缺 api_key 应 422: %d", code)
	}

	// 未登录 → 401（挂一个匿名引擎，校验器永远拒绝）
	gin.SetMode(gin.TestMode)
	anon := gin.New()
	deny := denyVerifier{}
	h := NewHandler(e.svc, deny, zerolog.Nop())
	if err := h.Mount(anon.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	code, _ = doJSON(t, anon, http.MethodGet, "/api/v1/providers", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，得到 %d", code)
	}
}

// TestRealCodecMissingCreate 开发配置没填加密主密钥时，创建渠道返回 500/11203。
func TestRealCodecMissingCreate(t *testing.T) {
	db := setupIntDB(t)
	cleanIntData(t, db)
	svc := NewService(NewRepo(db), nil, nil, zerolog.Nop())
	_, err := svc.Create(context.Background(), intUserIDA, CreateRequest{
		Name: "渠道", Type: "openai_compatible", BaseURL: "https://x.example.com/v1",
		APIKey: "whatever", Capabilities: []string{CapChat},
	})
	be := errs.From(err)
	if be.Code != 11203 || be.HTTP != http.StatusInternalServerError {
		t.Fatalf("无 Codec 应 500/11203: %v", err)
	}
}

// TestRealConnectivityTestWithFakeUpstream 连通性测试：httptest 假上游。
// chat 能力走最小对话（成功与 401 两种），其余能力走 GET /models。
func TestRealConnectivityTestWithFakeUpstream(t *testing.T) {
	e := newIntEnv(t)

	// 假上游：/chat/completions 回最小对话，/models 回 200；密钥不符回 401
	const upstreamKey = "unit-upstream-key-0"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+upstreamKey {
			w.WriteHeader(http.StatusUnauthorized)
			// /models 回空响应体：验证探测对 401 且无响应体给固定中文指引
			if strings.HasSuffix(r.URL.Path, "/models") {
				return
			}
			_, _ = w.Write([]byte(`{"error":{"message":"bad key","code":401}}`))
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_, _ = w.Write([]byte(`{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"嗯"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
		case strings.HasSuffix(r.URL.Path, "/models"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	_, err := e.svc.Create(context.Background(), intUserIDA, CreateRequest{
		Name:         "测试渠道",
		Type:         "openai_compatible",
		BaseURL:      upstream.URL,
		APIKey:       upstreamKey,
		Capabilities: []string{CapChat, CapSearch},
		Models: []ModelDTO{
			{ModelID: "glm-5.4", DisplayName: "GLM", Capabilities: []string{CapChat}},
			{ModelID: "search-1", DisplayName: "搜索", Capabilities: []string{CapSearch}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	firstID := mustFirstProvider(t, e)
	prov, err := e.svc.Resolve(context.Background(), intUserIDA, firstID)
	if err != nil {
		t.Fatal(err)
	}
	r := e.mount(t, intUserIDA)

	// chat 能力：成功，HTTP 200 且 success=true
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/providers/"+prov.ID+"/test",
		map[string]any{"capability": CapChat, "model_id": "glm-5.4"})
	if code != http.StatusOK {
		t.Fatalf("测试应 200，得到 %d: %v", code, env)
	}
	res := dataOf(t, env)
	if res["success"] != true {
		t.Fatalf("chat 测试应成功: %v", res)
	}
	if res["capability"] != CapChat || res["model_id"] != "glm-5.4" {
		t.Fatalf("测试结果字段不对: %v", res)
	}
	if _, ok := res["duration_ms"].(float64); !ok {
		t.Fatalf("应有耗时: %v", res)
	}
	if _, ok := res["tested_at"].(string); !ok {
		t.Fatalf("应有测试时间: %v", res)
	}

	// chat 能力：密钥错 → success=false + 中文错误说明（仍是 HTTP 200）
	// 错钥渠道带上 search 能力：/models 探测路径（空响应体的 401 指引用例）
	// 才能走到上游
	_, err = e.svc.Create(context.Background(), intUserIDA, CreateRequest{
		Name: "错钥渠道", Type: "openai_compatible", BaseURL: upstream.URL,
		APIKey: "wrong-key-000000", Capabilities: []string{CapChat, CapSearch},
		Models: []ModelDTO{{ModelID: "glm-5.4", DisplayName: "GLM", Capabilities: []string{CapChat}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	badID := mustSecondProvider(t, e)
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/providers/"+badID+"/test",
		map[string]any{"capability": CapChat, "model_id": "glm-5.4"})
	if code != http.StatusOK {
		t.Fatalf("上游失败不应影响 HTTP 状态码，得到 %d", code)
	}
	res = dataOf(t, env)
	if res["success"] != false {
		t.Fatalf("错钥测试应失败: %v", res)
	}
	msg, _ := res["error_message"].(string)
	// 错误说明按透出口径以「模型服务返回 401：」为前缀，带脱敏后的上游
	// 原文；密钥值绝不能出现
	if !strings.HasPrefix(msg, "模型服务返回 401：") {
		t.Fatalf("错误说明应以「模型服务返回 401：」为前缀: %q", msg)
	}
	if strings.Contains(msg, "wrong-key-000000") {
		t.Fatal("错误说明不得包含密钥")
	}

	// 探测（/models）上游 401 且响应体为空：按状态码给固定中文指引，
	// 不再是丢失指引的「（无响应体）」
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/providers/"+badID+"/test",
		map[string]any{"capability": CapSearch})
	if code != http.StatusOK || dataOf(t, env)["success"] != false {
		t.Fatalf("空体 401 探测应失败: %d %v", code, env)
	}
	msg, _ = dataOf(t, env)["error_message"].(string)
	if msg != "模型服务返回 401：密钥无效或无权限" {
		t.Fatalf("空响应体的 401 应给固定指引: %q", msg)
	}

	// 其余能力（search）走 GET /models：成功
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/providers/"+prov.ID+"/test",
		map[string]any{"capability": CapSearch, "model_id": "search-1"})
	if code != http.StatusOK || dataOf(t, env)["success"] != true {
		t.Fatalf("search 能力测试应成功: %d %v", code, env)
	}

	// 能力不在渠道配置中 → 422
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/providers/"+prov.ID+"/test",
		map[string]any{"capability": CapRerank, "model_id": "glm-5.4"})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 11202 {
		t.Fatalf("能力不在配置应 422/11202: %d %v", code, env)
	}

	// 模型不在渠道模型列表 → 422
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/providers/"+prov.ID+"/test",
		map[string]any{"capability": CapChat, "model_id": "nope"})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("模型不在列表应 422: %d", code)
	}
}

func mustFirstProvider(t *testing.T, e *intEnv) string {
	t.Helper()
	var ids []string
	if err := e.db.Raw(`SELECT id FROM providers WHERE user_id = ? ORDER BY created_at`, intUserIDA).Scan(&ids).Error; err != nil {
		t.Fatal(err)
	}
	if len(ids) == 0 {
		t.Fatal("应有渠道")
	}
	return ids[0]
}

func mustSecondProvider(t *testing.T, e *intEnv) string {
	t.Helper()
	var ids []string
	if err := e.db.Raw(`SELECT id FROM providers WHERE user_id = ? ORDER BY created_at DESC`, intUserIDA).Scan(&ids).Error; err != nil {
		t.Fatal(err)
	}
	if len(ids) < 2 {
		t.Fatal("应有两个渠道")
	}
	return ids[0]
}

// TestRealResolveDefaultWithDB 真实库上验证默认渠道选择（jsonb 包含查询）。
func TestRealResolveDefaultWithDB(t *testing.T) {
	e := newIntEnv(t)
	ctx := context.Background()

	mk := func(name string) string {
		dto, err := e.svc.Create(ctx, intUserIDA, CreateRequest{
			Name: name, Type: "openai_compatible", BaseURL: "https://x.example.com/v1",
			APIKey: "sk-default-select-test-key-1", Capabilities: []string{CapChat, CapEmbedding},
			Models: []ModelDTO{{ModelID: "m", DisplayName: "M", Capabilities: []string{CapChat}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		return dto.ID
	}
	older := mk("旧渠道")
	newer := mk("新渠道")

	// 无默认 → 最新启用
	r1, err := e.svc.ResolveDefault(ctx, intUserIDA, CapChat)
	if err != nil {
		t.Fatal(err)
	}
	if r1.ID != newer {
		t.Fatalf("无默认应取最新启用: %s", r1.ID)
	}

	// 设旧渠道为默认 → 默认优先
	if err := e.svc.SetDefault(ctx, intUserIDA, older); err != nil {
		t.Fatal(err)
	}
	r2, err := e.svc.ResolveDefault(ctx, intUserIDA, CapChat)
	if err != nil {
		t.Fatal(err)
	}
	if r2.ID != older {
		t.Fatalf("默认渠道应优先: %s", r2.ID)
	}

	// 能力不匹配（只有 chat/embedding）→ 11205
	if _, err := e.svc.ResolveDefault(ctx, intUserIDA, CapRerank); errs.From(err).Code != 11205 {
		t.Fatalf("无匹配能力渠道应 11205: %v", err)
	}

	// 他人解析不到
	if _, err := e.svc.ResolveDefault(ctx, intUserIDB, CapChat); errs.From(err).Code != 11205 {
		t.Fatalf("他人无渠道应 11205: %v", err)
	}
}

// TestRealBootstrapIdempotent 引导步骤连续两次只创建一份预置渠道；
// 管理员不存在时报错以便下次启动重试。
func TestRealBootstrapIdempotent(t *testing.T) {
	db := setupIntDB(t)
	cleanIntData(t, db)
	codec := mustCodec(t)
	log := zerolog.Nop()

	cfg := &config.Config{}
	cfg.Bootstrap.AdminEmail = intEmail
	cfg.Bootstrap.DefaultProviders = []config.ProviderTemplate{
		{
			Name:         "预置-主渠道",
			Type:         "openai_compatible",
			Capabilities: []string{CapChat, CapEmbedding},
			BaseURL:      "https://preset.example.com/v1",
			APIKey:       "sk-preset-test-key-123456789",
			Models:       []string{"glm-5.4", "emb-1"},
		},
	}

	step := NewBootstrapStep(db, codec, cfg, log)
	if step == nil {
		t.Fatal("配置了模板应返回引导步骤")
	}

	// 管理员不存在 → 报错（等下次启动重试）
	if err := step(context.Background()); err == nil {
		t.Fatal("管理员不存在应报错")
	}

	// 建管理员后执行两次 → 只有一份渠道
	insertUser(t, db, intUserIDB, intEmail)
	ctx := context.Background()
	if err := step(ctx); err != nil {
		t.Fatalf("第一次引导应成功: %v", err)
	}
	if err := step(ctx); err != nil {
		t.Fatalf("第二次引导应幂等成功: %v", err)
	}
	var cnt int64
	if err := db.Raw(`SELECT count(*) FROM providers WHERE user_id = ?`, intUserIDB).Scan(&cnt).Error; err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatalf("两次引导后应只有 1 个渠道，实际 %d", cnt)
	}

	// 模板映射：显示名=模型 ID，能力=渠道能力
	var p Provider
	if err := db.Where("user_id = ?", intUserIDB).First(&p).Error; err != nil {
		t.Fatal(err)
	}
	if p.APIKeyMasked != MaskKey("sk-preset-test-key-123456789") {
		t.Fatalf("预置渠道掩码不对: %q", p.APIKeyMasked)
	}
	if len(p.Models) != 2 || p.Models[0].Label != p.Models[0].ID {
		t.Fatalf("预置模型映射不对: %+v", p.Models)
	}
	for _, m := range p.Models {
		if len(m.Capabilities) != 2 || m.Capabilities[0] != CapChat {
			t.Fatalf("模型能力应等于渠道能力: %+v", m)
		}
	}
}
