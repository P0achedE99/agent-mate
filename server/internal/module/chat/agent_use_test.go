package chat

import (
	"context"
	"encoding/json"
	"testing"
)

// 供智能体模块删除联动（跨模块 service 接口）的单测：按智能体统计/强制清理
// 会话与消息附件引用检查。走进程内事件中枢（redis 为 nil 只投递本进程）。

func TestCountConversationsByAgent(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if _, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID}); err != nil {
			t.Fatalf("新建会话失败: %v", err)
		}
	}
	// 其他用户与智能体的会话不计入
	if _, err := svc.Create(ctx, testOtherID, CreateRequest{AgentID: testAgentID}); err != nil {
		t.Fatalf("新建他人会话失败: %v", err)
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testID(88)}); err != nil {
		t.Fatalf("新建其他智能体会话失败: %v", err)
	}

	n, err := svc.CountConversationsByAgent(ctx, testUserID, testAgentID)
	if err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if n != 3 {
		t.Fatalf("该智能体下的会话数应为 3，得到 %d", n)
	}
}

// registerActiveGen 在进程内活动登记表里挂一个假生成，模拟「会话正在生成回答」。
func registerActiveGen(t *testing.T, svc *Service, userID, conversationID string) {
	t.Helper()
	ok := svc.actives.register(&activeGen{
		conversationID: conversationID,
		userID:         userID,
		stop:           make(chan struct{}),
	})
	if !ok {
		t.Fatalf("登记活动生成失败（会话 %s 冲突）", conversationID)
	}
	t.Cleanup(func() { svc.actives.stopByConversation(conversationID) })
}

func TestDeleteByAgentSkipsGeneratingAndBroadcasts(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	cDel1, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, Title: "删一"})
	cDel2, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, Title: "删二"})
	cGen, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, Title: "生成中"})
	// 每个待删会话挂一条消息与一条反馈，验证清理范围
	for i, c := range []ConversationDTO{cDel1, cDel2} {
		m := &Message{ID: testID(600 + i), ConversationID: c.ID, UserID: testUserID,
			Role: RoleAssistant, Content: "回答", Status: StatusCompleted}
		if err := st.InsertMessage(ctx, m); err != nil {
			t.Fatalf("插入消息失败: %v", err)
		}
		if err := st.UpsertFeedback(ctx, &MessageFeedback{MessageID: m.ID, UserID: testUserID, Rating: RatingLike}); err != nil {
			t.Fatalf("插入反馈失败: %v", err)
		}
	}
	// 其他用户同名智能体的会话不应被波及
	cOther, _ := svc.Create(ctx, testOtherID, CreateRequest{AgentID: testAgentID, Title: "他人的"})

	registerActiveGen(t, svc, testUserID, cGen.ID)

	sub, err := svc.Events().Subscribe(ctx, testUserID, "")
	if err != nil {
		t.Fatalf("订阅同步通道失败: %v", err)
	}
	defer sub.Close()

	deleted, generating, err := svc.DeleteByAgent(ctx, testUserID, testAgentID)
	if err != nil {
		t.Fatalf("按智能体删除失败: %v", err)
	}
	if deleted != 2 || generating != 1 {
		t.Fatalf("应删除 2 个、跳过 1 个生成中，得到 (%d, %d)", deleted, generating)
	}

	// 被删会话连同消息与反馈一起消失
	for i, c := range []ConversationDTO{cDel1, cDel2} {
		if got, _ := st.GetConversation(ctx, testUserID, c.ID); got != nil {
			t.Fatalf("会话 %s 应已删除", c.ID)
		}
		if len(st.msgsInConv(c.ID)) != 0 {
			t.Fatalf("会话 %s 的消息应已删除", c.ID)
		}
		if _, ok := st.feedbacks[testID(600+i)]; ok {
			t.Fatalf("会话 %s 的消息反馈应已删除", c.ID)
		}
	}
	// 生成中的会话保留
	if got, _ := st.GetConversation(ctx, testUserID, cGen.ID); got == nil {
		t.Fatalf("生成中的会话不应被强删")
	}
	// 其他用户的会话不受影响
	if got, _ := st.GetConversation(ctx, testOtherID, cOther.ID); got == nil {
		t.Fatalf("其他用户的会话不应被删除")
	}

	// 每个被删会话都广播了 conversation.updated（action=deleted）
	seen := map[string]string{}
	for len(seen) < 2 {
		select {
		case f := <-sub.C:
			if f.Type != "conversation.updated" {
				continue
			}
			// Data 的底层类型随 JSON 库版本不同（[]byte / jsontext.Value），
			// 先过一次 Marshal 归一，不依赖具体类型
			raw, merr := json.Marshal(f.Data)
			if merr != nil {
				t.Fatalf("conversation.updated 归一失败: %v", merr)
			}
			var d conversationUpdatedData
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatalf("conversation.updated 解析失败: %v", err)
			}
			seen[d.ConversationID] = d.Action
		default:
			t.Fatalf("应收到 2 条删除同步事件，只收到 %d 条", len(seen))
		}
	}
	for _, c := range []ConversationDTO{cDel1, cDel2} {
		if seen[c.ID] != "deleted" {
			t.Fatalf("会话 %s 的同步事件 action 应为 deleted，得到 %q", c.ID, seen[c.ID])
		}
	}
}

func TestDeleteByAgentEmpty(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	deleted, generating, err := svc.DeleteByAgent(context.Background(), testUserID, testID(99))
	if err != nil {
		t.Fatalf("无会话时删除失败: %v", err)
	}
	if deleted != 0 || generating != 0 {
		t.Fatalf("无会话时应返回 (0, 0)，得到 (%d, %d)", deleted, generating)
	}
}

func TestFileAttached(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	fileID := testID(500)
	m := &Message{ID: testID(501), ConversationID: conv.ID, UserID: testUserID,
		Role: RoleUser, Content: "看图", Status: StatusCompleted,
		Attachments: AttachmentList{{FileID: fileID, FileName: "a.png"}}}
	if err := st.InsertMessage(ctx, m); err != nil {
		t.Fatalf("插入消息失败: %v", err)
	}

	used, err := svc.FileAttached(ctx, testUserID, fileID)
	if err != nil {
		t.Fatalf("查询附件引用失败: %v", err)
	}
	if !used {
		t.Fatalf("文件 %s 应被消息附件引用", fileID)
	}
	// 其他用户的消息不算引用
	used, err = svc.FileAttached(ctx, testOtherID, fileID)
	if err != nil {
		t.Fatalf("查询他人附件引用失败: %v", err)
	}
	if used {
		t.Fatalf("其他用户不应命中附件引用")
	}
	// 不存在的文件不命中
	used, _ = svc.FileAttached(ctx, testUserID, testID(999))
	if used {
		t.Fatalf("不存在的文件不应命中附件引用")
	}
}

// msgsInConv 收集假仓储里某会话的全部消息（测试断言用）。
func (f *fakeStore) msgsInConv(conversationID string) []*Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*Message
	for _, m := range f.msgs {
		if m.ConversationID == conversationID {
			out = append(out, m)
		}
	}
	return out
}
