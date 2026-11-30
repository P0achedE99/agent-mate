// integration_test.go 是系统设置的真库集成测试：system_settings 的读写闭环、
// PUT 合并语义（未知键原样保留）、公告与管理员接口的 HTTP 形状。
// 需要 AGENTMATE_TEST_PG_DSN（一次性测试库）。
package syssettings

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// stubVerifier 是集成测试用的登录校验器：身份由用例指定（含角色）。
type stubVerifier struct{ userID, role string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, Role: v.role}, nil
}

// setupDB 打开一次性测试库并把迁移跑到最新。
func setupDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过系统设置集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

// cleanSettings 清掉本模块的键与测试用外来键（幂等准备）。
func cleanSettings(t *testing.T, db *gorm.DB) {
	t.Helper()
	del := func() {
		for _, k := range []string{
			KeyLoginNotice, "int_foreign_key",
		} {
			if err := db.Exec(`DELETE FROM system_settings WHERE key = ?`, k).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	// 用例结束后再清一次：system_settings 是共享表，不给同库的其它包用例留脏键
	t.Cleanup(del)
	del()
}

// mount 构造挂好路由的 gin 引擎（管理员校验器用假实现）。
func mount(t *testing.T, svc *Service) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewHandler(svc, stubVerifier{userID: "01970000-0000-7000-8000-00000000ad01", role: "admin"}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r
}

// doJSON 发一个 JSON 请求并返回状态码与响应体。
func doJSON(t *testing.T, r *gin.Engine, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body == nil {
		rd = bytes.NewReader(nil)
	} else {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是 JSON: %s", w.Body.String())
	}
	return w.Code, env
}

// TestIntSettingsRoundTrip 读写闭环：缺省即默认 → PUT 生效并立即读到新值
// （写后缓存失效）→ 新实例读到落库值 → 删除行回到默认。
func TestIntSettingsRoundTrip(t *testing.T) {
	db := setupDB(t)
	cleanSettings(t, db)
	svc := NewService(db, zerolog.Nop())
	ctx := context.Background()

	// 缺省即默认
	values, err := svc.GetAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if values[KeyLoginNotice] != "" {
		t.Fatalf("公告缺省应为空串: %v", values[KeyLoginNotice])
	}

	// PUT 后立即读到新值（写后缓存失效，不等 TTL）
	values, err = svc.Put(ctx, map[string]any{
		KeyLoginNotice: "周一维护",
	})
	if err != nil {
		t.Fatal(err)
	}
	if values[KeyLoginNotice] != "周一维护" {
		t.Fatalf("PUT 返回值不对: %v", values)
	}
	if svc.LoginNotice(ctx) != "周一维护" {
		t.Fatalf("公告应写库并可读回: %q", svc.LoginNotice(ctx))
	}

	// 新实例（新缓存）也读到落库的值
	svc2 := NewService(db, zerolog.Nop())
	if svc2.LoginNotice(ctx) != "周一维护" {
		t.Fatal("新实例应从库里读到已保存的值")
	}

	// 删除行 → 回到默认
	if err := db.Exec(`DELETE FROM system_settings WHERE key = ?`, KeyLoginNotice).Error; err != nil {
		t.Fatal(err)
	}
	svc3 := NewService(db, zerolog.Nop())
	if svc3.LoginNotice(ctx) != "" {
		t.Fatal("行删除后应回到默认空串")
	}
}

// TestIntPutKeepsForeignKeys PUT 的合并语义：请求里的未知键忽略不写；
// 存储里非本模块的键（引导标记等）原样保留。
func TestIntPutKeepsForeignKeys(t *testing.T) {
	db := setupDB(t)
	cleanSettings(t, db)
	if err := db.Exec(`INSERT INTO system_settings (key, value) VALUES ('int_foreign_key', '{"keep":true}'::jsonb)
		ON CONFLICT (key) DO UPDATE SET value = '{"keep":true}'::jsonb`).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewService(db, zerolog.Nop())
	ctx := context.Background()

	if _, err := svc.Put(ctx, map[string]any{
		"brand_new_unknown_key": "x",
	}); err != nil {
		t.Fatal(err)
	}
	var v string
	if err := db.Raw(`SELECT value->>'keep' FROM system_settings WHERE key = 'int_foreign_key'`).Scan(&v).Error; err != nil {
		t.Fatal(err)
	}
	if v != "true" {
		t.Fatalf("外来键应原样保留: %q", v)
	}
	var n int64
	if err := db.Raw(`SELECT count(*) FROM system_settings WHERE key = 'brand_new_unknown_key'`).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("请求里的未知键不应写库")
	}
}

// TestIntSettingsHTTP 接口形状：公告接口不需要登录；管理员接口读写全量设置；
// 校验失败 422/15300 且指出字段；普通用户身份被 RequireAdmin 拦下（403/11111）。
func TestIntSettingsHTTP(t *testing.T) {
	db := setupDB(t)
	cleanSettings(t, db)
	svc := NewService(db, zerolog.Nop())
	r := mount(t, svc)
	ctx := context.Background()

	// 公告接口：公开（本引擎的管理员校验器对任意令牌放行，公告接口根本
	// 不挂校验中间件——带不带令牌都应 200）
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/system/notice", nil)
	if code != http.StatusOK {
		t.Fatalf("公告接口应 200: %d %v", code, env)
	}
	if data, _ := env["data"].(map[string]any); data == nil {
		if _, ok := env["data"].(map[string]any); !ok {
			t.Fatalf("公告响应应有 data 对象: %v", env)
		}
	}
	if _, err := svc.Put(ctx, map[string]any{KeyLoginNotice: "升级公告"}); err != nil {
		t.Fatal(err)
	}
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/system/notice", nil)
	if code != http.StatusOK {
		t.Fatalf("公告接口应 200: %d %v", code, env)
	}
	data, _ := env["data"].(map[string]any)
	if data["login_notice"] != "升级公告" {
		t.Fatalf("公告应可读回: %v", data)
	}

	// 管理员 GET：全量已知键
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/admin/settings", nil)
	if code != http.StatusOK {
		t.Fatalf("管理员读设置应 200: %d %v", code, env)
	}
	data, _ = env["data"].(map[string]any)
	if _, ok := data[KeyLoginNotice]; !ok {
		t.Fatalf("GET 应回全量已知键: %v", data)
	}

	// 管理员 PUT：生效并返回全量
	code, env = doJSON(t, r, http.MethodPut, "/api/v1/admin/settings",
		map[string]any{KeyLoginNotice: "HTTP 维护公告"})
	if code != http.StatusOK {
		t.Fatalf("管理员写设置应 200: %d %v", code, env)
	}
	if data, _ = env["data"].(map[string]any); data[KeyLoginNotice] != "HTTP 维护公告" {
		t.Fatalf("PUT 返回值不对: %v", env["data"])
	}
	if svc.LoginNotice(ctx) != "HTTP 维护公告" {
		t.Fatal("HTTP PUT 后应立即生效")
	}

	// 公告超长 → 422/15300
	long := make([]rune, 501)
	for i := range long {
		long[i] = '字'
	}
	code, env = doJSON(t, r, http.MethodPut, "/api/v1/admin/settings",
		map[string]any{KeyLoginNotice: string(long)})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 15300 {
		t.Fatalf("公告超长应 422/15300: %d %v", code, env)
	}
	if msg, _ := env["message"].(string); !bytesContainsStr(msg, KeyLoginNotice) {
		t.Fatalf("错误说明应指出字段: %q", msg)
	}

	// 普通用户身份被 RequireAdmin 拦下
	gin.SetMode(gin.TestMode)
	userEngine := gin.New()
	h := NewHandler(svc, stubVerifier{userID: "01970000-0000-7000-8000-00000000us01", role: "user"}, zerolog.Nop())
	if err := h.Mount(userEngine.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	code, env = doJSON(t, userEngine, http.MethodGet, "/api/v1/admin/settings", nil)
	if code != http.StatusForbidden || env["code"].(float64) != 11111 {
		t.Fatalf("普通用户应 403/11111: %d %v", code, env)
	}
}

func bytesContainsStr(s, sub string) bool {
	return bytes.Contains([]byte(s), []byte(sub))
}
