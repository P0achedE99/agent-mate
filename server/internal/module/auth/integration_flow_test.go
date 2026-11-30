package auth

// 集成用例主体：完整登录→刷新→设备→下线→重放被拒流程、
// 限流、引导幂等。账号一律由管理员创建（createUser 辅助），
// 环境变量开关见 integration_test.go 文件头注释。

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// TestIntegrationFullFlow 完整链路：管理员开户 → 登录 →
// 当前用户 → 改资料 → 刷新轮换 → 旧刷新令牌重放被拒且设备被吊销。
func TestIntegrationFullFlow(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()

	email := e.itestEmail("flow")
	u := e.createUser(email)
	if u.ID == "" || u.Email != email || u.Status != "active" || u.Role != "user" {
		t.Fatalf("开户返回的用户不对: %+v", u)
	}

	// ── 登录 ──
	//（平台 android：本用例经请求体续期并断言轮换，web 设备的刷新令牌在
	// HttpOnly Cookie 里，响应体为 null；Cookie 链路另见 integration_cookie_test.go）
	session := e.login(email, "Chrome 130 / Windows", "android")
	if session.User.ID != u.ID {
		t.Fatalf("登录用户应与注册一致: %+v vs %s", session.User, u.ID)
	}
	if session.Token.TokenType != "Bearer" {
		t.Fatalf("token_type 应为 Bearer: %+v", session.Token)
	}
	// 访问令牌 2h、刷新令牌 30d（测试装配口径，对应契约示例值）
	if session.Token.AccessTokenExpiresIn < 7100 || session.Token.AccessTokenExpiresIn > 7200 {
		t.Fatalf("访问令牌有效期应约 7200 秒: %d", session.Token.AccessTokenExpiresIn)
	}
	if session.Token.RefreshTokenExpiresIn < 2591000 {
		t.Fatalf("刷新令牌有效期应约 30 天: %d", session.Token.RefreshTokenExpiresIn)
	}

	// ── 当前用户 ──
	status, env := e.doJSON(http.MethodGet, "/api/v1/users/me", nil, session.Token.AccessToken)
	e.mustOK(status, env, "获取当前用户")
	var me iUser
	e.decode(env, &me)
	if me.ID != u.ID || me.Email != email {
		t.Fatalf("当前用户不对: %+v", me)
	}

	// 无令牌访问 → 401
	status, _ = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("无令牌应 401，得到 %d", status)
	}

	// ── 修改资料 ──
	status, env = e.doJSON(http.MethodPatch, "/api/v1/users/me", map[string]any{"nickname": "新昵称"}, session.Token.AccessToken)
	e.mustOK(status, env, "修改昵称")
	status, env = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, session.Token.AccessToken)
	e.mustOK(status, env, "复查当前用户")
	e.decode(env, &me)
	if me.Nickname != "新昵称" {
		t.Fatalf("昵称应已更新: %+v", me)
	}
	// 空更新 → 422
	status, _ = e.doJSON(http.MethodPatch, "/api/v1/users/me", map[string]any{}, session.Token.AccessToken)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("空更新应 422，得到 %d", status)
	}

	// ── 刷新轮换 ──
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/token/refresh", map[string]any{
		"refresh_token": session.Token.RefreshToken,
	}, "")
	e.mustOK(status, env, "刷新令牌")
	var pair iTokenPair
	e.decode(env, &pair)
	if pair.RefreshToken == session.Token.RefreshToken {
		t.Fatal("刷新应轮换出新刷新令牌")
	}

	// 旧刷新令牌重放 → 401，且该设备被吊销（最新的访问令牌随之失效）
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/token/refresh", map[string]any{
		"refresh_token": session.Token.RefreshToken,
	}, "")
	if status != http.StatusUnauthorized || env.Code != errSessionInvalid.Code {
		t.Fatalf("重放旧刷新令牌应 401/%d，得到 HTTP %d code %d", errSessionInvalid.Code, status, env.Code)
	}
	status, _ = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, pair.AccessToken)
	if status != http.StatusUnauthorized {
		t.Fatalf("重放命中后同设备访问令牌应 401，得到 %d", status)
	}

	// 用户不存在 → 401（不暴露邮箱是否存在）
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": e.itestEmail("nouser"), "password": itestPassword,
		"device_name": "d", "platform": "web",
	}, "")
	if status != http.StatusUnauthorized || env.Code != errBadCredentials.Code {
		t.Fatalf("错误凭据应 401/%d，得到 HTTP %d code %d", errBadCredentials.Code, status, env.Code)
	}
}

