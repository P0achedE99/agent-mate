package authmw

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// 强制改密白名单与管理员中间件的单测：假校验器按预设返回身份。

// fakeIdentityVerifier 按预设返回身份。
type fakeIdentityVerifier struct{ idy Identity }

func (f fakeIdentityVerifier) VerifyAccess(_ context.Context, _ string) (Identity, error) {
	return f.idy, nil
}

// call 通过中间件请求给定方法与路径，返回状态码与响应体的业务码。
func call(t *testing.T, mw gin.HandlerFunc, method, path string) (int, int) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Handle(method, path, mw, func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer t")
	r.ServeHTTP(w, req)
	var env struct {
		Code int `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	return w.Code, env.Code
}

// 强制改密未完成：四个例外可用，其余受保护接口 403/11109；管理员接口不在例外之列。
func TestRequireMustChangeWhitelist(t *testing.T) {
	mw := Require(fakeIdentityVerifier{idy: Identity{
		UserID: "u1", DeviceID: "d1", Role: roleAdmin, MustChangePassword: true,
	}})

	for _, allow := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/users/me"},
		{http.MethodPut, "/api/v1/users/me/password"},
		{http.MethodPost, "/api/v1/auth/logout"},
	} {
		code, biz := call(t, mw, allow.method, allow.path)
		if code != http.StatusOK {
			t.Fatalf("例外接口 %s %s 应放行，得到 %d/%d", allow.method, allow.path, code, biz)
		}
	}

	// 非例外：403/11109
	code, biz := call(t, mw, http.MethodGet, "/api/v1/auth/devices")
	if code != http.StatusForbidden || biz != ErrMustChangePassword.Code {
		t.Fatalf("非例外接口应 403/11109，得到 %d/%d", code, biz)
	}
	// 管理员接口不在例外之列（即使角色是 admin）
	code, biz = call(t, mw, http.MethodGet, "/api/v1/admin/users")
	if code != http.StatusForbidden || biz != ErrMustChangePassword.Code {
		t.Fatalf("强制改密的管理员接口应 403/11109，得到 %d/%d", code, biz)
	}
}

// RequireAdmin：非管理员 403/11111；管理员放行；强制改密的管理员仍被 11109 拦下。
func TestRequireAdmin(t *testing.T) {
	userMW := RequireAdmin(fakeIdentityVerifier{idy: Identity{UserID: "u1", DeviceID: "d1", Role: "user"}})
	code, biz := call(t, userMW, http.MethodGet, "/api/v1/admin/users")
	if code != http.StatusForbidden || biz != ErrAdminRequired.Code {
		t.Fatalf("非管理员应 403/11111，得到 %d/%d", code, biz)
	}

	adminMW := RequireAdmin(fakeIdentityVerifier{idy: Identity{
		UserID: "u1", DeviceID: "d1", Role: roleAdmin,
	}})
	code, biz = call(t, adminMW, http.MethodGet, "/api/v1/admin/users")
	if code != http.StatusOK {
		t.Fatalf("管理员应放行，得到 %d/%d", code, biz)
	}

	forcedAdminMW := RequireAdmin(fakeIdentityVerifier{idy: Identity{
		UserID: "u1", DeviceID: "d1", Role: roleAdmin, MustChangePassword: true,
	}})
	code, biz = call(t, forcedAdminMW, http.MethodGet, "/api/v1/admin/users")
	if code != http.StatusForbidden || biz != ErrMustChangePassword.Code {
		t.Fatalf("强制改密的管理员应 403/11109，得到 %d/%d", code, biz)
	}
}
