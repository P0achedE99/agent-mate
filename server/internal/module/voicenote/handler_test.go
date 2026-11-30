package voicenote

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// handler_test.go：HTTP 层用例——路由挂载、状态码（202/200/204/404/409/422）
// 与统一响应包形状。业务逻辑在 service_test.go，这里只验证协议转换。

func newHandlerFixture(t *testing.T) (*gin.Engine, *fixture) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	f := newFixture(transcribeFn, func(system, user string, _ int) (string, error) {
		return "整理结果", nil
	})
	seedAudioFiles(f)
	h := NewHandler(f.svc, stubVerifier{userID: "u1"}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r, f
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

func TestHandlerCreateReturns202(t *testing.T) {
	r, _ := newHandlerFixture(t)
	body := `{"segments":[{"file_id":"` + testFile0 + `","duration_ms":1200}],"tags":["工作"]}`
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/voice-notes", body)
	if code != http.StatusAccepted {
		t.Fatalf("创建应 202，got %d: %v", code, env)
	}
	if int(env["code"].(float64)) != 0 {
		t.Fatalf("业务码应为 0: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["status"] != StatusPending {
		t.Fatalf("新速记应为 pending: %v", data)
	}
	for _, key := range []string{"id", "title", "status", "segment_count", "duration_ms", "text",
		"refine_status", "tags", "audio_urls", "created_at", "updated_at", "transcribed_at",
		"error_message", "refined_text", "refine_instruction"} {
		if _, ok := data[key]; !ok {
			t.Fatalf("VoiceNote DTO 缺少字段 %s: %v", key, data)
		}
	}
}

func TestHandlerGetAndListShapes(t *testing.T) {
	r, _ := newHandlerFixture(t)
	body := `{"segments":[{"file_id":"` + testFile0 + `","duration_ms":1200}]}`
	_, env := doJSON(t, r, http.MethodPost, "/api/v1/voice-notes", body)
	id := env["data"].(map[string]any)["id"].(string)

	code, env := doJSON(t, r, http.MethodGet, "/api/v1/voice-notes/"+id, "")
	if code != http.StatusOK {
		t.Fatalf("详情应 200，got %d", code)
	}
	if _, ok := env["data"].(map[string]any); !ok {
		t.Fatalf("详情响应应有 data 对象: %v", env)
	}
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/voice-notes?page=1&page_size=10", "")
	if code != http.StatusOK {
		t.Fatalf("列表应 200，got %d", code)
	}
	data := env["data"].(map[string]any)
	for _, key := range []string{"list", "total", "page", "page_size"} {
		if _, ok := data[key]; !ok {
			t.Fatalf("分页响应缺少 %s: %v", key, data)
		}
	}
	if int(data["total"].(float64)) != 1 {
		t.Fatalf("应为 1 条: %v", data)
	}
}

func TestHandlerPatchDeleteRetryRefine(t *testing.T) {
	r, f := newHandlerFixture(t)
	body := `{"segments":[{"file_id":"` + testFile0 + `","duration_ms":1200}]}`
	_, env := doJSON(t, r, http.MethodPost, "/api/v1/voice-notes", body)
	id := env["data"].(map[string]any)["id"].(string)

	// PATCH 标题与标签 → 200
	code, env := doJSON(t, r, http.MethodPatch, "/api/v1/voice-notes/"+id,
		`{"title":"会前速记","tags":["工作","录音"]}`)
	if code != http.StatusOK {
		t.Fatalf("PATCH 应 200，got %d: %v", code, env)
	}
	data := env["data"].(map[string]any)
	if data["title"] != "会前速记" {
		t.Fatalf("标题应更新: %v", data)
	}
	if len(data["tags"].([]any)) != 2 {
		t.Fatalf("标签应更新: %v", data)
	}
	// 转写完成后再润色 → 202
	if err := f.svc.RunPass(ctx()); err != nil {
		t.Fatal(err)
	}
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/voice-notes/"+id+"/refine", `{"instruction":"总结成三句话"}`)
	if code != http.StatusAccepted {
		t.Fatalf("润色应 202，got %d", code)
	}
	// 排队中重复润色 → 409
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/voice-notes/"+id+"/refine", `{}`)
	if code != http.StatusConflict {
		t.Fatalf("排队中重复润色应 409，got %d: %v", code, env)
	}
	// 重试（非失败状态）→ 409
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/voice-notes/"+id+"/retry", "")
	if code != http.StatusConflict {
		t.Fatalf("非失败状态重试应 409，got %d", code)
	}
	// DELETE → 204（无响应体）
	delCode, _ := doJSON(t, r, http.MethodDelete, "/api/v1/voice-notes/"+id, "")
	if delCode != http.StatusNoContent {
		t.Fatalf("删除应 204，got %d", delCode)
	}
	// 删除后 → 404
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/voice-notes/"+id, "")
	if code != http.StatusNotFound {
		t.Fatalf("删除后应 404，got %d", code)
	}
}

func TestHandlerNotFoundAndInvalidParams(t *testing.T) {
	r, _ := newHandlerFixture(t)
	// 别人的速记 → 404（u1 只能看自己的，这里根本没有该 ID）
	code, _ := doJSON(t, r, http.MethodGet, "/api/v1/voice-notes/99999999-9999-9999-9999-999999999999", "")
	if code != http.StatusNotFound {
		t.Fatalf("不存在的速记应 404，got %d", code)
	}
	// 非法 ID → 404
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/voice-notes/not-a-uuid", "")
	if code != http.StatusNotFound {
		t.Fatalf("非法 ID 应 404，got %d", code)
	}
	// 分段缺失 → 422
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/voice-notes", `{}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("空分段应 422，got %d", code)
	}
	// 未登录 → 401
	req := httptest.NewRequest(http.MethodGet, "/api/v1/voice-notes", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，got %d", w.Code)
	}
}