// TestIntegrationDeviceManagement 设备列表、远程下线、登出两种范围。
func TestIntegrationDeviceManagement(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()
	email := e.itestEmail("device")
	// 本用例断言设备精确总数：不经 createUser（其初始化登录会多出一条
	// 设备行，设备列表连已吊销行一起计数），改为直接开户并写固定密码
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
	// SetPasswordAndRevokeDevices 同语句清 must_change_password：直写
	// UpdatePasswordHash 会让强制改密拦截（403/11109）挡住设备列表
	if _, err := e.svc.repo.SetPasswordAndRevokeDevices(context.Background(), res.User.ID, hash, ""); err != nil {
		t.Fatalf("写入测试密码失败: %v", err)
	}

	var status int
	var env iEnv
	// 被下线设备用 android 平台：下线后经请求体验证其刷新令牌失效
	//（web 设备的令牌在 Cookie 里，走 integration_cookie_test.go 的链路）
	web := e.login(email, "待下线设备", "android")
	mobile := e.login(email, "手机端", "android")

	// ── 设备列表：两台；is_current 以请求方设备为准 ──
	webID, mobileID := listDeviceIDs(t, e, web.Token.AccessToken, 2)

	// ── 下线当前设备 → 400 ──
	status, env = e.doJSON(http.MethodDelete, "/api/v1/auth/devices/"+mobileID, nil, mobile.Token.AccessToken)
	if status != http.StatusBadRequest || env.Code != errRevokeCurrent.Code {
		t.Fatalf("下线当前设备应 400/%d，得到 HTTP %d code %d", errRevokeCurrent.Code, status, env.Code)
	}

	// ── 下线不存在的设备 → 404 ──
	status, env = e.doJSON(http.MethodDelete, "/api/v1/auth/devices/01960000-0000-7000-8000-00000000ffff", nil, mobile.Token.AccessToken)
	if status != http.StatusNotFound {
		t.Fatalf("下线不存在的设备应 404，得到 %d", status)
	}

	// ── 从手机端下线另一台设备 → 200，其两类令牌立即失效 ──
	status, env = e.doJSON(http.MethodDelete, "/api/v1/auth/devices/"+webID, nil, mobile.Token.AccessToken)
	e.mustOK(status, env, "下线另一台设备")
	status, _ = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, web.Token.AccessToken)
	if status != http.StatusUnauthorized {
		t.Fatalf("被下线设备的访问令牌应 401，得到 %d", status)
	}
	status, _ = e.doJSON(http.MethodPost, "/api/v1/auth/token/refresh", map[string]any{
		"refresh_token": web.Token.RefreshToken,
	}, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("被下线设备的刷新令牌应 401，得到 %d", status)
	}

	// ── 登出（缺省只当前设备）→ 手机端令牌失效 ──
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/logout", map[string]any{}, mobile.Token.AccessToken)
	e.mustOK(status, env, "登出当前设备")
	status, _ = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, mobile.Token.AccessToken)
	if status != http.StatusUnauthorized {
		t.Fatalf("登出后访问令牌应 401，得到 %d", status)
	}

	// ── all_devices 登出：再登两台后全部吊销 ──
	s1 := e.login(email, "设备一", "web")
	s2 := e.login(email, "设备二", "android")
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/logout", map[string]any{"all_devices": true}, s1.Token.AccessToken)
	e.mustOK(status, env, "全设备登出")
	for name, tok := range map[string]string{
		"设备一": s1.Token.AccessToken, "设备二": s2.Token.AccessToken,
	} {
		status, _ = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, tok)
		if status != http.StatusUnauthorized {
			t.Fatalf("%s 的访问令牌在全设备登出后应 401，得到 %d", name, status)
		}
	}
}

// listDeviceIDs 拉取设备列表并断言数量，返回（当前设备 ID, 其他设备 ID）。
func listDeviceIDs(t *testing.T, e *itestEnv, token string, wantTotal int64) (string, string) {
	t.Helper()
	status, env := e.doJSON(http.MethodGet, "/api/v1/auth/devices", nil, token)
	e.mustOK(status, env, "设备列表")
	var page iPage
	e.decode(env, &page)
	if page.Total != wantTotal || len(page.List) != int(wantTotal) {
		t.Fatalf("设备分页不对: total=%d len=%d want=%d", page.Total, len(page.List), wantTotal)
	}
	current, other := "", ""
	for _, d := range page.List {
		if d.IsCurrent {
			if current != "" {
				t.Fatal("is_current 应只标一台设备")
			}
			current = d.ID
		} else {
			other = d.ID
		}
	}
	if current == "" {
		t.Fatal("列表里应有一台当前设备")
	}
	return current, other
}

