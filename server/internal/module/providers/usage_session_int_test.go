package providers

import (
	"context"
	"os"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// usage_session_int_test.go：用量带会话 ID（主对话第二棒的顺手项）在真实
// PostgreSQL 上的链路用例——对话主链路把会话 ID 放进运行 context
// （chat.genRunContext，形状用例在 chat 包），渠道的用量观察者从这里取，
// usage_logs.session_id 落库后，会话费用摘要（usagebill 的 SessionBilling，
// 即 GET /usage/conversations/{id}/summary 的数据源）对普通对话就能聚合出
// token 数。不连任何真实上游：观察者直接喂一条网关调用记录。
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55432/agentmate_t8_main?sslmode=disable' \
//	  go test ./internal/module/providers -run TestRealUsageSessionID
func TestRealUsageSessionID(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过用量会话 ID 集成测试")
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
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}

	userID := idgen.NewID()
	providerID := idgen.NewID()
	sessionID := idgen.NewID() // 普通对话里就是会话 ID
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM usage_logs WHERE user_id = ?`, userID).Error
	})

	rec := usagex.NewRecorder(db, zerolog.Nop())
	svc := NewService(NewRepo(db), nil, rec, zerolog.Nop())
	obs := svc.Observe(providerID)

	// 带用户与会话的调用（对话主链路的形状）：观察者应把会话 ID 落进
	// usage_logs.session_id
	ctx := ctxx.WithSessionID(ctxx.WithUserID(context.Background(), userID), sessionID)
	obs.OnCall(ctx, llm.CallRecord{Kind: llm.KindChat, Model: "fake-chat-model",
		Usage:   &llmtypes.Usage{InputTokens: 11, OutputTokens: 7, TotalTokens: 18},
		Success: true})
	// 不带会话的调用（非对话场景）：session_id 保持 NULL，既有口径不变
	obs.OnCall(ctxx.WithUserID(context.Background(), userID), llm.CallRecord{Kind: llm.KindChat,
		Usage: &llmtypes.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}, Success: true})

	// Close 触发刷写（异步批量落库）
	rec.Close()

	// 会话费用摘要按 session_id 聚合：只有带会话的那一条计入
	billing := usagex.NewBillingStore(db)
	summary, err := billing.SessionBilling(context.Background(), userID, sessionID)
	if err != nil {
		t.Fatalf("会话费用汇总查询失败: %v", err)
	}
	if summary.InputTokens != 11 || summary.OutputTokens != 7 {
		t.Fatalf("会话摘要应聚合带 session_id 的记录（11/7），得到 %d/%d", summary.InputTokens, summary.OutputTokens)
	}
	if summary.UnbilledCalls != 1 {
		t.Fatalf("未计费调用应只有一条: %+v", summary)
	}

	// 无会话的记录不进任何会话的摘要
	other, err := billing.SessionBilling(context.Background(), userID, idgen.NewID())
	if err != nil {
		t.Fatal(err)
	}
	if other.InputTokens != 0 || other.OutputTokens != 0 {
		t.Fatalf("无会话的记录不应被别的会话聚合到: %+v", other)
	}
}
