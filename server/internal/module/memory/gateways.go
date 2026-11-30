package memory

import (
	"context"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ExtractQueue 是记忆抽取任务队列，拓扑在 internal/infra/mq 一次性声明，
// 本模块只在 registry 里登记消费者，不自建拓扑。
const ExtractQueue = "agentmate.memory"

// ExtractionCandidate 是对话模块领取到的一条待抽取会话。
type ExtractionCandidate struct {
	ConversationID string
	UserID         string
	UntilMessageID string
}

// ChatMessage 是记忆视角下的消息：抽取提示词只需要角色、时间与正文。
type ChatMessage struct {
	ID        string
	Role      string
	Content   string
	CreatedAt time.Time
}

// ChatConversation 是记忆视角下的会话：抽取需要归属、标题与智能体。
type ChatConversation struct {
	ID            string
	UserID        string
	AgentID       string
	Title         string
	MemoryEnabled bool
}

// ExtractionState 是会话抽取状态的快照（幂等、退避与清空判定的依据）。
type ExtractionState struct {
	// AfterMessageID 是已抽取水位；空串表示从未抽取过。
	AfterMessageID string
	// ScheduledUntil 是在途标记；空串表示无在途任务。
	ScheduledUntil string
	// NextAttemptAt 是失败退避的下次允许领取时间；零值表示无退避。
	NextAttemptAt time.Time
	// ClaimedAt 是当前在途任务的领取时间；零值表示未知（迁移前的旧数据）。
	// 清空判定的口径：领取早于清空的任务直接丢弃（问题清单决定 21）。
	ClaimedAt time.Time
}

// ChatGateway 是本模块向对话模块声明的窄接口：记忆抽取的领取、结束、
// 消息读取与会话查询。实现由装配层适配 chat.Service，本模块不依赖其类型。
type ChatGateway interface {
	// ClaimMemoryExtractions 领取待抽取的会话：原子地把在途标记置为
	// 最新消息 ID 后返回。
	ClaimMemoryExtractions(ctx context.Context, idleBefore time.Time, limit int) ([]ExtractionCandidate, error)
	// FinishMemoryExtraction 结束一次抽取：ok 为真推进已抽取水位并清零
	// 失败次数；为假记一次失败（达到上限放弃这批并推进水位，否则清掉
	// 在途标记等待重试）。
	FinishMemoryExtraction(ctx context.Context, conversationID, untilMessageID string, ok bool) error
	// MessagesBetween 取两个消息 ID 之间的消息（按时间正序）；
	// afterMessageID 为空表示从头开始。
	MessagesBetween(ctx context.Context, conversationID, afterMessageID, untilMessageID string) ([]ChatMessage, error)
	// MemoryExtractionState 返回会话的抽取状态。
	MemoryExtractionState(ctx context.Context, userID, conversationID string) (ExtractionState, error)
	// GetConversation 取会话（带归属校验，会话不存在时返回错误）。
	GetConversation(ctx context.Context, userID, conversationID string) (ChatConversation, error)
}

// StuckReleaser 是对话模块的可选能力：清理卡住的在途抽取标记。
// 每分钟领取任务兜底用；实现未接线时跳过该步骤（记日志，不影响其余流程）。
type StuckReleaser interface {
	// ReleaseStuckMemoryExtractions 把在途任务存在、但最近消息早于
	// stuckBefore 的会话按失败结束处理，返回处理的数量。
	ReleaseStuckMemoryExtractions(ctx context.Context, stuckBefore time.Time) (int, error)
}

// ExtractionReleaser 是对话模块的可选能力：把在途标记退回重试状态但**不计
// 失败次数**（P2-B10）。领取任务把任务投进队列失败时用：发布失败是队列的
// 暂时性抖动，不应消耗对话模块的失败上限。未接线时领取任务放弃本轮发布
// 并保留在途标记，等 StuckReleaser 在后续轮次清理。
type ExtractionReleaser interface {
	// ReleaseMemoryExtraction 把该会话的在途标记（必须等于 untilMessageID）
	// 清掉等待重新领取，不记失败、不推进水位。
	ReleaseMemoryExtraction(ctx context.Context, conversationID, untilMessageID string) error
}

// MessageFetcher 是对话模块的可选能力：按 ID 取单条消息（P3：溯源接口
// 只取依据那一条，不整段会话读回）。未接线时溯源退回 MessagesBetween。
type MessageFetcher interface {
	// Message 按会话与消息 ID 取一条消息（带归属校验），不存在返回错误。
	Message(ctx context.Context, userID, conversationID, messageID string) (ChatMessage, error)
}

// ChatModel 是本模块用到的非流式对话能力（llm.Adapter 的子集）。
type ChatModel interface {
	Chat(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error)
}

// ModelGateway 按用户解析模型能力：向量与重排序取用户的默认渠道，
// 对话取会话智能体配置的模型。实现由装配层适配 providers 与 agents，
// 返回值里的模型实现已是带上游端点的现成实例。
type ModelGateway interface {
	// EmbedderFor 返回该用户向量渠道的实现与模型 ID；未配置向量渠道时
	// 返回错误（召回降级为不带记忆，抽取只做精确去重）。
	EmbedderFor(ctx context.Context, userID string) (embedder llm.Embedder, modelID string, err error)
	// RerankerFor 返回该用户重排序渠道的实现与模型 ID；未配置时返回错误
	// （召回退化为直接用向量相似度当相关度）。
	RerankerFor(ctx context.Context, userID string) (reranker llm.Reranker, modelID string, err error)
	// ChatFor 按会话智能体解析对话模型（智能体未配渠道时用用户默认
	// 对话渠道，未配模型时取该渠道第一个对话模型）。
	ChatFor(ctx context.Context, userID, agentID string) (chat ChatModel, modelID string, err error)
}

// MQPublisher 是本模块向队列基础设施声明的窄接口：发布抽取任务。
type MQPublisher interface {
	Publish(ctx context.Context, queue string, body []byte) error
}

// AgentMemoryInfo 是本模块视角下的智能体摘要：只需知道归属校验后的存在性、
// 是否内置与记忆范围（global / isolated）。
type AgentMemoryInfo struct {
	ID          string
	IsBuiltin   bool
	MemoryScope string
}

// AgentGateway 是本模块向智能体模块声明的窄接口：查询智能体的记忆范围与
// 校验自建智能体是否仍存在且属于当前用户。实现由装配层适配 agents.Service。
type AgentGateway interface {
	// GetAgent 按用户与智能体 ID 返回信息（含内置智能体）。智能体不存在、
	// 已删除或不属于当前用户时返回 (nil, nil)；仅真正故障返回 error。
	GetAgent(ctx context.Context, userID, agentID string) (*AgentMemoryInfo, error)
}
