package mcp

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
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// handler_test.go：HTTP 层用例——路由形状、状态码、统一响应包、未登录
// 拒绝。业务逻辑在 service_test.go / discover_test.go 覆盖。

// TestHandlerRoutes 端到端走一遍六个操作的状态码与响应包形状。
func TestHandlerRoutes(t *testing.T) {
	svc, _ := newTestService(t)
	r := newTestRouter(t, svc, testUserA)

	// 创建 → 201
	code, env := doJSON(t, r, "POST", "/api/v1/mcp-servers", sampleCreate("fs"))
	if code != 201 {
		t.Fatalf("创建应 201: %d %v", code, env)
	}
	data := dataOf(t, env)
	id, _ := data["id"].(string)
	if id == "" || data["transport"] != TransportStreamableHTTP || data["status"] != StatusNeverConnected {
		t.Fatalf("创建响应形状不对: %v", data)
	}
	if _, ok := data["has_auth_header"].(bool); !ok {
		t.Fatalf("缺 has_auth_header: %v", data)
	}

	// 重名 → 422/13601
	code, env = doJSON(t, r, "POST", "/api/v1/mcp-servers", sampleCreate("fs"))
	if code != 422 || env["code"] != float64(13601) {
		t.Fatalf("重名应 422/13601: %d %v", code, env)
	}

	// URL 不合法 → 422/13600
	bad := sampleCreate("bad")
	bad.URL = "ftp://x.example.com"
	code, env = doJSON(t, r, "POST", "/api/v1/mcp-servers", bad)
	if code != 422 || env["code"] != float64(13600) {
		t.Fatalf("URL 不合法应 422/13600: %d %v", code, env)
	}

	// 列表 → 200 分页
	code, env = doJSON(t, r, "GET", "/api/v1/mcp-servers?page=1&page_size=10", nil)
	if code != 200 {
		t.Fatalf("列表应 200: %d", code)
	}
	list := dataOf(t, env)
	if total, _ := list["total"].(float64); total != 1 {
		t.Fatalf("total 应为 1: %v", list)
	}

	// 详情 → 200
	code, env = doJSON(t, r, "GET", "/api/v1/mcp-servers/"+id, nil)
	if code != 200 || dataOf(t, env)["name"] != "fs" {
		t.Fatalf("详情应 200: %d %v", code, env)
	}

	// 修改 → 200
	newDesc := "改过的描述"
	code, env = doJSON(t, r, "PATCH", "/api/v1/mcp-servers/"+id,
		McpServerUpdateRequest{Description: &newDesc})
	if code != 200 || dataOf(t, env)["description"] != newDesc {
		t.Fatalf("修改应 200: %d %v", code, env)
	}

	// 他人不可见：404
	rB := newTestRouter(t, svc, testUserB)
	code, _ = doJSON(t, rB, "GET", "/api/v1/mcp-servers/"+id, nil)
	if code != 404 {
		t.Fatalf("他人访问应 404: %d", code)
	}

	// 删除 → 204 无响应体
	code, _ = doJSON(t, r, "DELETE", "/api/v1/mcp-servers/"+id, nil)
	if code != 204 {
		t.Fatalf("删除应 204: %d", code)
	}
}

// TestHandlerDeleteConflictEnvelope 被引用删除时 409 且 data 带 agent_count。
func TestHandlerDeleteConflictEnvelope(t *testing.T) {
	svc, _ := newTestService(t)
	refs := newFakeRefs()
	svc.SetReferenceGateway(refs)
	r := newTestRouter(t, svc, testUserA)

	code, env := doJSON(t, r, "POST", "/api/v1/mcp-servers", sampleCreate("fs"))
	id, _ := dataOf(t, env)["id"].(string)
	refs.enable(testUserA, id)

	code, env = doJSON(t, r, "DELETE", "/api/v1/mcp-servers/"+id, nil)
	if code != 409 || env["code"] != float64(13604) {
		t.Fatalf("被引用删除应 409/13604: %d %v", code, env)
	}
	d, ok := env["data"].(map[string]any)
	if !ok || d["agent_count"] != float64(1) {
		t.Fatalf("data.agent_count 应为 1: %v", env["data"])
	}

	// cascade=true → 204
	code, _ = doJSON(t, r, "DELETE", "/api/v1/mcp-servers/"+id+"?cascade=true", nil)
	if code != 204 {
		t.Fatalf("级联删除应 204: %d", code)
	}
}

