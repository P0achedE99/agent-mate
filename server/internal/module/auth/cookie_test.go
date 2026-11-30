package auth

// Cookie 下发/清除与 Origin 校验的单测：handler 层直接构造（真 jwtx + 假
// repo），不连外部依赖。Cookie 属性、响应体可空性、来源-平台一致性、
// Origin 四种情形与「暂时性失败绝不清 Cookie」都在这里钉住。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// testCookieSettings 是单测用的 Cookie 配置：非生产（无 Secure）、30 天、
// 白名单含开发网页来源；base_url 是另一个主机，避免与 Host 推算的同源混在一起。
func testCookieSettings() cookieSettings {
	return cookieSettings{
		secure: false,
		maxAge: int((30 * 24 * time.Hour).Seconds()),
		allowed: map[string]bool{
			parseOrigin("http://localhost:5173"): true,
		},
		base: parseOrigin("https://portal.example.com"),
	}
}

// cookieHandler 是 Cookie 用例的 handler：真 service（假 repo）+ 可换的
// Cookie 配置；登出路由前置一个注入身份的测试中间件（替代鉴权中间件）。
type cookieHandler struct {
	h   *handler
	f   *fakeRepo
	eng *gin.Engine
	idy authmw.Identity // 注入登出路由的身份（用例内可改）
}

