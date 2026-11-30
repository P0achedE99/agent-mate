package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/deepseek"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- 跨模块窄接口：本模块声明需要的能力，实现由注册文件适配 ----

// AgentProfile 是本模块视角下的智能体画像（运行回答与标题生成都要用）。
type AgentProfile struct {
	ID              string
	Name            string
	SystemPrompt    string
	ProviderID      string // 为空表示用用户默认对话渠道
	ModelID         string // 为空表示取渠道下第一个对话模型
	Temperature     float64
	TopP            float64
	MaxOutputTokens int
	EnabledTools    []string
	// KnowledgeBaseIDs 是挂载的知识库 ID：非空时每轮回答前自动检索注入，
	// knowledge_search 工具也只检索这些库。
	KnowledgeBaseIDs []string
	// MemoryEnabled 是智能体级记忆开关：nil 表示开启（内置智能体与旧装配
	// 路径缺省开启），false 表示该智能体不参与记忆召回与抽取。
	MemoryEnabled *bool
	// Variables 是智能体声明的提示词变量名（创建/切换会话时过滤变量用）
	Variables []string
	// AllowSubagent 是「允许派发子 agent 任务」开关：true 时普通对话里
	// 装配 task_dispatch 隐式工具（规划书 T3；无头运行不装配——只允许
	// 一层子 agent）。
	AllowSubagent bool
	// Tone / ToneCustom 是智能体的回复语气设置（迁移 000059）：Tone 空串
	// 表示「跟随用户偏好」（内置智能体恒空），custom 时用 ToneCustom。
	// 生效优先级见 tone.go 的 resolveReplyTone。
	Tone       string
	ToneCustom string
	// IsBuiltin 是内置智能体标记：内置智能体不落库、不可能挂载技能包，
	// 技能包索引加载直接短路（省一次每轮必然为空的查询）。
	IsBuiltin bool
}

// AgentGateway 是本模块向智能体模块声明的能力（窄接口）。
type AgentGateway interface {
	// Get 取智能体完整画像（含内置智能体），带归属校验。
	Get(ctx context.Context, userID, agentID string) (*AgentProfile, error)
	// Brief 取智能体摘要（会话列表展示用），不做归属校验（摘要不含敏感内容）。
	Brief(ctx context.Context, agentID string) (AgentBriefDTO, error)
	// MemoryDisabledAgentIDs 返回关闭了记忆的智能体 ID 集合：抽取领取在
	// SQL 里排除这些智能体的会话（领取后再释放会让它们每轮都被空领一次）。
	// 查询失败按错误上抛、本轮不领取（下轮重试），绝不带着空排除集继续，
	// 否则关闭记忆的会话会被抽成记忆。
	MemoryDisabledAgentIDs(ctx context.Context) ([]string, error)
}

// MainAgentProvider 是主对话缺省智能体的独立窄接口（迁移 000044）：返回
// 主对话首次创建时绑定的智能体 ID（内置「通用助手」，缺失时第一个内置）。
// 不并进 AgentGateway——那个接口的假实现散在别的模块的测试里，主对话用
// 不到的场景不该被迫跟着改。实现由注册文件适配；为 nil 时（未接线）主
// 对话取或建返回明确错误。
type MainAgentProvider interface {
	MainAgentID(ctx context.Context) (string, error)
}

// ChatModelResolution 是解析后的对话模型调用要素。APIKey 只进 Endpoint，
// 不得写日志或任何响应。
type ChatModelResolution struct {
	ProviderID string
	Endpoint   struct {
		Type    string
		BaseURL string
		APIKey  string
	}
	ModelID string
}

// ChannelGateway 是本模块向渠道模块声明的能力（窄接口）。
// 渠道与模型的解析规则（默认渠道、第一个对话模型）由适配层完成。
type ChannelGateway interface {
	// ResolveChatModel 解析对话模型：providerID 为空取用户默认对话渠道，
	// modelID 为空取该渠道第一个对话模型；都解析不到返回错误（由本模块转成
	// errNoChatChannel 提示）。
	ResolveChatModel(ctx context.Context, userID, providerID, modelID string) (ChatModelResolution, error)
	// ResolveToolChannel 解析某能力的默认渠道（搜索、抓取工具用）。
	ResolveToolChannel(ctx context.Context, userID, capability string) (ChatModelResolution, error)
	// Observe 返回渠道的用量观察者（接到 usagex），挂到模型网关上。
	Observe(providerID string) llm.Observer
}

// FileMeta 是本模块视角下的文件元数据。
type FileMeta struct {
	ID        string
	FileName  string
	MimeType  string
	SizeBytes int64
	Purpose   string
	// ExpiresAt 是媒体文件的预计过期时刻（对话里的图片和视频只保留 7 天）；
	// 非媒体用途为 nil。附件快照随消息落库时带上，过期后客户端能标注。
	ExpiresAt *time.Time
}

// FileExpiry 是网关 ExpiryOf 的行：文件的预计过期时刻与实际清理时刻
// （保留期信息，供补齐旧附件快照缺失的 expires_at）。
type FileExpiry struct {
	ExpiresAt *time.Time
	ExpiredAt *time.Time
}

// FileGateway 是本模块向文件模块声明的能力（窄接口）。
type FileGateway interface {
	// Get 按 ID 取文件元数据（带用户校验，非本人文件按不存在处理）。
	Get(ctx context.Context, userID, fileID string) (*FileMeta, error)
	// Presign 生成预签名下载地址。
	Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (string, error)
	// ExpiryOf 批量取文件的保留期信息（不受过期拦截，已过期文件同样返回）：
	// 补齐旧附件快照缺失的 expires_at 用。
	ExpiryOf(ctx context.Context, userID string, fileIDs []string) (map[string]FileExpiry, error)
}

// Recalled 是注入提示词的一条已召回记忆。
type Recalled struct {
	ID        string
	Type      string // profile / preference / ongoing / event
	Content   string
	Sensitive bool // 敏感记忆标记：注入时附「不主动提起」的提示
}

// MemoryRecall 是本模块向记忆模块声明的召回窄接口：按当前提问召回最相关的
// 已积累记忆。实现由装配层适配；为 nil 时（记忆模块未接线）跳过召回。
type MemoryRecall interface {
	// Recall 用当前会话智能体、提问与会话标题召回记忆；失败返回错误，调用方
	// 降级为不带记忆继续生成。agentID 用于记忆模块判定读全局池还是智能体独立池。
	Recall(ctx context.Context, userID, agentID, query, conversationTitle string, limit int) ([]Recalled, error)
	// InstructionLike 判断一段文本是否像指令或提示词片段。注入前的过滤
	// 必须与记忆保存侧共用同一份名单（P3：两份名单各自维护必然漂移），
	// 由装配层适配到记忆模块的实现。
	InstructionLike(content string) bool
}

// memoryRecallBudget 是召回注入的整体预算：超时即放弃注入，绝不拖慢回答。
const memoryRecallBudget = 1200 * time.Millisecond

// KnowledgeHit 是一次知识库检索命中的单个分块（本模块视角的精简形状，
// 只带注入、引用与前端定位需要的字段）。
type KnowledgeHit struct {
	ChunkID         string
	DocumentID      string
	DocumentTitle   string
	KnowledgeBaseID string
	Content         string
	Page            *int     // 可空：PDF 等按页文档才有
	Section         *string  // 可空：所属标题
	VectorScore     *float64 // 可空：向量相似度（1 - 余弦距离），关键词单独命中的没有
	RerankScore     *float64 // 可空：重排序归一化分，实际执行了重排序才有
}

// KnowledgeRetriever 是本模块向知识库模块声明的检索窄接口：在给定的一批
// 知识库里做混合检索（可访问性校验、向量化与融合都在知识库模块内部完成）。
// 实现由装配层适配；为 nil 时（知识库模块未接线）跳过检索，回答照常。
type KnowledgeRetriever interface {
	// Search 用 query 在 kbIDs 里检索，返回按相关度排序的候选（条数可能
	// 多于 topK，供调用方按分数阈值过滤后自行截回）；不可访问的库（被删
	// 或取消共享）被检索侧跳过并记日志，不按错误返回。
	Search(ctx context.Context, userID string, kbIDs []string, query string, topK int) ([]KnowledgeHit, error)
}

// memoryRecallLimit 是单次注入的记忆条数上限。
const memoryRecallLimit = 8

// ExtractionCandidate 是记忆模块领取到的一条待抽取会话。
type ExtractionCandidate struct {
	ConversationID string
	UserID         string
	UntilMessageID string
}

// MQPublisher 是本模块向消息队列声明的能力（窄接口）。
type MQPublisher interface {
	Publish(ctx context.Context, queue string, body []byte) error
}

// GenerationModel 是一次生成对模型的全部依赖：流式对话走 ChatStream，
// 标题生成走 Chat。infra/llm 的 Adapter 满足它，测试用假实现。
type GenerationModel interface {
	ChatStream(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error)
	Chat(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error)
}

// ModelFactory 由渠道解析结果构造模型适配器；测试注入脚本化的假模型。
type ModelFactory func(ctx context.Context, res ChatModelResolution) (GenerationModel, error)

// defaultModelFactory 返回接真实模型网关的工厂，挂上渠道的用量观察者。
func defaultModelFactory(gw ChannelGateway) ModelFactory {
	return func(_ context.Context, res ChatModelResolution) (GenerationModel, error) {
		ep := llm.Endpoint{Type: res.Endpoint.Type, BaseURL: res.Endpoint.BaseURL, APIKey: res.Endpoint.APIKey}
		return llm.NewWithObserver(ep, gw.Observe(res.ProviderID))
	}
}

// ---- 服务 ----

// 每个用户并发生成数的上限（契约：超限返回 429）。进程内计数，多实例部署
// 时上限按实例数均摊，作为软限制可接受。
const maxUserGenerations = 5

