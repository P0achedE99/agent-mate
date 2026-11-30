package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// history_int_test.go：历史对话问答（I3）的真库集成用例——ILIKE 检索的
// 本人隔离与当前会话排除、窗口读取的边界，都对真实 PostgreSQL 验证
//（假仓储不覆盖 SQL 行为）。环境变量与 setupInt 相同（见 integration_test.go
// 的说明），不设置时跳过。

// TestIntHistoryToolsIsolationAndWindow 检索只回本人、当前会话默认排除、
// 窗口按消息条数截取（前后不足 window 时有多少带多少）。
func TestIntHistoryToolsIsolationAndWindow(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	repo := NewRepo(fx.db)
	otherUser := "01961000-0000-7000-8000-00000000002a"
	now := time.Now().UTC()
	newConv := func(userID, title string) *Conversation {
		c := &Conversation{ID: idgen.NewID(), UserID: userID, AgentID: testAgentID,
			Title: title, CreatedAt: now, UpdatedAt: now}
		if err := repo.CreateConversation(ctx, c); err != nil {
			t.Fatalf("建会话失败: %v", err)
		}
		return c
	}
	newMsg := func(convID, userID, role, content string, offset time.Duration) *Message {
		m := &Message{ID: idgen.NewID(), ConversationID: convID, UserID: userID,
			Role: role, Content: content, Status: StatusCompleted, Origin: OriginChat,
			CreatedAt: now.Add(offset)}
		if err := repo.InsertMessage(ctx, m); err != nil {
			t.Fatalf("插消息失败: %v", err)
		}
		return m
	}
	convCurrent := newConv(intUser, "当前会话")
	convPast := newConv(intUser, "成都攻略")
	convOther := newConv(otherUser, "别人的会话")
	// 过去会话：一对问答；当前会话与别人的会话各一条同词消息
	newMsg(convPast.ID, intUser, RoleUser, "帮我推荐一些成都的美食，火锅串串都要", -2*time.Hour)
	pastAsst := newMsg(convPast.ID, intUser, RoleAssistant, "成都的美食首推火锅和串串香，还有钟水饺。", -119*time.Minute)
	currentMsg := newMsg(convCurrent.ID, intUser, RoleUser, "现在也聊聊成都的美食吧", -time.Minute)
	otherMsg := newMsg(convOther.ID, otherUser, RoleUser, "别人的成都美食记录不应该出现", -3*time.Hour)
	t.Cleanup(func() {
		fx.db.Exec(`DELETE FROM messages WHERE user_id = ?`, otherUser)
		fx.db.Exec(`DELETE FROM conversations WHERE user_id = ?`, otherUser)
	})

	p := &genParams{userID: intUser, conversationID: convCurrent.ID,
		agent: &AgentProfile{ID: testAgentID, EnabledTools: []string{}}}
	search := svcTool(t, fx, p, agentToolHistorySearch)

	// 默认排除当前会话；别人的内容不可见；命中带会话标题、消息 ID 与片段
	out, err := search.Execute(ctx, json.RawMessage(`{"query":"成都的美食"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "成都攻略") || !strings.Contains(out.Content, "火锅串串") {
		t.Fatalf("应命中过去会话并带片段: %q", out.Content)
	}
	if strings.Contains(out.Content, convCurrent.ID) || strings.Contains(out.Content, "现在也聊聊") {
		t.Fatalf("当前会话默认应被排除: %q", out.Content)
	}
	if strings.Contains(out.Content, otherUser) || strings.Contains(out.Content, "别人的成都美食记录") {
		t.Fatalf("别人的消息不可见: %q", out.Content)
	}
	// include_current=true 时当前会话参与
	out, err = search.Execute(ctx, json.RawMessage(`{"query":"成都的美食","include_current":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, convCurrent.ID) || !strings.Contains(out.Content, "现在也聊聊") {
		t.Fatalf("include_current 应纳入当前会话: %q", out.Content)
	}
	// 别人的内容无论参数怎么给都不可见
	out, err = search.Execute(ctx, json.RawMessage(`{"query":"成都的美食","include_current":true}`))
	if err != nil || strings.Contains(out.Content, "别人的成都美食记录") {
		t.Fatalf("别人的消息始终不可见: %v %q", err, out.Content)
	}

	// 窗口读取：锚在首个回答后的第 3 条消息，window=2 → 前后各 2 条 + 锚点。
	// 过去会话只有 2 条消息，直接锚在第 2 条（窗口不足 → 两条都在）。
	read := svcTool(t, fx, p, agentToolHistoryRead)
	out, err = read.Execute(ctx, json.RawMessage(`{"message_id":"`+pastAsst.ID+`","window":6}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "成都攻略") ||
		!strings.Contains(out.Content, "帮我推荐一些成都的美食") ||
		!strings.Contains(out.Content, "成都的美食首推火锅") {
		t.Fatalf("窗口不足时应全量返回并带会话标题: %q", out.Content)
	}

	// 单字查询被拒（与全局搜索的正文口径一致）
	if _, err := search.Execute(ctx, json.RawMessage(`{"query":"成"}`)); err == nil {
		t.Fatal("单字查询应被拒")
	}
	_ = currentMsg
	_ = otherMsg
}

// svcTool 按 genParams 装配指定名字的隐式工具（集成用例的取工具辅助）。
func svcTool(t *testing.T, fx *intFixture, p *genParams, name string) agentkit.Tool {
	t.Helper()
	tools := fx.svc.buildTools(context.Background(), p)
	for _, tl := range tools {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("工具 %s 未装配: %v", name, toolNamesOf(tools))
	return nil
}
