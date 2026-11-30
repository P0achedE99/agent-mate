package agents

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeAvatarGen 是 AvatarImageGen 的假实现：Get 的状态按脚本逐个返回，
// onGet 钩子在每次 Get 前触发（测试用它模拟 Worker 回调落头像的时序）。
type fakeAvatarGen struct {
	jobID     string
	statuses  []AvatarJobStatus
	createErr error
	onGet     func()
	// applyStates 是 AvatarJobState 的脚本（按调用逐个取，越界取最后一个）：
	// applied / applyErrMsg 模拟任务行上的落库标记与失败原因。
	applyStates []avatarApplyState

	createAgents []string
	createConvos []string
	createMsgs   []string
	getCalls     int
	applyCalls   int
}

type avatarApplyState struct {
	applied     bool
	applyErrMsg string
}

func (f *fakeAvatarGen) AvatarJobState(_ context.Context, _, _ string) (bool, string, error) {
	f.applyCalls++
	idx := f.applyCalls - 1
	if idx >= len(f.applyStates) {
		idx = len(f.applyStates) - 1
	}
	if idx < 0 {
		return false, "", nil
	}
	return f.applyStates[idx].applied, f.applyStates[idx].applyErrMsg, nil
}

func (f *fakeAvatarGen) CreateForAgent(_ context.Context, _, agentID, _, conversationID, messageID string) (string, error) {
	f.createAgents = append(f.createAgents, agentID)
	f.createConvos = append(f.createConvos, conversationID)
	f.createMsgs = append(f.createMsgs, messageID)
	if f.createErr != nil {
		return "", f.createErr
	}
	return f.jobID, nil
}

func (f *fakeAvatarGen) Get(_ context.Context, _, _ string) (AvatarJobStatus, error) {
	f.getCalls++
	if f.onGet != nil {
		f.onGet()
	}
	idx := f.getCalls - 1
	if idx >= len(f.statuses) {
		idx = len(f.statuses) - 1
	}
	if idx < 0 {
		return AvatarJobStatus{Status: "pending"}, nil
	}
	return f.statuses[idx], nil
}

// fakeLimiter 是 AvatarRateLimiter 的假实现：恒按 allowed/limErr 判定，
// 记录桶名与限额供断言。
type fakeLimiter struct {
	allowed bool
	limErr  error
	buckets []string
	limits  []int
}

func (f *fakeLimiter) Attempt(_ context.Context, bucket string, limit int) (bool, error) {
	f.buckets = append(f.buckets, bucket)
	f.limits = append(f.limits, limit)
	if f.limErr != nil {
		return false, f.limErr
	}
	return f.allowed, nil
}

// fakeNotifier 是 SyncNotifier 的假实现：记录事件。
type fakeNotifier struct {
	userIDs []string
	types   []string
	agents  []string
}

func (f *fakeNotifier) Publish(_ context.Context, userID, eventType string, data any) error {
	f.userIDs = append(f.userIDs, userID)
	f.types = append(f.types, eventType)
	m, _ := data.(map[string]string)
	f.agents = append(f.agents, m["agent_id"])
	return nil
}

// newAvatarGenEnv 组装头像生成编排的测试环境（依赖全部为假实现）。
func newAvatarGenEnv(t *testing.T) (*testEnv, *fakeAvatarGen, *fakeLimiter, *fakeNotifier) {
	t.Helper()
	shortAvatarBudgets(t)
	st := newFakeStore()
	ch := &fakeChannels{resolveDefaultResult: &Channel{ID: "prov-1", Capabilities: []string{capabilityImageGeneration}}}
	files := newThemeFiles()
	svc := NewService(st, ch, files, zerolog.Nop())
	gen := &fakeAvatarGen{jobID: avatarGenJobID}
	lim := &fakeLimiter{allowed: true}
	nt := &fakeNotifier{}
	svc.SetAvatarImageGen(gen)
	svc.SetAvatarRateLimiter(lim)
	svc.SetSyncNotifier(nt)
	return &testEnv{st: st, channels: ch, svc: svc}, gen, lim, nt
}

// shortAvatarBudgets 把等待窗口压到毫秒级（测试不等真实 50 秒）。
func shortAvatarBudgets(t *testing.T) {
	t.Helper()
	ow, os, oa := avatarGenWaitBudget, avatarGenPollStep, avatarApplyWaitBudget
	op := avatarApplyPollStep
	avatarGenWaitBudget, avatarGenPollStep = 40*time.Millisecond, 5*time.Millisecond
	avatarApplyWaitBudget, avatarApplyPollStep = 40*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() {
		avatarGenWaitBudget, avatarGenPollStep = ow, os
		avatarApplyWaitBudget, avatarApplyPollStep = oa, op
	})
}

