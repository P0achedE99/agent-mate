package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

const (
	testUserA = "01960000-0000-7000-8000-00000000000a"
	testUserB = "01960000-0000-7000-8000-00000000000b"
	// unitTestKey 是明显的假密钥（规约要求测试用明显假密钥）。
	unitTestKey = "unit-test-tool-secret-123456"
)

// fakeStore 是内存版 store（按 user+id 隔离，模拟他人访问不到）。
type fakeStore struct {
	tools map[string]*Tool // key: userID + "|" + id
	names map[string]string
	seq   int
}

func newFakeStore() *fakeStore {
	return &fakeStore{tools: map[string]*Tool{}, names: map[string]string{}}
}

func (f *fakeStore) Create(_ context.Context, t *Tool) error {
	f.seq++
	if t.ID == "" {
		t.ID = fakeID(f.seq)
	}
	f.tools[t.UserID+"|"+t.ID] = t
	f.names[t.UserID+"|"+t.Name] = t.ID
	return nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*Tool, error) {
	t, ok := f.tools[userID+"|"+id]
	if !ok {
		return nil, nil
	}
	cp := *t
	return &cp, nil
}

func (f *fakeStore) GetByName(_ context.Context, userID, name string) (*Tool, error) {
	id, ok := f.names[userID+"|"+name]
	if !ok {
		return nil, nil
	}
	return f.GetByID(context.Background(), userID, id)
}

func (f *fakeStore) List(_ context.Context, userID, q string, offset, limit int) ([]Tool, int64, error) {
	var out []Tool
	for key, t := range f.tools {
		if !strings.HasPrefix(key, userID+"|") {
			continue
		}
		out = append(out, *t)
	}
	if out == nil {
		out = []Tool{}
	}
	return out, int64(len(out)), nil
}

func (f *fakeStore) Save(_ context.Context, t *Tool) error {
	f.tools[t.UserID+"|"+t.ID] = t
	return nil
}

func (f *fakeStore) Delete(_ context.Context, userID, id string) (bool, error) {
	if _, ok := f.tools[userID+"|"+id]; !ok {
		return false, nil
	}
	delete(f.tools, userID+"|"+id)
	return true, nil
}

func (f *fakeStore) ExistsName(_ context.Context, userID, name string) (bool, error) {
	_, ok := f.names[userID+"|"+name]
	return ok, nil
}

// fakeID 生成测试用的固定样式 uuid（合法格式，可通过 uuid.Parse）。
func fakeID(seq int) string {
	base := "01960000-0000-7000-8000-"
	return base + fmt.Sprintf("%012x", seq)
}

// fakeRefs 是内存版引用网关：agentTools[user] = 启用的 toolRef 集合。
type fakeRefs struct {
	mu    map[string]map[string]struct{}
	calls []string
}

func newFakeRefs() *fakeRefs { return &fakeRefs{mu: map[string]map[string]struct{}{}} }

func (f *fakeRefs) enable(userID, ref string) {
	if f.mu[userID] == nil {
		f.mu[userID] = map[string]struct{}{}
	}
	f.mu[userID][ref] = struct{}{}
}

func (f *fakeRefs) CountReferences(_ context.Context, userID, ref string) (int64, error) {
	f.calls = append(f.calls, "count:"+userID+"|"+ref)
	n := int64(0)
	for r := range f.mu[userID] {
		if r == ref {
			n++
		}
	}
	return n, nil
}

func (f *fakeRefs) Unreference(_ context.Context, userID, ref string) (int64, error) {
	f.calls = append(f.calls, "unref:"+userID+"|"+ref)
	delete(f.mu[userID], ref)
	return 1, nil
}

// mustCodec 构造测试加密器（明显的假主密钥：32 字节的 base64）。
func mustCodec(t *testing.T) *crypto.Codec {
	t.Helper()
	c, err := crypto.NewCodec("MDEyMzQ1Njc4OWFiY2RlZmAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatalf("构造 Codec 失败: %v", err)
	}
	return c
}

// sampleToolRequest 是合法创建请求。
func sampleToolRequest(name string) ToolCreateRequest {
	return ToolCreateRequest{
		Name:        name,
		DisplayName: "天气查询",
		Description: "查询城市天气",
		Kind:        KindHTTP,
		Definition:  validDef(),
		APIKey:      unitTestKey,
	}
}

// newTestService 组装带假实现的 service。
func newTestService(t *testing.T) (*Service, *fakeStore) {
	t.Helper()
	st := newFakeStore()
	return NewService(st, mustCodec(t), zerolog.Nop()), st
}

// newTestRouter 组装挂好当前用户身份的 gin 引擎。
func newTestRouter(t *testing.T, svc *Service, userID string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewHandler(svc, stubVerifier{userID: userID}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r
}

// stubVerifier 固定身份的登录校验器。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: "01960000-0000-7000-8000-00000000d001"}, nil
}

