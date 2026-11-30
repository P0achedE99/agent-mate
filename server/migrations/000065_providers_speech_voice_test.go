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

// 000065（providers.speech_voice 渠道级默认音色）的 up / down 闭环：真实
// 数据库上 up 到最新 → 校验列在、CHECK 约束真的拦住枚举外的值 → 显式回退
// 到 000064（列消失）→ 再 up 回最新（列恢复、可写入）。回退用 Migrate(64)
// 指定目标版本（与 000064 的闭环测试同一做法，不用会随最新版本漂移的相对
// 步数）。环境变量 AGENTMATE_TEST_PG_DSN 未设置时跳过。清理登记在 t.Cleanup
// 最前，并在关闭连接前兜底重跑 Up——用例在 down 相位失败退出时，共享测试库
// 也能回到最新版本。
func TestRealProvidersSpeechVoiceUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000065 迁移闭环测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	// 一条最小合法的 providers 行（users 行也内联插入，规避外键——本表没有
	// 跨模块外键，users 行只是占位归属）
	const (
		userID  = "01990000-0000-7000-8000-0000000000b1"
		rowID   = "01990000-0000-7000-8000-0000000000b2"
		adminID = "01990000-0000-7000-8000-0000000000b3"
	)
	t.Cleanup(func() {
		_, _ = sqlDB.ExecContext(context.Background(),
			`DELETE FROM providers WHERE id = $1`, rowID)
		_, _ = sqlDB.ExecContext(context.Background(),
			`DELETE FROM users WHERE id = $1`, adminID)
		// 安全网：用例若在 down 相位失败退出，把库拉回最新（成功时是幂等空跑）
		if err := Up(sqlDB); err != nil {
			t.Logf("清理时重跑迁移失败: %v", err)
		}
		_ = sqlDB.Close()
	})
	ctx := context.Background()

	// up 到最新：列在、CHECK 约束在
	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	var columns int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_name = 'providers' AND column_name = 'speech_voice'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 1 {
		t.Fatal("迁移到最新后 providers.speech_voice 列应存在")
	}
	var constraints int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.table_constraints
		 WHERE table_name = 'providers' AND constraint_name = 'ck_providers_speech_voice'`).Scan(&constraints); err != nil {
		t.Fatal(err)
	}
	if constraints != 1 {
		t.Fatal("ck_providers_speech_voice CHECK 约束应存在")
	}

	// 写入路径：占位用户 + 两行渠道（一行配置音色、一行留空）
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO users
		(id, email, password_hash, nickname, role, status, preferences, created_at, updated_at)
		VALUES ($1, 'migrate-000065@example.com', 'hash-not-a-real-password', '迁移测试', 'user', 'active', '{}', now(), now())`,
		adminID); err != nil {
		t.Fatalf("插入占位用户失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO providers
		(id, user_id, name, type, base_url, api_key_encrypted, api_key_masked, capabilities, models, speech_voice)
		VALUES ($1, $2, '带音色渠道', 'deepseek_tools', 'https://example.com/v1', 'enc', 'e**c', '["tts"]'::jsonb, '[]'::jsonb, 'tide')`,
		rowID, adminID); err != nil {
		t.Fatalf("插入配置音色的渠道失败: %v", err)
	}
	var voice sql.NullString
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT speech_voice FROM providers WHERE id = $1`, rowID).Scan(&voice); err != nil {
		t.Fatal(err)
	}
	if !voice.Valid || voice.String != "tide" {
		t.Fatalf("speech_voice 应为 tide，实际 %v", voice)
	}
	// NULL 表示未配置
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO providers
		(id, user_id, name, type, base_url, api_key_encrypted, api_key_masked, capabilities, models, speech_voice)
		VALUES ($1, $2, '未配置音色渠道', 'deepseek_tools', 'https://example.com/v1', 'enc', 'e**c', '["tts"]'::jsonb, '[]'::jsonb, NULL)`,
		userID, adminID); err != nil {
		t.Fatalf("插入未配置音色的渠道失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`DELETE FROM providers WHERE id = $1`, userID); err != nil {
		t.Fatalf("删除未配置音色的渠道失败: %v", err)
	}

	// 枚举外的值应被 CHECK 约束拒绝
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO providers
		(id, user_id, name, type, base_url, api_key_encrypted, api_key_masked, capabilities, models, speech_voice)
		VALUES ($1, $2, '非法音色渠道', 'deepseek_tools', 'https://example.com/v1', 'enc', 'e**c', '["tts"]'::jsonb, '[]'::jsonb, 'echo')`,
		userID, adminID); err == nil ||
		!strings.Contains(err.Error(), "ck_providers_speech_voice") {
		t.Fatalf("枚举外的音色应被 CHECK 约束拒绝，实际: %v", err)
	}

	// 显式回退到 000064：列消失
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(64); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回退到 000064 失败: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_name = 'providers' AND column_name = 'speech_voice'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 0 {
		t.Fatal("回退到 000064 后 providers.speech_voice 列应已删除")
	}

	// 再 up 回最新：列恢复、可写入
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `UPDATE providers SET speech_voice = 'stella' WHERE id = $1`, rowID); err != nil {
		t.Fatalf("再迁移后更新音色失败: %v", err)
	}
}
