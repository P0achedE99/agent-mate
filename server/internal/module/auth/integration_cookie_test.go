package auth

// Cookie 链路的集成测试（真实 PostgreSQL/Redis，开关见 integration_test.go
// 文件头注释）：web 登录下发 HttpOnly Cookie 且响应体为 null、Cookie 刷新
// 轮换、来源与平台不符被拒且不吊销设备、重放检测仍生效、登出清 Cookie、
// 改密下线其他 web 设备后的确定性 401 清 Cookie、429 绝不清 Cookie，以及
// 安卓路径无 Set-Cookie 且响应体照常带令牌（逐字节口径不变）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// doJSONCookie 发一个可带 Cookie 与 Origin 的 JSON 请求，另返回响应头
// （Cookie 断言要从 Set-Cookie 读）。
func (e *itestEnv) doJSONCookie(method, path string, body any, token, cookie, origin string) (int, iEnv, http.Header) {
	e.t.Helper()
	var reader *strings.Reader
	if body == nil {
		reader = strings.NewReader("")
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("编码请求体失败: %v", err)
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequest(method, path, reader)
	if err != nil {
		e.t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	req.RemoteAddr = itestIP + ":5555"
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)

	var env iEnv
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		e.t.Fatalf("响应不是统一壳(%d): %s", w.Code, w.Body.String())
	}
	return w.Code, env, w.Header()
}

// setCookieValue 取响应里 am_refresh 的 Set-Cookie 值部分（不含属性）。
func setCookieValue(h http.Header) string {
	for _, v := range h.Values("Set-Cookie") {
		rest, ok := strings.CutPrefix(v, refreshCookieName+"=")
		if ok {
			value, _, _ := strings.Cut(rest, ";")
			return value
		}
	}
	return ""
}

// setCookieRaw 取响应里 am_refresh 的完整 Set-Cookie 原文（含属性）。
func setCookieRaw(h http.Header) string {
	for _, v := range h.Values("Set-Cookie") {
		if strings.HasPrefix(v, refreshCookieName+"=") {
			return v
		}
	}
	return ""
}

// cookieLogin 登录一台 web 设备，返回（会话, Cookie 请求头值, 响应头）。
// 会话里的 RefreshToken 解码自 null，恒为空串——顺带断言响应体可空性。
func (e *itestEnv) cookieLogin(email, password, deviceName string) (iSession, string, http.Header) {
	e.t.Helper()
	status, env, h := e.doJSONCookie(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": email, "password": password,
		"device_name": deviceName, "platform": "web",
	}, "", "", "")
	e.mustOK(status, env, "web 登录 "+email)
	var s iSession
	e.decode(env, &s)
	if s.Token.RefreshToken != "" {
		t := e.t
		t.Fatalf("web 登录响应体的 refresh_token 应为 null: %s", env.Data)
	}
	return s, refreshCookieName + "=" + setCookieValue(h), h
}

// assertWebLoginCookie 断言 web 登录下发的 Set-Cookie 属性（非生产口径）。
func assertWebLoginCookie(t *testing.T, h http.Header) {
	t.Helper()
	sc := setCookieRaw(h)
	if sc == "" {
		t.Fatalf("web 登录应下发 Set-Cookie，响应头: %v", h)
	}
	for _, want := range []string{
		"Path=" + refreshCookiePath, "HttpOnly", "SameSite=Lax", "Max-Age=",
	} {
		if !strings.Contains(sc, want) {
			t.Fatalf("Set-Cookie 缺少 %s: %s", want, sc)
		}
	}
	if strings.Contains(sc, "Secure") {
		t.Fatalf("非生产不应有 Secure: %s", sc)
	}
}

// cookieValue 取 "am_refresh=<值>" 形式里的值。
func cookieValue(cookie string) string {
	v, _ := strings.CutPrefix(cookie, refreshCookieName+"=")
	return v
}