func newCookieHandler(cs cookieSettings) *cookieHandler {
	f := newFakeRepo()
	svc := newTestService(f, newFakeLimiter())
	svc.cookies = cs
	h := &handler{svc: svc, cookies: cs}
	ch := &cookieHandler{h: h, f: f, idy: authmw.Identity{}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	pub := r.Group("/api/v1/auth")
	pub.POST("/login", h.login)
	pub.POST("/token/refresh", h.refresh)
	// 登出需要已登录身份：测试中间件直接注入，绕过鉴权器（无 DB）
	r.POST("/api/v1/auth/logout", func(c *gin.Context) {
		c.Set("auth.identity", ch.idy)
		c.Next()
	}, h.logout)
	ch.eng = r
	return ch
}

// do 发一个 JSON 请求（可带 Cookie 与 Origin），返回 recorder。
func (ch *cookieHandler) do(method, path, body, cookie, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	// httptest.NewRequest 的相对路径会写死 example.com：显式设请求的 Host
	req.Host = "agentmate.example.com"
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	ch.eng.ServeHTTP(w, req)
	return w
}

// login 登录一台设备，返回 recorder（用例自己读 Set-Cookie 或响应体）。
func (ch *cookieHandler) login(platform string) *httptest.ResponseRecorder {
	body := `{"email":"web@example.com","password":"password-123","device_name":"测试设备","platform":"` + platform + `"}`
	return ch.do(http.MethodPost, "/api/v1/auth/login", body, "", "")
}

// seedLogin 种一个用户并按平台登录，返回（刷新令牌, Cookie 头值）。
func (ch *cookieHandler) seedLogin(t *testing.T, platform string) (string, string) {
	t.Helper()
	seedUser(t, ch.f, "web@example.com", "password-123", statusActive)
	w := ch.login(platform)
	if w.Code != http.StatusOK {
		t.Fatalf("登录应成功，得到 %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			Token struct {
				RefreshToken  *string `json:"refresh_token"`
				AccessToken   string  `json:"access_token"`
				RefreshExpiry int64   `json:"refresh_token_expires_in"`
			} `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	token := ""
	if resp.Data.Token.RefreshToken != nil {
		token = *resp.Data.Token.RefreshToken
	}
	sc := ""
	for _, v := range w.Header().Values("Set-Cookie") {
		if strings.HasPrefix(v, refreshCookieName+"=") {
			sc = v
		}
	}
	return token, sc
}

// setCookieOf 从响应头取 am_refresh 的 Set-Cookie 原文，没有返回空串。
func setCookieOf(w *httptest.ResponseRecorder) string {
	for _, v := range w.Header().Values("Set-Cookie") {
		if strings.HasPrefix(v, refreshCookieName+"=") {
			return v
		}
	}
	return ""
}

// web 登录：Set-Cookie 属性齐全且响应体 refresh_token 为 null。
func TestWebLoginSetsRefreshCookie(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	w := ch.seedLoginMust(t, "web")

	sc := setCookieOf(w)
	if sc == "" {
		t.Fatal("web 登录应下发 Set-Cookie")
	}
	for _, want := range []string{
		refreshCookieName + "=",
		"Path=" + refreshCookiePath,
		"HttpOnly",
		"SameSite=Lax",
	} {
		if !strings.Contains(sc, want) {
			t.Fatalf("Set-Cookie 缺少 %s: %s", want, sc)
		}
	}
	if strings.Contains(sc, "Secure") {
		t.Fatalf("非生产不应有 Secure: %s", sc)
	}
	if !strings.Contains(sc, "Max-Age=") || strings.HasSuffix(sc, "Max-Age=0") {
		t.Fatalf("Set-Cookie 应带正数 Max-Age: %s", sc)
	}
	maxAge := testCookieSettings().maxAge
	if !strings.Contains(sc, "Max-Age="+strconv.Itoa(maxAge)) {
		t.Fatalf("Max-Age 应为刷新令牌有效期秒数 %d: %s", maxAge, sc)
	}
	// 响应体 refresh_token 必须为 null（令牌只走 Cookie）
	if !strings.Contains(w.Body.String(), `"refresh_token":null`) {
		t.Fatalf("web 登录响应体的 refresh_token 应为 null: %s", w.Body.String())
	}
	// 登录确实创建了 web 平台的设备
	for _, d := range ch.f.devices {
		if d.Platform != platformWeb {
			t.Fatalf("设备平台应为 web: %+v", d)
		}
	}
}

// seedLoginMust 登录并返回响应 recorder（断言成功）。
func (ch *cookieHandler) seedLoginMust(t *testing.T, platform string) *httptest.ResponseRecorder {
	t.Helper()
	seedUser(t, ch.f, "web@example.com", "password-123", statusActive)
	w := ch.login(platform)
	if w.Code != http.StatusOK {
		t.Fatalf("登录应成功，得到 %d: %s", w.Code, w.Body.String())
	}
	return w
}

// 安卓登录逐字节不变：无 Set-Cookie，响应体 refresh_token 是非空字符串。
func TestAndroidLoginResponseUnchanged(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	w := ch.seedLoginMust(t, "android")

	if sc := setCookieOf(w); sc != "" {
		t.Fatalf("安卓登录不应有 Set-Cookie: %s", sc)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"refresh_token":"`) {
		t.Fatalf("安卓登录响应体应含字符串 refresh_token: %s", body)
	}
	if strings.Contains(body, `"refresh_token":null`) {
		t.Fatalf("安卓登录响应体的 refresh_token 不得为 null: %s", body)
	}
}

// 生产模式（secure=true）下发 Secure 属性。
func TestWebLoginCookieSecureInProduction(t *testing.T) {
	cs := testCookieSettings()
	cs.secure = true
	ch := newCookieHandler(cs)
	w := ch.seedLoginMust(t, "web")
	sc := setCookieOf(w)
	if !strings.Contains(sc, "Secure") {
		t.Fatalf("生产模式 Set-Cookie 应带 Secure: %s", sc)
	}
}

// web 设备经 Cookie 刷新：轮换并重新 Set-Cookie，响应体为 null。
func TestWebRefreshViaCookieRotates(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	token, sc := ch.seedLogin(t, "web")
	cookie := cookieHeaderOf(sc)

	w := ch.do(http.MethodPost, "/api/v1/auth/token/refresh", "{}", cookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("Cookie 刷新应成功，得到 %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			Token struct {
				RefreshToken *string `json:"refresh_token"`
				AccessToken  string  `json:"access_token"`
			} `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data.Token.RefreshToken != nil {
		t.Fatalf("web 刷新响应体的 refresh_token 应为 null: %s", w.Body.String())
	}
	sc2 := setCookieOf(w)
	if sc2 == "" {
		t.Fatal("web 刷新应重新下发 Set-Cookie")
	}
	newToken := cookieValueOf(sc2)
	if newToken == "" || newToken == token {
		t.Fatal("刷新应轮换出新令牌进 Cookie")
	}
}

// cookieHeaderOf 把 Set-Cookie 原文折成请求用的 Cookie 头。
func cookieHeaderOf(sc string) string {
	v := cookieValueOf(sc)
	if v == "" {
		return ""
	}
	return refreshCookieName + "=" + v
}

// cookieValueOf 取 Set-Cookie 原文里的令牌值（第一个分号前）。
func cookieValueOf(sc string) string {
	rest, ok := strings.CutPrefix(sc, refreshCookieName+"=")
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, ";")
	return v
}

// web 设备用请求体令牌刷新 → 401 且设备未被吊销（Cookie 链路不受影响）。
func TestWebDeviceBodyRefreshRejected(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	token, sc := ch.seedLogin(t, "web")
	cookie := cookieHeaderOf(sc)

	body := `{"refresh_token":"` + token + `"}`
	w := ch.do(http.MethodPost, "/api/v1/auth/token/refresh", body, "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("web 设备用请求体刷新应 401，得到 %d: %s", w.Code, w.Body.String())
	}
	var env struct {
		Code int `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Code != errSessionInvalid.Code {
		t.Fatalf("应按「刷新令牌无效」回 %d，得到 %d", errSessionInvalid.Code, env.Code)
	}
	// 设备未被吊销：同一 Cookie 仍能正常续期
	w = ch.do(http.MethodPost, "/api/v1/auth/token/refresh", "{}", cookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("来源不符不应吊销设备，Cookie 仍应可用: %d %s", w.Code, w.Body.String())
	}
}

// 安卓设备用 Cookie 刷新 → 401 且设备未被吊销（请求体链路不受影响）。
func TestAndroidDeviceCookieRefreshRejected(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	token, _ := ch.seedLogin(t, "android")

	w := ch.do(http.MethodPost, "/api/v1/auth/token/refresh", "{}", refreshCookieName+"="+token, "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("安卓设备用 Cookie 刷新应 401，得到 %d: %s", w.Code, w.Body.String())
	}
	w = ch.do(http.MethodPost, "/api/v1/auth/token/refresh", `{"refresh_token":"`+token+`"}`, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("安卓设备请求体刷新应不受影响: %d %s", w.Code, w.Body.String())
	}
}

// Cookie 与请求体都没有 → 401。
func TestRefreshWithoutToken(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	w := ch.do(http.MethodPost, "/api/v1/auth/token/refresh", "{}", "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("无令牌刷新应 401，得到 %d", w.Code)
	}
}

// 登出清 Cookie（Max-Age=0，属性与设置一致）；安卓登出无 Set-Cookie。
func TestLogoutClearsCookie(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	seedUser(t, ch.f, "web@example.com", "password-123", statusActive)
	_, sc := ch.seedLogin(t, "web")
	var devID string
	for _, d := range ch.f.devices {
		devID = d.ID
	}
	ch.idy = authmw.Identity{UserID: ch.f.devices[devID].UserID, DeviceID: devID}

	w := ch.do(http.MethodPost, "/api/v1/auth/logout", "{}", cookieHeaderOf(sc), "")
	if w.Code != http.StatusOK {
		t.Fatalf("登出应成功: %d %s", w.Code, w.Body.String())
	}
	clr := setCookieOf(w)
	if !strings.Contains(clr, "Max-Age=0") || !strings.Contains(clr, "Path="+refreshCookiePath) ||
		!strings.Contains(clr, "SameSite=Lax") {
		t.Fatalf("登出的 Set-Cookie 应以 Max-Age=0 清除且属性一致: %s", clr)
	}

	// 安卓设备登出：没有 Cookie 可清，不应出现 Set-Cookie
	_, _ = ch.seedLogin(t, "android")
	for _, d := range ch.f.devices {
		if d.Platform == platformWeb {
			continue
		}
		ch.idy = authmw.Identity{UserID: d.UserID, DeviceID: d.ID}
		w = ch.do(http.MethodPost, "/api/v1/auth/logout", "{}", "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("安卓登出应成功: %d", w.Code)
		}
		if setCookieOf(w) != "" {
			t.Fatalf("安卓登出不应有 Set-Cookie: %s", setCookieOf(w))
		}
	}
}

// 刷新的 Cookie 清除口径：确定性失败（401/403）清 Cookie；429 与 5xx 绝不清
// （用桩 service 注入三类失败，避免真实链路里 429 前的轮换/重放互相干扰）。
func TestRefreshFailureCookiePolicy(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		status  int
		cleared bool
	}{
		{"429 不清", errs.ErrRateLimited, http.StatusTooManyRequests, false},
		{"5xx 不清", errs.ErrInternal, http.StatusInternalServerError, false},
		{"401 清", errSessionInvalid, http.StatusUnauthorized, true},
		// 403 的两种终止态同样确定性失败：账号被停用（11110）与已注销（15201）
		{"403 停用清", errAccountDisabled, http.StatusForbidden, true},
		{"403 注销清", errAccountDeleted, http.StatusForbidden, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := newCookieHandler(testCookieSettings())
			seedUser(t, ch.f, "web@example.com", "password-123", statusActive)
			_, sc := ch.seedLogin(t, "web")
			ch.h.svc = &stubService{service: ch.h.svc.(*service), refreshErr: tc.err}

			w := ch.do(http.MethodPost, "/api/v1/auth/token/refresh", "{}", cookieHeaderOf(sc), "")
			if w.Code != tc.status {
				t.Fatalf("应得 HTTP %d，得到 %d", tc.status, w.Code)
			}
			clr := setCookieOf(w)
			if tc.cleared && (clr == "" || !strings.Contains(clr, "Max-Age=0")) {
				t.Fatalf("确定性失败应清 Cookie（Max-Age=0），得到 %q", clr)
			}
			if !tc.cleared && clr != "" {
				t.Fatalf("暂时性失败绝不清 Cookie，得到 %q", clr)
			}
		})
	}
}

