package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（跑全量迁移到最新，含 pgvector 扩展的
// 初始化迁移）。设置环境变量 AGENTMATE_TEST_PG_DSN 才会执行，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:agentmate_dev@127.0.0.1:15433/agentmate_test_notify?sslmode=disable' \
//	  go test ./internal/module/notify -run Int
//
// 不要指向开发库（5433 上有正在运行的服务）：用一次性 pgvector 容器，
// 端口避开 5433，用完删掉。本模块不依赖 Redis，不要求 Redis 环境变量。

// intOnce 保证迁移只跑一遍；intMu 串行化集成用例（共享一个库）。
var (
	intOnce sync.Once
	intDB   *gorm.DB
	intSQL  *sql.DB
	intErr  error
	intMu   sync.Mutex
)

func setupInt(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过通知集成测试")
	}
	intMu.Lock()
	defer intMu.Unlock()
	intOnce.Do(func() {
		db, err := gorm.Open(gormpostgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
		if err != nil {
			intErr = fmt.Errorf("连接测试库失败: %w", err)
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			intErr = err
			return
		}
		if err := migrations.Up(sqlDB); err != nil {
			intErr = fmt.Errorf("迁移失败: %w", err)
			return
		}
		intDB = db
		intSQL = sqlDB
	})
	if intErr != nil {
		t.Fatalf("集成装置初始化失败: %v", intErr)
	}
	return intDB
}

// intUserID 给每个用例分配随机用户 ID（库跨用例持久，固定 ID 会串数据）。
func intUserID(t *testing.T) string {
	t.Helper()
	return idgen.NewID()
}

// TestIntMigrationAndIndexes 建表可执行、可回滚、可重跑；四个索引
// （含未读部分索引）与两条检查约束存在。
func TestIntMigrationAndIndexes(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()

	// 已到最新（setupInt 里 Up 过）：再跑一次应无变化地成功
	if err := migrations.Up(intSQL); err != nil {
		t.Fatalf("重复迁移应幂等成功: %v", err)
	}

	// 表存在且结构可用
	var n int64
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM notifications").Scan(&n).Error; err != nil {
		t.Fatalf("notifications 表应存在: %v", err)
	}

	// 四个索引齐全；未读索引必须是部分索引（WHERE read_at IS NULL）
	want := map[string]string{
		"idx_notifications_user_created": "(user_id, created_at DESC)",
		"idx_notifications_user_unread":  "(user_id) WHERE read_at IS NULL",
		"idx_notifications_read_at":      "(read_at)",
		"idx_notifications_created_at":   "(created_at)",
	}
	for name := range want {
		var exists int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_indexes
			WHERE tablename = 'notifications' AND indexname = ?`, name).Scan(&exists).Error; err != nil {
			t.Fatal(err)
		}
		if exists != 1 {
			t.Fatalf("索引 %s 应存在", name)
		}
	}
	var indexdef string
	if err := db.WithContext(ctx).Raw(`SELECT indexdef FROM pg_indexes WHERE indexname = 'idx_notifications_user_unread'`).
		Scan(&indexdef).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(indexdef, "WHERE (read_at IS NULL)") && !strings.Contains(indexdef, "WHERE read_at IS NULL") {
		t.Fatalf("未读索引应是部分索引：%s", indexdef)
	}

	// 检查约束：type 与 title 的长度口径由数据库兜底
	var constraints int64
	if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.table_constraints
		WHERE table_name = 'notifications' AND constraint_name IN
		('ck_notifications_type_len', 'ck_notifications_title_len')`).Scan(&constraints).Error; err != nil {
		t.Fatal(err)
	}
	if constraints != 2 {
		t.Fatalf("两条长度检查约束应存在，got %d", constraints)
	}

	// 回滚与重放：并行开发下最新版本可能已超过 28，版本簿记的回退只在
	// 28 恰为最新时可做；其余情况用 000028 自己的 up/down 文件内容做
	// 「down → up」往返（两者必须互逆），不动 schema_migrations。
	var current int
	if err := db.WithContext(ctx).Raw("SELECT version FROM schema_migrations").Scan(&current).Error; err != nil {
		t.Fatal(err)
	}
	downSQL, err := os.ReadFile("../../../migrations/000028_notifications.down.sql")
	if err != nil {
		t.Fatalf("读取 000028 down 失败: %v", err)
	}
	upSQL, err := os.ReadFile("../../../migrations/000028_notifications.up.sql")
	if err != nil {
		t.Fatalf("读取 000028 up 失败: %v", err)
	}
	execFile := func(tx *gorm.DB, stmts []byte, label string) {
		t.Helper()
		for _, raw := range strings.Split(string(stmts), ";") {
			stmt := strings.TrimSpace(raw)
			if stmt == "" || stripSQLComments(stmt) == "" {
				continue
			}
			if err := tx.Exec(stmt).Error; err != nil {
				t.Fatalf("%s 语句执行失败: %v | %s", label, err, stmt)
			}
		}
	}

	// down → up 文件往返放进事务里执行并回滚：版本超过 28 后，后续迁移对
	// notifications 的改动（000043 起的收件箱三列与索引）会被物理回放抹掉，
	// 而 golang-migrate 认版本簿记不认实际结构，Up 不会重放。事务回滚既在
	// 事务内验证了两个文件互逆，又保住真实 schema 不被破坏。
	tx := db.WithContext(ctx).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	var exists bool
	execFile(tx, downSQL, "down")
	if err := tx.Raw("SELECT to_regclass('notifications') IS NOT NULL").Scan(&exists).Error; err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if exists {
		tx.Rollback()
		t.Fatal("事务内执行 000028 的 down 后 notifications 表应消失")
	}
	execFile(tx, upSQL, "up")
	if err := tx.Raw("SELECT count(*) FROM notifications").Scan(&n).Error; err != nil {
		tx.Rollback()
		t.Fatalf("事务内执行 000028 的 up 后 notifications 表应重建: %v", err)
	}
	for name := range want {
		var idxExists int64
		if err := tx.Raw(`SELECT count(*) FROM pg_indexes
			WHERE tablename = 'notifications' AND indexname = ?`, name).Scan(&idxExists).Error; err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if idxExists != 1 {
			tx.Rollback()
			t.Fatalf("up 重放后索引 %s 应存在", name)
		}
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("回滚 000028 往返事务失败: %v", err)
	}

	// 28 恰为最新版本时，再做版本簿记的回退重放（验证 golang-migrate 链路）
	if current == 28 {
		if err := db.WithContext(ctx).Exec("DROP TABLE IF EXISTS notifications").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.WithContext(ctx).Exec("UPDATE schema_migrations SET version = ?, dirty = false", current-1).Error; err != nil {
			t.Fatal(err)
		}
		if err := migrations.Up(intSQL); err != nil {
			t.Fatalf("回滚后重跑迁移失败: %v", err)
		}
		if err := db.WithContext(ctx).Raw("SELECT count(*) FROM notifications").Scan(&n).Error; err != nil {
			t.Fatalf("重跑后 notifications 表应重建: %v", err)
		}
	} else {
		t.Logf("当前迁移版本是 %d（已有更新的迁移合入），跳过版本簿记回放；up/down 互逆性已由文件往返验证", current)
	}
}