// defaultFinalizeTimeout 是生成收尾的默认时长上限。
const defaultFinalizeTimeout = 10 * time.Second

// Service 是会话与消息的业务逻辑。
type Service struct {
	st       store
	agents   AgentGateway
	channels ChannelGateway
	files    FileGateway
	events   *EventHub
	redis    *redisx.Client
	mq       MQPublisher
	usage    *usagex.Recorder
	factory  ModelFactory
	log      zerolog.Logger
	actives  *activeRegistry
	httpCli  *http.Client // 图片附件下载用
	// cliMu/cliCache 按渠道缓存 DeepSeek 工具客户端：客户端自带进程内限流，
	// 每次调用新建实例会让限流失效。键含渠道 ID、地址与密钥，密钥轮换即失效。
	cliMu    sync.Mutex
	cliCache map[string]*deepseek.Client
	// finalizeTimeout 是生成收尾（落库、刷新会话时间、同步事件）的时长上限，
	// 数据库挂起时不能让收尾无限期占着登记与锁；测试可缩短。
	finalizeTimeout time.Duration
	// memory 是记忆模块的召回窄接口；nil 表示记忆模块未接线（跳过召回）。
	memory MemoryRecall
	// familiarity 是智能体模块的熟悉度事实窄接口（familiarity.go）；nil 表示
	// 未接线（上下文不附熟悉度事实行）。
	familiarity FamiliaritySource
	// knowledge 是知识库模块的检索窄接口；nil 表示未接线（不检索不注入）。
	knowledge KnowledgeRetriever
	// docParser 是文档解析窄接口（生产实现转发 infra/docparse，测试可注入
	// 假实现计数或阻塞）。附件类型校验与同步提取共用同一实例。
	docParser attachmentParser
	// docSource 是附件文件内容的窄接口（生产实现预签名下载，测试可注入
	// 假实现统计下载次数）。
	docSource attachmentSource
	// customTools 是自定义 HTTP 工具模块的网关；nil 表示未接线
	//（enabled_tools 里的 custom: 引用被跳过）。经 SetCustomTools 注入。
	customTools CustomToolGateway
	// mcpTools 是 MCP 模块的网关；nil 表示未接线（enabled_tools 里的 mcp:
	// 引用被跳过）。经 SetMcpTools 注入。
	mcpTools McpToolGateway
	// imagegen 是生图模块的网关；nil 表示未接线（enabled_tools 里的
	// image_generation 工具不装配）。经 SetImageGen 注入。
	imagegen ImageGenGateway
	// videoGen 是生视频模块的网关；nil 表示未接线（enabled_tools 里的
	// video_generation 工具不装配）。经 SetVideoGen 注入。
	videoGen VideoGenGateway
	// todoOps 是待办模块的网关；nil 表示未接线（enabled_tools 里的
	// todo_manage 工具不装配）。经 SetTodoTools 注入。
	todoOps TodoGateway
	// financeOps 是记账模块的网关；nil 表示未接线（enabled_tools 里的
	// expense_manage 工具不装配）。经 SetFinanceTools 注入。
	financeOps FinanceGateway
	// memoryOps 是记忆模块的写入网关（E6 记住 / 忘掉）；nil 表示未接线
	//（memory_manage 工具不装配）。经 SetMemoryOps 注入。
	memoryOps MemoryOpsGateway
	// voiceNoteOps 是速记模块的网关（主对话第二棒：voice_note_manage 工具）；
	// nil 表示未接线（工具不装配）。经 SetVoiceNoteTools 注入。
	voiceNoteOps VoiceNoteGateway
	// automationOps 是自动化模块的网关（主对话第二棒：automation_manage
	// 工具）；nil 表示未接线（工具不装配）。经 SetAutomationTools 注入。
	automationOps AutomationGateway
	// clipOps 是知识库模块的剪藏网关（D10：clip_page 工具）；nil 表示未
	// 接线（工具不装配）。经 SetClipTools 注入。
	clipOps ClipGateway
	// mainAgents 是主对话缺省智能体的网关；nil 表示未接线（主对话取或建
	// 报错）。经 SetMainAgents 注入。
	mainAgents MainAgentProvider
	// skills 是技能包模块的网关（索引 / 触发词命中 / skill_read）；nil 表示
	// 未接线（不装配工具、不注入，对话行为与没有技能包完全一致）。
	// 经 SetSkills 注入。
	skills SkillGateway
	// preferences 是 auth 模块的偏好读取网关（tone / tone_custom 投影）；
	// nil 表示未接线（用户偏好视为未设置，语气按自适应处理）。
	// 经 SetPreferences 注入。
	preferences PreferencesGateway
	// confirms 是敏感操作确认的进程内登记（见 sensitiveConfirms 的单实例说明）。
	confirms *sensitiveConfirms
	// taskOps 是派发子 agent 任务的网关（tool_task.go）：nil 时工具不装配。
	taskOps TaskDispatchGateway
	// avatarOps 是智能体模块的头像生成网关（tool_avatar.go 的 agent_avatar
	// 隐式工具）；nil 表示未接线（工具不装配）。经 SetAgentAvatarGen 注入。
	avatarOps AgentAvatarGen
	// onConfirmResolved 是无头会话敏感确认被回答后的回调（registry 接到
	// 任务模块的续跑）：返回错误沿确认接口透传（晚到 / 故障不再吞成 200）。
	// nil 时只写应答标记，任务侧由周期兜底处理。
	onConfirmResolved func(userID, conversationID, callID string, approved bool) error
	// confirmTimeout 是敏感确认等待的上限，经运行器选项传入；零值取运行器
	// 默认 5 分钟，测试可缩短。
	confirmTimeout time.Duration
	// toolsHook 是本轮装配工具表的观察点（仅测试用）：runGeneration 装配完
	// 工具后回调，让测试比对「模型实际收到的工具表」而不是另起一次
	// buildTools 的结果。生产路径恒为 nil。
	toolsHook func([]agentkit.Tool)
}

// NewService 构造服务。redis/usage/memory/knowledge 可为 nil（单测或对应
// 模块未接线）；factory 为 nil 时用 infra/llm 的真实网关（见 defaultModelFactory）。
func NewService(st store, agents AgentGateway, channels ChannelGateway, files FileGateway,
	events *EventHub, redis *redisx.Client, mq MQPublisher, usage *usagex.Recorder,
	memory MemoryRecall, logger zerolog.Logger, knowledge KnowledgeRetriever) *Service {
	httpCli := &http.Client{}
	s := &Service{
		st:              st,
		agents:          agents,
		channels:        channels,
		files:           files,
		events:          events,
		redis:           redis,
		mq:              mq,
		usage:           usage,
		factory:         defaultModelFactory(channels),
		log:             logger.With().Str("module", "chat").Logger(),
		actives:         newActiveRegistry(),
		httpCli:         httpCli,
		finalizeTimeout: defaultFinalizeTimeout,
		memory:          memory,
		knowledge:       knowledge,
		docParser:       docparseParser{},
		docSource:       presignSource{gw: files, cli: httpCli, maxBytes: maxDocBytes},
		confirms:        newSensitiveConfirms(),
	}
	return s
}

// SetCustomTools 注入自定义 HTTP 工具网关（装配层调用）。可选能力走注入器
// 而不是构造参数，与 tool.Service.SetReferenceGateway 同一做法：构造点很多
// （含其他模块的集成测试），可选项不值得为此改动全部构造点。未注入时
// custom: 引用被跳过。
func (s *Service) SetCustomTools(g CustomToolGateway) { s.customTools = g }

// SetMcpTools 注入 MCP 工具网关（装配层调用）。未注入时 enabled_tools 里的
// mcp: 引用被跳过。
func (s *Service) SetMcpTools(g McpToolGateway) { s.mcpTools = g }

// SetImageGen 注入生图网关（装配层调用）。未注入时 image_generation 工具
// 不装配。
func (s *Service) SetImageGen(g ImageGenGateway) { s.imagegen = g }

// SetVideoGen 注入生视频网关（装配层调用）。未注入时 video_generation 工具
// 不装配。
func (s *Service) SetVideoGen(g VideoGenGateway) { s.videoGen = g }

// SetTodoTools 注入待办网关（装配层调用）。未注入时 todo_manage 工具不装配。
func (s *Service) SetTodoTools(g TodoGateway) { s.todoOps = g }

// SetFinanceTools 注入记账网关（装配层调用）。未注入时 expense_manage 工具
// 不装配。
func (s *Service) SetFinanceTools(g FinanceGateway) { s.financeOps = g }

// SetMemoryOps 注入记忆写入网关（装配层调用）。未注入时 memory_manage 工具
// 不装配。
func (s *Service) SetMemoryOps(g MemoryOpsGateway) { s.memoryOps = g }

// SetVoiceNoteTools 注入速记网关（装配层调用）。未注入时 voice_note_manage
// 工具不装配。
func (s *Service) SetVoiceNoteTools(g VoiceNoteGateway) { s.voiceNoteOps = g }

// SetAutomationTools 注入自动化网关（装配层调用）。未注入时
// automation_manage 工具不装配。
func (s *Service) SetAutomationTools(g AutomationGateway) { s.automationOps = g }

// SetClipTools 注入知识库剪藏网关（装配层调用）。未注入时 clip_page 工具
// 不装配。
func (s *Service) SetClipTools(g ClipGateway) { s.clipOps = g }

// SetMainAgents 注入主对话缺省智能体网关（装配层调用）。
func (s *Service) SetMainAgents(g MainAgentProvider) { s.mainAgents = g }

// SetTaskTools 注入派发任务网关（装配层调用）。未注入时 task_dispatch
// 工具不装配。
func (s *Service) SetTaskTools(g TaskDispatchGateway) { s.taskOps = g }

