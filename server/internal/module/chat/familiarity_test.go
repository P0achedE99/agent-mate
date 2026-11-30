// familiarity_test.go 覆盖上下文里的熟悉度事实行：正常渲染、位置（记忆块
// 之后、当前时间之前）、会话级关记忆时省略记忆子句、无头运行跳过、失败
// 与超时的降级、未接线时无副作用，以及交流量统计在假仓储上的明确报错。
package chat

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeFacts 是 FamiliaritySource 的假实现：返回预置数字或错误，并记录调用
// 参数（校验 user / agent 的透传）。
type fakeFacts struct {
	conv, msgs, mems int64
	err              error
	calls            int
	userID, agentID  string
}

// errFactsBoom 是假实现的统一错误（不指向任何真实故障）。
var errFactsBoom = context.DeadlineExceeded

func (f *fakeFacts) ContextFacts(_ context.Context, userID, agentID string) (int64, int64, int64, error) {
	f.calls++
	f.userID, f.agentID = userID, agentID
	if f.err != nil {
		return 0, 0, 0, f.err
	}
	return f.conv, f.msgs, f.mems, nil
}

// seedFamiliarityMessages 与 TestBuildContextAssembly 同构的历史。
func seedFamiliarityMessages(t *testing.T, st *fakeStore, convID string) {
	t.Helper()
	seedMessages(t, st, convID, func(n int) Message {
		switch n {
		case 1:
			return Message{ID: testID(4001), Role: RoleUser, Content: "第一个问题"}
		case 2:
			return Message{ID: testID(4002), Role: RoleAssistant, Content: "第一个回答"}
		case 3:
			return Message{ID: testID(4003), Role: RoleUser, Content: "第二个问题"}
		}
		return Message{}
	})
}

// blockingFacts 阻塞到调用方的 ctx 取消才返回（ctx.Err() 原样上抛），
// 模拟窄接口挂起不响应——超时降级分支的真用例。
type blockingFacts struct {
	calls  int32
	gotCtx context.Context
}

func (f *blockingFacts) ContextFacts(ctx context.Context, _, _ string) (int64, int64, int64, error) {
	atomic.AddInt32(&f.calls, 1)
	f.gotCtx = ctx
	<-ctx.Done()
	return 0, 0, 0, ctx.Err()
}

// factLineParams 构造一条带历史链的 genParams（与 TestBuildContextAssembly
// 同构），按需覆写记忆开关与无头标记。
func factLineParams(ag *fakeAgents, convID string) genParams {
	return genParams{
		userID: testUserID, conversationID: convID,
		userMsgID: testID(4003),
		userText:  "第二个问题",
		anchorID:  testID(4002),
		agent:     &ag.profile,
	}
}

// TestBuildContextFamiliarityFactLine 事实行渲染：内容正确、位置在记忆块
// 之后与当前时间之前，参数透传给窄接口。
func TestBuildContextFamiliarityFactLine(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	facts := &fakeFacts{conv: 3, msgs: 42, mems: 7}
	svc.SetFamiliaritySource(facts)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	seedFamiliarityMessages(t, st, conv.ID)

	p := factLineParams(ag, conv.ID)
	p.memoryEnabled = true // 会话级与智能体级都开记忆，事实行带「记得 N 条」
	// 召回两条记忆：校验事实行在记忆块之后
	p.memories = []Recalled{
		{ID: "m1", Type: "preference", Content: "用户偏好简洁的回复"},
		{ID: "m2", Type: "event", Content: "下周三要交周报"},
	}
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatalf("组装上下文失败: %v", err)
	}
	system := msgs[0].Content
	if facts.calls != 1 {
		t.Fatalf("ContextFacts 应恰好调用一次，得到 %d", facts.calls)
	}
	if facts.userID != testUserID || facts.agentID != testAgentID {
		t.Fatalf("参数透传不对: user=%q agent=%q", facts.userID, facts.agentID)
	}
	want := "你与该用户已交流 3 次会话、42 条消息，记得 7 条关于用户的事"
	if !contains(system, want) {
		t.Fatalf("系统提示词应包含熟悉度事实行 %q: %s", want, system)
	}
	// 位置：记忆块之后、当前时间之前
	memIdx := strings.Index(system, "关于用户的已知信息")
	factIdx := strings.Index(system, want)
	timeIdx := strings.Index(system, "当前时间：")
	if memIdx < 0 || factIdx < 0 || timeIdx < 0 {
		t.Fatalf("区块缺失: mem=%d fact=%d time=%d", memIdx, factIdx, timeIdx)
	}
	if memIdx >= factIdx || factIdx >= timeIdx {
		t.Fatalf("事实行应在记忆块之后、当前时间之前: mem=%d fact=%d time=%d", memIdx, factIdx, timeIdx)
	}
}

