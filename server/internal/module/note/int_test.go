package note

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/search"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（表见迁移 000042，跑全量迁移到最新）。
// 设置环境变量 AGENTMATE_TEST_PG_DSN_NOTE 才会执行，指向本模块专用的
// 一次性测试库（不要连 5433 的开发库），例如：
//
//	AGENTMATE_TEST_PG_DSN_NOTE='postgres://agentmate:unit-test-secret@127.0.0.1:55438/postgres?sslmode=disable' \
//	  go test ./internal/module/note -run Real
//
// 渠道、文件等外部服务一概不连；登录校验用假实现。from-message 的归属
// 校验经真实的 chat.Service（只走 GetMessage 一条读路径）完成。

// 测试用户 ID：固定的合法 uuid 字面量。
var (
	intUserIDA = "01960000-0000-7000-8000-00000000002a"
	intUserIDB = "01960000-0000-7000-8000-00000000002b"
	// 会话与消息的固定 ID（预置数据用；两个会话各一对消息）。
	intConvA    = "01960000-0000-7000-8000-0000000003a1"
	intConvB    = "01960000-0000-7000-8000-0000000003b1"
	intMsgAsstA = "01960000-0000-7000-8000-0000000004a1"
	intMsgUserA = "01960000-0000-7000-8000-0000000004a2"
	intMsgAsstB = "01960000-0000-7000-8000-0000000004b1"
	intMsgUserB = "01960000-0000-7000-8000-0000000004b2"
)

// 预置助手消息的正文（含可截取的片段）。
const intAsstContent = "这是助手给出的完整回答。\n\n关键结论：PostgreSQL 的数组类型非常适合做标签。"

// setupIntDB 打开测试库连接并把迁移跑到最新，顺带清掉测试用户的旧数据。
func setupIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN_NOTE")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN_NOTE，跳过笔记集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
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
	cleanIntData(t, db)
	return db
}

// cleanIntData 清掉测试用户的笔记与会话消息（幂等准备）。
func cleanIntData(t *testing.T, db *gorm.DB) {
	t.Helper()
	mustExec(t, db, `DELETE FROM notes WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB)
	mustExec(t, db, `DELETE FROM messages WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB)
	mustExec(t, db, `DELETE FROM conversations WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB)
}

func mustExec(t *testing.T, db *gorm.DB, q string, args ...any) {
	t.Helper()
	if err := db.Exec(q, args...).Error; err != nil {
		t.Fatalf("执行 %q 失败: %v", q, err)
	}
}

// stubVerifier 是集成测试用的登录校验器：永远通过，身份固定。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: "01960000-0000-7000-8000-00000000d002"}, nil
}

// denyVerifier 永远拒绝，模拟未登录。
type denyVerifier struct{}

func (denyVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{}, errs.ErrUnauthorized
}

// intEnv 是一轮集成测试的完整环境：数据库、笔记服务、路由引擎。
type intEnv struct {
	db  *gorm.DB
	svc *Service
}

func newIntEnv(t *testing.T) *intEnv {
	t.Helper()
	db := setupIntDB(t)
	svc := NewService(NewRepo(db), zerolog.Nop())
	// from-message 的归属校验走真实 chat.Service（只读 messages 表；
	// 会话与消息由测试用 SQL 直插，不触发对话模块的写路径）
	svc.SetConversationSource(noteConvSource{inner: chat.NewService(chat.NewRepo(db),
		nil, nil, nil, nil, nil, nil, nil, nil, zerolog.Nop(), nil)})
	return &intEnv{db: db, svc: svc}
}

// noteConvSource 与 registry/note.go 的 noteConversationGateway 同一换算
// （测试内复刻，避免引 registry 包）。
type noteConvSource struct{ inner *chat.Service }

func (g noteConvSource) AssistantMessageContent(ctx context.Context, userID, conversationID, messageID string) (string, bool, error) {
	m, err := g.inner.Message(ctx, userID, conversationID, messageID)
	if err != nil {
		if errs.From(err).Code == errs.CodeNotFound {
			return "", false, nil
		}
		return "", false, err
	}
	if m.Role != chat.RoleAssistant {
		return "", false, nil
	}
	return m.Content, true, nil
}

// seedConversation 预置一个会话与两条消息（助手 + 用户）。
func seedConversation(t *testing.T, db *gorm.DB, convID, userID, asstMsgID, userMsgID, asstContent string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO conversations (id, user_id, agent_id, title, created_at, updated_at)
		VALUES (?, ?, '01960000-0000-7000-8000-0000000009a1', '测试会话', now(), now())`, convID, userID)
	mustExec(t, db, `INSERT INTO messages (id, conversation_id, user_id, role, content, status, finish_reason, created_at)
		VALUES (?, ?, ?, 'user', '这个问题怎么解决？', 'completed', '', now())`, userMsgID, convID, userID)
	mustExec(t, db, `INSERT INTO messages (id, conversation_id, user_id, role, content, status, finish_reason, created_at)
		VALUES (?, ?, ?, 'assistant', ?, 'completed', 'stop', now())`, asstMsgID, convID, userID, asstContent)
}