// 登出 5xx 绝不清 Cookie。
func TestLogout5xxKeepsCookie(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	seedUser(t, ch.f, "web@example.com", "password-123", statusActive)
	_, sc := ch.seedLogin(t, "web")
	var devID string
	for _, d := range ch.f.devices {
		devID = d.ID
	}
	ch.idy = authmw.Identity{UserID: ch.f.devices[devID].UserID, DeviceID: devID}
	ch.h.svc = &stubService{service: ch.h.svc.(*service), logoutErr: errs.ErrInternal}

	w := ch.do(http.MethodPost, "/api/v1/auth/logout", "{}", cookieHeaderOf(sc), "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("桩登出应 500，得到 %d", w.Code)
	}
	if setCookieOf(w) != "" {
		t.Fatalf("5xx 绝不清 Cookie: %s", setCookieOf(w))
	}
}

// stubService 覆盖 Refresh/Logout 注入失败，其余方法沿用真实现。
type stubService struct {
	*service
	refreshErr error
	logoutErr  error
}

func (s *stubService) Refresh(context.Context, string, string, string, RefreshSource) (TokenPairDTO, error) {
	return TokenPairDTO{}, s.refreshErr
}

func (s *stubService) Logout(context.Context, string, string, bool) error {
	return s.logoutErr
}