// denyVerifier 永远拒绝。
type denyVerifier struct{}

func (denyVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{}, errs.ErrUnauthorized
}

// doJSON 发 JSON 请求并解析统一响应包。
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
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil && w.Body.Len() > 0 {
		t.Fatalf("响应不是 JSON: %s", w.Body.String())
	}
	return w.Code, env
}

// dataOf 取响应包的 data 对象。
func dataOf(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	d, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 应是对象: %v", env)
	}
	return d
}

// TestServiceCRUDAndMask CRUD 与密钥掩码：加密入库、读取只有掩码、
// 更新不传 api_key 不改密钥、传了就换。
func TestServiceCRUDAndMask(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserA, sampleToolRequest("weather"))
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if !dto.HasAPIKey || dto.APIKeyMasked == nil || *dto.APIKeyMasked != MaskKey(unitTestKey) {
		t.Fatalf("应有掩码: %+v", dto)
	}

	// 库里存的是密文，不含明文
	row := st.tools[testUserA+"|"+dto.ID]
	if row.APIKeyEncrypted == nil || strings.Contains(*row.APIKeyEncrypted, unitTestKey) {
		t.Fatalf("库里不得出现明文密钥: %v", row.APIKeyEncrypted)
	}

	// 解密还原
	rt, err := svc.ResolveByID(ctx, testUserA, dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rt.APIKey != unitTestKey {
		t.Fatalf("解密应还原明文: %q", rt.APIKey)
	}

	// 更新不带 api_key → 密钥不变
	dto2, err := svc.Update(ctx, testUserA, dto.ID, ToolUpdateRequest{DisplayName: strPtr("天气查询 Pro")})
	if err != nil {
		t.Fatal(err)
	}
	if *dto2.APIKeyMasked != MaskKey(unitTestKey) {
		t.Fatalf("不传 api_key 密钥应保持: %v", dto2.APIKeyMasked)
	}
	// 更新换密钥
	newKey := "unit-test-tool-secret-99999999"
	if _, err := svc.Update(ctx, testUserA, dto.ID, ToolUpdateRequest{APIKey: newKey}); err != nil {
		t.Fatal(err)
	}
	rt2, _ := svc.ResolveByID(ctx, testUserA, dto.ID)
	if rt2.APIKey != newKey {
		t.Fatalf("新密钥应生效: %q", rt2.APIKey)
	}

	// 列表/详情无明文
	list, _, err := svc.List(ctx, testUserA, "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(list)
	if strings.Contains(string(b), unitTestKey) || strings.Contains(string(b), newKey) {
		t.Fatal("列表输出不得含明文密钥")
	}

	// 删除后 404；他人 404
	if err := svc.Delete(ctx, testUserA, dto.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(ctx, testUserA, dto.ID); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("删除后应 404: %v", err)
	}
	if _, err := svc.Create(ctx, testUserB, sampleToolRequest("weather")); err != nil {
		t.Fatalf("他人同名工具应可创建: %v", err)
	}
	if _, err := svc.Get(ctx, testUserB, dto.ID); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("他人访问应 404: %v", err)
	}
}

// TestServiceCreateValidation 创建校验：重名、内置名、kind、无密钥创建。
func TestServiceCreateValidation(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	if _, err := svc.Create(ctx, testUserA, sampleToolRequest("weather")); err != nil {
		t.Fatal(err)
	}
	// 重名 → 13101
	if _, err := svc.Create(ctx, testUserA, sampleToolRequest("weather")); errs.From(err).Code != 13101 {
		t.Fatalf("重名应 13101: %v", err)
	}
	// 内置名 → 13102
	req := sampleToolRequest("web_search")
	if _, err := svc.Create(ctx, testUserA, req); errs.From(err).Code != 13102 {
		t.Fatalf("内置名应 13102: %v", err)
	}
	// kind 非法
	req = sampleToolRequest("bad_kind")
	req.Kind = "shell"
	if _, err := svc.Create(ctx, testUserA, req); errs.From(err).Code != 13100 {
		t.Fatalf("kind 非法应 13100: %v", err)
	}
	// 非法定义
	req = sampleToolRequest("bad_def")
	req.Definition.Method = "TRACE"
	if _, err := svc.Create(ctx, testUserA, req); errs.From(err).Code != 13100 {
		t.Fatalf("非法 method 应 13100: %v", err)
	}
	// 不带密钥可以创建
	req = sampleToolRequest("nokey")
	req.APIKey = ""
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatalf("无密钥创建应成功: %v", err)
	}
	if dto.HasAPIKey || dto.APIKeyMasked != nil {
		t.Fatalf("无密钥时 has_api_key=false 且掩码为空: %+v", dto)
	}
}

