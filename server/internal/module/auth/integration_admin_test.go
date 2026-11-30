package auth

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 管理员账号管理的集成测试：真实 PostgreSQL 与 Redis
//（AGENTMATE_TEST_PG_DSN + AGENTMATE_TEST_REDIS_ADDR，未设置则跳过）。
// 覆盖验收清单：创建账号 → 初始密码只在响应出现 → 首登标记为真 →
// 非例外接口 403/11109 → 例外接口可用 → 改密解除；重置/停用/启用、
// 自我保护、权限与校验、列表、事件通知。

// itAdminLogin 用引导管理员（e.admin / itestAdminPass）登录，返回会话。
func itAdminLogin(t *testing.T, e *itestEnv) iSession {
	t.Helper()
	e.bootstrapAdmin()
	status, env := e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": e.admin, "password": itestAdminPass,
		"device_name": "管理员控制台", "platform": "web",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("管理员登录应成功: HTTP %d %s", status, env.Message)
	}
	var session iSession
	e.decode(env, &session)
	if session.User.MustChangePassword {
		t.Fatal("引导创建的管理员标记应为假")
	}
	if session.User.Role != "admin" {
		t.Fatalf("引导管理员角色应为 admin: %+v", session.User)
	}
	return session
}

// itPostAdminUser 调创建账号接口。
func itPostAdminUser(t *testing.T, e *itestEnv, adminToken, email, nickname, role string) (int, iEnv) {
	t.Helper()
	body := map[string]any{"email": email}
	if nickname != "" {
		body["nickname"] = nickname
	}
	if role != "" {
		body["role"] = role
	}
	return e.doJSON(http.MethodPost, "/api/v1/admin/users", body, adminToken)
}

