package accountdata

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/passwordx"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试（数据自主权，真实清理表端到端）：真实 auth 服务（校验/标记/
// 硬删）+ 真实 chat 清理器 + 真实进度表，跑完注销的两段清理全流程——
// 第一遍用户行保留、终局复查清迟到写入、硬删用户行、进度行删除。
// 需要 AGENTMATE_TEST_PG_DSN。
func intUserFlowDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过注销全流程集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

// TestIntUserFlowTwoPhasePurge（P1-1e）：注销 → 第一遍（用户行仍在、
// deleted_at 已置）→ 到点重投 → 终局复查清掉迟到的会话写入 → 用户行硬删
// → 进度行删除。
func TestIntUserFlowTwoPhasePurge(t *testing.T) {
	db := intUserFlowDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	runTag := time.Now().Format("150405.000000000")
	uid := idgen.NewID()

	// 真实 auth 服务与真实 chat 清理器（registry 的同款装配形状）
	authMod := auth.New(auth.Deps{DB: db, Logger: zerolog.Nop()})
	verifier := authMod.AccountData()
	chatSvc := chat.NewService(chat.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, nil, zerolog.Nop(), nil)

	repo := NewRepo(db)
	svc := NewService(repo, verifier, nil, nil, zerolog.Nop())
	svc.SetPurgers([]NamedPurger{
		{Name: "chat", Impl: chatSvc},
		{Name: "auth", Impl: verifier},
	})
	svc.SetUserHardDeleter(verifier)

	// 用户（真实密码哈希，走真实校验路径）
	hash, err := passwordx.Hash("right-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO users (id, email, password_hash, nickname, role, status, preferences, created_at, updated_at)
		VALUES (?, ?, ?, 'n', 'user', 'active', '{}', now(), now())`,
		uid, "flow-"+runTag+"@example.com", hash).Error; err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	// 一个会话与一条消息（第一遍清理的对象）
	conv := &chat.Conversation{ID: idgen.NewID(), UserID: uid, AgentID: idgen.NewID(),
		Title: "flow", CreatedAt: now, UpdatedAt: now}
	chatRepo := chat.NewRepo(db)
	if err := chatRepo.CreateConversation(ctx, conv); err != nil {
		t.Fatalf("建会话失败: %v", err)
	}

	// 注销（真实校验 + 真实标记；mq 未接线只影响投递，不影响进度表）
	if err := svc.DeleteAccount(ctx, uid, "right-password"); err != nil {
		t.Fatalf("注销不应失败: %v", err)
	}
	// 注销即已标记：登录态被 15201 拦截的依据（deleted_at 已置）
	marked, exists, err := verifier.DeletionState(ctx, uid)
	if err != nil || !marked || !exists {
		t.Fatalf("注销标记应已生效: marked=%v exists=%v err=%v", marked, exists, err)
	}

	// 第一遍：越过收尾窗口后投递
	row, err := repo.Get(ctx, uid)
	if err != nil || row == nil {
		t.Fatalf("进度行应存在: %v", err)
	}
	if err := db.Exec(`UPDATE account_purges SET updated_at = now() - interval '3 minutes' WHERE user_id = ?`, uid).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.HandlePurgeDelivery(ctx, mustBody(uid)); err != nil {
		t.Fatalf("第一遍清理不应失败: %v", err)
	}
	// 用户行仍在（第一遍的 auth 清理不清用户行）、deleted_at 已置；会话已清
	var alive int64
	if err := db.Raw(`SELECT count(*) FROM users WHERE id = ?`, uid).Scan(&alive).Error; err != nil {
		t.Fatal(err)
	}
	if alive != 1 {
		t.Fatal("第一遍之后用户行应保留（硬删属于终局复查后的单独一步）")
	}
	markedAgain, _, _ := verifier.DeletionState(ctx, uid)
	if !markedAgain {
		t.Fatal("第一遍之后注销标记应仍在")
	}
	row, _ = repo.Get(ctx, uid)
	if row == nil || row.State != purgeStateSettling {
		t.Fatalf("第一遍后应进入 settling，got %+v", row)
	}
	var convCount int64
	if err := db.Raw(`SELECT count(*) FROM conversations WHERE user_id = ?`, uid).Scan(&convCount).Error; err != nil {
		t.Fatal(err)
	}
	if convCount != 0 {
		t.Fatalf("第一遍应清掉会话，残留 %d", convCount)
	}

	// 迟到写入：第一遍之后才落库的会话（模拟停止前的收尾写入）
	late := &chat.Conversation{ID: idgen.NewID(), UserID: uid, AgentID: idgen.NewID(),
		Title: "late-write", CreatedAt: now, UpdatedAt: now}
	if err := chatRepo.CreateConversation(ctx, late); err != nil {
		t.Fatal(err)
	}

	// 到点前：ACK，不跑终局复查（迟到写入还在）
	start := now.Add(-2 * time.Minute)
	if err := db.Exec(`UPDATE account_purges SET run_started_at = ? WHERE user_id = ?`, start, uid).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.HandlePurgeDelivery(ctx, mustBody(uid)); err != nil {
		t.Fatalf("settling 未到点应安全 ACK: %v", err)
	}
	if err := db.Raw(`SELECT count(*) FROM conversations WHERE id = ?`, late.ID).Scan(&convCount).Error; err != nil {
		t.Fatal(err)
	}
	if convCount != 1 {
		t.Fatal("settling 未到点不应跑终局复查")
	}

	// 到点：终局复查清迟到写入 → 硬删用户行 → 删进度行
	if err := db.Exec(`UPDATE account_purges SET run_started_at = now() - interval '12 minutes' WHERE user_id = ?`, uid).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.HandlePurgeDelivery(ctx, mustBody(uid)); err != nil {
		t.Fatalf("终局复查不应失败: %v", err)
	}
	if err := db.Raw(`SELECT count(*) FROM conversations WHERE id = ?`, late.ID).Scan(&convCount).Error; err != nil {
		t.Fatal(err)
	}
	if convCount != 0 {
		t.Fatalf("终局复查应清掉迟到的会话写入，残留 %d", convCount)
	}
	if err := db.Raw(`SELECT count(*) FROM users WHERE id = ?`, uid).Scan(&alive).Error; err != nil {
		t.Fatal(err)
	}
	if alive != 0 {
		t.Fatal("终局复查后用户行应被硬删")
	}
	if row, _ = repo.Get(ctx, uid); row != nil {
		t.Fatal("完成后进度行应被删除")
	}
}

// mustBody 组装清理消息体。
func mustBody(uid string) []byte {
	return []byte(`{"version":1,"user_id":"` + uid + `"}`)
}
