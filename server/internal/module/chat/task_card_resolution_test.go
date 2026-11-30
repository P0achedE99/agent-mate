// task_card_resolution_test.go 是确认卡片已答状态回写的用例（第三轮追加）：
// 回答成功（批准 / 拒绝）与超时兜底生效时，发起对话里那张卡片消息的
// resolution 填上、actions 置空；重复回答（409）不再更新。
package chat

import (
	"context"
	"testing"
)

func seedConfirmCard(t *testing.T, svc *Service) (taskCardRef, string) {
	t.Helper()
	st := svc.st
	dedupe := "task_confirm:t1:call_w"
	m := &Message{
		ID:             testID(700),
		ConversationID: testID(701),
		UserID:         testUserID,
		Role:           RoleAssistant,
		Content:        "子任务执行中遇到了需要你确认的敏感操作",
		Origin:         OriginTask,
		Status:         StatusCompleted,
		Card:           CardMap{"type": "task_confirm", "task_id": "t1", "call_id": "call_w", "tool_name": "mcp_write", "actions": []string{"approve", "reject"}},
		DedupeKey:      &dedupe,
	}
	if err := st.InsertMessage(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	ref := taskCardRef{ConversationID: m.ConversationID, MessageID: m.ID, TaskID: "t1"}
	return ref, dedupe
}

func TestConfirmCardResolutionWriteback(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ref, _ := seedConfirmCard(t, svc)

	// 批准：resolution=approved、actions 清空
	svc.updateTaskConfirmCardByRef(context.Background(), testUserID, ref, CardResolutionApproved)
	m, err := st.GetMessageInConversation(context.Background(), ref.ConversationID, ref.MessageID)
	if err != nil || m == nil {
		t.Fatal(err)
	}
	if m.Card["resolution"] != CardResolutionApproved {
		t.Fatalf("批准后 resolution 应为 approved: %+v", m.Card)
	}
	if acts, _ := m.Card["actions"].([]string); len(acts) != 0 {
		t.Fatalf("批准后 actions 应为空: %+v", m.Card["actions"])
	}

	// 拒绝：resolution=rejected
	ref2, _ := seedConfirmCard(t, svc)
	svc.updateTaskConfirmCardByRef(context.Background(), testUserID, ref2, CardResolutionRejected)
	m2, _ := st.GetMessageInConversation(context.Background(), ref2.ConversationID, ref2.MessageID)
	if m2.Card["resolution"] != CardResolutionRejected {
		t.Fatalf("拒绝后 resolution 应为 rejected: %+v", m2.Card)
	}

	// 超时：resolution=expired
	ref3, _ := seedConfirmCard(t, svc)
	svc.updateTaskConfirmCardByRef(context.Background(), testUserID, ref3, CardResolutionExpired)
	m3, _ := st.GetMessageInConversation(context.Background(), ref3.ConversationID, ref3.MessageID)
	if m3.Card["resolution"] != CardResolutionExpired {
		t.Fatalf("超时后 resolution 应为 expired: %+v", m3.Card)
	}
}
