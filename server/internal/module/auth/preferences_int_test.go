package auth

import (
	"net/http"
	"strings"
	"testing"
)

// iTonePrefs 镜像契约 UserPreferences 响应结构。
type iTonePrefs struct {
	Tone       string `json:"tone"`
	ToneCustom string `json:"tone_custom"`
	DebugMode  bool   `json:"debug_mode"`
}

// iToneStored 是 preferences 列的键值投影（jsonb 取文本，缺键为 NULL）。
type iToneStored struct {
	Tone       *string `gorm:"column:t"`
	ToneCustom *string `gorm:"column:tc"`
	DebugMode  *bool   `gorm:"column:dm"`
}

// readPrefsStored 读测试用户的 preferences 列投影（jsonb ->> 文本）。
func readPrefsStored(t *testing.T, e *itestEnv, userID string) iToneStored {
	t.Helper()
	var s iToneStored
	if err := e.db.Raw(`SELECT preferences->>'tone' AS t,
		preferences->>'tone_custom' AS tc,
		(preferences->>'debug_mode')::boolean AS dm
		FROM users WHERE id = ?`, userID).Scan(&s).Error; err != nil {
		t.Fatalf("查询 preferences 列失败: %v", err)
	}
	return s
}

// newPrefsUser 是偏好用例的公共准备：管理员开户 + 登录，返回
// 会话（拿 Bearer 令牌）与邮箱。
func newPrefsUser(t *testing.T, e *itestEnv, name string) (iSession, string) {
	t.Helper()
	e.bootstrapAdmin()
	email := e.itestEmail(name)
	e.createUser(email)
	return e.login(email, "偏好设备", "web"), email
}

// TestIntegrationPreferencesRoundtrip 偏好接口真库往返：GET 未设置时返回
// 默认 auto；PUT 写入后 GET 读回；响应与 users.preferences 列的存储一致
// （合并语义）。需要 AGENTMATE_TEST_PG_DSN。
func TestIntegrationPreferencesRoundtrip(t *testing.T) {
	e := newItestEnv(t)
	sess, _ := newPrefsUser(t, e, "prefs-rt")
	token := sess.Token.AccessToken

	// 未设置过：GET 返回默认 auto / 空串
	status, env := e.doJSON(http.MethodGet, "/api/v1/auth/preferences", nil, token)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("GET 偏好应 200，得到 HTTP %d code %d message %s", status, env.Code, env.Message)
	}
	var prefs iTonePrefs
	e.decode(env, &prefs)
	if prefs.Tone != "auto" || prefs.ToneCustom != "" {
		t.Fatalf("未设置时应返回默认 auto/空串，got %+v", prefs)
	}

	// PUT custom + 描述：响应回显归一结果
	status, env = e.doJSON(http.MethodPut, "/api/v1/auth/preferences",
		map[string]any{"tone": "custom", "tone_custom": "  像老朋友一样说话  "}, token)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("PUT 偏好应 200，得到 HTTP %d code %d message %s", status, env.Code, env.Message)
	}
	e.decode(env, &prefs)
	if prefs.Tone != "custom" || prefs.ToneCustom != "像老朋友一样说话" {
		t.Fatalf("PUT 应回显去空白后的结果，got %+v", prefs)
	}

	// GET 读回；列存储里的值与接口一致
	status, env = e.doJSON(http.MethodGet, "/api/v1/auth/preferences", nil, token)
	if status != http.StatusOK {
		t.Fatalf("GET 应 200，得到 %d", status)
	}
	e.decode(env, &prefs)
	if prefs.Tone != "custom" || prefs.ToneCustom != "像老朋友一样说话" {
		t.Fatalf("GET 应读回写入结果，got %+v", prefs)
	}
	stored := readPrefsStored(t, e, sess.User.ID)
	if stored.Tone == nil || *stored.Tone != "custom" || stored.ToneCustom == nil || *stored.ToneCustom != "像老朋友一样说话" {
		t.Fatalf("列存储应含写入的键值，got %+v", stored)
	}

	// 校验失败分支：非法枚举 → 422/11100；custom 空描述 → 422
	status, env = e.doJSON(http.MethodPut, "/api/v1/auth/preferences",
		map[string]any{"tone": "angry"}, token)
	if status != http.StatusUnprocessableEntity || env.Code != 11100 {
		t.Fatalf("非法枚举应 422/11100，得到 HTTP %d code %d", status, env.Code)
	}
	if !strings.Contains(env.Message, "tone") {
		t.Fatalf("错误说明应指出字段 tone，得到 %q", env.Message)
	}
	status, env = e.doJSON(http.MethodPut, "/api/v1/auth/preferences",
		map[string]any{"tone": "custom", "tone_custom": "   "}, token)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("custom 空描述应 422，得到 HTTP %d", status)
	}

	// 未登录被 401 拦截
	status, _ = e.doJSON(http.MethodGet, "/api/v1/auth/preferences", nil, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，得到 %d", status)
	}
}

