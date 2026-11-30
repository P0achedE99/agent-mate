package agents

import (
	"context"
	"os"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 集成测试（数据自主权）：需要真实 PostgreSQL（跑全量迁移）。设置
// AGENTMATE_TEST_PG_DSN 才会执行。
func intUserDataDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过智能体数据自主权集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	return db
}

// TestIntUserDataExportAndPurge 智能体的导出与注销清理（真库、幂等）。
// 内置智能体不落库，不会被导出或清理影响。
func TestIntUserDataExportAndPurge(t *testing.T) {
	db := intUserDataDB(t)
	ctx := context.Background()
	userID := idgen.NewID()
	repo := NewRepo(db)
	svc := NewService(repo, nil, nil, zerolog.Nop())

	a := &Agent{ID: idgen.NewID(), UserID: userID, Name: "我的客服", SystemPrompt: "你是客服",
		ModelConfig: ModelConfig{Temperature: 0.7, TopP: 1, MaxOutputTokens: 2048}, EnabledTools: StringList{},
		KnowledgeBaseIDs: StringList{}, MemoryEnabled: true, MemoryScope: MemoryScopeGlobal}
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("建智能体失败: %v", err)
	}
	exported, err := svc.ExportUserData(ctx, userID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	list := exported.([]exportedAgent)
	if len(list) != 1 || list[0].Name != "我的客服" {
		t.Fatalf("导出形状不对: %+v", list)
	}
	for i := 0; i < 2; i++ {
		if err := svc.PurgeUserData(ctx, userID); err != nil {
			t.Fatalf("清理应幂等: %v", err)
		}
		var n int64
		_ = db.WithContext(ctx).Model(&Agent{}).Where("user_id = ?", userID).Count(&n)
		if n != 0 {
			t.Fatalf("清理后不应残留: %d", n)
		}
	}
}
