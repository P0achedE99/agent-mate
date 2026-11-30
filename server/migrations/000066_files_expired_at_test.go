package migrations

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	migrate "github.com/golang-migrate/migrate/v4"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// 000066（files.expired_at 过期清理标记）的 up / down 闭环：真实数据库上
// up 到最新 → 校验列与部分索引在、媒体到期行能被部分索引口径查到 → 显式
// 回退到 000065（列与索引消失）→ 再 up 回最新（列恢复、可写入）。回退用
// Migrate(65) 指定目标版本（与 000065 的闭环测试同一做法，不用会随最新
// 版本漂移的相对步数）。环境变量 AGENTMATE_TEST_PG_DSN 未设置时跳过。
// 清理登记在 t.Cleanup 最前，并在关闭连接前兜底重跑 Up——用例在 down 相位
// 失败退出时，共享测试库也能回到最新版本。
func TestRealFilesExpiredAtUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000066 迁移闭环测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	// 一条媒体文件 + 一条文档文件（users 行内联插入规避依赖；files 表没有
	// 跨模块外键，user_id 只是归属占位）
	const (
		userID = "01990000-0000-7000-8000-0000000000c1"
		imgID  = "01990000-0000-7000-8000-0000000000c2"
		docID  = "01990000-0000-7000-8000-0000000000c3"
	)
	t.Cleanup(func() {
		_, _ = sqlDB.ExecContext(context.Background(),
			`DELETE FROM files WHERE id IN ($1, $2)`, imgID, docID)
		_, _ = sqlDB.ExecContext(context.Background(),
			`DELETE FROM users WHERE id = $1`, userID)
		// 安全网：用例若在 down 相位失败退出，把库拉回最新（成功时是幂等空跑）
		if err := Up(sqlDB); err != nil {
			t.Logf("清理时重跑迁移失败: %v", err)
		}
		_ = sqlDB.Close()
	})
	ctx := context.Background()

	// up 到最新：列在、部分索引在
	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	var columns int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_name = 'files' AND column_name = 'expired_at'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 1 {
		t.Fatal("迁移到最新后 files.expired_at 列应存在")
	}
	var indexes int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes
		 WHERE tablename = 'files' AND indexname = 'idx_files_media_expire'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	// 000069 起清理扫描索引换成 idx_files_expire_scan（保留期扩展到 audio 与
	// 对话文档），这里只要求旧索引「不存在同名冲突」——回退相位（65）它必须
	// 为 0，最新版本上它已被 000069 删除
	if indexes != 0 {
		t.Fatal("迁移到最新后 idx_files_media_expire 已被 000069 替换，不应存在")
	}

	// 写入路径：占位用户 + 到期 8 天前的图片 + 同龄的文档
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO users
		(id, email, password_hash, nickname, role, status, preferences, created_at, updated_at)
		VALUES ($1, 'migrate-000066@example.com', 'hash-not-a-real-password', '迁移测试', 'user', 'active', '{}', now(), now())`,
		userID); err != nil {
		t.Fatalf("插入占位用户失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO files
		(id, user_id, object_key, file_name, mime_type, size_bytes, purpose, created_at, expired_at)
		VALUES ($1, $2, 'k/img.png', 'img.png', 'image/png', 3, 'image', now() - interval '8 days', NULL),
		       ($3, $2, 'k/doc.pdf', 'doc.pdf', 'application/pdf', 5, 'document', now() - interval '8 days', NULL)`,
		imgID, userID, docID); err != nil {
		t.Fatalf("插入测试文件失败: %v", err)
	}

	// 部分索引的扫描口径：到期未清理的媒体行被命中，文档行不被命中
	var n int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM files
		 WHERE purpose IN ('image', 'video') AND expired_at IS NULL
		   AND created_at < now() - interval '7 days'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatal("到期未清理的图片应被清理任务的扫描口径命中")
	}
	if _, err := sqlDB.ExecContext(ctx,
		`UPDATE files SET expired_at = now() WHERE id = $1`, imgID); err != nil {
		t.Fatalf("标记过期失败: %v", err)
	}
	var marked sql.NullTime
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT expired_at FROM files WHERE id = $1`, imgID).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked.Valid || time.Since(marked.Time) > time.Hour {
		t.Fatalf("expired_at 应为刚写入的清理时刻，实际 %v", marked)
	}

	// 显式回退到 000065：列与部分索引消失
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(65); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回退到 000065 失败: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_name = 'files' AND column_name = 'expired_at'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 0 {
		t.Fatal("回退到 000065 后 files.expired_at 列应已删除")
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes
		 WHERE tablename = 'files' AND indexname = 'idx_files_media_expire'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 0 {
		t.Fatal("回退到 000065 后 idx_files_media_expire 应已删除")
	}

	// 再 up 回最新：列恢复、可写入
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`UPDATE files SET expired_at = now() WHERE id = $1`, imgID); err != nil {
		t.Fatalf("再迁移后标记过期失败: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT expired_at FROM files WHERE id = $1`, imgID).Scan(&marked); err != nil {
		t.Fatalf("再迁移后应能查询 expired_at: %v", err)
	}
}
