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

// 000059（agents 回复语气两列）的 up / down 闭环与列约束行为：真实数据库上
// up 到最新 → 校验枚举与长度约束（负例断言约束名）→ 显式回退到 000058
// （两列消失）→ 再 up 回最新（两列恢复、约束仍生效）。回退用 Migrate(58)
// 指定目标版本（与 000035 的闭环测试同一做法，不随「当前最新版本」漂移）。
// 环境变量 AGENTMATE_TEST_PG_DSN 未设置时跳过（与其他集成测试同一开关）。
// 行插入用固定 UUID：agents.user_id 不建跨模块外键，不必真的建用户行；
// 清理登记在 t.Cleanup 最前（后进先出、最后执行），并在关闭连接前兜底重跑
// Up——用例在 down 相位失败退出时，共享测试库也能回到最新版本，不影响
// 同库上的其他用例。
func TestRealAgentsToneUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000059 迁移闭环测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	const agentID = "01990000-0000-7000-8000-000000000059"
	t.Cleanup(func() {
		_, _ = sqlDB.ExecContext(context.Background(), `DELETE FROM agents WHERE id = $1`, agentID)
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
	assertToneColumns(t, sqlDB, 1)

	insert := func(tone, toneCustom any) error {
		// tone_custom 有 NOT NULL 约束（默认 ''）：显式传参时 nil 要换空串，
		// 只有省略该列才走列默认值
		if toneCustom == nil {
			toneCustom = ""
		}
		_, err := sqlDB.ExecContext(ctx, `INSERT INTO agents (id, user_id, name, tone, tone_custom)
			VALUES ($1, $2, 'tone-itest', $3, $4)`, agentID, agentID, tone, toneCustom)
		return err
	}
	cleanupRow := func() { _, _ = sqlDB.ExecContext(ctx, `DELETE FROM agents WHERE id = $1`, agentID) }

	// 合法组合：tone 在枚举内，tone_custom 留默认空串
	cleanupRow()
	if err := insert("warm", nil); err != nil {
		t.Fatalf("插入 tone=warm 应成功: %v", err)
	}
	// 合法组合：custom + 恰好 100 字的描述
	cleanupRow()
	if err := insert("custom", strings.Repeat("语", 100)); err != nil {
		t.Fatalf("插入 custom + 100 字描述应成功: %v", err)
	}
	// 非法组合：枚举外的取值被 ck_agents_tone 拒绝
	cleanupRow()
	if err := insert("angry", nil); err == nil || !strings.Contains(err.Error(), "ck_agents_tone") {
		t.Fatalf("插入枚举外的 tone 应被 ck_agents_tone 拒绝，实际: %v", err)
	}
	// 非法组合：101 字描述被 ck_agents_tone_custom_len 拒绝
	cleanupRow()
	if err := insert("custom", strings.Repeat("语", 101)); err == nil || !strings.Contains(err.Error(), "ck_agents_tone_custom_len") {
		t.Fatalf("插入 101 字 tone_custom 应被 ck_agents_tone_custom_len 拒绝，实际: %v", err)
	}
	// 默认值：只给必填列时 tone 为 NULL（跟随用户偏好）、tone_custom 落默认空串
	cleanupRow()
	var (
		tone     sql.NullString
		commonal string
	)
	if err := sqlDB.QueryRowContext(ctx, `INSERT INTO agents (id, user_id, name)
		VALUES ($1, $2, 'tone-itest') RETURNING tone, tone_custom`,
		agentID, agentID).Scan(&tone, &commonal); err != nil {
		t.Fatalf("插入最小行失败: %v", err)
	}
	if tone.Valid {
		t.Fatal("默认插入的 tone 应为 NULL")
	}
	if commonal != "" {
		t.Fatalf("默认插入的 tone_custom 应为空串，得到 %q", commonal)
	}

	// 显式回退到 000058：两列消失（CHECK 约束随列一起消失）
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(58); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回退到 000058 失败: %v", err)
	}
	assertToneColumns(t, sqlDB, 0)

	// 再 up 回最新：两列恢复，枚举约束仍生效
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	assertToneColumns(t, sqlDB, 1)
	cleanupRow()
	if err := insert("angry", nil); err == nil || !strings.Contains(err.Error(), "ck_agents_tone") {
		t.Fatalf("再迁移后插入枚举外的 tone 仍应被 ck_agents_tone 拒绝，实际: %v", err)
	}
}

// assertToneColumns 断言 agents 的语气两列的个数（1 = 存在，0 = 已删除）。
func assertToneColumns(t *testing.T, sqlDB *sql.DB, want int) {
	t.Helper()
	ctx := context.Background()
	for _, col := range []string{"tone", "tone_custom"} {
		var n int
		if err := sqlDB.QueryRowContext(ctx,
			`SELECT count(*) FROM information_schema.columns WHERE table_name = 'agents' AND column_name = $1`, col).Scan(&n); err != nil {
			t.Fatalf("查询 agents.%s 列失败: %v", col, err)
		}
		if n != want {
			t.Fatalf("agents.%s 列个数应为 %d，得到 %d", col, want, n)
		}
	}
}
