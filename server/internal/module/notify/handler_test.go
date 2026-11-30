package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// newFixture 组装挂好路由的引擎与假 store。verifier 返回固定身份。
func newFixture(t *testing.T) (*gin.Engine, *fakeStore, *fakePublisher) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st := newFakeStore()
	pub := &fakePublisher{}
	svc := newTestService(st, pub)
	h := NewHandler(svc, stubVerifier{userID: testUserID}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r, st, pub
}

// do 发请求并解析统一响应包（自动带 Bearer 令牌，stubVerifier 恒通过）。
func do(t *testing.T, r *gin.Engine, method, path, body string) (int, map[string]any) {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	return w.Code, env
}

// TestHandlerUnauthorized 无身份按未登录拒绝（401）。
func TestHandlerUnauthorized(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newTestService(newFakeStore(), nil)
	h := NewHandler(svc, stubVerifier{userID: ""}, nopLogger()) // 身份为空按未登录
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/notifications"},
		{http.MethodPatch, "/api/v1/notifications/" + idgen.NewID() + "/read"},
		{http.MethodPost, "/api/v1/notifications/read-all"},
		{http.MethodDelete, "/api/v1/notifications/" + idgen.NewID()},
		{http.MethodPost, "/api/v1/notifications/clear"},
	} {
		code, _ := do(t, r, tc.method, tc.path, "")
		if code != http.StatusUnauthorized {
			t.Fatalf("%s %s 无身份应 401，got %d", tc.method, tc.path, code)
		}
	}
}

// TestHandlerInvalidNotificationID 路径参数不是 UUID：直接 404，不打数据库。
func TestHandlerInvalidNotificationID(t *testing.T) {
	r, _, _ := newFixture(t)
	code, _ := do(t, r, http.MethodPatch, "/api/v1/notifications/not-a-uuid/read", "")
	if code != http.StatusNotFound {
		t.Fatalf("坏 UUID 应 404，got %d", code)
	}
	code, _ = do(t, r, http.MethodDelete, "/api/v1/notifications/not-a-uuid", "")
	if code != http.StatusNotFound {
		t.Fatalf("坏 UUID 应 404，got %d", code)
	}
}

// TestHandlerListUnreadOnlyStrict unread_only 只认 true/false。
func TestHandlerListUnreadOnlyStrict(t *testing.T) {
	r, _, _ := newFixture(t)
	if code, _ := do(t, r, http.MethodGet, "/api/v1/notifications", ""); code != http.StatusOK {
		t.Fatalf("缺省应 200，got %d", code)
	}
	if code, _ := do(t, r, http.MethodGet, "/api/v1/notifications?unread_only=false", ""); code != http.StatusOK {
		t.Fatalf("false 应 200，got %d", code)
	}
	code, env := do(t, r, http.MethodGet, "/api/v1/notifications?unread_only=banana", "")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("非法值应 422，got %d", code)
	}
	if int(env["code"].(float64)) != 13901 {
		t.Fatalf("应带业务码 13901：%v", env["code"])
	}
}