// TestHandlerDiscoverRoute 发现路由：成功 200 + status=ok；发现失败也是
// 200 + status=error（不进状态码）。
func TestHandlerDiscoverRoute(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{
		pages: [][]wireToolJSON{{{Name: "t", InputSchema: json.RawMessage(`{"type":"object"}`)}}},
	})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)
	r := newTestRouter(t, svc, testUserA)

	createReq := sampleCreate("fs")
	createReq.URL = publicStyleURL(t, up.URL)
	code, env := doJSON(t, r, "POST", "/api/v1/mcp-servers", createReq)
	id, _ := dataOf(t, env)["id"].(string)

	code, env = doJSON(t, r, "POST", "/api/v1/mcp-servers/"+id+"/discover", nil)
	if code != 200 {
		t.Fatalf("发现成功应 200: %d %v", code, env)
	}
	if dataOf(t, env)["status"] != StatusOK {
		t.Fatalf("发现后应为 ok: %v", dataOf(t, env))
	}

	// 服务器变脸回错：仍 200 + status=error（失败不进状态码）
	up.setToolsError()
	code, env = doJSON(t, r, "POST", "/api/v1/mcp-servers/"+id+"/discover", nil)
	if code != 200 {
		t.Fatalf("发现失败也应 200: %d %v", code, env)
	}
	if dataOf(t, env)["status"] != StatusError {
		t.Fatalf("应为 error: %v", dataOf(t, env))
	}
	le, _ := dataOf(t, env)["last_error"].(string)
	if le == "" || strings.Contains(le, unitTestHeader) {
		t.Fatalf("last_error 应有中文原因且不含鉴权头: %q", le)
	}
}

// TestHandlerUnauthenticated 未登录一律 401。
func TestHandlerUnauthenticated(t *testing.T) {
	svc, _ := newTestService(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewHandler(svc, denyVerifier{}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/mcp-servers"},
		{"POST", "/api/v1/mcp-servers"},
		{"GET", "/api/v1/mcp-servers/01960000-0000-7000-8000-000000000001"},
		{"PATCH", "/api/v1/mcp-servers/01960000-0000-7000-8000-000000000001"},
		{"DELETE", "/api/v1/mcp-servers/01960000-0000-7000-8000-000000000001"},
		{"POST", "/api/v1/mcp-servers/01960000-0000-7000-8000-000000000001/discover"},
	} {
		code, _ := doJSON(t, r, tc.method, tc.path, sampleCreate("x"))
		if code != 401 {
			t.Fatalf("%s %s 未登录应 401: %d", tc.method, tc.path, code)
		}
	}
}

// denyVerifier 永远拒绝。
type denyVerifier struct{}

func (denyVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{}, errs.ErrUnauthorized
}

// TestHandlerBindErrors 绑定期错误的状态码口径（契约 13600/422）：字段级
// 校验失败（缺失、类型不对）用模块码 13600；请求体不是合法 JSON（语法
// 错误、缺请求体）保留通用 400/10001。此前全部走 400/10001，与契约不符。
func TestHandlerBindErrors(t *testing.T) {
	svc, _ := newTestService(t)
	r := newTestRouter(t, svc, testUserA)

	// 请求体不是合法 JSON：400/10001
	code, env := doRaw(t, r, "POST", "/api/v1/mcp-servers", "{not-json")
	if code != 400 || env["code"] != float64(errs.CodeInvalidParams) {
		t.Fatalf("非法 JSON 应 400/10001: %d %v", code, env)
	}

	// 缺请求体：400/10001
	code, env = doRaw(t, r, "POST", "/api/v1/mcp-servers", "")
	if code != 400 || env["code"] != float64(errs.CodeInvalidParams) {
		t.Fatalf("缺请求体应 400/10001: %d %v", code, env)
	}

	// 字段类型不对（name 给了数字）：422/13600
	code, env = doRaw(t, r, "POST", "/api/v1/mcp-servers", `{"name":123,"transport":"streamable_http","url":"https://mcp.example.com"}`)
	if code != 422 || env["code"] != float64(13600) {
		t.Fatalf("类型不对应 422/13600: %d %v", code, env)
	}

	// 缺必填字段：422/13600
	code, env = doRaw(t, r, "POST", "/api/v1/mcp-servers", `{"name":"fs"}`)
	if code != 422 || env["code"] != float64(13600) {
		t.Fatalf("缺必填字段应 422/13600: %d %v", code, env)
	}
}

// doRaw 发原文请求体（不经 json.Marshal），返回状态码与响应包。
func doRaw(t *testing.T, r *gin.Engine, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, path, strings.NewReader(body))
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
