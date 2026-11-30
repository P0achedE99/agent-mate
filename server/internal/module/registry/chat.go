// chat 模块的自我登记：挂 /api/v1/conversations*、/api/v1/messages/:id/feedback
// 与 /api/v1/events（同步通道）。登记三类队列消费者：agentmate.title 的标题
// 生成、agentmate.summary 的长对话滚动摘要（摘要由每轮回答结束后触发投递，
// 消费者做多实例互斥领取）与 agentmate.attachment.summary 的大文档附件摘要
// （对话文件问答 G2，按 x-death 计数控制重试上限）。周期任务 chat.summary_reap
// 每分钟释放卡住的在途摘要任务（领取超过 10 分钟没结束，不计失败，参照记忆
// 模块的卡住清理）。智能体、渠道、文件三个跨模块依赖在本文件里适配成本模块
// 声明的窄接口，chat 包自身不导入这些模块的具体类型。
package registry

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/module/imagegen"
	"gitee.com/poached-egg666/agentmate/server/internal/module/knowledge"
	"gitee.com/poached-egg666/agentmate/server/internal/module/memory"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/tool"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func init() {
	Register(Definition{
		Name:  "chat",
		Order: 50,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := sharedChatService(c)
			h := chat.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		Worker: func(w *app.Worker) map[string]app.ConsumerFunc {
			c := w.C()
			svc := sharedChatService(c)
			return map[string]app.ConsumerFunc{
				chat.TitleQueue: func(ctx context.Context, d amqp.Delivery) error {
					return svc.HandleTitleTask(ctx, d.Body)
				},
				chat.SummaryQueue: func(ctx context.Context, d amqp.Delivery) error {
					return svc.HandleSummaryTask(ctx, d.Body)
				},
				chat.AttachmentSummaryQueue: func(ctx context.Context, d amqp.Delivery) error {
					return svc.HandleAttachmentSummaryTask(ctx, d.Body, amqpDeaths(d.Headers, chat.AttachmentSummaryQueue))
				},
			}
		},
		// 周期任务：每分钟释放卡住的在途摘要任务（领取超过 10 分钟没结束，
		// 不计失败，参照记忆模块的卡住清理；摘要触发靠每轮回答结束后检查，
		// 没有独立的领取扫描任务）。
		Jobs: func(w *app.Worker) []app.Job {
			svc := sharedChatService(w.C())
			return []app.Job{
				{Name: "chat.summary_reap", Every: time.Minute, Timeout: 30 * time.Second, Run: svc.ReleaseStuckSummaryTasks},
			}
		},
	})
}

// 会话服务实例在进程内只构造一次：挂载的模块（chat）、智能体模块的会话
// 网关与文件模块的附件引用检查共用它。这样进程内的「生成中登记」与事件
// 中枢只有一份——强制删除智能体时在本进程就能识别「正在生成」的会话，
// 也不会重复订阅 Redis 的发布订阅频道。接口服务与 Worker 是两个进程，
// 各自首次取用时构造一次，sync.Once 保证同进程内恒为同一实例。
var (
	chatSvcOnce sync.Once
	chatSvcInst *chat.Service
	// memoryRecallGateway 实现 chat.MemoryRecall 的全部方法（含注入前
	// 的「像指令」判定，P3），编译期断言。
	_ chat.MemoryRecall = (*memoryRecallGateway)(nil)
	// knowledgeSearchGateway 实现 chat.KnowledgeRetriever 的全部方法，
	// 编译期断言。
	_ chat.KnowledgeRetriever = (*knowledgeSearchGateway)(nil)
	// knowledgeSearchGateway 同时实现 chat.ClipGateway 的全部方法（网页
	// 剪藏 D10：clip_page 工具，与检索共用同一个知识库服务实例），编译期
	// 断言。
	_ chat.ClipGateway = (*knowledgeSearchGateway)(nil)
	// customToolGateway 实现 chat.CustomToolGateway 的全部方法（自定义
	// HTTP 工具进对话运行时，F6），编译期断言。
	_ chat.CustomToolGateway = (*customToolGateway)(nil)
	// chatImageGenGateway 实现 chat.ImageGenGateway 的全部方法（生图工具
	// 进对话运行时，F12），编译期断言。
	_ chat.ImageGenGateway = (*chatImageGenGateway)(nil)
	// chatAgentAvatarGen 实现 chat.AgentAvatarGen 的全部方法（换头像隐式
	// 工具 agent_avatar 进对话运行时），编译期断言。
	_ chat.AgentAvatarGen = (*chatAgentAvatarGen)(nil)
	// chatVideoGenGateway 实现 chat.VideoGenGateway 的全部方法（生视频工具
	// 进对话运行时：提交即返回、异步回挂），编译期断言。
	_ chat.VideoGenGateway = (*chatVideoGenGateway)(nil)
	// imagegenConversationGateway 实现 imagegen.ConversationGateway 的全部
	// 方法（对话发起的生图任务的归属校验），编译期断言。
	_ imagegen.ConversationGateway = imagegenConversationGateway{}
	// todoChatGateway 实现 chat.TodoGateway 的全部方法（待办工具进对话
	// 运行时，F7），编译期断言。
	_ chat.TodoGateway = (*todoChatGateway)(nil)
	// financeChatGateway 实现 chat.FinanceGateway 的全部方法（记账工具进
	// 对话运行时，P5），编译期断言。
	_ chat.FinanceGateway = (*financeChatGateway)(nil)
	// voicenoteChatToolGateway 实现 chat.VoiceNoteGateway 的全部方法（速记
	// 工具进对话运行时，主对话第二棒），编译期断言。
	_ chat.VoiceNoteGateway = (*voicenoteChatToolGateway)(nil)
	// automationChatGateway 实现 chat.AutomationGateway 的全部方法（自动化
	// 工具进对话运行时，主对话第二棒），编译期断言（断言本体在
	// registry/automation.go，适配器也定义在那里）。
)