func TestIntegrationAdminCreateAndForcedChange(t *testing.T) {
	e := newItestEnv(t)
	admin := itAdminLogin(t, e)
	forcedEmail := e.itestEmail("forced")

	// 创建账号 → 201，data 为 {user, initial_password}
	status, env := itPostAdminUser(t, e, admin.Token.AccessToken, forcedEmail, "被强制用户", "")
	if status != http.StatusCreated {
		t.Fatalf("创建应 201，得到 %d %s", status, env.Message)
	}
	var res struct {
		User            iUser  `json:"user"`
		InitialPassword string `json:"initial_password"`
	}
	if err := json.Unmarshal(env.Data, &res); err != nil {
		t.Fatalf("data 形状不对: %v（%s）", err, env.Data)
	}
	if !res.User.MustChangePassword || res.User.Role != "user" {
		t.Fatalf("新账号应标记为真且默认 user: %+v", res.User)
	}
	if len(res.InitialPassword) != 16 {
		t.Fatalf("初始密码长度应为 16")
	}

	// 用初始密码登录成功，用户对象带标记为真；last_login_at 首次登录后非空
	//（平台 android：刷新令牌要从响应体取走请求体续期，web 设备的令牌在 Cookie 里）
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": forcedEmail, "password": res.InitialPassword,
		"device_name": "首登设备", "platform": "android",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("初始密码登录应成功: HTTP %d %s", status, env.Message)
	}
	var session iSession
	e.decode(env, &session)
	if !session.User.MustChangePassword {
		t.Fatalf("登录响应应带标记为真: %+v", session.User)
	}
	tok := session.Token.AccessToken

	// GET /users/me：例外接口可用，且带标记
	status, env = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, tok)
	if status != http.StatusOK || env.Code != errs.CodeOK {
		t.Fatalf("/users/me 应可用: HTTP %d code %d", status, env.Code)
	}
	var me iUser
	e.decode(env, &me)
	if !me.MustChangePassword {
		t.Fatalf("/users/me 应带标记为真: %+v", me)
	}

	// 非例外受保护接口：403/11109
	for _, tc := range []struct{ method, path string }{
		{http.MethodPatch, "/api/v1/users/me"},
		{http.MethodGet, "/api/v1/auth/devices"},
	} {
		status, env = e.doJSON(tc.method, tc.path, map[string]any{"nickname": "改名"}, tok)
		if status != http.StatusForbidden || env.Code != 11109 {
			t.Fatalf("%s %s 应 403/11109，得到 HTTP %d code %d message %s",
				tc.method, tc.path, status, env.Code, env.Message)
		}
		if env.Message != "请先设置新密码后再使用" {
			t.Fatalf("11109 说明不对: %s", env.Message)
		}
	}

	// 刷新（公开路由）与登出（例外）可用
	status, env = e.itRefresh(session.Token.RefreshToken)
	if status != http.StatusOK {
		t.Fatalf("强制改密期间刷新应可用: HTTP %d %s", status, env.Message)
	}
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/logout", nil, session.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("强制改密期间登出应可用: HTTP %d %s", status, env.Message)
	}

	// 重新登录（登出吊销了设备）并改密：相同密码 → 422/11112；成功 → 标记解除
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": forcedEmail, "password": res.InitialPassword,
		"device_name": "改密设备", "platform": "web",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("再次登录应成功: HTTP %d %s", status, env.Message)
	}
	e.decode(env, &session)
	tok = session.Token.AccessToken

	status, env = e.doJSON(http.MethodPut, "/api/v1/users/me/password", map[string]any{
		"current_password": res.InitialPassword, "new_password": res.InitialPassword,
	}, tok)
	if status != http.StatusUnprocessableEntity || env.Code != 11112 {
		t.Fatalf("新密码与当前相同应 422/11112，得到 HTTP %d code %d", status, env.Code)
	}

	// 当前密码错误 → 400/11107
	status, env = e.doJSON(http.MethodPut, "/api/v1/users/me/password", map[string]any{
		"current_password": "wrong-current-pass", "new_password": "brand-new-pass-9",
	}, tok)
	if status != http.StatusBadRequest || env.Code != errCurrentPasswordWrong.Code {
		t.Fatalf("当前密码错误应 400/11107，得到 HTTP %d code %d", status, env.Code)
	}

	// 改密成功：标记解除
	status, env = e.doJSON(http.MethodPut, "/api/v1/users/me/password", map[string]any{
		"current_password": res.InitialPassword, "new_password": "brand-new-pass-9",
	}, tok)
	if status != http.StatusOK {
		t.Fatalf("改密应成功: HTTP %d %s", status, env.Message)
	}
	status, env = e.doJSON(http.MethodGet, "/api/v1/users/me", nil, tok)
	e.decode(env, &me)
	if me.MustChangePassword {
		t.Fatalf("改密后标记应解除: %+v", me)
	}
	if me.LastLoginAt == nil {
		t.Fatal("登录过之后 last_login_at 应非空")
	}

	// 非例外接口恢复可用
	status, _ = e.doJSON(http.MethodPatch, "/api/v1/users/me", map[string]any{"nickname": "改完密了"}, tok)
	if status != http.StatusOK {
		t.Fatalf("改密后受保护接口应恢复: HTTP %d", status)
	}

	// 新密码可再登录，标记为假
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": forcedEmail, "password": "brand-new-pass-9",
		"device_name": "复查", "platform": "web",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("新密码登录应成功: HTTP %d %s", status, env.Message)
	}
	e.decode(env, &session)
	if session.User.MustChangePassword {
		t.Fatalf("改密后的用户标记应为假: %+v", session.User)
	}
}

func TestIntegrationAdminResetPasswordFlow(t *testing.T) {
	e := newItestEnv(t)
	admin := itAdminLogin(t, e)
	resetEmail := e.itestEmail("resetme")
	status, env := itPostAdminUser(t, e, admin.Token.AccessToken, resetEmail, "", "")
	if status != http.StatusCreated {
		t.Fatalf("创建应 201: %d %s", status, env.Message)
	}
	var created struct {
		User            iUser  `json:"user"`
		InitialPassword string `json:"initial_password"`
	}
	_ = json.Unmarshal(env.Data, &created)

	// 用户用初始密码登录一台设备（用于验证重置后会被下线并收到事件）
	sub := subscribeHub(t, e, created.User.ID)
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": resetEmail, "password": created.InitialPassword,
		"device_name": "重置前设备", "platform": "web",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("初始密码登录应成功: HTTP %d %s", status, env.Message)
	}
	var firstLogin iSession
	e.decode(env, &firstLogin)
	firstDevID := itNewestDeviceID(t, e, created.User.ID)

	// 重置 → 200 {initial_password}
	status, env = e.doJSON(http.MethodPost, "/api/v1/admin/users/"+created.User.ID+"/password/reset",
		nil, admin.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("重置应 200: HTTP %d %s", status, env.Message)
	}
	var reset struct {
		InitialPassword string `json:"initial_password"`
	}
	_ = json.Unmarshal(env.Data, &reset)

	// 初始密码在重置后立即失效
	status, _ = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": resetEmail, "password": created.InitialPassword, "device_name": "旧密码", "platform": "web",
	}, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("重置前的初始密码应失效: HTTP %d", status)
	}

	// 重置前的设备（首登那台）被下线并收到 admin_reset 事件
	got := waitRevoked(t, sub, firstDevID)
	if got.Reason != RevokeReasonAdminReset {
		t.Fatalf("重置通知原因应为 admin_reset，得到 %q", got.Reason)
	}

	// 用新的初始密码登录 → 标记为真
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": resetEmail, "password": reset.InitialPassword,
		"device_name": "重置后", "platform": "web",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("新初始密码登录应成功: HTTP %d %s", status, env.Message)
	}
	var session iSession
	e.decode(env, &session)
	if !session.User.MustChangePassword {
		t.Fatalf("重置后首登标记应为真: %+v", session.User)
	}
}