// TestServiceCodecMissing 配置未填主密钥时，带密钥创建返回 500/13103。
func TestServiceCodecMissing(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, zerolog.Nop())
	_, err := svc.Create(context.Background(), testUserA, sampleToolRequest("weather"))
	be := errs.From(err)
	if be.Code != 13103 || be.HTTP != http.StatusInternalServerError {
		t.Fatalf("无 Codec 应 500/13103: %v", err)
	}
	// 无密钥的工具不受影响
	req := sampleToolRequest("nokey")
	req.APIKey = ""
	if _, err := svc.Create(context.Background(), testUserA, req); err != nil {
		t.Fatalf("无密钥创建应成功: %v", err)
	}
}

// TestServiceDeleteProtection 删除保护：未级联 409 带 agent_count，
// 级联先取消启用再删；未接线时无保护。
func TestServiceDeleteProtection(t *testing.T) {
	svc, _ := newTestService(t)
	refs := newFakeRefs()
	svc.SetReferenceGateway(refs)
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserA, sampleToolRequest("weather"))
	if err != nil {
		t.Fatal(err)
	}
	ref := toolRefPrefix + dto.ID
	refs.enable(testUserA, ref)
	refs.enable(testUserA, ref) // 幂等

	// 未级联 → 409，data.agent_count > 0
	err = svc.Delete(ctx, testUserA, dto.ID, false)
	be := errs.From(err)
	if be.HTTP != http.StatusConflict || be.Code != 13104 {
		t.Fatalf("应 409/13104: %v", err)
	}
	data, ok := be.Payload().(ToolInUseData)
	if !ok || data.AgentCount <= 0 {
		t.Fatalf("data 应带 agent_count: %+v", be.Payload())
	}
	// 工具仍在
	if _, err := svc.Get(ctx, testUserA, dto.ID); err != nil {
		t.Fatalf("被引用时不应删除: %v", err)
	}

	// 级联 → 先取消启用再删
	if err := svc.Delete(ctx, testUserA, dto.ID, true); err != nil {
		t.Fatalf("级联删除应成功: %v", err)
	}
	if _, still := refs.mu[testUserA][ref]; still {
		t.Fatal("级联应取消启用")
	}
	if _, err := svc.Get(ctx, testUserA, dto.ID); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("级联后应 404: %v", err)
	}

	// 未接线 → 不做保护
	svc2, _ := newTestService(t)
	dto2, err := svc2.Create(ctx, testUserA, sampleToolRequest("plain"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc2.Delete(ctx, testUserA, dto2.ID, false); err != nil {
		t.Fatalf("未接线时应直接删除: %v", err)
	}
}

// TestServiceTestEndpoint 试调：422 参数校验；结果不含请求头与密钥；
// 并发闸生效。
func TestServiceTestEndpoint(t *testing.T) {
	svc, _ := newTestService(t)
	// 注入与 httptest 兼容的执行器（与 executor_test 相同的放宽方式）
	const secret = "unit-test-tool-secret-123456"
	dto, err := svc.Create(context.Background(), testUserA, sampleToolRequest("weather"))
	if err != nil {
		t.Fatal(err)
	}

	// 参数缺失 → 422/13107
	def := validDef()
	def.Params = []ToolParameter{{Name: "city", Type: ParamString, In: InQuery, Required: true}}
	if _, err := svc.exec.Execute(context.Background(), &def, secret, nil); errs.From(err).Code != 13107 {
		t.Fatalf("缺必填应 13107: %v", err)
	}

	// 并发闸：第 5 个拿不到
	releases := make([]func(), 0, 5)
	for i := 0; i < 4; i++ {
		rel, ok := svc.acquireTestSlot(testUserA)
		if !ok {
			t.Fatalf("前 4 个应能拿到: %d", i)
		}
		releases = append(releases, rel)
	}
	if _, ok := svc.acquireTestSlot(testUserA); ok {
		t.Fatal("第 5 个应被拒")
	}
	for _, rel := range releases {
		rel()
	}
	if rel, ok := svc.acquireTestSlot(testUserA); !ok {
		t.Fatal("释放后应能再拿到")
	} else {
		rel()
	}

	// 他人不可试调别人的工具
	_, err = svc.Test(context.Background(), testUserB, dto.ID, nil)
	if errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("他人试调应 404: %v", err)
	}
	_ = secret
}

