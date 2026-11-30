// 集成测试：需要真实 PostgreSQL（含 pgvector，跑全量迁移到最新），
// 验证 000026 迁移的表结构、唯一约束、部分唯一索引与事务内先撤销再插入。
// 设置 AGENTMATE_TEST_PG_DSN 才会执行，否则跳过。数据库用专用测试库
// agentmate_test_share（不连开发库），例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:15433/agentmate_test_share?sslmode=disable' \
//	  go test ./internal/module/share -run Int
//
// 不连 Redis（限流的 Redis 脚本与登录接口同款，靠联调验证）。
package share

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// intOnce 保证迁移只跑一遍；intMu 串行化集成用例（共享一个库）。
var (
	intOnce sync.Once
	intDB   *sql.DB
	intGorm *gorm.DB
	intErr  error
	intMu   sync.Mutex
)

func setupInt(t *testing.T) {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过分享集成测试")
	}
	intMu.Lock()
	defer intMu.Unlock()
	intOnce.Do(func() {
		gdb, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
		if err != nil {
			intErr = fmt.Errorf("连接测试库失败: %w", err)
			return
		}
		sqlDB, err := gdb.DB()
		if err != nil {
			intErr = err
			return
		}
		if err := migrations.Up(sqlDB); err != nil {
			intErr = fmt.Errorf("迁移失败: %w", err)
			return
		}
		intDB = sqlDB
		intGorm = gdb
	})
	if intErr != nil {
		t.Fatalf("集成装置初始化失败: %v", intErr)
	}
}

// intGORM 返回集成库的 GORM 连接（Repo 用）。
func intGORM(t *testing.T) *gorm.DB {
	t.Helper()
	setupInt(t)
	return intGorm
}

// intShare 是插入测试数据的最小行。
func intShare(conversationID, tokenHash string, active bool) Share {
	now := time.Now().UTC()
	row := Share{
		ID:             idgen.NewID(),
		ConversationID: conversationID,
		UserID:         idgen.NewID(),
		TokenHash:      tokenHash,
		CreatedAt:      now,
	}
	if !active {
		t := now.Add(-time.Minute)
		row.RevokedAt = &t
	}
	return row
}

// ptrShare 值转指针（repo 入参是 *Share）。
func ptrShare(s Share) *Share { return &s }