// sharedChatService 返回全进程唯一的会话服务实例。
func sharedChatService(c *app.Container) *chat.Service {
	chatSvcOnce.Do(func() { chatSvcInst = newChatService(c) })
	return chatSvcInst
}

// newChatService 构造会话模块服务并完成全部窄接口适配。
// providers 的 service 无状态，按各注册文件的同一方式现场构造实例。
// 智能体网关用全进程共享的 agents 实例（见 registry/agents.go）：
// Get 会带出智能体的记忆开关，供抽取执行前复核。
func newChatService(c *app.Container) *chat.Service {
	prov := newProvidersService(c)
	hub := chat.NewEventHub(c.Redis, c.Logger)
	svc := chat.NewService(
		chat.NewRepo(c.DB),
		&chatAgentGateway{c: c}, // 懒解析共享智能体实例（互为依赖，见类型注释）
		chatChannelGateway{inner: prov},
		chatFileGateway{inner: file.NewService(c)},
		hub,
		c.Redis,
		chatMQPublisher{inner: c.MQ},
		c.Usage,
		&memoryRecallGateway{c: c},
		c.Logger,
		&knowledgeSearchGateway{c: c}, // 知识库检索窄接口，懒构造（见类型注释）
	)
	// 自定义 HTTP 工具窄接口是可选能力，经注入器接线（同 tool 模块的
	// SetReferenceGateway）；实现懒构造（见 customToolGateway 的类型注释）
	svc.SetCustomTools(&customToolGateway{c: c})
	// MCP 工具与生图窄接口同理（适配器类型在 registry/mcp.go，与本文件
	// 同包）：对话侧生图实例的会话归属校验指向共享会话实例
	svc.SetMcpTools(&chatMcpToolGateway{c: c})
	svc.SetImageGen(&chatImageGenGateway{c: c})
	// 生视频窄接口（video_generation 工具）：适配器类型在 registry/videogen.go，
	// 服务同为懒构造，并注入对话侧的会话归属校验网关
	svc.SetVideoGen(&chatVideoGenGateway{c: c})
	// 待办与记账窄接口（F7 / P5）：适配器类型在各自模块的注册文件
	//（registry/todo.go、registry/finance.go），服务同为懒构造
	svc.SetTodoTools(&todoChatGateway{c: c})
	svc.SetFinanceTools(&financeChatGateway{c: c})
	// 速记与自动化窄接口（主对话第二棒：voice_note_manage 与
	// automation_manage 工具）：适配器类型在各自模块的注册文件
	//（registry/voicenote.go、registry/automation.go），服务同为懒构造
	svc.SetVoiceNoteTools(&voicenoteChatToolGateway{c: c})
	svc.SetAutomationTools(&automationChatGateway{c: c})
	// 记忆写入窄接口（E6 记住 / 忘掉工具）：复用召回网关的懒构造（同一个
	// 记忆服务实例），未接线时 memory_manage 工具不装配
	svc.SetMemoryOps(&memoryRecallGateway{c: c})
	// 熟悉度事实窄接口（上下文里的「你了解我多少」事实行，familiarity.go）：
	// 转发共享智能体实例的 ContextFacts（agentsFactsGateway，懒解析，与
	// chatAgentGateway 同理）；未接线时不附事实行
	svc.SetFamiliaritySource(&agentsFactsGateway{c: c})
	// 网页剪藏窄接口（D10 clip_page 工具）：复用知识库检索网关的懒构造
	// （同一个知识库服务实例），未接线时 clip_page 工具不装配
	svc.SetClipTools(&knowledgeSearchGateway{c: c})
	// 主对话缺省智能体网关（迁移 000044）：主对话首次创建绑内置「通用助手」
	svc.SetMainAgents(&chatAgentGateway{c: c})
	// 技能包网关（索引 / 触发词命中 / skill_read）：经共享智能体实例的
	// 窄接口转发到技能包模块（适配器在 registry/skill.go）；未接线时
	// （如部分单测）对话行为与没有技能包完全一致
	svc.SetSkills(&chatSkillGateway{c: c})
	// 智能体头像生成网关（agent_avatar 隐式工具）：转发共享智能体实例的
	// GenerateFromConversation（chatAgentAvatarGen，懒解析，与 chatAgentGateway
	// 同理）；未接线时（如部分单测）agent_avatar 工具不装配
	svc.SetAgentAvatarGen(&chatAgentAvatarGen{c: c})
	// 用户偏好读取网关（S2 回复语气：tone / tone_custom 键值投影）：
	// users 表归 auth 模块读，对话侧只经 Provider 的只读方法取投影
	//（适配器 authToneGateway 在本文件）；未接线时按用户未设置偏好处理
	svc.SetPreferences(authToneGateway{inner: auth.New(auth.Deps{
		Logger: c.Logger, DB: c.DB, Redis: c.Redis, JWT: c.JWT,
	}).Provider()})
	return svc
}