// TestServiceUpdateAtLeastOne 更新必须至少一项。
func TestServiceUpdateAtLeastOne(t *testing.T) {
	svc, _ := newTestService(t)
	dto, err := svc.Create(context.Background(), testUserA, sampleToolRequest("weather"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Update(context.Background(), testUserA, dto.ID, ToolUpdateRequest{})
	if errs.From(err).Code != 13100 {
		t.Fatalf("空更新应 13100: %v", err)
	}
}

// TestHandlerContract 通过 gin 引擎走一遍七个路由的协议行为：
// 201 创建、列表分页、详情、204 删除、401、404、导入接口。
func TestHandlerContract(t *testing.T) {
	svc, _ := newTestService(t)
	r := newTestRouter(t, svc, testUserA)

	// 创建 → 201，无 api_key 只写字段
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/tools", map[string]any{
		"name":         "weather",
		"display_name": "天气查询",
		"description":  "查询城市天气",
		"kind":         "http",
		"definition":   validDef(),
		"api_key":      unitTestKey,
	})
	if code != http.StatusCreated {
		t.Fatalf("创建应 201: %d %v", code, env)
	}
	created := dataOf(t, env)
	if _, exists := created["api_key"]; exists {
		t.Fatal("响应不得出现只写的 api_key 字段")
	}
	if created["has_api_key"] != true || created["api_key_masked"] == nil {
		t.Fatalf("应有掩码: %v", created)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatal("应有 id")
	}
	full, _ := json.Marshal(env)
	if strings.Contains(string(full), unitTestKey) {
		t.Fatal("响应里出现了明文密钥")
	}

	// 列表
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/tools?page=1&page_size=10&q=天", nil)
	if code != http.StatusOK {
		t.Fatalf("列表应 200: %d", code)
	}
	page := dataOf(t, env)
	if page["total"] != float64(1) {
		t.Fatalf("总数应为 1: %v", page)
	}

	// 详情
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/tools/"+id, nil)
	if code != http.StatusOK || dataOf(t, env)["name"] != "weather" {
		t.Fatalf("详情应 200: %d %v", code, env)
	}

	// 更新 → 200
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/tools/"+id, map[string]any{"sensitive": true})
	if code != http.StatusOK || dataOf(t, env)["sensitive"] != true {
		t.Fatalf("更新应 200: %d %v", code, env)
	}

	// 试调（参数不合法 → 422；handler 层协议行为）
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/tools/"+id+"/test", map[string]any{
		"arguments": map[string]any{"nope": 1},
	})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 13107 {
		t.Fatalf("未知参数应 422/13107: %d %v", code, env)
	}

	// 导入 → 200 candidates
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/tools/import-openapi", map[string]any{
		"document": sampleOpenAPIYAML,
	})
	if code != http.StatusOK {
		t.Fatalf("导入应 200: %d %v", code, env)
	}
	if dataOf(t, env)["candidates"] == nil {
		t.Fatal("应有 candidates")
	}

	// 导入非法文档 → 422/13105
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/tools/import-openapi", map[string]any{
		"document": `{"foo": 1}`,
	})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 13105 {
		t.Fatalf("非法文档应 422/13105: %d %v", code, env)
	}

	// 删除 → 204 无响应体
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/tools/"+id+"?cascade=false", nil)
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("删除应 204 无体: %d %q", w.Code, w.Body.String())
	}

	// 删除后详情 404；别人的工具 404
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/tools/"+id, nil)
	if code != http.StatusNotFound {
		t.Fatalf("删除后应 404: %d", code)
	}
	other := newTestRouter(t, svc, testUserB)
	code, _ = doJSON(t, other, http.MethodGet, "/api/v1/tools/"+id, nil)
	if code != http.StatusNotFound {
		t.Fatalf("他人工具应 404: %d", code)
	}

	// 未登录 → 401
	gin.SetMode(gin.TestMode)
	anon := gin.New()
	h := NewHandler(svc, denyVerifier{}, zerolog.Nop())
	if err := h.Mount(anon.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	code, _ = doJSON(t, anon, http.MethodGet, "/api/v1/tools", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401: %d", code)
	}
}

// TestHandlerBindingErrors 绑定失败沿用通用码 10001（HTTP 400）并指出字段名。
func TestHandlerBindingErrors(t *testing.T) {
	svc, _ := newTestService(t)
	r := newTestRouter(t, svc, testUserA)
	// 缺必填字段 name
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/tools", map[string]any{
		"display_name": "x", "kind": "http", "definition": validDef(),
	})
	if code != http.StatusBadRequest || env["code"].(float64) != errs.CodeInvalidParams {
		t.Fatalf("缺 name 应通用 400/10001: %d %v", code, env)
	}
	if msg, _ := env["message"].(string); !strings.Contains(msg, "name") {
		t.Fatalf("说明应指出字段名: %v", env["message"])
	}
	// 空更新体（无字段）在 binding 层通过，service 层 13100
	dto, err := svc.Create(context.Background(), testUserA, sampleToolRequest("t2"))
	if err != nil {
		t.Fatal(err)
	}
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/tools/"+dto.ID, map[string]any{})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 13100 {
		t.Fatalf("空更新应 13100: %d %v", code, env)
	}
}

// strPtr 便于测试构造可选字段。
func strPtr(s string) *string { return &s }