// mount 构造 gin 引擎并挂上指定用户身份的路由（校验器用假实现）。
func (e *intEnv) mount(t *testing.T, userID string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewHandler(e.svc, stubVerifier{userID: userID}, zerolog.Nop())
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
	if len(w.Body.Bytes()) > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("响应不是 JSON: %s", w.Body.String())
		}
	}
	return w.Code, env
}

func dataOf(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	d, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 应是对象: %v", env)
	}
	return d
}

func listOf(t *testing.T, env map[string]any) []any {
	t.Helper()
	page := dataOf(t, env)
	list, ok := page["list"].([]any)
	if !ok {
		t.Fatalf("data.list 应是数组: %v", env)
	}
	return list
}

// TestRealNoteContractCRUD 契约主链路：创建（标签规整含特殊字符往返）→
// 列表（updated_at 倒序、tag / q 过滤）→ 详情 → 修改（整组替换 / null
// 清空）→ 删除 204 → 再删 404；跨用户隔离；参数不合法 422/15000；
// 数量上限 422/15001；未登录 401。
func TestRealNoteContractCRUD(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)

	// 创建 → 201；含逗号与引号的标签验证 text[] 的转义往返
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/notes", map[string]any{
		"title": " 数组笔记 ", "content": "  text[] 与 GIN 索引的用法  ",
		"tags": []string{" 工作 ", "工作", "c++", `他说"你好"`, "a,b", strings.Repeat("标", 20)},
	})
	if code != http.StatusCreated {
		t.Fatalf("创建应 201，得到 %d: %v", code, env)
	}
	created := dataOf(t, env)
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatal("创建响应应有 id")
	}
	tags, _ := created["tags"].([]any)
	if len(tags) != 5 || tags[0] != "工作" || tags[1] != "c++" || tags[2] != `他说"你好"` || tags[3] != "a,b" {
		t.Fatalf("标签应规整且特殊字符往返无损: %v", created["tags"])
	}
	if created["source"] != nil {
		t.Fatalf("手工创建的 source 应为 null: %v", created["source"])
	}

	time.Sleep(5 * time.Millisecond)
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/notes", map[string]any{
		"title": "第二条", "content": "没有标签的普通笔记", "tags": []string{"生活"},
	})
	if code != http.StatusCreated {
		t.Fatalf("第二条创建应 201: %d", code)
	}
	time.Sleep(5 * time.Millisecond)
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/notes", map[string]any{
		"title": "第三条", "content": "最早的工作相关笔记", "tags": []string{"工作", "AI"},
	})
	if code != http.StatusCreated {
		t.Fatalf("第三条创建应 201: %d", code)
	}

	// 列表 → updated_at 倒序
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/notes?page=1&page_size=20", nil)
	if code != http.StatusOK {
		t.Fatalf("列表应 200，得到 %d", code)
	}
	list := listOf(t, env)
	if len(list) != 3 {
		t.Fatalf("列表应有 3 条: %d", len(list))
	}
	if list[0].(map[string]any)["title"] != "第三条" ||
		list[1].(map[string]any)["title"] != "第二条" ||
		list[2].(map[string]any)["title"] != "数组笔记" {
		t.Fatalf("排序应为 updated_at 倒序: %v", list)
	}

	// tag 过滤（精确、区分大小写）与 q 过滤（标题与正文）
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/notes?tag=%E5%B7%A5%E4%BD%9C", nil)
	list = listOf(t, env)
	if code != http.StatusOK || len(list) != 2 {
		t.Fatalf("tag=工作 应命中 2 条: %d %v", code, env)
	}
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/notes?q=GIN", nil)
	list = listOf(t, env)
	if code != http.StatusOK || len(list) != 1 || list[0].(map[string]any)["title"] != "数组笔记" {
		t.Fatalf("q=GIN 应命中正文: %d %v", code, env)
	}

	// 标签清单：此时尚未改标签，工作×2（数组笔记与第三条）在最前，
	// 同数按标签名升序稳定排序
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/notes/tags", nil)
	tags = listOf(t, env)
	if code != http.StatusOK || len(tags) != 7 {
		t.Fatalf("标签清单应有 7 项: %d %v", code, env)
	}
	first, _ := tags[0].(map[string]any)
	if first["tag"] != "工作" || first["note_count"] != float64(2) {
		t.Fatalf("笔记数最多的标签应在最前: %v", tags)
	}
	for _, it := range tags[1:] {
		m, _ := it.(map[string]any)
		if m["note_count"] != float64(1) {
			t.Fatalf("其余标签应各 1 条: %v", tags)
		}
	}

	// 修改：整组替换标签；空数组清空
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/notes/"+id,
		map[string]any{"tags": []string{"新一", "新一", " 新二 "}})
	if code != http.StatusOK {
		t.Fatalf("修改应 200，得到 %d: %v", code, env)
	}
	if got := dataOf(t, env); len(got["tags"].([]any)) != 2 || got["tags"].([]any)[0] != "新一" {
		t.Fatalf("tags 应整组替换并去重: %v", got["tags"])
	}
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/notes/"+id, map[string]any{"tags": []string{}})
	if code != http.StatusOK {
		t.Fatalf("清空标签应 200，得到 %d: %v", code, env)
	}
	if got := dataOf(t, env); len(got["tags"].([]any)) != 0 {
		t.Fatalf("tags 应清空: %v", got["tags"])
	}

	// 跨用户隔离：B 看不到 A 的笔记，也搜不到
	code, _ = doJSON(t, e.mount(t, intUserIDB), http.MethodGet, "/api/v1/notes/"+id, nil)
	if code != http.StatusNotFound {
		t.Fatalf("他人详情应 404，得到 %d", code)
	}
	code, env = doJSON(t, e.mount(t, intUserIDB), http.MethodGet, "/api/v1/notes?q=GIN", nil)
	list = listOf(t, env)
	if code != http.StatusOK || len(list) != 0 {
		t.Fatalf("他人列表不应命中: %d %v", code, env)
	}

	// 删除 → 204；再删 → 404
	code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/notes/"+id, nil)
	if code != http.StatusNoContent {
		t.Fatalf("删除应 204，得到 %d", code)
	}
	code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/notes/"+id, nil)
	if code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，得到 %d", code)
	}

	// 参数不合法：正文空白（binding 放行空白串，service 判空）→ 422/15000
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/notes", map[string]any{
		"title": "标题", "content": "   ",
	})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 15000 {
		t.Fatalf("正文空白应 422/15000: %d %v", code, env)
	}
	// 标签超 10 个 → 422/15000
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/notes", map[string]any{
		"title": "标题", "content": "正文",
		"tags": []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11"},
	})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 15000 {
		t.Fatalf("标签超 10 个应 422/15000: %d %v", code, env)
	}
	// q 超长 → 422/15000
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/notes?q="+strings.Repeat("q", 101), nil)
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 15000 {
		t.Fatalf("q 超长应 422/15000: %d %v", code, env)
	}

	// 数量上限：直插 2000 条后再创建 → 422/15001
	mustExec(t, e.db, `
		INSERT INTO notes (id, user_id, title, content, tags, created_at, updated_at)
		SELECT ('01962222-0000-7000-8000-' || lpad(i::text, 12, '0'))::uuid,
		       ?, '批量', '内容', '{}', now(), now()
		FROM generate_series(1, 2000) AS i`, intUserIDA)
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/notes", map[string]any{
		"title": "第2001条", "content": "正文",
	})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 15001 {
		t.Fatalf("第 2001 条应 422/15001: %d %v", code, env)
	}
	// 别的用户不受影响
	code, _ = doJSON(t, e.mount(t, intUserIDB), http.MethodPost, "/api/v1/notes", map[string]any{
		"title": "B 的新笔记", "content": "正文",
	})
	if code != http.StatusCreated {
		t.Fatalf("用户 B 不应受 A 的上限影响，得到 %d", code)
	}

	// 未登录 → 401
	gin.SetMode(gin.TestMode)
	anon := gin.New()
	h := NewHandler(e.svc, denyVerifier{}, zerolog.Nop())
	if err := h.Mount(anon.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	code, _ = doJSON(t, anon, http.MethodGet, "/api/v1/notes", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，得到 %d", code)
	}
}