const (
	avatarGenJobID = "01970000-0000-7000-8000-000000009001"
	avatarGenImgID = "01970000-0000-7000-8000-000000009002"
)

// userBAgentID 造一个 userB 的自建智能体（回调归属不符用例用）。
func userBAgentID(t *testing.T, env *testEnv) string {
	t.Helper()
	bb := &Agent{UserID: userB, Name: "他人智能体", ModelConfig: DefaultModelConfig()}
	if err := env.st.Create(context.Background(), bb); err != nil {
		t.Fatal(err)
	}
	return bb.ID
}

// seedOwnAgent 造一个 userA 的自建智能体（无头像）。
func seedOwnAgent(t *testing.T, env *testEnv, name string) string {
	t.Helper()
	dto, err := env.svc.Create(context.Background(), userA, CreateRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return dto.ID
}

// TestGenerateAvatarPermission 权限口径：内置与别人的智能体一律 404，
// 不区分原因。
func TestGenerateAvatarPermission(t *testing.T) {
	env, _, _, _ := newAvatarGenEnv(t)
	ctx := context.Background()

	for _, agentID := range []string{BuiltinGeneralID, "not-a-uuid"} {
		_, err := env.svc.GenerateAvatar(ctx, userA, agentID, generateAvatarInput{prompt: "一只猫"})
		if errs.From(err).HTTP != 404 {
			t.Fatalf("内置/非法 ID %s 应 404，得到 %v", agentID, err)
		}
	}
	// 直接造一行 userB 的智能体
	bb := &Agent{UserID: userB, Name: "他人智能体", ModelConfig: DefaultModelConfig()}
	if err := env.st.Create(ctx, bb); err != nil {
		t.Fatal(err)
	}
	_, err := env.svc.GenerateAvatar(ctx, userA, bb.ID, generateAvatarInput{prompt: "一只猫"})
	if errs.From(err).HTTP != 404 {
		t.Fatalf("别人的智能体应 404，得到 %v", err)
	}
	_, err = env.svc.GenerateAvatar(ctx, userA, "01970000-0000-7000-8000-00000000dead", generateAvatarInput{prompt: "一只猫"})
	if errs.From(err).HTTP != 404 {
		t.Fatalf("不存在的智能体应 404，得到 %v", err)
	}
}

// TestGenerateAvatarValidation prompt 空白与超长都被拒绝。
func TestGenerateAvatarValidation(t *testing.T) {
	env, _, _, _ := newAvatarGenEnv(t)
	ctx := context.Background()
	id := seedOwnAgent(t, env, "校验")

	_, err := env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "   "})
	if errs.From(err).HTTP != 422 {
		t.Fatalf("空白 prompt 应 422，得到 %v", err)
	}
	long := make([]rune, avatarPromptMaxRunes+1)
	for i := range long {
		long[i] = '描'
	}
	_, err = env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: string(long)})
	if errs.From(err).HTTP != 422 {
		t.Fatalf("超长 prompt 应 422，得到 %v", err)
	}
}

// TestGenerateAvatarRateLimit 限速：拒绝返回 429/10006，桶按用户分、限额 5。
func TestGenerateAvatarRateLimit(t *testing.T) {
	env, _, lim, _ := newAvatarGenEnv(t)
	ctx := context.Background()
	id := seedOwnAgent(t, env, "限速")

	lim.allowed = false
	_, err := env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "一只猫"})
	if errs.From(err).Code != errs.CodeRateLimited {
		t.Fatalf("限速应返回 10006，得到 %v", err)
	}
	if len(lim.buckets) != 1 || lim.buckets[0] != avatarGenBucketPrefix+userA {
		t.Fatalf("限流桶应按用户分，实际 %v", lim.buckets)
	}
	if len(lim.limits) != 1 || lim.limits[0] != avatarGenLimitPerHour {
		t.Fatalf("限额应为每小时 5 次，实际 %v", lim.limits)
	}

	lim.allowed, lim.limErr = true, context.DeadlineExceeded
	_, err = env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "一只猫"})
	if errs.From(err).HTTP != 500 {
		t.Fatalf("限流器故障应按内部错误拒绝，得到 %v", err)
	}
}

