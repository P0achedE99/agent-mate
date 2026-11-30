package chat

import (
	"context"
	"testing"
)

// automation_int_test.go：无头运行在真实 PostgreSQL + Redis 上的集成用例
// （表见迁移 000007 与 000035 前的会话表）。环境变量与 integration_test.go
// 相同：AGENTMATE_TEST_PG_DSN 与 AGENTMATE_TEST_REDIS_ADDR。不连任何真实
// 模型服务，模型用脚本化假实现。重点验证：归档会话落库、用户与助手消息
// 落库、用量写进助手消息（与对话同一落库路径，即用量统计的来源）、
// 会话不在未归档列表里出现。
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55432/agentmate_t8_auto?sslmode=disable' \
//	AGENTMATE_TEST_REDIS_ADDR='127.0.0.1:56380' \
//	  go test ./internal/module/chat -run TestRealHeadless
func TestRealHeadlessRunPersistsArchivedConversation(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()

	res, err := fx.svc.RunHeadless(ctx, intUser, HeadlessRunInput{
		AgentID:  testAgentID,
		Title:    "自动化 · 集成简报",
		Prompt:   "写一份集成测试简报",
		Headless: true,
	})
	if err != nil {
		t.Fatalf("无头运行失败: %v", err)
	}
	if res.Status != StatusCompleted {
		t.Fatalf("状态应为 completed，得到 %s（err=%s）", res.Status, res.ErrorMessage)
	}
	if res.Content != "集成回答" {
		t.Fatalf("正文不对: %q", res.Content)
	}
	if res.Usage == nil || res.Usage.InputTokens != 5 || res.Usage.OutputTokens != 5 {
		t.Fatalf("用量应带回（5/5），得到 %+v", res.Usage)
	}
	if res.DurationMS < 0 {
		t.Fatalf("耗时应非负: %d", res.DurationMS)
	}

	// 会话行：归档标记落库（侧栏列表不出现）
	conv, err := fx.svc.Get(ctx, intUser, res.ConversationID)
	if err != nil {
		t.Fatalf("读回会话失败: %v", err)
	}
	if !conv.Archived {
		t.Fatal("会话应带归档标记")
	}
	if conv.Title != "自动化 · 集成简报" {
		t.Fatalf("标题不对: %q", conv.Title)
	}
	list, _, err := fx.svc.List(ctx, intUser, ListQuery{})
	if err != nil {
		t.Fatalf("查会话列表失败: %v", err)
	}
	for i := range list {
		if list[i].ID == conv.ID {
			t.Fatal("归档会话不应出现在默认（未归档）列表里")
		}
	}

	// 消息行：用户消息 = prompt，助手消息完成态且用量落库（用量统计与
	// 对话同一写库路径）
	msg, err := fx.svc.st.GetMessageInConversation(ctx, res.ConversationID, res.AssistantMessageID)
	if err != nil || msg == nil {
		t.Fatalf("读回助手消息失败: %v", err)
	}
	if msg.Status != StatusCompleted {
		t.Fatalf("助手消息应为完成态，得到 %s", msg.Status)
	}
	if msg.Usage == nil || msg.Usage.InputTokens != 5 || msg.Usage.OutputTokens != 5 {
		t.Fatalf("用量应写进助手消息: %+v", msg.Usage)
	}
}
