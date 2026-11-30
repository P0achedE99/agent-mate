package migrations

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	migrate "github.com/golang-migrate/migrate/v4"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// 000063（message_traces 运行轨迹表）的 up / down 闭环：真实数据库上 up 到
// 最新 → 校验主键唯一与外键级联删除（删消息时轨迹随之消失）→ 显式回退到
// 000062（表消失）→ 再 up 回最新（表恢复）。回退用 Migrate(62) 指定目标
// 版本（与 000062 的闭环测试同一做法，不用会随最新版本漂移的相对步数）。
// messages 表没有到 users / conversations 的外键，插消息行不必先建用户行。
// 环境变量 AGENTMATE_TEST_PG_DSN 未设置时跳过。清理登记在 t.Cleanup 最前
// （后进先出、最后执行），并在关闭连接前兜底重跑 Up——用例在 down 相位
// 失败退出时，共享测试库也能回到最新版本。
func TestRealMessageTracesUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000063 迁移闭环测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	const (
		userID  = "01990000-0000-7000-8000-000000000065"
		convID  = "01990000-0000-7000-8000-000000000066"
		msgID   = "01990000-0000-7000-8000-000000000067"
		traceJS = `{"context":{"system_prompt_segments":[],"memories":[],"knowledge_chunks":[],"skills":[],"history":{"replayed_messages":0,"estimated_tokens":0,"trimmed_messages":0,"summary_used":false},"system_prompt":"sp","events":[]},"rounds":[],"totals":{"rounds":0,"max_rounds":8,"input_tokens":0,"output_tokens":0,"cost":null,"duration_ms":1,"final_status":"completed"}}`
	)
	t.Cleanup(func() {
		_, _ = sqlDB.ExecContext(context.Background(), `DELETE FROM message_traces WHERE message_id = $1`, msgID)
		_, _ = sqlDB.ExecContext(context.Background(), `DELETE FROM messages WHERE id = $1`, msgID)
		// 安全网：用例若在 down 相位失败退出，把库拉回最新（成功时是幂等空跑）
		if err := Up(sqlDB); err != nil {
			t.Logf("清理时重跑迁移失败: %v", err)
		}
		_ = sqlDB.Close()
	})
	ctx := context.Background()

	// up 到最新：表在、user_id 索引在、同消息主键唯一
	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	if !mustTableExists(t, sqlDB, "message_traces") {
		t.Fatal("迁移到最新后表 message_traces 应存在")
	}
	var idx int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes WHERE tablename = 'message_traces' AND indexname = 'idx_message_traces_user'`).Scan(&idx); err != nil {
		t.Fatal(err)
	}
	if idx != 1 {
		t.Fatal("idx_message_traces_user 索引应存在（注销清理按 user_id 删除用）")
	}

	// 插一条消息与它的轨迹
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO messages (id, conversation_id, user_id, role, content)
		VALUES ($1, $2, $3, 'assistant', '回答')`, msgID, convID, userID); err != nil {
		t.Fatalf("插入测试消息失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO message_traces (message_id, conversation_id, user_id, trace)
		VALUES ($1, $2, $3, $4::jsonb)`, msgID, convID, userID, traceJS); err != nil {
		t.Fatalf("插入轨迹失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO message_traces (message_id, conversation_id, user_id, trace)
		VALUES ($1, $2, $3, $4::jsonb)`, msgID, convID, userID, traceJS); err == nil ||
		!strings.Contains(err.Error(), "message_traces_pkey") {
		t.Fatalf("同一消息重复插轨迹应被主键拒绝，实际: %v", err)
	}

	// 外键级联：删消息后轨迹随之消失
	if _, err := sqlDB.ExecContext(ctx, `DELETE FROM messages WHERE id = $1`, msgID); err != nil {
		t.Fatalf("删除消息失败: %v", err)
	}
	var n int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM message_traces WHERE message_id = $1`, msgID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("删消息后轨迹应随级联消失，还剩 %d 条", n)
	}

	// 显式回退到 000062：表消失
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(62); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回退到 000062 失败: %v", err)
	}
	if mustTableExists(t, sqlDB, "message_traces") {
		t.Fatal("回退到 000062 后表 message_traces 应已删除")
	}

	// 再 up 回最新：表恢复、可写入
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO messages (id, conversation_id, user_id, role, content)
		VALUES ($1, $2, $3, 'assistant', '回答')`, msgID, convID, userID); err != nil {
		t.Fatalf("再迁移后插入测试消息失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO message_traces (message_id, conversation_id, user_id, trace)
		VALUES ($1, $2, $3, $4::jsonb)`, msgID, convID, userID, traceJS); err != nil {
		t.Fatalf("再迁移后插入轨迹失败: %v", err)
	}
}
