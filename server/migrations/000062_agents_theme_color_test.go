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

// 000062（agents 主题色列与 image_jobs 头像目标列）的 up / down 闭环：真实
// 数据库上 up 到最新 → 校验格式约束（负例断言约束名）→ 显式回退到 000061
// （两列消失）→ 再 up 回最新（列恢复、约束仍生效）。回退用 Migrate(61) 指定
// 目标版本（与 000059 的闭环测试同一做法）。环境变量 AGENTMATE_TEST_PG_DSN
// 未设置时跳过。行插入用固定 UUID：两个表都不建跨模块外键，不必真的建
// 用户行；清理登记在 t.Cleanup 最前（后进先出、最后执行），并在关闭连接前
// 兜底重跑 Up——用例在 down 相位失败退出时，共享测试库也能回到最新版本。
func TestRealAgentsThemeColorUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000062 迁移闭环测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	const (
		agentID = "01990000-0000-7000-8000-000000000062"
		jobID   = "01990000-0000-7000-8000-000000000063"
		jobID2  = "01990000-0000-7000-8000-000000000064"
	)
	t.Cleanup(func() {
		_, _ = sqlDB.ExecContext(context.Background(), `DELETE FROM agents WHERE id = $1`, agentID)
		_, _ = sqlDB.ExecContext(context.Background(), `DELETE FROM image_jobs WHERE id IN ($1, $2)`, jobID, jobID2)
		// 安全网：用例若在 down 相位失败退出，把库拉回最新（成功时是幂等空跑）
		if err := Up(sqlDB); err != nil {
			t.Logf("清理时重跑迁移失败: %v", err)
		}
		_ = sqlDB.Close()
	})
	ctx := context.Background()

	// up 到最新：两列都在
	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	assertThemeColorColumns(t, sqlDB, 1)

	// 合法值：小写带井号的六位十六进制
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO agents (id, user_id, name, theme_color)
		VALUES ($1, $2, 'theme-itest', '#3b82f6')`, agentID, agentID); err != nil {
		t.Fatalf("插入合法 theme_color 应成功: %v", err)
	}
	// 非法值：大写、缺井号、长度不对，都应被 ck_agents_theme_color_format 拒绝
	for _, bad := range []string{"#3B82F6", "3b82f6", "#3b82f", "#3b82f66"} {
		_, err := sqlDB.ExecContext(ctx, `INSERT INTO agents (id, user_id, name, theme_color)
			VALUES ($1, $2, 'theme-itest', $3)`, agentID, agentID, bad)
		if err == nil || !strings.Contains(err.Error(), "ck_agents_theme_color_format") {
			t.Fatalf("插入非法 theme_color %q 应被 ck_agents_theme_color_format 拒绝，实际: %v", bad, err)
		}
	}
	// 默认值：不传时为 NULL（未设置头像或提取失败）。先清掉前面的负例行
	if _, err := sqlDB.ExecContext(ctx, `DELETE FROM agents WHERE id = $1`, agentID); err != nil {
		t.Fatalf("清理负例行失败: %v", err)
	}
	var theme sql.NullString
	if err := sqlDB.QueryRowContext(ctx, `INSERT INTO agents (id, user_id, name)
		VALUES ($1, $2, 'theme-itest') RETURNING theme_color`, agentID, agentID).Scan(&theme); err != nil {
		t.Fatalf("插入最小行失败: %v", err)
	}
	if theme.Valid {
		t.Fatalf("默认插入的 theme_color 应为 NULL，得到 %q", theme.String)
	}

	// image_jobs.agent_id：可空列，插入带值与不带值都应成功
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO image_jobs (id, user_id, status, prompt, model, size, quality, background, created_at, updated_at, agent_id)
		VALUES ($1, $2, 'pending', 'p', 'm', 'auto', 'auto', 'auto', now(), now(), $2)`, jobID, agentID); err != nil {
		t.Fatalf("插入带 agent_id 的生图任务应成功: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO image_jobs (id, user_id, status, prompt, model, size, quality, background, created_at, updated_at)
		VALUES ($1, $2, 'pending', 'p', 'm', 'auto', 'auto', 'auto', now(), now())`, jobID2, agentID); err != nil {
		t.Fatalf("插入不带 agent_id 的生图任务应成功: %v", err)
	}

	// 显式回退到 000061：两列消失（CHECK 约束与部分索引随列一起消失）
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(61); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回退到 000061 失败: %v", err)
	}
	assertThemeColorColumns(t, sqlDB, 0)

	// 再 up 回最新：列恢复，格式约束仍生效
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	assertThemeColorColumns(t, sqlDB, 1)
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO agents (id, user_id, name, theme_color)
		VALUES ($1, $2, 'theme-itest', 'red')`, agentID, agentID); err == nil ||
		!strings.Contains(err.Error(), "ck_agents_theme_color_format") {
		t.Fatalf("再迁移后插入非法 theme_color 仍应被拒绝，实际: %v", err)
	}
}

// assertThemeColorColumns 断言 000062 新增列的个数（1 = 存在，0 = 已删除）。
func assertThemeColorColumns(t *testing.T, sqlDB *sql.DB, want int) {
	t.Helper()
	ctx := context.Background()
	for _, col := range []string{"agents.theme_color", "image_jobs.agent_id", "image_jobs.avatar_applied_at"} {
		table, column := col[:strings.IndexByte(col, '.')], col[strings.IndexByte(col, '.')+1:]
		var n int
		if err := sqlDB.QueryRowContext(ctx,
			`SELECT count(*) FROM information_schema.columns WHERE table_name = $1 AND column_name = $2`,
			table, column).Scan(&n); err != nil {
			t.Fatalf("查询 %s 列失败: %v", col, err)
		}
		if n != want {
			t.Fatalf("%s 列个数应为 %d，得到 %d", col, want, n)
		}
	}
}
