// monitor_wiring_test.go 验证运行监控模块的装配：注册表里 monitor 排在它
// 依赖的全部业务模块之后、路由挂在 /api/v1/admin/monitor、鉴权形状正确
// （非管理员 403、管理员 200）、响应里五个分区齐全。真库用例由
// AGENTMATE_TEST_PG_DSN 门控（与 syssettings_wiring_test.go 同一手法）。
package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module/monitor"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// TestMonitorRegisteredAfterDependencies 注册表完整性：monitor 已登记，且
// 排在它读取的全部业务模块（chat / imagegen / videogen / automation /
// agenttask）之后。
func TestMonitorRegisteredAfterDependencies(t *testing.T) {
	monitorIdx := -1
	deps := map[string]int{
		"chat": -1, "imagegen": -1, "videogen": -1, "automation": -1, "agenttask": -1,
	}
	for i, d := range initialDefinitions {
		if d.Name == "monitor" {
			monitorIdx = i
			continue
		}
		if _, isDep := deps[d.Name]; isDep {
			deps[d.Name] = i
		}
	}
	if monitorIdx < 0 {
		t.Fatal("monitor 模块应已登记")
	}
	for name, idx := range deps {
		if idx < 0 {
			t.Fatalf("%s 模块应已登记", name)
		}
		if idx > monitorIdx {
			t.Fatalf("monitor 应排在 %s 之后装配: monitor=%d %s=%d", name, monitorIdx, name, idx)
		}
	}
}

// newMonitorWiringHandler 用生产装配（newMonitorService）构造监控 Handler，
// 仅校验器换成接线测试的假实现（不触库，探测在请求期才发生）。
func newMonitorWiringHandler(t *testing.T, c *app.Container, v authmw.TokenVerifier) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := monitor.NewHandler(newMonitorService(c), v, c.Logger)
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatalf("挂载失败: %v", err)
	}
	return r
}

// wiringVerifier 是接线测试的假校验器：直接给身份，绕开真实 JWT 与设备表
// （那是 authmw 与认证模块自己的测试职责，监控装配只依赖中间件形状）。
type wiringVerifier struct{ role string }

func (f wiringVerifier) VerifyAccess(ctx context.Context, token string) (authmw.Identity, error) {
	if token == "" {
		return authmw.Identity{}, authmw.ErrAccountDisabled
	}
	return authmw.Identity{UserID: "wiring-user", DeviceID: "wiring-device", Role: f.role}, nil
}

// getMonitor 对装配好的引擎发一次 GET /api/v1/admin/monitor。
func getMonitor(t *testing.T, r *gin.Engine, token string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/monitor", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON 对象: %v\n%s", err, w.Body.String())
	}
	return w, body
}

// TestMonitorWiringWithoutDeps 裸容器装配：路由确实挂在
// /api/v1/admin/monitor 下且被 RequireAdmin 保护（缺令牌 401 而不是 404，
// 校验失败同样 401）。此时五个分区各自的「未接线」口径也应如实呈现。
func TestMonitorWiringWithoutDeps(t *testing.T) {
	c := &app.Container{Logger: zerolog.Nop(), Cfg: &config.Config{}}
	r := newMonitorWiringHandler(t, c, wiringVerifier{role: "admin"})

	w, _ := getMonitor(t, r, "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("缺令牌应 401（路由已挂载），得到 %d", w.Code)
	}

	w, body := getMonitor(t, r, "wiring-token")
	if w.Code != http.StatusOK {
		t.Fatalf("管理员应 200，得到 %d\n%s", w.Code, w.Body.String())
	}
	data := body["data"].(map[string]any)
	for _, p := range []string{"services", "worker", "queues", "generations", "recent_failures"} {
		if _, ok := data[p].(map[string]any); !ok {
			t.Fatalf("分区 %s 应是对象: %v", p, data[p])
		}
	}
}