// chatAgentGateway 把智能体模块的 service 适配成 chat.AgentGateway。
// 智能体实例懒解析：共享智能体实例（sharedAgentsService）构造时会话网关
// 又指向共享会话实例，两边互为依赖，任何一边在构造期直接取另一边都会在
// sync.Once 里重入死锁；与 memoryRecallGateway 的懒构造是同一做法。
type chatAgentGateway struct {
	c     *app.Container
	once  sync.Once
	inner *agents.Service
}

// service 懒解析共享智能体实例（进程内一次）。
func (g *chatAgentGateway) service() *agents.Service {
	g.once.Do(func() { g.inner = sharedAgentsService(g.c) })
	return g.inner
}

// Get 取智能体画像并换算成本模块视角的字段。MemoryEnabled 带出智能体级的
// 记忆开关（nil 恒不出现：布尔列非空），对话侧召回与抽取领取都靠它生效。
// Tone 带出智能体的语气设置（迁移 000059）：NULL 换算成空串即「跟随用户
// 偏好」，生效优先级由对话侧的 resolveReplyTone 完成。
func (g *chatAgentGateway) Get(ctx context.Context, userID, agentID string) (*chat.AgentProfile, error) {
	a, err := g.service().Get(ctx, userID, agentID)
	if err != nil {
		return nil, err
	}
	tools := make([]string, 0, len(a.EnabledTools))
	tools = append(tools, a.EnabledTools...)
	kbIDs := make([]string, 0, len(a.KnowledgeBaseIDs))
	kbIDs = append(kbIDs, a.KnowledgeBaseIDs...)
	mem := a.MemoryEnabled
	return &chat.AgentProfile{
		ID:               a.ID,
		Name:             a.Name,
		SystemPrompt:     a.SystemPrompt,
		ProviderID:       a.ModelConfig.ProviderID,
		ModelID:          a.ModelConfig.ModelID,
		Temperature:      a.ModelConfig.Temperature,
		TopP:             a.ModelConfig.TopP,
		MaxOutputTokens:  a.ModelConfig.MaxOutputTokens,
		EnabledTools:     tools,
		KnowledgeBaseIDs: kbIDs,
		MemoryEnabled:    &mem,
		Variables:        agents.ParseVariables(a.SystemPrompt),
		AllowSubagent:    a.AllowSubagent,
		Tone:             agents.DerefTone(a.Tone),
		ToneCustom:       a.ToneCustom,
		IsBuiltin:        a.IsBuiltin,
	}, nil
}

// MemoryDisabledAgentIDs 返回关闭了记忆的自建智能体 ID 集合（内置智能体
// 不落库且恒为开启，不在集合里），抽取领取在 SQL 里排除这些会话。
func (g *chatAgentGateway) MemoryDisabledAgentIDs(ctx context.Context) ([]string, error) {
	return g.service().MemoryDisabledAgentIDs(ctx)
}

// agentsFactsGateway 把智能体模块的 service 适配成 chat.FamiliaritySource
// （上下文里的熟悉度事实行）。智能体实例懒解析：共享智能体实例构造时经
// agentsUsageGateway 指回共享会话实例，两边互为依赖，构造期直接取会在
// sync.Once 里重入死锁（与 chatAgentGateway 同理）。
type agentsFactsGateway struct {
	c     *app.Container
	once  sync.Once
	inner *agents.Service
}

// service 懒解析共享智能体实例（进程内一次）。
func (g *agentsFactsGateway) service() *agents.Service {
	g.once.Do(func() { g.inner = sharedAgentsService(g.c) })
	return g.inner
}

// ContextFacts 转发智能体模块的熟悉度事实（会话数、消息数、该智能体记得
// 的条数），签名与 chat.FamiliaritySource 一致。
func (g *agentsFactsGateway) ContextFacts(ctx context.Context, userID, agentID string) (int64, int64, int64, error) {
	return g.service().ContextFacts(ctx, userID, agentID)
}

