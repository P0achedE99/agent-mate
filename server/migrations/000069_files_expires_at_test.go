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

// 000069（files.expires_at 落库列 + 保留期扩展）的 up / down 闭环：真实数据库
// 上显式迁到 000068 → 插入存量形态的行（此时还没有 expires_at 列）→ up 到
// 最新触发 000069 的存量回填 → 校验列与新部分索引在、回填给媒体（含 audio）
// 与「非知识库引用」的文档写了保留期、知识库引用的文档保持 NULL → 显式回退
// 到 000068（列消失、000066 的旧索引恢复）→ 再 up 回最新。回退用 Migrate(68)
// 指定目标版本（与 000066 的闭环测试同一做法）。环境变量 AGENTMATE_TEST_PG_DSN
// 未设置时跳过。清理登记在 t.Cleanup 最前，并在关闭连接前兜底重跑 Up——用例
// 在 down 相位失败退出时，共享测试库也能回到最新版本。
func TestRealFilesExpiresAtUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000069 迁移闭环测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	// 一条音频、一条对话文档、一条知识库引用的文档（users 行内联插入规避
	// 依赖；files 表没有跨模块外键，user_id 只是归属占位）
	const (
		userID  = "01990000-0000-7000-8000-0000000000d1"
		audioID = "01990000-0000-7000-8000-0000000000d2"
		docID   = "01990000-0000-7000-8000-0000000000d3"
		kbDocID = "01990000-0000-7000-8000-0000000000d4"
		kbID    = "01990000-0000-7000-8000-0000000000d5"
	)
	t.Cleanup(func() {
		// 知识库文档先删（files 的回填判定依赖它不存在引用）
		_, _ = sqlDB.ExecContext(context.Background(),
			`DELETE FROM knowledge_documents WHERE id = $1`, kbDocID)
		_, _ = sqlDB.ExecContext(context.Background(),
			`DELETE FROM knowledge_bases WHERE id = $1`, kbID)
		_, _ = sqlDB.ExecContext(context.Background(),
			`DELETE FROM files WHERE id IN ($1, $2, $3)`, audioID, docID, kbDocID)
		_, _ = sqlDB.ExecContext(context.Background(),
			`DELETE FROM users WHERE id = $1`, userID)
		// 安全网：用例若在 down 相位失败退出，把库拉回最新（成功时是幂等空跑）
		if err := Up(sqlDB); err != nil {
			t.Logf("清理时重跑迁移失败: %v", err)
		}
		_ = sqlDB.Close()
	})
	ctx := context.Background()

	// 先显式迁到 000068（此时 files 还没有 expires_at 列）——回填是 000069
	// 的 up 一次性动作，先到最新再插行就永远轮不到它
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(68); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("迁移到 000068 失败: %v", err)
	}

	// 写入路径：占位用户 + 8 天前的音频 / 对话文档 / 知识库引用文档
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO users
		(id, email, password_hash, nickname, role, status, preferences, created_at, updated_at)
		VALUES ($1, 'migrate-000069@example.com', 'hash-not-a-real-password', '迁移测试', 'user', 'active', '{}', now(), now())
		ON CONFLICT (id) DO NOTHING`,
		userID); err != nil {
		t.Fatalf("插入占位用户失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO files
		(id, user_id, object_key, file_name, mime_type, size_bytes, purpose, created_at)
		VALUES ($1, $2, 'k/a.wav', 'a.wav', 'audio/wav', 3, 'audio', now() - interval '8 days'),
		       ($3, $2, 'k/d.pdf', 'd.pdf', 'application/pdf', 5, 'document', now() - interval '8 days'),
		       ($4, $2, 'k/kb.pdf', 'kb.pdf', 'application/pdf', 7, 'document', now() - interval '8 days')`,
		audioID, userID, docID, kbDocID); err != nil {
		t.Fatalf("插入测试文件失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO knowledge_bases
		(id, user_id, name, description, visibility, embedding_provider_id, embedding_model,
		 embedding_dims, chunk_config, rerank, created_at, updated_at)
		VALUES ($1, $2, '迁移测试库', '', 'private', $3, 'test-model', 1024,
		 '{"strategy":"fixed","chunk_size":1000,"overlap":100,"separator":"\n\n"}', TRUE, now(), now())`,
		kbID, userID, kbID); err != nil {
		t.Fatalf("插入占位知识库失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO knowledge_documents
		(id, knowledge_base_id, user_id, title, source_type, file_id, filename, kind, status,
		 attempts, created_at, updated_at)
		VALUES ($1, $2, $3, '迁移测试文档', 'upload', $4, 'kb.pdf', 'pdf', 'ready',
		 0, now(), now())`,
		kbDocID, kbID, userID, kbDocID); err != nil {
		t.Fatalf("插入知识库文档失败: %v", err)
	}

	// up 到最新：回填跑在这一步；列在、新部分索引在、旧索引已删
	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	var columns int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_name = 'files' AND column_name = 'expires_at'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 1 {
		t.Fatal("迁移到最新后 files.expires_at 列应存在")
	}
	var indexes int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes
		 WHERE tablename = 'files' AND indexname = 'idx_files_expire_scan'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 1 {
		t.Fatal("迁移到最新后 idx_files_expire_scan 部分索引应存在")
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes
		 WHERE tablename = 'files' AND indexname = 'idx_files_media_expire'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 0 {
		t.Fatal("迁移到最新后 000066 的 idx_files_media_expire 应已被替换删除")
	}

	// 回填口径（按本用例的行断言，共享测试库里其它行不参与）：媒体与
	// 「非知识库引用」的文档有保留期；知识库引用的文档为 NULL
	var withExpiry, withoutExpiry int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM files WHERE id IN ($1, $2) AND expires_at IS NOT NULL`,
		audioID, docID).Scan(&withExpiry); err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM files WHERE id = $1 AND expires_at IS NULL`, kbDocID).Scan(&withoutExpiry); err != nil {
		t.Fatal(err)
	}
	if withExpiry != 2 {
		t.Fatalf("音频与对话文档应被回填保留期（期望 2 行），实际 %d", withExpiry)
	}
	if withoutExpiry != 1 {
		t.Fatal("知识库引用的文档不应被回填保留期")
	}

	// 清理任务的扫描口径：到期未清理且 expires_at 非空的行被命中
	var n int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM files
		 WHERE id IN ($1, $2) AND expired_at IS NULL AND expires_at IS NOT NULL AND expires_at < now()`,
		audioID, docID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("到期未清理的音频与对话文档应被扫描口径命中（期望 2 行），实际 %d", n)
	}

	// 显式回退到 000068：列消失、000066 的旧索引恢复
	m, err = newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(68); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回退到 000068 失败: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_name = 'files' AND column_name = 'expires_at'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 0 {
		t.Fatal("回退到 000068 后 files.expires_at 列应已删除")
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes
		 WHERE tablename = 'files' AND indexname = 'idx_files_media_expire'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 1 {
		t.Fatal("回退到 000068 后 000066 的 idx_files_media_expire 应已恢复")
	}

	// 再 up 回最新：列恢复、可写入
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`UPDATE files SET expires_at = now() WHERE id = $1`, audioID); err != nil {
		t.Fatalf("再迁移后应能写入 expires_at: %v", err)
	}
	var marked sql.NullTime
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT expires_at FROM files WHERE id = $1`, audioID).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked.Valid || time.Since(marked.Time) > time.Hour {
		t.Fatalf("expires_at 应为刚写入的时刻，实际 %v", marked)
	}
}