// TestHandlerAPIFlow 接口全流程：发通知 → 列表（含 unread_count）→ 已读 →
// 全部已读 → 清理已读 → 删除，各状态码与响应体形状。
func TestHandlerAPIFlow(t *testing.T) {
	r, st, pub := newFixture(t)
	ctx := context.Background()
	svc := newTestService(st, pub)

	// 服务层发两条（一条保留未读、一条经接口置为已读）
	dtoRead, _ := svc.Notify(ctx, testUserID, In{Type: TypeSystem, Title: "读我"})
	if _, err := svc.Notify(ctx, testUserID, In{Type: TypeReminderDue, Title: "别动我"}); err != nil {
		t.Fatal(err)
	}

	// 列表：total=2、unread_count=2、分页字段齐全
	code, env := do(t, r, http.MethodGet, "/api/v1/notifications", "")
	if code != http.StatusOK {
		t.Fatalf("列表应 200，got %d", code)
	}
	data := env["data"].(map[string]any)
	if data["total"].(float64) != 2 || data["unread_count"].(float64) != 2 {
		t.Fatalf("列表数据不对：%v", data)
	}
	if data["page"].(float64) != 1 || data["page_size"].(float64) != 20 {
		t.Fatalf("分页字段应回显：%v", data)
	}
	// 通知对象字段与契约一致
	item := data["list"].([]any)[0].(map[string]any)
	for _, key := range []string{"id", "type", "title", "body", "data", "read_at", "created_at"} {
		if _, ok := item[key]; !ok {
			t.Fatalf("通知对象缺字段 %s：%v", key, item)
		}
	}

	// 未读筛选：total=2（当前都未读）、unread_count=2
	code, env = do(t, r, http.MethodGet, "/api/v1/notifications?unread_only=true", "")
	if code != http.StatusOK || env["data"].(map[string]any)["unread_count"].(float64) != 2 {
		t.Fatalf("未读筛选应 200 且 unread_count=2，got %d：%v", code, env)
	}

	// 标记已读：200 + 完整通知对象
	code, env = do(t, r, http.MethodPatch, "/api/v1/notifications/"+dtoRead.ID+"/read", "")
	if code != http.StatusOK {
		t.Fatalf("已读应 200，got %d", code)
	}
	readAt := env["data"].(map[string]any)["read_at"].(string)
	if readAt == "" {
		t.Fatal("已读响应应带 read_at")
	}
	// 重复标记幂等：200，read_at 不变
	code, env = do(t, r, http.MethodPatch, "/api/v1/notifications/"+dtoRead.ID+"/read", "")
	if code != http.StatusOK || env["data"].(map[string]any)["read_at"] != readAt {
		t.Fatalf("重复已读应 200 且 read_at 不变，got %d：%v", code, env)
	}

	// 越权：别人的通知 404（用不存在但合法的 UUID 验证同口径）
	code, env = do(t, r, http.MethodPatch, "/api/v1/notifications/"+idgen.NewID()+"/read", "")
	if code != http.StatusNotFound || int(env["code"].(float64)) != errs.CodeNotFound {
		t.Fatalf("不存在的通知应 404/10004，got %d：%v", code, env)
	}

	// 全部已读：204 无响应体
	code, _ = do(t, r, http.MethodPost, "/api/v1/notifications/read-all", "")
	if code != http.StatusNoContent {
		t.Fatalf("全部已读应 204，got %d", code)
	}
	if unread, _ := st.CountUnread(ctx, testUserID); unread != 0 {
		t.Fatalf("全部已读后未读应为 0，got %d", unread)
	}

	// 删除：204；再删同一条 404
	code, _ = do(t, r, http.MethodDelete, "/api/v1/notifications/"+dtoRead.ID, "")
	if code != http.StatusNoContent {
		t.Fatalf("删除应 204，got %d", code)
	}
	code, env = do(t, r, http.MethodDelete, "/api/v1/notifications/"+dtoRead.ID, "")
	if code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，got %d", code)
	}

	// 清理：read_only=false 且无 before → 422
	code, env = do(t, r, http.MethodPost, "/api/v1/notifications/clear", `{"read_only":false}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("一键清全部未读应 422，got %d：%v", code, env)
	}
	// 默认清理（空请求体）：清掉已读 → 剩 0 条
	code, _ = do(t, r, http.MethodPost, "/api/v1/notifications/clear", "")
	if code != http.StatusNoContent {
		t.Fatalf("清理应 204，got %d", code)
	}
	if n := st.countFor(testUserID); n != 0 {
		t.Fatalf("清理后应剩 0 条，got %d", n)
	}
}

// TestHandlerClearWithBefore clear 带 before：只删之前的。
func TestHandlerClearWithBefore(t *testing.T) {
	r, st, _ := newFixture(t)

	readAt := fixedNow.Add(-time.Minute)
	seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-2*time.Hour), &readAt)
	seedRow(t, st, testUserID, TypeSystem, fixedNow.Add(-30*time.Minute), &readAt)

	// read_only=false + before：删 before 之前创建的（含未读）
	body := `{"read_only":false,"before":"2026-11-27T11:00:00Z"}`
	code, _ := do(t, r, http.MethodPost, "/api/v1/notifications/clear", body)
	if code != http.StatusNoContent {
		t.Fatalf("清理应 204，got %d", code)
	}
	if n := st.countFor(testUserID); n != 1 {
		t.Fatalf("应只删 before 之前的 1 条，剩 %d", n)
	}
}
