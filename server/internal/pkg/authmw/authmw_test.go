package authmw

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeVerifier 是单测用的校验器：good-token 通过，其余失败。
type fakeVerifier struct {
	failWith error // 校验失败时返回的错误
}

func (f *fakeVerifier) VerifyAccess(ctx context.Context, token string) (Identity, error) {
	if token == "good-token" {
		return Identity{UserID: "0195-user-uuid", DeviceID: "0195-device-uuid"}, nil
	}
	if f.failWith != nil {
		return Identity{}, f.failWith
	}
	return Identity{}, errors.New("令牌无效")
}

func setup(t *testing.T, mw gin.HandlerFunc, header string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/p", mw, func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/p", nil)
	if header != "" {
		req.Header.Set("Authorization", header)
	}
	r.ServeHTTP(w, req)
	return w
}

func assertEnvelope(t *testing.T, w *httptest.ResponseRecorder, wantCode int) map[string]any {
	t.Helper()
	if w.Code != wantCode {
		t.Fatalf("状态码应为 %d，得到 %d", wantCode, w.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if m["code"] != float64(errs.CodeUnauthorized) {
		t.Fatalf("业务码应为 %d，得到 %v", errs.CodeUnauthorized, m["code"])
	}
	// 契约规定错误响应恒有 data 字段（通常为 null）
	if _, has := m["data"]; !has {
		t.Fatalf("错误响应应包含 data 字段: %s", w.Body.String())
	}
	return m
}

func TestRequirePass(t *testing.T) {
	w := setup(t, Require(&fakeVerifier{}), "Bearer good-token")
	if w.Code != http.StatusOK {
		t.Fatalf("应放行，得到 %d: %s", w.Code, w.Body.String())
	}
}

// 身份必须真正注入 request context，service 层靠 ctxx 读。
func TestRequireInjectsContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/p", Require(&fakeVerifier{}), func(c *gin.Context) {
		user, ok := ctxx.UserID(c.Request.Context())
		if !ok || user != "0195-user-uuid" {
			t.Errorf("request context 用户 ID 不对: %q %v", user, ok)
		}
		if dev := ctxx.MustDeviceID(c.Request.Context()); dev != "0195-device-uuid" {
			t.Errorf("request context 设备 ID 不对: %q", dev)
		}
		idy, ok := IdentityOf(c)
		if !ok || idy.UserID != "0195-user-uuid" || idy.DeviceID != "0195-device-uuid" {
			t.Errorf("gin context 身份不对: %+v %v", idy, ok)
		}
		c.Status(http.StatusOK)
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/p", nil)
	req.Header.Set("Authorization", "bearer good-token") // 方案名大小写不敏感
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("应放行，得到 %d", w.Code)
	}
}

func TestRequireMissingToken(t *testing.T) {
	w := setup(t, Require(&fakeVerifier{}), "")
	assertEnvelope(t, w, http.StatusUnauthorized)
	w2 := setup(t, Require(&fakeVerifier{}), "Basic abc")
	assertEnvelope(t, w2, http.StatusUnauthorized)
}

func TestRequireBadToken(t *testing.T) {
	w := setup(t, Require(&fakeVerifier{}), "Bearer bad-token")
	assertEnvelope(t, w, http.StatusUnauthorized)
}

// 校验器返回的业务错误若本来就是 401，其提示应透传给用户。
func TestRequireBusinessErrorPassThrough(t *testing.T) {
	v := &fakeVerifier{failWith: errs.ErrUnauthorized.WithDetail("设备已吊销")}
	w := setup(t, Require(v), "Bearer bad-token")
	m := assertEnvelope(t, w, http.StatusUnauthorized)
	if m["message"] != errs.ErrUnauthorized.UserMsg {
		t.Fatalf("应透传业务提示，得到 %v", m["message"])
	}
}

func TestOptionalAnonymous(t *testing.T) {
	// 无令牌：按匿名放行
	w := setup(t, Optional(&fakeVerifier{}), "")
	if w.Code != http.StatusOK {
		t.Fatalf("匿名应放行，得到 %d", w.Code)
	}
	// 无效令牌：同样按匿名放行，不拒请求
	w2 := setup(t, Optional(&fakeVerifier{}), "Bearer bad-token")
	if w2.Code != http.StatusOK {
		t.Fatalf("无效令牌在 Optional 下应放行，得到 %d", w2.Code)
	}
}

func TestOptionalLoggedIn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/p", Optional(&fakeVerifier{}), func(c *gin.Context) {
		if user := ctxx.MustUserID(c.Request.Context()); user != "0195-user-uuid" {
			t.Errorf("应注入用户 ID，得到 %q", user)
		}
		c.Status(http.StatusOK)
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/p", nil)
	req.Header.Set("Authorization", "Bearer good-token")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("应放行，得到 %d", w.Code)
	}
}

func TestBearerTokenParsing(t *testing.T) {
	cases := []struct {
		header string
		want   string
	}{
		{"Bearer abc", "abc"},
		{"bearer abc", "abc"},
		{"BEARER abc", "abc"},
		{"Bearer  abc  ", "abc"},
		{"Bearer", ""},
		{"Bearer ", ""},
		{"Token abc", ""},
		{"", ""},
	}
	for _, tc := range cases {
		got, ok := bearerToken(tc.header)
		if tc.want == "" {
			if ok {
				t.Fatalf("%q 不应解析成功", tc.header)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Fatalf("%q 应解析为 %q，得到 (%q, %v)", tc.header, tc.want, got, ok)
		}
	}
}
