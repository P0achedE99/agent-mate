package memory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
)

// newHandlerFixture 组装带 gin 路由的处理器测试装置。
func newHandlerFixture(t *testing.T) (*gin.Engine, *fakeStore, *fakeChat, *fakeModels) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st := newFakeStore()
	chat := &fakeChat{
		conv: ChatConversation{ID: testConvID, UserID: testUserID, AgentID: testAgentID, Title: "来源对话"},
	}
	models := &fakeModels{embed: &fakeEmbedder{}, rerank: &fakeReranker{}}
	svc := NewService(st, chat, models, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	h := NewHandler(svc, stubVerifier{userID: testUserID}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r, st, chat, models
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

// seedMemory 直接落一条记忆（绕过硬拦截，便于构造归属校验场景）。
func seedMemory(t *testing.T, st *fakeStore, userID, id, typ, content string, pinned bool) Memory {
	t.Helper()
	m := testMemory(id, typ, content, nil)
	m.UserID = userID
	m.Pinned = pinned
	if err := st.Create(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestHandlerCreateMemory(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)

	// 正常创建 → 201
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/memories",
		`{"type":"preference","content":"回答先给结论"}`)
	if code != http.StatusCreated {
		t.Fatalf("应 201，got %d：%v", code, env)
	}
	if int(env["code"].(float64)) != 0 {
		t.Fatalf("业务码应为 0：%v", env)
	}
	data := env["data"].(map[string]any)
	if data["explicit"] != true || data["status"] != StatusActive {
		t.Fatalf("手动新增应视为明确要求保存：%v", data)
	}
	if st.mustCount() != 1 {
		t.Fatalf("应落库 1 条，got %d", st.mustCount())
	}

	// 类型不合法 → 422/11600
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/memories",
		`{"type":"secret","content":"回答先给结论"}`)
	if code != http.StatusUnprocessableEntity || int(env["code"].(float64)) != 11600 {
		t.Fatalf("类型不合法应 422/11600，got %d/%v", code, env["code"])
	}

	// 命中硬拦截 → 422
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/memories",
		`{"type":"profile","content":"我的密码是 abc123456"}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("硬拦截内容应 422，got %d", code)
	}

	// 同内容重复创建 → 幂等复活，不新增行
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/memories",
		`{"type":"preference","content":"回答先给结论"}`)
	if code != http.StatusCreated {
		t.Fatalf("同内容再次创建应 201，got %d", code)
	}
	if st.mustCount() != 1 {
		t.Fatalf("同内容不应新增行，got %d", st.mustCount())
	}
}

func TestHandlerListMemories(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	seedMemory(t, st, testUserID, testID(501), TypeProfile, "职业是程序员", true)
	seedMemory(t, st, testUserID, testID(502), TypeOngoing, "在学日语", false)
	seedMemory(t, st, testUserID, testID(503), TypeOngoing, "在学法语", false)
	archived := testMemory(testID(504), TypeOngoing, "已归档的旧事", nil)
	archived.Status = StatusArchived
	if err := st.Create(context.Background(), &archived); err != nil {
		t.Fatal(err)
	}
	seedMemory(t, st, testOtherID, testID(505), TypeProfile, "别人的记忆", false)

	// 默认只列生效中、按用户过滤
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/memories", "")
	if code != http.StatusOK {
		t.Fatalf("应 200，got %d", code)
	}
	page := env["data"].(map[string]any)
	if page["total"].(float64) != 3 {
		t.Fatalf("默认应只含生效中的 3 条，got %v", page["total"])
	}

	// q 模糊搜索（含 % 通配符转义）
	_, env = doJSON(t, r, http.MethodGet, "/api/v1/memories?q=%E5%9C%A8%E5%AD%A6", "")
	page = env["data"].(map[string]any)
	if page["total"].(float64) != 2 {
		t.Fatalf("按「在学」应搜到 2 条，got %v", page["total"])
	}
	// 通配符不当作通配符用
	_, env = doJSON(t, r, http.MethodGet, "/api/v1/memories?q=%25", "")
	page = env["data"].(map[string]any)
	if page["total"].(float64) != 0 {
		t.Fatalf("单个 %% 应被转义为字面量，got %v", page["total"])
	}

	// pinned 过滤
	_, env = doJSON(t, r, http.MethodGet, "/api/v1/memories?pinned=true", "")
	page = env["data"].(map[string]any)
	if page["total"].(float64) != 1 {
		t.Fatalf("置顶过滤应只剩 1 条，got %v", page["total"])
	}

	// type 过滤
	_, env = doJSON(t, r, http.MethodGet, "/api/v1/memories?type=ongoing", "")
	page = env["data"].(map[string]any)
	if page["total"].(float64) != 2 {
		t.Fatalf("type 过滤应剩 2 条，got %v", page["total"])
	}

	// 非法 type/status → 422
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/memories?type=bad", "")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("非法 type 应 422，got %d", code)
	}
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/memories?status=bad", "")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("非法 status 应 422，got %d", code)
	}
}

func TestHandlerUpdateDeleteMemory(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	seedMemory(t, st, testUserID, testID(601), TypeOngoing, "在学日语", false)
	seedMemory(t, st, testOtherID, testID(602), TypeOngoing, "别人的记忆", false)

	// 改正文 → 重算哈希与向量
	code, env := doJSON(t, r, http.MethodPatch, "/api/v1/memories/"+testID(601),
		`{"content":"在学日语，目标 N2","pinned":true}`)
	if code != http.StatusOK {
		t.Fatalf("应 200，got %d：%v", code, env)
	}
	m := st.mustGet(testID(601))
	if m.Content != "在学日语，目标 N2" || !m.Pinned {
		t.Fatalf("正文与置顶应更新：%+v", m)
	}
	if m.ContentHash != ContentHash("在学日语，目标 N2") {
		t.Fatalf("改正文应重算哈希：%+v", m)
	}
	if len(m.Embedding) == 0 {
		t.Fatal("改正文应重算向量")
	}

	// 归档 → 记录归档时间
	code, _ = doJSON(t, r, http.MethodPatch, "/api/v1/memories/"+testID(601), `{"status":"archived"}`)
	if code != http.StatusOK {
		t.Fatalf("归档应 200，got %d", code)
	}
	if m = st.mustGet(testID(601)); m.Status != StatusArchived || m.ArchivedAt == nil {
		t.Fatalf("归档应记录时间：%+v", m)
	}

	// 空 body → 422
	code, _ = doJSON(t, r, http.MethodPatch, "/api/v1/memories/"+testID(601), `{}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("至少一个修改字段，got %d", code)
	}

	// 改别人的记忆 → 404
	code, _ = doJSON(t, r, http.MethodPatch, "/api/v1/memories/"+testID(602), `{"pinned":true}`)
	if code != http.StatusNotFound {
		t.Fatalf("读写别人的记忆应 404，got %d", code)
	}
	code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/memories/"+testID(602), "")
	if code != http.StatusNotFound {
		t.Fatalf("删除别人的记忆应 404，got %d", code)
	}

	// 删除自己的 → 200
	code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/memories/"+testID(601), "")
	if code != http.StatusOK {
		t.Fatalf("删除应 200，got %d", code)
	}
	if st.mustGet(testID(601)) != nil {
		t.Fatal("删除后应不存在")
	}
}

