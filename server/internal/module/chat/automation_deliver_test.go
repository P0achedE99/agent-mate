package chat

import (
	"context"
	"strings"
	"testing"
)

// automation_deliver_test.go：自动化结果回对话（主对话第二棒）的落点解析
// 与幂等用例（假仓储，不连数据库）。
//
//	来源会话还在且未归档 → 回来源会话；
//	来源会话删除 / 归档 → 落到用户的主对话（没有会顺手建）；
//	同一 run 重复投递 → 会话内 dedupe_key 幂等，只落一条。

// deliverHarness 构造带主对话网关的服务与一条来源会话。
func deliverHarness(t *testing.T) (*Service, *fakeStore, string) {
	t.Helper()
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.SetMainAgents(mainAgentFake{inner: ag})
	src, err := svc.Create(context.Background(), testUserID, CreateRequest{AgentID: testAgentID, Title: "来源会话"})
	if err != nil {
		t.Fatalf("建来源会话失败: %v", err)
	}
	return svc, st, src.ID
}

func deliverInput(runID string) AutomationRunDelivery {
	return AutomationRunDelivery{
		AutomationID:   testID(7601),
		AutomationName: "取快递",
		RunID:          runID,
		Status:         "success",
		Content:        "已提醒用户去取快递。",
	}
}

// TestDeliverAutomationRunToSource 来源会话还在：消息以助手身份落在来源
// 会话，来源标记 automation、卡片 automation_run、幂等键 automation_run:<run_id>。
func TestDeliverAutomationRunToSource(t *testing.T) {
	svc, st, srcID := deliverHarness(t)

	dto, err := svc.DeliverAutomationRun(context.Background(), testUserID, srcID, deliverInput("run-1"))
	if err != nil {
		t.Fatalf("投递失败: %v", err)
	}
	if dto.ConversationID != srcID {
		t.Fatalf("应落在来源会话: %s vs %s", dto.ConversationID, srcID)
	}
	if dto.Origin != OriginAutomation || dto.Role != RoleAssistant {
		t.Fatalf("应是助手身份的自动化来源消息: %+v", dto)
	}
	if card := dto.Card; card == nil || card["type"] != "automation_run" {
		t.Fatalf("卡片应是 automation_run: %+v", dto.Card)
	}
	m, err := st.GetMessageByDedupeKey(context.Background(), srcID, "automation_run:run-1")
	if err != nil || m == nil {
		t.Fatalf("幂等键应落库: %v %v", m, err)
	}
}

// TestDeliverAutomationRunFallbackMain 来源会话删除后落到主对话（没有会
// 顺手建一个）；归档的来源会话同样回主对话。
func TestDeliverAutomationRunFallbackMain(t *testing.T) {
	svc, _, srcID := deliverHarness(t)

	// 删除来源会话
	if err := svc.Delete(context.Background(), testUserID, srcID); err != nil {
		t.Fatalf("删除来源会话失败: %v", err)
	}
	dto, err := svc.DeliverAutomationRun(context.Background(), testUserID, srcID, deliverInput("run-2"))
	if err != nil {
		t.Fatalf("投递失败: %v", err)
	}
	main, err := svc.MainConversation(context.Background(), testUserID)
	if err != nil {
		t.Fatalf("取主对话失败: %v", err)
	}
	if dto.ConversationID != main.ID {
		t.Fatalf("来源没了应落主对话: %s vs %s", dto.ConversationID, main.ID)
	}
	if dto.ConversationID == srcID {
		t.Fatal("不得落进已删除的会话")
	}

	// 归档的来源会话同样回主对话
	src2, err := svc.Create(context.Background(), testUserID, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatal(err)
	}
	archived := true
	if _, err := svc.Update(context.Background(), testUserID, src2.ID, UpdateRequest{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	dto2, err := svc.DeliverAutomationRun(context.Background(), testUserID, src2.ID, deliverInput("run-3"))
	if err != nil {
		t.Fatalf("投递失败: %v", err)
	}
	if dto2.ConversationID != main.ID {
		t.Fatalf("归档的来源会话应落主对话: %s", dto2.ConversationID)
	}
}

// TestDeliverAutomationRunDedupe 重复投递同一 run 不重复发：同键消息复用
// 首次落库的那条（幂等键在会话内唯一）。
func TestDeliverAutomationRunDedupe(t *testing.T) {
	svc, st, srcID := deliverHarness(t)

	first, err := svc.DeliverAutomationRun(context.Background(), testUserID, srcID, deliverInput("run-9"))
	if err != nil {
		t.Fatalf("首次投递失败: %v", err)
	}
	again, err := svc.DeliverAutomationRun(context.Background(), testUserID, srcID, deliverInput("run-9"))
	if err != nil {
		t.Fatalf("重复投递失败: %v", err)
	}
	if again.ID != first.ID {
		t.Fatalf("重复投递应复用同一条消息: %s vs %s", again.ID, first.ID)
	}
	n := st.countMsgs(func(m *Message) bool {
		return m.ConversationID == srcID && m.DedupeKey != nil && *m.DedupeKey == "automation_run:run-9"
	})
	if n != 1 {
		t.Fatalf("同键消息应只有一条: %d", n)
	}
}

// TestProactiveAutomationContentFallback 正文兜底：空正文按终态给一句中文
// 说明（PostProactive 拒绝空正文，兜底保证投递不失败）。
func TestProactiveAutomationContentFallback(t *testing.T) {
	in := AutomationRunDelivery{AutomationName: "晨报", Status: "failed"}
	if got := proactiveAutomationContent(in); got == "" || !strings.Contains(got, "晨报") {
		t.Fatalf("失败兜底应带名称: %q", got)
	}
	in.Status = "success"
	if got := proactiveAutomationContent(in); got == "" || !strings.Contains(got, "晨报") {
		t.Fatalf("成功兜底应带名称: %q", got)
	}
}