// 编译期断言：agentsFactsGateway 实现对话模块的熟悉度事实窄接口。
var _ chat.FamiliaritySource = (*agentsFactsGateway)(nil)

// MainAgentID 返回主对话缺省绑定的内置智能体 ID：优先「通用助手」，预设
// 缺失时取第一个内置；没有任何内置智能体返回 404 语义错误。主对话首次
// 创建（取或建）时使用。
func (g *chatAgentGateway) MainAgentID(ctx context.Context) (string, error) {
	_ = ctx
	presets := agents.BuiltinList()
	if len(presets) == 0 {
		return "", errs.ErrNotFound.WithDetail("没有可用的内置智能体")
	}
	for _, p := range presets {
		if p.ID == agents.BuiltinGeneralID {
			return p.ID, nil
		}
	}
	return presets[0].ID, nil
}

// Brief 取智能体摘要（会话列表展示用）。Variables 是会话模块过滤
// 请求变量时需要的智能体变量清单（json:- 不外发）。
func (g *chatAgentGateway) Brief(ctx context.Context, agentID string) (chat.AgentBriefDTO, error) {
	b, err := g.service().Brief(ctx, agentID)
	if err != nil {
		return chat.AgentBriefDTO{}, err
	}
	return chat.AgentBriefDTO{
		ID:           b.ID,
		Name:         b.Name,
		AvatarFileID: b.AvatarFileID,
		AvatarURL:    b.AvatarURL,
		ThemeColor:   b.ThemeColor,
		Variables:    b.Variables,
	}, nil
}

// chatChannelGateway 把渠道模块的 service 适配成 chat.ChannelGateway：
// 默认渠道、第一个对话模型等解析规则在这里完成。
type chatChannelGateway struct{ inner *providers.Service }

// ResolveChatModel 解析对话模型：providerID 为空取用户默认对话渠道；
// modelID 为空取该渠道下第一个具备对话能力的模型。
func (g chatChannelGateway) ResolveChatModel(ctx context.Context, userID, providerID, modelID string) (chat.ChatModelResolution, error) {
	var (
		r   *providers.Resolved
		err error
	)
	if providerID == "" {
		r, err = g.inner.ResolveDefault(ctx, userID, "chat")
	} else {
		r, err = g.inner.Resolve(ctx, userID, providerID)
	}
	if err != nil {
		return chat.ChatModelResolution{}, err
	}
	mid := modelID
	if mid == "" {
		mid = firstChatModel(r)
		if mid == "" {
			return chat.ChatModelResolution{}, errs.ErrNotFound.WithDetail("渠道下没有具备对话能力的模型")
		}
	} else if !r.HasModel(mid) {
		// 用对话模块的业务错误标记「渠道在但模型不在列表」，resolveChatModel
		// 据此给出「改模型」而不是「加渠道」的提示
		return chat.ChatModelResolution{}, chat.ErrModelNotInChannel.WithDetail("模型不在渠道的模型列表中")
	}
	return toChatResolution(r, mid), nil
}

// ResolveToolChannel 解析某能力（search/fetch）的默认渠道，工具执行时调用。
func (g chatChannelGateway) ResolveToolChannel(ctx context.Context, userID, capability string) (chat.ChatModelResolution, error) {
	r, err := g.inner.ResolveDefault(ctx, userID, capability)
	if err != nil {
		return chat.ChatModelResolution{}, err
	}
	return toChatResolution(r, ""), nil
}

// Observe 返回渠道的用量观察者，挂到模型网关上。
func (g chatChannelGateway) Observe(providerID string) llm.Observer {
	return g.inner.Observe(providerID)
}

// firstChatModel 返回渠道里第一个具备对话能力的模型 ID。
func firstChatModel(r *providers.Resolved) string {
	for _, m := range r.Models {
		for _, cap := range m.Capabilities {
			if cap == "chat" {
				return m.ID
			}
		}
	}
	return ""
}

// toChatResolution 换算解析结果。密钥只进 Endpoint，不得写日志。
func toChatResolution(r *providers.Resolved, modelID string) chat.ChatModelResolution {
	out := chat.ChatModelResolution{ProviderID: r.ID, ModelID: modelID}
	ep := r.Endpoint()
	out.Endpoint.Type = ep.Type
	out.Endpoint.BaseURL = ep.BaseURL
	out.Endpoint.APIKey = ep.APIKey
	return out
}

// chatFileGateway 把文件模块的 service 适配成 chat.FileGateway。
type chatFileGateway struct{ inner file.Service }

