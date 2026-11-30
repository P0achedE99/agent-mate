package stats

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// okVerifier 永远通过，身份固定为指定用户；denyVerifier 模拟令牌校验失败。
type okVerifier struct{ userID string }

func (v okVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID}, nil
}

type denyVerifier struct{}

func (denyVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{}, errs.ErrUnauthorized
}

// newHandlerFixture 组装带 gin 路由的处理器测试装置。
func newHandlerFixture(t *testing.T, st *fakeStore) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := newTestService(st, nil)
	h := NewHandler(svc, okVerifier{userID: "u1"}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r
}

// doGET 发 GET 请求并解析统一响应包。
func doGET(t *testing.T, r *gin.Engine, path, auth string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", "Bearer test-token")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	return w.Code, env
}

func seededStore() *fakeStore {
	return &fakeStore{
		totals: usagex.TokenTotals{InputTokens: 800, OutputTokens: 200, Cost: "0.500000"},
		biz: []usagex.BizUsage{
			{BusinessType: "chat", Calls: 2, Tokens: usagexToken(1000), Cost: "0.500000"},
		},
		prov: []usagex.ProviderUsage{
			{ProviderID: "01950000-0000-7000-8000-00000000aaaa", Calls: 2, Cost: "0.500000"},
		},
	}
}

func usagexToken(v int64) *int64 { return &v }

func TestHandlerSummaryOK(t *testing.T) {
	r := newHandlerFixture(t, seededStore())
	code, env := doGET(t, r, "/api/v1/usage/summary?start_date=2026-03-01&end_date=2026-03-10", "auth")
	if code != http.StatusOK {
		t.Fatalf("应 200，得到 %d：%v", code, env)
	}
	if int(env["code"].(float64)) != errs.CodeOK {
		t.Fatalf("业务码应为 0：%v", env)
	}
	data := env["data"].(map[string]any)
	if data["start_date"] != "2026-03-01" || data["end_date"] != "2026-03-10" {
		t.Fatalf("回显日期不对：%v", data)
	}
	if data["total_input_tokens"].(float64) != 800 || data["total_output_tokens"].(float64) != 200 {
		t.Fatalf("token 合计不对：%v", data)
	}
	if data["total_cost"] != "0.5" {
		t.Fatalf("费用应为去尾零十进制串，得到 %v", data["total_cost"])
	}
	biz := data["by_business_type"].([]any)
	first := biz[0].(map[string]any)
	if first["business_type"] != "chat" || first["tokens"].(float64) != 1000 || first["calls"].(float64) != 2 {
		t.Fatalf("业务分组字段不对：%v", first)
	}
	prov := data["by_provider"].([]any)
	p0 := prov[0].(map[string]any)
	if p0["provider_id"] == "" || p0["provider_name"] == "" {
		t.Fatalf("渠道分组应始终带 ID 与名称：%v", p0)
	}
}

func TestHandlerSummaryDefaults(t *testing.T) {
	st := &fakeStore{}
	r := newHandlerFixture(t, st)
	code, env := doGET(t, r, "/api/v1/usage/summary", "auth")
	if code != http.StatusOK {
		t.Fatalf("不带日期参数也应 200，得到 %d：%v", code, env)
	}
	// 缺省区间：本月 1 日 ~ 今天（fixedNow = 2026-03-15）
	wantStart := time.Date(2026, 3, 1, 0, 0, 0, 0, cst)
	wantEnd := time.Date(2026, 3, 16, 0, 0, 0, 0, cst)
	if st.rng.Start != wantStart || st.rng.End != wantEnd {
		t.Fatalf("缺省区间应为本月 1 日到今天，得到 %v ~ %v", st.rng.Start.UTC(), st.rng.End.UTC())
	}
	if st.rng.UserID != "u1" {
		t.Fatalf("用户 ID 应取自令牌身份：%q", st.rng.UserID)
	}
}

func TestHandlerSummaryUnauthorized(t *testing.T) {
	r := newHandlerFixture(t, seededStore())
	code, env := doGET(t, r, "/api/v1/usage/summary", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，得到 %d", code)
	}
	if int(env["code"].(float64)) != errs.CodeUnauthorized {
		t.Fatalf("业务码应为 10002：%v", env)
	}
}

func TestHandlerSummaryInvalidParams(t *testing.T) {
	cases := []struct {
		name      string
		query     string
		wantCode  int
		wantField string
	}{
		{"起始日期非法", "start_date=oops", 11900, "start_date"},
		{"结束日期非法", "end_date=20260310", 11900, "end_date"},
		{"区间倒挂", "start_date=2026-03-10&end_date=2026-03-01", 11901, "start_date"},
		{"区间超上限", "start_date=2024-01-01&end_date=2026-03-15", 11902, "start_date"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newHandlerFixture(t, seededStore())
			code, env := doGET(t, r, "/api/v1/usage/summary?"+c.query, "auth")
			if code != http.StatusUnprocessableEntity {
				t.Fatalf("应 422，得到 %d：%v", code, env)
			}
			if int(env["code"].(float64)) != c.wantCode {
				t.Fatalf("业务码应为 %d：%v", c.wantCode, env)
			}
			if !strings.Contains(env["message"].(string), c.wantField) {
				t.Fatalf("错误信息应指出参数名 %s：%v", c.wantField, env["message"])
			}
		})
	}
}