// stripSQLComments 返回去掉开头注释行后的第一条实际内容；全注释返回空串。
func stripSQLComments(stmt string) string {
	for _, line := range strings.Split(stmt, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			return trimmed
		}
	}
	return ""
}

// TestIntRepoFlow 真库上的数据访问：JSONB 读写与 NULL、越权取不到、
// 幂等已读不覆盖时间、unread_count 与筛选无关。
func TestIntRepoFlow(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()
	userID := intUserID(t)
	other := intUserID(t)
	repo := NewRepo(db)

	// JSONB roundtrip：带 data、不带 data、空串正文
	withData := Notification{ID: idgen.NewID(), UserID: userID, Type: TypeReminderDue,
		Title: "带附加数据", Body: "", Data: Payload{"reminder_id": "r-1", "nested": map[string]any{"a": 1}},
		CreatedAt: fixedNow}
	noData := Notification{ID: idgen.NewID(), UserID: userID, Type: TypeSystem,
		Title: "无附加数据", Body: "", CreatedAt: fixedNow.Add(-time.Minute)}
	for _, n := range []Notification{withData, noData} {
		if err := repo.Create(ctx, &n); err != nil {
			t.Fatalf("写入通知失败: %v", err)
		}
	}

	got, err := repo.GetByID(ctx, userID, withData.ID)
	if err != nil || got == nil {
		t.Fatalf("读回失败: %v", err)
	}
	if got.Data["reminder_id"] != "r-1" {
		t.Fatalf("data 应原样读回: %v", got.Data)
	}
	got2, err := repo.GetByID(ctx, userID, noData.ID)
	if err != nil || got2 == nil {
		t.Fatalf("读回失败: %v", err)
	}
	if got2.Data != nil {
		t.Fatalf("未给 data 的行读回应是 nil: %v", got2.Data)
	}

	// 越权：别的用户查不到
	if row, err := repo.GetByID(ctx, other, withData.ID); err != nil || row != nil {
		t.Fatalf("别人的通知应取不到: %v %v", row, err)
	}

	// 幂等已读：第一次写入 read_at，再更新 WHERE read_at IS NULL 不生效
	first := fixedNow.Add(time.Hour)
	ok, err := repo.MarkRead(ctx, userID, withData.ID, first)
	if err != nil || !ok {
		t.Fatalf("首次已读应成功: %v %v", ok, err)
	}
	second := first.Add(time.Minute)
	ok2, err := repo.MarkRead(ctx, userID, withData.ID, second)
	if err != nil || ok2 {
		t.Fatalf("重复已读不应再更新行: %v %v", ok2, err)
	}
	row, _ := repo.GetByID(ctx, userID, withData.ID)
	if !row.ReadAt.Equal(first) {
		t.Fatalf("已读时间不应被覆盖：%v vs %v", row.ReadAt, first)
	}

	// unread_count 与筛选无关：2 条里 1 条已读
	all, total, err := repo.List(ctx, userID, false, 0, 20)
	if err != nil || total != 2 || len(all) != 2 {
		t.Fatalf("全量列表应 2 条: %v %d", err, total)
	}
	if all[0].CreatedAt.Before(all[1].CreatedAt) {
		t.Fatal("列表应按创建时间倒序")
	}
	unread, unreadTotal, err := repo.List(ctx, userID, true, 0, 20)
	if err != nil || unreadTotal != 1 || len(unread) != 1 {
		t.Fatalf("未读筛选应 1 条: %v %d", err, unreadTotal)
	}
	if n, _ := repo.CountUnread(ctx, userID); n != 1 {
		t.Fatalf("未读总数应是 1，got %d", n)
	}
	// 另一个用户的未读数独立
	if n, _ := repo.CountUnread(ctx, other); n != 0 {
		t.Fatalf("别人的未读数应是 0，got %d", n)
	}
}

