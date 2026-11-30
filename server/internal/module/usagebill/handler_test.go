package usagebill

// HTTP 层用例：路由挂载、登录校验与统一响应包形状（业务码 11700 的 404）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// okVerifier 永远通过，身份固定为指定用户。
type okVerifier struct{ userID string }

func (v okVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID}, nil
}

// newFixture 组装带 gin 路由的处理器测试装置（假仓储 + 归属放行的网关）。
func newFixture(t *testing.T, st *fakeStore, conv ConversationGateway) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := NewService(st, nil, nil, conv, nil, nopLogger())
	h := NewHandler(svc, okVerifier{userID: testUserID}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r
}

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

// TestHandlerBillingStatus 状态接口返回统一响应包。
func TestHandlerBillingStatus(t *testing.T) {
	st := newFakeStore()
	probedAt := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	st.states[testProvID] = &usagex.BillingProviderState{
		ProviderID: testProvID, Supported: true, Currency: "CNY", LastSyncedAt: &probedAt,
	}
	r := newFixture(t, st, nil)
	code, env := doGet(t, r, "/api/v1/usage/billing/status")
	if code != http.StatusOK || env["code"] != float64(0) {
		t.Fatalf("应 200/0，得到 %d %v", code, env)
	}
	data, _ := env["data"].(map[string]any)
	providers, _ := data["providers"].([]any)
	if len(providers) != 0 {
		t.Fatalf("无渠道时应为空数组：%v", data)
	}
}

// TestHandlerConversationSummary 摘要接口的 200 形状。
func TestHandlerConversationSummary(t *testing.T) {
	st := newFakeStore()
	st.session = usagex.SessionBillingSummary{
		InputTokens: 120, OutputTokens: 30, Cost: "0.045000",
		BilledCalls: 1, UnbilledCalls: 1,
	}
	r := newFixture(t, st, fakeConv{found: true})
	code, env := doGet(t, r, "/api/v1/usage/conversations/"+testConvID+"/summary")
	if code != http.StatusOK || env["code"] != float64(0) {
		t.Fatalf("应 200/0，得到 %d %v", code, env)
	}
	data, _ := env["data"].(map[string]any)
	if data["cost"] != "0.045" || data["billed_calls"] != float64(1) || data["unbilled_calls"] != float64(1) {
		t.Fatalf("汇总字段不对：%v", data)
	}
	if data["input_tokens"] != float64(120) || data["output_tokens"] != float64(30) {
		t.Fatalf("token 字段不对：%v", data)
	}
}

// TestHandlerConversationSummaryNotFound 别人的会话：404 + 业务码 11700。
func TestHandlerConversationSummaryNotFound(t *testing.T) {
	r := newFixture(t, newFakeStore(), fakeConv{found: false})
	code, env := doGet(t, r, "/api/v1/usage/conversations/"+testConvID+"/summary")
	if code != http.StatusNotFound {
		t.Fatalf("应 404，得到 %d：%v", code, env)
	}
	if env["code"] != float64(11700) {
		t.Fatalf("业务码应 11700：%v", env)
	}
	if msg, _ := env["message"].(string); msg == "" {
		t.Fatalf("应有中文说明：%v", env)
	}
}

// TestHandlerUnauthorized 未登录 401。
func TestHandlerUnauthorized(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := NewService(newFakeStore(), nil, nil, nil, nil, nopLogger())
	h := NewHandler(svc, denyVerifier{}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/billing/status", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("应 401，得到 %d", w.Code)
	}
}

// denyVerifier 模拟令牌校验失败。
type denyVerifier struct{}

func (denyVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{}, errs.ErrUnauthorized
}