// TestIntegrationWebCookieFlow web 全链路：登录下发 Cookie → Cookie 刷新
// 轮换并重新下发 → 旧 Cookie 重放被拒且设备吊销、Cookie 被清。
func TestIntegrationWebCookieFlow(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()
	email := e.itestEmail("cookieflow")
	e.createUser(email)

	_, cookie, h := e.cookieLogin(email, itestPassword, "网页端")
	assertWebLoginCookie(t, h)

	// Cookie 刷新：成功、轮换、重新 Set-Cookie、响应体为 null
	status, env, h2 := e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh", nil, "", cookie, "")
	e.mustOK(status, env, "Cookie 刷新")
	if !strings.Contains(string(env.Data), `"refresh_token":null`) {
		t.Fatalf("web 刷新响应体 refresh_token 应为 null: %s", env.Data)
	}
	newToken := setCookieValue(h2)
	if newToken == "" || newToken == cookieValue(cookie) {
		t.Fatal("刷新应轮换出新 Cookie 令牌")
	}

	// 旧 Cookie 立即重放（小于宽限最小年龄）→ 401 且设备吊销、Cookie 清除
	status, env, h3 := e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh", nil, "", cookie, "")
	if status != http.StatusUnauthorized || env.Code != errSessionInvalid.Code {
		t.Fatalf("旧 Cookie 重放应 401/%d，得到 HTTP %d code %d", errSessionInvalid.Code, status, env.Code)
	}
	if clr := setCookieRaw(h3); clr == "" || !strings.Contains(clr, "Max-Age=0") {
		t.Fatalf("重放命中应清 Cookie（Max-Age=0），得到 %q", clr)
	}
	// 新令牌也随之失效（设备已吊销）
	status, _, _ = e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh", nil, "", refreshCookieName+"="+newToken, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("吊销设备的新 Cookie 也应 401，得到 %d", status)
	}
}

// TestIntegrationRefreshSourceMismatch 来源与平台不符：web 设备用请求体、
// 安卓设备用 Cookie，都按 401 拒绝且设备不吊销（原有链路不受影响）。
func TestIntegrationRefreshSourceMismatch(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()
	email := e.itestEmail("srcmix")
	e.createUser(email)

	// web 设备：从 Cookie 取出令牌，再走请求体 → 401、不动 Cookie、不吊销
	_, cookie, _ := e.cookieLogin(email, itestPassword, "网页端")
	token := cookieValue(cookie)
	status, env, h := e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh",
		map[string]any{"refresh_token": token}, "", "", "")
	if status != http.StatusUnauthorized || env.Code != errSessionInvalid.Code {
		t.Fatalf("web 设备用请求体刷新应 401/%d，得到 HTTP %d code %d",
			errSessionInvalid.Code, status, env.Code)
	}
	if setCookieRaw(h) != "" {
		t.Fatalf("来源不符不应动 Cookie: %s", setCookieRaw(h))
	}
	// 设备未吊销：Cookie 链路照常
	status, env, _ = e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh", nil, "", cookie, "")
	e.mustOK(status, env, "Cookie 刷新不受来源探测影响")

	// 安卓设备：把令牌放进 Cookie → 401；请求体链路不受影响
	mobile := e.login(email, "手机端", "android")
	status, env, _ = e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh",
		nil, "", refreshCookieName+"="+mobile.Token.RefreshToken, "")
	if status != http.StatusUnauthorized || env.Code != errSessionInvalid.Code {
		t.Fatalf("安卓设备用 Cookie 刷新应 401/%d，得到 HTTP %d code %d",
			errSessionInvalid.Code, status, env.Code)
	}
	status, env = e.itRefresh(mobile.Token.RefreshToken)
	e.mustOK(status, env, "安卓请求体刷新不受影响")
}

// doRawJSONCookie 发一个带认证信息的 JSON 请求，返回原始响应 body（不解壳），
// 供逐字节口径比对用。
func (e *itestEnv) doRawJSONCookie(method, path string, body any, token, cookie string) (int, []byte, http.Header) {
	e.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		e.t.Fatalf("编码请求体失败: %v", err)
	}
	req, err := http.NewRequest(method, path, strings.NewReader(string(raw)))
	if err != nil {
		e.t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	req.RemoteAddr = itestIP + ":5555"
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes(), w.Header()
}