// Get 取文件元数据（文件模块自己做归属校验与过期拦截）。ExpiresAt 随元数据
// 带回：对话侧写附件快照时要把媒体文件的预计过期时刻存进消息。
func (g chatFileGateway) Get(ctx context.Context, userID, fileID string) (*chat.FileMeta, error) {
	fi, err := g.inner.Get(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	return &chat.FileMeta{
		ID:        fi.ID,
		FileName:  fi.FileName,
		MimeType:  fi.MimeType,
		SizeBytes: fi.SizeBytes,
		Purpose:   fi.Purpose,
		ExpiresAt: fi.ExpiresAt,
	}, nil
}

// Presign 生成预签名下载地址。
func (g chatFileGateway) Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (string, error) {
	info, err := g.inner.Presign(ctx, userID, fileID, expiresIn)
	if err != nil {
		return "", err
	}
	return info.URL, nil
}

// ExpiryOf 批量取文件的保留期信息（补齐旧附件快照用；不受过期拦截）。
func (g chatFileGateway) ExpiryOf(ctx context.Context, userID string, fileIDs []string) (map[string]chat.FileExpiry, error) {
	m, err := g.inner.ExpiryOf(ctx, userID, fileIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]chat.FileExpiry, len(m))
	for id, e := range m {
		out[id] = chat.FileExpiry{ExpiresAt: e.ExpiresAt, ExpiredAt: e.ExpiredAt}
	}
	return out, nil
}

// chatMQPublisher 把 RabbitMQ 连接适配成 chat.MQPublisher。
type chatMQPublisher struct{ inner *mqx.Conn }

// authToneGateway 把认证模块的 Provider 适配成 chat.PreferencesGateway
// （S2 回复语气：读 users.preferences 里的 tone / tone_custom 键值投影）。
// auth 实例无状态，按各注册文件的同一方式现场构造（见 registry/file.go
// 的 fileCheckers 注释）。
type authToneGateway struct{ inner auth.Provider }

// ReadPreferences 实现 chat.PreferencesGateway：一次读取取回语气与调试模式
// 两项投影（键值原样换算；tone 为空串表示用户未设置，存储侧脏值在 auth 的
// 投影里已分别按 auto / false 兜底）。生成路径每次只读一次 users.preferences。
func (g authToneGateway) ReadPreferences(ctx context.Context, userID string) (chat.TonePreference, bool, error) {
	p, err := g.inner.GetPreferences(ctx, userID)
	if err != nil {
		return chat.TonePreference{}, false, err
	}
	return chat.TonePreference{Tone: p.Tone, ToneCustom: p.ToneCustom}, p.DebugMode, nil
}

// 编译期断言：authToneGateway 实现对话模块的偏好读取窄接口。
var _ chat.PreferencesGateway = authToneGateway{}

// Publish 发布一条消息到指定队列。
func (p chatMQPublisher) Publish(ctx context.Context, queue string, body []byte) error {
	return p.inner.Publish(ctx, queue, body)
}

// amqpDeaths 从消息头 x-death 里取该队列已进入死信路径的次数（与
// internal/app 的 deathCount 同一口径：x-death 是 amqp.Table 列表，每项含
// 来源队列名与计数，只统计本队列的条目，重试队列轮转写的条目不混加）。
// chat 包不引入 AMQP 类型，重试计数由本适配层换算后传给消费者。
func amqpDeaths(headers amqp.Table, queue string) int {
	entries, ok := headers["x-death"].([]any)
	if !ok {
		return 0
	}
	total := 0
	for _, e := range entries {
		t, ok := e.(amqp.Table)
		if !ok {
			continue
		}
		if q, _ := t["queue"].(string); q == queue {
			switch n := t["count"].(type) {
			case int64:
				total += int(n)
			case int:
				total += n
			case int32:
				total += int(n)
			}
		}
	}
	return total
}

// memoryRecallGateway 把记忆模块的召回适配成 chat.MemoryRecall。
// 记忆服务懒构造：记忆与对话两个模块的 service 互为依赖（memory 的
// ChatGateway 指向共享会话实例，chat 的召回指向记忆服务），第一次真正
// 召回时才构建记忆服务，此时共享会话实例已就绪，不存在循环构建；
// 记忆模块未接线 chat 网关不影响召回（召回只依赖模型网关）。
type memoryRecallGateway struct {
	c    *app.Container
	once sync.Once
	svc  *memory.Service
}

// service 懒构造记忆服务（进程内一次）。
func (g *memoryRecallGateway) service() *memory.Service {
	g.once.Do(func() { g.svc = newMemoryService(g.c) })
	return g.svc
}

// Recall 调记忆模块的召回并换算成对话模块的形状。
func (g *memoryRecallGateway) Recall(ctx context.Context, userID, agentID, query, conversationTitle string, limit int) ([]chat.Recalled, error) {
	got, err := g.service().Recall(ctx, userID, agentID, query, conversationTitle, limit)
	if err != nil {
		return nil, err
	}
	out := make([]chat.Recalled, 0, len(got))
	for _, m := range got {
		out = append(out, chat.Recalled{ID: m.ID, Type: m.Type, Content: m.Content, Sensitive: m.Sensitive})
	}
	return out, nil
}

// InstructionLike 复用记忆模块保存侧的「像指令」判定（P3：注入前的
// 过滤与保存拦截共用同一份名单，不再各自维护）。
func (g *memoryRecallGateway) InstructionLike(content string) bool {
	return memory.LooksLikeInstruction(content)
}

