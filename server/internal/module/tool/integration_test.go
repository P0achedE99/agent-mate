package tool

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（表见迁移 000022）。
// 设置环境变量 AGENTMATE_TEST_PG_DSN 才会执行，指向专用测试库，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:agentmate_dev@127.0.0.1:5433/agentmate_test_tool?sslmode=disable' \
//	  go test ./internal/module/tool -run Real
//
// 试调一律走 httptest 假上游（经注入解析器指到环回），不连真实外部服务。

const intEmail = "admin-tool-test@example.com"

// setupIntDB 打开测试库连接并把迁移跑到最新。
func setupIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过自定义工具集成测试")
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
	return db
}

// cleanIntData 清掉测试用户的工具与管理员账号（幂等准备）。
func cleanIntData(t *testing.T, db *gorm.DB) {
	t.Helper()
	mustExec(t, db, `DELETE FROM tools WHERE user_id IN (?, ?)`, testUserA, testUserB)
	mustExec(t, db, `DELETE FROM users WHERE email = ?`, intEmail)
}

func mustExec(t *testing.T, db *gorm.DB, q string, args ...any) {
	t.Helper()
	if err := db.Exec(q, args...).Error; err != nil {
		t.Fatalf("执行 %q 失败: %v", q, err)
	}
}

// intEnv 是一轮集成测试的完整环境：数据库与服务。
type intEnv struct {
	db  *gorm.DB
	svc *Service
}

func newIntEnv(t *testing.T) *intEnv {
	t.Helper()
	db := setupIntDB(t)
	cleanIntData(t, db)
	svc := NewService(NewRepo(db), mustCodec(t), zerolog.Nop())
	return &intEnv{db: db, svc: svc}
}

// mount 构造 gin 引擎并挂上当前用户身份的路由（校验器用假实现）。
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

// jsonOf 序列化断言用。
func jsonOf(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// loopbackExecutor 构造注入版执行器：把公网样式域名 api.example.test 解析到
// httptest 上游的环回地址并放宽公网判定，其余流程（解析→校验→拨校验过的
// IP）原样走。生产执行器的防护逻辑由 executor_test.go 覆盖。
func loopbackExecutor(t *testing.T, upstreamURL string) *Executor {
	t.Helper()
	host, port, err := net.SplitHostPort(strings.TrimPrefix(upstreamURL, "http://"))
	if err != nil {
		t.Fatalf("上游地址不合法: %v", err)
	}
	e := NewExecutor(zerolog.Nop())
	e.allowIP = func(net.IP) bool { return true }
	e.resolve = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP(host)}, nil
	}
	_ = port
	return e
}

// loopbackBaseURL 返回指向假上游的公网样式 base_url（带真实端口）。
func loopbackBaseURL(upstreamURL string) string {
	_, port, err := net.SplitHostPort(strings.TrimPrefix(upstreamURL, "http://"))
	if err != nil {
		return upstreamURL
	}
	return "http://api.example.test:" + port
}

