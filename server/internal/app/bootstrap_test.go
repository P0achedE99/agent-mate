package app

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 引导按步骤各自记完成标记：失败的步骤下次重跑，已完成的步骤不再执行，
// 版本升级后新增的步骤不会被早先的整体标记挡住。
// 需要真实 PostgreSQL，设置环境变量才执行，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:agentmate_dev@127.0.0.1:5433/agentmate_test_orch?sslmode=disable' go test ./internal/app -run TestRunBootstrap
func TestRunBootstrapPerStepMarkers(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过引导集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取底层数据库连接失败: %v", err)
	}
	defer sqlDB.Close()
	// 先把迁移跑到最新：测试不依赖数据库的既有状态
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	keys := []string{settingStepPrefix + "t_first", settingStepPrefix + "t_flaky", settingStepPrefix + "t_late", settingBootstrapDone}
	db.Exec(`DELETE FROM system_settings WHERE key IN ?`, keys)

	a := &App{deps: &deps{DB: db, Logger: zerolog.Nop()}}
	calls := map[string]int{}
	flakyFail := true
	a.RegisterBootstrapStep("t_first", func(context.Context) error { calls["first"]++; return nil })
	a.RegisterBootstrapStep("t_flaky", func(context.Context) error {
		calls["flaky"]++
		if flakyFail {
			return errors.New("模拟一次失败")
		}
		return nil
	})

	if err := a.RunBootstrap(context.Background()); err == nil {
		t.Fatal("第二个步骤失败时应当返回错误")
	}
	if calls["first"] != 1 || calls["flaky"] != 1 {
		t.Fatalf("第一次运行各步骤应各执行一次: %v", calls)
	}

	// 第二次：第一步已完成不重跑，第二步重跑并成功
	flakyFail = false
	if err := a.RunBootstrap(context.Background()); err != nil {
		t.Fatalf("第二次运行应当成功: %v", err)
	}
	if calls["first"] != 1 || calls["flaky"] != 2 {
		t.Fatalf("已完成的步骤不应重跑，失败的步骤应重跑: %v", calls)
	}

	// 模拟版本升级后新增的步骤：即使整体标记已经存在，也必须执行
	a.RegisterBootstrapStep("t_late", func(context.Context) error { calls["late"]++; return nil })
	if err := a.RunBootstrap(context.Background()); err != nil {
		t.Fatalf("第三次运行应当成功: %v", err)
	}
	if calls["late"] != 1 || calls["first"] != 1 || calls["flaky"] != 2 {
		t.Fatalf("后加的步骤应执行且只执行一次，其余不重跑: %v", calls)
	}

	if err := a.RunBootstrap(context.Background()); err != nil {
		t.Fatalf("第四次运行应当成功: %v", err)
	}
	if calls["late"] != 1 || calls["first"] != 1 || calls["flaky"] != 2 {
		t.Fatalf("全部完成后不应再执行任何步骤: %v", calls)
	}
}