// TestRealNoteFromMessage 从消息收藏：整条 / 片段 / 自动标题；
// excerpt 非子串 422/15002；用户消息与别人的会话 404；不存在的消息
// 404；ID 形状不对 422/15000。
func TestRealNoteFromMessage(t *testing.T) {
	e := newIntEnv(t)
	rA := e.mount(t, intUserIDA)
	rB := e.mount(t, intUserIDB)
	seedConversation(t, e.db, intConvA, intUserIDA, intMsgAsstA, intMsgUserA, intAsstContent)
	seedConversation(t, e.db, intConvB, intUserIDB, intMsgAsstB, intMsgUserB, "B 的回答")

	// 整条回答：无标题 → 自动取内容前 40 字；来源定位返回
	code, env := doJSON(t, rA, http.MethodPost, "/api/v1/notes/from-message", map[string]any{
		"conversation_id": intConvA, "message_id": intMsgAsstA, "tags": []string{"工作"},
	})
	if code != http.StatusCreated {
		t.Fatalf("整条收藏应 201，得到 %d: %v", code, env)
	}
	created := dataOf(t, env)
	if created["content"] != intAsstContent {
		t.Fatalf("整条收藏的正文应是消息全文: %v", created["content"])
	}
	src, _ := created["source"].(map[string]any)
	if src == nil || src["conversation_id"] != intConvA || src["message_id"] != intMsgAsstA {
		t.Fatalf("来源应对上: %v", created["source"])
	}
	if got, ok := created["title"].(string); !ok || len([]rune(got)) != 40 {
		t.Fatalf("自动标题应取内容前 40 字: %v", created["title"])
	}

	// 片段：excerpt 是子串 → 存片段
	code, env = doJSON(t, rA, http.MethodPost, "/api/v1/notes/from-message", map[string]any{
		"conversation_id": intConvA, "message_id": intMsgAsstA,
		"excerpt": "关键结论：PostgreSQL 的数组类型非常适合做标签。", "title": "数组结论",
	})
	if code != http.StatusCreated {
		t.Fatalf("片段收藏应 201，得到 %d: %v", code, env)
	}
	created = dataOf(t, env)
	if created["content"] != "关键结论：PostgreSQL 的数组类型非常适合做标签。" || created["title"] != "数组结论" {
		t.Fatalf("片段收藏的正文与标题不对: %v", created)
	}

	// excerpt 非子串 → 422/15002
	code, env = doJSON(t, rA, http.MethodPost, "/api/v1/notes/from-message", map[string]any{
		"conversation_id": intConvA, "message_id": intMsgAsstA, "excerpt": "不在这条回答里的一段话",
	})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 15002 {
		t.Fatalf("excerpt 非子串应 422/15002: %d %v", code, env)
	}

	// 用户消息（非助手）→ 404
	code, _ = doJSON(t, rA, http.MethodPost, "/api/v1/notes/from-message", map[string]any{
		"conversation_id": intConvA, "message_id": intMsgUserA,
	})
	if code != http.StatusNotFound {
		t.Fatalf("用户消息应 404，得到 %d", code)
	}

	// 不存在的消息 → 404
	code, _ = doJSON(t, rA, http.MethodPost, "/api/v1/notes/from-message", map[string]any{
		"conversation_id": intConvA, "message_id": "01960000-0000-7000-8000-0000000004ff",
	})
	if code != http.StatusNotFound {
		t.Fatalf("不存在的消息应 404，得到 %d", code)
	}

	// 别人的会话 → 404（消息确实存在，但归属对不上）
	code, _ = doJSON(t, rA, http.MethodPost, "/api/v1/notes/from-message", map[string]any{
		"conversation_id": intConvB, "message_id": intMsgAsstB,
	})
	if code != http.StatusNotFound {
		t.Fatalf("别人的会话应 404，得到 %d", code)
	}
	// 会话对不上（消息挂在别的会话里）→ 404
	code, _ = doJSON(t, rB, http.MethodPost, "/api/v1/notes/from-message", map[string]any{
		"conversation_id": intConvB, "message_id": intMsgAsstB,
	})
	if code != http.StatusCreated {
		t.Fatalf("B 收藏自己的消息应 201，得到 %d", code)
	}

	// ID 形状不对 → 422/15000
	code, env = doJSON(t, rA, http.MethodPost, "/api/v1/notes/from-message", map[string]any{
		"conversation_id": "not-a-uuid", "message_id": intMsgAsstA,
	})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 15000 {
		t.Fatalf("conversation_id 非法应 422/15000: %d %v", code, env)
	}
}