// TestGenerateAvatarNoChannel 渠道缺失：透传渠道模块的
// 「该能力还没有可用的服务渠道」（11205）；网关未接线按同一文案明确拒绝。
func TestGenerateAvatarNoChannel(t *testing.T) {
	env, _, _, _ := newAvatarGenEnv(t)
	ctx := context.Background()
	id := seedOwnAgent(t, env, "无渠道")

	noCh := errs.New(11205, 404, "该能力还没有可用的服务渠道")
	env.channels.resolveDefaultErr = noCh
	_, err := env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "一只猫"})
	if errs.From(err).Code != 11205 {
		t.Fatalf("应透传 11205，得到 %v", err)
	}

	// 网关未接线（生产不会出现）：明确拒绝而不是 500
	env.channels.resolveDefaultErr = nil
	env.svc.avatarGen = nil
	_, err = env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "一只猫"})
	if errs.From(err).Code != 11414 {
		t.Fatalf("网关未接线应 11414，得到 %v", err)
	}
}

// TestGenerateAvatarApplied 成功路径：任务成功且 Worker 回调已落头像 →
// Applied + 更新后的智能体（新头像地址与主题色）。
func TestGenerateAvatarApplied(t *testing.T) {
	env, gen, _, nt := newAvatarGenEnv(t)
	ctx := context.Background()
	id := seedOwnAgent(t, env, "成功")

	gen.statuses = []AvatarJobStatus{{Status: "succeeded", FileID: avatarGenImgID}}
	// 模拟 Worker 回调：Get 报告成功前，头像已落到智能体（任务标记随后置位）
	gen.onGet = func() {
		if err := env.svc.ApplyGeneratedAvatar(ctx, userA, id, avatarGenJobID, avatarFileA); err != nil {
			t.Errorf("回调落头像失败: %v", err)
		}
		gen.applyStates = []avatarApplyState{{applied: true}}
	}
	out, err := env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "一只猫"})
	if err != nil {
		t.Fatalf("成功路径不应报错: %v", err)
	}
	if !out.Applied || out.Agent == nil {
		t.Fatalf("应 Applied 且带更新后的智能体，得到 %+v", out)
	}
	if out.FileID != avatarGenImgID || out.JobID != avatarGenJobID {
		t.Fatalf("结局应带任务与文件 ID，得到 %+v", out)
	}
	if out.Agent.AvatarFileID == nil || *out.Agent.AvatarFileID == "" {
		t.Fatal("更新后的智能体应带新头像文件 ID")
	}
	if out.Agent.ThemeColor == nil {
		t.Fatal("更新后的智能体应带主题色")
	}
	if gen.createAgents[0] != id {
		t.Fatalf("生图任务应带智能体目标，实际 %v", gen.createAgents)
	}
	if len(nt.types) != 1 || nt.types[0] != "agent.updated" || nt.agents[0] != id || nt.userIDs[0] != userA {
		t.Fatalf("应发一次 agent.updated，实际 %+v", nt)
	}
}

// TestGenerateAvatarPendingTimeout 超时：任务一直 pending → 不报错，返回
// 任务 ID（HTTP 侧映射成 202）。
func TestGenerateAvatarPendingTimeout(t *testing.T) {
	env, gen, _, _ := newAvatarGenEnv(t)
	ctx := context.Background()
	id := seedOwnAgent(t, env, "超时")

	gen.statuses = []AvatarJobStatus{{Status: "pending"}}
	out, err := env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "一只猫"})
	if err != nil {
		t.Fatalf("超时不是错误: %v", err)
	}
	if out.Applied || out.Agent != nil || out.FileID != "" {
		t.Fatalf("超时应为空结局，得到 %+v", out)
	}
	if out.JobID != avatarGenJobID {
		t.Fatalf("超时应带任务 ID，得到 %q", out.JobID)
	}
}

// TestGenerateAvatarFailed 任务失败：返回上游原因的业务错误。
func TestGenerateAvatarFailed(t *testing.T) {
	env, gen, _, _ := newAvatarGenEnv(t)
	ctx := context.Background()
	id := seedOwnAgent(t, env, "失败")

	gen.statuses = []AvatarJobStatus{{Status: "failed", ErrMsg: "上游模型超时"}}
	_, err := env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "一只猫"})
	if err == nil || errs.From(err).UserMsg != "上游模型超时" {
		t.Fatalf("失败应透出上游原因，得到 %v", err)
	}
	gen.statuses = []AvatarJobStatus{{Status: "failed"}}
	_, err = env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "一只猫"})
	if err == nil || errs.From(err).UserMsg == "" {
		t.Fatalf("无说明的失败也应有通用文案，得到 %v", err)
	}
}

