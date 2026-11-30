package chat

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// fakeAvatarOps 是 AgentAvatarGen 的假实现：记录调用并按脚本返回。
type fakeAvatarOps struct {
	outcome AgentAvatarOutcome
	err     error

	calls int
	agent string
	conv  string
	msg   string
	promt string
}

func (f *fakeAvatarOps) GenerateFromConversation(_ context.Context, _, agentID, conversationID, messageID, prompt string) (AgentAvatarOutcome, error) {
	f.calls++
	f.agent, f.conv, f.msg, f.promt = agentID, conversationID, messageID, prompt
	return f.outcome, f.err
}

// avatarChannelOK 覆盖 ResolveToolChannel 让「生图渠道可用」成立（内嵌的
// fakeChannels 其余方法照旧）。
type avatarChannelOK struct{ *fakeChannels }

func (avatarChannelOK) ResolveToolChannel(_ context.Context, _, _ string) (ChatModelResolution, error) {
	r := ChatModelResolution{ProviderID: "prov-img", ModelID: "img-model"}
	return r, nil
}

// runAvatarRound 跑一轮带 agent_avatar 装配探针的生成，返回运行器实际收到
// 的工具名清单。
func runAvatarRound(t *testing.T, mutate func(st *fakeStore, ag *fakeAgents, ch *fakeChannels, fl *fakeFiles, mq *fakeMQ, svc *Service)) []string {
	t.Helper()
	model := scriptNormal("好的。")
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }
	if mutate != nil {
		mutate(st, ag, ch, fl, mq, svc)
	}
	var captured []string
	svc.toolsHook = func(tools []agentkit.Tool) {
		for _, tl := range tools {
			captured = append(captured, tl.Name())
		}
		sort.Strings(captured)
	}
	conv, err := svc.Create(context.Background(), testUserID, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SendMessage(context.Background(), testUserID, conv.ID, SendInput{Content: "给我换个头像"}, "", sinkOK); err != nil {
		t.Fatalf("发送失败: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return model.calls.Load() >= 1 })
	if len(captured) == 0 {
		t.Fatal("toolsHook 应捕获到运行器实际收到的工具表")
	}
	return captured
}

// avatarWired 是三个条件全成立的装配：自建智能体勾选 image_generation、
// 生图渠道可用、网关已接线。
func avatarWired(ops *fakeAvatarOps) func(*fakeStore, *fakeAgents, *fakeChannels, *fakeFiles, *fakeMQ, *Service) {
	return func(_ *fakeStore, ag *fakeAgents, _ *fakeChannels, _ *fakeFiles, _ *fakeMQ, svc *Service) {
		ag.profile.EnabledTools = []string{"image_generation"}
		svc.avatarOps = ops
		svc.channels = avatarChannelOK{fakeChannels: svc.channels.(*fakeChannels)}
	}
}

// TestAgentAvatarProvisioned 三个条件同时满足时工具装配。
func TestAgentAvatarProvisioned(t *testing.T) {
	tools := runAvatarRound(t, avatarWired(&fakeAvatarOps{}))
	if !hasName(tools, agentAvatarToolName) {
		t.Fatalf("条件齐备时应装配 agent_avatar，实际 %v", tools)
	}
}

// TestAgentAvatarNotProvisionedBuiltin 内置智能体不提供。
func TestAgentAvatarNotProvisionedBuiltin(t *testing.T) {
	tools := runAvatarRound(t, func(_ *fakeStore, ag *fakeAgents, _ *fakeChannels, _ *fakeFiles, _ *fakeMQ, svc *Service) {
		ag.profile.EnabledTools = []string{"image_generation"}
		ag.profile.IsBuiltin = true
		svc.avatarOps = &fakeAvatarOps{}
		svc.channels = avatarChannelOK{fakeChannels: svc.channels.(*fakeChannels)}
	})
	if hasName(tools, agentAvatarToolName) {
		t.Fatalf("内置智能体不应装配 agent_avatar，实际 %v", tools)
	}
}

// TestAgentAvatarNotProvisionedNoToolFlag 智能体没勾 image_generation 不提供。
func TestAgentAvatarNotProvisionedNoToolFlag(t *testing.T) {
	tools := runAvatarRound(t, func(_ *fakeStore, ag *fakeAgents, _ *fakeChannels, _ *fakeFiles, _ *fakeMQ, svc *Service) {
		ag.profile.EnabledTools = []string{}
		svc.avatarOps = &fakeAvatarOps{}
		svc.channels = avatarChannelOK{fakeChannels: svc.channels.(*fakeChannels)}
	})
	if hasName(tools, agentAvatarToolName) {
		t.Fatalf("未勾选 image_generation 不应装配 agent_avatar，实际 %v", tools)
	}
}

// TestAgentAvatarNotProvisionedNoChannel 生图渠道不可用不提供。
func TestAgentAvatarNotProvisionedNoChannel(t *testing.T) {
	tools := runAvatarRound(t, func(_ *fakeStore, ag *fakeAgents, _ *fakeChannels, _ *fakeFiles, _ *fakeMQ, svc *Service) {
		ag.profile.EnabledTools = []string{"image_generation"}
		svc.avatarOps = &fakeAvatarOps{}
		// fakeChannels.ResolveToolChannel 恒返回错误：渠道不可用
	})
	if hasName(tools, agentAvatarToolName) {
		t.Fatalf("生图渠道不可用不应装配 agent_avatar，实际 %v", tools)
	}
}

// runAvatarToolCall 跑一轮「模型调用 agent_avatar → 再收尾」的生成，返回
// 假网关与第二轮上下文。
func runAvatarToolCall(t *testing.T, ops *fakeAvatarOps) (*fakeAvatarOps, string) {
	t.Helper()
	model := &fakeModel{usage: llmTypesUsage(9, 9)}
	model.script = [][]llmtypes.StreamEvent{
		{
			llmtypes.MessageStart("fake-chat-model"),
			llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-1", Name: agentAvatarToolName,
				Arguments: `{"prompt":"a blue robot avatar"}`}),
			llmtypes.FinishEvent(llmtypes.FinishToolCalls, nil),
		},
		{
			llmtypes.MessageStart("fake-chat-model"),
			llmtypes.ContentDelta("头像已经处理好。"),
			llmtypes.FinishEvent(llmtypes.FinishStop, nil),
		},
	}
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }
	avatarWired(ops)(st, ag, ch, fl, mq, svc)
	conv, err := svc.Create(context.Background(), testUserID, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SendMessage(context.Background(), testUserID, conv.ID, SendInput{Content: "帮我生成个头像"}, "", sinkOK); err != nil {
		t.Fatalf("发送失败: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return model.calls.Load() >= 2 })
	// 第二轮上下文拼接起来断言（lastSeenMsgs 的分段顺序不做假设）
	var sb strings.Builder
	for _, m := range model.lastSeenMsgs() {
		sb.WriteString(m.Content)
		sb.WriteString("\n")
	}
	return ops, sb.String()
}

// TestAgentAvatarExecApplied 同步窗口内换上：网关收到会话与消息挂载，第二
// 轮上下文带「已换上」说明。
func TestAgentAvatarExecApplied(t *testing.T) {
	ops := &fakeAvatarOps{outcome: AgentAvatarOutcome{Applied: true, JobID: "job-1", FileID: "file-1"}}
	got, second := runAvatarToolCall(t, ops)
	if got.calls != 1 || got.agent != testAgentID || got.conv == "" || got.msg == "" {
		t.Fatalf("网关应收到智能体与会话/消息挂载，实际 %+v", got)
	}
	if got.promt != "a blue robot avatar" {
		t.Fatalf("网关应收到原始描述，实际 %q", got.promt)
	}
	if !strings.Contains(second, "新头像已生成并换上") {
		t.Fatalf("第二轮上下文应带换上说明，实际 %q", second)
	}
}

// TestAgentAvatarExecPending 超时：说明改为「后台继续、自动换上」。
func TestAgentAvatarExecPending(t *testing.T) {
	ops := &fakeAvatarOps{outcome: AgentAvatarOutcome{JobID: "job-2"}}
	_, second := runAvatarToolCall(t, ops)
	if !strings.Contains(second, "仍在生成中") || !strings.Contains(second, "自动换上") {
		t.Fatalf("超时应说明后台继续并自动换上，实际 %q", second)
	}
}

// TestAgentAvatarExecFailed 失败：上游原因交给模型转达。
func TestAgentAvatarExecFailed(t *testing.T) {
	ops := &fakeAvatarOps{err: errs.New(11205, 404, "该能力还没有可用的服务渠道")}
	_, second := runAvatarToolCall(t, ops)
	if !strings.Contains(second, "该能力还没有可用的服务渠道") {
		t.Fatalf("失败原因应进入第二轮上下文，实际 %q", second)
	}
}

// execAvatarParams 构造工具执行的最小 genParams（直调 execAgentAvatar 用）。
func execAvatarParams(ops *fakeAvatarOps) (*Service, *genParams, *callCounter) {
	_, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(nil, ag, ch, fl, mq, nil)
	avatarWired(ops)(nil, ag, ch, fl, mq, svc)
	p := &genParams{
		userID:         testUserID,
		conversationID: testID(7),
		assistantMsgID: testID(8),
		agent:          &AgentProfile{ID: testAgentID, IsBuiltin: false},
		genImages:      newGeneratedImages(),
	}
	return svc, p, &callCounter{limit: agentAvatarToolMaxCalls}
}

// TestAgentAvatarExecDuplicateCallDenied 一轮内第二次调用被每轮计数拦下
// （并行调用也共用同一计数器，锁内判定）。
func TestAgentAvatarExecDuplicateCallDenied(t *testing.T) {
	ops := &fakeAvatarOps{outcome: AgentAvatarOutcome{Applied: true, JobID: "j", FileID: "f"}}
	svc, p, guard := execAvatarParams(ops)
	args := json.RawMessage(`{"prompt":"a blue robot"}`)
	if _, err := svc.execAgentAvatar(context.Background(), p, guard, args); err != nil {
		t.Fatalf("第一次调用应放行: %v", err)
	}
	_, err := svc.execAgentAvatar(context.Background(), p, guard, args)
	if err == nil || !strings.Contains(err.Error(), "次数已达上限") {
		t.Fatalf("第二次调用应被拦下，实际 %v", err)
	}
}

// TestAgentAvatarExecRateLimitedCopy 限速命中（10006）时的工具文案：
// 明确让模型转达「每小时 5 次、稍后再试」。
func TestAgentAvatarExecRateLimitedCopy(t *testing.T) {
	ops := &fakeAvatarOps{err: errs.New(10006, 429, "生成头像的次数已达上限（每小时 5 次），请稍后再试")}
	svc, p, guard := execAvatarParams(ops)
	_, err := svc.execAgentAvatar(context.Background(), p, guard, json.RawMessage(`{"prompt":"a cat"}`))
	if err == nil || !strings.Contains(err.Error(), "每小时 5 次") {
		t.Fatalf("限速文案应透出每小时 5 次，实际 %v", err)
	}
}