// SetAgentAvatarGen 注入智能体头像生成网关（装配层调用）。未注入时
// agent_avatar 隐式工具不装配。
func (s *Service) SetAgentAvatarGen(g AgentAvatarGen) { s.avatarOps = g }

// SetConfirmResolved 注入无头会话确认回答后的回调（装配层调用）：确认
// 接口回答跨进程的待确认项后把决定转交任务侧续跑；返回的错误透传到确认
// 接口响应。未注入时任务侧由周期兜底处理。
func (s *Service) SetConfirmResolved(fn func(userID, conversationID, callID string, approved bool) error) {
	s.onConfirmResolved = fn
}

// MarkTaskConfirmExpired 在 Redis 留下「这确实是任务确认且已超时」的墓碑
// （任务侧兜底按拒绝收口时经窄接口调用）：确认接口据此把晚到回答归一为
// 已超时（11524），其余情况保持 11521 口径不变。TTL 覆盖客户端可能的
// 重试窗口。
func (s *Service) MarkTaskConfirmExpired(ctx context.Context, userID, conversationID, callID string) error {
	if s.redis == nil {
		return nil
	}
	key := s.redis.Key(taskConfirmExpiredKey(conversationID, callID))
	s.redis.Raw().Set(ctx, key, "1", s.confirmWait()+10*time.Minute)
	// 卡片回写：超时兜底按拒绝收口，发起对话里那张卡片置为已超时只读
	if ref, ok := s.loadTaskCardRef(ctx, conversationID, callID); ok {
		s.updateTaskConfirmCardByRef(ctx, userID, ref, CardResolutionExpired)
	}
	return nil
}

// Events 返回同步通道（供其他模块发布事件，见任务简报 J 节）。
func (s *Service) Events() Events { return s.events }

// ---- 会话管理 ----

// CreateRequest 新建会话入参。
type CreateRequest struct {
	AgentID       string
	Title         string            // 缺省「新对话」
	Variables     map[string]string // 提示词变量初值；智能体没有的变量名忽略
	MemoryEnabled *bool             // 会话级记忆开关；nil 取缺省值 true
	// Archived 是否以归档状态创建：HTTP 接口恒为 false（契约里创建请求
	// 没有 archived 字段），只有无头运行（automation.go）用它建归档会话，
	// 不污染侧栏的最近会话列表。
	Archived bool
	// Silent 不广播 conversation.updated(created)：无头运行建的会话没有
	// 人应该看到（侧栏不可见、其他设备也不需要同步它的出现）。
	Silent bool
	// IsMain 以主对话身份创建（迁移 000044）：标题固定「主对话」、带
	// is_main 标记。只有 MainConversation 的取或建路径使用，HTTP 创建接口
	// 恒为 false。撞了每人一个主对话的部分唯一索引时重读已有主对话返回。
	IsMain bool
}

// Create 新建会话。智能体不存在返回 404；标题缺省「新对话」。
func (s *Service) Create(ctx context.Context, userID string, req CreateRequest) (ConversationDTO, error) {
	if !validUUID(req.AgentID) {
		return ConversationDTO{}, errs.ErrNotFound.WithDetail("智能体不存在")
	}
	// 带归属校验的 Get：与切换智能体的口径一致，他人的自建智能体一律 404
	profile, err := s.agents.Get(ctx, userID, req.AgentID)
	if err != nil {
		return ConversationDTO{}, err
	}
	vars, err := filterConversationVariables(profile.Variables, req.Variables)
	if err != nil {
		return ConversationDTO{}, err
	}
	title := req.Title
	if title == "" {
		title = DefaultTitle
	} else if utf8.RuneCountInString(title) > 100 {
		return ConversationDTO{}, errInvalidConversation.WithDetail("标题超过 100 字")
	}
	if req.IsMain {
		// 主对话标题固定，不参与自动命名
		title = MainConversationTitle
	}
	now := time.Now().UTC()
	memoryEnabled := true
	if req.MemoryEnabled != nil {
		memoryEnabled = *req.MemoryEnabled
	}
	c := Conversation{
		UserID:        userID,
		AgentID:       req.AgentID,
		Title:         title,
		Archived:      req.Archived,
		IsMain:        req.IsMain,
		Variables:     vars,
		MemoryEnabled: memoryEnabled,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := s.st.CreateConversation(ctx, &c); err != nil {
		// 并发「取或建」主对话：部分唯一索引 (user_id) WHERE is_main 兜底，
		// 撞唯一约束说明别的请求刚建好，重读返回即可（始终 200 语义）
		if req.IsMain && isUniqueViolation(err) {
			existing, gerr := s.st.GetMainConversation(ctx, userID)
			if gerr != nil {
				return ConversationDTO{}, errs.ErrInternal.WithDetail("查询主对话失败: " + gerr.Error())
			}
			if existing != nil {
				dto := toConversationDTO(*existing, s.briefBestEffort(ctx, existing.AgentID))
				s.attachSummaryState(ctx, existing, &dto)
				return dto, nil
			}
		}
		return ConversationDTO{}, errs.ErrInternal.WithDetail("写入会话失败: " + err.Error())
	}
	dto := toConversationDTO(c, s.briefBestEffort(ctx, c.AgentID))
	s.attachSummaryState(ctx, &c, &dto)
	if !req.Silent {
		s.publishSyncBestEffort(ctx, userID, "conversation.updated", conversationUpdatedData{
			ConversationID: c.ID,
			Action:         "created",
			Conversation:   &dto,
		})
	}
	return dto, nil
}

// Get 会话详情，会话不存在或不属于当前用户一律 404。
func (s *Service) Get(ctx context.Context, userID, conversationID string) (ConversationDTO, error) {
	c, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return ConversationDTO{}, err
	}
	dto := toConversationDTO(*c, s.briefBestEffort(ctx, c.AgentID))
	s.attachSummaryState(ctx, c, &dto)
	return dto, nil
}

// MainConversation 取或建当前用户的主对话（迁移 000044）：已有直接返回，
// 没有就创建（标题「主对话」、is_main、记忆开关默认开、智能体用内置
// 「通用助手」）。并发创建由部分唯一索引兜底（见 Create 的冲突重读）。
// 主动消息投递在来源会话不可用时也会走这里，顺手建一个主对话。
func (s *Service) MainConversation(ctx context.Context, userID string) (ConversationDTO, error) {
	existing, err := s.st.GetMainConversation(ctx, userID)
	if err != nil {
		return ConversationDTO{}, errs.ErrInternal.WithDetail("查询主对话失败: " + err.Error())
	}
	if existing != nil {
		dto := toConversationDTO(*existing, s.briefBestEffort(ctx, existing.AgentID))
		s.attachSummaryState(ctx, existing, &dto)
		return dto, nil
	}
	if s.mainAgents == nil {
		return ConversationDTO{}, errs.ErrInternal.WithDetail("主对话缺省智能体未接线，无法创建主对话")
	}
	agentID, err := s.mainAgents.MainAgentID(ctx)
	if err != nil {
		return ConversationDTO{}, err
	}
	return s.Create(ctx, userID, CreateRequest{AgentID: agentID, IsMain: true})
}

// ListQuery 会话列表查询参数。
type ListQuery struct {
	Search   string
	Pinned   bool
	Archived bool
	FolderID string // 只看某文件夹里的会话（E3），空串不过滤
	Page     int
	PageSize int
}

// List 会话分页列表：置顶在前，其余按最近消息时间倒序。
func (s *Service) List(ctx context.Context, userID string, q ListQuery) ([]ConversationDTO, int64, error) {
	rows, total, err := s.st.ListConversations(ctx, userID, listFilter{
		Search:   q.Search,
		Pinned:   q.Pinned,
		Archived: q.Archived,
		FolderID: q.FolderID,
	}, (q.Page-1)*q.PageSize, q.PageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询会话列表失败: " + err.Error())
	}
	briefs := s.briefsBestEffort(ctx, agentIDsOf(rows))
	out := make([]ConversationDTO, 0, len(rows))
	for _, c := range rows {
		dto := toConversationDTO(c, briefs[c.AgentID])
		s.attachSummaryState(ctx, &c, &dto)
		out = append(out, dto)
	}
	return out, total, nil
}

// agentIDsOf 收集一批会话引用的智能体 ID（保持出现顺序）。
func agentIDsOf(rows []Conversation) []string {
	out := make([]string, 0, len(rows))
	for i := range rows {
		out = append(out, rows[i].AgentID)
	}
	return out
}

// UpdateRequest 修改会话入参：nil 表示未提供（部分更新），至少提供一项。
// FolderID 是二重指针：外层为 nil 表示未提供；外层非 nil 而内层为 nil 表示
// 显式传了 null（移出文件夹）——JSON 里「缺省」与「null」语义不同，必须区分。
// Variables 用指针区分「没传」（保留原值）与「传了对象（含空对象）」（整体替换）；
// JSON 层的三态识别由 HTTP 层用 json.RawMessage 完成。
type UpdateRequest struct {
	Title         *string
	Pinned        *bool
	Archived      *bool
	AgentID       *string // 会话内切换智能体（E4）
	FolderID      **string
	Variables     *map[string]string // 整体替换提示词变量；nil 表示不修改
	MemoryEnabled *bool              // 会话级记忆开关；nil 表示不修改
}