// ── Origin 校验（仅对走 Cookie 的请求） ──

// web 登录的 Origin 四种情形：无 Origin 放行、白名单放行、同源放行、
// 其它来源 403/11115（不创建设备、不下发 Cookie）。
func TestLoginOriginCheck(t *testing.T) {
	cases := []struct {
		name   string
		origin string
		host   string
		want   int
	}{
		{"无 Origin 放行", "", "agentmate.example.com", http.StatusOK},
		{"白名单内放行", "http://localhost:5173", "agentmate.example.com", http.StatusOK},
		{"等于 base_url 放行", "https://portal.example.com", "agentmate.example.com", http.StatusOK},
		{"同源放行（Host 推算）", "http://agentmate.example.com", "agentmate.example.com", http.StatusOK},
		{"跨站拒绝", "http://evil.example.com", "agentmate.example.com", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := newCookieHandler(testCookieSettings())
			seedUser(t, ch.f, "web@example.com", "password-123", statusActive)
			w := ch.do(http.MethodPost, "/api/v1/auth/login",
				`{"email":"web@example.com","password":"password-123","device_name":"d","platform":"web"}`,
				"", tc.origin)
			if w.Code != tc.want {
				t.Fatalf("应得 HTTP %d，得到 %d: %s", tc.want, w.Code, w.Body.String())
			}
			if tc.want != http.StatusOK {
				var env struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				}
				_ = json.Unmarshal(w.Body.Bytes(), &env)
				if env.Code != errOriginNotAllowed.Code || env.Message != errOriginNotAllowed.UserMsg {
					t.Fatalf("应回 %d/%s，得到 %d/%s",
						errOriginNotAllowed.Code, errOriginNotAllowed.UserMsg, env.Code, env.Message)
				}
				if len(ch.f.devices) != 0 {
					t.Fatal("被拒的登录不应创建设备会话")
				}
				if setCookieOf(w) != "" {
					t.Fatal("被拒的登录不应设置 Cookie")
				}
			}
		})
	}
}

