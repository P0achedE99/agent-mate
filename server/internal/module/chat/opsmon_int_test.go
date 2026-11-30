package chat

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// opsmon_int_test.go：运行监控「最近失败」查询（手写 SQL）的门控真库用例。
// 查询是跨用户的全局视角，共享测试库里其他用例留下的失败消息会混进断言，
// 所以在同一实例里开一个一次性库、全量迁移后独立验证。AGENTMATE_TEST_PG_DSN
// 未设置时跳过：
//
//	AGENTMATE_TEST_PG_DSN='postgres://...@127.0.0.1:5433/agentmate_test_chat?sslmode=disable' \
//	  go test ./internal/module/chat -run IntegrationOpsmon

// newOpsmonIntDB 在 DSN 指向的实例里建一次性库并完成全量迁移。
func newOpsmonIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过运行监控集成测试")
	}
	shared, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库实例失败: %v", err)
	}
	// 库名带进程号：固定常量名会让同一实例上的两次并发运行互相 DROP 对方
	// 正在用的库；进程内只有本测试用这一个库，进程号即天然互斥后缀。
	scratchDB := fmt.Sprintf("agentmate_chat_opsmon_scratch_%d", os.Getpid())
	if err := shared.Exec(`DROP DATABASE IF EXISTS ` + scratchDB).Error; err != nil {
		t.Fatalf("清理一次性库失败: %v", err)
	}
	if err := shared.Exec(`CREATE DATABASE ` + scratchDB).Error; err != nil {
		t.Fatalf("创建一次性库失败: %v", err)
	}
	t.Cleanup(func() {
		// 先断开残留后端再删库（连接已关但后端尚未退出时会删不动）
		_ = shared.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
			WHERE datname = ? AND pid <> pg_backend_pid()`, scratchDB).Error
		_ = shared.Exec(`DROP DATABASE IF EXISTS ` + scratchDB).Error
		sharedDB, _ := shared.DB()
		_ = sharedDB.Close()
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("测试 DSN 无法解析: %v", err)
	}
	u.Path = "/" + scratchDB
	db, err := gorm.Open(postgres.Open(u.String()), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接一次性库失败: %v", err)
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

// intOpsmonMsg 插入一条指定角色 / 来源 / 状态 / 时间的消息。
func intOpsmonMsg(t *testing.T, ctx context.Context, repo *Repo, conversationID, userID, role, origin, status string, createdAt time.Time, errMsg *string) string {
	t.Helper()
	m := Message{
		ID:             idgen.NewID(),
		ConversationID: conversationID,
		UserID:         userID,
		Role:           role,
		Origin:         origin,
		Status:         status,
		Content:        "运行监控用例",
		CreatedAt:      createdAt,
	}
	if errMsg != nil {
		m.ErrorMessage = errMsg
	}
	if err := repo.InsertMessage(ctx, &m); err != nil {
		t.Fatalf("插入消息失败: %v", err)
	}
	return m.ID
}

// TestIntegrationOpsmonRecentFailures 最近失败查询的完整语义：只报失败的
// 对话生成消息（用户停止、提醒、任务、系统来源、成功、在途都不算）、按
// 时间倒序、跨用户聚合、limit 与 since（含端）生效、错误信息截到 300 字符。
func TestIntegrationOpsmonRecentFailures(t *testing.T) {
	db := newOpsmonIntDB(t)
	ctx := context.Background()
	repo := NewRepo(db)

	userA, userB := idgen.NewID(), idgen.NewID()
	convA, convB := idgen.NewID(), idgen.NewID()

	// 时间口径：base = now − 1h，at(min) = base 之后 min 分钟（min 为负即
	// base 之前）。since = base − 1min：应命中的行取正偏移（窗口内），
	// 「更早的失败」取负偏移（窗口之前），其余不命中的行都在窗口内且不与
	// 命中行同刻。
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	at := func(min int) time.Time { return base.Add(time.Duration(min) * time.Minute) }
	msg := func(s string) *string { return &s }

	longMsg := strings.Repeat("错", 500)
	// 应命中的两行：userB 超长错误（最新，at(30)）、userA 常规失败（更早，
	// at(10)）——跨用户聚合
	wantNew := intOpsmonMsg(t, ctx, repo, convB, userB, RoleAssistant, OriginChat, StatusFailed, at(30), &longMsg)
	wantOld := intOpsmonMsg(t, ctx, repo, convA, userA, RoleAssistant, OriginChat, StatusFailed, at(10), msg("上游超时"))
	// 不应命中的行：更早的失败（since 之外）、用户主动停止、非对话来源、
	// 成功与在途、用户角色
	intOpsmonMsg(t, ctx, repo, convA, userA, RoleAssistant, OriginChat, StatusFailed, at(-30), msg("更早的失败"))
	intOpsmonMsg(t, ctx, repo, convA, userA, RoleAssistant, OriginChat, StatusStopped, at(20), nil)
	intOpsmonMsg(t, ctx, repo, convA, userA, RoleAssistant, OriginReminder, StatusFailed, at(25), msg("提醒插入的消息"))
	intOpsmonMsg(t, ctx, repo, convA, userA, RoleAssistant, OriginTask, StatusFailed, at(35), msg("任务事件消息"))
	intOpsmonMsg(t, ctx, repo, convA, userA, RoleAssistant, OriginAutomation, StatusFailed, at(45), msg("自动化结果消息"))
	intOpsmonMsg(t, ctx, repo, convA, userA, RoleAssistant, OriginChat, StatusCompleted, at(15), nil)
	intOpsmonMsg(t, ctx, repo, convA, userA, RoleAssistant, OriginChat, StatusGenerating, at(5), nil)
	intOpsmonMsg(t, ctx, repo, convA, userA, RoleUser, OriginChat, StatusFailed, at(50), msg("用户角色消息"))

	// ---- 全窗口：只含失败的对话生成消息，倒序，跨用户 ----
	rows, err := repo.RecentFailureRows(ctx, base.Add(-time.Minute), 10)
	if err != nil {
		t.Fatalf("查询最近失败失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应只返回 2 条失败行，得到 %d: %+v", len(rows), rows)
	}
	if rows[0].ID != wantNew || rows[1].ID != wantOld {
		t.Fatalf("应按失败时间倒序: %s, %s", rows[0].ID, rows[1].ID)
	}
	if rows[0].UserID != userB || rows[1].UserID != userA {
		t.Fatalf("归属用户映射不对: %+v", rows)
	}
	if !rows[0].FailedAt.Equal(at(30)) || !rows[1].FailedAt.Equal(at(10)) {
		t.Fatalf("failed_at 应取 created_at: %v, %v", rows[0].FailedAt, rows[1].FailedAt)
	}

	// ---- since 过滤（含端）：只留 since 之后的 ----
	rows, err = repo.RecentFailureRows(ctx, at(10), 10)
	if err != nil {
		t.Fatalf("按 since 查询失败: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != wantNew || rows[1].ID != wantOld {
		t.Fatalf("since 含端应保留恰好落在 since 上的那行: %+v", rows)
	}
	rows, err = repo.RecentFailureRows(ctx, at(10).Add(time.Second), 10)
	if err != nil {
		t.Fatalf("按 since 查询失败: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != wantNew {
		t.Fatalf("since 之后应只剩最新的 1 条: %+v", rows)
	}

	// ---- limit 生效 ----
	rows, err = repo.RecentFailureRows(ctx, base.Add(-time.Minute), 1)
	if err != nil {
		t.Fatalf("按 limit 查询失败: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != wantNew {
		t.Fatalf("limit=1 应截到最新 1 条: %+v", rows)
	}

	// ---- service 层：形状、类别文案与 300 字符截断 ----
	svc := &Service{st: repo, log: zerolog.Nop(), actives: newActiveRegistry()}
	got, err := svc.RecentFailures(ctx, base.Add(-time.Minute), 10)
	if err != nil {
		t.Fatalf("service 查询失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("service 应返回 2 条，得到 %d", len(got))
	}
	first := got[0]
	if first.Source != opsmon.SourceChatMessage || first.Kind != "对话生成" {
		t.Fatalf("来源与类别不对: %+v", first)
	}
	if first.ID != wantNew || first.UserID != userB || !first.FailedAt.Equal(at(30)) {
		t.Fatalf("主键 / 归属 / 失败时间映射不对: %+v", first)
	}
	if utf8.RuneCountInString(first.ErrorMessage) != 300 {
		t.Fatalf("错误信息应按字符截到 300，得到 %d", utf8.RuneCountInString(first.ErrorMessage))
	}
}
