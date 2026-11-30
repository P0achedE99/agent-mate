// familiarity.go 是「熟悉度」：展示智能体有多了解当前用户。记忆本来就在
// 起作用，这里只是把这份了解程度量化出来——相识时长、交流量与记忆三个
// 分项相加（满分 100），并给出原始指标与改进建议。分数算法是纯函数
// （familiarityAssess 一族，可独立单测）；数据聚合经两个窄接口从会话与
// 记忆模块取（UsageTimeline / MemoryInsight），本模块不读别人的表。
package agents

import (
	"context"
	"math"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 熟悉度分级的枚举值（契约 AgentFamiliarity.level）。文案由前端按枚举翻译：
// stranger 初识 / acquainted 认识 / familiar_with 了解 / close 熟悉 /
// kindred 默契。
const (
	FamiliarityStranger   = "stranger"      // 初识：0–19
	FamiliarityAcquainted = "acquainted"    // 认识：20–39
	FamiliarityKnownWell  = "familiar_with" // 了解：40–59
	FamiliarityClose      = "close"         // 熟悉：60–79
	FamiliarityKindred    = "kindred"       // 默契：80–100
)

// 改进建议的枚举值（契约 AgentFamiliarity.tips 的元素）。全部条件都满足时
// tips 为空数组。
const (
	// TipEnableMemory 该智能体关闭了记忆：开了才能积累对用户的了解。
	TipEnableMemory = "enable_memory"
	// TipChatMore 交流还少：会话数少于 3 或消息数少于 30。
	TipChatMore = "chat_more"
	// TipBuildProfile 还没有用户画像：画像是对用户认知的浓缩。
	TipBuildProfile = "build_profile"
)

// 分项权重与满分阈值（打分口径的唯一来源，单测按这里的常数断言）。
const (
	// 相识时长 20 分：距首次对话满 30 天拿满。
	famMaxDuration = 20.0
	famFullDays    = 30.0
	// 交流量 45 分：会话数满 50 个拿满 25 分，消息数满 500 条拿满 20 分。
	famMaxConvs    = 25.0
	famFullConvs   = 50.0
	famMaxMessages = 20.0
	famFullMsgs    = 500.0
	// 记忆 35 分：记忆条数满 100 条拿满 25 分，画像非空 10 分。
	famMaxMemories  = 25.0
	famFullMemories = 100.0
	famMaxProfile   = 10.0
)

// 建议项「交流还少」的判定阈值。
const (
	famTipMinConvs = 3
	famTipMinMsgs  = 30
)

// UsageTimeline 是本模块向会话模块声明的能力（窄接口，可选依赖）：熟悉度
// 需要的该用户与某智能体的交流量统计。实现由装配层注入（registry/agents.go
// 适配会话模块的 service）；未注入时会话与消息指标记 0、两个时间记 null
// （部分单测环境）。本模块不依赖会话包的具体类型。
type UsageTimeline interface {
	// AgentUsageStats 返回该用户与指定智能体的会话数、消息数、首次对话时间
	// 与最近活跃时间（没有对话过时两个时间为 nil）。口径是「真正的对话」：
	// 消息只数 origin = chat 的（用户与助手两侧都算，提醒、自动化结果、
	// 任务汇报等系统投递不计），会话只数至少有一条对话消息的（空会话与
	// 只有系统投递消息的会话不计），两个时间分别取首条与末条对话消息的
	// 时间（历史分支的消息照常计入）。
	AgentUsageStats(ctx context.Context, userID, agentID string) (conversations, messages int64, firstChattedAt, lastActiveAt *time.Time, err error)
}

// MemoryInsight 是本模块向记忆模块声明的能力（窄接口，可选依赖）：熟悉度
// 需要的记忆池计数与用户画像就绪判定。实现由装配层注入（registry/agents.go
// 适配记忆模块的 service）；未注入时记忆指标记 0、画像记不存在（部分单测
// 环境）。本模块不写也不直接读 memories / user_profiles 表。
type MemoryInsight interface {
	// PoolCounts 返回该用户两个池里生效中的记忆条数：own 为指定智能体的
	// 独立池，shared 为全局池（全局池的记忆不属于任何智能体）。
	PoolCounts(ctx context.Context, userID, agentID string) (own, shared int64, err error)
	// PoolCount 只统计一个池的生效条数：ownPool 为真取指定智能体的独立池，
	// 否则取全局池。ContextFacts 只需要计分口径那一个池，用它省掉另一次
	// COUNT 与画像整行读取。
	PoolCount(ctx context.Context, userID, agentID string, ownPool bool) (int64, error)
	// ProfileReady 判断用户画像是否存在且非空。
	ProfileReady(ctx context.Context, userID string) (bool, error)
}

// FamiliarityMetricsDTO 对应契约 AgentFamiliarityMetrics：打分用的原始指标。
type FamiliarityMetricsDTO struct {
	// MemoriesOwn 是该智能体独立池的记忆条数；全局范围的智能体恒为 0
	//（共享池不属于它）。
	MemoriesOwn int64 `json:"memories_own"`
	// MemoriesShared 是全局记忆池的总条数：全局池的记忆不属于任何智能体，
	// 对全局范围的智能体它就是「与该智能体相关」的口径。
	MemoriesShared int64      `json:"memories_shared"`
	ProfileReady   bool       `json:"profile_ready"`
	Conversations  int64      `json:"conversations"`
	Messages       int64      `json:"messages"`
	FirstChattedAt *time.Time `json:"first_chatted_at"`
	LastActiveAt   *time.Time `json:"last_active_at"`
}

// AgentFamiliarityDTO 对应契约 AgentFamiliarity。
type AgentFamiliarityDTO struct {
	Score   int                   `json:"score"`
	Level   string                `json:"level"`
	Metrics FamiliarityMetricsDTO `json:"metrics"`
	Tips    []string              `json:"tips"`
}

// familiarityInput 是分数计算的输入（纯函数，测试直接构造）。
type familiarityInput struct {
	Conversations int64
	Messages      int64
	// Memories 是计分口径的记忆条数：独立池取独立池条数，全局范围取全局池
	// 条数（与 ContextFacts 的事实口径一致）。
	Memories      int64
	MemoryEnabled bool
	ProfileReady  bool
	// FirstChattedAt 为 nil 表示从未对话过（相识时长记 0 分）。
	FirstChattedAt *time.Time
	// Now 是打分的时间基准（测试注入，生产用当前 UTC 时间）。
	Now time.Time
}

// satLog 把计数换算成 0..1 的饱和对数：ln(1+n) / ln(1+full)，超过 1 截到 1，
// 零与负数记 0。交流量与记忆的曲线都用它：头几条增长明显，越多越慢，
// 到 full 拿满。
func satLog(n, full int64) float64 {
	if n <= 0 || full <= 0 {
		return 0
	}
	v := math.Log(1+float64(n)) / math.Log(1+float64(full))
	if v > 1 {
		return 1
	}
	return v
}

// familiarityScore 按「相识时长 20 + 交流量 45 + 记忆 35」打分，四舍五入成
// 0–100 的整数。智能体关闭记忆时记忆分项整体记 0（没开记忆就没在了解用户，
// 既有的记忆也不参与召回，不该给分）。
func familiarityScore(in familiarityInput) int {
	total := 0.0
	// 相识时长：距首次对话满 30 天拿满；从未对话过记 0
	if in.FirstChattedAt != nil && !in.FirstChattedAt.IsZero() {
		days := in.Now.Sub(*in.FirstChattedAt).Hours() / 24
		if days < 0 {
			days = 0
		}
		total += math.Min(days/famFullDays, 1) * famMaxDuration
	}
	// 交流量：会话与消息两条曲线相加
	total += satLog(in.Conversations, famFullConvs) * famMaxConvs
	total += satLog(in.Messages, famFullMsgs) * famMaxMessages
	// 记忆：记忆条数 + 画像非空；关闭记忆整体记 0
	if in.MemoryEnabled {
		total += satLog(in.Memories, famFullMemories) * famMaxMemories
		if in.ProfileReady {
			total += famMaxProfile
		}
	}
	return int(math.Round(math.Min(math.Max(total, 0), 100)))
}

// familiarityLevel 按分数分级：0–19 初识，20–39 认识，40–59 了解，
// 60–79 熟悉，80–100 默契。
func familiarityLevel(score int) string {
	switch {
	case score >= 80:
		return FamiliarityKindred
	case score >= 60:
		return FamiliarityClose
	case score >= 40:
		return FamiliarityKnownWell
	case score >= 20:
		return FamiliarityAcquainted
	default:
		return FamiliarityStranger
	}
}

// familiarityTips 挑选至多 3 条改进建议（前端按枚举翻译文案），顺序与契约
// 一致：先说记忆开关，再说交流量，最后说画像。都满足时为空数组。画像建议
// 只在开着记忆时给——记忆关着时画像不参与召回与打分，建了也没有意义。
func familiarityTips(in familiarityInput) []string {
	tips := make([]string, 0, 3)
	if !in.MemoryEnabled {
		tips = append(tips, TipEnableMemory)
	}
	if in.Conversations < famTipMinConvs || in.Messages < famTipMinMsgs {
		tips = append(tips, TipChatMore)
	}
	if in.MemoryEnabled && !in.ProfileReady {
		tips = append(tips, TipBuildProfile)
	}
	return tips
}

// familiarityAggregates 汇总熟悉度的原始指标：会话与消息经 UsageTimeline、
// 记忆池与画像经 MemoryInsight。窄接口未注入的项按零值处理（部分单测环境），
// 查询失败统一包成内部错误上抛——熟悉度接口要如实报错，不静默给假数据。
func (s *Service) familiarityAggregates(ctx context.Context, userID string, a *Agent) (FamiliarityMetricsDTO, int64, error) {
	var metrics FamiliarityMetricsDTO
	// 计分口径的记忆条数：独立池取独立池条数，全局范围取全局池条数
	var memCount int64
	scope := memoryScopeOrDefault(a.MemoryScope)
	if s.memInsight != nil {
		own, shared, err := s.memInsight.PoolCounts(ctx, userID, a.ID)
		if err != nil {
			return FamiliarityMetricsDTO{}, 0, errs.ErrInternal.WithDetail("统计记忆池条数失败: " + errs.From(err).Detail())
		}
		metrics.MemoriesShared = shared
		if scope == MemoryScopeIsolated {
			// 只有独立池的条数才属于这个智能体自己；全局范围契约恒为 0
			metrics.MemoriesOwn = own
			memCount = own
		} else {
			memCount = shared
		}
		ready, err := s.memInsight.ProfileReady(ctx, userID)
		if err != nil {
			return FamiliarityMetricsDTO{}, 0, errs.ErrInternal.WithDetail("查询用户画像失败: " + errs.From(err).Detail())
		}
		metrics.ProfileReady = ready
	}
	if s.chatUsage != nil {
		convs, msgs, first, last, err := s.chatUsage.AgentUsageStats(ctx, userID, a.ID)
		if err != nil {
			return FamiliarityMetricsDTO{}, 0, errs.ErrInternal.WithDetail("统计会话与消息数失败: " + errs.From(err).Detail())
		}
		metrics.Conversations = convs
		metrics.Messages = msgs
		metrics.FirstChattedAt = first
		metrics.LastActiveAt = last
	}
	return metrics, memCount, nil
}

// Familiarity 返回当前用户与某智能体的熟悉度。权限与 Get 同一口径：只能查
// 自己的自建智能体或内置智能体，别人的与不存在的一律 404（不区分，避免拿
// ID 探测他人智能体的存在性）。内置智能体不落库，记忆按全局池算。
func (s *Service) Familiarity(ctx context.Context, userID, agentID string) (AgentFamiliarityDTO, error) {
	a, err := s.Get(ctx, userID, agentID)
	if err != nil {
		return AgentFamiliarityDTO{}, err
	}
	metrics, memCount, err := s.familiarityAggregates(ctx, userID, a)
	if err != nil {
		return AgentFamiliarityDTO{}, err
	}
	in := familiarityInput{
		Conversations:  metrics.Conversations,
		Messages:       metrics.Messages,
		Memories:       memCount,
		MemoryEnabled:  a.MemoryEnabled,
		ProfileReady:   metrics.ProfileReady,
		FirstChattedAt: metrics.FirstChattedAt,
		Now:            time.Now().UTC(),
	}
	score := familiarityScore(in)
	return AgentFamiliarityDTO{
		Score:   score,
		Level:   familiarityLevel(score),
		Metrics: metrics,
		Tips:    familiarityTips(in),
	}, nil
}

// ContextFacts 返回对话上下文事实行需要的最小事实（对话模块经装配层的
// chat.FamiliaritySource 窄接口调用，不让 chat 读本模块的表）：与该智能体的
// 会话数、消息数（对话口径，见 UsageTimeline），以及「该智能体当前记得的
// 条数」——关闭记忆恒为 0 且连 COUNT 都不做（记了也召回不了，「记得」不
// 成立），开启时按计分口径只查一个池（独立池或全局池）。这是每轮生成都要
// 跑的热路径，与 Familiarity 的全量聚合分开：画像判定（整行读取）与另一个
// 池的 COUNT 在这里用不到，全部跳过。权限与 Familiarity 同一口径。失败原样
// 上抛，由对话侧降级省略事实行。
func (s *Service) ContextFacts(ctx context.Context, userID, agentID string) (conversations, messages, memories int64, err error) {
	a, err := s.Get(ctx, userID, agentID)
	if err != nil {
		return 0, 0, 0, err
	}
	if s.chatUsage != nil {
		convs, msgs, _, _, err := s.chatUsage.AgentUsageStats(ctx, userID, a.ID)
		if err != nil {
			return 0, 0, 0, errs.ErrInternal.WithDetail("统计会话与消息数失败: " + errs.From(err).Detail())
		}
		conversations, messages = convs, msgs
	}
	if a.MemoryEnabled && s.memInsight != nil {
		ownPool := memoryScopeOrDefault(a.MemoryScope) == MemoryScopeIsolated
		k, err := s.memInsight.PoolCount(ctx, userID, a.ID, ownPool)
		if err != nil {
			return 0, 0, 0, errs.ErrInternal.WithDetail("统计记忆条数失败: " + errs.From(err).Detail())
		}
		memories = k
	}
	return conversations, messages, memories, nil
}
