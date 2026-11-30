package chat

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 汇合接线（接线点 7）的行为用例：智能体的 memory_enabled 在召回与抽取
// 两侧生效，以及两种渠道提示语各说各的。

// TestRecallSkippedWhenAgentMemoryDisabled 智能体关闭记忆：会话级开关照常
// 打开，召回也不该被调用（会话开关与智能体开关取与）。
func TestRecallSkippedWhenAgentMemoryDisabled(t *testing.T) {
	model := scriptNormal("x")
	ag := &fakeAgents{brief: AgentBriefDTO{ID: testAgentID, Name: "通用助手"}}
	memOff := false
	ag.profile = AgentProfile{
		ID: testAgentID, Name: "通用助手", SystemPrompt: "你是测试助手。",
		MemoryEnabled: &memOff,
	}
	h := newStreamHarnessWithAgents(t, model, ag)
	rec := &fakeRecaller{got: []Recalled{{ID: "m", Type: "profile", Content: "x"}}}
	h.svc.memory = rec
	ctx := context.Background()
	// 会话级记忆显式开启：排除「两个开关都关」的偶然通过
	conv, err := h.svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, MemoryEnabled: boolPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv.ID+"/messages", `{"content":"问"}`, nil)
	stream.readUntil(t, "message.done")
	resp.Body.Close()
	if called, _, _, _ := rec.snapshot(); called != 0 {
		t.Fatalf("智能体关闭记忆时不应调用召回，得到 %d 次", called)
	}
	// 对照组：画像缺省（nil = 开启）时同一会话会正常召回
	ag2 := &fakeAgents{profile: AgentProfile{ID: testAgentID, Name: "通用助手", SystemPrompt: "你是测试助手。"}}
	h2 := newStreamHarnessWithAgents(t, scriptNormal("x"), ag2)
	h2.svc.memory = rec
	conv2, err := h2.svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, MemoryEnabled: boolPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	resp2, stream2 := h2.sendPOST(t, "/api/v1/conversations/"+conv2.ID+"/messages", `{"content":"问"}`, nil)
	stream2.readUntil(t, "message.done")
	resp2.Body.Close()
	if called, _, _, _ := rec.snapshot(); called != 1 {
		t.Fatalf("智能体开启记忆时应正常召回一次，得到 %d 次", called)
	}
}