func TestIntegrationAdminDisableEnable(t *testing.T) {
	e := newItestEnv(t)
	admin := itAdminLogin(t, e)
	toggleEmail := e.itestEmail("toggle")
	status, env := itPostAdminUser(t, e, admin.Token.AccessToken, toggleEmail, "", "")
	if status != http.StatusCreated {
		t.Fatal("创建应 201")
	}
	var created struct {
		User            iUser  `json:"user"`
		InitialPassword string `json:"initial_password"`
	}
	if err := json.Unmarshal(env.Data, &created); err != nil {
		t.Fatalf("data 形状不对: %v", err)
	}

	// 用初始密码登录一台设备并订阅
	sub := subscribeHub(t, e, created.User.ID)
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": toggleEmail, "password": created.InitialPassword,
		"device_name": "待停用设备", "platform": "web",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("初始密码登录应成功: HTTP %d %s", status, env.Message)
	}
	toggleDevID := itNewestDeviceID(t, e, created.User.ID)

	// 停用 → 200；登录/续期/受保护接口都是 403/11110；设备下线并收到 admin_disabled
	status, env = e.doJSON(http.MethodPatch, "/api/v1/admin/users/"+created.User.ID,
		map[string]any{"status": "disabled"}, admin.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("停用应 200: HTTP %d %s", status, env.Message)
	}
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": toggleEmail, "password": created.InitialPassword, "device_name": "d", "platform": "web",
	}, "")
	if status != http.StatusForbidden || env.Code != 11110 {
		t.Fatalf("停用后登录应 403/11110，得到 HTTP %d code %d", status, env.Code)
	}
	got := waitRevoked(t, sub, toggleDevID)
	if got.Reason != RevokeReasonAdminDisabled {
		t.Fatalf("停用通知原因应为 admin_disabled，得到 %q", got.Reason)
	}

	// 启用 → 登录恢复
	status, env = e.doJSON(http.MethodPatch, "/api/v1/admin/users/"+created.User.ID,
		map[string]any{"status": "active"}, admin.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("启用应 200: HTTP %d %s", status, env.Message)
	}
	// 启用后恢复登录（管理员建号的用户初始密码未被重置过，仍可用）
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": toggleEmail, "password": created.InitialPassword, "device_name": "启用后", "platform": "web",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("启用后登录应恢复: HTTP %d %s", status, env.Message)
	}
}

