// familiarity_test.go 覆盖熟悉度的纯函数（分数 / 分级 / 建议）与 Service
// 装配（权限口径、内置智能体按全局池计、独立池按智能体自己的池计、
// ContextFacts 的瘦身事实口径与传参）。
package agents

import (
	"context"
	"math"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// famNow 是纯函数测试的统一时间基准。
var famNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// famTimeOf 返回 famNow 往前推 d 天的时间。
func famTimeOf(days float64) time.Time {
	return famNow.Add(-time.Duration(days * 24 * float64(time.Hour)))
}

func ptrTime(v time.Time) *time.Time { return &v }

// TestSatLog 饱和对数曲线：零与负数记 0，超过满额度截到 1，中间值等于
// ln(1+n)/ln(1+full)（ln(51)/ln(101) ≈ 0.852）。
func TestSatLog(t *testing.T) {
	if got := satLog(0, 100); got != 0 {
		t.Fatalf("n=0 应记 0，得到 %v", got)
	}
	if got := satLog(-3, 100); got != 0 {
		t.Fatalf("负数应记 0，得到 %v", got)
	}
	if got := satLog(10, 0); got != 0 {
		t.Fatalf("full=0 应记 0（防御），得到 %v", got)
	}
	if got := satLog(100, 100); math.Abs(got-1) > 1e-9 {
		t.Fatalf("n=full 应拿满 1，得到 %v", got)
	}
	if got := satLog(500, 100); got != 1 {
		t.Fatalf("超过满额度应截到 1，得到 %v", got)
	}
	want := math.Log(51) / math.Log(101)
	if got := satLog(50, 100); math.Abs(got-want) > 1e-9 {
		t.Fatalf("中间值应等于 ln(1+n)/ln(1+full)，得到 %v 期望 %v", got, want)
	}
}

// TestFamiliarityScore 边界：零数据、各分项满值与超满值。
func TestFamiliarityScore(t *testing.T) {
	// 零数据：全 0
	zero := familiarityInput{Now: famNow}
	if got := familiarityScore(zero); got != 0 {
		t.Fatalf("零数据应得 0 分，得到 %d", got)
	}
	// 满分：30 天 + 50 会话 + 500 消息 + 100 记忆 + 画像，开记忆
	full := familiarityInput{
		Conversations:  50,
		Messages:       500,
		Memories:       100,
		MemoryEnabled:  true,
		ProfileReady:   true,
		FirstChattedAt: ptrTime(famTimeOf(30)),
		Now:            famNow,
	}
	if got := familiarityScore(full); got != 100 {
		t.Fatalf("满值应得 100 分，得到 %d", got)
	}
	// 超过满值仍然封顶 100
	more := full
	more.Conversations, more.Messages, more.Memories = 5000, 50000, 5000
	more.FirstChattedAt = ptrTime(famTimeOf(365))
	if got := familiarityScore(more); got != 100 {
		t.Fatalf("超满值应封顶 100，得到 %d", got)
	}
	// 从未对话过：时长分 0，其余分项正常（交流量 45 + 记忆 35 = 80）
	never := familiarityInput{
		Conversations: 50,
		Messages:      500,
		Memories:      100,
		MemoryEnabled: true,
		ProfileReady:  true,
		Now:           famNow,
	}
	if got := familiarityScore(never); got != 80 {
		t.Fatalf("从未对话应得 80 分（无时长分），得到 %d", got)
	}
	// 相识 15 天：时长分减半（10 分），其余同上 = 90
	half := never
	half.FirstChattedAt = ptrTime(famTimeOf(15))
	if got := familiarityScore(half); got != 90 {
		t.Fatalf("相识 15 天应得 90 分，得到 %d", got)
	}
	// 关闭记忆：记忆分项（25 + 10）整体记 0，只剩时长与交流量
	memOff := familiarityInput{
		Conversations:  50,
		Messages:       500,
		Memories:       100,
		MemoryEnabled:  false,
		ProfileReady:   true,
		FirstChattedAt: ptrTime(famTimeOf(30)),
		Now:            famNow,
	}
	if got := familiarityScore(memOff); got != 65 {
		t.Fatalf("关闭记忆应得 65 分（20+45），得到 %d", got)
	}
	// 画像分独立生效：开记忆、有 100 条记忆、无画像 = 20+45+25 = 90
	noProfile := full
	noProfile.ProfileReady = false
	if got := familiarityScore(noProfile); got != 90 {
		t.Fatalf("无画像应得 90 分，得到 %d", got)
	}
	// 首次对话时间在未来（时钟偏 skew）：不出现负分
	future := zero
	future.FirstChattedAt = ptrTime(famNow.Add(time.Hour))
	future.MemoryEnabled = true
	if got := familiarityScore(future); got != 0 {
		t.Fatalf("首次对话在未来应记 0 分，得到 %d", got)
	}
}

// TestFamiliarityScoreHalfway 交流量的对数中段：与解析式逐分对应（首聊
// 15 天拿一半时长分 10，三条曲线各按 ln(2)/ln(1+full) 计算），整数分应
// 精确相等。
func TestFamiliarityScoreHalfway(t *testing.T) {
	in := familiarityInput{
		Conversations:  1,
		Messages:       1,
		Memories:       1,
		MemoryEnabled:  true,
		FirstChattedAt: ptrTime(famTimeOf(15)),
		Now:            famNow,
	}
	want := int(math.Round(10 +
		math.Log(2)/math.Log(51)*25 +
		math.Log(2)/math.Log(501)*20 +
		math.Log(2)/math.Log(101)*25))
	if got := familiarityScore(in); got != want {
		t.Fatalf("中段分数应精确等于解析值 %d，得到 %d", want, got)
	}
}

// TestFamiliarityLevel 各档位与临界值。
func TestFamiliarityLevel(t *testing.T) {
	cases := []struct {
		score int
		want  string
	}{
		{0, FamiliarityStranger},
		{19, FamiliarityStranger},
		{20, FamiliarityAcquainted},
		{39, FamiliarityAcquainted},
		{40, FamiliarityKnownWell},
		{59, FamiliarityKnownWell},
		{60, FamiliarityClose},
		{79, FamiliarityClose},
		{80, FamiliarityKindred},
		{100, FamiliarityKindred},
	}
	for _, c := range cases {
		if got := familiarityLevel(c.score); got != c.want {
			t.Fatalf("score=%d 应为 %s，得到 %s", c.score, c.want, got)
		}
	}
}

// TestFamiliarityTips 建议项的选择与顺序：按 enable_memory → chat_more →
// build_profile 排列；画像建议只在开着记忆时给（记忆关着时建画像对该智能体
// 没有意义）；都满足时为空数组。
func TestFamiliarityTips(t *testing.T) {
	all := familiarityInput{Conversations: 10, Messages: 100, MemoryEnabled: true, ProfileReady: true, Now: famNow}
	if got := familiarityTips(all); len(got) != 0 {
		t.Fatalf("条件都满足时 tips 应为空，得到 %v", got)
	}
	// 全都缺（记忆关、无画像、没聊过）：只有 enable_memory 与 chat_more，
	// 没有画像建议（记忆关着时 build_profile 无意义）
	none := familiarityInput{Now: famNow}
	got := familiarityTips(none)
	if len(got) != 2 || got[0] != TipEnableMemory || got[1] != TipChatMore {
		t.Fatalf("全缺时应给 enable_memory + chat_more（无画像建议），得到 %v", got)
	}
	// 开记忆、没画像、没聊过：chat_more + build_profile
	onNoProfile := familiarityInput{MemoryEnabled: true, Now: famNow}
	got = familiarityTips(onNoProfile)
	if len(got) != 2 || got[0] != TipChatMore || got[1] != TipBuildProfile {
		t.Fatalf("开记忆无画像应给 chat_more + build_profile，得到 %v", got)
	}
	// 关记忆、有画像、没聊过：只有 enable_memory + chat_more，不给画像建议
	offWithProfile := familiarityInput{MemoryEnabled: false, ProfileReady: true, Now: famNow}
	got = familiarityTips(offWithProfile)
	if len(got) != 2 || got[0] != TipEnableMemory || got[1] != TipChatMore {
		t.Fatalf("关记忆有画像应不给画像建议，得到 %v", got)
	}
	// 会话够多但消息少：仍提示 chat_more
	fewMsgs := familiarityInput{Conversations: 10, Messages: 5, MemoryEnabled: true, ProfileReady: true, Now: famNow}
	got = familiarityTips(fewMsgs)
	if len(got) != 1 || got[0] != TipChatMore {
		t.Fatalf("消息少于 30 应只提示 chat_more，得到 %v", got)
	}
	// 消息够多但会话少：同样提示 chat_more
	fewConvs := familiarityInput{Conversations: 1, Messages: 100, MemoryEnabled: true, ProfileReady: true, Now: famNow}
	got = familiarityTips(fewConvs)
	if len(got) != 1 || got[0] != TipChatMore {
		t.Fatalf("会话少于 3 应只提示 chat_more，得到 %v", got)
	}
	// 临界值：恰好 3 个会话 30 条消息不算「还少」
	atLimit := familiarityInput{Conversations: 3, Messages: 30, MemoryEnabled: true, ProfileReady: true, Now: famNow}
	if got := familiarityTips(atLimit); len(got) != 0 {
		t.Fatalf("3 会话 30 消息应是临界达标，得到 %v", got)
	}
}

// ---- Service 装配 ----

// fakeUsageTimeline 是交流量统计的假实现，返回预置数字并记录入参
// （校验 user / agent 的透传）。
type fakeUsageTimeline struct {
	conv, msgs        int64
	first, last       *time.Time
	err               error
	calls             int
	gotUser, gotAgent string
}

func (f *fakeUsageTimeline) AgentUsageStats(_ context.Context, userID, agentID string) (int64, int64, *time.Time, *time.Time, error) {
	f.calls++
	f.gotUser, f.gotAgent = userID, agentID
	if f.err != nil {
		return 0, 0, nil, nil, f.err
	}
	return f.conv, f.msgs, f.first, f.last, nil
}

// fakeMemoryInsight 是记忆池计数与画像判定的假实现：单池计数（PoolCount）
// 与画像判定分开记错误与入参，瘦身路径（ContextFacts）的调用次数可断言。
type fakeMemoryInsight struct {
	own, shared int64
	profile     bool
	err         error // PoolCounts 的错误
	poolErr     error // PoolCount 的错误
	profileErr  error // ProfileReady 的错误
	// 入参记录
	poolCountsCalls, poolCountCalls, readyCalls int
	gotUser, gotAgent                           string
	gotOwnPool                                  bool
}

func (f *fakeMemoryInsight) PoolCounts(_ context.Context, userID, agentID string) (int64, int64, error) {
	f.poolCountsCalls++
	f.gotUser, f.gotAgent = userID, agentID
	if f.err != nil {
		return 0, 0, f.err
	}
	return f.own, f.shared, nil
}

func (f *fakeMemoryInsight) PoolCount(_ context.Context, userID, agentID string, ownPool bool) (int64, error) {
	f.poolCountCalls++
	f.gotUser, f.gotAgent, f.gotOwnPool = userID, agentID, ownPool
	if f.poolErr != nil {
		return 0, f.poolErr
	}
	if ownPool {
		return f.own, nil
	}
	return f.shared, nil
}

func (f *fakeMemoryInsight) ProfileReady(_ context.Context, userID string) (bool, error) {
	f.readyCalls++
	f.gotUser = userID
	if f.profileErr != nil {
		return false, f.profileErr
	}
	return f.profile, nil
}

// newFamiliarityEnv 构造带熟悉度依赖的测试环境，并写入一个属于 userA 的
// isolated 智能体。
func newFamiliarityEnv() (*testEnv, *fakeUsageTimeline, *fakeMemoryInsight, *Agent) {
	env := newTestEnv()
	usage := &fakeUsageTimeline{}
	insight := &fakeMemoryInsight{}
	env.svc.SetUsageTimeline(usage)
	env.svc.SetMemoryInsight(insight)
	a := Agent{
		UserID:        userA,
		Name:          "独立池助手",
		MemoryEnabled: true,
		MemoryScope:   MemoryScopeIsolated,
	}
	_ = env.st.Create(context.Background(), &a) // Create 会把生成的 ID 写回 a
	return env, usage, insight, &a
}

// TestFamiliarityPermission 权限口径：本人可查、内置可查；别人的与不存在
// 的一律 404（不区分原因）。
func TestFamiliarityPermission(t *testing.T) {
	env, _, _, agent := newFamiliarityEnv()
	if _, err := env.svc.Familiarity(context.Background(), userA, agent.ID); err != nil {
		t.Fatalf("本人查询不应报错: %v", err)
	}
	// 别人的自建智能体：404
	if _, err := env.svc.Familiarity(context.Background(), userB, agent.ID); err == nil || errs.From(err).HTTP != 404 {
		t.Fatalf("别人的智能体应 404，得到 %v", err)
	}
	// 不存在的 ID：404
	if _, err := env.svc.Familiarity(context.Background(), userA, "01960000-0000-7000-8000-00000000dead"); err == nil || errs.From(err).HTTP != 404 {
		t.Fatalf("不存在的智能体应 404，得到 %v", err)
	}
	// 非法 ID：404
	if _, err := env.svc.Familiarity(context.Background(), userA, "not-a-uuid"); err == nil || errs.From(err).HTTP != 404 {
		t.Fatalf("非法 ID 应 404，得到 %v", err)
	}
	// 内置智能体：任何登录用户可查
	if _, err := env.svc.Familiarity(context.Background(), userB, BuiltinGeneralID); err != nil {
		t.Fatalf("内置智能体不应报错: %v", err)
	}
}

// TestFamiliarityBuiltinUsesGlobalPool 内置智能体（global 范围、恒开记忆）：
// memories_own 恒为 0，memories_shared 取全局池总数，计分口径取全局池。
func TestFamiliarityBuiltinUsesGlobalPool(t *testing.T) {
	env, _, insight, _ := newFamiliarityEnv()
	insight.own, insight.shared = 7, 42 // own 对内置不该被读到
	insight.profile = true
	dto, err := env.svc.Familiarity(context.Background(), userA, BuiltinGeneralID)
	if err != nil {
		t.Fatalf("内置智能体查询失败: %v", err)
	}
	if dto.Metrics.MemoriesOwn != 0 {
		t.Fatalf("内置智能体的 memories_own 应为 0，得到 %d", dto.Metrics.MemoriesOwn)
	}
	if dto.Metrics.MemoriesShared != 42 {
		t.Fatalf("memories_shared 应取全局池总数 42，得到 %d", dto.Metrics.MemoriesShared)
	}
	if !dto.Metrics.ProfileReady {
		t.Fatal("画像就绪应透传")
	}
	// 传参：查询的是当前用户与内置智能体
	if insight.gotUser != userA || insight.gotAgent != BuiltinGeneralID {
		t.Fatalf("PoolCounts 传参应为 (%s, %s)，得到 (%s, %s)", userA, BuiltinGeneralID, insight.gotUser, insight.gotAgent)
	}
}

// TestFamiliarityIsolatedUsesOwnPool 独立池智能体：memories_own 取自己的池，
// 计分口径取 own；全局范围的智能体 memories_own 恒为 0，计分口径取 shared。
func TestFamiliarityIsolatedUsesOwnPool(t *testing.T) {
	env, usage, insight, agent := newFamiliarityEnv()
	insight.own, insight.shared, insight.profile = 8, 3, true
	usage.conv, usage.msgs = 4, 60
	usage.first = ptrTime(famTimeOf(60))
	usage.last = ptrTime(famNow.Add(-time.Hour))
	dto, err := env.svc.Familiarity(context.Background(), userA, agent.ID)
	if err != nil {
		t.Fatalf("独立池智能体查询失败: %v", err)
	}
	if dto.Metrics.MemoriesOwn != 8 || dto.Metrics.MemoriesShared != 3 {
		t.Fatalf("独立池指标应 own=8 shared=3，得到 own=%d shared=%d", dto.Metrics.MemoriesOwn, dto.Metrics.MemoriesShared)
	}
	if dto.Metrics.Conversations != 4 || dto.Metrics.Messages != 60 {
		t.Fatalf("交流量指标应 4/60，得到 %d/%d", dto.Metrics.Conversations, dto.Metrics.Messages)
	}
	if dto.Metrics.FirstChattedAt == nil || dto.Metrics.LastActiveAt == nil {
		t.Fatal("首聊与最近活跃时间应透传")
	}
	// 传参透传
	if usage.gotUser != userA || usage.gotAgent != agent.ID {
		t.Fatalf("AgentUsageStats 传参应为 (%s, %s)，得到 (%s, %s)", userA, agent.ID, usage.gotUser, usage.gotAgent)
	}
	if insight.gotUser != userA || insight.gotAgent != agent.ID {
		t.Fatalf("PoolCounts 传参应为 (%s, %s)，得到 (%s, %s)", userA, agent.ID, insight.gotUser, insight.gotAgent)
	}
	// 计分口径取 own=8（不是 shared=3）：60 天满时长 20
	// + 会话 ln5/ln51×25≈10.23 + 消息 ln61/ln501×20≈13.23
	// + 记忆 ln9/ln101×25≈11.90 + 画像 10 ≈ 65.36 → 65
	if dto.Score != 65 || dto.Level != FamiliarityClose {
		t.Fatalf("独立池计分应约 65（close），得到 %d / %s", dto.Score, dto.Level)
	}
	if len(dto.Tips) != 0 {
		t.Fatalf("会话 4 消息 60 画像就绪开记忆，tips 应为空，得到 %v", dto.Tips)
	}

	// 同一份数据换成 global 范围：own 归零、计分取 shared=3
	_ = env.st.Save(context.Background(), &Agent{
		ID: agent.ID, UserID: userA, Name: agent.Name,
		MemoryEnabled: true, MemoryScope: MemoryScopeGlobal,
		CreatedAt: agent.CreatedAt, UpdatedAt: agent.UpdatedAt,
	})
	dto, err = env.svc.Familiarity(context.Background(), userA, agent.ID)
	if err != nil {
		t.Fatalf("global 智能体查询失败: %v", err)
	}
	if dto.Metrics.MemoriesOwn != 0 {
		t.Fatalf("global 智能体的 memories_own 应恒为 0，得到 %d", dto.Metrics.MemoriesOwn)
	}
	if dto.Metrics.MemoriesShared != 3 {
		t.Fatalf("global 智能体的 memories_shared 应为 3，得到 %d", dto.Metrics.MemoriesShared)
	}
	// 计分取 shared=3：20 + 10.23 + 13.23 + ln4/ln101×25≈7.51 + 10 ≈ 60.97 → 61
	if dto.Score != 61 || dto.Level != FamiliarityClose {
		t.Fatalf("global 计分应约 61（close），得到 %d / %s", dto.Score, dto.Level)
	}
}

// TestFamiliarityMemoryDisabled 关闭记忆的智能体：指标如实上报，但计分口径
// 记忆分项记 0，tips 只给 enable_memory（不给画像建议）。
func TestFamiliarityMemoryDisabled(t *testing.T) {
	env, usage, insight, agent := newFamiliarityEnv()
	insight.own, insight.shared, insight.profile = 50, 0, true
	usage.conv, usage.msgs = 10, 100
	_ = env.st.Save(context.Background(), &Agent{
		ID: agent.ID, UserID: userA, Name: agent.Name,
		MemoryEnabled: false, MemoryScope: MemoryScopeIsolated,
		CreatedAt: agent.CreatedAt, UpdatedAt: agent.UpdatedAt,
	})
	dto, err := env.svc.Familiarity(context.Background(), userA, agent.ID)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if dto.Metrics.MemoriesOwn != 50 || !dto.Metrics.ProfileReady {
		t.Fatalf("指标应如实上报（own=50、画像就绪），得到 %+v", dto.Metrics)
	}
	// 记忆分项记 0：只剩交流量（会话 ln11/ln51×25≈15.25
	// + 消息 ln101/ln501×20≈14.85 ≈ 30.09 → 30）
	if dto.Score != 30 {
		t.Fatalf("关闭记忆时应只剩交流量 30 分，得到 %d", dto.Score)
	}
	if len(dto.Tips) != 1 || dto.Tips[0] != TipEnableMemory {
		t.Fatalf("关闭记忆应只提示 enable_memory，得到 %v", dto.Tips)
	}
}

// TestFamiliarityGatewaysNotInjected 窄接口未注入（部分单测环境）：指标归零
// 也不报错。
func TestFamiliarityGatewaysNotInjected(t *testing.T) {
	env := newTestEnv()
	a := Agent{UserID: userA, Name: "无网关", MemoryEnabled: true}
	_ = env.st.Create(context.Background(), &a)
	dto, err := env.svc.Familiarity(context.Background(), userA, a.ID)
	if err != nil {
		t.Fatalf("未注入网关不应报错: %v", err)
	}
	// 无数据时 0 分初识；画像判定为「没有」、交流量为 0，tips 给出
	// chat_more 与 build_profile（记忆开着，不给 enable_memory）
	if dto.Score != 0 || dto.Level != FamiliarityStranger {
		t.Fatalf("零数据应 0 分初识，得到 %d / %s", dto.Score, dto.Level)
	}
	if len(dto.Tips) != 2 || dto.Tips[0] != TipChatMore || dto.Tips[1] != TipBuildProfile {
		t.Fatalf("零数据的建议应为 chat_more + build_profile，得到 %v", dto.Tips)
	}
}

// TestFamiliarityPoolCountsError 记忆池计数失败应上抛内部错误而不是给假数据。
func TestFamiliarityPoolCountsError(t *testing.T) {
	env, _, insight, agent := newFamiliarityEnv()
	insight.err = errs.ErrInternal
	if _, err := env.svc.Familiarity(context.Background(), userA, agent.ID); err == nil || errs.From(err).HTTP != 500 {
		t.Fatalf("记忆计数失败应 500，得到 %v", err)
	}
}

// TestFamiliarityProfileReadyError 画像判定失败同样上抛内部错误（熟悉度接口
// 要如实报错，不静默按「没有画像」给分）。
func TestFamiliarityProfileReadyError(t *testing.T) {
	env, _, insight, agent := newFamiliarityEnv()
	insight.profileErr = errs.ErrInternal
	if _, err := env.svc.Familiarity(context.Background(), userA, agent.ID); err == nil || errs.From(err).HTTP != 500 {
		t.Fatalf("画像判定失败应 500，得到 %v", err)
	}
}

// TestContextFacts 事实口径与瘦身路径：独立池取 own、全局取 shared、关闭
// 记忆恒 0 且不查池；画像判定不参与（readyCalls 恒为 0）。
func TestContextFacts(t *testing.T) {
	env, usage, insight, agent := newFamiliarityEnv()
	insight.own, insight.shared = 8, 3
	usage.conv, usage.msgs = 4, 60

	conv, msgs, mems, err := env.svc.ContextFacts(context.Background(), userA, agent.ID)
	if err != nil {
		t.Fatalf("独立池事实查询失败: %v", err)
	}
	if conv != 4 || msgs != 60 || mems != 8 {
		t.Fatalf("独立池事实应 4/60/8，得到 %d/%d/%d", conv, msgs, mems)
	}
	if usage.gotUser != userA || usage.gotAgent != agent.ID {
		t.Fatalf("交流量传参应为 (%s, %s)，得到 (%s, %s)", userA, agent.ID, usage.gotUser, usage.gotAgent)
	}
	// 瘦身：只查计分口径那一个池（ownPool=true），不查画像
	if insight.poolCountCalls != 1 || !insight.gotOwnPool {
		t.Fatalf("独立池应恰调一次 PoolCount(ownPool=true)，得到 %d 次 / %v", insight.poolCountCalls, insight.gotOwnPool)
	}
	if insight.poolCountsCalls != 0 || insight.readyCalls != 0 {
		t.Fatalf("ContextFacts 不应触发 PoolCounts(%d) 与 ProfileReady(%d)", insight.poolCountsCalls, insight.readyCalls)
	}
	if insight.gotUser != userA || insight.gotAgent != agent.ID {
		t.Fatalf("PoolCount 传参应为 (%s, %s)，得到 (%s, %s)", userA, agent.ID, insight.gotUser, insight.gotAgent)
	}

	// 内置智能体：取全局池（ownPool=false）
	conv, msgs, mems, err = env.svc.ContextFacts(context.Background(), userA, BuiltinGeneralID)
	if err != nil {
		t.Fatalf("内置事实查询失败: %v", err)
	}
	if mems != 3 {
		t.Fatalf("内置智能体记得的条数应取全局池 3，得到 %d", mems)
	}
	if insight.poolCountCalls != 2 || insight.gotOwnPool {
		t.Fatalf("内置智能体应走 PoolCount(ownPool=false)，得到 %d 次 / %v", insight.poolCountCalls, insight.gotOwnPool)
	}

	// 关闭记忆：记得的条数恒 0，且连 COUNT 都不做
	_ = env.st.Save(context.Background(), &Agent{
		ID: agent.ID, UserID: userA, Name: agent.Name,
		MemoryEnabled: false, MemoryScope: MemoryScopeIsolated,
		CreatedAt: agent.CreatedAt, UpdatedAt: agent.UpdatedAt,
	})
	conv, msgs, mems, err = env.svc.ContextFacts(context.Background(), userA, agent.ID)
	if err != nil {
		t.Fatalf("关闭记忆的事实查询失败: %v", err)
	}
	if conv != 4 || msgs != 60 || mems != 0 {
		t.Fatalf("关闭记忆事实应 4/60/0，得到 %d/%d/%d", conv, msgs, mems)
	}
	if insight.poolCountCalls != 2 {
		t.Fatalf("关闭记忆不应再查池，PoolCount 应仍为 2 次，得到 %d", insight.poolCountCalls)
	}

	// 权限：别人的智能体 404
	if _, _, _, err = env.svc.ContextFacts(context.Background(), userB, agent.ID); err == nil || errs.From(err).HTTP != 404 {
		t.Fatalf("别人的智能体应 404，得到 %v", err)
	}
}

// TestContextFactsPoolCountError 记忆计数失败原样上抛（对话侧降级省略事实行）。
func TestContextFactsPoolCountError(t *testing.T) {
	env, _, insight, agent := newFamiliarityEnv()
	insight.poolErr = errs.ErrInternal
	if _, _, _, err := env.svc.ContextFacts(context.Background(), userA, agent.ID); err == nil || errs.From(err).HTTP != 500 {
		t.Fatalf("单池计数失败应 500，得到 %v", err)
	}
}

// 编译期断言：假实现满足窄接口（防止以后改签名时单测悄悄失配）。
var (
	_ UsageTimeline = (*fakeUsageTimeline)(nil)
	_ MemoryInsight = (*fakeMemoryInsight)(nil)
)