// Update 修改标题、置顶、归档、智能体、文件夹或变量，至少提供一项。
// 主对话受保护：改标题、归档、移入文件夹一律 422（11522）；切换智能体与
// 记忆开关不受限（主对话可以换着用不同的智能体）。
func (s *Service) Update(ctx context.Context, userID, conversationID string, req UpdateRequest) (ConversationDTO, error) {
	c, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return ConversationDTO{}, err
	}
	if req.Title == nil && req.Pinned == nil && req.Archived == nil && req.AgentID == nil &&
		req.FolderID == nil && req.Variables == nil && req.MemoryEnabled == nil {
		return ConversationDTO{}, errInvalidConversation.WithDetail("至少要提供一个修改字段")
	}
	if c.IsMain {
		if err := mainConversationGuard(req); err != nil {
			return ConversationDTO{}, err
		}
	}
	varsDirty := false
	memoryReopened := false
	if req.MemoryEnabled != nil {
		// 语义 22：关闭记忆期间说过的话，重新打开时不补抽取——打开时把
		// 已抽取水位推到当时最新一条消息，并丢弃可能仍在途的旧任务
		//（用户关闭记忆通常是不想那段内容被记住）。
		memoryReopened = *req.MemoryEnabled && !c.MemoryEnabled
		c.MemoryEnabled = *req.MemoryEnabled
	}
	if req.Title != nil {
		t := *req.Title
		if utf8.RuneCountInString(t) > 100 {
			return ConversationDTO{}, errInvalidConversation.WithDetail("标题超过 100 字")
		}
		c.Title = t
	}
	if req.Pinned != nil {
		c.Pinned = *req.Pinned
	}
	if req.Archived != nil {
		c.Archived = *req.Archived
	}
	if req.AgentID != nil {
		// E4：切换智能体；会话正在生成时拒绝（回答用的模型与提示词取自会话智能体）
		if s.generationInFlight(ctx, c.ID) {
			return ConversationDTO{}, errGenerating.WithDetail("会话正在生成回答，无法切换智能体")
		}
		if !validUUID(*req.AgentID) {
			return ConversationDTO{}, errs.ErrNotFound.WithDetail("智能体不存在")
		}
		if _, err := s.agents.Get(ctx, userID, *req.AgentID); err != nil {
			return ConversationDTO{}, err // 归属校验由智能体模块完成，非本人/内置 → 404
		}
		c.AgentID = *req.AgentID
		// 只切智能体而不传 variables 时，旧智能体的变量按新智能体的声明
		// 重新过滤：键对不上的值丢掉，新提示词的占位符才取得到值
		profile, err := s.agents.Get(ctx, userID, c.AgentID)
		if err != nil {
			return ConversationDTO{}, err
		}
		c.Variables = filterKnownVariables(c.Variables, profile.Variables)
		varsDirty = true
	}
	if req.Variables != nil {
		// 整体替换；中途切换了智能体时按新智能体的变量过滤
		vars, err := s.filterVariablesByAgent(ctx, userID, c.AgentID, *req.Variables)
		if err != nil {
			return ConversationDTO{}, err
		}
		c.Variables = vars
		varsDirty = true
	}
	if req.FolderID != nil {
		// E3：null 表示移出文件夹；非 null 必须是当前用户自己的文件夹
		if fid := *req.FolderID; fid == nil {
			c.FolderID = nil
		} else {
			if !validUUID(*fid) {
				return ConversationDTO{}, errs.ErrNotFound.WithDetail("文件夹不存在")
			}
			f, err := s.st.GetFolder(ctx, userID, *fid)
			if err != nil {
				return ConversationDTO{}, errs.ErrInternal.WithDetail("查询文件夹失败: " + err.Error())
			}
			if f == nil {
				return ConversationDTO{}, errs.ErrNotFound.WithDetail("文件夹不存在")
			}
			c.FolderID = fid
		}
	}
	fields := map[string]any{}
	if req.Title != nil {
		fields["title"] = c.Title
	}
	if req.Pinned != nil {
		fields["pinned"] = c.Pinned
	}
	if req.Archived != nil {
		fields["archived"] = c.Archived
	}
	if req.AgentID != nil {
		fields["agent_id"] = c.AgentID
	}
	if varsDirty {
		fields["variables"] = c.Variables
	}
	if req.MemoryEnabled != nil {
		fields["memory_enabled"] = c.MemoryEnabled
	}
	if memoryReopened {
		latest, _, err := s.st.ListMessagesDesc(ctx, conversationID, "", 1)
		if err != nil {
			return ConversationDTO{}, errs.ErrInternal.WithDetail("查询最新消息失败: " + err.Error())
		}
		if len(latest) > 0 {
			fields["memory_extracted_until"] = latest[0].ID
		}
		fields["memory_extract_scheduled_until"] = nil
		fields["memory_extract_claimed_at"] = nil
	}
	if req.FolderID != nil {
		if c.FolderID == nil {
			fields["folder_id"] = nil
		} else {
			fields["folder_id"] = *c.FolderID
		}
	}
	if err := s.st.UpdateConversation(ctx, c, fields); err != nil {
		return ConversationDTO{}, errs.ErrInternal.WithDetail("更新会话失败: " + err.Error())
	}
	dto := toConversationDTO(*c, s.briefBestEffort(ctx, c.AgentID))
	s.attachSummaryState(ctx, c, &dto)
	s.publishSyncBestEffort(ctx, userID, "conversation.updated", conversationUpdatedData{
		ConversationID: c.ID,
		Action:         "updated",
		Conversation:   &dto,
	})
	return dto, nil
}

// mainConversationGuard 拦截主对话的受保护修改（Update 用）：标题、归档、
// 文件夹三项；置顶、智能体、变量、记忆开关放行。
func mainConversationGuard(req UpdateRequest) error {
	if req.Title != nil {
		return errMainConvProtected.WithDetail("主对话不能改名")
	}
	if req.Archived != nil {
		return errMainConvProtected.WithDetail("主对话不能归档")
	}
	if req.FolderID != nil && *req.FolderID != nil {
		return errMainConvProtected.WithDetail("主对话不能移入文件夹")
	}
	return nil
}

// Delete 删除会话连同消息与反馈；正在生成时返回 409，主对话返回 422。
// 删除前收集会话消息附件里的文件 ID，删除成功后顺手清理已无任何消息引用
// 的附件提取缓存（尽力而为，不阻塞删除）。
func (s *Service) Delete(ctx context.Context, userID, conversationID string) error {
	c, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return err
	}
	if c.IsMain {
		return errMainConvProtected.WithDetail("主对话不能删除")
	}
	if s.generationInFlight(ctx, conversationID) {
		return errGenerating.WithDetail("会话正在生成回答，无法删除")
	}
	// 收集必须在删除之前（删除后消息行已不在）；收集失败不阻塞删除
	fileIDs, err := s.st.AttachmentFileIDsOfConversation(ctx, userID, conversationID)
	if err != nil {
		s.log.Warn().Err(err).Str("conversation_id", conversationID).Msg("收集会话附件文件 ID 失败，跳过附件提取缓存清理")
		fileIDs = nil
	}
	deleted, err := s.st.DeleteConversation(ctx, userID, conversationID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除会话失败: " + err.Error())
	}
	if !deleted {
		return errs.ErrNotFound.WithDetail("会话不存在")
	}
	s.cleanupAttachmentTextsBestEffort(ctx, userID, fileIDs)
	s.publishSyncBestEffort(ctx, userID, "conversation.updated", conversationUpdatedData{
		ConversationID: conversationID,
		Action:         "deleted",
	})
	return nil
}

// BatchDeleteInput 批量删除会话的入参（契约 ids 数组）。
type BatchDeleteInput struct {
	IDs []string
}

// batchDeleteMaxIDs 单次批量删除的会话数上限（契约：1 到 50 个）。
const batchDeleteMaxIDs = 50