// TestIntegrationPreferencesMergeKeepsUnknownKeys 真库验证合并语义：手工
// 在 preferences 列里放一个本接口未定义的键，PUT 语气后该键原样保留
// （jsonb 合并，不整列覆盖）；debug_mode 自 000063 起是已定义键，按请求体
// 重写（缺省 false），显式 true 落库并可读回。需要 AGENTMATE_TEST_PG_DSN。
func TestIntegrationPreferencesMergeKeepsUnknownKeys(t *testing.T) {
	e := newItestEnv(t)
	sess, _ := newPrefsUser(t, e, "prefs-merge")
	token := sess.Token.AccessToken

	// 手工塞一个「下一个切片」的键（debug_mode 已是已定义键，不再充当未知键）
	if err := e.db.Exec(`UPDATE users SET preferences = jsonb_set(preferences, '{future_pref}', '"keep-me"')
		WHERE id = ?`, sess.User.ID).Error; err != nil {
		t.Fatalf("预置未知键失败: %v", err)
	}

	status, env := e.doJSON(http.MethodPut, "/api/v1/auth/preferences",
		map[string]any{"tone": "gentle"}, token)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("PUT 偏好应 200，得到 HTTP %d code %d", status, env.Code)
	}

	stored := readPrefsStored(t, e, sess.User.ID)
	var future string
	if err := e.db.Raw(`SELECT preferences->>'future_pref' FROM users WHERE id = ?`,
		sess.User.ID).Scan(&future).Error; err != nil {
		t.Fatal(err)
	}
	if future != "keep-me" {
		t.Fatalf("未知键 future_pref 应原样保留，got %q", future)
	}
	if stored.DebugMode == nil || *stored.DebugMode {
		t.Fatalf("PUT 不带 debug_mode 应按 false 重写，got %+v", stored.DebugMode)
	}
	if stored.Tone == nil || *stored.Tone != "gentle" {
		t.Fatalf("已定义键应被写入，got %+v", stored)
	}

	// 显式打开 debug_mode：落库并可读回
	status, env = e.doJSON(http.MethodPut, "/api/v1/auth/preferences",
		map[string]any{"tone": "gentle", "debug_mode": true}, token)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("PUT debug_mode 应 200，得到 HTTP %d code %d", status, env.Code)
	}
	stored = readPrefsStored(t, e, sess.User.ID)
	if stored.DebugMode == nil || !*stored.DebugMode {
		t.Fatalf("debug_mode=true 应落库，got %+v", stored.DebugMode)
	}
	var prefs iTonePrefs
	status, env = e.doJSON(http.MethodGet, "/api/v1/auth/preferences", nil, token)
	e.decode(env, &prefs)
	if status != http.StatusOK || prefs.Tone != "gentle" || !prefs.DebugMode {
		t.Fatalf("GET 应 200 且返回 gentle/debug_mode=true，got HTTP %d %+v", status, prefs)
	}
}