// TestRealToolCRUDContract 七个路由端到端：创建 201（密文落库、只有掩码）、
// 列表分页与搜索、详情、更新（不传 api_key 不改密钥）、试调（httptest 假上游
// 经注入解析器）、删除 204、他人隔离、jsonb 约束生效。
func TestRealToolCRUDContract(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, testUserA)

	// 假上游：断言 bearer 头
	var gotAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotAuth = req.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"ok": true}`))
	}))
	defer up.Close()

	def := validDef()
	def.BaseURL = loopbackBaseURL(up.URL)
	def.Auth = AuthSpec{Type: AuthBearer}

	// 创建 → 201
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/tools", map[string]any{
		"name":         "weather",
		"display_name": "天气查询",
		"description":  "查询城市天气",
		"kind":         "http",
		"definition":   def,
		"api_key":      unitTestKey,
	})
	if code != http.StatusCreated {
		t.Fatalf("创建应 201: %d %v", code, env)
	}
	created := dataOf(t, env)
	toolID, _ := created["id"].(string)
	if toolID == "" {
		t.Fatal("应有 id")
	}
	if created["has_api_key"] != true {
		t.Fatalf("应有密钥标记: %v", created)
	}
	if masked, _ := created["api_key_masked"].(string); masked != MaskKey(unitTestKey) {
		t.Fatalf("掩码不对: %v", created["api_key_masked"])
	}
	if raw, err := jsonOf(env); err != nil || strings.Contains(raw, unitTestKey) {
		t.Fatalf("响应不得含明文密钥: %s", raw)
	}
	// 库里是密文
	var enc string
	if err := e.db.Raw(`SELECT api_key_encrypted FROM tools WHERE id = ?`, toolID).Scan(&enc).Error; err != nil || enc == "" {
		t.Fatalf("密文应落库: %v", err)
	}
	if strings.Contains(enc, unitTestKey) {
		t.Fatal("库里不得存明文密钥")
	}

	// 内置工具名 → 422/13102
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/tools", map[string]any{
		"name": "web_search", "display_name": "x", "kind": "http", "definition": validDef(),
	})
	if code != http.StatusUnprocessableEntity || env["code"].(float64) != 13102 {
		t.Fatalf("内置名应 422/13102: %d %v", code, env)
	}

	// 第二个工具（测列表搜索）
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/tools", map[string]any{
		"name": "stock", "display_name": "股票行情", "kind": "http", "definition": validDef(),
	})
	if code != http.StatusCreated {
		t.Fatalf("创建第二个应 201: %d %v", code, env)
	}

	// 列表分页
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/tools?page=1&page_size=1", nil)
	if code != http.StatusOK {
		t.Fatalf("列表应 200: %d", code)
	}
	page := dataOf(t, env)
	if page["total"] != float64(2) {
		t.Fatalf("总数应为 2: %v", page)
	}
	list, _ := page["list"].([]any)
	if len(list) != 1 {
		t.Fatalf("page_size=1 应只有 1 条: %v", page)
	}
	// 搜索（display_name 命中）
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/tools?q=%E5%A4%A9%E6%B0%94", nil)
	if code != http.StatusOK {
		t.Fatalf("搜索列表应 200: %d", code)
	}
	if page = dataOf(t, env); page["total"] != float64(1) {
		t.Fatalf("搜索应命中 1 条: %v", page)
	}

	// 详情
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/tools/"+toolID, nil)
	if code != http.StatusOK || dataOf(t, env)["name"] != "weather" {
		t.Fatalf("详情应 200: %d %v", code, env)
	}

	// 更新（不传 api_key）→ 200，sensitive 生效，密钥保持
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/tools/"+toolID, map[string]any{"sensitive": true})
	if code != http.StatusOK || dataOf(t, env)["sensitive"] != true {
		t.Fatalf("更新应 200: %d %v", code, env)
	}
	rt, err := e.svc.ResolveByID(context.Background(), testUserA, toolID)
	if err != nil {
		t.Fatal(err)
	}
	if rt.APIKey != unitTestKey {
		t.Fatalf("不传 api_key 时密钥应保持不变: %q", rt.APIKey)
	}

	// 试调：注入执行器 + httptest 假上游
	e.svc.SetExecutor(loopbackExecutor(t, up.URL))
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/tools/"+toolID+"/test", map[string]any{
		"arguments": map[string]any{},
	})
	if code != http.StatusOK {
		t.Fatalf("试调应 200: %d %v", code, env)
	}
	res := dataOf(t, env)
	if res["success"] != true {
		t.Fatalf("试调应成功: %v", res)
	}
	if gotAuth != "Bearer "+unitTestKey {
		t.Fatalf("bearer 鉴权头应生效: %q", gotAuth)
	}
	if res["body_preview"] != `{"ok": true}` {
		t.Fatalf("正文预览不对: %v", res["body_preview"])
	}

	// 删除 → 204 无体；再删 404；他人隔离（与前面步骤一致，走带登录头的 doJSON）
	if code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/tools/"+toolID+"?cascade=false", nil); code != http.StatusNoContent {
		t.Fatalf("删除应 204: %d", code)
	}
	if code, _ = doJSON(t, r, http.MethodGet, "/api/v1/tools/"+toolID, nil); code != http.StatusNotFound {
		t.Fatalf("删除后应 404: %d", code)
	}
	other := e.mount(t, testUserB)
	if code, _ = doJSON(t, other, http.MethodGet, "/api/v1/tools/"+toolID, nil); code != http.StatusNotFound {
		t.Fatalf("他人应 404: %d", code)
	}

	// jsonb 约束：definition 非对象落库被数据库拦下
	if err := e.db.Exec(`INSERT INTO tools (id, user_id, name, display_name, kind, definition)
		VALUES (?, ?, 'bad', 'bad', 'http', '[]'::jsonb)`, fakeID(99), testUserA).Error; err == nil {
		t.Fatal("definition 非对象应被 CHECK 约束拦下")
	}
	cleanIntData(t, e.db)
}

// TestRealIntranetToolDeniedAtTest 保存内网地址工具成功、试调被真实校验拒绝
// （固定文案，不含细节）。
func TestRealIntranetToolDeniedAtTest(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, testUserA)
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/tools", map[string]any{
		"name": "intranet", "display_name": "内网", "kind": "http",
		"definition": map[string]any{
			"base_url": "http://127.0.0.1:1/x", "method": "GET", "path": "",
			"body": map[string]any{"type": "none", "template": ""},
			"auth": map[string]any{"type": "none"}, "parameters": []any{},
			"headers": []any{}, "query": []any{}, "timeout_ms": 1000,
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("内网工具应可保存（执行时才拦）: %d %v", code, env)
	}
	badID := dataOf(t, env)["id"].(string)
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/tools/"+badID+"/test",
		map[string]any{"arguments": map[string]any{}})
	if code != http.StatusOK {
		t.Fatalf("试调 HTTP 状态应 200: %d %v", code, env)
	}
	res := dataOf(t, env)
	if res["success"] != false {
		t.Fatalf("内网试调应失败: %v", res)
	}
	if msg, _ := res["error_message"].(string); msg != errFixedDenied {
		t.Fatalf("拒绝说明应为固定文案: %v", res["error_message"])
	}
	cleanIntData(t, e.db)
}

// TestRealMigrationUpDown 用 000022 的仓库脚本原样验证成对回滚：不依赖
// 「当前版本恰好是 22」——000022 的 down 只删 tools 表，后面的迁移都不依赖
// 它，所以在已迁移到最新的库上直接执行 down、断言表删除，再执行 up、断言
// 表与索引与约束完整恢复，是安全的，且任何版本下都会真正执行。
func TestRealMigrationUpDown(t *testing.T) {
	db := setupIntDB(t)
	cleanIntData(t, db)
	downSQL := readMigrationFile(t, "000022_tools.down.sql")
	upSQL := readMigrationFile(t, "000022_tools.up.sql")

	// down → tools 表消失
	execMigrationFile(t, db, downSQL, "down")
	var cnt int64
	if err := db.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_name = 'tools'`).Scan(&cnt).Error; err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("down 后 tools 表应不存在，information_schema 命中 %d", cnt)
	}

	// up → 表、索引、约束都恢复
	execMigrationFile(t, db, upSQL, "up")
	if err := db.Raw(`SELECT count(*) FROM pg_indexes WHERE indexname IN ('idx_tools_user_name', 'idx_tools_user_updated')`).Scan(&cnt).Error; err != nil {
		t.Fatal(err)
	}
	if cnt != 2 {
		t.Fatalf("up 后两个索引都应恢复，pg_indexes 命中 %d", cnt)
	}
	if err := db.Raw(`SELECT count(*) FROM information_schema.table_constraints
		WHERE table_name = 'tools' AND constraint_name IN ('ck_tools_definition_object', 'ck_tools_kind')`).Scan(&cnt).Error; err != nil {
		t.Fatal(err)
	}
	if cnt != 2 {
		t.Fatalf("up 后两个 CHECK 约束都应恢复，命中 %d", cnt)
	}
	// 约束生效：definition 非对象落库被数据库拦下
	if err := db.Exec(`INSERT INTO tools (id, user_id, name, display_name, kind, definition)
		VALUES (?, ?, 'bad', 'bad', 'http', '[]'::jsonb)`, fakeID(98), testUserA).Error; err == nil {
		t.Fatal("恢复后 definition 约束应生效")
	}
	// 非法 kind 也被拦
	if err := db.Exec(`INSERT INTO tools (id, user_id, name, display_name, kind, definition)
		VALUES (?, ?, 'bad2', 'bad', 'shell', '{}'::jsonb)`, fakeID(97), testUserA).Error; err == nil {
		t.Fatal("非法 kind 应被 CHECK 约束拦下")
	}
	// 合法行可写入：恢复出来的表真的可用
	mustExec(t, db, `INSERT INTO tools (id, user_id, name, display_name, kind, definition)
		VALUES (?, ?, 'ok', 'ok', 'http', '{}'::jsonb)`, fakeID(96), testUserA)
	cleanIntData(t, db)
}