// 编译期断言：memoryRecallGateway 同时实现对话模块的记忆写入窄接口
// （E6 记住 / 忘掉工具），与召回共用同一个记忆服务实例。
var _ chat.MemoryOpsGateway = (*memoryRecallGateway)(nil)

// Remember 显式记住一句话（E6）：转发记忆模块的 RememberExplicit，换算成
// 对话模块的最小形状。被拒（密码 / 证件号硬拦截、指令式内容）原样返回
// 业务错误，对话侧把中文说明转达给模型。
func (g *memoryRecallGateway) Remember(ctx context.Context, userID, agentID, content string) (chat.MemoryRememberResult, error) {
	m, err := g.service().RememberExplicit(ctx, userID, agentID, content)
	if err != nil {
		return chat.MemoryRememberResult{}, err
	}
	return chat.MemoryRememberResult{Content: m.Content, Sensitive: m.Sensitive}, nil
}

// Forget 按描述忘掉（E6）：转发记忆模块的 ForgetByQuery，deleted / ambiguous
// / not_found 三种结果换算后交给模型（ambiguous 不替用户决定，由模型向
// 用户确认）。
func (g *memoryRecallGateway) Forget(ctx context.Context, userID, agentID, query string) (chat.MemoryForgetResult, error) {
	r, err := g.service().ForgetByQuery(ctx, userID, agentID, query)
	if err != nil {
		return chat.MemoryForgetResult{}, err
	}
	out := chat.MemoryForgetResult{Status: r.Status}
	if r.Deleted != nil {
		out.Deleted = &chat.MemoryForgetCandidate{ID: r.Deleted.ID, Content: r.Deleted.Content}
	}
	for _, c := range r.Candidates {
		out.Candidates = append(out.Candidates, chat.MemoryForgetCandidate{ID: c.ID, Content: c.Content})
	}
	return out, nil
}

// knowledgeSearchGateway 把知识库模块的混合检索适配成 chat.KnowledgeRetriever。
// 知识库服务懒构造：knowledge 的登记装配经 sharedChatService 取会话事件
// 中枢（EventPublisher 网关），与 chat 侧指向知识库服务互为依赖，与
// memoryRecallGateway 的懒构造是同一做法；第一次真正检索时共享会话实例
// 早已就绪，不存在循环构建。
type knowledgeSearchGateway struct {
	c    *app.Container
	once sync.Once
	svc  *knowledge.Service
}

// service 懒构造 chat 侧专用的知识库服务实例（进程内一次）。knowledge
// 登记文件挂载的 Handler 与 Worker 各自现场构造实例，两边不共用对象：
// 服务本身无状态，一致性由同一份数据库数据与共享会话事件中枢保证。
func (g *knowledgeSearchGateway) service() *knowledge.Service {
	g.once.Do(func() { g.svc = newKnowledgeService(g.c) })
	return g.svc
}

// Search 调知识库模块的对话侧检索入口并换算成对话模块的形状。可访问性
// 校验、向量化与融合都在知识库模块内部完成；库不可访问（被删或取消共享）
// 被检索侧跳过（记 Info），不按错误返回；检索侧超量返回候选（上限
// topK*3），对话侧按分数阈值过滤后自行截回 topK。
func (g *knowledgeSearchGateway) Search(ctx context.Context, userID string, kbIDs []string, query string, topK int) ([]chat.KnowledgeHit, error) {
	got, err := g.service().Search(ctx, userID, kbIDs, knowledge.SearchRequest{Query: query, TopK: topK})
	if err != nil {
		return nil, err
	}
	out := make([]chat.KnowledgeHit, 0, len(got))
	for _, h := range got {
		out = append(out, chat.KnowledgeHit{
			ChunkID:         h.ChunkID,
			DocumentID:      h.DocumentID,
			DocumentTitle:   h.DocumentTitle,
			KnowledgeBaseID: h.KnowledgeBaseID,
			Content:         h.Content,
			Page:            h.Page,
			Section:         h.Section,
			VectorScore:     h.VectorScore,
			RerankScore:     h.RerankScore,
		})
	}
	return out, nil
}

// clipListPageSize 是剪藏网关取用户知识库清单的分页大小：用户的知识库数量
// 远到不了这个量级，一页取全（clip_page 的装配判断与目标库选取都基于它）。
const clipListPageSize = 200

// ListOwnKBs 返回用户自建知识库的 ID 与名称（clip_page 的装配判断与目标库
// 选取用）：取知识库模块的列表接口（scope=mine），投影成对话侧的最小形状。
func (g *knowledgeSearchGateway) ListOwnKBs(ctx context.Context, userID string) ([]chat.ClipKBRef, error) {
	rows, _, err := g.service().ListKBs(ctx, userID, knowledge.ScopeMine, "", 1, clipListPageSize)
	if err != nil {
		return nil, err
	}
	out := make([]chat.ClipKBRef, 0, len(rows))
	for _, kb := range rows {
		out = append(out, chat.ClipKBRef{ID: kb.ID, Name: kb.Name})
	}
	return out, nil
}