// TestIntegrationAndroidResponseUnchanged 安卓路径逐字节口径：登录/刷新/
// 登出三个响应的原始 body 与按改动前（HEAD 版本 model.go 的结构体字段
// 顺序）手工拼装的期望 JSON 做字节级比对，全程无 Set-Cookie，响应体
// refresh_token 恒为非空字符串（不是 null）。动态值（令牌、时间戳）取自
// 响应本身，比对钉住的是信封与各层字段顺序、键名和可空形态。
func TestIntegrationAndroidResponseUnchanged(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()
	email := e.itestEmail("android")
	e.createUser(email)

	// 登录：token 在前 user 在后；token 内五个字段的顺序与 HEAD 一致
	status, rawLogin, h := e.doRawJSONCookie(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": email, "password": itestPassword,
		"device_name": "安卓设备", "platform": "android",
	}, "", "")
	var loginEnv iEnv
	if err := json.Unmarshal(rawLogin, &loginEnv); err != nil {
		t.Fatalf("登录响应不是统一壳: %s", rawLogin)
	}
	e.mustOK(status, loginEnv, "安卓登录")
	var s iSession
	if err := json.Unmarshal(loginEnv.Data, &s); err != nil {
		t.Fatalf("登录 data 解析失败: %s", loginEnv.Data)
	}
	if s.Token.RefreshToken == "" {
		t.Fatalf("安卓登录响应体应带字符串刷新令牌: %s", loginEnv.Data)
	}
	if s.User.LastLoginAt == nil {
		t.Fatal("安卓登录后 last_login_at 应非空")
	}
	assertNoSetCookie(t, h, "安卓登录")
	wantLogin := fmt.Sprintf(
		`{"code":0,"message":"ok","data":{"token":{"access_token":%q,"refresh_token":%q,`+
			`"token_type":"Bearer","access_token_expires_in":%d,"refresh_token_expires_in":%d},`+
			`"user":{"id":%q,"email":%q,"nickname":"测试用户","avatar_file_id":null,"role":"user",`+
			`"status":"active","must_change_password":false,"last_login_at":%q,"created_at":%q}}}`,
		s.Token.AccessToken, s.Token.RefreshToken,
		s.Token.AccessTokenExpiresIn, s.Token.RefreshTokenExpiresIn,
		s.User.ID, email, *s.User.LastLoginAt, s.User.CreatedAt)
	if string(rawLogin) != wantLogin {
		t.Fatalf("安卓登录响应字节级不一致:\n得到 %s\n期望 %s", rawLogin, wantLogin)
	}

	// 刷新：平铺的令牌对，字段顺序与 HEAD 一致，且轮换出新令牌
	status, rawRefresh, h := e.doRawJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh",
		map[string]any{"refresh_token": s.Token.RefreshToken}, "", "")
	var refreshEnv iEnv
	if err := json.Unmarshal(rawRefresh, &refreshEnv); err != nil {
		t.Fatalf("刷新响应不是统一壳: %s", rawRefresh)
	}
	e.mustOK(status, refreshEnv, "安卓刷新")
	var p iTokenPair
	if err := json.Unmarshal(refreshEnv.Data, &p); err != nil {
		t.Fatalf("刷新 data 解析失败: %s", refreshEnv.Data)
	}
	if p.RefreshToken == "" || p.RefreshToken == s.Token.RefreshToken {
		t.Fatalf("安卓刷新应轮换且带字符串令牌: %s", refreshEnv.Data)
	}
	assertNoSetCookie(t, h, "安卓刷新")
	wantRefresh := fmt.Sprintf(
		`{"code":0,"message":"ok","data":{"access_token":%q,"refresh_token":%q,`+
			`"token_type":"Bearer","access_token_expires_in":%d,"refresh_token_expires_in":%d}}`,
		p.AccessToken, p.RefreshToken, p.AccessTokenExpiresIn, p.RefreshTokenExpiresIn)
	if string(rawRefresh) != wantRefresh {
		t.Fatalf("安卓刷新响应字节级不一致:\n得到 %s\n期望 %s", rawRefresh, wantRefresh)
	}

	// 登出：data 为 null 的空壳，逐字节不变
	status, rawLogout, h := e.doRawJSONCookie(http.MethodPost, "/api/v1/auth/logout",
		map[string]any{}, p.AccessToken, "")
	var logoutEnv iEnv
	if err := json.Unmarshal(rawLogout, &logoutEnv); err != nil {
		t.Fatalf("登出响应不是统一壳: %s", rawLogout)
	}
	e.mustOK(status, logoutEnv, "安卓登出")
	assertNoSetCookie(t, h, "安卓登出")
	if wantLogout := `{"code":0,"message":"ok","data":null}`; string(rawLogout) != wantLogout {
		t.Fatalf("安卓登出响应字节级不一致:\n得到 %s\n期望 %s", rawLogout, wantLogout)
	}
}

// assertNoSetCookie 断言响应没有 Set-Cookie 头。
func assertNoSetCookie(t *testing.T, h http.Header, what string) {
	t.Helper()
	if len(h.Values("Set-Cookie")) != 0 {
		t.Fatalf("%s 不应有 Set-Cookie: %v", what, h.Values("Set-Cookie"))
	}
}

