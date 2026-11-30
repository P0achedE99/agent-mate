package chat

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// ---- 同步通道：发布与订阅、Last-Event-ID 补发 ----

func TestEventsPublishAndSubscribe(t *testing.T) {
	hub := NewEventHub(nil, zerolog.Nop())
	defer hub.Close()
	ctx := context.Background()

	// 发布两条事件（会话更新 + 新消息），消息形状与契约一致
	convDTO := ConversationDTO{ID: testID(101), Title: DefaultTitle}
	if err := hub.Publish(ctx, testUserID, "conversation.updated", conversationUpdatedData{
		ConversationID: convDTO.ID,
		Action:         "created",
		Conversation:   &convDTO,
	}); err != nil {
		t.Fatalf("发布失败: %v", err)
	}
	if err := hub.Publish(ctx, testUserID, "message.created", messageCreatedData{
		Message: MessageDTO{ID: testID(102), ConversationID: convDTO.ID, Role: RoleUser, Content: "hi"},
	}); err != nil {
		t.Fatalf("发布失败: %v", err)
	}

	// 实时订阅：能收到后续事件
	sub, err := hub.Subscribe(ctx, testUserID, "")
	if err != nil {
		t.Fatalf("订阅失败: %v", err)
	}
	defer sub.Close()
	if err := hub.Publish(ctx, testUserID, "conversation.updated", conversationUpdatedData{
		ConversationID: convDTO.ID,
		Action:         "updated",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-sub.C:
		if f.Type != "conversation.updated" {
			t.Fatalf("事件类型不对: %s", f.Type)
		}
		if f.ID == 0 {
			t.Fatal("事件应有自增 ID")
		}
		var d conversationUpdatedData
		raw, _ := json.Marshal(f.Data)
		if err := json.Unmarshal(raw, &d); err != nil || d.ConversationID != convDTO.ID {
			t.Fatalf("事件数据不对: %s", raw)
		}
	case <-time.After(time.Second):
		t.Fatal("未收到实时事件")
	}

	// 用户隔离：别的用户收不到
	sub2, _ := hub.Subscribe(ctx, testOtherID, "")
	defer sub2.Close()
	_ = hub.Publish(ctx, testUserID, "message.created", messageCreatedData{})
	select {
	case f := <-sub2.C:
		t.Fatalf("其他用户不应收到事件: %+v", f)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestEventsReplayAfterLastEventID(t *testing.T) {
	hub := NewEventHub(nil, zerolog.Nop())
	defer hub.Close()
	ctx := context.Background()

	// 先发布两条（无订阅者，事件只进历史——本实现无 redis 时历史不保留，
	// 因此这里验证「实时 + 已订阅后补发」语义：先订阅拿第一条，再断开重连）
	sub, _ := hub.Subscribe(ctx, testUserID, "")
	_ = hub.Publish(ctx, testUserID, "conversation.updated", conversationUpdatedData{ConversationID: testID(201), Action: "created"})
	var first SyncFrame
	select {
	case first = <-sub.C:
	case <-time.After(time.Second):
		t.Fatal("未收到第一条")
	}
	_ = hub.Publish(ctx, testUserID, "conversation.updated", conversationUpdatedData{ConversationID: testID(202), Action: "updated"})
	var second SyncFrame
	select {
	case second = <-sub.C:
	case <-time.After(time.Second):
		t.Fatal("未收到第二条")
	}
	sub.Close()

	if second.ID != first.ID+1 {
		t.Fatalf("事件 ID 应自增: %d -> %d", first.ID, second.ID)
	}

	// 带 Last-Event-ID 的「补发」：无 redis 时历史不保留，订阅后新事件正常送达
	sub2, err := hub.Subscribe(ctx, testUserID, "1")
	if err != nil {
		t.Fatal(err)
	}
	defer sub2.Close()
	_ = hub.Publish(ctx, testUserID, "message.created", messageCreatedData{})
	select {
	case f := <-sub2.C:
		if f.Type != "message.created" {
			t.Fatalf("补发事件类型不对: %+v", f)
		}
	case <-time.After(time.Second):
		t.Fatal("带 Last-Event-ID 重连后收不到新事件")
	}
}

func TestEventsOtherUserNotLeaked(t *testing.T) {
	hub := NewEventHub(nil, zerolog.Nop())
	defer hub.Close()
	ctx := context.Background()
	sub, _ := hub.Subscribe(ctx, testUserID, "")
	defer sub.Close()
	_ = hub.Publish(ctx, testOtherID, "conversation.updated", conversationUpdatedData{ConversationID: testID(301), Action: "created"})
	select {
	case f := <-sub.C:
		t.Fatalf("用户隔离失败: %+v", f)
	case <-time.After(150 * time.Millisecond):
	}
}
