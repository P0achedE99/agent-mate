package migrations

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	migrate "github.com/golang-migrate/migrate/v4"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// 000035（automations / automation_runs）的 up / down 闭环：在真实数据库上
// up 到最新 → 显式回退到 000035 → 再 up 回最新。回退用 Migrate(35) 指定
// 目标版本（不用 Steps(-1)：那会随「当前最新版本」漂移，新迁移合入后
// 回滚的就不再是 000035）。回退停在 35 意味着 35 自己的两张表保留、
// 000036 及之后新建的表消失；再 up 后全部恢复。环境变量
// AGENTMATE_TEST_PG_DSN 未设置时跳过（与其他集成测试同一开关）。
func TestRealAutomationsUpDown(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000035 迁移闭环测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	defer sqlDB.Close()

	// up 到最新：两张表都在
	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	for _, table := range []string{"automations", "automation_runs"} {
		if !mustTableExists(t, sqlDB, table) {
			t.Fatalf("迁移到最新后表 %s 应存在", table)
		}
	}

	// 显式回退到 000035：35 的两张表保留（目标版本本身是 up 状态），
	// 000036 及之后新建的表消失，更早的相邻表保留
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(35); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回退到 000035 失败: %v", err)
	}
	for _, table := range []string{"automations", "automation_runs"} {
		if !mustTableExists(t, sqlDB, table) {
			t.Fatalf("回到 000035 后表 %s 应保留", table)
		}
	}
	for _, table := range []string{"agent_tasks", "video_jobs", "notes", "voice_note_minutes"} {
		if mustTableExists(t, sqlDB, table) {
			t.Fatalf("回到 000035 后 000036 及之后的表 %s 应已删除", table)
		}
	}
	if !mustTableExists(t, sqlDB, "image_jobs") {
		t.Fatal("回退后相邻迁移的表 image_jobs 应保留")
	}

	// 再 up 回最新：两张表回来，000036 及之后的表也回来
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	for _, table := range []string{"automations", "automation_runs", "voice_note_minutes"} {
		if !mustTableExists(t, sqlDB, table) {
			t.Fatalf("再迁移后表 %s 应存在", table)
		}
	}

	// 列与注释抽查：触发器列以保留字命名，必须带引号建出来且注释在位
	var colName string
	if err := sqlDB.QueryRowContext(context.Background(),
		`SELECT column_name FROM information_schema.columns WHERE table_name = 'automations' AND column_name = 'trigger'`).Scan(&colName); err != nil {
		t.Fatalf("automations.trigger 列应存在: %v", err)
	}
	var commentCount int
	if err := sqlDB.QueryRowContext(context.Background(),
		`SELECT count(*) FROM pg_description d JOIN pg_class c ON c.oid = d.objoid WHERE c.relname = 'automations' AND d.description <> ''`).Scan(&commentCount); err != nil {
		t.Fatal(err)
	}
	if commentCount == 0 {
		t.Fatal("automations 表应带列注释")
	}
}