// BatchDelete 批量删除属于当前用户的会话（E2）。重复的 ID 算一个；
// 不存在、不属于自己、正在生成的会话跳过不删，按 skipped 计数返回。
// 每个被删的会话广播 conversation.updated，让其他设备把它移出列表。
func (s *Service) BatchDelete(ctx context.Context, userID string, in BatchDeleteInput) (BatchDeleteResultDTO, error) {
	if len(in.IDs) < 1 || len(in.IDs) > batchDeleteMaxIDs {
		return BatchDeleteResultDTO{}, errInvalidConversation.WithDetail("ids 必须是 1 到 50 个会话 ID")
	}
	// 去重（保持原顺序）：重复的算一个
	seen := make(map[string]struct{}, len(in.IDs))
	ids := make([]string, 0, len(in.IDs))
	for _, id := range in.IDs {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	var out BatchDeleteResultDTO
	for _, id := range ids {
		c, err := s.st.GetConversation(ctx, userID, id)
		if err != nil {
			return BatchDeleteResultDTO{}, errs.ErrInternal.WithDetail("查询会话失败: " + err.Error())
		}
		if c == nil {
			out.Skipped++
			continue
		}
		if c.IsMain {
			// 主对话不删（含在批量里）：按跳过计数，语义与「正在生成」一致
			out.Skipped++
			continue
		}
		if s.generationInFlight(ctx, id) {
			out.Skipped++
			continue
		}
		fileIDs, ferr := s.st.AttachmentFileIDsOfConversation(ctx, userID, id)
		if ferr != nil {
			s.log.Warn().Err(ferr).Str("conversation_id", id).Msg("收集会话附件文件 ID 失败，跳过附件提取缓存清理")
			fileIDs = nil
		}
		deleted, err := s.st.DeleteConversation(ctx, userID, id)
		if err != nil {
			return BatchDeleteResultDTO{}, errs.ErrInternal.WithDetail("删除会话失败: " + err.Error())
		}
		if !deleted {
			out.Skipped++
			continue
		}
		s.cleanupAttachmentTextsBestEffort(ctx, userID, fileIDs)
		out.Deleted++
		s.publishSyncBestEffort(ctx, userID, "conversation.updated", conversationUpdatedData{
			ConversationID: id,
			Action:         "deleted",
		})
	}
	return out, nil
}

// ---- 供智能体模块调用的统计与清理（跨模块 service 接口） ----

// CountConversationsByAgent 统计该用户挂在某智能体下的未删除会话数
// （不分归档与置顶）。删除智能体前的引用检查由智能体模块调用。
func (s *Service) CountConversationsByAgent(ctx context.Context, userID, agentID string) (int64, error) {
	return s.st.CountByAgent(ctx, userID, agentID)
}

// DeleteByAgent 强制清理该用户挂在某智能体下的全部会话：逐个跳过正在
// 生成的会话（不强删）与主对话（主对话可以切到该智能体上，但它是长期
// 会话，智能体删除时只换回缺省智能体也不该删），其余连同消息与反馈删除，
// 并按删除会话接口同样的口径广播 conversation.updated（action=deleted），
// 让其他设备把它移出列表。返回 (已删除数, 因生成中被跳过数)。
// 由智能体模块带 force 删除时调用。
func (s *Service) DeleteByAgent(ctx context.Context, userID, agentID string) (deleted, generating int64, err error) {
	ids, err := s.st.ListIDsByAgent(ctx, userID, agentID)
	if err != nil {
		return 0, 0, errs.ErrInternal.WithDetail("按智能体查询会话失败: " + err.Error())
	}
	// 主对话保护：主对话挂在该智能体上时不随智能体删除
	var mainID string
	if main, gerr := s.st.GetMainConversation(ctx, userID); gerr == nil && main != nil {
		mainID = main.ID
	}
	for _, id := range ids {
		if id == mainID {
			continue
		}
		if s.generationInFlight(ctx, id) {
			generating++
			continue
		}
		fileIDs, ferr := s.st.AttachmentFileIDsOfConversation(ctx, userID, id)
		if ferr != nil {
			s.log.Warn().Err(ferr).Str("conversation_id", id).Msg("收集会话附件文件 ID 失败，跳过附件提取缓存清理")
			fileIDs = nil
		}
		ok, err := s.st.DeleteConversation(ctx, userID, id)
		if err != nil {
			return deleted, generating, errs.ErrInternal.WithDetail("按智能体删除会话失败: " + err.Error())
		}
		if !ok {
			continue // 并发下已被删除
		}
		s.cleanupAttachmentTextsBestEffort(ctx, userID, fileIDs)
		deleted++
		s.publishSyncBestEffort(ctx, userID, "conversation.updated", conversationUpdatedData{
			ConversationID: id,
			Action:         "deleted",
		})
	}
	return deleted, generating, nil
}

// FileAttached 判断某文件是否出现在该用户任一消息的附件里（文件模块删除
// 文件前的引用检查用）。
func (s *Service) FileAttached(ctx context.Context, userID, fileID string) (bool, error) {
	return s.st.FileAttached(ctx, userID, fileID)
}

// DeleteMessage 删除一条消息及其全部后代与反馈（E1）。
// 消息不存在或不属于当前用户返回 404；会话正在生成返回 409；
// 删除后刷新会话的最近消息时间并广播 conversation.updated。
func (s *Service) DeleteMessage(ctx context.Context, userID, messageID string) error {
	if !validUUID(messageID) {
		return errs.ErrNotFound.WithDetail("消息不存在")
	}
	m, err := s.st.GetMessage(ctx, userID, messageID)
	if err != nil {
		return errs.ErrInternal.WithDetail("查询消息失败: " + err.Error())
	}
	if m == nil {
		return errs.ErrNotFound.WithDetail("消息不存在")
	}
	if s.generationInFlight(ctx, m.ConversationID) {
		return errGenerating.WithDetail("会话正在生成回答，无法删除消息")
	}
	// 删除前收集消息及其后代的附件文件 ID（收集失败不阻塞删除）
	ids, err := s.st.ListDescendantMessageIDs(ctx, userID, messageID)
	if err != nil {
		s.log.Warn().Err(err).Str("message_id", messageID).Msg("收集后代消息失败，跳过附件提取缓存清理")
		ids = nil
	}
	fileIDs, err := s.st.AttachmentFileIDsOfMessages(ctx, userID, ids)
	if err != nil {
		s.log.Warn().Err(err).Str("message_id", messageID).Msg("收集消息附件文件 ID 失败，跳过附件提取缓存清理")
		fileIDs = nil
	}
	deleted, convID, err := s.st.DeleteMessageCascade(ctx, userID, messageID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除消息失败: " + err.Error())
	}
	if !deleted {
		return errs.ErrNotFound.WithDetail("消息不存在")
	}
	s.cleanupAttachmentTextsBestEffort(ctx, userID, fileIDs)
	if conv, err := s.st.GetConversation(ctx, userID, convID); err == nil && conv != nil {
		dto := toConversationDTO(*conv, s.briefBestEffort(ctx, conv.AgentID))
		s.attachSummaryState(ctx, conv, &dto)
		s.publishSyncBestEffort(ctx, userID, "conversation.updated", conversationUpdatedData{
			ConversationID: conv.ID,
			Action:         "updated",
			Conversation:   &dto,
		})
	}
	return nil
}

// ---- 文件夹（E3） ----

// 每个用户的文件夹数量上限与名称长度上限（契约 E3）。
const (
	maxFolders     = 100
	maxFolderRunes = 50
)

// ListFolders 文件夹全量列表（不分页），按创建时间正序，带未归档会话数。
func (s *Service) ListFolders(ctx context.Context, userID string) ([]FolderDTO, error) {
	rows, err := s.st.ListFolders(ctx, userID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询文件夹列表失败: " + err.Error())
	}
	counts, err := s.st.CountConversationsByFolder(ctx, userID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("统计文件夹会话数失败: " + err.Error())
	}
	out := make([]FolderDTO, 0, len(rows))
	for _, f := range rows {
		out = append(out, toFolderDTO(f, counts[f.ID]))
	}
	return out, nil
}

// CreateFolder 新建文件夹。同名返回 409；超过 100 个返回 422。
func (s *Service) CreateFolder(ctx context.Context, userID, name string) (FolderDTO, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxFolderRunes {
		return FolderDTO{}, errInvalidFolder
	}
	n, err := s.st.CountFolders(ctx, userID)
	if err != nil {
		return FolderDTO{}, errs.ErrInternal.WithDetail("统计文件夹数量失败: " + err.Error())
	}
	if n >= maxFolders {
		return FolderDTO{}, errFolderLimit
	}
	dup, err := s.st.FolderNameExists(ctx, userID, name, "")
	if err != nil {
		return FolderDTO{}, errs.ErrInternal.WithDetail("查询同名文件夹失败: " + err.Error())
	}
	if dup {
		return FolderDTO{}, errFolderNameTaken
	}
	f := &Folder{UserID: userID, Name: name}
	if err := s.st.CreateFolder(ctx, f); err != nil {
		// 并发下绕过预查撞到 (user_id, name) 唯一约束时按 409 返回
		if isUniqueViolation(err) {
			return FolderDTO{}, errFolderNameTaken
		}
		return FolderDTO{}, errs.ErrInternal.WithDetail("写入文件夹失败: " + err.Error())
	}
	return toFolderDTO(*f, 0), nil
}

// RenameFolder 重命名文件夹。改成其他文件夹的同名返回 409；保留原名允许。
func (s *Service) RenameFolder(ctx context.Context, userID, folderID, name string) (FolderDTO, error) {
	if !validUUID(folderID) {
		return FolderDTO{}, errs.ErrNotFound.WithDetail("文件夹不存在")
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxFolderRunes {
		return FolderDTO{}, errInvalidFolder
	}
	f, err := s.st.GetFolder(ctx, userID, folderID)
	if err != nil {
		return FolderDTO{}, errs.ErrInternal.WithDetail("查询文件夹失败: " + err.Error())
	}
	if f == nil {
		return FolderDTO{}, errs.ErrNotFound.WithDetail("文件夹不存在")
	}
	dup, err := s.st.FolderNameExists(ctx, userID, name, folderID)
	if err != nil {
		return FolderDTO{}, errs.ErrInternal.WithDetail("查询同名文件夹失败: " + err.Error())
	}
	if dup {
		return FolderDTO{}, errFolderNameTaken
	}
	if err := s.st.RenameFolder(ctx, userID, folderID, name); err != nil {
		if isUniqueViolation(err) {
			return FolderDTO{}, errFolderNameTaken
		}
		return FolderDTO{}, errs.ErrInternal.WithDetail("更新文件夹失败: " + err.Error())
	}
	counts, err := s.st.CountConversationsByFolder(ctx, userID)
	if err != nil {
		return FolderDTO{}, errs.ErrInternal.WithDetail("统计文件夹会话数失败: " + err.Error())
	}
	f.Name = name
	f.UpdatedAt = time.Now().UTC()
	return toFolderDTO(*f, counts[f.ID]), nil
}

// DeleteFolder 删除文件夹：其中会话的 folder_id 置空（不删会话），
// 并为这些会话广播 conversation.updated。
func (s *Service) DeleteFolder(ctx context.Context, userID, folderID string) error {
	if !validUUID(folderID) {
		return errs.ErrNotFound.WithDetail("文件夹不存在")
	}
	deleted, moved, err := s.st.DeleteFolder(ctx, userID, folderID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除文件夹失败: " + err.Error())
	}
	if !deleted {
		return errs.ErrNotFound.WithDetail("文件夹不存在")
	}
	// 批量取摘要：被移出文件夹的会话可能引用同几个智能体，按 ID 去重
	var rows []Conversation
	for _, cid := range moved {
		if conv, err := s.st.GetConversation(ctx, userID, cid); err == nil && conv != nil {
			rows = append(rows, *conv)
		}
	}
	briefs := s.briefsBestEffort(ctx, agentIDsOf(rows))
	for _, conv := range rows {
		dto := toConversationDTO(conv, briefs[conv.AgentID])
		s.attachSummaryState(ctx, &conv, &dto)
		s.publishSyncBestEffort(ctx, userID, "conversation.updated", conversationUpdatedData{
			ConversationID: conv.ID,
			Action:         "updated",
			Conversation:   &dto,
		})
	}
	return nil
}

// isUniqueViolation 判断数据库错误是否为唯一约束冲突（PostgreSQL SQLSTATE 23505）。
// 用 pgconn 的结构化错误码判断；预查之后仍可能并发撞唯一约束（如重名文件夹），
// 这里兜底转成 409 业务错误。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ---- 消息列表 ----

// ListMessages 消息游标分页：按时间倒序返回一页，beforeID 为空表示首页。
func (s *Service) ListMessages(ctx context.Context, userID, conversationID, beforeID string, limit int) (MessagePageDTO, error) {
	if _, err := s.mustGetConversation(ctx, userID, conversationID); err != nil {
		return MessagePageDTO{}, err
	}
	if beforeID != "" && !validUUID(beforeID) {
		return MessagePageDTO{}, errs.ErrInvalidParams.WithDetail("before_id 必须是合法的消息 ID")
	}
	rows, hasMore, err := s.st.ListMessagesDesc(ctx, conversationID, beforeID, limit)
	if err != nil {
		return MessagePageDTO{}, errs.ErrInternal.WithDetail("查询消息失败: " + err.Error())
	}
	out := make([]MessageDTO, 0, len(rows))
	s.fillAttachmentExpiry(ctx, userID, rows)
	for _, m := range rows {
		out = append(out, toMessageDTO(m))
	}
	s.attachRatings(ctx, userID, out)
	return MessagePageDTO{List: out, HasMore: hasMore}, nil
}

// fillAttachmentExpiry 给一页消息里缺 expires_at 的附件批量补齐保留期信息。
// 旧快照（expires_at 字段上线前写入的消息没有该键）不补齐的话，客户端会拿
// 到 expires_at:null、expired:false 却取不到地址（文件接口已按时间拦成 410）
// 的自相矛盾输出。补齐范围是全部附件：文档附件与语音也已进入 7 天保留期
// 体系（对话文档由文件模块落 expires_at，知识库文档为 NULL）。只改内存副本，
// 不写回快照——每次列表对旧附件做一次批量查询即可；查询失败保持原样，
// 绝不让消息列表因补齐而失败。
func (s *Service) fillAttachmentExpiry(ctx context.Context, userID string, rows []Message) {
	ids := make([]string, 0, 8)
	for i := range rows {
		for _, att := range rows[i].Attachments {
			if att.ExpiresAt == nil {
				ids = append(ids, att.FileID)
			}
		}
	}
	if len(ids) == 0 || s.files == nil {
		return
	}
	expiries, err := s.files.ExpiryOf(ctx, userID, ids)
	if err != nil {
		s.log.Warn().Err(err).Int("attachments", len(ids)).Msg("补齐附件保留期失败，按原样输出")
		return
	}
	for i := range rows {
		for j, att := range rows[i].Attachments {
			if att.ExpiresAt != nil {
				continue
			}
			if e, ok := expiries[att.FileID]; ok {
				rows[i].Attachments[j].ExpiresAt = e.ExpiresAt
			}
		}
	}
}

// attachRatings 批量填充一页消息的当前用户反馈状态（E6）。
// 一页消息只查一次反馈表，命中才覆盖缺省值 none；用户消息恒为 none。
func (s *Service) attachRatings(ctx context.Context, userID string, dtos []MessageDTO) {
	ids := make([]string, 0, len(dtos))
	for i := range dtos {
		if dtos[i].Role == RoleAssistant {
			ids = append(ids, dtos[i].ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	ratings, err := s.st.FeedbackByIDs(ctx, userID, ids)
	if err != nil {
		// 反馈状态是展示信息，查不出来按缺省 none 返回，不让列表失败
		s.log.Warn().Err(err).Msg("消息反馈批量查询失败")
		return
	}
	for i := range dtos {
		if r, ok := ratings[dtos[i].ID]; ok {
			dtos[i].Rating = r
		}
	}
}

// ---- 消息反馈 ----

// FeedbackRating 反馈取值。
const (
	RatingLike    = "like"
	RatingDislike = "dislike"
	RatingNone    = "none"
)

// RateMessage 对助手消息点赞/点踩，rating=none 表示撤销。
func (s *Service) RateMessage(ctx context.Context, userID, messageID, rating string) error {
	if rating != RatingLike && rating != RatingDislike && rating != RatingNone {
		return errInvalidFeedback.WithDetail("rating 只能是 like、dislike 或 none")
	}
	if !validUUID(messageID) {
		// 非法格式的 ID 直接按不存在处理（404），避免打到数据库变成 500
		return errs.ErrNotFound.WithDetail("消息不存在")
	}
	m, err := s.st.GetMessage(ctx, userID, messageID)
	if err != nil {
		return errs.ErrInternal.WithDetail("查询消息失败: " + err.Error())
	}
	if m == nil {
		return errs.ErrNotFound.WithDetail("消息不存在")
	}
	if m.Role != RoleAssistant {
		return errInvalidFeedback
	}
	if rating == RatingNone {
		_, err := s.st.DeleteFeedback(ctx, messageID, userID)
		if err != nil {
			return errs.ErrInternal.WithDetail("撤销反馈失败: " + err.Error())
		}
		return nil
	}
	f := &MessageFeedback{MessageID: messageID, UserID: userID, Rating: rating}
	if err := s.st.UpsertFeedback(ctx, f); err != nil {
		return errs.ErrInternal.WithDetail("写入反馈失败: " + err.Error())
	}
	return nil
}

// ---- 敏感操作确认（F8） ----

// ConfirmToolCall 回答一次敏感工具调用的确认：先校验会话归属，再把用户的
// 决定转达给正在等待的生成（call_id 必须是该会话当前在等确认的调用）。
// 重复回答返回 409（11520）；call_id 不存在、不属于该会话、确认已结束或已
// 超时统一 404（11521）。断线期间计时不停（计时在运行器侧）；多实例部署下
// 本方法依赖的进程内登记不跨实例——本仓库按模块化单体单实例部署，这是
// 有意为之的单实例语义。
func (s *Service) ConfirmToolCall(ctx context.Context, userID, conversationID, callID string, approve bool) error {
	conv, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return err
	}
	// call_id 是模型网关生成的调用 ID，格式不保证是 UUID，不做格式校验：
	// 登记里查不到就统一按已失效处理
	switch s.confirms.answer(conv.ID, callID, approve) {
	case confirmAnswerOK:
		return nil
	case confirmAnswerRepeated:
		return errConfirmRepeated
	default:
		// 进程内没有这次调用的等待方：可能是子 agent 任务的跨进程确认
		// （执行在 Worker 进程，凭据登记在 Redis）。回答写入应答标记并把
		// 决定转交任务侧续跑；没有凭据统一按已失效处理
		handled, aerr := s.answerTaskConfirm(ctx, conv.ID, callID, approve)
		if aerr != nil {
			return aerr // 含「已超时」的明确答复（11524），不再静默丢弃
		}
		if !handled {
			return errConfirmGone
		}
		// 卡片已答状态回写（批准 / 拒绝都算）：resolution 填上、actions 置空
		// 并广播 message.updated；幂等由应答标记保证（重复回答 409 不会到这）
		if ref, ok := s.loadTaskCardRef(ctx, conv.ID, callID); ok {
			resolution := CardResolutionRejected
			if approve {
				resolution = CardResolutionApproved
			}
			s.updateTaskConfirmCardByRef(ctx, userID, ref, resolution)
		}
		if s.onConfirmResolved != nil {
			// 错误透传到确认接口响应（P2-D）：晚到的批准得到明确的「已超
			// 时」，数据库故障也不会被吞成 200
			if herr := s.onConfirmResolved(userID, conv.ID, callID, approve); herr != nil {
				return herr
			}
		}
		return nil
	}
}

// ---- 供其他模块用的 service 接口（不暴露成 HTTP，见任务简报 J 节） ----

// GetConversation 取会话表行（内部类型，供自动化等模块使用），并带出会话
// 所属智能体的记忆开关（AgentMemoryEnabled）：抽取执行前复核智能体级开关
// 用——智能体开关关闭后仍可能已有排队的任务，执行侧据此跳过。
func (s *Service) GetConversation(ctx context.Context, userID, conversationID string) (*Conversation, error) {
	c, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return nil, err
	}
	if s.agents != nil {
		profile, err := s.agents.Get(ctx, userID, c.AgentID)
		if err != nil {
			return nil, err
		}
		c.AgentMemoryEnabled = profile.MemoryEnabled
	}
	return c, nil
}

// AppendMessageInput 是其他模块写入消息的最小字段集。
type AppendMessageInput struct {
	Role    string
	Content string
	Model   string
}

// AppendMessages 把若干消息写进会话并广播同步事件（自动化、子 agent 用）。
// 返回落库后的消息。
func (s *Service) AppendMessages(ctx context.Context, userID, conversationID string, in []AppendMessageInput) ([]MessageDTO, error) {
	c, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return nil, err
	}
	out := make([]MessageDTO, 0, len(in))
	for _, item := range in {
		if item.Role != RoleUser && item.Role != RoleAssistant {
			return nil, errInvalidConversation.WithDetail("消息角色只能是 user 或 assistant")
		}
		m := Message{
			ConversationID: c.ID,
			UserID:         userID,
			Role:           item.Role,
			Content:        item.Content,
			Status:         StatusCompleted,
			CreatedAt:      time.Now().UTC(),
		}
		if item.Model != "" {
			model := item.Model
			m.Model = &model
		}
		if err := s.st.InsertMessage(ctx, &m); err != nil {
			return nil, errs.ErrInternal.WithDetail("写入消息失败: " + err.Error())
		}
		dto := toMessageDTO(m)
		out = append(out, dto)
		s.publishSyncBestEffort(ctx, userID, "message.created", messageCreatedData{Message: dto})
	}
	if len(out) > 0 {
		now := time.Now().UTC()
		if err := s.st.TouchConversation(ctx, c.ID, now); err != nil {
			return nil, errs.ErrInternal.WithDetail("更新会话时间失败: " + err.Error())
		}
	}
	return out, nil
}

// ListMessagesAsc 内部接口：按时间正序取会话全部消息（自动化组装上下文用）。
func (s *Service) ListMessagesAsc(ctx context.Context, userID, conversationID string) ([]Message, error) {
	if _, err := s.mustGetConversation(ctx, userID, conversationID); err != nil {
		return nil, err
	}
	return s.st.ListMessagesAsc(ctx, conversationID)
}

// ---- 内部工具 ----

// maxVariableValueRunes 是会话变量值的长度上限（契约：500 字符）。
const maxVariableValueRunes = 500

// filterVariablesByAgent 取智能体声明的变量名后过滤请求值
// （带归属校验，与会话创建、切换智能体的口径一致）。
func (s *Service) filterVariablesByAgent(ctx context.Context, userID, agentID string, in map[string]string) (VarMap, error) {
	profile, err := s.agents.Get(ctx, userID, agentID)
	if err != nil {
		return nil, err
	}
	return filterConversationVariables(profile.Variables, in)
}

// filterKnownVariables 只保留智能体声明了的变量（值已经过校验，不再报错），
// 用于切换智能体后的存量变量重过滤。
func filterKnownVariables(cur VarMap, agentVars []string) VarMap {
	out := VarMap{}
	if len(cur) == 0 {
		return out
	}
	known := make(map[string]struct{}, len(agentVars))
	for _, k := range agentVars {
		known[k] = struct{}{}
	}
	for k, v := range cur {
		if _, ok := known[k]; ok {
			out[k] = v
		}
	}
	return out
}

// filterConversationVariables 按智能体声明的变量名过滤会话变量：智能体没有
// 的变量名忽略；值超过 500 字返回 422。智能体没有变量时请求值整体忽略，
// 返回空映射（存库为 {}）。
func filterConversationVariables(agentVars []string, in map[string]string) (VarMap, error) {
	out := VarMap{}
	if len(in) == 0 {
		return out, nil
	}
	known := make(map[string]struct{}, len(agentVars))
	for _, k := range agentVars {
		known[k] = struct{}{}
	}
	for k, v := range in {
		if _, ok := known[k]; !ok {
			continue
		}
		if utf8.RuneCountInString(v) > maxVariableValueRunes {
			return nil, errInvalidConversation.WithDetail(
				fmt.Sprintf("变量「%s」的值超过 %d 个字符", k, maxVariableValueRunes))
		}
		out[k] = v
	}
	return out, nil
}

// mustGetConversation 取当前用户的会话；不存在或不属于当前用户一律 404。
func (s *Service) mustGetConversation(ctx context.Context, userID, conversationID string) (*Conversation, error) {
	if !validUUID(conversationID) {
		return nil, errs.ErrNotFound.WithDetail("会话不存在")
	}
	c, err := s.st.GetConversation(ctx, userID, conversationID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询会话失败: " + err.Error())
	}
	if c == nil {
		return nil, errs.ErrNotFound.WithDetail("会话不存在")
	}
	return c, nil
}

// briefsBestEffort 批量取智能体摘要：按 ID 去重后逐个查询。会话列表里
// 去重后的智能体数远小于行数，逐行查询的 N+1 问题由此消除；查不到
// （已删除）回退成只含 ID 的摘要。
func (s *Service) briefsBestEffort(ctx context.Context, agentIDs []string) map[string]AgentBriefDTO {
	seen := make(map[string]struct{}, len(agentIDs))
	out := make(map[string]AgentBriefDTO, len(agentIDs))
	for _, id := range agentIDs {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out[id] = s.briefBestEffort(ctx, id)
	}
	return out
}

// briefBestEffort 取智能体摘要；取不到（比如已被删除）时回退成只含 ID 的摘要，
// 会话列表不因智能体缺失而失败。
func (s *Service) briefBestEffort(ctx context.Context, agentID string) AgentBriefDTO {
	b, err := s.agents.Brief(ctx, agentID)
	if err != nil {
		return AgentBriefDTO{ID: agentID}
	}
	return b
}

// publishSyncBestEffort 发布同步事件，失败只记日志（推送是通知语义）。
func (s *Service) publishSyncBestEffort(ctx context.Context, userID, eventType string, data any) {
	if s.events == nil {
		return
	}
	if err := s.events.Publish(ctx, userID, eventType, data); err != nil {
		s.log.Warn().Err(err).Str("event", eventType).Msg("同步事件发布失败")
	}
}

// publishTitleTask 向队列发一条标题生成任务，失败只记日志（下次问答再试）。
func (s *Service) publishTitleTask(ctx context.Context, userID, conversationID string) {
	if s.mq == nil {
		return
	}
	body, err := json.Marshal(titleTask{
		ConversationID: conversationID,
		UserID:         userID,
	})
	if err != nil {
		s.log.Warn().Err(err).Msg("标题任务序列化失败")
		return
	}
	if err := s.mq.Publish(ctx, TitleQueue, body); err != nil {
		s.log.Warn().Err(err).Str("conversation_id", conversationID).Msg("标题生成任务发布失败")
	}
}

// resolveChatModel 解析会话要用的渠道与模型，渠道解析不到转成 422 业务错误。
// 两种失败各说各的：渠道本身不存在/未配置 → 引导去「服务渠道」页完成配置；
// 渠道在但智能体指定的模型不在它的模型列表里 → 指向模型本身（导入的智能体
// 常带着别家渠道的模型 ID，提示要先在智能体设置里改模型）。两种提示都是
// 中文并带上模型 ID（给了模型 ID 时）。
func (s *Service) resolveChatModel(ctx context.Context, userID, providerID, modelID string) (ChatModelResolution, error) {
	res, err := s.channels.ResolveChatModel(ctx, userID, providerID, modelID)
	if err != nil {
		be := errs.From(err)
		// 模型不在渠道的模型列表里：渠道本身是好的，问题在模型配置
		if be.Code == errModelNotInChannel.Code {
			e := errModelNotInChannel.WithDetail("渠道解析失败: " + be.Detail())
			if modelID != "" {
				e = e.WithUserMsg(fmt.Sprintf("模型 %s 不在对话渠道的模型列表里，请在智能体设置里改选当前渠道已有的模型", modelID))
			}
			return ChatModelResolution{}, e
		}
		// 渠道不存在/未配置：引导到「服务渠道」页（全局兜底已移除，每个
		// 用户只能用自己的渠道）；入口名与网页导航的实际名称一致
		if be.HTTP == http.StatusNotFound || be.HTTP == http.StatusUnprocessableEntity {
			e := errNoChatChannel.WithDetail("渠道解析失败: " + be.Error())
			if modelID != "" {
				e = e.WithUserMsg(fmt.Sprintf("智能体指定的模型 %s 无法使用，请先到「服务渠道」检查配置", modelID))
			}
			return ChatModelResolution{}, e
		}
		return ChatModelResolution{}, err
	}
	if res.ModelID == "" {
		return ChatModelResolution{}, errNoChatChannel.WithDetail("渠道下没有可用的对话模型")
	}
	return res, nil
}

// ensure store 接口的实现（编译期检查，Repository 在 repo.go）。
var _ store = (*Repo)(nil)

// ---- 记忆挂钩：供记忆模块经窄接口调用（迁移 000014） ----

// ClaimMemoryExtractions 领取待抽取的会话：找出空闲、无在途任务、已到下次
// 尝试时间、有未抽取消息且最新生成已结束的会话，原子地把在途标记置为该会话
// 最新消息的 ID 后返回。同一会话不会被领取两次（多实例并发也只生效一次）。
// 关闭了记忆的智能体的会话直接不领取（在领取 SQL 里按智能体 ID 排除）：
// 领取后释放并推进水位的方案会让这些会话每轮都被领取又空跑一轮。
func (s *Service) ClaimMemoryExtractions(ctx context.Context, idleBefore time.Time, limit int) ([]ExtractionCandidate, error) {
	// 智能体网关未注入（部分单测）时跳过排除，行为与接线前一致
	var disabled []string
	if s.agents != nil {
		var err error
		if disabled, err = s.agents.MemoryDisabledAgentIDs(ctx); err != nil {
			// 网关错误是业务错误，经 Detail() 取内部细节（err.Error() 不含）
			return nil, errs.ErrInternal.WithDetail("查询关闭记忆的智能体失败: " + errs.From(err).Detail())
		}
	}
	rows, err := s.st.ClaimMemoryCandidates(ctx, idleBefore, limit, disabled)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("扫描待抽取会话失败: " + err.Error())
	}
	out := make([]ExtractionCandidate, 0, len(rows))
	for _, row := range rows {
		if len(out) >= limit {
			break
		}
		ok, err := s.st.ClaimMemoryMark(ctx, row.ID, row.LatestMessageID, time.Now().UTC())
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("领取会话失败: " + err.Error())
		}
		if !ok {
			continue // 被其他实例抢先领取
		}
		out = append(out, ExtractionCandidate{ConversationID: row.ID, UserID: row.UserID, UntilMessageID: row.LatestMessageID})
	}
	return out, nil
}

