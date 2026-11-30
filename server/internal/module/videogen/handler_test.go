package videogen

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

// TestHandlerCreate 提交接口：201 + 任务对象（queued）；同一提示词 60 秒内
// 重复提交 → 200 + 已有任务。
func TestHandlerCreate(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/videos/generations",
		`{"prompt":"一只柯基在雪地奔跑","seconds":8,"size":"1080p","first_frame_file_id":"`+testFileID+`"}`)
	if code != http.StatusCreated {
		t.Fatalf("应为 201，得到 %d（%v）", code, env)
	}
	data, _ := env["data"].(map[string]any)
	if data["status"] != StatusQueued || data["seconds"] != float64(8) || data["size"] != "1080p" {
		t.Fatalf("返回的任务对象不对: %v", data)
	}
	if data["has_first_frame"] != true || data["progress"] != nil || data["remote_status"] != nil {
		t.Fatalf("新任务字段不对: %v", data)
	}
	if len(st.jobs) != 1 {
		t.Fatalf("任务应落库，得到 %d", len(st.jobs))
	}

	// 重复提交 → 200 + 已有任务
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/videos/generations",
		`{"prompt":"一只柯基在雪地奔跑"}`)
	if code != http.StatusOK {
		t.Fatalf("去重命中应返回 200，得到 %d（%v）", code, env)
	}
	if data, _ = env["data"].(map[string]any); len(st.jobs) != 1 {
		t.Fatalf("去重不应新建任务，得到 %d", len(st.jobs))
	}
	if id1, _ := st.firstJobID(); data["id"] != id1 {
		t.Fatalf("去重应返回已有任务 id: %v vs %v", data["id"], id1)
	}
}

// TestHandlerCreateValidation 参数校验：422/14400。
func TestHandlerCreateValidation(t *testing.T) {
	r, _, _, _ := newHandlerFixture(t)
	long := strings.Repeat("长", promptMaxRunes+1)
	cases := []string{
		`{"prompt":"画","seconds":0.5}`,
		`{"prompt":"画","seconds":999}`,
		`{"prompt":"画","size":"` + strings.Repeat("p", maxSizeLen+1) + `"}`,
		`{"prompt":"画","first_frame_file_id":"not-a-uuid"}`,
		`{"prompt":""}`,
		`{"prompt":"` + long + `"}`,
		`{"prompt":"画","model":"` + strings.Repeat("m", maxModelLen+1) + `"}`,
	}
	for _, body := range cases {
		code, env := doJSON(t, r, http.MethodPost, "/api/v1/videos/generations", body)
		if code != http.StatusUnprocessableEntity || int(env["code"].(float64)) != 14400 {
			t.Fatalf("请求 %s 应返回 422/14400，得到 %d/%v", body, code, env["code"])
		}
	}
}

// TestHandlerCreateProtects 并发上限 429/14402、无渠道 422/14401。
func TestHandlerCreateProtects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := newFakeStore()
	// 预置一个在途任务 → 并发上限
	queuedJob(t, st, "占位的在途任务")
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	h := NewHandler(svc, stubVerifier{userID: testUserID}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/videos/generations", `{"prompt":"新的视频"}`)
	if code != http.StatusTooManyRequests || int(env["code"].(float64)) != 14402 {
		t.Fatalf("应为 429/14402，得到 %d/%v", code, env["code"])
	}

	// 没有可用渠道 → 422/14401
	svc = newTestService(newFakeStore(), &fakeChannels{err: errsNoProvider()}, newFakeFiles(), &fakeUsage{})
	h = NewHandler(svc, stubVerifier{userID: testUserID}, zerolog.Nop())
	r = gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/videos/generations", `{"prompt":"新的视频"}`)
	if code != http.StatusUnprocessableEntity || int(env["code"].(float64)) != 14401 {
		t.Fatalf("应为 422/14401，得到 %d/%v", code, env["code"])
	}
}

