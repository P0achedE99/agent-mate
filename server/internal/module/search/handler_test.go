package search

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

// handler_test.go：HTTP 层用例——路由挂载与查询参数校验（空白/超长 q、
// 非法 types、越界 limit → 422/14201）与 200 成功形状。聚合逻辑在
// service_test.go。

// stubVerifier 给 handler 测试固定登录态。
type stubVerifier struct {
	userID string
}

func (s stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: s.userID, DeviceID: "device-test"}, nil
}

// newHandlerFixture 组装带一个假搜索器的 handler 与路由。
func newHandlerFixture(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := NewHandler(newTestService(&fakeSearcher{
		typ:  TypeAgent,
		hits: []Hit{hit("a1", "智能体", base)},
	}), stubVerifier{userID: "u1"}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r
}

// doGet 发 GET 请求并解析统一响应包。
func doGet(t *testing.T, r *gin.Engine, path string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	return w.Code, env
}

func expect422(t *testing.T, path, why string) {
	t.Helper()
	r := newHandlerFixture(t)
	code, env := doGet(t, r, path)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("%s 应 422，得到 %d: %v", why, code, env)
	}
	if int(env["code"].(float64)) != 14201 {
		t.Fatalf("%s 应返回业务码 14201: %v", why, env)
	}
}

func TestHandlerSearchBlankQuery422(t *testing.T) {
	expect422(t, "/api/v1/search?q=", "空 q")
	expect422(t, "/api/v1/search?q=%20%20", "纯空白 q")
}

func TestHandlerSearchOverlongQuery422(t *testing.T) {
	// 201 个汉字（URL 编码后由 gin 解码）
	expect422(t, "/api/v1/search?q="+strings.Repeat("%E9%95%BF", 201), "超长 q")
}

func TestHandlerSearchInvalidTypes422(t *testing.T) {
	expect422(t, "/api/v1/search?q=%E8%AF%8D&types=agent,bogus", "types 含非法值")
	expect422(t, "/api/v1/search?q=%E8%AF%8D&types=agent,", "types 含空段")
}

func TestHandlerSearchLimitInvalid422(t *testing.T) {
	expect422(t, "/api/v1/search?q=%E8%AF%8D&limit=abc", "limit 非整数")
	expect422(t, "/api/v1/search?q=%E8%AF%8D&limit=0", "limit=0")
	expect422(t, "/api/v1/search?q=%E8%AF%8D&limit=51", "limit=51")
}

func TestHandlerSearchOK(t *testing.T) {
	r := newHandlerFixture(t)
	code, env := doGet(t, r, "/api/v1/search?q=%E8%AF%8D&types=agent&limit=10")
	if code != http.StatusOK {
		t.Fatalf("合法请求应 200，得到 %d: %v", code, env)
	}
	if int(env["code"].(float64)) != 0 {
		t.Fatalf("业务码应为 0: %v", env)
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 应是对象: %v", env)
	}
	if data["query"] != "词" {
		t.Fatalf("query 应回显: %v", data)
	}
	results, ok := data["results"].([]any)
	if !ok || len(results) != 1 {
		t.Fatalf("results 应有 1 条: %v", data)
	}
	item := results[0].(map[string]any)
	for _, key := range []string{"type", "id", "title", "snippet", "knowledge_base_id",
		"message_id", "created_at", "updated_at"} {
		if _, ok := item[key]; !ok {
			t.Fatalf("SearchItem 缺少字段 %s: %v", key, item)
		}
	}
	if item["type"] != TypeAgent {
		t.Fatalf("type 应为 agent: %v", item)
	}
}

func TestHandlerSearchDefaultLimitAndAllTypes(t *testing.T) {
	// 不带 types 与 limit：默认搜全部、每类 20 条，正常 200
	r := newHandlerFixture(t)
	code, env := doGet(t, r, "/api/v1/search?q=%E8%AF%8D")
	if code != http.StatusOK {
		t.Fatalf("省略可选参数应 200，得到 %d: %v", code, env)
	}
}

func TestHandlerSearchRequiresAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewHandler(newTestService(), stubVerifier{userID: "u1"}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=词", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，得到 %d: %s", w.Code, w.Body.String())
	}
}
