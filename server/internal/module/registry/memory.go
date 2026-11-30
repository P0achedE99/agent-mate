// memory 模块的自我登记：挂 /api/v1/memories* 与 /api/v1/memory/settings，
// 登记 agentmate.memory 队列的抽取任务消费者与两个周期任务。
// 渠道、智能体、对话三个跨模块依赖在本文件里适配成本模块声明的窄接口，
// memory 包自身不导入这些模块的具体类型。
package registry

import (
	"context"
	"net/http"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/memory"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func init() {
	Register(Definition{
		Name:  "memory",
		Order: 60, // 依赖渠道（20）、文件（30）、智能体（40）、会话（50）之后装配
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newMemoryService(c)
			h := memory.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		Worker: func(w *app.Worker) map[string]app.ConsumerFunc {
			c := w.C()
			svc := newMemoryService(c)
			return map[string]app.ConsumerFunc{
				memory.ExtractQueue: func(ctx context.Context, d amqp.Delivery) error {
					return svc.HandleExtractTask(ctx, d.Body)
				},
			}
		},
		// 周期任务：每分钟领取待抽取的会话并投递任务（含卡住标记清理）；
		// 每日一次整理。任务内部的互斥由 app.Job 的 Redis 锁保证。整理是
		// 长间隔任务，打开 CatchUp：Worker 重启后若已超过间隔立即补跑
		//（P2-2，否则每次更新脚本重启都会让整理永远轮不到）。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newMemoryService(w.C())
			return []app.Job{
				{Name: "memory.claim", Every: time.Minute, Timeout: 30 * time.Second, Run: svc.RunClaimPass},
				{Name: "memory.tidy", Every: 24 * time.Hour, Timeout: 10 * time.Minute, Run: svc.RunDailyTidy, CatchUp: true},
			}
		},
	})
}

// newMemoryService 构造记忆模块服务并完成窄接口适配。providers 的 service
// 无状态，按各注册文件的同一方式现场构造实例；智能体用全进程共享实例
// （见 registry/agents.go），对话网关与 chat_shared_test.go 共用全进程
// 唯一的 chat.Service。
func newMemoryService(c *app.Container) *memory.Service {
	prov := newProvidersService(c)
	agSvc := sharedAgentsService(c)
	svc := memory.NewService(
		memory.NewRepo(c.DB),
		chatMemoryGateway{inner: sharedChatService(c)},
		memoryModelGateway{prov: prov, agents: agSvc},
		memoryMQPublisher{inner: c.MQ},
		memoryKV{inner: c.Redis},
		c.Logger,
	)
	svc.SetAgentGateway(memoryAgentGateway{inner: agSvc})
	return svc
}

// memoryAgentGateway 把智能体模块的 service 适配成 memory.AgentGateway，
// 供记忆范围查询、自建智能体归属校验与每日整理清理已删智能体独立池使用。
var _ memory.AgentGateway = memoryAgentGateway{}

type memoryAgentGateway struct{ inner *agents.Service }