// Clip 转发知识库模块的剪藏入口（抓取与入库复用「从链接导入」的既有能力，
// 抓取失败的中文原因随业务错误透出，由对话侧转达给模型）。
func (g *knowledgeSearchGateway) Clip(ctx context.Context, userID, kbID, pageURL string) (chat.ClipPageResult, error) {
	r, err := g.service().ClipFromURL(ctx, userID, kbID, pageURL)
	if err != nil {
		return chat.ClipPageResult{}, err
	}
	out := chat.ClipPageResult{
		DocumentID:    r.Document.ID,
		DocumentTitle: r.Document.Title,
		CharCount:     r.CharCount,
		Preview:       r.Preview,
		Existed:       r.Existed,
	}
	if r.Document.SourceURL != nil {
		out.SourceURL = *r.Document.SourceURL
	}
	return out, nil
}

// customToolGateway 把自定义工具模块的 service 适配成 chat.CustomToolGateway
// （F6：custom:<工具ID> 引用进对话运行时）。工具服务懒构造：registry/tool.go
// 挂载的 Handler 也是现场构造实例，服务本身无状态，一致性由同一份数据库
// 数据保证；引用网关只影响删除保护，对话侧用不到，不注入。API 密钥只在
// tool 模块内部解密（ResolveByID 返回的材料不跨出本适配器的调用帧），
// chat 模块拿到的只有给模型看的元信息与执行结果。
type customToolGateway struct {
	c    *app.Container
	once sync.Once
	svc  *tool.Service
}

// service 懒构造对话侧专用的工具服务实例（进程内一次）。
func (g *customToolGateway) service() *tool.Service {
	g.once.Do(func() { g.svc = tool.NewService(tool.NewRepo(g.c.DB), g.c.Codec, g.c.Logger) })
	return g.svc
}

// Resolve 取工具给模型看的元信息：归属校验在 tool 模块完成（非本人工具
// 按不存在处理）。元信息用 Get（只读、不解密密钥），密钥材料留到执行时
// 才解析。参数 schema 在这里按工具定义的结构化参数清单换算，chat 模块
// 只透传。
func (g *customToolGateway) Resolve(ctx context.Context, userID, toolID string) (*chat.CustomToolSpec, error) {
	t, err := g.service().Get(ctx, userID, toolID)
	if err != nil {
		return nil, err
	}
	return &chat.CustomToolSpec{
		ID:          t.ID,
		Name:        t.Name,
		Description: t.Description,
		Parameters:  paramsToSchema(t.Definition.Params),
		Sensitive:   t.Sensitive,
	}, nil
}

// Execute 解密并执行一次工具调用：解析材料、透传参数（非法 JSON 按空对象，
// 由执行器的参数校验给中文说明），结果换算成 chat 模块的形状。
func (g *customToolGateway) Execute(ctx context.Context, userID, toolID string, args json.RawMessage) (chat.CustomToolResult, error) {
	rt, err := g.service().ResolveByID(ctx, userID, toolID)
	if err != nil {
		return chat.CustomToolResult{}, err
	}
	var parsed map[string]any
	if len(args) > 0 {
		// 解析失败保持 nil：执行器按缺参数拒绝，不给模型模糊的成功
		_ = json.Unmarshal(args, &parsed)
	}
	tr, err := g.service().ExecuteHTTP(ctx, rt, parsed)
	if err != nil {
		return chat.CustomToolResult{}, err
	}
	out := chat.CustomToolResult{
		Success:     tr.Success,
		DurationMS:  tr.DurationMS,
		BodyPreview: tr.BodyPreview,
	}
	if tr.StatusCode != nil {
		out.StatusCode = *tr.StatusCode
	}
	if tr.ContentType != nil {
		out.ContentType = *tr.ContentType
	}
	if tr.ErrorMessage != nil {
		out.ErrorMessage = *tr.ErrorMessage
	}
	return out, nil
}

