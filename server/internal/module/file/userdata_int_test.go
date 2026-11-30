package file

import (
	"context"
	"os"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试（数据自主权）：需要真实 PostgreSQL（跑全量迁移）。设置
// AGENTMATE_TEST_PG_DSN 才会执行。对象存储删除路径（带行清理）需要真实
// MinIO，由既有文件集成用例覆盖；这里覆盖导出清单与无对象时的清理幂等。
func intUserDataDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过文件数据自主权集成测试")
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
	// 不能依赖同包里需要 MinIO 的用例先建表（没配 MinIO 时它们整体跳过）：
	// 迁移幂等，这里自己补齐表结构
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

// TestIntUserDataExportAndPurgeEmpty 文件清单导出与清理（无对象路径幂等）。
func TestIntUserDataExportAndPurgeEmpty(t *testing.T) {
	db := intUserDataDB(t)
	ctx := context.Background()
	userID := idgen.NewID()
	r := newRepo(db)
	s := &service{repo: r}

	rows, err := r.ListByUser(ctx, userID)
	if err != nil {
		t.Fatalf("清单查询失败: %v", err)
	}
	_ = rows
	exported, err := s.ExportUserData(ctx, userID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	if len(exported.([]exportedFile)) != 0 {
		t.Fatalf("无文件应导出空清单: %+v", exported)
	}
	for i := 0; i < 2; i++ {
		if err := s.PurgeUserData(ctx, userID); err != nil {
			t.Fatalf("清理应幂等: %v", err)
		}
	}
}
