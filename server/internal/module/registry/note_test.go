package registry

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
)

// note_test.go：note 注册文件的用例——定义能被 Definitions() 收录、Order
// 为 196；从消息存笔记的归属网关（noteConversationGateway）的角色判定与
// 正文读取——只有目标会话里的助手消息才返回正文，不存在/不属于本人/
// 不在该会话里一律 false 且不区分原因。store 复用 chat_imagegen_gateway_test.go
// 的 roleStore（只重写 GetMessage 一条读路径，不连数据库）。

func TestNoteDefinitionShape(t *testing.T) {
	reset(t)
	Register(noteDefinition())
	defs := Definitions()
	if len(defs) != 1 {
		t.Fatalf("应登记 1 个定义，得到 %d", len(defs))
	}
	if defs[0].Name != "note" {
		t.Fatalf("模块名应为 note，得到 %q", defs[0].Name)
	}
	if defs[0].Order != 196 {
		t.Fatalf("Order 应为 196，得到 %d", defs[0].Order)
	}
	if defs[0].Server == nil {
		t.Fatal("Server 装配函数不应为空")
	}
}

func TestNoteGatewayAssistantMessageContent(t *testing.T) {
	ctx := context.Background()
	conv := "01960000-0000-7000-8000-00000000e011"
	asstID := "01960000-0000-7000-8000-00000000e012"
	userID := "01960000-0000-7000-8000-00000000000a"
	content := "这是助手给出的回答正文。"

	gw := noteConversationGateway{inner: newRoleChatService(&chat.Message{
		ID: asstID, ConversationID: conv, UserID: userID, Role: chat.RoleAssistant, Content: content,
	})}

	// 助手消息：返回正文
	got, ok, err := gw.AssistantMessageContent(ctx, userID, conv, asstID)
	if err != nil || !ok || got != content {
		t.Fatalf("助手消息应返回正文: %q %v %v", got, ok, err)
	}

	// 会话 ID 大写写法：规范化后比较，仍通过
	if _, ok, err = gw.AssistantMessageContent(ctx, userID, "01960000-0000-7000-8000-00000000E011", asstID); err != nil || !ok {
		t.Fatalf("会话 ID 大写写法应规范化后命中: %v %v", ok, err)
	}

	// 用户消息（如本轮提问）：角色判定不通过
	userGw := noteConversationGateway{inner: newRoleChatService(&chat.Message{
		ID: asstID, ConversationID: conv, UserID: userID, Role: chat.RoleUser, Content: content,
	})}
	if got, ok, _ := userGw.AssistantMessageContent(ctx, userID, conv, asstID); ok || got != "" {
		t.Fatal("用户消息不应通过角色判定")
	}

	// 消息不存在：false 且不报错（404 视为不通过）
	missing := noteConversationGateway{inner: newRoleChatService(nil)}
	if _, ok, err := missing.AssistantMessageContent(ctx, userID, conv, asstID); ok || err != nil {
		t.Fatalf("消息不存在应 false/nil: %v %v", ok, err)
	}

	// 会话对不上（消息挂在别的会话）：false 且不报错
	other := noteConversationGateway{inner: newRoleChatService(&chat.Message{
		ID: asstID, ConversationID: "01960000-0000-7000-8000-00000000e019", UserID: userID, Role: chat.RoleAssistant,
	})}
	if _, ok, err := other.AssistantMessageContent(ctx, userID, conv, asstID); ok || err != nil {
		t.Fatalf("会话对不上应 false/nil: %v %v", ok, err)
	}
}
