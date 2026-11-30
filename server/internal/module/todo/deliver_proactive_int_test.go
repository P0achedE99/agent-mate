// 提醒回到对话（T1）的集成测试：真实 PostgreSQL（全量迁移）。验证
// source_conversation_id 在真实仓储（手写列清单）下的写入、读回与投递链路
// 不受新列影响。环境变量与 integration_test.go 相同：AGENTMATE_TEST_PG_DSN。
package todo

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// TestIntDeliverReminderWithSourceConversation 对话里创建的待办（带来源
// 会话）走真实 PG 的完整投递：站内通知成功后主动消息带上来源会话 ID，
// source_conversation_id 在读回与 MarkSent（saveColumns 全量更新）后保留。
func TestIntDeliverReminderWithSourceConversation(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, cstLoc)

	notify := &fakeNotifier{}
	gw := &fakeProactiveGateway{}
	svc := NewService(NewRepo(db), notify, nil, zerolog.Nop())
	svc.SetProactive(gw)
	svc.now = func() time.Time { return now }

	// 对话工具经装配层创建的形态：带来源会话 ID
	intUser := idgen.NewID()
	sourceConv := idgen.NewID()
	remind := now.Add(-time.Minute)
	dto, err := svc.Create(ctx, intUser, TaskCreateRequest{
		Title:                "交报告",
		Notes:                "备注内容",
		RemindAt:             FlexRemindAt(remind),
		SourceConversationID: sourceConv,
	}, SourceAgent)
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	// 真实仓储读回：手写列清单包含新列（漏列会在这里暴露）
	got, err := NewRepo(db).GetByIDAny(ctx, dto.ID)
	if err != nil {
		t.Fatalf("读回任务失败: %v", err)
	}
	if got.SourceConversationID == nil || *got.SourceConversationID != sourceConv {
		t.Fatalf("source_conversation_id = %v, 期望 %s", got.SourceConversationID, sourceConv)
	}
	// 手动创建不带来源会话：列保持 NULL
	manual, err := svc.Create(ctx, intUser, TaskCreateRequest{Title: "手动任务"}, SourceManual)
	if err != nil {
		t.Fatalf("创建手动任务失败: %v", err)
	}
	mRow, _ := NewRepo(db).GetByIDAny(ctx, manual.ID)
	if mRow.SourceConversationID != nil {
		t.Fatalf("手动任务的来源会话应为空: %v", mRow.SourceConversationID)
	}

	// 投递：站内通知成功，主动消息带来源会话 ID 与幂等键
	if err := svc.RunDeliveryPass(ctx); err != nil {
		t.Fatalf("投递轮失败: %v", err)
	}
	if notify.count() != 1 {
		t.Fatalf("站内通知次数 = %d, 期望 1", notify.count())
	}
	if len(gw.calls) != 1 {
		t.Fatalf("主动消息条数 = %d, 期望 1", len(gw.calls))
	}
	msg := gw.calls[0]
	if msg.ConversationID != sourceConv {
		t.Fatalf("落点会话 = %s, 期望 %s", msg.ConversationID, sourceConv)
	}
	if msg.DedupeKey == "" || msg.Card["task_id"] != dto.ID {
		t.Fatalf("主动消息字段不对: key=%q card=%v", msg.DedupeKey, msg.Card)
	}
	// MarkSent（全量更新）后来源会话仍在
	sent, _ := NewRepo(db).GetByIDAny(ctx, dto.ID)
	if sent.DeliveryStatus != DeliverySent || sent.SourceConversationID == nil || *sent.SourceConversationID != sourceConv {
		t.Fatalf("投递后任务状态不对: status=%s source=%v", sent.DeliveryStatus, sent.SourceConversationID)
	}
}
