package chat

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// ---- 自动起标题：默认标题被替换 ----

func TestTitleReplacesDefaultTitle(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	model := &fakeModel{chatReply: "周末出行规划"}
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }
	ctx := context.Background()

	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	// 素材：第一条用户消息与第一条助手消息
	u := Message{ID: testID(6001), ConversationID: conv.ID, UserID: testUserID, Role: RoleUser, Content: "帮我规划周末出行", Status: StatusCompleted}
	a := Message{ID: testID(6002), ConversationID: conv.ID, UserID: testUserID, Role: RoleAssistant, Content: "好的，先确定目的地和天数。", Status: StatusCompleted}
	_ = st.InsertMessage(ctx, &u)
	_ = st.InsertMessage(ctx, &a)

	body, _ := json.Marshal(titleTask{ConversationID: conv.ID, UserID: testUserID})
	if err := svc.HandleTitleTask(ctx, body); err != nil {
		t.Fatalf("标题任务失败: %v", err)
	}
	if got := st.conv(conv.ID).Title; got != "周末出行规划" {
		t.Fatalf("默认标题应被替换，得到 %q", got)
	}
	// 模型只被调用一次（非流式）
	if model.calls.Load() != 1 {
		t.Fatalf("模型应调用一次，得到 %d", model.calls.Load())
	}
	// 广播 conversation.updated（进程内 hub 投递，不断言内容，只验证不报错）
	// 队列里不应再有标题任务
	if len(mq.published[TitleQueue]) != 0 {
		t.Fatal("标题任务不应再次派发")
	}
}

// ---- 非默认标题不被覆盖 ----

func TestTitleKeepsCustomTitle(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	model := &fakeModel{chatReply: "不该出现的标题"}
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }
	ctx := context.Background()

	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, Title: "用户起的名字"})
	body, _ := json.Marshal(titleTask{ConversationID: conv.ID, UserID: testUserID})
	if err := svc.HandleTitleTask(ctx, body); err != nil {
		t.Fatalf("标题任务不应失败: %v", err)
	}
	if got := st.conv(conv.ID).Title; got != "用户起的名字" {
		t.Fatalf("自定义标题不应被覆盖，得到 %q", got)
	}
	if model.calls.Load() != 0 {
		t.Fatal("标题已是自定义值时不应调用模型")
	}
}

// ---- 消费者失败返回错误让消息重试 ----

func TestTitleConsumerFailureReturnsError(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	model := &fakeModel{chatErr: context.DeadlineExceeded}
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }
	ctx := context.Background()

	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	u := Message{ID: testID(6003), ConversationID: conv.ID, UserID: testUserID, Role: RoleUser, Content: "问题", Status: StatusCompleted}
	a := Message{ID: testID(6004), ConversationID: conv.ID, UserID: testUserID, Role: RoleAssistant, Content: "回答", Status: StatusCompleted}
	_ = st.InsertMessage(ctx, &u)
	_ = st.InsertMessage(ctx, &a)

	body, _ := json.Marshal(titleTask{ConversationID: conv.ID, UserID: testUserID})
	if err := svc.HandleTitleTask(ctx, body); err == nil {
		t.Fatal("模型失败时应返回错误让消息重试")
	}
	// 失败后标题保持默认
	if got := st.conv(conv.ID).Title; got != DefaultTitle {
		t.Fatalf("失败后标题不应变化，得到 %q", got)
	}

	// 损坏的消息体：直接丢弃（返回 nil），不无限重试
	if err := svc.HandleTitleTask(ctx, []byte("{bad json")); err != nil {
		t.Fatalf("损坏消息体应丢弃而非重试: %v", err)
	}
	// 会话不存在：跳过
	body2, _ := json.Marshal(titleTask{ConversationID: testID(7777), UserID: testUserID})
	if err := svc.HandleTitleTask(ctx, body2); err != nil {
		t.Fatalf("会话不存在应跳过: %v", err)
	}
}

// ---- 标题清洗：超长截断、去引号、只取第一行 ----

func TestSanitizeTitle(t *testing.T) {
	cases := []struct{ in, want string }{
		{"周末出行规划", "周末出行规划"},
		{"  带空格的标题  ", "带空格的标题"},
		{"\"引号包裹\"", "引号包裹"},
		{"第一行\n解释说明不该出现", "第一行"},
		{"一二三四五六七八九十百千万", "一二三四五六七八九十百千"}, // 12 字截断
		{"", ""},
	}
	for _, c := range cases {
		if got := sanitizeTitle(c.in); got != c.want {
			t.Fatalf("sanitizeTitle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// ---- 成功问答后派发标题任务（且标题已是自定义值时不派发） ----

func TestGenerationDispatchesTitleTask(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	model := scriptNormal("回答内容")
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	_ = svc.SendMessage(ctx, testUserID, conv.ID, SendInput{Content: "你好"}, "", sinkOK)
	waitFor(t, 2*time.Second, func() bool { return len(mq.published[TitleQueue]) == 1 })
	var task titleTask
	if err := json.Unmarshal(mq.published[TitleQueue][0], &task); err != nil || task.ConversationID != conv.ID || task.UserID != testUserID {
		t.Fatalf("标题任务内容不对: %s", mq.published[TitleQueue][0])
	}

	// 自定义标题的会话：不派发
	conv2, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, Title: "已有标题"})
	_ = svc.SendMessage(ctx, testUserID, conv2.ID, SendInput{Content: "你好"}, "", sinkOK)
	waitFor(t, 2*time.Second, func() bool { return st.firstAssistantMsg() != nil })
	time.Sleep(100 * time.Millisecond)
	if len(mq.published[TitleQueue]) != 1 {
		t.Fatalf("自定义标题不应派发标题任务，得到 %d", len(mq.published[TitleQueue]))
	}
}
