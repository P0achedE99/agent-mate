package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// handler_test.go：HTTP 层用例——路由形状、状态码、统一响应包、未登录
// 拒绝、入站触发（不需要登录）的行为。业务逻辑在 service_test.go 覆盖。

// stubVerifier 固定身份的登录校验器。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: "01960000-0000-7000-8000-00000000d001"}, nil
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
	req, err := http.NewRequest(method, path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("响应不是 JSON: %v: %s", err, w.Body.String())
		}
	}
	return w.Code, env
}

// doHook 发入站触发请求（不需要登录头），返回状态码与响应包。
func doHook(t *testing.T, r *gin.Engine, token string, body []byte) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest("POST", "/api/v1/hooks/automations", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(hookTokenHeader, token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("响应不是 JSON: %v: %s", err, w.Body.String())
		}
	}
	return w.Code, env
}

// dataOf 取响应包里的 data 对象。
func dataOf(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	d, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("响应包缺 data: %v", env)
	}
	return d
}

// setupRouterWithAutomation 建好路由并创建一个 webhook 触发的自动化，
// 返回（路由, 自动化 ID, 令牌）。
func setupRouterWithAutomation(t *testing.T) (*gin.Engine, string, string) {
	t.Helper()
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	r := newTestRouter(t, svc, testUserA)
	code, env := doJSON(t, r, "POST", "/api/v1/automations", map[string]any{
		"name":     "钩子",
		"agent_id": testAgent,
		"prompt":   "处理外部事件",
		"trigger":  map[string]any{"type": "webhook"},
	})
	if code != 201 {
		t.Fatalf("创建应 201: %d %v", code, env)
	}
	id, _ := dataOf(t, env)["id"].(string)
	token := mustToken(t, toJSONPtr(t, dataOf(t, env)["webhook_token"]))
	return r, id, token
}

// toJSONPtr 把 JSON 响应里的 any 转成字符串指针。
func toJSONPtr(t *testing.T, v any) *string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("webhook_token 应是字符串: %v", v)
	}
	return &s
}

// TestHandlerRoutes 端到端走一遍九个登录态操作的状态码与响应包形状。
func TestHandlerRoutes(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	r := newTestRouter(t, svc, testUserA)

	// 创建（schedule）→ 201
	code, env := doJSON(t, r, "POST", "/api/v1/automations", sampleCreate())
	if code != 201 {
		t.Fatalf("创建应 201: %d %v", code, env)
	}
	id, _ := dataOf(t, env)["id"].(string)
	if _, ok := dataOf(t, env)["next_run_at"]; !ok {
		t.Fatal("创建响应应有 next_run_at")
	}

	// 重名 → 422/13801
	code, env = doJSON(t, r, "POST", "/api/v1/automations", sampleCreate())
	if code != 422 || env["code"] != float64(13801) {
		t.Fatalf("重名应 422/13801: %d %v", code, env)
	}

	// cron 非法 → 422/13802
	bad := sampleCreate()
	bad.Trigger.Cron = "99 9 * * *"
	code, env = doJSON(t, r, "POST", "/api/v1/automations", bad)
	if code != 422 || env["code"] != float64(13802) {
		t.Fatalf("cron 非法应 422/13802: %d %v", code, env)
	}

	// 列表 → 200 分页
	code, env = doJSON(t, r, "GET", "/api/v1/automations?page=1&page_size=10", nil)
	if code != 200 {
		t.Fatalf("列表应 200: %d", code)
	}
	if total, _ := dataOf(t, env)["total"].(float64); total != 1 {
		t.Fatalf("total 应为 1: %v", dataOf(t, env))
	}

	// 详情 → 200
	code, env = doJSON(t, r, "GET", "/api/v1/automations/"+id, nil)
	if code != 200 || dataOf(t, env)["name"] != "每日简报" {
		t.Fatalf("详情应 200: %d %v", code, env)
	}

	// 修改 → 200
	newDesc := "改过的描述"
	code, env = doJSON(t, r, "PATCH", "/api/v1/automations/"+id,
		map[string]any{"description": newDesc})
	if code != 200 || dataOf(t, env)["description"] != newDesc {
		t.Fatalf("修改应 200: %d %v", code, env)
	}

	// 开关 → 200
	code, env = doJSON(t, r, "POST", "/api/v1/automations/"+id+"/toggle",
		map[string]any{"enabled": false})
	if code != 200 || dataOf(t, env)["enabled"] != false {
		t.Fatalf("开关应 200: %d %v", code, env)
	}

	// 手动运行 → 202 + queued 记录
	code, env = doJSON(t, r, "POST", "/api/v1/automations/"+id+"/run", nil)
	if code != 202 || dataOf(t, env)["status"] != RunStatusQueued || dataOf(t, env)["trigger_type"] != RunTriggerManual {
		t.Fatalf("手动运行应 202/queued/manual: %d %v", code, env)
	}

	// 在途时再跑 → 409/13805
	code, env = doJSON(t, r, "POST", "/api/v1/automations/"+id+"/run", nil)
	if code != 409 || env["code"] != float64(13805) {
		t.Fatalf("在途再跑应 409/13805: %d %v", code, env)
	}

	// 运行记录 → 200 分页
	code, env = doJSON(t, r, "GET", "/api/v1/automations/"+id+"/runs", nil)
	if code != 200 {
		t.Fatalf("运行记录应 200: %d", code)
	}
	if total, _ := dataOf(t, env)["total"].(float64); total != 1 {
		t.Fatalf("运行记录 total 应为 1: %v", dataOf(t, env))
	}

	// 他人不可见 → 404（详情与运行记录）
	rB := newTestRouter(t, svc, "01960000-0000-7000-8000-00000000000b")
	code, _ = doJSON(t, rB, "GET", "/api/v1/automations/"+id, nil)
	if code != 404 {
		t.Fatalf("他人访问详情应 404: %d", code)
	}
	code, _ = doJSON(t, rB, "GET", "/api/v1/automations/"+id+"/runs", nil)
	if code != 404 {
		t.Fatalf("他人访问运行记录应 404: %d", code)
	}

	// 删除 → 204 无响应体
	code, _ = doJSON(t, r, "DELETE", "/api/v1/automations/"+id, nil)
	if code != 204 {
		t.Fatalf("删除应 204: %d", code)
	}
}