func TestIntegrationAdminPermissionsAndValidation(t *testing.T) {
	e := newItestEnv(t)
	admin := itAdminLogin(t, e)
	session, email := itestRegisterAndLogin(t, e, "plain") // 普通用户
	userTok := session.Token.AccessToken

	// 非管理员访问四个管理员接口 → 403/11111
	var status int
	var env iEnv
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/admin/users"},
		{http.MethodPost, "/api/v1/admin/users"},
		{http.MethodPatch, "/api/v1/admin/users/" + session.User.ID},
		{http.MethodPost, "/api/v1/admin/users/" + session.User.ID + "/password/reset"},
	} {
		status, env = e.doJSON(tc.method, tc.path, map[string]any{"email": "x@example.com"}, userTok)
		if status != http.StatusForbidden || env.Code != 11111 {
			t.Fatalf("%s %s 非管理员应 403/11111，得到 HTTP %d code %d message %s",
				tc.method, tc.path, status, env.Code, env.Message)
		}
		if env.Message != "需要管理员权限" {
			t.Fatalf("11111 说明不对: %s", env.Message)
		}
	}

	// 邮箱已存在 → 409/11102
	status, env = itPostAdminUser(t, e, admin.Token.AccessToken, email, "", "")
	if status != http.StatusConflict || env.Code != errEmailTaken.Code {
		t.Fatalf("重复邮箱应 409/11102，得到 HTTP %d code %d", status, env.Code)
	}
	// 邮箱格式不合法 → 422
	status, env = itPostAdminUser(t, e, admin.Token.AccessToken, "bad-email", "", "")
	if status != http.StatusUnprocessableEntity || env.Code != errValidation.Code {
		t.Fatalf("非法邮箱应 422，得到 HTTP %d code %d", status, env.Code)
	}
	// role 不合法 → 422
	status, env = itPostAdminUser(t, e, admin.Token.AccessToken, e.itestEmail("rolebad"), "", "root")
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("非法 role 应 422，得到 HTTP %d %s", status, env.Message)
	}

	// 管理员修改自己的角色或状态 → 422/11113
	status, env = e.doJSON(http.MethodPatch, "/api/v1/admin/users/"+admin.User.ID,
		map[string]any{"role": "user"}, admin.Token.AccessToken)
	if status != http.StatusUnprocessableEntity || env.Code != 11113 {
		t.Fatalf("改自己的角色应 422/11113，得到 HTTP %d code %d", status, env.Code)
	}
	// 只改自己的昵称允许
	status, env = e.doJSON(http.MethodPatch, "/api/v1/admin/users/"+admin.User.ID,
		map[string]any{"nickname": "管理员自改名"}, admin.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("改自己的昵称应允许: HTTP %d %s", status, env.Message)
	}

	// PATCH status 取值不合法 → 422
	status, env = itPostAdminUser(t, e, admin.Token.AccessToken, e.itestEmail("statusbad"), "", "")
	if status != http.StatusCreated {
		t.Fatal("创建应 201")
	}
	var created struct {
		User iUser `json:"user"`
	}
	_ = json.Unmarshal(env.Data, &created)
	status, env = e.doJSON(http.MethodPatch, "/api/v1/admin/users/"+created.User.ID,
		map[string]any{"status": "gone"}, admin.Token.AccessToken)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("非法 status 应 422，得到 HTTP %d %s", status, env.Message)
	}

	// 目标不存在 → 404
	status, _ = e.doJSON(http.MethodPatch, "/api/v1/admin/users/01960000-0000-7000-8000-00000000fff2",
		map[string]any{"nickname": "x"}, admin.Token.AccessToken)
	if status != http.StatusNotFound {
		t.Fatalf("目标不存在应 404，得到 %d", status)
	}
	// 路径参数不是 UUID → 404（不打到数据库，不是 500）
	status, _ = e.doJSON(http.MethodPatch, "/api/v1/admin/users/None",
		map[string]any{"nickname": "x"}, admin.Token.AccessToken)
	if status != http.StatusNotFound {
		t.Fatalf("非 UUID 路径参数应 404，得到 %d", status)
	}
	status, _ = e.doJSON(http.MethodPost, "/api/v1/admin/users/None/password/reset",
		nil, admin.Token.AccessToken)
	if status != http.StatusNotFound {
		t.Fatalf("重置接口的非 UUID 路径参数应 404，得到 %d", status)
	}
}