// TestIntTrimOldestRead 修剪 SQL 的真实行为：只删最旧的已读凑够 keep，
// 已读不足时不碰未读。
func TestIntTrimOldestRead(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()
	userID := intUserID(t)
	repo := NewRepo(db)

	// 30 条：10 条已读（更旧）、20 条未读
	readAt := fixedNow.Add(-time.Hour)
	for i := 0; i < 10; i++ {
		n := Notification{ID: idgen.NewID(), UserID: userID, Type: TypeSystem,
			Title: fmt.Sprintf("已读-%d", i), CreatedAt: fixedNow.Add(-time.Duration(100-i) * time.Minute), ReadAt: &readAt}
		if err := repo.Create(ctx, &n); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 20; i++ {
		n := Notification{ID: idgen.NewID(), UserID: userID, Type: TypeSystem,
			Title: fmt.Sprintf("未读-%d", i), CreatedAt: fixedNow.Add(-time.Duration(50-i) * time.Minute)}
		if err := repo.Create(ctx, &n); err != nil {
			t.Fatal(err)
		}
	}

	// keep=20：总量 30 → 删 10 条最旧的已读，未读全保留
	if trimmed, err := repo.TrimOldestRead(ctx, userID, 20); err != nil || trimmed != 10 {
		t.Fatalf("应删 10 条最旧已读: %v %d", err, trimmed)
	}
	if total, _ := repo.Count(ctx, userID); total != 20 {
		t.Fatalf("修剪后应剩 20 条，got %d", total)
	}
	if unread, _ := repo.CountUnread(ctx, userID); unread != 20 {
		t.Fatalf("未读应一条不少，got %d", unread)
	}

	// keep=5：总量 20 但已读为 0 → 不删（GREATEST 的 LIMIT 只圈已读行）
	if trimmed, err := repo.TrimOldestRead(ctx, userID, 5); err != nil || trimmed != 0 {
		t.Fatalf("已读不足时不应删除未读: %v %d", err, trimmed)
	}
	if total, _ := repo.Count(ctx, userID); total != 20 {
		t.Fatalf("全是未读时总量应不变，got %d", total)
	}
}

// TestIntCleanupSQL 清理 SQL 的真实行为与幂等。
func TestIntCleanupSQL(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()
	userID := intUserID(t)
	repo := NewRepo(db)

	oldReadAt := fixedNow.Add(-91 * 24 * time.Hour)
	oldRead := Notification{ID: idgen.NewID(), UserID: userID, Type: TypeSystem, Title: "过期已读",
		CreatedAt: fixedNow.Add(-100 * 24 * time.Hour), ReadAt: &oldReadAt}
	freshReadAt := fixedNow.Add(-time.Hour)
	freshRead := Notification{ID: idgen.NewID(), UserID: userID, Type: TypeSystem, Title: "新已读",
		CreatedAt: fixedNow.Add(-time.Hour), ReadAt: &freshReadAt}
	oldUnread := Notification{ID: idgen.NewID(), UserID: userID, Type: TypeSystem, Title: "过期未读",
		CreatedAt: fixedNow.Add(-181 * 24 * time.Hour)}
	otherUser := Notification{ID: idgen.NewID(), UserID: intUserID(t), Type: TypeSystem, Title: "别人的过期已读",
		CreatedAt: fixedNow.Add(-200 * 24 * time.Hour), ReadAt: &oldReadAt}
	for _, n := range []Notification{oldRead, freshRead, oldUnread, otherUser} {
		if err := repo.Create(ctx, &n); err != nil {
			t.Fatal(err)
		}
	}

	// 删：已读超 90 天（oldRead、otherUser）与创建超 180 天（oldUnread）；
	// 清理是每日任务的跨用户口径，新已读（freshRead）不动
	if n, err := repo.Cleanup(ctx, fixedNow.Add(-90*24*time.Hour), fixedNow.Add(-180*24*time.Hour), fixedNow.Add(-31*24*time.Hour)); err != nil || n != 3 {
		t.Fatalf("应删 3 条: %v %d", err, n)
	}
	if row, _ := repo.GetByID(ctx, userID, freshRead.ID); row == nil {
		t.Fatal("已读未满 90 天不应被删")
	}
	if row, _ := repo.GetByID(ctx, userID, oldRead.ID); row != nil {
		t.Fatal("已读超 90 天应被删")
	}
	if row, _ := repo.GetByID(ctx, otherUser.UserID, otherUser.ID); row != nil {
		t.Fatal("其他用户的过期已读也应被删（每日清理跨用户）")
	}
	// 幂等：再跑一遍删 0 条
	if n, err := repo.Cleanup(ctx, fixedNow.Add(-90*24*time.Hour), fixedNow.Add(-180*24*time.Hour), fixedNow.Add(-31*24*time.Hour)); err != nil || n != 0 {
		t.Fatalf("重复清理应删 0 条: %v %d", err, n)
	}
}

// TestIntAPIFlow 接口全流程（真库）：发通知 → 列表 → 已读 → 全部已读 →
// 删除 → 清理，走真实迁移建出的表。
func TestIntAPIFlow(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)

	repo := NewRepo(db)
	svc := NewService(repo, nil, zerolog.Nop())
	svc.now = func() time.Time { return fixedNow }

	gin.SetMode(gin.TestMode)
	h := NewHandler(svc, stubVerifier{userID: userID}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) (int, map[string]any) {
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

	// 发两条：一条走服务方法（带 data），一条直插
	svc.Notify(context.Background(), userID, In{Type: TypeBudgetAlert, Title: "本月预算告警",
		Data: map[string]any{"budget_id": "b-1"}})
	extra := Notification{ID: idgen.NewID(), UserID: userID, Type: TypeSubagentReport,
		Title: "子任务完成", CreatedAt: fixedNow}
	if err := repo.Create(context.Background(), &extra); err != nil {
		t.Fatal(err)
	}

	// 列表
	code, env := do(http.MethodGet, "/api/v1/notifications", "")
	if code != http.StatusOK || env["data"].(map[string]any)["total"].(float64) != 2 {
		t.Fatalf("列表应 2 条，got %d：%v", code, env)
	}
	if env["data"].(map[string]any)["unread_count"].(float64) != 2 {
		t.Fatalf("unread_count 应是 2：%v", env)
	}

	// 标记已读 + 全部已读
	id := env["data"].(map[string]any)["list"].([]any)[0].(map[string]any)["id"].(string)
	if code, _ = do(http.MethodPatch, "/api/v1/notifications/"+id+"/read", ""); code != http.StatusOK {
		t.Fatalf("已读应 200，got %d", code)
	}
	if code, _ = do(http.MethodPost, "/api/v1/notifications/read-all", ""); code != http.StatusNoContent {
		t.Fatalf("全部已读应 204，got %d", code)
	}
	if n, _ := repo.CountUnread(context.Background(), userID); n != 0 {
		t.Fatalf("全部已读后未读应为 0，got %d", n)
	}

	// 删除 + 清理
	if code, _ = do(http.MethodDelete, "/api/v1/notifications/"+id, ""); code != http.StatusNoContent {
		t.Fatalf("删除应 204，got %d", code)
	}
	if code, _ = do(http.MethodPost, "/api/v1/notifications/clear", ""); code != http.StatusNoContent {
		t.Fatalf("清理应 204，got %d", code)
	}
	if total, _ := repo.Count(context.Background(), userID); total != 0 {
		t.Fatalf("清理后应剩 0 条，got %d", total)
	}
}

// 编译期确认 stubVerifier 的形状（handler 依赖保持一致）。
var _ authmw.TokenVerifier = stubVerifier{}

// TestIntInboxMigration 迁移 000043 的结构：三个收件箱列、两个索引（部分
// 索引口径）、resolution 枚举检查约束；000043 的 up/down 文件往返互逆。
func TestIntInboxMigration(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()

	// 三个列存在且类型正确
	type colInfo struct {
		DataType   string
		IsNullable string
	}
	for _, col := range []string{"archived_at", "resolved_at", "resolution"} {
		var info colInfo
		if err := db.WithContext(ctx).Raw(`SELECT data_type, is_nullable FROM information_schema.columns
			WHERE table_name = 'notifications' AND column_name = ?`, col).Scan(&info).Error; err != nil {
			t.Fatal(err)
		}
		if info.DataType == "" {
			t.Fatalf("列 %s 应存在", col)
		}
		if info.IsNullable != "YES" {
			t.Fatalf("列 %s 应可空", col)
		}
		if col != "resolution" && info.DataType != "timestamp with time zone" {
			t.Fatalf("列 %s 应是 timestamptz，got %s", col, info.DataType)
		}
		if col == "resolution" && info.DataType != "text" {
			t.Fatalf("resolution 应是 text，got %s", info.DataType)
		}
	}

	// 两个索引存在；类型索引是部分索引（WHERE archived_at IS NULL）
	for _, name := range []string{"idx_notifications_user_archived_created", "idx_notifications_user_type_resolved"} {
		var exists int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_indexes
			WHERE tablename = 'notifications' AND indexname = ?`, name).Scan(&exists).Error; err != nil {
			t.Fatal(err)
		}
		if exists != 1 {
			t.Fatalf("索引 %s 应存在", name)
		}
	}
	var indexdef string
	if err := db.WithContext(ctx).Raw(`SELECT indexdef FROM pg_indexes WHERE indexname = 'idx_notifications_user_type_resolved'`).
		Scan(&indexdef).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(indexdef, "WHERE (archived_at IS NULL)") && !strings.Contains(indexdef, "WHERE archived_at IS NULL") {
		t.Fatalf("类型索引应是部分索引：%s", indexdef)
	}

	// resolution 枚举检查约束存在且兜底生效
	var badCount int64
	if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.table_constraints
		WHERE table_name = 'notifications' AND constraint_name = 'ck_notifications_resolution'`).Scan(&badCount).Error; err != nil {
		t.Fatal(err)
	}
	if badCount != 1 {
		t.Fatal("ck_notifications_resolution 应存在")
	}
	uid := intUserID(t)
	bad := Notification{ID: idgen.NewID(), UserID: uid, Type: TypeSystem, Title: "脏数据",
		Resolution: strPtr("whatever")}
	if err := db.WithContext(ctx).Create(&bad).Error; err == nil {
		t.Fatal("非法 resolution 应被 CHECK 拒绝")
	}

	// up/down 文件往返在事务里执行并回滚：物理回放会把真实 schema 的收件箱
	// 列抹掉（golang-migrate 认版本簿记不会重放），事务回滚既验证 up/down
	// 互逆又保住真实 schema
	downSQL, err := os.ReadFile("../../../migrations/000043_notifications_inbox.down.sql")
	if err != nil {
		t.Fatalf("读取 000043 down 失败: %v", err)
	}
	upSQL, err := os.ReadFile("../../../migrations/000043_notifications_inbox.up.sql")
	if err != nil {
		t.Fatalf("读取 000043 up 失败: %v", err)
	}
	execFile := func(tx *gorm.DB, stmts []byte, label string) {
		t.Helper()
		for _, raw := range strings.Split(string(stmts), ";") {
			stmt := strings.TrimSpace(raw)
			if stmt == "" || stripSQLComments(stmt) == "" {
				continue
			}
			if err := tx.Exec(stmt).Error; err != nil {
				t.Fatalf("%s 语句执行失败: %v | %s", label, err, stmt)
			}
		}
	}
	columnGone := func(tx *gorm.DB) bool {
		t.Helper()
		var n int64
		if err := tx.Raw(`SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'notifications' AND column_name = 'archived_at'`).Scan(&n).Error; err != nil {
			return true
		}
		return n == 0
	}
	tx := db.WithContext(ctx).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	execFile(tx, downSQL, "down")
	if !columnGone(tx) {
		tx.Rollback()
		t.Fatal("事务内执行 000043 的 down 后 archived_at 列应消失")
	}
	execFile(tx, upSQL, "up")
	if columnGone(tx) {
		tx.Rollback()
		t.Fatal("事务内执行 000043 的 up 后 archived_at 列应恢复")
	}
	var idx int64
	if err := tx.Raw(`SELECT count(*) FROM pg_indexes
		WHERE tablename = 'notifications' AND indexname = 'idx_notifications_user_archived_created'`).
		Scan(&idx).Error; err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if idx != 1 {
		tx.Rollback()
		t.Fatal("up 重放后收件箱索引应恢复")
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("回滚 000043 往返事务失败: %v", err)
	}
}

// TestIntInboxRepoSQL 收件箱查询在真库上的行为：置顶排序、部分索引口径、
// FILTER 计数、批量归档的 NOT 条件与收口幂等。
func TestIntInboxRepoSQL(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()
	uid := intUserID(t)
	repo := NewRepo(db)

	mk := func(typ string, title string, createdAfter time.Duration) *Notification {
		n := &Notification{ID: idgen.NewID(), UserID: uid, Type: typ, Title: title,
			CreatedAt: fixedNow.Add(createdAfter)}
		if err := repo.Create(ctx, n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	oldReminder := mk(TypeReminderDue, "旧提醒", -3*time.Hour)
	oldSystem := mk(TypeSystem, "旧系统", -4*time.Hour)
	newAuto := mk(TypeAutomationFinished, "新自动化", -1*time.Hour)
	newConfirm := mk(TypeConfirmRequired, "新确认", -2*time.Hour)
	other := mk(TypeSystem, "别人的", -time.Minute)
	if err := db.WithContext(ctx).Model(&Notification{}).Where("id = ?", other.ID).
		Update("user_id", intUserID(t)).Error; err != nil {
		t.Fatal(err)
	}

	// 置顶排序：未处理的确认与提醒在前（组内 created_at 倒序），其余倒序
	rows, total, err := repo.ListInbox(ctx, uid, InboxFilter{}, 0, 20)
	if err != nil || total != 4 {
		t.Fatalf("列表应 4 条: %v %d", err, total)
	}
	wantOrder := []string{newConfirm.ID, oldReminder.ID, newAuto.ID, oldSystem.ID}
	for i, want := range wantOrder {
		if rows[i].ID != want {
			t.Fatalf("第 %d 项应是 %s，得到 %s（%v）", i, want, rows[i].ID, rows)
		}
	}

	// kind=notice 用 NOT IN 只圈未登记类型
	rows, total, err = repo.ListInbox(ctx, uid, InboxFilter{Kind: KindNotice}, 0, 20)
	if err != nil || total != 1 || rows[0].ID != oldSystem.ID {
		t.Fatalf("notice 应只含 system: %v %d %v", err, total, rows)
	}
	// state=open 与 state=resolved
	rows, _, _ = repo.ListInbox(ctx, uid, InboxFilter{State: InboxStateOpen}, 0, 20)
	if len(rows) != 4 {
		t.Fatalf("open 应 4 条: %d", len(rows))
	}
	if _, err := repo.Resolve(ctx, uid, newAuto.ID, fixedNow, ResolutionDone); err != nil {
		t.Fatal(err)
	}
	rows, _, _ = repo.ListInbox(ctx, uid, InboxFilter{State: InboxStateResolved}, 0, 20)
	if len(rows) != 1 || rows[0].ID != newAuto.ID {
		t.Fatalf("resolved 应 1 条: %v", rows)
	}

	// FILTER 计数：未归档行按 type 分组
	counts, err := repo.CountUnarchivedByType(ctx, uid)
	if err != nil {
		t.Fatalf("计数失败: %v", err)
	}
	byType := map[string]TypeCount{}
	for _, c := range counts {
		byType[c.Type] = c
	}
	if c := byType[TypeReminderDue]; c.Total != 1 || c.Unread != 1 || c.Open != 1 {
		t.Fatalf("reminder 计数不对: %+v", c)
	}
	if c := byType[TypeAutomationFinished]; c.Total != 1 || c.Open != 0 {
		t.Fatalf("已收口的 automation 计数不对: %+v", c)
	}
	if _, ok := byType[TypeSystem]; ok {
		// system 有一条在 uid 下（oldSystem）
		if c := byType[TypeSystem]; c.Total != 1 {
			t.Fatalf("system 计数不对: %+v", c)
		}
	}

	// 收口幂等：第二次 Resolve 不覆盖
	if ok, err := repo.Resolve(ctx, uid, newAuto.ID, fixedNow.Add(time.Minute), ResolutionDismissed); err != nil || ok {
		t.Fatalf("重复收口应 0 行: %v %v", ok, err)
	}
	row, _ := repo.GetByID(ctx, uid, newAuto.ID)
	if *row.Resolution != ResolutionDone {
		t.Fatalf("首次结论不得被覆盖: %v", *row.Resolution)
	}

	// 批量归档：未处理的确认与提醒被 NOT 条件挡住；可归档的是已收口的
	// newAuto 与无动作的 oldSystem（notice 类）
	n, err := repo.ArchiveAll(ctx, uid, InboxFilter{}, fixedNow)
	if err != nil || n != 2 {
		t.Fatalf("批量归档应收 2 条: %d %v", n, err)
	}
	for _, id := range []string{newConfirm.ID, oldReminder.ID} {
		r, _ := repo.GetByID(ctx, uid, id)
		if r.ArchivedAt != nil {
			t.Fatalf("未处理的 %s 不得被批量归档", id)
		}
	}
	// restore 后再全量归档一次仍是 1（幂等）
	if _, err := repo.Restore(ctx, uid, newAuto.ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := repo.ArchiveAll(ctx, uid, InboxFilter{}, fixedNow); n != 1 {
		t.Fatalf("重复批量归档应幂等: %d", n)
	}

	// 清理口径：归档超 30 天删除（刚归档的行先回填成 32 天前，严格大于阈值）
	if err := db.WithContext(ctx).Model(&Notification{}).Where("id = ?", newAuto.ID).
		Update("archived_at", fixedNow.Add(-32*24*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Cleanup(ctx, fixedNow.Add(-91*24*time.Hour), fixedNow.Add(-181*24*time.Hour),
		fixedNow.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r, _ := repo.GetByID(ctx, uid, newAuto.ID); r != nil {
		t.Fatal("归档超 30 天的应被清理")
	}
	if r, _ := repo.GetByID(ctx, uid, oldSystem.ID); r == nil {
		t.Fatal("未归档的行不受归档清理影响")
	}
}

// TestIntInboxAPIFlow 收件箱接口全流程（真库）：列表分类与置顶 → summary →
// 动作分发（提醒 complete，假网关）→ 已读 → 归档 → 移回 → archive-all →
// 待确认未接线的 409/13905 与越权 404。
func TestIntInboxAPIFlow(t *testing.T) {
	db := setupInt(t)
	uid := intUserID(t)
	repo := NewRepo(db)
	svc := NewService(repo, nil, zerolog.Nop())
	// 时间源每次前进一分钟：两条通知的创建时间可比较（置顶排序才有确定序）
	tick := 0
	svc.now = func() time.Time {
		tick++
		return fixedNow.Add(time.Duration(tick) * time.Minute)
	}
	rem := &fakeReminders{}
	svc.SetReminderGateway(rem)

	gin.SetMode(gin.TestMode)
	h := NewHandler(svc, stubVerifier{userID: uid}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) (int, map[string]any) {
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

	// 两条：提醒（带 task_id，更早）+ 预算告警（更晚）
	reminder, err := svc.Notify(context.Background(), uid, In{Type: TypeReminderDue,
		Title: "交报告", Data: map[string]any{"task_id": "t-int-1"}})
	if err != nil {
		t.Fatal(err)
	}
	budget, err := svc.Notify(context.Background(), uid, In{Type: TypeBudgetAlert, Title: "预算"})
	if err != nil {
		t.Fatal(err)
	}

	// 列表：提醒置顶，kind/actions 齐全
	code, env := do(http.MethodGet, "/api/v1/inbox", "")
	if code != http.StatusOK {
		t.Fatalf("列表应 200，got %d: %v", code, env)
	}
	list := env["data"].(map[string]any)["list"].([]any)
	if len(list) != 2 {
		t.Fatalf("应有 2 条: %v", list)
	}
	first := list[0].(map[string]any)
	if first["id"] != reminder.ID || first["kind"] != "reminder" || first["state"] != "open" {
		t.Fatalf("提醒应置顶且带分类状态: %v", first)
	}
	if acts := first["actions"].([]any); len(acts) != 2 || acts[0] != "complete" || acts[1] != "snooze" {
		t.Fatalf("提醒动作清单不对: %v", acts)
	}
	// kind=notice 只含预算告警
	code, env = do(http.MethodGet, "/api/v1/inbox?kind=notice", "")
	if code != http.StatusOK || env["data"].(map[string]any)["total"].(float64) != 1 {
		t.Fatalf("kind=notice 应 1 条: %d %v", code, env)
	}

	// summary
	_, env = do(http.MethodGet, "/api/v1/inbox/summary", "")
	sum := env["data"].(map[string]any)
	if sum["unread"].(float64) != 2 || sum["open_total"].(float64) != 2 ||
		sum["open_reminders"].(float64) != 1 || sum["open_confirms"].(float64) != 0 {
		t.Fatalf("summary 口径不对: %v", sum)
	}
	if sum["by_kind"].(map[string]any)["reminder"].(float64) != 1 ||
		sum["by_kind"].(map[string]any)["notice"].(float64) != 1 {
		t.Fatalf("by_kind 不对: %v", sum["by_kind"])
	}

	// 动作：complete 经假网关完成待办并收口
	code, env = do(http.MethodPost, "/api/v1/inbox/"+reminder.ID+"/act", `{"action":"complete"}`)
	if code != http.StatusOK {
		t.Fatalf("act 应 200，got %d: %v", code, env)
	}
	item := env["data"].(map[string]any)
	if item["state"] != "resolved" || item["resolution"] != "done" {
		t.Fatalf("complete 后应 resolved/done: %v", item)
	}
	if len(rem.completed) != 1 || rem.completed[0] != "t-int-1" {
		t.Fatalf("待办网关应被调到: %+v", rem.completed)
	}
	// 重复动作 409/13903
	code, env = do(http.MethodPost, "/api/v1/inbox/"+reminder.ID+"/act", `{"action":"snooze"}`)
	if code != http.StatusConflict || env["code"].(float64) != 13903 {
		t.Fatalf("重复动作应 409/13903: %d %v", code, env)
	}

	// archive-all：预算告警（notice，无后续动作）与已收口的提醒都归档；
	// 未处理的待确认（confirm）不会被归档
	code, env = do(http.MethodPost, "/api/v1/inbox/archive-all", "")
	if code != http.StatusOK || env["data"].(map[string]any)["archived_count"].(float64) != 2 {
		t.Fatalf("archive-all 应归档 2 条: %d %v", code, env)
	}
	// 归档的项在 archived 视图可见，restore 后回来
	code, env = do(http.MethodGet, "/api/v1/inbox?state=archived", "")
	if code != http.StatusOK || env["data"].(map[string]any)["total"].(float64) != 2 {
		t.Fatalf("archived 视图应 2 条: %d %v", code, env)
	}
	code, env = do(http.MethodPost, "/api/v1/inbox/"+budget.ID+"/restore", "")
	if code != http.StatusOK || env["data"].(map[string]any)["state"] != "open" {
		t.Fatalf("restore 后应回 open: %d %v", code, env)
	}
	// open 视图：restore 回来的预算告警在收件箱里
	code, env = do(http.MethodGet, "/api/v1/inbox?state=open", "")
	gotList := env["data"].(map[string]any)["list"].([]any)
	if code != http.StatusOK || len(gotList) != 1 || gotList[0].(map[string]any)["id"] != budget.ID {
		t.Fatalf("open 视图应只剩 restore 回来的预算告警: %d %v", code, env)
	}

	// 未接线的待确认：409/13905 提示回对话
	confirm, err := svc.Notify(context.Background(), uid, In{Type: TypeConfirmRequired,
		Title: "删除文件", Data: map[string]any{"conversation_id": "c-9", "call_id": "k-9"}})
	if err != nil {
		t.Fatal(err)
	}
	code, env = do(http.MethodPost, "/api/v1/inbox/"+confirm.ID+"/act", `{"action":"approve"}`)
	if code != http.StatusConflict || env["code"].(float64) != 13905 {
		t.Fatalf("未接线应 409/13905: %d %v", code, env)
	}
	// 未处理的待确认是「该办的事」，archive-all 不得把它藏起来
	code, env = do(http.MethodPost, "/api/v1/inbox/archive-all", "")
	if code != http.StatusOK || env["data"].(map[string]any)["archived_count"].(float64) != 1 {
		t.Fatalf("archive-all 只应归档 restore 回来的预算告警: %d %v", code, env)
	}
	if row, err := repo.GetByID(context.Background(), uid, confirm.ID); err != nil || row == nil || row.ArchivedAt != nil {
		t.Fatalf("未处理的待确认应留在收件箱: %+v %v", row, err)
	}

	// 别人的通知取不到也动不了（404）
	other := intUserID(t)
	h2 := NewHandler(svc, stubVerifier{userID: other}, zerolog.Nop())
	r2 := gin.New()
	if err := h2.Mount(r2.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+confirm.ID+"/archive", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	r2.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("别人的通知应 404，got %d", w.Code)
	}
}
