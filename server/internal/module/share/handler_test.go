// Handler 层单元测试：路由、状态码、业务码、登录要求、no-store 与
// 响应体里 token 的出现约束。不连数据库。
package share

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// newTestRouter 组装带 stub 鉴权器与可注入限流器的路由。
func newTestRouter(userID string, lim IPLimiter) (*gin.Engine, *fakeRepo, *fakeGateway, *Service) {
	gin.SetMode(gin.TestMode)
	frepo := newFakeRepo()
	frepo.now = func() time.Time { return baseTime }
	gw := newFakeGateway()
	seedConversation(gw, "conv-1")
	ag := &fakeAgents{names: map[string]string{"agent-1": "测试智能体"}}
	svc := NewService(frepo, gw, ag, lim, zerolog.Nop())
	svc.now = func() time.Time { return baseTime }
	r := gin.New()
	h := NewHandler(svc, stubVerifier{userID: userID}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		panic(err)
	}
	return r, frepo, gw, svc
}

// do 发一个请求并返回响应记录器。
func do(r *gin.Engine, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// envelopeOf 解析统一响应包（code/message/data）。
func envelopeOf(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是统一结构: %v (%s)", err, w.Body.String())
	}
	return env
}

// TestHandlerProtectedRoutesRequireLogin 三条会话分享路由不登录一律 401。
func TestHandlerProtectedRoutesRequireLogin(t *testing.T) {
	r, _, _, _ := newTestRouter("user-1", nil)
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/v1/conversations/conv-1/share"},
		{"GET", "/api/v1/conversations/conv-1/share"},
		{"DELETE", "/api/v1/conversations/conv-1/share"},
	} {
		w := do(r, tc.method, tc.path, "", "")
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 未登录应 401，实际 %d", tc.method, tc.path, w.Code)
		}
	}
}

// TestHandlerCreateShare201 创建成功 201：data 里有 token 与 path，
// 信封 code 为 0；默认 7 天；非法天数 422/14301。
func TestHandlerCreateShare201(t *testing.T) {
	r, frepo, _, _ := newTestRouter("user-1", nil)

	w := do(r, "POST", "/api/v1/conversations/conv-1/share", "tok-1", `{"expires_in_days":7}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("创建应 201，实际 %d (%s)", w.Code, w.Body.String())
	}
	env := envelopeOf(t, w)
	if env["code"].(float64) != errs.CodeOK {
		t.Fatalf("信封 code 应为 0")
	}
	data, _ := env["data"].(map[string]any)
	if data["token"] == "" || data["path"] != SharePathTemplate || data["is_active"] != true {
		t.Fatalf("data 缺 token/path/is_active: %v", data)
	}
	if data["id"] == "" || data["created_at"] == "" || data["expires_at"] == nil {
		t.Fatalf("data 缺状态字段: %v", data)
	}
	// 快照元数据：创建即固化（时刻与消息条数）
	if data["snapshot_at"] == nil {
		t.Fatalf("创建响应应带 snapshot_at: %v", data)
	}
	if count, ok := data["message_count"].(float64); !ok || count < 0 {
		t.Fatalf("创建响应应带 message_count: %v", data)
	}
	if len(frepo.shares) != 1 {
		t.Fatalf("应写入一行")
	}

	// 请求体整体省略：默认 7 天
	w = do(r, "POST", "/api/v1/conversations/conv-1/share", "tok-1", "")
	if w.Code != http.StatusCreated {
		t.Fatalf("省略请求体应 201，实际 %d (%s)", w.Code, w.Body.String())
	}
	expires := frepo.shares[len(frepo.shares)-1].ExpiresAt
	if expires == nil || !expires.Equal(baseTime.AddDate(0, 0, 7)) {
		t.Fatalf("缺省应 7 天有效，实际 %v", expires)
	}

	// 非法天数：422 / 14301
	w = do(r, "POST", "/api/v1/conversations/conv-1/share", "tok-1", `{"expires_in_days":5}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("非法天数应 422，实际 %d", w.Code)
	}
	if int(envelopeOf(t, w)["code"].(float64)) != 14301 {
		t.Fatalf("非法天数业务码应 14301")
	}
}

// TestHandlerStatusNoTokenField 状态响应不含 token 字段（无法拼出链接）；
// 从未创建过时 404。
func TestHandlerStatusNoTokenField(t *testing.T) {
	r, _, _, _ := newTestRouter("user-1", nil)

	// 从未创建过：404
	w := do(r, "GET", "/api/v1/conversations/conv-1/share", "tok-1", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("从未创建过应 404，实际 %d", w.Code)
	}

	// 先创建一次再查状态
	do(r, "POST", "/api/v1/conversations/conv-1/share", "tok-1", `{"expires_in_days":1}`)
	w = do(r, "GET", "/api/v1/conversations/conv-1/share", "tok-1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("状态查询应 200，实际 %d", w.Code)
	}
	env := envelopeOf(t, w)
	data, _ := env["data"].(map[string]any)
	if _, has := data["token"]; has {
		t.Fatalf("状态响应不应含 token 字段")
	}
	if data["path"] != SharePathTemplate || data["is_active"] != true || data["revoked_at"] != nil {
		t.Fatalf("状态字段不符: %v", data)
	}
}