// 安卓登录不做 Origin 校验：任何 Origin 都照常发放响应体令牌（无 Cookie）。
func TestAndroidLoginIgnoresOrigin(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	seedUser(t, ch.f, "web@example.com", "password-123", statusActive)
	w := ch.do(http.MethodPost, "/api/v1/auth/login",
		`{"email":"web@example.com","password":"password-123","device_name":"d","platform":"android"}`,
		"", "http://evil.example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("安卓登录不受 Origin 校验影响: %d %s", w.Code, w.Body.String())
	}
	if setCookieOf(w) != "" {
		t.Fatal("安卓登录不应有 Set-Cookie")
	}
}

// Cookie 刷新与登出的 Origin 拒绝：403 且不动 Cookie、不吊销设备。
func TestRefreshLogoutOriginRejected(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	seedUser(t, ch.f, "web@example.com", "password-123", statusActive)
	_, sc := ch.seedLogin(t, "web")
	cookie := cookieHeaderOf(sc)
	var devID, userID string
	for _, d := range ch.f.devices {
		devID, userID = d.ID, d.UserID
	}

	w := ch.do(http.MethodPost, "/api/v1/auth/token/refresh", "{}", cookie, "http://evil.example.com")
	if w.Code != http.StatusForbidden {
		t.Fatalf("跨站 Cookie 刷新应 403，得到 %d", w.Code)
	}
	if setCookieOf(w) != "" {
		t.Fatalf("被拒的刷新不应设置或清除 Cookie: %s", setCookieOf(w))
	}
	// 设备未被吊销：正常 Origin 的刷新仍然可用
	w = ch.do(http.MethodPost, "/api/v1/auth/token/refresh", "{}", cookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("被拒后设备应完好: %d %s", w.Code, w.Body.String())
	}

	// 登出同样拒绝且不动 Cookie
	ch.idy = authmw.Identity{UserID: userID, DeviceID: devID}
	w = ch.do(http.MethodPost, "/api/v1/auth/logout", "{}", cookie, "http://evil.example.com")
	if w.Code != http.StatusForbidden {
		t.Fatalf("跨站登出应 403，得到 %d", w.Code)
	}
	if setCookieOf(w) != "" {
		t.Fatalf("被拒的登出不应清除 Cookie: %s", setCookieOf(w))
	}
	if ch.f.devices[devID].RevokedAt != nil {
		t.Fatal("被拒的登出不应吊销设备")
	}
}

// 经可信代理（gin 判定转发头可信）时，外部协议取 X-Forwarded-Proto：
// https 的同源 Origin 放行；没有转发协议头时按连接（http）推算则拒绝。
func TestExternalOriginViaTrustedProxy(t *testing.T) {
	cs := testCookieSettings()
	ch := newCookieHandler(cs)
	if err := ch.eng.SetTrustedProxies([]string{"10.0.0.0/8"}); err != nil {
		t.Fatal(err)
	}
	seedUser(t, ch.f, "web@example.com", "password-123", statusActive)

	// 伪造请求：TCP 对端是可信代理，转发协议 https
	makeReq := func(origin, proto string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
			strings.NewReader(`{"email":"web@example.com","password":"password-123","device_name":"d","platform":"web"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", "203.0.113.9")
		req.Host = "agentmate.example.com"
		if proto != "" {
			req.Header.Set("X-Forwarded-Proto", proto)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.RemoteAddr = "10.0.0.5:4444"
		w := httptest.NewRecorder()
		ch.eng.ServeHTTP(w, req)
		return w
	}

	if w := makeReq("https://agentmate.example.com", "https"); w.Code != http.StatusOK {
		t.Fatalf("代理转发的 https 同源应放行: %d %s", w.Code, w.Body.String())
	}
	if w := makeReq("https://agentmate.example.com", ""); w.Code != http.StatusForbidden {
		t.Fatalf("缺转发协议头时按 http 推算，https Origin 应拒绝: %d", w.Code)
	}
	if w := makeReq("https://evil.example.com", "https"); w.Code != http.StatusForbidden {
		t.Fatalf("跨站 Origin 应拒绝: %d", w.Code)
	}
}

// 非浏览器客户端（curl 等）不发 Origin：放行，行为与此前一致。
func TestRefreshWithoutOriginAllowed(t *testing.T) {
	ch := newCookieHandler(testCookieSettings())
	seedUser(t, ch.f, "web@example.com", "password-123", statusActive)
	_, sc := ch.seedLogin(t, "web")
	w := ch.do(http.MethodPost, "/api/v1/auth/token/refresh", "{}", cookieHeaderOf(sc), "")
	if w.Code != http.StatusOK {
		t.Fatalf("无 Origin 的 Cookie 刷新应放行: %d %s", w.Code, w.Body.String())
	}
}
