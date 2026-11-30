// 集成测试：到期分享的快照清空（真实 PostgreSQL，跑全量迁移，见
// integration_test.go 的 setupInt）。设置 AGENTMATE_TEST_PG_DSN 才会执行，
// 否则跳过；数据库用专用临时库，例如 agentmate_efix_share（不连开发库）。
// 验证：过期行先 410 再清快照、快照清空后公开读取仍 410、补写路径不碰
// 已过期行、未到期行不受影响、清理幂等。
package share

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

func TestIntExpiredSnapshotClear(t *testing.T) {
	gdb := intGORM(t)
	repo := NewRepo(gdb)
	ctx := context.Background()
	now := time.Now().UTC()

	// 到期行：已固化快照，过期 1 分钟、未撤销（未满 30 天删行线）
	tokenExpired := fmt.Sprintf("%s%d", "expired-token-", now.UnixNano())
	conv := idgen.NewID()
	row := intShare(conv, tokenHash(tokenExpired), true)
	row.Snapshot = &SnapshotContent{Title: "到期应清空", Messages: []SharedMessage{}}
	at := now.Add(-time.Hour)
	row.SnapshotAt = &at
	past := now.Add(-time.Minute)
	row.ExpiresAt = &past
	if err := repo.CreateWithRevoke(ctx, &row); err != nil {
		t.Fatalf("插入到期分享行失败: %v", err)
	}

	// 未到期行：同样固化快照，1 天后过期（不受清理影响）
	tokenLive := fmt.Sprintf("%s%d", "live-token----", now.UnixNano())
	convLive := idgen.NewID()
	keep := intShare(convLive, tokenHash(tokenLive), true)
	keep.Snapshot = &SnapshotContent{Title: "未到期不动", Messages: []SharedMessage{}}
	keep.SnapshotAt = &at
	future := now.Add(24 * time.Hour)
	keep.ExpiresAt = &future
	if err := repo.CreateWithRevoke(ctx, &keep); err != nil {
		t.Fatalf("插入未到期分享行失败: %v", err)
	}

	// 会话存在性：两行都登记，避免清理任务按「会话已删」误删
	gw := newFakeGateway()
	gw.conversations[conv] = ConversationRef{ID: conv, UserID: row.UserID, AgentID: "a", Title: "t", CreatedAt: now}
	gw.conversations[convLive] = ConversationRef{ID: convLive, UserID: keep.UserID, AgentID: "a", Title: "t", CreatedAt: now}
	svc := NewService(repo, gw, fakeAgents{}, nil, zerolog.Nop())

	// 快照仍在时公开读取就应 410：过期判定先于任何内容读取（含快照）
	_, err := svc.PublicRead(ctx, "192.0.2.10", tokenExpired)
	if err == nil || errs.From(err).HTTP != http.StatusGone {
		t.Fatalf("过期行的公开读取应 410，实际 %v", err)
	}

	if err := svc.RunCleanup(ctx); err != nil {
		t.Fatalf("RunCleanup 失败: %v", err)
	}

	// 到期行：快照与固化时刻已清空，行本体保留、撤销时间仍为空
	var snapJSON []byte
	var gotAt sql.NullTime
	var revokedAt sql.NullTime
	if err := intDB.QueryRow(
		`SELECT snapshot, snapshot_at, revoked_at FROM conversation_shares WHERE id = $1`, row.ID).
		Scan(&snapJSON, &gotAt, &revokedAt); err != nil {
		t.Fatal(err)
	}
	if snapJSON != nil || gotAt.Valid {
		t.Fatalf("到期行的快照与固化时刻应被清空: %s %v", snapJSON, gotAt)
	}
	if revokedAt.Valid {
		t.Fatalf("到期行不应被写撤销时间（行本体保留）: %v", revokedAt)
	}

	// 快照清空后公开读取仍 410（过期判定在补写分支之前，不因快照为空放行）
	_, err = svc.PublicRead(ctx, "192.0.2.10", tokenExpired)
	if err == nil || errs.From(err).HTTP != http.StatusGone {
		t.Fatalf("快照清空后过期行仍应 410，实际 %v", err)
	}

	// 存量补写路径不得对已过期行补写
	affected, err := repo.FillSnapshot(ctx, row.ID, &SnapshotContent{Title: "不应写回", Messages: []SharedMessage{}}, now)
	if err != nil || affected != 0 {
		t.Fatalf("过期行不应命中补写: affected=%d err=%v", affected, err)
	}
	if err := intDB.QueryRow(`SELECT snapshot FROM conversation_shares WHERE id = $1`, row.ID).Scan(&snapJSON); err != nil {
		t.Fatal(err)
	}
	if snapJSON != nil {
		t.Fatalf("过期行不应出现快照: %s", snapJSON)
	}

	// 未到期行：快照原样保留，公开读取正常返回固化内容
	if err := intDB.QueryRow(`SELECT snapshot, snapshot_at FROM conversation_shares WHERE id = $1`, keep.ID).
		Scan(&snapJSON, &gotAt); err != nil {
		t.Fatal(err)
	}
	if snapJSON == nil || !gotAt.Valid {
		t.Fatalf("未到期行的快照不应被清理: %s %v", snapJSON, gotAt)
	}
	var got SnapshotContent
	if err := json.Unmarshal(snapJSON, &got); err != nil {
		t.Fatalf("未到期行快照应可反序列化: %v", err)
	}
	if got.Title != "未到期不动" {
		t.Fatalf("未到期行快照内容应原样: %+v", got)
	}
	shared, err := svc.PublicRead(ctx, "192.0.2.10", tokenLive)
	if err != nil {
		t.Fatalf("未到期行的公开读取应成功: %v", err)
	}
	if shared.Title != "未到期不动" {
		t.Fatalf("公开读取应返回固化内容: %+v", shared.Title)
	}

	// 幂等：再跑一轮，已清空的不命中（直读仓储断言 0 行），行仍在
	if err := svc.RunCleanup(ctx); err != nil {
		t.Fatalf("第二轮 RunCleanup 失败: %v", err)
	}
	n, err := repo.ClearExpiredSnapshots(ctx, now, 100)
	if err != nil || n != 0 {
		t.Fatalf("第二轮快照清空应为空操作: n=%d err=%v", n, err)
	}
	var c int
	if err := intDB.QueryRow(`SELECT COUNT(*) FROM conversation_shares WHERE id = $1`, row.ID).Scan(&c); err != nil {
		t.Fatal(err)
	}
	if c != 1 {
		t.Fatalf("到期行本体应保留，实际 %d 行", c)
	}
}