// paramsToSchema 把工具定义的结构化参数清单换算成 JSON Schema（type
// object）。参数名、类型与必填标记都经过工具模块的创建校验，这里做忠实
// 换算；没有参数时输出空属性表，让模型知道该工具不收参数。
func paramsToSchema(params []tool.ToolParameter) json.RawMessage {
	props := make(map[string]any, len(params))
	required := make([]string, 0, len(params))
	for _, p := range params {
		prop := map[string]any{"type": p.Type}
		if p.Description != "" {
			prop["description"] = p.Description
		}
		props[p.Name] = prop
		if p.Required {
			required = append(required, p.Name)
		}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	b, err := json.Marshal(schema)
	if err != nil {
		// map[string]any 的序列化不会失败；兜底一个空 schema
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return b
}

// chatImageGenGateway 把生图模块的 service 适配成 chat.ImageGenGateway
// （F12：image_generation 工具进对话运行时）。生图服务懒构造（进程内一次）：
// registry/imagegen.go 挂载的 Handler 与 Worker 各自现场构造实例，服务本身
// 无状态，一致性由同一份数据库数据保证；对话侧实例在构造时注入会话归属
// 校验网关（见 imagegenConversationGateway）。
type chatImageGenGateway struct {
	c    *app.Container
	once sync.Once
	svc  *imagegen.Service
}

// service 懒构造对话侧专用的生图服务实例（进程内一次）。
func (g *chatImageGenGateway) service() *imagegen.Service {
	g.once.Do(func() {
		svc := newImagegenService(g.c)
		svc.SetConversationGateway(imagegenConversationGateway{inner: sharedChatService(g.c)})
		g.svc = svc
	})
	return g.svc
}

// Create 创建一次生图任务：换算参数并带上会话归属（任务挂到本轮回答的
// 助手消息上），返回任务 ID。归属校验与在途上限都在生图模块完成。
func (g *chatImageGenGateway) Create(ctx context.Context, userID string, in chat.ImageGenInput) (string, error) {
	dto, err := g.service().Submit(ctx, userID, imagegen.ImageGenerateRequest{
		Prompt:               in.Prompt,
		Size:                 in.Size,
		Quality:              in.Quality,
		Background:           in.Background,
		ReferenceImageFileID: in.ReferenceImageFileID,
		ConversationID:       in.ConversationID,
		MessageID:            in.MessageID,
	})
	if err != nil {
		return "", err
	}
	return dto.ID, nil
}

// Get 查询任务状态并换算成对话模块的形状。
func (g *chatImageGenGateway) Get(ctx context.Context, userID, jobID string) (chat.ImageGenStatus, error) {
	dto, err := g.service().Get(ctx, userID, jobID)
	if err != nil {
		return chat.ImageGenStatus{}, err
	}
	out := chat.ImageGenStatus{Status: dto.Status}
	if dto.ImageFileID != nil {
		out.FileID = *dto.ImageFileID
	}
	if dto.ErrorMessage != nil {
		out.ErrMsg = *dto.ErrorMessage
	}
	return out, nil
}

// chatAgentAvatarGen 把智能体模块的头像生成编排适配成 chat.AgentAvatarGen
// （agent_avatar 隐式工具）：转发共享智能体实例的 GenerateFromConversation，
// 把结局投影成对话模块的最小形状。智能体实例懒解析：共享智能体实例的
// 头像生成网关又指回本包的生图构造，两边互为依赖，构造期直接取会在
// sync.Once 里重入死锁（与 chatAgentGateway 同理）。
type chatAgentAvatarGen struct {
	c     *app.Container
	once  sync.Once
	inner *agents.Service
}

// service 懒解析共享智能体实例（进程内一次）。
func (g *chatAgentAvatarGen) service() *agents.Service {
	g.once.Do(func() { g.inner = sharedAgentsService(g.c) })
	return g.inner
}

// GenerateFromConversation 转发一次头像生成编排（归属校验、限速、提交与
// 同步等待都在智能体模块完成），把结局投影成对话侧需要的三个字段。
func (g *chatAgentAvatarGen) GenerateFromConversation(ctx context.Context, userID, agentID, conversationID, messageID, prompt string) (chat.AgentAvatarOutcome, error) {
	out, err := g.service().GenerateFromConversation(ctx, userID, agentID, conversationID, messageID, prompt)
	if err != nil {
		return chat.AgentAvatarOutcome{}, err
	}
	return chat.AgentAvatarOutcome{Applied: out.Applied, JobID: out.JobID, FileID: out.FileID,
		ApplyFailed: out.ApplyFailed, ApplyErrMsg: out.ApplyErrMsg}, nil
}

// 编译期断言。
var _ chat.AgentAvatarGen = (*chatAgentAvatarGen)(nil)

// imagegenConversationGateway 把对话模块的 service 适配成
// imagegen.ConversationGateway（对话发起的生图任务的会话归属校验）。
// 会话不存在或不属于当前用户、消息不是该会话里的助手消息一律 false，
// 不区分原因（避免拿 ID 探测他人会话与消息的存在性）。
type imagegenConversationGateway struct{ inner *chat.Service }

// AssistantMessage 实现 imagegen.ConversationGateway。带归属校验的消息查询
// 由 chat.Service.Message 完成（404 视为不通过，其余错误上抛）。
func (g imagegenConversationGateway) AssistantMessage(ctx context.Context, userID, conversationID, messageID string) (bool, error) {
	m, err := g.inner.Message(ctx, userID, conversationID, messageID)
	if err != nil {
		// 不存在/不属于本人/不在该会话里：按不通过处理，不区分原因
		if errs.From(err).Code == errs.CodeNotFound {
			return false, nil
		}
		return false, err
	}
	return m.Role == chat.RoleAssistant, nil
}