func TestHandlerClearAndExport(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	seedMemory(t, st, testUserID, testID(611), TypeProfile, "职业是程序员", false)
	archived := testMemory(testID(612), TypeOngoing, "已归档", nil)
	archived.Status = StatusArchived
	if err := st.Create(context.Background(), &archived); err != nil {
		t.Fatal(err)
	}
	seedMemory(t, st, testOtherID, testID(613), TypeProfile, "别人的", false)

	// 清空 → 只删自己的（含归档）
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/memories/clear", "")
	if code != http.StatusOK {
		t.Fatalf("清空应 200，got %d", code)
	}
	data := env["data"].(map[string]any)
	if data["deleted"].(float64) != 2 {
		t.Fatalf("应删除 2 条（含归档），got %v", data["deleted"])
	}
	if st.mustGet(testID(613)) == nil {
		t.Fatal("别人的记忆不应被删")
	}

	// 导出 → JSON 文件（不是统一响应包）
	seedMemory(t, st, testUserID, testID(614), TypeProfile, "导出这条", false)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/memories/export", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("导出应 200，got %d", w.Code)
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Fatalf("导出应为附件下载，got %q", cd)
	}
	var file map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &file); err != nil {
		t.Fatalf("导出文件应为 JSON: %v", err)
	}
	if _, ok := file["exported_at"]; !ok {
		t.Fatal("导出文件应有 exported_at")
	}
	list := file["memories"].([]any)
	if len(list) != 1 {
		t.Fatalf("导出应只含生效中的 1 条，got %d", len(list))
	}
}

