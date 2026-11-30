package registry

import (
	"context"
	"testing"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
)

// chat_imagegen_gateway_test.go：生图模块的会话归属校验网关
//（imagegenConversationGateway）的角色判定——只有目标会话里的助手消息才
// 算通过；不存在/不属于本人/不在该会话里一律 false 且不区分原因；会话 ID
// 的非规范写法（大写等）按规范化后的 UUID 比较。store 只重写 GetMessage
// 一条读路径（内嵌 *chat.Repo 满足 chat 未导出的 store 接口，不连数据库）。

// roleStore 是只实现 GetMessage 的最小 chat store。
type roleStore struct {
	*chat.Repo
	msg *chat.Message
}

func (s *roleStore) GetMessage(_ context.Context, _, _ string) (*chat.Message, error) {
	if s.msg == nil {
		return nil, nil
	}
	m := *s.msg
	return &m, nil
}

func newRoleChatService(msg *chat.Message) *chat.Service {
	return chat.NewService(&roleStore{Repo: chat.NewRepo(nil), msg: msg},
		nil, nil, nil, nil, nil, nil, nil, nil, zerolog.Nop(), nil)
}

func TestImagegenGatewayAssistantMessageRole(t *testing.T) {
	ctx := context.Background()
	conv := "01960000-0000-7000-8000-00000000e001"
	asstID := "01960000-0000-7000-8000-00000000e002"
	userID := "01960000-0000-7000-8000-00000000000a"

	gw := imagegenConversationGateway{inner: newRoleChatService(&chat.Message{
		ID: asstID, ConversationID: conv, UserID: userID, Role: chat.RoleAssistant,
	})}

	// 助手消息：通过
	ok, err := gw.AssistantMessage(ctx, userID, conv, asstID)
	if err != nil || !ok {
		t.Fatalf("助手消息应通过: %v %v", ok, err)
	}

	// 会话 ID 大写写法：规范化后比较，仍通过（此前按字符串比较会误判不归属）
	ok, err = gw.AssistantMessage(ctx, userID, "01960000-0000-7000-8000-00000000E001", asstID)
	if err != nil || !ok {
		t.Fatalf("会话 ID 大写写法应规范化后命中: %v %v", ok, err)
	}

	// 用户消息（如本轮提问）：角色判定不通过
	userGw := imagegenConversationGateway{inner: newRoleChatService(&chat.Message{
		ID: asstID, ConversationID: conv, UserID: userID, Role: chat.RoleUser,
	})}
	if ok, _ := userGw.AssistantMessage(ctx, userID, conv, asstID); ok {
		t.Fatal("用户消息不应通过角色判定")
	}

	// 消息不存在：false 且不报错（404 视为不通过）
	missing := imagegenConversationGateway{inner: newRoleChatService(nil)}
	if ok, err := missing.AssistantMessage(ctx, userID, conv, asstID); ok || err != nil {
		t.Fatalf("消息不存在应 false/nil: %v %v", ok, err)
	}

	// 会话对不上（消息挂在别的会话）：false 且不报错
	other := imagegenConversationGateway{inner: newRoleChatService(&chat.Message{
		ID: asstID, ConversationID: "01960000-0000-7000-8000-00000000e009", UserID: userID, Role: chat.RoleAssistant,
	})}
	if ok, err := other.AssistantMessage(ctx, userID, conv, asstID); ok || err != nil {
		t.Fatalf("会话对不上应 false/nil: %v %v", ok, err)
	}
}