// TestHandlerRevoke204 撤销返回 204 且幂等；别人的会话 404。
func TestHandlerRevoke204(t *testing.T) {
	r, _, _, _ := newTestRouter("user-1", nil)
	do(r, "POST", "/api/v1/conversations/conv-1/share", "tok-1", "")
	for i := 0; i < 2; i++ {
		w := do(r, "DELETE", "/api/v1/conversations/conv-1/share", "tok-1", "")
		if w.Code != http.StatusNoContent {
			t.Fatalf("撤销应 204，实际 %d", w.Code)
		}
	}
	// 别人的会话
	r2, _, _, _ := newTestRouter("user-2", nil)
	w := do(r2, "DELETE", "/api/v1/conversations/conv-1/share", "tok-2", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("别人的会话撤销应 404，实际 %d", w.Code)
	}
	w = do(r2, "POST", "/api/v1/conversations/conv-1/share", "tok-2", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("别人的会话创建应 404，实际 %d", w.Code)
	}
}

// TestHandlerPublicRead 公开读取：不需要登录、no-store、字段齐全；
// 不存在的 token 404；已撤销 410/14302；超限 429。
func TestHandlerPublicRead(t *testing.T) {
	r, _, _, _ := newTestRouter("user-1", nil)
	w := do(r, "POST", "/api/v1/conversations/conv-1/share", "tok-1", `{"expires_in_days":30}`)
	var env map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	token := env["data"].(map[string]any)["token"].(string)

	// 不带 Authorization 也放行（公开路由），带 no-store
	w = do(r, "GET", "/api/v1/shares/"+token, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("公开读取应 200，实际 %d (%s)", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("公开读取应带 Cache-Control: no-store")
	}
	env = envelopeOf(t, w)
	data := env["data"].(map[string]any)
	if data["title"] != "测试会话" || data["agent_name"] != "测试智能体" || data["expires_at"] == nil || data["messages"] == nil {
		t.Fatalf("快照字段不符: %v", data)
	}
	if data["snapshot_at"] == nil {
		t.Fatalf("快照响应应带固化时刻 snapshot_at: %v", data)
	}
	// 公开响应里没有思考过程与工具调用记录（整个响应体不含这两个键）
	if strings.Contains(w.Body.String(), "reasoning_content") || strings.Contains(w.Body.String(), "tool_calls") {
		t.Fatalf("公开响应不应包含 reasoning_content/tool_calls: %s", w.Body.String())
	}

	// 不存在的 token：404
	w = do(r, "GET", "/api/v1/shares/"+strings.Repeat("z", 43), "", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("不存在的 token 应 404，实际 %d", w.Code)
	}

	// 撤销后：410 / 14302
	do(r, "DELETE", "/api/v1/conversations/conv-1/share", "tok-1", "")
	w = do(r, "GET", "/api/v1/shares/"+token, "", "")
	if w.Code != http.StatusGone {
		t.Fatalf("撤销后应 410，实际 %d", w.Code)
	}
	if int(envelopeOf(t, w)["code"].(float64)) != 14302 {
		t.Fatalf("失效业务码应 14302")
	}
}

// TestHandlerPublicReadRateLimited 超限 429（沿用通用限流错误包）。
func TestHandlerPublicReadRateLimited(t *testing.T) {
	r, _, _, _ := newTestRouter("user-1", &stubLimiter{allowed: false})
	w := do(r, "GET", "/api/v1/shares/"+strings.Repeat("z", 43), "", "")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("超限应 429，实际 %d", w.Code)
	}
	if int(envelopeOf(t, w)["code"].(float64)) != errs.CodeRateLimited {
		t.Fatalf("限流业务码应为 %d", errs.CodeRateLimited)
	}
}

// TestPublicReadUsesCreatorIdentity 公开读取以创建者身份调会话网关：
// 归属校验走创建者（user-1），而不是「访客」。
func TestPublicReadUsesCreatorIdentity(t *testing.T) {
	gw := newFakeGateway()
	seedConversation(gw, "conv-1")
	frepo := newFakeRepo()
	frepo.now = func() time.Time { return baseTime }
	svc := NewService(frepo, gw, &fakeAgents{names: map[string]string{"agent-1": "测试智能体"}}, nil, zerolog.Nop())
	svc.now = func() time.Time { return baseTime }
	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 0)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	before := gw.getCalls
	if _, err := svc.PublicRead(context.Background(), "1.2.3.4", dto.Token); err != nil {
		t.Fatalf("公开读取失败: %v", err)
	}
	// 网关被调用且以创建者身份通过（若以别的身份调用会拿到 404）
	if gw.getCalls == before {
		t.Fatalf("公开读取应经会话网关（以创建者身份）")
	}
}