// readMigrationFile 从仓库迁移目录原样读取迁移脚本（包目录 internal/module/tool
// 到 server/migrations 要往上三级）。
func readMigrationFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../../migrations/" + name)
	if err != nil {
		t.Fatalf("读取迁移文件 %s 失败: %v", name, err)
	}
	return string(b)
}

// execMigrationFile 逐条执行迁移脚本（按分号切分语句、跳过注释行；$$ 美元
// 引号内的分号不切）。000022 的脚本不含需要事务包裹的内容，逐条执行即可。
func execMigrationFile(t *testing.T, db *gorm.DB, script, name string) {
	t.Helper()
	for _, stmt := range splitMigrationStatements(script) {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("执行 %s 脚本的语句 %q 失败: %v", name, firstLineOf(stmt), err)
		}
	}
}

// splitMigrationStatements 把迁移脚本切成可执行语句：按分号切分，去掉空行
// 与注释行。
func splitMigrationStatements(text string) []string {
	var out []string
	var cur []rune
	inDollar := false
	for _, r := range text {
		cur = append(cur, r)
		if r == '$' {
			inDollar = !inDollar
		}
		if r == ';' && !inDollar {
			out = append(out, trimMigrationStmt(cur))
			cur = nil
		}
	}
	if s := trimMigrationStmt(cur); s != "" {
		out = append(out, s)
	}
	return out
}