// PushMemoryWatermarksForAgent 把某智能体名下所有会话的记忆抽取水位推到
// 各自当时最新的一条消息，并清掉在途标记与领取时间（语义与会话级重开一致，
// 见 Update 的 memoryReopened）。智能体模块经窄接口在记忆开关切换时调用：
// 关闭时推，让在途/已排队的抽取任务被幂等检查跳过；重新打开时推，保证
// 关闭期间的消息不被补抽。
func (s *Service) PushMemoryWatermarksForAgent(ctx context.Context, agentID string) (int64, error) {
	if !validUUID(agentID) {
		return 0, nil // 非法 ID 不可能有会话，按 0 行处理而不是打到数据库
	}
	affected, err := s.st.PushMemoryWatermarksByAgent(ctx, agentID)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("推进智能体会话的抽取水位失败: " + errs.From(err).Detail())
	}
	return affected, nil
}

// FinishMemoryExtraction 结束一次抽取。ok 为真推进水位并清零失败次数；
// 为假按失败处理（达到 3 次放弃这一批并推进水位，否则指数退避等待重试）。
// 在途标记与 until 不一致（任务已过期被清理）时什么都不做。
func (s *Service) FinishMemoryExtraction(ctx context.Context, conversationID, untilMessageID string, ok bool) error {
	matched, err := s.st.FinishMemoryExtraction(ctx, conversationID, untilMessageID, ok, time.Now().UTC())
	if err != nil {
		return errs.ErrInternal.WithDetail("记录抽取结果失败: " + err.Error())
	}
	_ = matched // 不一致时静默返回：任务已过期，无需任何处理
	return nil
}

