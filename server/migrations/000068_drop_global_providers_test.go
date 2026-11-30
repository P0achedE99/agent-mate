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

// 000068（移除全局渠道）的 up / down 闭环：真实数据库上先退到 000067 摆好
// 存量数据（全局渠道行、管理员、两个渠道开关的设置行），再 up 到最新，覆盖
// 四条口径——有管理员时归还给最早创建的启用中管理员、撞名追加剧后缀改名、
// 无启用中管理员时行保持 user_id IS NULL、down 精确还原（含覆盖管理员迁移
// 后的改名与默认标记）。回退用 Migrate(67) 指定目标版本（与 000066/000069
// 的闭环测试同一做法）。环境变量 AGENTMATE_TEST_PG_DSN 未设置时跳过。清理
// 登记在 t.Cleanup 最前，并在关闭连接前兜底重跑 Up——用例在 down 相位失败
// 退出时，共享测试库也能回到最新版本。
func TestRealDropGlobalProvidersUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000068 迁移闭环测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	// 两个管理员（adminA 创建更早，归还目标是它）、三个全局渠道（一个不撞名、
	// 一个与管理员 A 的私有渠道撞名、一个留给「无管理员」相位）、一个管理员
	// 私有渠道（users/providers 行内联插入规避依赖；两表都没有跨模块外键）
	const (
		adminA       = "01990000-0000-7000-8000-0000000000e1"
		adminB       = "01990000-0000-7000-8000-0000000000e2"
		gPlainID     = "01990000-0000-7000-8000-0000000000e3"
		gClashID     = "01990000-0000-7000-8000-0000000000e4"
		pClashID     = "01990000-0000-7000-8000-0000000000e5"
		gOrphan      = "01990000-0000-7000-8000-0000000000e6"
		gLongClashID = "0199ab12-0000-7000-8000-0000000000e7"
		pLongClashID = "0199ab12-0000-7000-8000-0000000000e8"
	)
	// 长名撞名用：64 字符（应用层上限）的原名在管理员名下已有同名的私有渠道，
	// 归还时必须截到 50 再拼后缀，保证改名结果不超上限
	longName := strings.Repeat("长", 64)
	providerIDs := []string{gPlainID, gClashID, pClashID, gOrphan, gLongClashID, pLongClashID}
	settingKeys := []string{"allow_user_providers", "global_provider_fallback"}
	t.Cleanup(func() {
		for _, id := range providerIDs {
			_, _ = sqlDB.ExecContext(context.Background(), `DELETE FROM providers WHERE id = $1`, id)
		}
		for _, key := range settingKeys {
			_, _ = sqlDB.ExecContext(context.Background(), `DELETE FROM system_settings WHERE key = $1`, key)
		}
		_, _ = sqlDB.ExecContext(context.Background(),
			`DELETE FROM users WHERE id IN ($1, $2)`, adminA, adminB)
		// 安全网：用例若在 down 相位失败退出，把库拉回最新（成功时是幂等空跑）
		if err := Up(sqlDB); err != nil {
			t.Logf("清理时重跑迁移失败: %v", err)
		}
		_ = sqlDB.Close()
	})
	ctx := context.Background()

	// 退到 000068 之前，把存量数据摆好（共享库可能已停在最新版本）
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(67); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("退到 000067 失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO users
		(id, email, password_hash, nickname, role, status, preferences, created_at, updated_at)
		VALUES ($1, 'migrate-000068-a@example.com', 'hash-not-a-real-password', '迁移管理员A', 'admin', 'active', '{}', now() - interval '2 days', now()),
		       ($2, 'migrate-000068-b@example.com', 'hash-not-a-real-password', '迁移管理员B', 'admin', 'active', '{}', now() - interval '1 day', now())`,
		adminA, adminB); err != nil {
		t.Fatalf("插入占位管理员失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO providers
		(id, user_id, name, type, base_url, api_key_encrypted, status, created_at, updated_at)
		VALUES ($1, $2, '同名渠道', 'openai_compatible', 'https://upstream.example.com/v1', 'unit-test-not-a-secret', 'enabled', now(), now()),
		       ($3, NULL, '全局渠道一', 'openai_compatible', 'https://upstream.example.com/v1', 'unit-test-not-a-secret', 'enabled', now(), now()),
		       ($4, NULL, '同名渠道', 'openai_compatible', 'https://upstream.example.com/v1', 'unit-test-not-a-secret', 'enabled', now(), now())`,
		pClashID, adminA, gPlainID, gClashID); err != nil {
		t.Fatalf("插入占位渠道失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO providers
		(id, user_id, name, type, base_url, api_key_encrypted, status, created_at, updated_at)
		VALUES ($1, $2, $4, 'openai_compatible', 'https://upstream.example.com/v1', 'unit-test-not-a-secret', 'enabled', now(), now()),
		       ($3, NULL, $4, 'openai_compatible', 'https://upstream.example.com/v1', 'unit-test-not-a-secret', 'enabled', now(), now())`,
		pLongClashID, adminA, gLongClashID, longName); err != nil {
		t.Fatalf("插入长名占位渠道失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO system_settings (key, value)
		VALUES ('allow_user_providers', 'false'::jsonb), ('global_provider_fallback', 'true'::jsonb)`); err != nil {
		t.Fatalf("插入占位设置行失败: %v", err)
	}

	// up 到最新：归还给最早创建的启用中管理员（adminA）
	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	var owner, name string
	var isDefault bool
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT user_id::text, name, is_default FROM providers WHERE id = $1`, gPlainID).
		Scan(&owner, &name, &isDefault); err != nil {
		t.Fatal(err)
	}
	if owner != adminA || name != "全局渠道一" || isDefault {
		t.Fatalf("无撞名的全局渠道应原样归还给 adminA 且不带默认标记，实际 owner=%s name=%q is_default=%v", owner, name, isDefault)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT user_id::text, name FROM providers WHERE id = $1`, gClashID).
		Scan(&owner, &name); err != nil {
		t.Fatal(err)
	}
	// 撞名：追加剧后缀改名（含「（全局 」前缀），且不超应用层的 64 字符上限
	if owner != adminA || name == "同名渠道" || !strings.HasPrefix(name, "同名渠道（全局 ") || len([]rune(name)) > 64 {
		t.Fatalf("撞名的全局渠道应归还给 adminA 并追加剧后缀（≤64 字符），实际 owner=%s name=%q", owner, name)
	}
	// 长名撞名：原名 64 字符（应用层上限），改名必须先把原名截到 50 再拼
	// 「（全局 ＋ 8 位短 ID）」，结果不超 64 且含短 ID
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT user_id::text, name FROM providers WHERE id = $1`, gLongClashID).
		Scan(&owner, &name); err != nil {
		t.Fatal(err)
	}
	wantLong := strings.Repeat("长", 50) + "（全局 0199ab12）"
	if owner != adminA || name != wantLong || len([]rune(name)) > 64 {
		t.Fatalf("长名撞名的全局渠道应截短原名追加剧后缀（≤64 字符），实际 owner=%s name=%q len=%d", owner, name, len([]rune(name)))
	}
	// 簿记表记下被归还的渠道与原名
	var reclaimed int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM mig_000068_reclaimed_providers`).Scan(&reclaimed); err != nil {
		t.Fatalf("簿记表应存在: %v", err)
	}
	if reclaimed != 3 {
		t.Fatalf("簿记表应记 3 条归还记录，实际 %d", reclaimed)
	}
	var oldName string
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT old_name FROM mig_000068_reclaimed_providers WHERE provider_id = $1`, gClashID).
		Scan(&oldName); err != nil {
		t.Fatal(err)
	}
	if oldName != "同名渠道" {
		t.Fatalf("簿记应记改名前原名，实际 %q", oldName)
	}
	// 两个开关的设置行已删
	var settingsLeft int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM system_settings WHERE key = ANY($1)`, settingKeys).Scan(&settingsLeft); err != nil {
		t.Fatal(err)
	}
	if settingsLeft != 0 {
		t.Fatalf("两个渠道开关的设置行应已删除，实际剩 %d", settingsLeft)
	}
	// 列注释不再有「NULL 表示全局渠道」的旧语义
	assertUserIDComment(t, sqlDB, func(comment string) bool {
		return !strings.Contains(comment, "NULL 表示全局渠道")
	}, "迁移后")

	// 极端兜底相位：把管理员全部停用后重新走一次 up——没有启用中的管理员，
	// 期间新增的全局渠道行保持 user_id IS NULL（行不删、密钥不删）
	if err := m.Migrate(67); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("退到 000067 失败: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`UPDATE users SET status = 'disabled' WHERE id IN ($1, $2)`, adminA, adminB); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO providers
		(id, user_id, name, type, base_url, api_key_encrypted, status, created_at, updated_at)
		VALUES ($1, NULL, '孤儿渠道', 'openai_compatible', 'https://upstream.example.com/v1', 'unit-test-not-a-secret', 'enabled', now(), now())`,
		gOrphan); err != nil {
		t.Fatalf("插入孤儿渠道失败: %v", err)
	}
	if err := Up(sqlDB); err != nil {
		t.Fatalf("无管理员相位再迁移失败: %v", err)
	}
	var orphanOwner sql.NullString
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT user_id::text, name, is_default FROM providers WHERE id = $1`, gOrphan).
		Scan(&orphanOwner, &name, &isDefault); err != nil {
		t.Fatal(err)
	}
	if orphanOwner.Valid || name != "孤儿渠道" || isDefault {
		t.Fatalf("无启用中管理员时全局渠道行应保持 NULL 且原样保留，实际 owner=%v name=%q is_default=%v", orphanOwner, name, isDefault)
	}

	// down 精确还原：先模拟管理员迁移后对被归还渠道改名并设默认（down 的头
	// 注释声明会覆盖这类改动），再退到 000067 验证
	if _, err := sqlDB.ExecContext(ctx,
		`UPDATE providers SET name = '管理员改名', is_default = TRUE, updated_at = now() WHERE id = $1`, gPlainID); err != nil {
		t.Fatal(err)
	}
	if err := m.Migrate(67); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回退到 000067 失败: %v", err)
	}
	var restoredOwner sql.NullString
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT user_id::text, name, is_default FROM providers WHERE id = $1`, gPlainID).
		Scan(&restoredOwner, &name, &isDefault); err != nil {
		t.Fatal(err)
	}
	if restoredOwner.Valid || name != "全局渠道一" || isDefault {
		t.Fatalf("down 应精确还原全局渠道（覆盖迁移后的改名与默认标记），实际 owner=%v name=%q is_default=%v", restoredOwner, name, isDefault)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT name FROM providers WHERE id = $1`, gClashID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "同名渠道" {
		t.Fatalf("down 应去掉归还时的剧后缀恢复原名，实际 %q", name)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT name FROM providers WHERE id = $1`, gLongClashID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != longName {
		t.Fatalf("down 应按簿记把长名撞名渠道恢复为 64 字符原名，实际 %q len=%d", name, len([]rune(name)))
	}
	var restored int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM system_settings WHERE key = ANY($1)`, settingKeys).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != 2 {
		t.Fatalf("down 应按簿记还原两个设置行，实际 %d", restored)
	}
	var tableExists bool
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'mig_000068_reclaimed_providers')`).
		Scan(&tableExists); err != nil {
		t.Fatal(err)
	}
	if tableExists {
		t.Fatal("down 后簿记表应已删除")
	}
	assertUserIDComment(t, sqlDB, func(comment string) bool {
		return strings.Contains(comment, "NULL 表示全局渠道")
	}, "回退后")

	// 再 up 回最新：设置行再删一次，孤儿行依旧保持 NULL（仍无启用中的管理员）
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM system_settings WHERE key = ANY($1)`, settingKeys).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != 0 {
		t.Fatalf("再迁移后两个设置行应再次删除，实际剩 %d", restored)
	}
}

// assertUserIDComment 断言 providers.user_id 的列注释满足条件。
func assertUserIDComment(t *testing.T, sqlDB *sql.DB, ok func(string) bool, when string) {
	t.Helper()
	var comment string
	if err := sqlDB.QueryRowContext(context.Background(),
		`SELECT col_description('providers'::regclass, attnum)
		 FROM pg_attribute
		 WHERE attrelid = 'providers'::regclass AND attname = 'user_id'`).
		Scan(&comment); err != nil {
		t.Fatalf("查询列注释失败: %v", err)
	}
	if !ok(comment) {
		t.Fatalf("%s的 providers.user_id 列注释不符合预期: %q", when, comment)
	}
}