// trimMigrationStmt 去掉语句里的空行与注释行。
func trimMigrationStmt(rs []rune) string {
	var lines []string
	for _, line := range strings.Split(string(rs), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		lines = append(lines, trimmed)
	}
	return strings.Join(lines, "\n")
}

// firstLineOf 取错误信息用的语句首行。
func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// TestRealCodecMissing 真实库上无 Codec 时带密钥创建返回 500/13103。
func TestRealCodecMissing(t *testing.T) {
	db := setupIntDB(t)
	cleanIntData(t, db)
	svc := NewService(NewRepo(db), nil, zerolog.Nop())
	_, err := svc.Create(context.Background(), testUserA, sampleToolRequest("weather"))
	be := errs.From(err)
	if be.Code != 13103 || be.HTTP != http.StatusInternalServerError {
		t.Fatalf("无 Codec 应 500/13103: %v", err)
	}
	cleanIntData(t, db)
}

// TestRealToolCreateNameConflictOnUnique 并发重名（唯一索引 23505）应归一成
// errNameConflict（422/13101）：预查 ExistsName 之后仍可能并发撞唯一索引，
// 此前这条路径把数据库错误透传成 500。
func TestRealToolCreateNameConflictOnUnique(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	name := "dup-" + uuid.Must(uuid.NewV7()).String()
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM tools WHERE user_id = ?`, userID).Error
	})
	mk := func() *Tool {
		return &Tool{
			ID:          idgen.NewID(),
			UserID:      userID,
			Name:        name,
			DisplayName: "并发重名",
			Kind:        KindHTTP,
		}
	}
	if err := repo.Create(ctx, mk()); err != nil {
		t.Fatalf("首次创建应成功: %v", err)
	}
	err := repo.Create(ctx, mk())
	if err != errNameConflict {
		t.Fatalf("重名应归一成 errNameConflict（13101）: %v", err)
	}
}
