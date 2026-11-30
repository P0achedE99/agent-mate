package chat

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// 接线审查修复的会话侧用例：智能体记忆开关切换时的抽取水位推进，以及
// GetConversation 带出智能体级开关（抽取执行前复核用）。

// TestGetConversationCarriesAgentMemorySwitch GetConversation 要带出会话
// 所属智能体的记忆开关：智能体关闭记忆后仍可能有已排队的抽取任务，抽取
// 侧靠这个字段跳过它们。
func TestGetConversationCarriesAgentMemorySwitch(t *testing.T) {
	st := newFakeStore()
	ctx := context.Background()
	conv := seedMemoryConv(t, st, testID(8200), true)

	memOff := false
	ag := &fakeAgents{profile: AgentProfile{ID: testAgentID, MemoryEnabled: &memOff}}
	svc := newMemoryTestService(t, st, nil, zerolog.Nop())
	svc.agents = ag

	got, err := svc.GetConversation(ctx, testUserID, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AgentMemoryEnabled == nil || *got.AgentMemoryEnabled {
		t.Fatalf("应带出智能体级开关 false: %v", got.AgentMemoryEnabled)
	}

	// 对照组：智能体开启（nil 按开启）时字段为 nil 或 true
	ag2 := &fakeAgents{profile: AgentProfile{ID: testAgentID}}
	st2 := newFakeStore()
	svc2 := newMemoryTestService(t, st2, nil, zerolog.Nop())
	svc2.agents = ag2
	conv2 := seedMemoryConv(t, st2, testID(8201), true)
	got2, err := svc2.GetConversation(ctx, testUserID, conv2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.AgentMemoryEnabled != nil && *got2.AgentMemoryEnabled == false {
		t.Fatalf("开启的智能体不应带出 false: %v", got2.AgentMemoryEnabled)
	}
}

// TestPushMemoryWatermarksForAgent 水位推进：该智能体全部会话的水位推到
// 各自最新一条消息、在途标记与领取时间清掉；其他智能体的会话不动。
func TestPushMemoryWatermarksForAgent(t *testing.T) {
	st := newFakeStore()
	ctx := context.Background()
	agentA := testID(8210)
	agentB := testID(8211)

	convA := seedMemoryConvForAgent(t, st, testID(8220), true, agentA)
	seedIdleMessage(t, st, convA.ID, testID(8230))
	seedIdleMessage(t, st, convA.ID, testID(8231)) // 最新一条
	// 已领取在途的任务也要被清掉（智能体关闭后该任务靠幂等检查跳过）
	convA.MemoryExtractScheduledUntil = &[]string{testID(8230)}[0]
	claimedAt := time.Now().UTC()
	convA.MemoryExtractClaimedAt = &claimedAt
	if err := st.UpdateConversation(ctx, convA, map[string]any{
		"memory_extract_scheduled_until": *convA.MemoryExtractScheduledUntil,
		"memory_extract_claimed_at":      claimedAt,
	}); err != nil {
		t.Fatal(err)
	}
	// 另一个智能体的会话：不应被动
	convB := seedMemoryConvForAgent(t, st, testID(8221), true, agentB)
	seedIdleMessage(t, st, convB.ID, testID(8239))

	svc := newMemoryTestService(t, st, nil, zerolog.Nop())
	affected, err := svc.PushMemoryWatermarksForAgent(ctx, agentA)
	if err != nil {
		t.Fatal(err)
	}
	if affected != 1 {
		t.Fatalf("应影响 1 个会话: %d", affected)
	}
	got := st.conv(convA.ID)
	if got.MemoryExtractedUntil == nil || *got.MemoryExtractedUntil != testID(8231) {
		t.Fatalf("水位应推到最新一条消息: %v", got.MemoryExtractedUntil)
	}
	if got.MemoryExtractScheduledUntil != nil || got.MemoryExtractClaimedAt != nil {
		t.Fatalf("在途标记与领取时间应清掉: %v %v", got.MemoryExtractScheduledUntil, got.MemoryExtractClaimedAt)
	}
	// 其他智能体的会话不动
	gotB := st.conv(convB.ID)
	if gotB.MemoryExtractedUntil != nil {
		t.Fatalf("其他智能体的会话不应被推进: %v", gotB.MemoryExtractedUntil)
	}
	// 非法 ID：0 行、不报错（不打到数据库）
	if n, err := svc.PushMemoryWatermarksForAgent(ctx, "not-a-uuid"); err != nil || n != 0 {
		t.Fatalf("非法 ID 应 0 行: %d %v", n, err)
	}
}