// messagesBetweenLimit 是一次读取待抽取消息的上限（覆盖长会话的单批）。
const messagesBetweenLimit = 500

// MessagesBetween 取两个消息 ID 之间的消息（按时间正序；不含 after、含
// until；after 为空表示从头开始）。会话不存在返回错误。
func (s *Service) MessagesBetween(ctx context.Context, conversationID, afterMessageID, untilMessageID string) ([]Message, error) {
	if !validUUID(conversationID) {
		return nil, errs.ErrNotFound.WithDetail("会话不存在")
	}
	c, err := s.st.GetConversationAny(ctx, conversationID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询会话失败: " + err.Error())
	}
	if c == nil {
		return nil, errs.ErrNotFound.WithDetail("会话不存在")
	}
	rows, err := s.st.MessagesBetween(ctx, conversationID, afterMessageID, untilMessageID, messagesBetweenLimit)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("读取会话消息失败: " + err.Error())
	}
	return rows, nil
}

// ExtractionStateInfo 是会话抽取状态的快照（记忆模块经窄接口读取）。
// 空串表示未设置；时间指针为 nil 表示未设置。
type ExtractionStateInfo struct {
	AfterMessageID string     // 已抽取水位
	ScheduledUntil string     // 在途标记
	NextAttemptAt  *time.Time // 下次允许领取的时间（失败退避）
	ClaimedAt      *time.Time // 当前在途任务的领取时间（卡住判定按它）
}