// TestClaimMemoryExtractionExcludesDisabledAgents 关闭记忆的智能体的会话
// 不被领取（SQL 侧排除，不是领取后释放）；开启的照常领取。
func TestClaimMemoryExtractionExcludesDisabledAgents(t *testing.T) {
	st := newFakeStore()
	ctx := context.Background()
	offAgent := testID(8100)
	onAgent := testID(8101)

	// offAgent 的会话：会话级开关开着、空闲、有消息——但智能体关了记忆
	off := seedMemoryConvForAgent(t, st, testID(8001), true, offAgent)
	seedIdleMessage(t, st, off.ID, testID(8111))
	// onAgent 的会话：条件相同、智能体开着记忆
	on := seedMemoryConvForAgent(t, st, testID(8002), true, onAgent)
	seedIdleMessage(t, st, on.ID, testID(8121))

	ag := &fakeAgents{memoryDisabled: []string{offAgent}}
	svc := newMemoryTestService(t, st, nil, zerolog.Nop())
	svc.agents = ag

	got, err := svc.ClaimMemoryExtractions(ctx, time.Now().UTC().Add(-time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ConversationID != on.ID {
		t.Fatalf("应只领取开启记忆的智能体的会话: %+v", got)
	}
	// 被排除的会话没有被置上在途标记（不是领取后释放）
	c := st.conv(off.ID)
	if c.MemoryExtractScheduledUntil != nil {
		t.Fatalf("被排除的会话不应有在途标记: %+v", c.MemoryExtractScheduledUntil)
	}

	// 排除集为空时的对照：on 已在上一轮被领取（在途），这一轮领到 off，
	// 证明排除只来自智能体开关而不是会话本身的条件
	ag.memoryDisabled = nil
	got, err = svc.ClaimMemoryExtractions(ctx, time.Now().UTC().Add(-time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ConversationID != off.ID {
		t.Fatalf("排除集为空时应领到 off 的会话: %+v", got)
	}
}

// TestClaimMemoryExtractionAbortsOnGatewayError 智能体网关查询失败时本轮
// 不领取（返回错误）：宁可空跑一轮，也不带着空排除集把关闭记忆的会话抽成记忆。
func TestClaimMemoryExtractionAbortsOnGatewayError(t *testing.T) {
	st := newFakeStore()
	ctx := context.Background()
	conv := seedMemoryConv(t, st, testID(8003), true)
	seedIdleMessage(t, st, conv.ID, testID(8131))

	ag := &fakeAgents{memoryErr: errs.ErrInternal}
	svc := newMemoryTestService(t, st, nil, zerolog.Nop())
	svc.agents = ag

	if _, err := svc.ClaimMemoryExtractions(ctx, time.Now().UTC().Add(-time.Minute), 10); err == nil {
		t.Fatal("网关失败时应返回错误而不是照常领取")
	}
	if c := st.conv(conv.ID); c.MemoryExtractScheduledUntil != nil {
		t.Fatalf("失败的本轮不应领取任何会话: %+v", c.MemoryExtractScheduledUntil)
	}
}

// TestResolveChatModelPromptDistinction 两种渠道失败各说各的，都带模型 ID。
func TestResolveChatModelPromptDistinction(t *testing.T) {
	t.Run("模型不在渠道里", func(t *testing.T) {
		ch := &fakeChannels{resolveOK: true}
		ch.resolveErr = ErrModelNotInChannel.WithDetail("模型不在渠道的模型列表中")
		svc := newMemoryTestService(t, newFakeStore(), nil, zerolog.Nop())
		svc.channels = ch
		_, err := svc.resolveChatModel(context.Background(), testUserID, "", "glm-5")
		be := errs.From(err)
		if be.Code != errModelNotInChannel.Code || be.HTTP != http.StatusUnprocessableEntity {
			t.Fatalf("应 422/11516: %d/%d %v", be.Code, be.HTTP, err)
		}
		if !strings.Contains(be.UserMsg, "glm-5") {
			t.Fatalf("提示应指出模型 ID: %q", be.UserMsg)
		}
		if !strings.Contains(be.UserMsg, "渠道") || strings.Contains(be.UserMsg, "添加对话渠道") {
			t.Fatalf("提示不应引导去添加渠道: %q", be.UserMsg)
		}
	})
	t.Run("没有可用渠道", func(t *testing.T) {
		ch := &fakeChannels{resolveOK: false}
		ch.resolveErr = errs.ErrNotFound.WithDetail("没有默认渠道")
		svc := newMemoryTestService(t, newFakeStore(), nil, zerolog.Nop())
		svc.channels = ch
		_, err := svc.resolveChatModel(context.Background(), testUserID, "", "glm-5")
		be := errs.From(err)
		if be.Code != errNoChatChannel.Code {
			t.Fatalf("应是 11502: %d %v", be.Code, err)
		}
		if !strings.Contains(be.UserMsg, "glm-5") || !strings.Contains(be.UserMsg, "服务渠道") {
			t.Fatalf("提示应带模型 ID 并引导到服务渠道: %q", be.UserMsg)
		}
		// 未指定模型时保持缺省文案（现有流式用例断言的原话）
		_, err = svc.resolveChatModel(context.Background(), testUserID, "", "")
		if errs.From(err).UserMsg != errNoChatChannel.UserMsg {
			t.Fatalf("无模型 ID 时应保持缺省提示: %q", errs.From(err).UserMsg)
		}
	})
}

// seedMemoryConvForAgent 造一个指定智能体的会话。
func seedMemoryConvForAgent(t *testing.T, st *fakeStore, id string, enabled bool, agentID string) *Conversation {
	t.Helper()
	now := time.Now().UTC().Add(-time.Hour)
	c := Conversation{ID: id, UserID: testUserID, AgentID: agentID, Title: "记忆会话",
		MemoryEnabled: enabled, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateConversation(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
	return st.conv(id)
}

// seedIdleMessage 给会话补一条已空闲的消息并刷新 last_message_at。
func seedIdleMessage(t *testing.T, st *fakeStore, convID, msgID string) {
	t.Helper()
	ctx := context.Background()
	m := Message{ID: msgID, ConversationID: convID, Role: RoleUser, Content: "内容",
		UserID: testUserID, Status: StatusCompleted, CreatedAt: time.Now().UTC().Add(-2 * time.Hour)}
	_ = st.InsertMessage(ctx, &m)
	tm := time.Now().UTC().Add(-30 * time.Minute)
	conv := st.conv(convID)
	_ = st.UpdateConversation(ctx, conv, map[string]any{"updated_at": tm})
	st.mu.Lock()
	st.convs[convID].LastMessageAt = &tm
	st.mu.Unlock()
}
