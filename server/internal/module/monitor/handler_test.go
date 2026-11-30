package monitor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/workerbeat"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
)

// handler_test.go：HTTP 层的单测。用假校验器替代真实 JWT：非管理员 403、
// 管理员 200；并对响应 JSON 做契约的键集合断言（可空字段输出 null 而不是
// 省略键；generations 分区在契约里没有 error 键）。

// fakeVerifier 是 TokenVerifier 的假实现：校验通过即返回给定角色。
type fakeVerifier struct{ role string }

func (f *fakeVerifier) VerifyAccess(ctx context.Context, token string) (authmw.Identity, error) {
	if token == "" {
		return authmw.Identity{}, errs.ErrUnauthorized
	}
	return authmw.Identity{UserID: "u-1", DeviceID: "d-1", Role: f.role}, nil
}

// newMonitorTestRouter 用固定依赖装配一个只挂监控路由的引擎。
func newMonitorTestRouter(t *testing.T, verifier authmw.TokenVerifier) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api/v1")
	h := NewHandler(newTestService(t, Deps{
		Workers: &fakeWorkerSource{list: []workerbeat.Instance{{
			Info: workerbeat.Info{
				InstanceID: "w-1", Hostname: "host-1", PID: 42,
				StartedAt: time.Now().UTC().Add(-2 * time.Hour), Version: "unit-test",
			},
			LastHeartbeatAt: time.Now().UTC().Add(-10 * time.Second),
		}}},
		// 接一个队列：queues.items[] 的键集合要在 JSON 层断言到
		Queues: &fakeQueueSource{stats: []mqx.QueueStat{
			{Name: "agentmate.title", MessagesReady: 1, Consumers: 1},
		}},
		Generations: &fakeStatser{},
		Failures: []FailureSource{{
			Label: "单测来源",
			Reporter: &fakeReporter{rows: []opsmon.Failure{{
				Source: "unit", ID: "f-1", Kind: "单测", ErrorMessage: "", FailedAt: time.Now().UTC(),
			}}},
		}},
	}), verifier, zerolog.Nop())
	if err := h.Mount(g); err != nil {
		t.Fatalf("挂载路由失败: %v", err)
	}
	return r
}

func doMonitorRequest(t *testing.T, r *gin.Engine, token string) (*httptest.ResponseRecorder, map[string]any) {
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

// assertKeys 断言 obj 的键集合与 want 完全一致（多键少键都算失败）。
func assertKeys(t *testing.T, where string, obj map[string]any, want ...string) {
	t.Helper()
	if len(obj) != len(want) {
		t.Fatalf("%s 应恰有键 %v，得到 %v", where, want, obj)
	}
	for _, k := range want {
		if _, ok := obj[k]; !ok {
			t.Fatalf("%s 缺少键 %q: %v", where, k, obj)
		}
	}
}

// TestMonitorHandlerAuthz 非管理员 403、缺令牌 401、管理员 200。
func TestMonitorHandlerAuthz(t *testing.T) {
	userRouter := newMonitorTestRouter(t, &fakeVerifier{role: "user"})
	w, _ := doMonitorRequest(t, userRouter, "tok")
	if w.Code != http.StatusForbidden {
		t.Fatalf("非管理员应 403，得到 %d", w.Code)
	}

	w, _ = doMonitorRequest(t, userRouter, "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("缺令牌应 401，得到 %d", w.Code)
	}

	adminRouter := newMonitorTestRouter(t, &fakeVerifier{role: "admin"})
	w, _ = doMonitorRequest(t, adminRouter, "tok")
	if w.Code != http.StatusOK {
		t.Fatalf("管理员应 200，得到 %d\n%s", w.Code, w.Body.String())
	}
}

// TestMonitorHandlerContractShape 管理员 200 且 JSON 键名与契约逐字一致；
// 可空字段（error / oldest_started_at / user_id / user_label）为空时输出
// null 而不是省略键。
func TestMonitorHandlerContractShape(t *testing.T) {
	router := newMonitorTestRouter(t, &fakeVerifier{role: "admin"})
	w, body := doMonitorRequest(t, router, "tok")
	if w.Code != http.StatusOK {
		t.Fatalf("应 200，得到 %d\n%s", w.Code, w.Body.String())
	}
	assertKeys(t, "顶层", body, "code", "message", "data")
	data, _ := body["data"].(map[string]any)
	if data == nil {
		t.Fatalf("data 应是对象: %v", body["data"])
	}
	assertKeys(t, "快照", data,
		"collected_at", "version", "services", "worker", "queues", "generations", "recent_failures")

	services, _ := data["services"].(map[string]any)
	assertKeys(t, "services", services, "status", "error", "items")
	if services["error"] != nil {
		t.Fatalf("services.error 应为 null: %v", services["error"])
	}
	items, _ := services["items"].([]any)
	if len(items) != 4 {
		t.Fatalf("services.items 应有四项依赖，得到 %d", len(items))
	}
	for _, it := range items {
		assertKeys(t, "services.items[]", it.(map[string]any), "name", "healthy", "latency_ms", "message")
	}

	worker, _ := data["worker"].(map[string]any)
	assertKeys(t, "worker", worker, "status", "error", "stale_after_s", "instances")
	instances, _ := worker["instances"].([]any)
	if len(instances) != 1 {
		t.Fatalf("应有一个 Worker 实例: %v", worker["instances"])
	}
	assertKeys(t, "worker.instances[]", instances[0].(map[string]any),
		"instance_id", "hostname", "pid", "started_at", "last_heartbeat_at", "version")

	queues, _ := data["queues"].(map[string]any)
	assertKeys(t, "queues", queues, "status", "error", "items")
	queueItems, _ := queues["items"].([]any)
	if len(queueItems) != 1 {
		t.Fatalf("应有一个队列条目: %v", queues["items"])
	}
	qItem := queueItems[0].(map[string]any)
	assertKeys(t, "queues.items[]", qItem,
		"name", "messages_ready", "consumers", "retry", "dead", "missing", "error")
	if qItem["error"] != nil {
		t.Fatalf("成功队列的 error 应为 null: %v", qItem)
	}

	generations, _ := data["generations"].(map[string]any)
	assertKeys(t, "generations", generations, "status", "in_flight", "oldest_started_at", "scope")
	if generations["oldest_started_at"] != nil {
		t.Fatalf("无在途生成时 oldest_started_at 应为 null: %v", generations["oldest_started_at"])
	}

	failures, _ := data["recent_failures"].(map[string]any)
	assertKeys(t, "recent_failures", failures, "status", "error", "window_hours", "items")
	if failures["window_hours"].(float64) != 24 {
		t.Fatalf("window_hours 应为 24: %v", failures["window_hours"])
	}
	failureItems, _ := failures["items"].([]any)
	if len(failureItems) != 1 {
		t.Fatalf("应有一条失败记录: %v", failures["items"])
	}
	item := failureItems[0].(map[string]any)
	assertKeys(t, "recent_failures.items[]", item,
		"source", "id", "kind", "user_id", "user_label", "error_message", "failed_at")
	// 归属为空的记录：user_id / user_label 必须以 null 出现
	if item["user_id"] != nil || item["user_label"] != nil {
		t.Fatalf("空归属的 user_id / user_label 应为 null: %v", item)
	}
}
