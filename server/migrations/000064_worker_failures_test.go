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

// 000064（worker_failures 失败落表）的 up / down 闭环：真实数据库上 up 到
// 最新 → 校验表、去重唯一约束、类别 CHECK 与倒序索引在且真的拦住非法数据 →
// 显式回退到 000063（表消失）→ 再 up 回最新（表恢复、可写入）。回退用
// Migrate(63) 指定目标版本（与 000063 的闭环测试同一做法，不用会随最新
// 版本漂移的相对步数）。环境变量 AGENTMATE_TEST_PG_DSN 未设置时跳过。
// 清理登记在 t.Cleanup 最前，并在关闭连接前兜底重跑 Up——用例在 down 相位
// 失败退出时，共享测试库也能回到最新版本。
func TestRealWorkerFailuresUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000064 迁移闭环测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	const (
		rowID  = "01990000-0000-7000-8000-0000000000a1"
		rowID2 = "01990000-0000-7000-8000-0000000000a2"
	)
	t.Cleanup(func() {
		_, _ = sqlDB.ExecContext(context.Background(), `DELETE FROM worker_failures WHERE id IN ($1, $2)`, rowID, rowID2)
		// 安全网：用例若在 down 相位失败退出，把库拉回最新（成功时是幂等空跑）
		if err := Up(sqlDB); err != nil {
			t.Logf("清理时重跑迁移失败: %v", err)
		}
		_ = sqlDB.Close()
	})
	ctx := context.Background()

	// up 到最新：表在、唯一约束与 CHECK 在、倒序索引在
	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	if !mustTableExists(t, sqlDB, "worker_failures") {
		t.Fatal("迁移到最新后表 worker_failures 应存在")
	}
	var constraints int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.table_constraints
		 WHERE table_name = 'worker_failures'
		   AND constraint_name IN ('ck_worker_failures_kind', 'uq_worker_failures_dedupe')`).Scan(&constraints); err != nil {
		t.Fatal(err)
	}
	if constraints != 2 {
		t.Fatalf("去重唯一约束与类别 CHECK 应都存在，实际 %d 个", constraints)
	}
	var idx int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes WHERE tablename = 'worker_failures' AND indexname = 'idx_worker_failures_last_occurred'`).Scan(&idx); err != nil {
		t.Fatal(err)
	}
	if idx != 1 {
		t.Fatal("idx_worker_failures_last_occurred 索引应存在（监控倒序取数用）")
	}

	// 正常插入一行（应用层生成 ID，count 默认 1）
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO worker_failures
		(id, kind, name, error_hash, error_message, first_occurred_at, last_occurred_at)
		VALUES ($1, 'job', 'demo.tick', 'h1', '底层原因', now(), now())`, rowID); err != nil {
		t.Fatalf("插入失败记录失败: %v", err)
	}
	var cnt int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count FROM worker_failures WHERE id = $1`, rowID).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatalf("未显式给 count 时应落默认值 1，实际 %d", cnt)
	}

	// 同 (kind, name, error_hash) 再插一行应被唯一约束拒绝（合并发生在应用层）
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO worker_failures
		(id, kind, name, error_hash, error_message, first_occurred_at, last_occurred_at)
		VALUES ($1, 'job', 'demo.tick', 'h1', '底层原因', now(), now())`, rowID2); err == nil ||
		!strings.Contains(err.Error(), "uq_worker_failures_dedupe") {
		t.Fatalf("同键重复插入应被唯一约束拒绝，实际: %v", err)
	}

	// kind 超出 CHECK 取值应被拒绝
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO worker_failures
		(id, kind, name, error_hash, error_message, first_occurred_at, last_occurred_at)
		VALUES ($1, 'other', 'x', 'h2', 'y', now(), now())`, rowID2); err == nil ||
		!strings.Contains(err.Error(), "ck_worker_failures_kind") {
		t.Fatalf("非法 kind 应被 CHECK 拒绝，实际: %v", err)
	}

	// 显式回退到 000063：表消失
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(63); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回退到 000063 失败: %v", err)
	}
	if mustTableExists(t, sqlDB, "worker_failures") {
		t.Fatal("回退到 000063 后表 worker_failures 应已删除")
	}

	// 再 up 回最新：表恢复、可写入
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO worker_failures
		(id, kind, name, error_hash, error_message, first_occurred_at, last_occurred_at)
		VALUES ($1, 'consumer', 'agentmate.demo', 'h3', '消费重试耗尽', now(), now())`, rowID2); err != nil {
		t.Fatalf("再迁移后插入失败记录失败: %v", err)
	}
}
