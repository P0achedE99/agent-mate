package chat

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// main_conversation_second_test.go：主对话第二棒的端到端用例（假模型 +
// 假网关，不连任何外部服务）。用户一句话混着待办 / 账目 / 速记 / 定时任务
// 时，模型应拆成四个工具各调用一次、各建一条；来源会话都记为主对话。

// mainAgentFake 实现 MainAgentProvider（主对话缺省智能体 = 测试智能体）。
type mainAgentFake struct{ inner *fakeAgents }

func (m mainAgentFake) MainAgentID(context.Context) (string, error) {
	return m.inner.profile.ID, nil
}

// TestMainConversationFourToolsInOneTurn 一句话拆四条：todo_manage /
// expense_manage / voice_note_manage / automation_manage 各被调用一次，
// 来源会话都是主对话；系统提示词带主对话说明（含速记与自动化的分工）。
func TestMainConversationFourToolsInOneTurn(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(30, 20)}
	// run_at 必须是将来的时间：按运行时刻往后推三天生成，写死日期过了那一刻用例就会失效
	runAt := time.Now().In(time.FixedZone("CST", 8*3600)).Add(72 * time.Hour).Truncate(time.Minute)
	model.script = [][]llmtypes.StreamEvent{
		{ // 第一轮：四个工具各调用一次
			llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-1", Name: agentToolExpenseManage,
				Arguments: `{"action":"add","amount":32,"note":"买牛奶"}`}),
			llmtypes.ToolCallComplete(1, llmtypes.ToolCall{ID: "call-2", Name: agentToolTodoManage,
				Arguments: `{"action":"create","title":"交房租","remind_at":"2026-11-29T09:00:00+08:00"}`}),
			llmtypes.ToolCallComplete(2, llmtypes.ToolCall{ID: "call-3", Name: agentToolVoiceNoteManage,
				Arguments: `{"action":"create","text":"这家店不错记一下"}`}),
			llmtypes.ToolCallComplete(3, llmtypes.ToolCall{ID: "call-4", Name: agentToolAutomationManage,
				Arguments: fmt.Sprintf(`{"action":"create","name":"取快递","prompt":"提醒用户去取快递","run_at":"%s"}`, runAt.Format(time.RFC3339))}),
		},
		{ // 第二轮：一句话告诉用户每一条记到了哪里
			llmtypes.ContentDelta("都记好了"),
			llmtypes.FinishEvent(llmtypes.FinishStop, nil),
		},
	}
	_, ag, _, _, _ := defaultFakes()
	h := newStreamHarnessWithAgents(t, model, ag)
	svc := h.svc
	todo := &fakeTodoOps{completeOut: map[string]TodoTaskView{}}
	finance := &fakeFinanceOps{}
	note := &fakeVoiceNoteOps{}
	automation := &fakeAutomationOps{}
	svc.todoOps = todo
	svc.financeOps = finance
	svc.voiceNoteOps = note
	svc.automationOps = automation
	svc.SetMainAgents(mainAgentFake{inner: ag})

	// 主对话（取或建）：四个工具的来源会话都应是它
	main, err := svc.MainConversation(context.Background(), testUserID)
	if err != nil {
		t.Fatalf("创建主对话失败: %v", err)
	}

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+main.ID+"/messages",
		`{"content":"买牛奶花了 32，明天记得交房租，这家店不错记一下，后天下午三点提醒我去取快递"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")
	if len(frames) == 0 {
		t.Fatal("应有事件")
	}

	// 四个网关各被调用一次，且都带主对话的会话 ID 作为来源
	waitFor(t, 2*time.Second, func() bool {
		todo.mu.Lock()
		defer todo.mu.Unlock()
		finance.mu.Lock()
		defer finance.mu.Unlock()
		note.mu.Lock()
		defer note.mu.Unlock()
		automation.mu.Lock()
		defer automation.mu.Unlock()
		return len(todo.creates) == 1 && len(finance.adds) == 1 && len(note.creates) == 1 && len(automation.creates) == 1
	})
	todo.mu.Lock()
	if len(todo.creates) != 1 {
		t.Fatalf("待办应建一条: %d", len(todo.creates))
	}
	if todo.createUsers[0] != testUserID {
		t.Fatalf("待办应带用户: %q", todo.createUsers[0])
	}
	todo.mu.Unlock()

	finance.mu.Lock()
	if len(finance.adds) != 1 || finance.adds[0].AmountMinor != 3200 {
		t.Fatalf("账目应建一条（32 元）: %+v", finance.adds)
	}
	finance.mu.Unlock()

	note.mu.Lock()
	if len(note.creates) != 1 || note.creates[0].Text != "这家店不错记一下" {
		t.Fatalf("速记应建一条: %+v", note.creates)
	}
	if note.creates[0].SourceConversationID != main.ID {
		t.Fatalf("速记应记主对话为来源: %q vs %q", note.creates[0].SourceConversationID, main.ID)
	}
	note.mu.Unlock()

	automation.mu.Lock()
	if len(automation.creates) != 1 {
		t.Fatalf("一次性自动化应建一条: %+v", automation.creates)
	}
	in := automation.creates[0]
	if in.RunAt == nil || !in.RunAt.Equal(runAt) {
		t.Fatalf("应走一次性路径: %+v", in)
	}
	if in.ConversationID != main.ID {
		t.Fatalf("自动化应记主对话为结果落点: %q vs %q", in.ConversationID, main.ID)
	}
	automation.mu.Unlock()

	// 回答里模型能拿到四个工具的结果（模型据此一句话复述）
	sawResult := 0
	for _, f := range frames {
		if f.Name == "tool.result" {
			sawResult++
		}
	}
	if sawResult != 4 {
		t.Fatalf("应有 4 个 tool.result 事件: %d", sawResult)
	}
	// 收尾落库：四条工具调用记录都在助手消息上
	waitFor(t, 2*time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusCompleted && len(m.ToolCalls) == 4
	})
}

// TestMainConversationNoteCoversSecondWave 系统提示词的主对话说明覆盖
// 第二棒：混合语句拆条、速记与自动化工具、一次性任务、系统插入的自动化
// 结果消息的看待方式。
func TestMainConversationNoteCoversSecondWave(t *testing.T) {
	for _, want := range []string{
		"voice_note_manage", "automation_manage", "拆成几条",
		"只做一次", "automation_run", "origin 为 reminder",
	} {
		if !strings.Contains(mainConversationNote, want) {
			t.Fatalf("主对话说明缺 %q: %q", want, mainConversationNote)
		}
	}
}