// TestIntegrationWebLogoutCookie web 登出（单设备）清 Cookie；安卓发起的
// all_devices 登出不应出现 Set-Cookie。
func TestIntegrationWebLogoutCookie(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()
	email := e.itestEmail("cookielo")
	e.createUser(email)

	session, cookie, h := e.cookieLogin(email, itestPassword, "网页端")
	assertWebLoginCookie(t, h)

	// 登出（带访问令牌与 Cookie）：清 Cookie（登出是保护路由，必须带
	// Bearer 头——网页端登出同样两条都带）
	status, env, h2 := e.doJSONCookie(http.MethodPost, "/api/v1/auth/logout",
		map[string]any{}, session.Token.AccessToken, cookie, "")
	e.mustOK(status, env, "web 登出")
	if clr := setCookieRaw(h2); clr == "" || !strings.Contains(clr, "Max-Age=0") {
		t.Fatalf("web 登出应清 Cookie（Max-Age=0），得到 %q", clr)
	}
	// 吊销后该 Cookie 刷新也是 401
	status, _, _ = e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh", nil, "", cookie, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("登出后 Cookie 刷新应 401，得到 %d", status)
	}

	// all_devices：再登两台，从安卓端全下线（安卓响应无 Set-Cookie；
	// web 设备的 Cookie 已随设备吊销，下次刷新走确定性 401 清除）
	_, webCookie, _ := e.cookieLogin(email, itestPassword, "网页二")
	s2 := e.login(email, "手机二", "android")
	status, env, h3 := e.doJSONCookie(http.MethodPost, "/api/v1/auth/logout",
		map[string]any{"all_devices": true}, s2.Token.AccessToken, "", "")
	e.mustOK(status, env, "全设备登出")
	assertNoSetCookie(t, h3, "安卓全设备登出")
	status, _, h4 := e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh", nil, "", webCookie, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("全设备登出后 web Cookie 刷新应 401，得到 %d", status)
	}
	// 确定性 401 必须 Cookie 被清（Max-Age=0）：网页端拿到响应即回到登录页，
	// 不会带着死会话的 Cookie 反复尝试续期
	if clr := setCookieRaw(h4); clr == "" || !strings.Contains(clr, "Max-Age=0") {
		t.Fatalf("全设备登出后的刷新 401 应清 Cookie（Max-Age=0），得到 %q", clr)
	}
}

// TestIntegrationChangePasswordRevokesWebCookie 改密下线其他 web 设备：
// 被下线设备的 Cookie 刷新收到确定性 401 且 Cookie 被清（网页能走到确定性
// 的登录页流程）；发起改密的设备 Cookie 照常续期。
func TestIntegrationChangePasswordRevokesWebCookie(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()
	email := e.itestEmail("cookpw")
	e.createUser(email)

	session, webCookie, h := e.cookieLogin(email, itestPassword, "网页一")
	assertWebLoginCookie(t, h)
	_, otherCookie, _ := e.cookieLogin(email, itestPassword, "网页二")

	// 从设备一改密：设备二被下线
	status, env, _ := e.doJSONCookie(http.MethodPut, "/api/v1/users/me/password", map[string]any{
		"current_password": itestPassword, "new_password": "new-pass-cookie-1",
	}, session.Token.AccessToken, "", "")
	e.mustOK(status, env, "修改密码")

	status, env, hc := e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh",
		nil, "", otherCookie, "")
	if status != http.StatusUnauthorized || env.Code != errSessionInvalid.Code {
		t.Fatalf("被下线 web 设备的 Cookie 刷新应 401/%d，得到 HTTP %d code %d",
			errSessionInvalid.Code, status, env.Code)
	}
	if clr := setCookieRaw(hc); clr == "" || !strings.Contains(clr, "Max-Age=0") {
		t.Fatalf("确定性 401 应清 Cookie（Max-Age=0），得到 %q", clr)
	}
	// 发起改密的设备一不受影响：Cookie 照常续期
	status, env, _ = e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh",
		nil, "", webCookie, "")
	e.mustOK(status, env, "改密后当前设备 Cookie 仍可用")
}