// TestFamiliarityFactLineSessionMemoryOff 会话级关闭记忆：本轮没有记忆注入，
// 「记得 N 条」不成立，只保留会话与消息两个数字（避免模型照着召回不到的
// 数字编造）。
func TestFamiliarityFactLineSessionMemoryOff(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	facts := &fakeFacts{conv: 3, msgs: 42, mems: 7}
	svc.SetFamiliaritySource(facts)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	seedFamiliarityMessages(t, st, conv.ID)

	p := factLineParams(ag, conv.ID)
	p.memoryEnabled = false // 会话级开关关闭（与智能体级取与）
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatalf("组装上下文失败: %v", err)
	}
	system := msgs[0].Content
	if facts.calls != 1 {
		t.Fatalf("ContextFacts 应恰好调用一次，得到 %d", facts.calls)
	}
	if !contains(system, "你与该用户已交流 3 次会话、42 条消息") {
		t.Fatalf("关记忆时事实行应保留会话与消息数: %s", system)
	}
	if contains(system, "记得") {
		t.Fatalf("关记忆时不应有「记得 N 条」子句: %s", system)
	}
}

// TestFamiliarityFactLineHeadless 无头运行（自动化、子 agent 任务、任务汇报）
// 不附事实行，也不发起查询。
func TestFamiliarityFactLineHeadless(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	facts := &fakeFacts{conv: 3, msgs: 42, mems: 7}
	svc.SetFamiliaritySource(facts)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	seedFamiliarityMessages(t, st, conv.ID)

	p := factLineParams(ag, conv.ID)
	p.memoryEnabled = true
	p.headless = true
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatalf("组装上下文失败: %v", err)
	}
	if facts.calls != 0 {
		t.Fatalf("无头运行不应查询熟悉度，得到 %d 次", facts.calls)
	}
	if contains(msgs[0].Content, "已交流") {
		t.Fatalf("无头运行不应附事实行: %s", msgs[0].Content)
	}
}

// TestFamiliarityFactLineTimeout 窄接口挂起不响应：约 800ms 预算到点后降级
// 返回、无事实行，且只调用了一次（下游收到取消）。
func TestFamiliarityFactLineTimeout(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	facts := &blockingFacts{}
	svc.SetFamiliaritySource(facts)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	seedFamiliarityMessages(t, st, conv.ID)

	p := factLineParams(ag, conv.ID)
	p.memoryEnabled = true
	start := time.Now()
	msgs, err := svc.buildContext(ctx, p)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("查询挂起不应中断生成: %v", err)
	}
	if contains(msgs[0].Content, "已交流") {
		t.Fatalf("超时后不应附事实行: %s", msgs[0].Content)
	}
	if n := atomic.LoadInt32(&facts.calls); n != 1 {
		t.Fatalf("ContextFacts 应恰好调用一次，得到 %d", n)
	}
	if facts.gotCtx == nil || facts.gotCtx.Err() == nil {
		t.Fatalf("下游应收到取消（超时收口），得到 ctx=%v err=%v", facts.gotCtx, facts.gotCtx)
	}
	// 预算 800ms：给调度留余量，低于一半说明根本没等（假实现坏掉），高于
	// 2.5 倍说明超时没生效
	if elapsed < 400*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("超时降级应约 800ms 返回，实际 %v", elapsed)
	}
}

// TestFamiliarityFactLineDegraded 查询失败时省略事实行，生成照常进行。
func TestFamiliarityFactLineDegraded(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.SetFamiliaritySource(&fakeFacts{err: errFactsBoom})
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	seedFamiliarityMessages(t, st, conv.ID)

	p := factLineParams(ag, conv.ID)
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatalf("查询失败不应中断生成: %v", err)
	}
	if contains(msgs[0].Content, "已交流") {
		t.Fatalf("查询失败时不应附事实行: %s", msgs[0].Content)
	}
}

// TestFamiliarityFactLineNotWired 窄接口未接线：无事实行、无副作用。
func TestFamiliarityFactLineNotWired(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil) // 不注入 FamiliaritySource
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	seedFamiliarityMessages(t, st, conv.ID)

	p := factLineParams(ag, conv.ID)
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatalf("未接线不应报错: %v", err)
	}
	if contains(msgs[0].Content, "已交流") {
		t.Fatalf("未接线时不应附事实行: %s", msgs[0].Content)
	}
}

// TestAgentUsageStatsStoreNotImplemented 假仓储未实现交流量统计时应明确报错，
// 不静默返回全零（与使用画像聚合的口径一致）。
func TestAgentUsageStatsStoreNotImplemented(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	if _, err := svc.AgentUsageStats(context.Background(), testUserID, testAgentID); err == nil {
		t.Fatal("假仓储未实现交流量统计应报错")
	} else if !contains(errs.From(err).Detail(), "未实现智能体交流量统计") {
		t.Fatalf("错误说明应指出未实现，得到 %v", errs.From(err).Detail())
	}
}

// 编译期断言：假实现满足窄接口。
var (
	_ FamiliaritySource = (*fakeFacts)(nil)
	_ FamiliaritySource = (*blockingFacts)(nil)
)