// TestHandlerHookRoute 入站触发：不需要登录；令牌在请求头；无效令牌
// 404；超限 413/13800；非法 JSON 422/13800；成功 202 + queued 记录。
func TestHandlerHookRoute(t *testing.T) {
	r, _, token := setupRouterWithAutomation(t)

	// 不带 Authorization 也能触发（路由在登录中间件之外）
	code, env := doHook(t, r, token, []byte(`{"event":"done"}`))
	if code != 202 {
		t.Fatalf("入站触发应 202: %d %v", code, env)
	}
	if dataOf(t, env)["status"] != RunStatusQueued || dataOf(t, env)["trigger_type"] != RunTriggerWebhook {
		t.Fatalf("应为 queued/webhook: %v", dataOf(t, env))
	}
	if _, ok := dataOf(t, env)["usage"]; !ok {
		t.Fatal("运行记录响应应有 usage 字段（null）")
	}

	// 错误令牌 → 404
	code, env = doHook(t, r, "wrong-token", []byte(`{}`))
	if code != 404 || env["code"] != float64(errs.CodeNotFound) {
		t.Fatalf("错误令牌应 404/10004: %d %v", code, env)
	}
	// 缺令牌头 → 404（与错误令牌同处置，不给枚举反馈）
	code, env = doHook(t, r, "", []byte(`{}`))
	if code != 404 {
		t.Fatalf("缺令牌应 404: %d %v", code, env)
	}
	// 非法 JSON → 422/13800
	code, env = doHook(t, r, token, []byte(`not-json`))
	if code != 422 || env["code"] != float64(13800) {
		t.Fatalf("非法 JSON 应 422/13800: %d %v", code, env)
	}
	// 超过 64 KiB → 413/13800
	big := make([]byte, maxHookBodyBytes+1)
	for i := range big {
		big[i] = 'a'
	}
	code, env = doHook(t, r, token, big)
	if code != 413 || env["code"] != float64(13800) {
		t.Fatalf("超限应 413/13800: %d %v", code, env)
	}
	// 任意 JSON 值（数组、字符串、数字）都接受
	for _, body := range []string{`[1,2]`, `"str"`, `42`, `null`} {
		code, _ = doHook(t, r, token, []byte(body))
		if code != 202 {
			t.Fatalf("任意 JSON 应接受: %s → %d", body, code)
		}
	}
}

// TestHandlerRequireAuth 登录态接口不带有效令牌一律 401。
func TestHandlerRequireAuth(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	gin.SetMode(gin.TestMode)
	r := gin.New()
	// verifier 对空令牌报未授权
	h := NewHandler(svc, denyVerifier{}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/automations"},
		{"POST", "/api/v1/automations"},
		{"GET", "/api/v1/automations/x"},
		{"PATCH", "/api/v1/automations/x"},
		{"DELETE", "/api/v1/automations/x"},
		{"POST", "/api/v1/automations/x/toggle"},
		{"POST", "/api/v1/automations/x/run"},
		{"GET", "/api/v1/automations/x/runs"},
		{"POST", "/api/v1/automations/x/webhook-token/rotate"},
	} {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(tc.method, tc.path, nil)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 应 401: %d", tc.method, tc.path, w.Code)
		}
	}
	// 入站触发不受影响（不需要登录）
	r2, _, token := setupRouterWithAutomation(t)
	if code, _ := doHook(t, r2, token, []byte(`{}`)); code != 202 {
		t.Fatalf("入站触发不应受登录中间件影响: %d", code)
	}
}

// denyVerifier 恒拒绝的登录校验器。
type denyVerifier struct{}

func (denyVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{}, errs.ErrUnauthorized
}

// TestHandlerRotateRoute 轮换路由：200 + 新令牌明文；schedule 自动化 422/13800。
func TestHandlerRotateRoute(t *testing.T) {
	r, id, oldToken := setupRouterWithAutomation(t)
	code, env := doJSON(t, r, "POST", "/api/v1/automations/"+id+"/webhook-token/rotate", nil)
	if code != 200 {
		t.Fatalf("轮换应 200: %d %v", code, env)
	}
	newToken, _ := dataOf(t, env)["webhook_token"].(string)
	if newToken == "" || newToken == oldToken {
		t.Fatalf("应返回新令牌: %q", newToken)
	}
	// 旧令牌失效
	st2code, _ := doHook(t, r, oldToken, []byte(`{}`))
	if st2code != 404 {
		t.Fatalf("旧令牌应失效: %d", st2code)
	}
}

// TestHandlerToggleValidation 开关缺 enabled → 422/13800。
func TestHandlerToggleValidation(t *testing.T) {
	r, id, _ := setupRouterWithAutomation(t)
	code, env := doJSON(t, r, "POST", "/api/v1/automations/"+id+"/toggle", map[string]any{})
	if code != 422 || env["code"] != float64(13800) {
		t.Fatalf("缺 enabled 应 422/13800: %d %v", code, env)
	}
	// 请求体不是合法 JSON → 通用 400
	req, _ := http.NewRequest("POST", "/api/v1/automations/"+id+"/toggle", strings.NewReader("{bad"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应 400: %d %s", w.Code, w.Body.String())
	}
}