func TestIntegrationAdminUserList(t *testing.T) {
	e := newItestEnv(t)
	admin := itAdminLogin(t, e)
	listaEmail := e.itestEmail("lista")
	listbEmail := e.itestEmail("listb")
	// 数据：普通用户若干 + 一个管理员（bootstrap admin 自身也是 admin）
	status, _ := itPostAdminUser(t, e, admin.Token.AccessToken, listaEmail, "阿法", "user")
	if status != http.StatusCreated {
		t.Fatal("创建 A 应 201")
	}
	time.Sleep(10 * time.Millisecond) // created_at 微秒精度，拉开排序
	status, _ = itPostAdminUser(t, e, admin.Token.AccessToken, listbEmail, "贝塔", "admin")
	if status != http.StatusCreated {
		t.Fatal("创建 B 应 201")
	}
	time.Sleep(10 * time.Millisecond)
	itestRegisterAndLogin(t, e, "listc") // 邀请码注册用户（标记为假）

	// 全量列表：data 为 {list,total,page,page_size}，创建时间倒序（最新的 B 在前）
	status, env := e.doJSON(http.MethodGet, "/api/v1/admin/users?page=1&page_size=50", nil, admin.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("列表应 200: HTTP %d %s", status, env.Message)
	}
	var page struct {
		List     []iUser `json:"list"`
		Total    int64   `json:"total"`
		Page     int     `json:"page"`
		PageSize int     `json:"page_size"`
	}
	if err := json.Unmarshal(env.Data, &page); err != nil {
		t.Fatalf("data 应是分页对象: %v（%s）", err, env.Data)
	}
	if page.Total < 4 || page.PageSize != 50 {
		t.Fatalf("分页字段不对: total=%d page_size=%d", page.Total, page.PageSize)
	}
	// 最新创建的是邀请注册用户 listc，其后是管理员创建的 list-b
	if len(page.List) < 2 || page.List[0].Email != itestEmailOf(t, e, "listc") || page.List[1].Email != e.itestEmail("listb") {
		t.Fatalf("应按创建时间倒序: %+v", page.List)
	}
	// 用户字段齐全：must_change_password、last_login_at（邀请注册用户首次登录过）
	var invited *iUser
	for i := range page.List {
		if page.List[i].Email == itestEmailOf(t, e, "listc") {
			invited = &page.List[i]
		}
	}
	if invited == nil {
		t.Fatalf("列表应包含邀请注册用户: %+v", page.List)
	}
	if invited.MustChangePassword {
		t.Fatal("邀请注册用户标记应为假")
	}
	if invited.LastLoginAt == nil {
		t.Fatal("登录过的用户 last_login_at 应非空")
	}

	// 搜索（昵称子串）
	status, env = e.doJSON(http.MethodGet, "/api/v1/admin/users?search=%E9%98%BF%E6%B3%95&page=1&page_size=50", nil, admin.Token.AccessToken)
	_ = json.Unmarshal(env.Data, &page)
	// 历史运行可能残留同昵称用户：断言「至少命中一条，且全部命中昵称」
	if status != http.StatusOK || page.Total < 1 || len(page.List) < 1 {
		t.Fatalf("按昵称搜索不对: HTTP %d total=%d", status, page.Total)
	}
	for _, u := range page.List {
		if u.Nickname != "阿法" {
			t.Fatalf("搜索结果应都命中昵称: %+v", u)
		}
	}

	// 过滤 role=admin
	status, env = e.doJSON(http.MethodGet, "/api/v1/admin/users?role=admin&page=1&page_size=50", nil, admin.Token.AccessToken)
	_ = json.Unmarshal(env.Data, &page)
	if status != http.StatusOK || page.Total < 1 {
		t.Fatalf("role=admin 过滤不对: HTTP %d total=%d", status, page.Total)
	}
	for _, u := range page.List {
		if u.Role != "admin" {
			t.Fatalf("过滤结果混入非管理员: %+v", u)
		}
	}

	// 过滤 status + 分页
	status, env = e.doJSON(http.MethodGet, "/api/v1/admin/users?status=active&page=1&page_size=2", nil, admin.Token.AccessToken)
	_ = json.Unmarshal(env.Data, &page)
	if status != http.StatusOK || page.PageSize != 2 || len(page.List) > 2 {
		t.Fatalf("分页参数不对: HTTP %d page_size=%d len=%d", status, page.PageSize, len(page.List))
	}

	// 取值不合法 → 422
	status, env = e.doJSON(http.MethodGet, "/api/v1/admin/users?role=root", nil, admin.Token.AccessToken)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("非法 role 过滤应 422，得到 HTTP %d %s", status, env.Message)
	}
}

// itestEmailOf 还原 itestEmail(prefix)（登录/断言用）。
func itestEmailOf(t *testing.T, e *itestEnv, prefix string) string {
	t.Helper()
	return e.itestEmail(prefix)
}