// TestIntegrationDeviceListOnlyValidSessions 设备列表只列仍有效的会话：
// 登出、远程下线与已过期的设备都不再出现在 GET /auth/devices 里
// （total 与列表同口径），当前设备判定不受影响。
func TestIntegrationDeviceListOnlyValidSessions(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()
	email := e.itestEmail("devlist")
	// 精确总数断言：不经 createUser（其初始化登录会多一条设备行），
	// 直接开户并写固定密码
	res, err := e.svc.AdminCreateUser(context.Background(), AdminCreateRequest{
		Email: email, Nickname: "测试用户", Role: roleUser,
	})
	if err != nil {
		t.Fatalf("开户失败: %v", err)
	}
	hash, hashErr := passwordHashForTest(itestPassword)
	if hashErr != nil {
		t.Fatal(hashErr)
	}
	if _, err := e.svc.repo.SetPasswordAndRevokeDevices(context.Background(), res.User.ID, hash, ""); err != nil {
		t.Fatalf("写入测试密码失败: %v", err)
	}

	cur := e.login(email, "当前设备", "android")
	loggedOut := e.login(email, "将被登出", "android")
	expiredDev := e.login(email, "将被过期", "android")

	// 登出一台：换新会话查列表应看不到它
	status, env := e.doJSON(http.MethodPost, "/api/v1/auth/logout", map[string]any{}, loggedOut.Token.AccessToken)
	e.mustOK(status, env, "登出一台设备")

	// 过期一台：直接把 expires_at 拨到过去
	if err := e.db.Exec(`UPDATE devices SET expires_at = now() - interval '1 hour' WHERE id = ?`,
		deviceIDByName(t, e, expiredDev.User.ID, "将被过期")).Error; err != nil {
		t.Fatal(err)
	}

	// 远程下线一台：先再登一台用作发起方
	killer := e.login(email, "发起下线", "android")
	revokeTarget := e.login(email, "将被下线", "android")
	status, env = e.doJSON(http.MethodDelete, "/api/v1/auth/devices/"+
		deviceIDByName(t, e, revokeTarget.User.ID, "将被下线"), nil, killer.Token.AccessToken)
	e.mustOK(status, env, "远程下线一台设备")

	// 列表：只剩 当前设备 + 发起下线 两台
	status, env = e.doJSON(http.MethodGet, "/api/v1/auth/devices", nil, cur.Token.AccessToken)
	e.mustOK(status, env, "设备列表")
	var page iPage
	e.decode(env, &page)
	if page.Total != 2 || len(page.List) != 2 {
		names := make([]string, 0, len(page.List))
		for _, d := range page.List {
			names = append(names, d.DeviceName)
		}
		t.Fatalf("只应列出两台有效会话设备: total=%d names=%v", page.Total, names)
	}
	for _, d := range page.List {
		if d.DeviceName == "将被登出" || d.DeviceName == "将被过期" || d.DeviceName == "将被下线" {
			t.Fatalf("失效会话不应出现在列表: %s", d.DeviceName)
		}
	}
	current := false
	for _, d := range page.List {
		if d.IsCurrent && d.DeviceName == "当前设备" {
			current = true
		}
	}
	if !current {
		t.Fatal("当前设备判定应不受影响")
	}
}

// deviceIDByName 按设备名查设备 ID（用例断言辅助）。
func deviceIDByName(t *testing.T, e *itestEnv, userID, name string) string {
	t.Helper()
	var id string
	if err := e.db.Raw(`SELECT id FROM devices WHERE user_id = ? AND device_name = ?`, userID, name).
		Scan(&id).Error; err != nil || id == "" {
		t.Fatalf("查询设备 %s 失败: %v %q", name, err, id)
	}
	return id
}

// TestIntegrationRefresh429KeepsCookie 刷新超限 429：绝不清 Cookie
// （需要真实 Redis 的限流计数）。
func TestIntegrationRefresh429KeepsCookie(t *testing.T) {
	e := newItestEnv(t)
	if e.rdb == nil {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过限流集成测试")
	}
	e.bootstrapAdmin()
	email := e.itestEmail("cookielim")
	e.createUser(email)

	_, cookie, _ := e.cookieLogin(email, itestPassword, "网页端")

	// 额度内逐次刷新（每次用最新 Cookie 轮换），第 limiterRefreshDeviceMax+1 次 429
	limited := false
	for i := 0; i <= limiterRefreshDeviceMax; i++ {
		status, env, h := e.doJSONCookie(http.MethodPost, "/api/v1/auth/token/refresh", nil, "", cookie, "")
		if status == http.StatusTooManyRequests {
			limited = true
			if setCookieRaw(h) != "" {
				t.Fatalf("429 绝不清 Cookie: %v", h.Values("Set-Cookie"))
			}
			if env.Code != errs.ErrRateLimited.Code {
				t.Fatalf("429 业务码应为 %d，得到 %d", errs.ErrRateLimited.Code, env.Code)
			}
			break
		}
		e.mustOK(status, env, fmt.Sprintf("第 %d 次刷新", i+1))
		cookie = refreshCookieName + "=" + setCookieValue(h)
	}
	if !limited {
		t.Fatal("超过设备额度应出现 429")
	}
}