// MemoryExtractionState 返回会话的抽取状态（带归属校验）。
func (s *Service) MemoryExtractionState(ctx context.Context, userID, conversationID string) (ExtractionStateInfo, error) {
	c, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return ExtractionStateInfo{}, err
	}
	return ExtractionStateInfo{
		AfterMessageID: derefStr(c.MemoryExtractedUntil),
		ScheduledUntil: derefStr(c.MemoryExtractScheduledUntil),
		NextAttemptAt:  c.MemoryExtractNextAttemptAt,
		ClaimedAt:      c.MemoryExtractClaimedAt,
	}, nil
}

// ReleaseStuckMemoryExtractions 把在途任务存在、但领取时间早于 stuckBefore
// 的会话清理掉：清在途标记与领取时间，**不计失败次数、不推进水位**
// （P2-1：任务多半只是排队久或进程重启，不是真实失败；计失败会把放弃额度
// 耗光、静默丢批次）。返回处理的数量。记忆模块的领取任务每分钟兜底调用。
func (s *Service) ReleaseStuckMemoryExtractions(ctx context.Context, stuckBefore time.Time) (int, error) {
	ids, err := s.st.ListMemoryStuck(ctx, stuckBefore, 200)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("扫描卡住的抽取任务失败: " + err.Error())
	}
	released := 0
	for _, id := range ids {
		// 在途标记即该批的截止消息；释放是否命中由标记比对兜底
		c, err := s.st.GetConversationAny(ctx, id)
		if err != nil || c == nil || c.MemoryExtractScheduledUntil == nil {
			continue
		}
		matched, err := s.st.ReleaseMemoryExtraction(ctx, id, derefStr(c.MemoryExtractScheduledUntil))
		if err != nil {
			return released, errs.ErrInternal.WithDetail("清理卡住的抽取任务失败: " + err.Error())
		}
		if matched {
			released++
		}
	}
	return released, nil
}

// ReleaseMemoryExtraction 清掉该会话的在途标记（必须等于 untilMessageID），
// 不计失败、不推进水位（P2-B10：任务投递失败或还没到数据库退避时间时，
// 重试不是真实失败，不能消耗放弃额度）。记忆模块的可选能力
// ExtractionReleaser 由本方法实现。
func (s *Service) ReleaseMemoryExtraction(ctx context.Context, conversationID, untilMessageID string) error {
	if !validUUID(conversationID) {
		return errs.ErrNotFound.WithDetail("会话不存在")
	}
	if _, err := s.st.ReleaseMemoryExtraction(ctx, conversationID, untilMessageID); err != nil {
		return errs.ErrInternal.WithDetail("释放抽取任务失败: " + err.Error())
	}
	return nil
}

// Message 按会话与消息 ID 取一条消息（带归属校验），不存在或不在该会话里
// 返回错误。记忆模块的溯源接口与生图模块的会话归属校验网关用
// （imagegen.ConversationGateway）：只取依据那一条，不把整段会话读回来。
func (s *Service) Message(ctx context.Context, userID, conversationID, messageID string) (Message, error) {
	m, err := s.st.GetMessage(ctx, userID, messageID)
	if err != nil {
		return Message{}, errs.ErrInternal.WithDetail("查询消息失败: " + err.Error())
	}
	// 会话 ID 先规范化再比较：调用方传来的 ID 可能是大写、花括号等写法
	// （uuid.Parse 都放行），按字符串直接比较会把同一会话误判为不归属
	u, perr := uuid.Parse(conversationID)
	if perr != nil {
		return Message{}, errs.ErrNotFound.WithDetail("消息不存在")
	}
	if m == nil || m.ConversationID != u.String() {
		return Message{}, errs.ErrNotFound.WithDetail("消息不存在")
	}
	return *m, nil
}

// GetConversationAny 只按 ID 取会话（不做归属过滤）。记忆模块的读取都先经
// 带归属校验的 GetConversation，抽取消费者持的是领取结果里的会话 ID，
// 摘要之外不外发任何内容。
func (s *Service) GetConversationAny(ctx context.Context, conversationID string) (*Conversation, error) {
	return s.st.GetConversationAny(ctx, conversationID)
}

// ---- 全局搜索（search 模块经窄接口调用） ----

// 全局搜索的口径（与 search 模块及其它来源一致）：查询词去首尾空白后
// 1–200 字，search 模块已做 422 校验，这里超长按截断做防御性规整；limit
// 兜底默认值并夹在契约上限内。少于 2 个字的查询只匹配标题，不匹配消息
// 正文——单字在长文本里命中太泛。
const (
	searchMaxRunes     = 200 // 查询词的字符数上限（与契约一致）
	searchDefaultLimit = 20  // 每类条数上限的默认值（与契约一致）
	searchMaxLimit     = 50  // 每类条数上限的最大值（与契约一致）
	searchMinBodyRunes = 2   // 少于该字数的查询只匹配标题，不匹配消息正文
	snippetAroundRunes = 60  // 命中片段在命中处前后各取的字符数
)

// ConversationSearchHit 是全局搜索里的一条会话命中。Snippet / MessageID
// 用空串表示「无」（只有正文命中才有）；换算成对外 Item 时输出 null。
type ConversationSearchHit struct {
	ID        string
	Title     string
	Snippet   string
	MessageID string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Search 全局搜索本人的会话：标题与消息正文都匹配（ILIKE）。按最近消息
// 时间降序最多返回 limit 条；标题与正文都命中时按正文命中返回（带消息 ID
// 与片段），标题信息不丢（Title 仍是会话标题）；标题命中按契约不给片段。
func (s *Service) Search(ctx context.Context, userID, q string, limit int) ([]ConversationSearchHit, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return []ConversationSearchHit{}, nil
	}
	if utf8.RuneCountInString(q) > searchMaxRunes {
		q = truncateRunesN(q, searchMaxRunes)
	}
	if limit <= 0 {
		limit = searchDefaultLimit
	}
	if limit > searchMaxLimit {
		limit = searchMaxLimit
	}
	rows, err := s.st.SearchConversations(ctx, userID, q, limit)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("搜索会话失败: " + err.Error())
	}
	out := make([]ConversationSearchHit, 0, len(rows))
	for _, r := range rows {
		hit := ConversationSearchHit{
			ID:        r.ID,
			Title:     r.Title,
			MessageID: r.MessageID,
			CreatedAt: r.CreatedAt,
			UpdatedAt: r.UpdatedAt,
		}
		// 片段只随正文命中给出（标题命中按契约无片段）
		if r.MessageID != "" {
			hit.Snippet = snippetIn(r.Content, q)
		}
		out = append(out, hit)
	}
	return out, nil
}

// snippetIn 取 content 里首次命中 q 处前后各 60 字的纯文本片段（大小写
// 不敏感，按字符数裁剪、不切断多字节字符）；未命中返回空串。
func snippetIn(content, q string) string {
	if content == "" {
		return ""
	}
	idx := strings.Index(strings.ToLower(content), strings.ToLower(q))
	if idx < 0 {
		return ""
	}
	runes := []rune(content)
	start := utf8.RuneCountInString(content[:idx]) - snippetAroundRunes
	if start < 0 {
		start = 0
	}
	end := utf8.RuneCountInString(content[:idx]) + utf8.RuneCountInString(q) + snippetAroundRunes
	if end > len(runes) {
		end = len(runes)
	}
	return string(runes[start:end])
}