func TestHandlerMemorySource(t *testing.T) {
	r, st, chat, _ := newHandlerFixture(t)
	m := testMemory(testID(621), TypeOngoing, "在学日语", nil)
	cid := testConvID
	mid := testID(101)
	m.SourceConversationID = &cid
	m.SourceMessageID = &mid
	chat.msgs = []ChatMessage{{ID: mid, Role: "user", Content: "我在学日语，请记住", CreatedAt: fixedTime}}
	if err := st.Create(context.Background(), &m); err != nil {
		t.Fatal(err)
	}

	// 会话存在：标题回显、conversation_deleted 为假
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/memories/"+testID(621)+"/source", "")
	if code != http.StatusOK {
		t.Fatalf("应 200，got %d", code)
	}
	data := env["data"].(map[string]any)
	if data["conversation_title"] != "来源对话" || data["conversation_deleted"] != false {
		t.Fatalf("溯源标题不对：%v", data)
	}
	if data["message_id"] != mid || data["conversation_id"] != testConvID {
		t.Fatalf("溯源定位不对：%v", data)
	}
	if data["snippet"] != "我在学日语，请记住" {
		t.Fatalf("溯源片段应取依据消息正文，got %v", data["snippet"])
	}

	// 会话已删：标题为空、conversation_deleted 为真
	chat.convNotFound = true
	_, env = doJSON(t, r, http.MethodGet, "/api/v1/memories/"+testID(621)+"/source", "")
	data = env["data"].(map[string]any)
	if data["conversation_title"] != "" || data["conversation_deleted"] != true {
		t.Fatalf("会话已删时溯源应标记已删除：%v", data)
	}

	// 别人的记忆 → 404
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/memories/"+testID(999)+"/source", "")
	if code != http.StatusNotFound {
		t.Fatalf("不存在的记忆应 404，got %d", code)
	}
}

func TestHandlerMemorySettings(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)
	seedMemory(t, st, testUserID, testID(631), TypeProfile, "职业是程序员", false)
	seedMemory(t, st, testUserID, testID(632), TypeOngoing, "在学日语", false)

	// 默认开启 + 计数
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/memory/settings", "")
	if code != http.StatusOK {
		t.Fatalf("应 200，got %d", code)
	}
	data := env["data"].(map[string]any)
	if data["enabled"] != true {
		t.Fatalf("无设置行默认开启：%v", data)
	}
	counts := data["counts"].(map[string]any)
	if counts["profile"].(float64) != 1 || counts["ongoing"].(float64) != 1 || counts["total"].(float64) != 2 {
		t.Fatalf("计数不对：%v", counts)
	}

	// 关闭
	code, env = doJSON(t, r, http.MethodPut, "/api/v1/memory/settings", `{"enabled":false}`)
	if code != http.StatusOK {
		t.Fatalf("关闭应 200，got %d", code)
	}
	data = env["data"].(map[string]any)
	if data["enabled"] != false {
		t.Fatalf("关闭后应返回 false：%v", data)
	}
	set, _ := st.GetSettings(context.Background(), testUserID)
	if set == nil || set.Enabled {
		t.Fatal("设置应落库为关闭")
	}

	// 缺 enabled 字段 → 422
	code, _ = doJSON(t, r, http.MethodPut, "/api/v1/memory/settings", `{}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("缺 enabled 应 422，got %d", code)
	}
}

// TestHandlerUnauthorized 未登录一律 401。
func TestHandlerUnauthorized(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := newFakeStore()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	h := NewHandler(svc, stubVerifier{userID: ""}, zerolog.Nop()) // 身份为空按未登录
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	// stubVerifier 返回空 UserID：中间件通过但身份为空 → 接口按未登录拒绝
	code, _ := doJSON(t, r, http.MethodGet, "/api/v1/memories", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("无身份应 401，got %d", code)
	}
}

// 路径参数不是 UUID：直接 404，不打到数据库（uuid 列收到坏值会变 500）。
func TestInvalidMemoryUUIDReturns404(t *testing.T) {
	r, st, _, _ := newHandlerFixture(t)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPatch, "/api/v1/memories/None"},
		{http.MethodDelete, "/api/v1/memories/None"},
		{http.MethodGet, "/api/v1/memories/None/source"},
	} {
		code, _ := doJSON(t, r, tc.method, tc.path, "")
		if code != http.StatusNotFound {
			t.Fatalf("%s %s 非 UUID 应 404，得到 %d", tc.method, tc.path, code)
		}
	}
	if len(st.memories) != 0 {
		t.Fatal("不应有任何数据库写入")
	}
}