// TestIntMigrationShape 建表与三个索引（唯一 token_hash、部分唯一索引、user_id）
// 与 000067 的快照两列（snapshot JSONB、snapshot_at TIMESTAMPTZ）。
func TestIntMigrationShape(t *testing.T) {
	setupInt(t)
	var exists bool
	if err := intDB.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM pg_tables WHERE schemaname = 'public' AND tablename = 'conversation_shares')`).
		Scan(&exists); err != nil || !exists {
		t.Fatalf("conversation_shares 表应存在: %v", err)
	}
	// token_hash 唯一索引
	var n int
	if err := intDB.QueryRow(
		`SELECT COUNT(*) FROM pg_indexes WHERE tablename = 'conversation_shares' AND indexname = 'idx_conversation_shares_token_hash'`).
		Scan(&n); err != nil || n != 1 {
		t.Fatalf("token_hash 唯一索引缺失: %v", err)
	}
	// 部分唯一索引（conversation_id WHERE revoked_at IS NULL）
	if err := intDB.QueryRow(
		`SELECT COUNT(*) FROM pg_indexes WHERE tablename = 'conversation_shares' AND indexname = 'idx_conversation_shares_conversation_active'`).
		Scan(&n); err != nil || n != 1 {
		t.Fatalf("部分唯一索引缺失: %v", err)
	}
	// user_id 普通索引
	if err := intDB.QueryRow(
		`SELECT COUNT(*) FROM pg_indexes WHERE tablename = 'conversation_shares' AND indexname = 'idx_conversation_shares_user'`).
		Scan(&n); err != nil || n != 1 {
		t.Fatalf("user_id 索引缺失: %v", err)
	}
	// 000067：快照列（可空 JSONB）与固化时刻（可空 TIMESTAMPTZ）
	for _, col := range []struct{ name, typ string }{
		{"snapshot", "jsonb"},
		{"snapshot_at", "timestamp with time zone"},
	} {
		var typ string
		if err := intDB.QueryRow(
			`SELECT data_type FROM information_schema.columns
			 WHERE table_schema = 'public' AND table_name = 'conversation_shares' AND column_name = $1`, col.name).
			Scan(&typ); err != nil {
			t.Fatalf("列 %s 应存在: %v", col.name, err)
		}
		if typ != col.typ {
			t.Fatalf("列 %s 类型应为 %s，实际 %s", col.name, col.typ, typ)
		}
	}
}

// TestIntSnapshotLifecycle 快照列在真实库上的写入与清空：FillSnapshot 只补
// 没有快照的行（条件 snapshot IS NULL，二次补写不覆盖）；撤销顺带清空快照。
func TestIntSnapshotLifecycle(t *testing.T) {
	gdb := intGORM(t)
	repo := NewRepo(gdb)
	ctx := context.Background()

	conv := idgen.NewID()
	row := intShare(conv, fmt.Sprintf("%064x", time.Now().UnixNano()+30), true)
	if err := repo.CreateWithRevoke(ctx, ptrShare(row)); err != nil {
		t.Fatalf("插入分享行失败: %v", err)
	}
	// 存量形状：插入时没有快照
	var snapJSON []byte
	if err := intDB.QueryRow(`SELECT snapshot FROM conversation_shares WHERE id = $1`, row.ID).Scan(&snapJSON); err != nil {
		t.Fatal(err)
	}
	if snapJSON != nil {
		t.Fatalf("新插入的行快照应为 NULL")
	}

	first := &SnapshotContent{Title: "第一次固化", Messages: []SharedMessage{}}
	at := time.Now().UTC().Add(-time.Minute)
	affected, err := repo.FillSnapshot(ctx, row.ID, first, at)
	if err != nil || affected != 1 {
		t.Fatalf("补写快照应命中 1 行: %d %v", affected, err)
	}
	var got SnapshotContent
	var gotAt sql.NullTime
	if err := intDB.QueryRow(`SELECT snapshot, snapshot_at FROM conversation_shares WHERE id = $1`, row.ID).Scan(&snapJSON, &gotAt); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(snapJSON, &got); err != nil {
		t.Fatalf("快照应可反序列化: %v (%s)", err, snapJSON)
	}
	if got.Title != first.Title || !gotAt.Valid {
		t.Fatalf("快照与固化时刻应已写入: %s %v", snapJSON, gotAt)
	}
	// 二次补写不覆盖（已有快照，条件更新不命中）
	second := &SnapshotContent{Title: "不应覆盖", Messages: []SharedMessage{}}
	if affected, err = repo.FillSnapshot(ctx, row.ID, second, time.Now().UTC()); err != nil || affected != 0 {
		t.Fatalf("二次补写应不命中（0 行）: %d %v", affected, err)
	}
	if err := intDB.QueryRow(`SELECT snapshot FROM conversation_shares WHERE id = $1`, row.ID).Scan(&snapJSON); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(snapJSON, &got); err != nil || got.Title != first.Title {
		t.Fatalf("已有快照不应被二次补写覆盖: %s", snapJSON)
	}
	// 撤销顺带清空快照与固化时刻
	if ok, err := repo.RevokeByConversation(ctx, conv); err != nil || !ok {
		t.Fatalf("撤销应生效: %v %v", ok, err)
	}
	if err := intDB.QueryRow(`SELECT snapshot, snapshot_at FROM conversation_shares WHERE id = $1`, row.ID).Scan(&snapJSON, &gotAt); err != nil {
		t.Fatal(err)
	}
	if snapJSON != nil || gotAt.Valid {
		t.Fatalf("撤销应清空快照与固化时刻: %s %v", snapJSON, gotAt)
	}
	// 已撤销的行不再命中补写条件（撤销把 snapshot 置回 NULL，守卫不能放行）
	third := &SnapshotContent{Title: "不应写回已撤销行", Messages: []SharedMessage{}}
	if affected, err = repo.FillSnapshot(ctx, row.ID, third, time.Now().UTC()); err != nil || affected != 0 {
		t.Fatalf("已撤销行不应被补写: %d %v", affected, err)
	}
	if err := intDB.QueryRow(`SELECT snapshot FROM conversation_shares WHERE id = $1`, row.ID).Scan(&snapJSON); err != nil {
		t.Fatal(err)
	}
	if snapJSON != nil {
		t.Fatalf("已撤销的行不应出现快照: %s", snapJSON)
	}
}

// TestIntUniqueTokenHash token 摘要唯一：同摘要第二行插入必须失败。
func TestIntUniqueTokenHash(t *testing.T) {
	gdb := intGORM(t)
	repo := NewRepo(gdb)
	ctx := context.Background()

	hash := fmt.Sprintf("%064x", time.Now().UnixNano())
	convA, convB := idgen.NewID(), idgen.NewID()
	if err := repo.CreateWithRevoke(ctx, ptrShare(intShare(convA, hash, true))); err != nil {
		t.Fatalf("首行插入失败: %v", err)
	}
	if err := repo.CreateWithRevoke(ctx, ptrShare(intShare(convB, hash, true))); err == nil {
		t.Fatalf("同摘要的第二行应被唯一索引拒绝")
	}
}

// TestIntPartialUniqueOneActivePerConversation 部分唯一索引：同会话两行都
// 未撤销时第二行被拒；一行已撤销则允许。
func TestIntPartialUniqueOneActivePerConversation(t *testing.T) {
	gdb := intGORM(t)
	repo := NewRepo(gdb)
	ctx := context.Background()

	conv := idgen.NewID()
	h1 := fmt.Sprintf("%064x", time.Now().UnixNano())
	h2 := fmt.Sprintf("%064x", time.Now().UnixNano()+1)
	if err := repo.CreateWithRevoke(ctx, ptrShare(intShare(conv, h1, true))); err != nil {
		t.Fatalf("首行插入失败: %v", err)
	}
	// 直接插第二行未撤销的：撞部分唯一索引
	if err := gdb.WithContext(ctx).Create(intShare(conv, h2, true)).Error; err == nil {
		t.Fatalf("同会话第二个未撤销行应被部分唯一索引拒绝")
	}
	// 已撤销的行不受约束
	if err := gdb.WithContext(ctx).Create(intShare(conv, h2, false)).Error; err != nil {
		t.Fatalf("已撤销行应允许插入: %v", err)
	}
}

// TestIntCreateWithRevokeTransaction 事务语义：同一会话连续创建两次，
// 第一行被写上撤销时间、第二行是唯一有效行；撤销后没有有效行。
func TestIntCreateWithRevokeTransaction(t *testing.T) {
	gdb := intGORM(t)
	repo := NewRepo(gdb)
	ctx := context.Background()

	conv := idgen.NewID()
	first := intShare(conv, fmt.Sprintf("%064x", time.Now().UnixNano()+10), true)
	if err := repo.CreateWithRevoke(ctx, ptrShare(first)); err != nil {
		t.Fatalf("第一次创建失败: %v", err)
	}
	second := intShare(conv, fmt.Sprintf("%064x", time.Now().UnixNano()+11), true)
	if err := repo.CreateWithRevoke(ctx, ptrShare(second)); err != nil {
		t.Fatalf("第二次创建失败（事务内先撤销再插入）: %v", err)
	}

	var revokedAt sql.NullTime
	if err := intDB.QueryRow(`SELECT revoked_at FROM conversation_shares WHERE id = $1`, first.ID).Scan(&revokedAt); err != nil {
		t.Fatal(err)
	}
	if !revokedAt.Valid {
		t.Fatalf("旧行应在事务里被写上撤销时间")
	}
	active, err := repo.ActiveByConversation(ctx, conv)
	if err != nil {
		t.Fatalf("查有效分享失败: %v", err)
	}
	if active.ID != second.ID {
		t.Fatalf("有效分享应为新行")
	}
	if _, err := repo.ByTokenHash(ctx, second.TokenHash); err != nil {
		t.Fatalf("按摘要查失败: %v", err)
	}
	if _, err := repo.ByTokenHash(ctx, fmt.Sprintf("%064x", time.Now().UnixNano()+99)); err != ErrShareMissing {
		t.Fatalf("未知摘要应返回 ErrShareMissing，实际 %v", err)
	}

	// 撤销后再查有效分享：没有
	if ok, err := repo.RevokeByConversation(ctx, conv); err != nil || !ok {
		t.Fatalf("撤销应生效: %v %v", ok, err)
	}
	if _, err := repo.ActiveByConversation(ctx, conv); err != ErrShareMissing {
		t.Fatalf("撤销后应没有有效分享，实际 %v", err)
	}
	// 幂等：再撤销一次不报错
	if ok, err := repo.RevokeByConversation(ctx, conv); err != nil || ok {
		t.Fatalf("重复撤销应幂等（0 行）: %v %v", ok, err)
	}
}

// TestIntRevokeClearsSnapshotOnRegenerateAndBatch 重新生成（CreateWithRevoke
// 撤销旧行）与批量吊销（RevokeAllForUser）都把快照内容与固化时刻一并清空，
// 私有内容不随失效行滞留。
func TestIntRevokeClearsSnapshotOnRegenerateAndBatch(t *testing.T) {
	gdb := intGORM(t)
	repo := NewRepo(gdb)
	ctx := context.Background()

	conv := idgen.NewID()
	user := idgen.NewID()
	now := time.Now().UTC()
	first := intShare(conv, fmt.Sprintf("%064x", now.UnixNano()+40), true)
	first.UserID = user
	first.Snapshot = &SnapshotContent{Title: "旧快照", Messages: []SharedMessage{}}
	first.SnapshotAt = &now
	if err := repo.CreateWithRevoke(ctx, &first); err != nil {
		t.Fatalf("插入带快照的分享行失败: %v", err)
	}

	// 重新生成：旧行被撤销且快照清空，新行有自己的快照
	second := intShare(conv, fmt.Sprintf("%064x", now.UnixNano()+41), true)
	second.UserID = user
	second.Snapshot = &SnapshotContent{Title: "新快照", Messages: []SharedMessage{}}
	second.SnapshotAt = &now
	if err := repo.CreateWithRevoke(ctx, &second); err != nil {
		t.Fatalf("重新生成失败（事务内先撤销再插入）: %v", err)
	}
	var snapJSON []byte
	var snapAt sql.NullTime
	if err := intDB.QueryRow(`SELECT snapshot, snapshot_at FROM conversation_shares WHERE id = $1`, first.ID).Scan(&snapJSON, &snapAt); err != nil {
		t.Fatal(err)
	}
	if snapJSON != nil || snapAt.Valid {
		t.Fatalf("重新生成应清空旧行的快照与固化时刻: %s %v", snapJSON, snapAt)
	}

	// 批量吊销（清空全部对话时的路径）：该用户剩余的有效行被吊销并清快照
	if n, err := repo.RevokeAllForUser(ctx, user, now.Add(time.Minute)); err != nil || n != 1 {
		t.Fatalf("批量吊销应生效 1 行: %d %v", n, err)
	}
	if err := intDB.QueryRow(`SELECT snapshot, snapshot_at FROM conversation_shares WHERE id = $1`, second.ID).Scan(&snapJSON, &snapAt); err != nil {
		t.Fatal(err)
	}
	if snapJSON != nil || snapAt.Valid {
		t.Fatalf("批量吊销应清空快照与固化时刻: %s %v", snapJSON, snapAt)
	}
}

// TestIntSnapshotJSONBRoundTrip 钉住快照 JSONB 指针列的 Valuer/Scanner：
// NULL 读成 nil 指针；非 NULL 读回内容一致（含嵌套消息、引用与附件）；
// ActiveByConversation 的 message_count 由 jsonb_array_length 直读。
func TestIntSnapshotJSONBRoundTrip(t *testing.T) {
	gdb := intGORM(t)
	repo := NewRepo(gdb)
	ctx := context.Background()

	now := time.Now().UTC()
	// NULL 快照：读回 nil 指针
	legacy := intShare(idgen.NewID(), fmt.Sprintf("%064x", now.UnixNano()+50), true)
	if err := repo.CreateWithRevoke(ctx, &legacy); err != nil {
		t.Fatal(err)
	}
	got, err := repo.ByTokenHash(ctx, legacy.TokenHash)
	if err != nil {
		t.Fatal(err)
	}
	if got.Snapshot != nil || got.SnapshotAt != nil {
		t.Fatalf("NULL 快照应读成 nil 指针: %+v %+v", got.Snapshot, got.SnapshotAt)
	}

	// 非空快照：写读一致（TIMESTAMPTZ 只有微秒精度，先截断再写，比较才相等）
	conv := idgen.NewID()
	url := "https://example.com/src"
	page := 3
	at := now.Truncate(time.Microsecond)
	row := intShare(conv, fmt.Sprintf("%064x", now.UnixNano()+51), true)
	want := &SnapshotContent{
		Title:     "带引用的会话",
		AgentName: "助手",
		CreatedAt: now.Add(-time.Hour),
		Messages: []SharedMessage{{
			ID: "m-1", Role: "assistant", Content: "**答案**",
			Citations:   []Citation{{Title: "来源", URL: &url, PageNumber: &page}},
			Attachments: []SharedAttachment{{Type: "document", Name: "报告.pdf"}},
		}},
	}
	row.Snapshot = want
	row.SnapshotAt = &at
	if err := repo.CreateWithRevoke(ctx, &row); err != nil {
		t.Fatal(err)
	}
	got, err = repo.ByTokenHash(ctx, row.TokenHash)
	if err != nil {
		t.Fatal(err)
	}
	if got.Snapshot == nil {
		t.Fatalf("非空快照应读回非 nil 指针")
	}
	if got.Snapshot.Title != want.Title || got.Snapshot.AgentName != want.AgentName {
		t.Fatalf("快照标题/智能体名读回不一致: %+v", got.Snapshot)
	}
	if len(got.Snapshot.Messages) != 1 {
		t.Fatalf("快照消息条数读回不一致: %+v", got.Snapshot.Messages)
	}
	m := got.Snapshot.Messages[0]
	if m.Content != "**答案**" || m.Attachments[0].Name != "报告.pdf" {
		t.Fatalf("消息/附件读回不一致: %+v", m)
	}
	if m.Citations[0].URL == nil || *m.Citations[0].URL != url ||
		m.Citations[0].PageNumber == nil || *m.Citations[0].PageNumber != page {
		t.Fatalf("引用读回不一致: %+v", m.Citations[0])
	}
	if got.SnapshotAt == nil || !got.SnapshotAt.Equal(at) {
		t.Fatalf("固化时刻读回不一致: %v", got.SnapshotAt)
	}

	// 状态读取的条数由 SQL 直读：有效行 1 条；无快照的存量行 0 条
	active, err := repo.ActiveByConversation(ctx, conv)
	if err != nil {
		t.Fatal(err)
	}
	if active.MessageCount != 1 {
		t.Fatalf("ActiveByConversation 应直读消息条数 1，实际 %d", active.MessageCount)
	}
	legacyActive, err := repo.ActiveByConversation(ctx, legacy.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if legacyActive.MessageCount != 0 {
		t.Fatalf("无快照的存量行条数应为 0，实际 %d", legacyActive.MessageCount)
	}
}

// TestIntCleanupFlow 清理链路走真实库：过期超 30 天与会话已删的行被删，
// 活跃行保留（会话存在性用假网关替代，链路其余部分为真实 SQL）。
func TestIntCleanupFlow(t *testing.T) {
	gdb := intGORM(t)
	repo := NewRepo(gdb)
	ctx := context.Background()

	convLive := idgen.NewID()
	convExp := idgen.NewID()
	now := time.Now().UTC()

	// 保留：有效永久分享（会话存在）
	keep := intShare(convLive, fmt.Sprintf("%064x", now.UnixNano()+20), true)
	if err := repo.CreateWithRevoke(ctx, ptrShare(keep)); err != nil {
		t.Fatal(err)
	}
	// 删：过期超过 30 天（会话存在，靠时间条件删；放另一个会话避免撞
	// 部分唯一索引——同一会话同时只能有一行未撤销）
	killExpired := intShare(convExp, fmt.Sprintf("%064x", now.UnixNano()+21), true)
	old := now.Add(-31 * 24 * time.Hour)
	killExpired.ExpiresAt = &old
	if err := gdb.WithContext(ctx).Create(killExpired).Error; err != nil {
		t.Fatal(err)
	}
	// 删：会话已删除（永久分享，靠 pending 核对删）
	killOrphan := intShare(idgen.NewID(), fmt.Sprintf("%064x", now.UnixNano()+22), true)
	if err := repo.CreateWithRevoke(ctx, ptrShare(killOrphan)); err != nil {
		t.Fatal(err)
	}

	// 会话存在性：convLive 与 convExp 存在，killOrphan 的会话不存在
	gw := newFakeGateway()
	gw.conversations[convLive] = ConversationRef{ID: convLive, UserID: keep.UserID, AgentID: "a", Title: "t", CreatedAt: now}
	gw.conversations[convExp] = ConversationRef{ID: convExp, UserID: keep.UserID, AgentID: "a", Title: "t", CreatedAt: now}
	svc := NewService(repo, gw, fakeAgents{}, nil, zerolog.Nop())
	if err := svc.RunCleanup(ctx); err != nil {
		t.Fatalf("RunCleanup 失败: %v", err)
	}

	for _, tc := range []struct {
		id   string
		want bool
	}{{keep.ID, true}, {killExpired.ID, false}, {killOrphan.ID, false}} {
		var n int
		if err := intDB.QueryRow(`SELECT COUNT(*) FROM conversation_shares WHERE id = $1`, tc.id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if (n == 1) != tc.want {
			t.Fatalf("行 %s 存在性应为 %v，实际 %d", tc.id, tc.want, n)
		}
	}
}