// noteSearchAdapter 是 registry/search.go 里 noteSearcher 的测试内
// 复制品：把本模块的 Search 换算成 search.Searcher（同一换算逻辑）。
type noteSearchAdapter struct{ inner *Service }

// Type 实现 search.Searcher。
func (noteSearchAdapter) Type() string { return search.TypeNote }

// Search 转发并换算命中形状。
func (a noteSearchAdapter) Search(ctx context.Context, userID, q string, limit int) ([]search.Hit, error) {
	got, err := a.inner.Search(ctx, userID, q, limit)
	if err != nil {
		return nil, err
	}
	out := make([]search.Hit, 0, len(got))
	for _, h := range got {
		hit := search.Hit{
			ID:        h.ID,
			Title:     h.Title,
			CreatedAt: h.CreatedAt,
			UpdatedAt: h.UpdatedAt,
		}
		if h.Snippet != nil {
			hit.Snippet = *h.Snippet
		}
		out = append(out, hit)
	}
	return out, nil
}

// TestRealNoteGlobalSearch 全局搜索接入：经 search 模块聚合后能搜到
// 笔记（type=note），标题命中无片段、正文命中带片段，跨用户隔离。
func TestRealNoteGlobalSearch(t *testing.T) {
	e := newIntEnv(t)
	db := e.db
	svc := e.svc
	// 预置：A 的两条笔记
	mustExec(t, db, `INSERT INTO notes (id, user_id, title, content, tags, created_at, updated_at)
		VALUES ('01960000-0000-7000-8000-000000000201', ?, '数组笔记', 'text[] 数组与 GIN 索引的用法总结', '{工作}', now(), now())`, intUserIDA)
	mustExec(t, db, `INSERT INTO notes (id, user_id, title, content, tags, created_at, updated_at)
		VALUES ('01960000-0000-7000-8000-000000000202', ?, '其他', '完全无关的内容', '{}', now(), now())`, intUserIDA)
	mustExec(t, db, `INSERT INTO notes (id, user_id, title, content, tags, created_at, updated_at)
		VALUES ('01960000-0000-7000-8000-000000000203', ?, '别人的数组笔记', 'B 的内容', '{}', now(), now())`, intUserIDB)

	// 测试内复刻 registry 的适配（顺带验证同一换算逻辑的形状）。
	sers := []search.Searcher{noteSearchAdapter{inner: svc}}
	searchSvc := search.NewService(sers, zerolog.Nop())

	// 标题命中：type=note，无片段；只看到本人的
	res, err := searchSvc.Search(context.Background(), intUserIDA, "数组笔记", []string{search.TypeNote}, 20)
	if err != nil {
		t.Fatalf("全局搜索失败: %v", err)
	}
	if len(res.Results) != 1 {
		t.Fatalf("A 搜「数组笔记」应命中 1 条: %+v", res.Results)
	}
	hit := res.Results[0]
	if hit.Type != search.TypeNote || hit.Title != "数组笔记" || hit.Snippet != nil {
		t.Fatalf("标题命中的形状不对: %+v", hit)
	}

	// 正文命中：带片段
	res, err = searchSvc.Search(context.Background(), intUserIDA, "GIN 索引", []string{search.TypeNote}, 20)
	if err != nil || len(res.Results) != 1 {
		t.Fatalf("正文命中应 1 条: %v %+v", err, res.Results)
	}
	if res.Results[0].Snippet == nil || !strings.Contains(*res.Results[0].Snippet, "GIN 索引") {
		t.Fatalf("正文命中应带片段: %+v", res.Results[0])
	}

	// B 只看到自己的
	res, err = searchSvc.Search(context.Background(), intUserIDB, "数组", nil, 20)
	if err != nil || len(res.Results) != 1 || res.Results[0].Title != "别人的数组笔记" {
		t.Fatalf("B 只应看到自己的数组笔记: %v %+v", err, res.Results)
	}
}