// GetAgent 按用户与智能体 ID 查询智能体；不存在或不属于当前用户时返回 (nil, nil)。
func (g memoryAgentGateway) GetAgent(ctx context.Context, userID, agentID string) (*memory.AgentMemoryInfo, error) {
	a, err := g.inner.Get(ctx, userID, agentID)
	if err != nil {
		if errs.From(err).HTTP == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	if a == nil {
		return nil, nil
	}
	return &memory.AgentMemoryInfo{
		ID:          a.ID,
		IsBuiltin:   a.IsBuiltin,
		MemoryScope: a.MemoryScope,
	}, nil
}

// memoryPoolMigrationGateway 把记忆模块的 service 适配成 agents.MemoryPoolMigrator：
// 智能体的记忆范围从 isolated 切到 global 时，把独立池记忆迁入全局池
// （内容哈希已存在的跳过）。agents 包不导入 memory 包，适配落在注册文件；
// 只需要仓储一个依赖，service 其余网关留空（迁移方法只走 st）。
type memoryPoolMigrationGateway struct {
	c    *app.Container
	once sync.Once
	svc  *memory.Service
}

// service 懒解析记忆服务（进程内一次，迁移专用实例）。
func (g *memoryPoolMigrationGateway) service() *memory.Service {
	g.once.Do(func() {
		g.svc = memory.NewService(memory.NewRepo(g.c.DB), nil, nil, nil, nil, g.c.Logger)
	})
	return g.svc
}

// MigrateIsolatedPoolToGlobal 实现 agents.MemoryPoolMigrator。
func (g *memoryPoolMigrationGateway) MigrateIsolatedPoolToGlobal(ctx context.Context, userID, agentID string) (int64, error) {
	return g.service().MigrateIsolatedPoolToGlobal(ctx, userID, agentID)
}

// chatMemoryGateway 把对话模块的 service 适配成 memory.ChatGateway，
// 字段换算按 memory 包声明的窄接口一一对应。五个必需方法 + 卡住清理、
// 不计失败释放、单条消息读取都是直接转发，没有靠类型断言兜底的分支；
// 编译期断言保证接口一致（P2-3：后两个可选能力此前声明了却没接线，
// 发布失败后任务要白等 30 分钟、溯源要多读整段会话）。
var (
	_ memory.ChatGateway        = chatMemoryGateway{}
	_ memory.StuckReleaser      = chatMemoryGateway{}
	_ memory.ExtractionReleaser = chatMemoryGateway{}
	_ memory.MessageFetcher     = chatMemoryGateway{}
)

// chatMemoryGateway 把对话模块的 service 适配成 memory.ChatGateway，
// 字段换算按 memory 包声明的窄接口一一对应。
type chatMemoryGateway struct{ inner *chat.Service }

// ClaimMemoryExtractions 领取待抽取的会话。
func (g chatMemoryGateway) ClaimMemoryExtractions(ctx context.Context, idleBefore time.Time, limit int) ([]memory.ExtractionCandidate, error) {
	got, err := g.inner.ClaimMemoryExtractions(ctx, idleBefore, limit)
	if err != nil {
		return nil, err
	}
	out := make([]memory.ExtractionCandidate, 0, len(got))
	for _, c := range got {
		out = append(out, memory.ExtractionCandidate{ConversationID: c.ConversationID, UserID: c.UserID, UntilMessageID: c.UntilMessageID})
	}
	return out, nil
}

// FinishMemoryExtraction 结束一次抽取。
func (g chatMemoryGateway) FinishMemoryExtraction(ctx context.Context, conversationID, untilMessageID string, ok bool) error {
	return g.inner.FinishMemoryExtraction(ctx, conversationID, untilMessageID, ok)
}

// MessagesBetween 取两个消息 ID 之间的消息。
func (g chatMemoryGateway) MessagesBetween(ctx context.Context, conversationID, afterMessageID, untilMessageID string) ([]memory.ChatMessage, error) {
	got, err := g.inner.MessagesBetween(ctx, conversationID, afterMessageID, untilMessageID)
	if err != nil {
		return nil, err
	}
	out := make([]memory.ChatMessage, 0, len(got))
	for _, m := range got {
		out = append(out, memory.ChatMessage{ID: m.ID, Role: m.Role, Content: m.Content, CreatedAt: m.CreatedAt})
	}
	return out, nil
}

// MemoryExtractionState 返回会话的抽取状态（水位、在途标记、退避与领取时间）。
func (g chatMemoryGateway) MemoryExtractionState(ctx context.Context, userID, conversationID string) (memory.ExtractionState, error) {
	got, err := g.inner.MemoryExtractionState(ctx, userID, conversationID)
	if err != nil {
		return memory.ExtractionState{}, err
	}
	out := memory.ExtractionState{AfterMessageID: got.AfterMessageID, ScheduledUntil: got.ScheduledUntil}
	if got.NextAttemptAt != nil {
		out.NextAttemptAt = *got.NextAttemptAt
	}
	if got.ClaimedAt != nil {
		out.ClaimedAt = *got.ClaimedAt
	}
	return out, nil
}

// GetConversation 取会话（带归属校验）。会话级开关与智能体级开关在这里
// 取与：智能体的记忆开关关闭后仍可能有已排队的抽取任务，把合并结果作为
// 「会话是否参与抽取」交给抽取侧，让这些任务被跳过并推进水位，而不是把
// 关闭期间（或开关切换瞬间）的消息抽成记忆。AgentMemoryEnabled 由
// chat.Service.GetConversation 带出；nil 表示开启（网关未接线/内置智能体）。
func (g chatMemoryGateway) GetConversation(ctx context.Context, userID, conversationID string) (memory.ChatConversation, error) {
	conv, err := g.inner.GetConversation(ctx, userID, conversationID)
	if err != nil {
		return memory.ChatConversation{}, err
	}
	return memory.ChatConversation{
		ID:            conv.ID,
		UserID:        conv.UserID,
		AgentID:       conv.AgentID,
		Title:         conv.Title,
		MemoryEnabled: mergeMemoryEnabled(conv.MemoryEnabled, conv.AgentMemoryEnabled),
	}, nil
}

// mergeMemoryEnabled 合并会话级与智能体级的记忆开关：两级都开启才参与抽取。
func mergeMemoryEnabled(conv bool, agent *bool) bool {
	if agent != nil && !*agent {
		return false
	}
	return conv
}

// ReleaseStuckMemoryExtractions 清理卡住的在途抽取标记（StuckReleaser）。
func (g chatMemoryGateway) ReleaseStuckMemoryExtractions(ctx context.Context, stuckBefore time.Time) (int, error) {
	return g.inner.ReleaseStuckMemoryExtractions(ctx, stuckBefore)
}

// ReleaseMemoryExtraction 不计失败的释放（ExtractionReleaser，P2-3）。
func (g chatMemoryGateway) ReleaseMemoryExtraction(ctx context.Context, conversationID, untilMessageID string) error {
	return g.inner.ReleaseMemoryExtraction(ctx, conversationID, untilMessageID)
}

// Message 按会话与消息 ID 取单条消息（MessageFetcher，P2-3）。
func (g chatMemoryGateway) Message(ctx context.Context, userID, conversationID, messageID string) (memory.ChatMessage, error) {
	m, err := g.inner.Message(ctx, userID, conversationID, messageID)
	if err != nil {
		return memory.ChatMessage{}, err
	}
	return memory.ChatMessage{ID: m.ID, Role: m.Role, Content: m.Content, CreatedAt: m.CreatedAt}, nil
}

// memoryModelGateway 把渠道与智能体模块的 service 适配成 memory.ModelGateway：
// 向量与重排序取用户默认渠道，对话取会话智能体配置的模型。
type memoryModelGateway struct {
	prov   *providers.Service
	agents *agents.Service
}

// EmbedderFor 返回该用户向量渠道的实现与模型 ID。
func (g memoryModelGateway) EmbedderFor(ctx context.Context, userID string) (llm.Embedder, string, error) {
	ad, modelID, err := g.capabilityModel(ctx, userID, providers.CapEmbedding)
	if err != nil {
		return nil, "", err
	}
	e, ok := ad.(llm.Embedder)
	if !ok {
		return nil, "", memory.ErrChannelNoModel.WithDetail("该渠道类型不支持向量能力")
	}
	return e, modelID, nil
}

// RerankerFor 返回该用户重排序渠道的实现与模型 ID。
func (g memoryModelGateway) RerankerFor(ctx context.Context, userID string) (llm.Reranker, string, error) {
	ad, modelID, err := g.capabilityModel(ctx, userID, providers.CapRerank)
	if err != nil {
		return nil, "", err
	}
	r, ok := ad.(llm.Reranker)
	if !ok {
		return nil, "", memory.ErrChannelNoModel.WithDetail("该渠道类型不支持重排序能力")
	}
	return r, modelID, nil
}

// capabilityModel 解析某能力的默认渠道并构造带观察者的模型网关，
// 取渠道里第一个具备该能力的模型。
func (g memoryModelGateway) capabilityModel(ctx context.Context, userID, capability string) (llm.Adapter, string, error) {
	r, err := g.prov.ResolveDefault(ctx, userID, capability)
	if err != nil {
		return nil, "", err
	}
	modelID := firstCapabilityModel(r, capability)
	if modelID == "" {
		return nil, "", memory.ErrChannelNoModel.WithDetail("渠道下没有具备 " + capability + " 能力的模型")
	}
	ad, err := llm.NewWithObserver(r.Endpoint(), g.prov.Observe(r.ID))
	if err != nil {
		return nil, "", err
	}
	return ad, modelID, nil
}

// ChatFor 按会话智能体解析对话模型：agentID 为空时（例如用户画像自动生成）
// 直接取用户的默认对话渠道与第一个对话模型；非空时按智能体配置解析，渠道为空
// 同样回落用户默认对话渠道。
func (g memoryModelGateway) ChatFor(ctx context.Context, userID, agentID string) (memory.ChatModel, string, error) {
	var (
		providerID string
		modelID    string
	)
	if agentID != "" {
		a, err := g.agents.Get(ctx, userID, agentID)
		if err != nil {
			return nil, "", err
		}
		providerID = a.ModelConfig.ProviderID
		modelID = a.ModelConfig.ModelID
	}
	var (
		r       *providers.Resolved
		resolve error
	)
	if providerID == "" {
		r, resolve = g.prov.ResolveDefault(ctx, userID, providers.CapChat)
	} else {
		r, resolve = g.prov.Resolve(ctx, userID, providerID)
	}
	if resolve != nil {
		return nil, "", resolve
	}
	if modelID == "" {
		modelID = firstCapabilityModel(r, providers.CapChat)
		if modelID == "" {
			return nil, "", memory.ErrChannelNoModel.WithDetail("渠道下没有具备对话能力的模型")
		}
	} else if !r.HasModel(modelID) {
		return nil, "", memory.ErrChannelNoModel.WithDetail("模型不在渠道的模型列表中")
	}
	ad, err := llm.NewWithObserver(r.Endpoint(), g.prov.Observe(r.ID))
	if err != nil {
		return nil, "", err
	}
	return ad, modelID, nil
}

// firstCapabilityModel 按能力挑选规则选模型 ID（与渠道连通性测试的自动
// 选模型走同一份规则，见 providers.SelectCapabilityModel）：rerank/embedding
// 优先选「专司这一能力」的模型，跳过被渠道误标能力的向量模型；chat 等照旧
// 取第一个。签名保持稳定，knowledge、chat、todo、finance、memory、voicenote
// 都在用它。
func firstCapabilityModel(r *providers.Resolved, capability string) string {
	caps := make([]providers.ModelCaps, 0, len(r.Models))
	for _, m := range r.Models {
		caps = append(caps, providers.ModelCaps{ID: m.ID, Capabilities: m.Capabilities})
	}
	return providers.SelectCapabilityModel(caps, capability)
}

// memoryMQPublisher 把 RabbitMQ 连接适配成 memory.MQPublisher。
type memoryMQPublisher struct{ inner *mqx.Conn }

// Publish 发布一条消息到指定队列。
func (p memoryMQPublisher) Publish(ctx context.Context, queue string, body []byte) error {
	return p.inner.Publish(ctx, queue, body)
}

// memoryKV 把 Redis 连接适配成 memory.KVStore（整理游标的续跑，P2-4）。
// Redis 客户端为 nil 时全部空实现：没有续跑，整理每轮从头扫。
type memoryKV struct{ inner *redisx.Client }

// Get 取键值；键不存在或客户端缺失返回空串。
func (k memoryKV) Get(ctx context.Context, key string) string {
	if k.inner == nil {
		return ""
	}
	val, err := k.inner.Raw().Get(ctx, k.inner.Key(key)).Result()
	if err != nil {
		return ""
	}
	return val
}

// Set 写入键值（带前缀）与存活时间；客户端缺失时静默成功。
func (k memoryKV) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	if k.inner == nil {
		return nil
	}
	return k.inner.Raw().Set(ctx, k.inner.Key(key), val, ttl).Err()
}

// Del 删除键；客户端缺失时静默成功。
func (k memoryKV) Del(ctx context.Context, key string) error {
	if k.inner == nil {
		return nil
	}
	return k.inner.Raw().Del(ctx, k.inner.Key(key)).Err()
}
