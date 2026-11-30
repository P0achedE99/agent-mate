package voicenote

import (
	"context"
	"os"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试（数据自主权）：需要真实 PostgreSQL（跑全量迁移）。设置
// AGENTMATE_TEST_PG_DSN 才会执行。
func intUserDataDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过速记数据自主权集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	// 单独跑本用例时表还不存在：迁移幂等，先补齐表结构
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

// TestIntUserDataExportAndPurge 速记的导出与注销清理要在真实表结构上跑通。
// 导出里的 SQL 写了不存在的列名时，即使该用户一条数据都没有也会在规划
// 阶段报错（真实联调发现分段查询按不存在的 seq 列排序，导出整体 500）——
// 假仓储的单测发现不了这类问题，所以这里对一个空用户把每条导出与清理
// 语句都真正执行一遍，并验证幂等。
func TestIntUserDataExportAndPurge(t *testing.T) {
	db := intUserDataDB(t)
	ctx := context.Background()
	userID := idgen.NewID()
	repo := NewRepo(db)
	svc := NewService(repo, nil, nil, nil, zerolog.Nop())

	exported, err := svc.ExportUserData(ctx, userID)
	if err != nil {
		t.Fatalf("空用户的导出也应成功（每条导出语句都要能在真实表上执行）: %v", err)
	}
	if exported == nil {
		t.Fatal("导出结果不应为 nil")
	}
	for i := 0; i < 2; i++ {
		if err := svc.PurgeUserData(ctx, userID); err != nil {
			t.Fatalf("空用户的清理应幂等成功: %v", err)
		}
	}
}