// TestGenerateAvatarApplyFailed 任务成功但换头像失败：结局为 ApplyFailed
// （原因来自任务行），不是 Pending。
func TestGenerateAvatarApplyFailed(t *testing.T) {
	env, gen, _, _ := newAvatarGenEnv(t)
	ctx := context.Background()
	id := seedOwnAgent(t, env, "换失败")

	gen.statuses = []AvatarJobStatus{{Status: "succeeded", FileID: avatarGenImgID}}
	gen.applyStates = []avatarApplyState{{applyErrMsg: "头像已生成，但没能自动换上：图片解码失败"}}
	out, err := env.svc.GenerateAvatar(ctx, userA, id, generateAvatarInput{prompt: "一只猫"})
	if err != nil {
		t.Fatalf("ApplyFailed 不是编排错误，由调用方映射，实际 %v", err)
	}
	if !out.ApplyFailed || out.ApplyErrMsg == "" || out.Applied {
		t.Fatalf("应为 ApplyFailed 结局，得到 %+v", out)
	}
	if out.FileID != avatarGenImgID {
		t.Fatalf("ApplyFailed 应带出已生成的图片文件 ID，得到 %q", out.FileID)
	}
}

// TestApplyGeneratedAvatar 回调落头像：成功换头像并发事件；智能体不属于
// 任务归属人、ID 不合法、复制失败都保持原头像。
func TestApplyGeneratedAvatar(t *testing.T) {
	env, _, _, nt := newAvatarGenEnv(t)
	ctx := context.Background()
	id := seedOwnAgent(t, env, "回调")

	// 复制失败（源文件不属于该用户）：头像保持原样，错误返回但不 panic
	if err := env.svc.ApplyGeneratedAvatar(ctx, userA, id, avatarGenJobID, avatarFileB); err == nil {
		t.Fatal("复制他人文件应报错")
	}
	a := env.mustFind2(id)
	if a.AvatarFileID != nil {
		t.Fatal("复制失败不应改头像")
	}

	// 智能体不属于任务归属人（复制能成——文件是 userB 的；写库 0 行——
	// 智能体是 userA 的）：静默跳过、不发事件
	if err := env.svc.ApplyGeneratedAvatar(ctx, userB, id, avatarGenJobID, avatarFileB); err != nil {
		t.Fatalf("归属不符应静默跳过: %v", err)
	}
	// ID 不合法：静默跳过
	if err := env.svc.ApplyGeneratedAvatar(ctx, userA, "nope", avatarGenJobID, avatarFileA); err != nil {
		t.Fatalf("非法 ID 应静默跳过: %v", err)
	}
	if len(nt.types) != 0 {
		t.Fatalf("失败路径不应发事件，实际 %+v", nt)
	}

	// 成功：复制成头像、算主题色、发 agent.updated
	if err := env.svc.ApplyGeneratedAvatar(ctx, userA, id, avatarGenJobID, avatarFileA); err != nil {
		t.Fatalf("成功回调不应报错: %v", err)
	}
	a = env.mustFind2(id)
	if a.AvatarFileID == nil || *a.AvatarFileID == avatarFileA {
		t.Fatalf("回调应落一个新头像文件，实际 %v", a.AvatarFileID)
	}
	if a.ThemeColor == nil {
		t.Fatal("回调应带主题色")
	}
	if len(nt.types) != 1 || nt.types[0] != "agent.updated" {
		t.Fatalf("成功回调应发一次 agent.updated，实际 %+v", nt)
	}
}

// TestGenerateFromConversation 对话入口：任务带会话与助手消息挂载。
func TestGenerateFromConversation(t *testing.T) {
	env, gen, _, _ := newAvatarGenEnv(t)
	ctx := context.Background()
	id := seedOwnAgent(t, env, "对话")

	gen.statuses = []AvatarJobStatus{{Status: "pending"}}
	out, err := env.svc.GenerateFromConversation(ctx, userA, id, "conv-1", "msg-1", "一只猫")
	if err != nil {
		t.Fatalf("对话入口不应报错: %v", err)
	}
	if out.JobID != avatarGenJobID {
		t.Fatalf("对话入口应返回任务 ID，得到 %q", out.JobID)
	}
	if gen.createConvos[0] != "conv-1" || gen.createMsgs[0] != "msg-1" {
		t.Fatalf("对话入口应带挂载，实际 conv=%s msg=%s", gen.createConvos[0], gen.createMsgs[0])
	}
}
