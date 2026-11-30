package mcp

import (
	"context"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（表见迁移 000032）。设置环境变量
// AGENTMATE_TEST_PG_DSN 才会执行，指向专用测试库，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:agentmate_dev@127.0.0.1:5433/agentmate_test_mcp?sslmode=disable' \
//	  go test ./internal/module/mcp -run Real
//
// 内存假仓储测不到 jsonb 的 Value/Scan、唯一索引的 23505 与列级更新的
// SQL 语义；这里补齐（不连真实的 MCP 服务器，也不连开发库以外的东西）。

const intMCPEmail = "admin-mcp-test@example.com"

// setupIntDB 打开测试库连接并把迁移跑到最新。
func setupIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 MCP 集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

// TestRealMcpRepoJSONBAndConflict 真库上的仓储语义：tools jsonb 的写入与
// 读回、ExistsName、并发重名（唯一索引 23505）归一成 13601、列级发现更新
// 不回滚配置列、nil 指针经 map 更新写成 NULL。
func TestRealMcpRepoJSONBAndConflict(t *testing.T) {
	db := setupIntDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM mcp_servers WHERE user_id = ?`, userID).Error
	})

	// ---- 创建 + jsonb 往返 ----
	desc := "读取文件"
	enc := "unit-test-ciphertext"
	masked := "Bearer un****téal"
	sv := &McpServer{
		ID:                  idgen.NewID(),
		UserID:              userID,
		Name:                "int-fs",
		Description:         "集成测试",
		Transport:           TransportStreamableHTTP,
		URL:                 "https://mcp.example.com/fs/",
		AuthHeaderEncrypted: &enc,
		AuthHeaderMasked:    &masked,
		Tools: McpToolList{{
			Name:        "read_file",
			Description: &desc,
			InputSchema: []byte(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
		Status:       StatusOK,
		DiscoveredAt: ptrTime(time.Now().UTC().Add(-time.Hour)),
	}
	if err := repo.Create(ctx, sv); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	got, err := repo.GetByID(ctx, userID, sv.ID)
	if err != nil || got == nil {
		t.Fatalf("读回失败: %v %v", got, err)
	}
	if got.URL != "https://mcp.example.com/fs/" {
		t.Fatalf("URL 应原样保存（含路径末尾斜杠）: %q", got.URL)
	}
	if len(got.Tools) != 1 || got.Tools[0].Name != "read_file" || string(got.Tools[0].InputSchema) == "" {
		t.Fatalf("tools jsonb 应原样读回: %+v", got.Tools)
	}
	if got.AuthHeaderEncrypted == nil || *got.AuthHeaderEncrypted != enc {
		t.Fatalf("鉴权头密文应读回: %+v", got.AuthHeaderEncrypted)
	}

	// ---- ExistsName：同用户命中，别人不命中 ----
	if ok, err := repo.ExistsName(ctx, userID, "int-fs"); err != nil || !ok {
		t.Fatalf("同名应存在: %v %v", ok, err)
	}
	if ok, _ := repo.ExistsName(ctx, idgen.NewID(), "int-fs"); ok {
		t.Fatal("其它用户不应命中")
	}

	// ---- 并发重名：唯一索引 23505 归一成 errNameConflict（13601），不是 500 ----
	dup := &McpServer{ID: idgen.NewID(), UserID: userID, Name: "int-fs", Transport: TransportSSE, URL: "https://mcp.example.com/x", Status: StatusNeverConnected}
	err = repo.Create(ctx, dup)
	if err == nil {
		t.Fatal("同用户重名应报错")
	}
	if err != errNameConflict {
		t.Fatalf("Create 应把 23505 归一成 errNameConflict（13601）: %v", err)
	}

	// ---- 还没发现过工具（nil）也要写成 JSON 数组：列上有数组约束，写成 null
	// 会被拒；空切片同理。只有真库能测出来，假仓储与 DryRun 看不到约束 ----
	empty := &McpServer{ID: idgen.NewID(), UserID: userID, Name: "int-empty", Transport: TransportStreamableHTTP, URL: "https://mcp.example.com/e", Status: StatusNeverConnected}
	if err := repo.Create(ctx, empty); err != nil {
		t.Fatalf("未发现工具时创建失败: %v", err)
	}
	if e, err := repo.GetByID(ctx, userID, empty.ID); err != nil || len(e.Tools) != 0 {
		t.Fatalf("nil tools 应写成空数组并读回为空: %+v %v", e, err)
	}

	// ---- 列级发现更新：只动发现列，配置列不动；失败路径不清 discovered_at ----
	before := time.Now().UTC()
	keepDesc := "改过的描述"
	cp := *got
	cp.Description = keepDesc
	if err := repo.Save(ctx, &cp); err != nil {
		t.Fatalf("Save 失败: %v", err)
	}
	newErr := "发现超时（超过 15 秒）"
	if err := repo.UpdateDiscoverResult(ctx, userID, sv.ID, McpToolList{}, StatusError, &newErr, nil); err != nil {
		t.Fatalf("列级更新失败: %v", err)
	}
	after, err := repo.GetByID(ctx, userID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Description != keepDesc || after.URL != sv.URL || after.AuthHeaderEncrypted == nil {
		t.Fatalf("配置列不应被列级更新触碰: %+v", after)
	}
	if after.Status != StatusError || after.LastError == nil || *after.LastError != newErr {
		t.Fatalf("发现列应更新: status=%s last_error=%v", after.Status, after.LastError)
	}
	if after.DiscoveredAt == nil || after.DiscoveredAt.Before(before.Add(-2*time.Hour)) {
		t.Fatalf("失败路径不应清空 discovered_at: %v", after.DiscoveredAt)
	}
	if len(after.Tools) != 0 {
		t.Fatalf("tools 应被替换: %+v", after.Tools)
	}

	// ---- 成功路径：nil 的 last_error 写成 NULL，discovered_at 刷新 ----
	now := time.Now().UTC()
	if err := repo.UpdateDiscoverResult(ctx, userID, sv.ID, sv.Tools, StatusOK, nil, &now); err != nil {
		t.Fatalf("成功路径更新失败: %v", err)
	}
	okState, err := repo.GetByID(ctx, userID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if okState.Status != StatusOK || okState.LastError != nil || okState.DiscoveredAt == nil {
		t.Fatalf("成功状态应落库且 last_error 为 NULL: %+v", okState)
	}

	// ---- Save 全量更新里的 nil 指针（map 更新路径不能被 nil 打崩）----
	blank := *after
	blank.AuthHeaderEncrypted = nil
	blank.AuthHeaderMasked = nil
	blank.LastError = nil
	if err := repo.Save(ctx, &blank); err != nil {
		t.Fatalf("nil 指针的 Save 不应失败: %v", err)
	}
	final, err := repo.GetByID(ctx, userID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.AuthHeaderEncrypted != nil || final.AuthHeaderMasked != nil || final.LastError != nil {
		t.Fatalf("nil 指针应写成 NULL: %+v", final)
	}
}

// ptrTime 取时间指针（测试辅助）。
func ptrTime(t time.Time) *time.Time { return &t }