// TestHandlerGetJobNotFound 访问别人的（或不存在的）任务 → 404/14405。
func TestHandlerGetJobNotFound(t *testing.T) {
	r, _, _, _ := newHandlerFixture(t)
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/videos/generations/"+testID(77), "")
	if code != http.StatusNotFound || int(env["code"].(float64)) != 14405 {
		t.Fatalf("应为 404/14405，得到 %d/%v", code, env["code"])
	}
	// 非法 UUID 同样 404
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/videos/generations/not-a-uuid", "")
	if code != http.StatusNotFound {
		t.Fatalf("非法 UUID 应 404，得到 %d", code)
	}
}

// TestHandlerList 分页列表：list/total/page/page_size 结构；状态过滤。
func TestHandlerList(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	j := queuedJob(t, st, "列表里的一条")
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/videos/generations?page=1&page_size=10", "")
	if code != http.StatusOK {
		t.Fatalf("应为 200，得到 %d（%v）", code, env)
	}
	data, _ := env["data"].(map[string]any)
	if int(data["total"].(float64)) != 1 {
		t.Fatalf("total 应为 1: %v", data)
	}
	list, _ := data["list"].([]any)
	if len(list) != 1 {
		t.Fatalf("list 应有 1 条: %v", data)
	}
	first, _ := list[0].(map[string]any)
	if first["id"] != j.ID || first["status"] != StatusQueued {
		t.Fatalf("列表项字段不对: %v", first)
	}
	// 状态过滤：过滤值合法但没有命中
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/videos/generations?status=succeeded", "")
	if code != http.StatusOK {
		t.Fatalf("合法过滤应 200，得到 %d", code)
	}
	if data, _ = env["data"].(map[string]any); int(data["total"].(float64)) != 0 {
		t.Fatalf("succeeded 过滤不应命中: %v", data)
	}
	// 非法过滤值 → 422/14400
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/videos/generations?status=bogus", "")
	if code != http.StatusUnprocessableEntity || int(env["code"].(float64)) != 14400 {
		t.Fatalf("非法 status 应 422/14400，得到 %d/%v", code, env["code"])
	}
}

// TestHandlerCancel 取消接口：排队任务取消返回 canceled；终态任务 409/14407。
func TestHandlerCancel(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	j := queuedJob(t, st, "要取消的")
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/videos/generations/"+j.ID+"/cancel", "")
	if code != http.StatusOK {
		t.Fatalf("取消应 200，得到 %d（%v）", code, env)
	}
	data, _ := env["data"].(map[string]any)
	if data["status"] != StatusCanceled {
		t.Fatalf("取消后状态应为 canceled: %v", data)
	}
	// 再取消（已终态）→ 409/14407
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/videos/generations/"+j.ID+"/cancel", "")
	if code != http.StatusConflict || int(env["code"].(float64)) != 14407 {
		t.Fatalf("终态取消应 409/14407，得到 %d/%v", code, env["code"])
	}
}

// TestHandlerRemove 删除接口：204。
func TestHandlerRemove(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	j := queuedJob(t, st, "要删的")
	code, env := doJSON(t, r, http.MethodDelete, "/api/v1/videos/generations/"+j.ID, "")
	if code != http.StatusNoContent {
		t.Fatalf("删除应 204，得到 %d（%v）", code, env)
	}
	if len(st.jobs) != 0 {
		t.Fatalf("任务行应被删除，剩 %d", len(st.jobs))
	}
	// 再删 → 404
	code, env = doJSON(t, r, http.MethodDelete, "/api/v1/videos/generations/"+j.ID, "")
	if code != http.StatusNotFound || int(env["code"].(float64)) != 14405 {
		t.Fatalf("重复删除应 404/14405，得到 %d/%v", code, env["code"])
	}
}

// firstJobID 返回假仓库里唯一的任务 ID（测试辅助）。
func (f *fakeStore) firstJobID() (string, bool) {
	for id := range f.jobs {
		return id, true
	}
	return "", false
}