// TestIntegrationChangePassword 改密：旧密码校验、其他设备被吊销、新密码可登录。
func TestIntegrationChangePassword(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()
	email := e.itestEmail("passwd")
	e.createUser(email)

	web := e.login(email, "网页端", "web")
	mobile := e.login(email, "手机端", "android")

	// 旧密码错误 → 400
	status, env := e.doJSON(http.MethodPut, "/api/v1/users/me/password", map[string]any{
		"current_password": "definitely-wrong", "new_password": "brand-new-pass-1",
	}, web.Token.AccessToken)
	if status != http.StatusBadRequest || env.Code != errCurrentPasswordWrong.Code {
		t.Fatalf("旧密码错误应 400/%d，得到 HTTP %d code %d", errCurrentPasswordWrong.Code, status, env.Code)
	}

	// 正确改密 → 200
	status, env = e.doJSON(http.MethodPut, "/api/v1/users/me/password", map[string]any{
		"current_password": itestPassword, "new_password": "brand-new-pass-1",
	}, web.Token.AccessToken)
	e.mustOK(status, env, "修改密码")

	// 其他设备（手机端）被吊销，当前设备（网页端）保留
	status, _ = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, mobile.Token.AccessToken)
	if status != http.StatusUnauthorized {
		t.Fatalf("改密后其他设备应 401，得到 %d", status)
	}
	status, _ = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, web.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("改密后当前设备应仍可用，得到 %d", status)
	}

	// 新密码可登录，旧密码失效
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": email, "password": "brand-new-pass-1",
		"device_name": "新密码登录", "platform": "web",
	}, "")
	e.mustOK(status, env, "新密码登录")
	status, _ = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": email, "password": itestPassword,
		"device_name": "旧密码登录", "platform": "web",
	}, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("旧密码应失效，得到 %d", status)
	}
}

// TestIntegrationRateLimit 登录失败超阈值 → 429；换邮箱不受影响。
func TestIntegrationRateLimit(t *testing.T) {
	e := newItestEnv(t)
	if e.rdb == nil {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过限流集成测试")
	}
	e.bootstrapAdmin()
	email := e.itestEmail("ratelimit")
	e.createUser(email)

	// 前 10 次失败返回 401，第 11 次返回 429
	sawLimited := false
	var status int
	var env iEnv
	for i := 1; i <= limiterMaxAttempts+1; i++ {
		status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
			"email": email, "password": "bad-pass-number",
			"device_name": "d", "platform": "web",
		}, "")
		if status == http.StatusTooManyRequests {
			if i <= limiterMaxAttempts {
				t.Fatalf("第 %d 次就 429，阈值过紧", i)
			}
			if env.Code != errs.ErrRateLimited.Code {
				t.Fatalf("429 业务码应为 %d，得到 %d", errs.ErrRateLimited.Code, env.Code)
			}
			sawLimited = true
			continue
		}
		if status != http.StatusUnauthorized {
			t.Fatalf("第 %d 次失败登录应 401，得到 %d code %d", i, status, env.Code)
		}
	}
	if !sawLimited {
		t.Fatal("超过阈值后应出现 429")
	}

	// 同桶的正确密码登录也已被限流
	status, _ = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": email, "password": itestPassword,
		"device_name": "d", "platform": "web",
	}, "")
	if status != http.StatusTooManyRequests {
		t.Fatalf("同桶的正确密码登录也应 429，得到 %d", status)
	}

	// 换邮箱：不受影响
	email2 := e.itestEmail("ratelimit2")
	e.createUser(email2)
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": email2, "password": itestPassword,
		"device_name": "d", "platform": "web",
	}, "")
	e.mustOK(status, env, "另一邮箱登录")
}

// TestIntegrationBootstrapIdempotent 引导幂等：连续两次只建一个管理员；
// 占位密码引导失败且不落库。
func TestIntegrationBootstrapIdempotent(t *testing.T) {
	e := newItestEnv(t)
	ctx := context.Background()

	if err := e.mod.CreateAdminOnce(ctx, e.admin, itestAdminPass); err != nil {
		t.Fatalf("首次引导失败: %v", err)
	}
	if err := e.mod.CreateAdminOnce(ctx, e.admin, itestAdminPass); err != nil {
		t.Fatalf("第二次引导应幂等跳过: %v", err)
	}
	var count int64
	if err := e.db.Table("users").Where("email = ?", e.admin).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("管理员应恰好 1 条，实际 %d", count)
	}
	var row struct {
		PasswordHash string
		Role         string
	}
	if err := e.db.Table("users").Select("password_hash", "role").
		Where("email = ?", e.admin).Scan(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Role != "admin" {
		t.Fatalf("角色应为 admin: %+v", row)
	}

	// 占位密码：报错且指明字段，不创建用户
	other := e.itestEmail("placeholder-admin")
	err := e.mod.CreateAdminOnce(ctx, other, "CHANGE_ME_admin_password")
	if err == nil {
		t.Fatal("占位密码应导致引导失败")
	}
	if !strings.Contains(err.Error(), "bootstrap.admin_password") || strings.Contains(err.Error(), "CHANGE_ME_admin_password") {
		t.Fatalf("错误信息应指明字段且不回显配置值: %v", err)
	}
	var n int64
	e.db.Table("users").Where("email = ?", other).Count(&n)
	if n != 0 {
		t.Fatal("占位密码时不应创建用户")
	}
}