// TestIntMonitorWiringWithDB 真库装配（AGENTMATE_TEST_PG_DSN 门控）：数据库
// 探测应健康、非管理员 403、管理员 200 且五个分区齐全、顶层键与契约一致。
func TestIntMonitorWiringWithDB(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过运行监控接线集成测试")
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

	c := &app.Container{Logger: zerolog.Nop(), Cfg: &config.Config{}, DB: db}
	r := newMonitorWiringHandler(t, c, wiringVerifier{role: "user"})
	w, _ := getMonitor(t, r, "wiring-token")
	if w.Code != http.StatusForbidden {
		t.Fatalf("非管理员应 403，得到 %d", w.Code)
	}

	adminRouter := newMonitorWiringHandler(t, c, wiringVerifier{role: "admin"})
	w, body := getMonitor(t, adminRouter, "wiring-token")
	if w.Code != http.StatusOK {
		t.Fatalf("管理员应 200，得到 %d\n%s", w.Code, w.Body.String())
	}
	for _, k := range []string{"code", "message", "data"} {
		if _, ok := body[k]; !ok {
			t.Fatalf("响应缺统一包裹键 %q: %v", k, body)
		}
	}
	data := body["data"].(map[string]any)
	for _, k := range []string{"collected_at", "version", "services", "worker", "queues", "generations", "recent_failures"} {
		if _, ok := data[k]; !ok {
			t.Fatalf("快照缺顶层键 %q: %v", k, data)
		}
	}
	if data["version"] == "" {
		t.Fatal("version 应与 /healthz 同源（非空）")
	}

	// 数据库探测走真库：database 项应健康；Redis / RabbitMQ / MinIO 未接入
	//（裸容器为 nil），如实呈现在各自项上
	services := data["services"].(map[string]any)
	items := services["items"].([]any)
	if len(items) != 4 {
		t.Fatalf("services.items 应有四项，得到 %d", len(items))
	}
	dbHealthy := false
	for _, it := range items {
		m := it.(map[string]any)
		if m["name"] == "database" {
			dbHealthy = m["healthy"].(bool)
		}
	}
	if !dbHealthy {
		t.Fatalf("真库已接线，database 项应健康: %v", items)
	}

	// 五个分区齐全且带各自的 status
	for _, p := range []string{"services", "worker", "queues", "generations", "recent_failures"} {
		partition := data[p].(map[string]any)
		if _, ok := partition["status"].(string); !ok {
			t.Fatalf("分区 %s 缺 status: %v", p, partition)
		}
	}
	if data["generations"].(map[string]any)["in_flight"].(float64) != 0 {
		t.Fatalf("测试环境没有在途生成，in_flight 应为 0: %v", data["generations"])
	}
}

// TestIntMonitorWiringWorkerFailures 真库装配（AGENTMATE_TEST_PG_DSN 门控）：
// 往 worker_failures 插一行，确认 Worker 运行时的失败落表确实经装配好的
// newMonitorService 流进「最近失败」分区（source=worker_job、UserID 为 null、
// 文案带累计次数）——上报器接线遗漏时这里直接暴露成「看不到记录」。
func TestIntMonitorWiringWorkerFailures(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 Worker 失败上报器接线集成测试")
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
	const rowID = "01990000-0000-7000-8000-0000000000b1"
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM worker_failures WHERE id = ?`, rowID).Error
	})
	if err := db.Exec(`INSERT INTO worker_failures
		(id, kind, name, error_hash, error_message, count, first_occurred_at, last_occurred_at)
		VALUES (?, 'job', 'wiring.tick', 'wiring-hash', '下游依赖不可达', 2, now(), now())`, rowID).Error; err != nil {
		t.Fatalf("插入测试失败记录失败: %v", err)
	}

	c := &app.Container{Logger: zerolog.Nop(), Cfg: &config.Config{}, DB: db}
	r := newMonitorWiringHandler(t, c, wiringVerifier{role: "admin"})
	w, body := getMonitor(t, r, "wiring-token")
	if w.Code != http.StatusOK {
		t.Fatalf("管理员应 200，得到 %d\n%s", w.Code, w.Body.String())
	}
	items := body["data"].(map[string]any)["recent_failures"].(map[string]any)["items"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		if m["source"] != "worker_job" {
			continue
		}
		if m["id"] != rowID {
			t.Fatalf("worker_job 记录的 id 应为落表行 ID: %v", m)
		}
		if m["kind"] != "后台任务" {
			t.Fatalf("worker_job 记录的 kind 应为「后台任务」: %v", m)
		}
		if m["user_id"] != nil {
			t.Fatalf("Worker 失败不是用户数据，user_id 应为 null: %v", m)
		}
		if msg, _ := m["error_message"].(string); !strings.Contains(msg, "累计 2 次") || !strings.Contains(msg, "下游依赖不可达") {
			t.Fatalf("文案应带累计次数与首因: %q", msg)
		}
		return
	}
	t.Fatalf("最近失败里应能看到 worker_job 记录: %v", items)
}