// TestRealNoteMigrationUpDown 迁移互逆：000042 的 down 执行后 notes 表
// 及其索引消失，再重放 000042 的 up 后对象恢复且形状一致（up/down 成对
// 互逆）。并行任务会在 42 之上叠加新迁移，所以这里在实例内新建一个一次
// 性库做独立验证，不依赖共享库的迁移版本号。
func TestRealNoteMigrationUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN_NOTE")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN_NOTE，跳过笔记集成测试")
	}
	// 在同一实例里开一个专用的一次性库（与共享测试库互不影响）
	const scratchDB = "agentmate_note_migration_scratch"
	mustExec(t, sharedIntDB(t), `DROP DATABASE IF EXISTS `+scratchDB)
	mustExec(t, sharedIntDB(t), `CREATE DATABASE `+scratchDB)
	t.Cleanup(func() {
		// 先断开残留后端再删库（连接已关但后端尚未退出时会删不动）
		shared := sharedIntDB(t)
		if err := shared.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
			WHERE datname = ? AND pid <> pg_backend_pid()`, scratchDB).Error; err != nil {
			t.Logf("终止一次性库后端失败: %v", err)
		}
		if err := shared.Exec(`DROP DATABASE IF EXISTS ` + scratchDB).Error; err != nil {
			t.Logf("清理一次性迁移库失败: %v", err)
		}
	})

	db, err := gorm.Open(postgres.Open(replaceDBName(dsn, scratchDB)), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("连接一次性库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("全量迁移失败: %v", err)
	}

	assertNoteObjects(t, db, true, "全量迁移后")

	// 执行 000042 的 down（无外键，一条 DROP）
	for _, stmt := range splitSQLStatements(t, "../../../migrations/000042_notes.down.sql") {
		mustExec(t, db, stmt)
	}
	assertNoteObjects(t, db, false, "回滚 000042 后")

	// 重放 000042 的 up：对象恢复，形状一致
	for _, stmt := range splitSQLStatements(t, "../../../migrations/000042_notes.up.sql") {
		mustExec(t, db, stmt)
	}
	assertNoteObjects(t, db, true, "重放 000042 后")
}

// sharedIntDB 惰性打开共享测试库连接（建/删一次性库用），测试结束关闭。
func sharedIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if sharedDB == nil {
		dsn := os.Getenv("AGENTMATE_TEST_PG_DSN_NOTE")
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
		if err != nil {
			t.Fatalf("连接共享测试库失败: %v", err)
		}
		sharedDB = db
		t.Cleanup(func() {
			if sqlDB, err := sharedDB.DB(); err == nil {
				_ = sqlDB.Close()
			}
		})
	}
	return sharedDB
}

var (
	sharedMu sync.Mutex
	sharedDB *gorm.DB
)

// replaceDBName 把 DSN 里路径段的数据库名换成指定库。
func replaceDBName(dsn, dbName string) string {
	idx := strings.LastIndex(dsn, "/")
	return dsn[:idx+1] + dbName
}

// splitSQLStatements 读取迁移文件并按分号拆成语句（本模块的迁移没有
// 语句内分号，直接切分即可）。
func splitSQLStatements(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取迁移文件 %s 失败: %v", path, err)
	}
	var out []string
	for _, stmt := range strings.Split(string(raw), ";") {
		stmt = strings.TrimSpace(stmt)
		// 去掉整段注释行后按是否还有实质内容判断
		var lines []string
		for _, line := range strings.Split(stmt, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
				lines = append(lines, trimmed)
			}
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
		}
	}
	return out
}

// assertNoteObjects 断言 000042 的 notes 表、三个索引与列注释是否存在。
func assertNoteObjects(t *testing.T, db *gorm.DB, want bool, when string) {
	t.Helper()
	var exists bool
	if err := db.Raw("SELECT to_regclass(?) IS NOT NULL", "notes").Scan(&exists).Error; err != nil {
		t.Fatal(err)
	}
	if exists != want {
		t.Fatalf("%s 表 notes 应存在=%v，得到 %v", when, want, exists)
	}
	var idx int64
	if err := db.Raw(`SELECT count(*) FROM pg_indexes
		WHERE tablename = 'notes'
		  AND indexname IN ('idx_notes_user_updated', 'idx_notes_tags_gin', 'idx_notes_source_conversation')`).Scan(&idx).Error; err != nil {
		t.Fatal(err)
	}
	if idx != int64(3*boolToInt(want)) {
		t.Fatalf("%s notes 的索引应有 %d 个: %d", when, 3*boolToInt(want), idx)
	}
	// 列注释随表存在/消失（COMMENT ON COLUMN 挂在表上）
	var comments int64
	if err := db.Raw(`SELECT count(*) FROM pg_catalog.pg_description d
		JOIN pg_catalog.pg_class c ON c.oid = d.objoid
		WHERE c.relname = 'notes'`).Scan(&comments).Error; err != nil {
		t.Fatal(err)
	}
	if want && comments == 0 {
		t.Fatalf("%s notes 的列注释应存在", when)
	}
	if !want && comments != 0 {
		t.Fatalf("%s notes 的列注释应随表删除", when)
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
