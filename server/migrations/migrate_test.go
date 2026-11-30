package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"

	migrate "github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// 集成测试：需要真实 PostgreSQL（含 pgvector，如开发依赖栈）。
// 设置环境变量 AGENTMATE_TEST_PG_DSN 才会执行，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:agentmate_dev@127.0.0.1:5433/agentmate?sslmode=disable' go test ./migrations -run TestUpRealDatabase
//
// 用途：验证迁移 SQL 在真实数据库上可执行（建表、建扩展、幂等重跑）。
func TestUpRealDatabase(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过迁移集成测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	defer sqlDB.Close()

	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	// 幂等：再跑一遍应无变更且无错误
	if err := Up(sqlDB); err != nil {
		t.Fatalf("重复迁移应幂等通过: %v", err)
	}

	// 校验表存在
	var exists bool
	if err := sqlDB.QueryRowContext(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'system_settings')`).Scan(&exists); err != nil {
		t.Fatalf("查询表存在性失败: %v", err)
	}
	if !exists {
		t.Fatal("system_settings 表应已创建")
	}

	// 校验 vector 扩展可用
	var ext bool
	if err := sqlDB.QueryRowContext(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'vector')`).Scan(&ext); err != nil {
		t.Fatalf("查询扩展失败: %v", err)
	}
	if !ext {
		t.Fatal("vector 扩展应已启用")
	}
}

// TestUpDownRollback 验证迁移与回滚闭环：从零迁到最新（000005）→
// 重复执行幂等 → 回滚到 000002（000003 起的表应删除，000001/000002
// 的表应保留）→ 再迁回最新。需要真实 PostgreSQL，环境变量同上。
func TestUpDownRollback(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过迁移集成测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	defer sqlDB.Close()

	// 从零迁到最新，且重复执行幂等
	if err := Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	if err := Up(sqlDB); err != nil {
		t.Fatalf("重复迁移应幂等通过: %v", err)
	}
	for _, table := range []string{"users", "invites", "providers", "files"} {
		if !mustTableExists(t, sqlDB, table) {
			t.Fatalf("迁移到最新后表 %s 应存在", table)
		}
	}

	// 回滚到 000002：000003 起的表应删除，000001/000002 的表应保留
	m, err := newMigrator(sqlDB)
	if err != nil {
		t.Fatalf("初始化迁移器失败: %v", err)
	}
	if err := m.Migrate(2); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("回滚到 000002 失败: %v", err)
	}
	for _, table := range []string{"users", "invites", "providers", "files"} {
		if mustTableExists(t, sqlDB, table) {
			t.Fatalf("回滚到 000002 后表 %s 应已删除", table)
		}
	}
	for _, table := range []string{"system_settings", "usage_logs", "devices"} {
		if !mustTableExists(t, sqlDB, table) {
			t.Fatalf("回滚到 000002 后表 %s 应保留", table)
		}
	}

	// 再迁回最新：表应重新建出来
	if err := Up(sqlDB); err != nil {
		t.Fatalf("回滚后再迁移失败: %v", err)
	}
	for _, table := range []string{"users", "invites", "providers", "files"} {
		if !mustTableExists(t, sqlDB, table) {
			t.Fatalf("再迁移后表 %s 应存在", table)
		}
	}
}

// newMigrator 构造一个可直接控制 down 的迁移器，仅供回滚测试用；
// 生产路径仍走 Up()。复用嵌入的迁移文件，不另读磁盘。
func newMigrator(sqlDB *sql.DB) (*migrate.Migrate, error) {
	src, err := iofs.New(fs, ".")
	if err != nil {
		return nil, fmt.Errorf("加载嵌入迁移失败: %w", err)
	}
	driver, err := postgres.WithInstance(sqlDB, &postgres.Config{})
	if err != nil {
		return nil, fmt.Errorf("初始化迁移驱动失败: %w", err)
	}
	return migrate.NewWithInstance("iofs", src, "postgres", driver)
}

// mustTableExists 查询表是否存在，查询失败视为测试失败。
func mustTableExists(t *testing.T, sqlDB *sql.DB, table string) bool {
	t.Helper()
	var exists bool
	if err := sqlDB.QueryRowContext(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = $1)`, table).Scan(&exists); err != nil {
		t.Fatalf("查询表 %s 存在性失败: %v", table, err)
	}
	return exists
}
