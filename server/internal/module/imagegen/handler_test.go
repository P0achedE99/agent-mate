package imagegen

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
)

// newHandlerFixture 组装带 gin 路由的处理器测试装置。
func newHandlerFixture(t *testing.T) (*gin.Engine, *fakeStore, *fakeFiles, *fakeUsage) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st := newFakeStore()
	fs := newFakeFiles()
	us := &fakeUsage{}
	svc := newTestService(st, okChannel(), fs, us)
	h := NewHandler(svc, stubVerifier{userID: testUserID}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r, st, fs, us
}

// doJSON 发请求并解析统一响应包（自动带 Bearer 令牌）。
func doJSON(t *testing.T, r *gin.Engine, method, path, body string) (int, map[string]any) {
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

// TestHandlerCreate 提交接口：202 + 任务对象（pending）。
func TestHandlerCreate(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/images/generations",
		`{"prompt":"一只柴犬在雪地里奔跑","size":"1024x1024","quality":"high","background":"transparent"}`)
	if code != http.StatusAccepted {
		t.Fatalf("应为 202，得到 %d（%v）", code, env)
	}
	data, _ := env["data"].(map[string]any)
	if data["status"] != StatusPending || data["size"] != "1024x1024" || data["background"] != "transparent" {
		t.Fatalf("返回的任务对象不对: %v", data)
	}
	if data["has_reference_image"] != false || data["attempts"] != float64(0) {
		t.Fatalf("新任务字段不对: %v", data)
	}
	if len(st.jobs) != 1 {
		t.Fatalf("任务应落库，得到 %d", len(st.jobs))
	}
}

// TestHandlerCreateValidation 参数校验：非法枚举 422/13400。
func TestHandlerCreateValidation(t *testing.T) {
	r, _, _, _ := newHandlerFixture(t)
	cases := []string{
		`{"prompt":"画","size":"2048x2048"}`,
		`{"prompt":"画","quality":"ultra"}`,
		`{"prompt":"画","background":"green"}`,
		`{"prompt":"画","reference_image_file_id":"not-a-uuid"}`,
		`{"prompt":""}`,
		`{"model":"` + strings.Repeat("m", 129) + `","prompt":"画"}`,
	}
	for _, body := range cases {
		code, env := doJSON(t, r, http.MethodPost, "/api/v1/images/generations", body)
		if code != http.StatusUnprocessableEntity || int(env["code"].(float64)) != 13400 {
			t.Fatalf("请求 %s 应返回 422/13400，得到 %d/%v", body, code, env["code"])
		}
	}
}

// TestHandlerCreateNoChannel 无生图渠道：422/13402。
func TestHandlerCreateNoChannel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := newFakeStore()
	svc := newTestService(st, &fakeChannels{err: errsNoProvider()}, newFakeFiles(), &fakeUsage{})
	h := NewHandler(svc, stubVerifier{userID: testUserID}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/images/generations", `{"prompt":"画"}`)
	if code != http.StatusUnprocessableEntity || int(env["code"].(float64)) != 13402 {
		t.Fatalf("应为 422/13402，得到 %d/%v", code, env["code"])
	}
}

// TestHandlerGetJobNotFound 访问别人的（或不存在的）任务 → 404。
func TestHandlerGetJobNotFound(t *testing.T) {
	r, _, _, _ := newHandlerFixture(t)
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/images/generations/"+testID(77), "")
	if code != http.StatusNotFound || int(env["code"].(float64)) != 13401 {
		t.Fatalf("应为 404/13401，得到 %d/%v", code, env["code"])
	}
	// 非法 UUID 同样 404
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/images/generations/not-a-uuid", "")
	if code != http.StatusNotFound {
		t.Fatalf("非法 UUID 应 404，得到 %d", code)
	}
}

// TestHandlerList 分页列表：list/total/page/page_size 结构。
func TestHandlerList(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	// 造两条历史任务（连同 pendingJob 落的那条共 3 条）
	for i, status := range []string{StatusSucceeded, StatusFailed} {
		j := ImageJob{
			ID: testID(60 + i), UserID: testUserID, Status: status,
			Prompt: "画", Model: "gpt-image-2.6-exact",
			Size: "auto", Quality: "auto", Background: "auto",
			CreatedAt: fixedTime, UpdatedAt: fixedTime,
		}
		st.jobs[j.ID] = j
	}
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/images/generations?page=1&page_size=10", "")
	if code != http.StatusOK {
		t.Fatalf("应为 200，得到 %d（%v）", code, env)
	}
	data, _ := env["data"].(map[string]any)
	if data["total"] != float64(2) || data["page"] != float64(1) || data["page_size"] != float64(10) {
		t.Fatalf("分页字段不对: %v", data)
	}
	list, _ := data["list"].([]any)
	if len(list) != 2 {
		t.Fatalf("应返回 2 条任务，得到 %d", len(list))
	}
	// status 过滤
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/images/generations?status=succeeded", "")
	if code != http.StatusOK {
		t.Fatalf("过滤查询应为 200，得到 %d", code)
	}
	data, _ = env["data"].(map[string]any)
	if data["total"] != float64(1) {
		t.Fatalf("按 succeeded 过滤应只剩 1 条，得到 %v", data["total"])
	}
	// 非法 status
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/images/generations?status=bogus", "")
	if code != http.StatusUnprocessableEntity || int(env["code"].(float64)) != 13400 {
		t.Fatalf("非法 status 应 422/13400，得到 %d/%v", code, env["code"])
	}
}

// TestHandlerDelete 删除接口：204 无响应体。
func TestHandlerDelete(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	job := pendingJob(t, st)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/images/generations/"+job.ID, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("应为 204，得到 %d（%s）", w.Code, w.Body.String())
	}
	if len(w.Body.Bytes()) != 0 {
		t.Fatalf("204 不应有响应体，得到 %q", w.Body.String())
	}
	if _, ok := st.jobs[job.ID]; ok {
		t.Fatal("任务应被删除")
	}
	// 再删一次：404
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodDelete, "/api/v1/images/generations/"+job.ID, nil)
	req2.Header.Set("Authorization", "Bearer test-token")
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，得到 %d", w2.Code)
	}
}
