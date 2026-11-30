// agents 模块的自我登记：挂 /api/v1/agents 九个操作。
// 渠道解析、文件访问、会话统计、知识库校验与自定义工具校验依赖在本文件里
// 现场构造对应模块的 service 并适配成本模块声明的窄接口，agents 包自身
// 不依赖这些模块的具体类型。KnowledgeAccess 的适配器同时实现批量接口
// KnowledgeAccessBatch（CanAccessAll 一条 SQL），挂载校验走批量路径。
package registry

import (
	"context"
	"sync"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/accountdata"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/module/imagegen"
	"gitee.com/poached-egg666/agentmate/server/internal/module/knowledge"
	"gitee.com/poached-egg666/agentmate/server/internal/module/memory"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/tool"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(Definition{
		Name:  "agents",
		Order: 40,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			h := agents.NewHandler(sharedAgentsService(c), authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 启动引导（幂等）：给「有头像但 theme_color 为空」的存量自建智能体
		// 补算一次主色（000062 上线时的存量，以及个别提取失败留下的空行）。
		// 逐个容错，失败只记日志，谓词保证补算成功后不再重复。
		Bootstrap: func(a *app.App) []app.BootstrapStep {
			c := a.C()
			return []app.BootstrapStep{
				{Name: "补算智能体头像主色", Fn: sharedAgentsService(c).BackfillThemeColors},
			}
		},
	})
}

// agents 服务实例在进程内只构造一次：挂载的 agents 模块、知识库/工具/渠道/
// 文件各注册文件的网关适配共用它。此前各注册文件现场构造的实例没接知识库、
// 工具与会话网关，现有调用只走仓储方法所以安全，但今后任何人从这些实例调
// Create/Export/Update（需要跨模块校验）就会踩到「未接线」的 422 或缺保护；
// 收敛成一个构造入口（参照 sharedChatService），sync.Once 保证同进程内恒为
// 同一实例。
var (
	agentsSvcOnce sync.Once
	agentsSvcInst *agents.Service
)

// sharedAgentsService 返回全进程唯一的智能体服务实例（含全部跨模块接线）。
func sharedAgentsService(c *app.Container) *agents.Service {
	agentsSvcOnce.Do(func() {
		// 渠道解析专用实例：providers 的 service 无状态，这里按同样的
		// 方式构造一份给 agents 用（Resolve 只读库和解密，不发起外呼）
		prov := newProvidersService(c)
		svc := agents.NewService(agents.NewRepo(c.DB), channelGateway{inner: prov},
			// 头像网关带头像引用全集来源：换头像后旧头像的保留期安排经
			// ScheduleAvatarExpiry 做（共用核对在文件模块，见 avatarRefSources）
			agentsFileGateway{inner: file.NewServiceWithAvatarRefs(c, avatarRefSources(c))}, c.Logger)
		// 会话引用统计与强制清理走会话模块的 service：删除智能体时的
		// 409 保护和 force 联动删除（见 conversationGateway）。
		// 用全进程共享的会话服务实例（见 registry/chat.go），生成中的
		// 会话在本进程即可被识别，不依赖 Redis 锁兜底。
		svc.SetConversationUsage(&conversationGateway{c: c})
		// 知识库可用性校验与导出名称（CanAccess/Names/CanAccessAll）：
		// knowledge.NewService 在同一包的 registry/knowledge.go 里；懒解析
		//（它的挂载网关又指回本实例，构造期直接取会重入 Once 死锁）。
		svc.SetKnowledgeAccess(&agentsKnowledgeAccess{c: c})
		// 自定义工具存在性校验（enabled_tools 的 custom:<工具ID> 引用）：
		// 适配工具模块 service 的只读方法，不解密密钥。
		svc.SetToolAccess(agentsToolAccess{inner: tool.NewService(tool.NewRepo(c.DB), c.Codec, c.Logger)})
		// 记忆开关切换时推抽取水位：经窄接口接到对话模块的共享实例
		//（见 memoryWatermarkGateway）。落点在本文件，因为注入点是
		// agents.NewService 之后的 SetMemoryWatermarkPusher。
		svc.SetMemoryWatermarkPusher(&memoryWatermarkGateway{c: c})
		// 记忆范围 isolated → global 切换时迁移独立池：经窄接口接到记忆
		// 模块（见 memoryPoolMigrationGateway，注册文件 memory.go）。
		svc.SetMemoryPoolMigrator(&memoryPoolMigrationGateway{c: c})
		// 技能包挂载网关（对话运行时读挂载清单、删除智能体时清理挂载）：
		// 适配技能包模块的 service（注册文件 skill.go），懒解析（它的归属
		// 校验网关又指回本实例，构造期直接取会重入 Once 死锁）。
		svc.SetSkillMounts(&skillMountGateway{c: c})
		// 熟悉度的交流量统计（会话数 / 消息数 / 首次与最近对话时间）：经窄
		// 接口接到会话模块的共享实例（agentsUsageGateway，懒解析，与
		// conversationGateway 同理）。
		svc.SetUsageTimeline(&agentsUsageGateway{c: c})
		// 熟悉度的记忆池计数与画像就绪判定：经窄接口接到记忆模块
		//（agentsMemoryInsightGateway，懒解析，与 memoryPoolMigrationGateway
		// 同款轻量构造——这两个方法只走仓储）。
		svc.SetMemoryInsight(&agentsMemoryInsightGateway{c: c})
		// 头像生成网关（生成头像接口与对话 agent_avatar 工具共用）：懒解析
		// 生图服务（agentsAvatarGenGateway，它的完成回调又指回本实例，构造期
		// 直接取会重入 Once 死锁）。
		svc.SetAvatarImageGen(&agentsAvatarGenGateway{c: c})
		// 头像生成限速：与 accountdata 的高危操作同一套 Redis 尝试型限速器
		//（Redis 为 nil 时返回 nil，单测环境不限速）。
		svc.SetAvatarRateLimiter(accountdata.NewRateLimiter(c.Redis))
		// agent.updated 实时事件：经共享会话实例的事件中枢发布（复用同一个
		// Redis 频道与序号，不另建 hub；懒解析原因同 conversationGateway）。
		svc.SetSyncNotifier(&agentsEventNotifier{c: c})
		agentsSvcInst = svc
	})
	return agentsSvcInst
}

// 编译期断言：适配器满足 agents 声明的窄接口（含可选的批量扩展）。
var (
	_ agents.KnowledgeAccess       = (*agentsKnowledgeAccess)(nil)
	_ agents.KnowledgeAccessBatch  = (*agentsKnowledgeAccess)(nil)
	_ agents.ToolAccess            = agentsToolAccess{}
	_ agents.MemoryWatermarkPusher = (*memoryWatermarkGateway)(nil)
	_ agents.MemoryPoolMigrator    = (*memoryPoolMigrationGateway)(nil)
	_ agents.UsageTimeline         = (*agentsUsageGateway)(nil)
	_ agents.MemoryInsight         = (*agentsMemoryInsightGateway)(nil)
)

// agentsKnowledgeAccess 把知识库模块的 service 适配成 agents.KnowledgeAccess
// 与可选的 KnowledgeAccessBatch。agents 包不导入 knowledge 包，转换发生在
// 本文件（方法签名一致，直接转发）。知识库实例懒解析：newKnowledgeService
// 的挂载网关指回共享智能体实例，两边互为依赖，构造期直接取会重入 sync.Once。
type agentsKnowledgeAccess struct {
	c     *app.Container
	once  sync.Once
	inner *knowledge.Service
}

// service 懒解析知识库服务（进程内一次）。
func (g *agentsKnowledgeAccess) service() *knowledge.Service {
	g.once.Do(func() { g.inner = newKnowledgeService(g.c) })
	return g.inner
}

// CanAccess 判断用户能否访问某知识库（不存在与无权限一律 false）。
func (g *agentsKnowledgeAccess) CanAccess(ctx context.Context, userID, knowledgeBaseID string) (bool, error) {
	return g.service().CanAccess(ctx, userID, knowledgeBaseID)
}

// Names 按 ID 列表取知识库当前名称（导出文档的 knowledge_base_names 用）。
func (g *agentsKnowledgeAccess) Names(ctx context.Context, userID string, knowledgeBaseIDs []string) ([]string, error) {
	return g.service().Names(ctx, userID, knowledgeBaseIDs)
}

// CanAccessAll 一条 SQL 批量校验列表里的知识库是否全部可访问。
func (g *agentsKnowledgeAccess) CanAccessAll(ctx context.Context, userID string, knowledgeBaseIDs []string) (bool, error) {
	return g.service().CanAccessAll(ctx, userID, knowledgeBaseIDs)
}

// agentsToolAccess 把工具模块的 service 适配成 agents.ToolAccess：校验
// custom:<工具ID> 引用的工具存在且属于当前用户。
type agentsToolAccess struct{ inner *tool.Service }

// CanUse 判断工具存在且属于该用户（不存在与不属于一律 false）。
func (g agentsToolAccess) CanUse(ctx context.Context, userID, toolID string) (bool, error) {
	return g.inner.CanUse(ctx, userID, toolID)
}

// conversationGateway 把会话模块的 service 适配成 agents.ConversationUsage：
// 删除智能体前的会话引用统计与强制清理。适配放在注册文件，agents 包不导入
// chat 包。会话实例懒解析：共享会话实例的智能体网关又指回本实例，两边互为
// 依赖，构造期直接取会在 sync.Once 里重入死锁（与 chatAgentGateway 同理）。
type conversationGateway struct {
	c     *app.Container
	once  sync.Once
	inner *chat.Service
}

// service 懒解析共享会话实例（进程内一次）。
func (g *conversationGateway) service() *chat.Service {
	g.once.Do(func() { g.inner = sharedChatService(g.c) })
	return g.inner
}

// CountConversations 统计该用户挂在指定智能体下的未删除会话数。
func (g *conversationGateway) CountConversations(ctx context.Context, userID, agentID string) (int64, error) {
	return g.service().CountConversationsByAgent(ctx, userID, agentID)
}

// DeleteConversations 强制删除该用户挂在指定智能体下的全部会话
// （连同消息与反馈并广播同步事件），跳过正在生成的会话。
func (g *conversationGateway) DeleteConversations(ctx context.Context, userID, agentID string) (int64, int64, error) {
	return g.service().DeleteByAgent(ctx, userID, agentID)
}

// memoryWatermarkGateway 把会话模块的 service 适配成 agents.MemoryWatermarkPusher：
// 智能体记忆开关切换时推进该智能体全部会话的抽取水位。适配放在注册文件，
// agents 包不导入 chat 包；懒解析原因同 conversationGateway。
type memoryWatermarkGateway struct {
	c     *app.Container
	once  sync.Once
	inner *chat.Service
}

// service 懒解析共享会话实例（进程内一次）。
func (g *memoryWatermarkGateway) service() *chat.Service {
	g.once.Do(func() { g.inner = sharedChatService(g.c) })
	return g.inner
}

// PushMemoryWatermarksForAgent 转发一次水位推进，返回受影响的会话数。
func (g *memoryWatermarkGateway) PushMemoryWatermarksForAgent(ctx context.Context, agentID string) (int64, error) {
	return g.service().PushMemoryWatermarksForAgent(ctx, agentID)
}

// agentsUsageGateway 把会话模块的 service 适配成 agents.UsageTimeline：
// 熟悉度需要的该用户与某智能体的交流量统计（会话数、消息数、首次与最近
// 对话时间）。会话实例懒解析：共享会话实例的智能体网关又指回本实例，
// 两边互为依赖，构造期直接取会在 sync.Once 里重入死锁（与 conversationGateway
// 同理）。
type agentsUsageGateway struct {
	c     *app.Container
	once  sync.Once
	inner *chat.Service
}

// service 懒解析共享会话实例（进程内一次）。
func (g *agentsUsageGateway) service() *chat.Service {
	g.once.Do(func() { g.inner = sharedChatService(g.c) })
	return g.inner
}

// AgentUsageStats 转发交流量统计，把会话模块的聚合结果拆成本模块窄接口的
// 多返回值形状。
func (g *agentsUsageGateway) AgentUsageStats(ctx context.Context, userID, agentID string) (int64, int64, *time.Time, *time.Time, error) {
	got, err := g.service().AgentUsageStats(ctx, userID, agentID)
	if err != nil {
		return 0, 0, nil, nil, err
	}
	return got.Conversations, got.Messages, got.FirstChattedAt, got.LastActiveAt, nil
}

// agentsMemoryInsightGateway 把记忆模块的 service 适配成 agents.MemoryInsight：
// 熟悉度需要的记忆池计数与用户画像就绪判定。记忆服务懒解析（进程内一次），
// 与 memoryPoolMigrationGateway 同款轻量构造：PoolCounts / ProfileReady 只走
// 仓储，其余网关留空。
type agentsMemoryInsightGateway struct {
	c    *app.Container
	once sync.Once
	svc  *memory.Service
}

// service 懒解析记忆服务（进程内一次）。
func (g *agentsMemoryInsightGateway) service() *memory.Service {
	g.once.Do(func() {
		g.svc = memory.NewService(memory.NewRepo(g.c.DB), nil, nil, nil, nil, g.c.Logger)
	})
	return g.svc
}

// PoolCounts 转发两个池的计数。
func (g *agentsMemoryInsightGateway) PoolCounts(ctx context.Context, userID, agentID string) (int64, int64, error) {
	return g.service().PoolCounts(ctx, userID, agentID)
}

// PoolCount 转发单池计数（ContextFacts 的瘦身路径：只查计分口径那个池）。
func (g *agentsMemoryInsightGateway) PoolCount(ctx context.Context, userID, agentID string, ownPool bool) (int64, error) {
	return g.service().PoolCount(ctx, userID, agentID, ownPool)
}

// ProfileReady 转发画像就绪判定。
func (g *agentsMemoryInsightGateway) ProfileReady(ctx context.Context, userID string) (bool, error) {
	return g.service().ProfileReady(ctx, userID)
}

// channelGateway 把渠道模块的解析结果适配成 agents.ChatChannels 窄接口，
// 智能体模块只认自己的 Channel 形状，不导入渠道包的具体类型。
type channelGateway struct{ inner *providers.Service }

// Resolve 取指定渠道（校验归属），转换为本模块视角的 Channel。
func (g channelGateway) Resolve(ctx context.Context, userID, providerID string) (*agents.Channel, error) {
	r, err := g.inner.Resolve(ctx, userID, providerID)
	if err != nil {
		return nil, err
	}
	return toAgentsChannel(r), nil
}

// ResolveDefault 取该用户在某能力下的默认渠道，转换为本模块视角的 Channel。
func (g channelGateway) ResolveDefault(ctx context.Context, userID, capability string) (*agents.Channel, error) {
	r, err := g.inner.ResolveDefault(ctx, userID, capability)
	if err != nil {
		return nil, err
	}
	return toAgentsChannel(r), nil
}

// toAgentsChannel 把渠道模块的解析结果换算成 agents.Channel。
// 密钥等敏感字段在这里被丢弃，不进入智能体模块。
func toAgentsChannel(r *providers.Resolved) *agents.Channel {
	models := make([]agents.ChannelModel, 0, len(r.Models))
	for _, m := range r.Models {
		models = append(models, agents.ChannelModel{ID: m.ID, Capabilities: m.Capabilities})
	}
	caps := make([]string, 0, len(r.Capabilities))
	caps = append(caps, r.Capabilities...)
	return &agents.Channel{ID: r.ID, Capabilities: caps, Models: models}
}

// agentsFileGateway 把文件模块的 service 适配成 agents.FileGateway：
// 头像文件的归属校验与预签名展示地址。同时实现可选扩展 AvatarFileOps
// （主色提取与头像复制，主题色跟随头像与头像生成路径用）。
type agentsFileGateway struct{ inner file.Service }

// Get 取文件元数据（文件模块自己做归属校验），只透出智能体模块需要的字段。
func (g agentsFileGateway) Get(ctx context.Context, userID, fileID string) (*agents.FileMeta, error) {
	fi, err := g.inner.Get(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	return &agents.FileMeta{Purpose: fi.Purpose}, nil
}

// Presign 生成预签名下载地址。expiresIn<=0 时文件模块按用途取默认有效期
// （头像 10 分钟），智能体模块沿用这一做法。
func (g agentsFileGateway) Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (string, error) {
	info, err := g.inner.Presign(ctx, userID, fileID, expiresIn)
	if err != nil {
		return "", err
	}
	return info.URL, nil
}

// DominantColor 实现 agents.AvatarFileOps：提取本人一张文件的主色（#rrggbb）。
func (g agentsFileGateway) DominantColor(ctx context.Context, userID, fileID string) (string, error) {
	return g.inner.DominantColor(ctx, userID, fileID)
}

// CopyAsAvatar 实现 agents.AvatarFileOps：把本人一张文件复制成 avatar 用途
// 的新文件，只回传新文件 ID（智能体模块只要 ID）。
func (g agentsFileGateway) CopyAsAvatar(ctx context.Context, userID, srcFileID string) (string, error) {
	fi, err := g.inner.CopyAsAvatar(ctx, userID, srcFileID)
	if err != nil {
		return "", err
	}
	return fi.ID, nil
}

// ScheduleAvatarExpiry 实现 agents.AvatarRetirement：把被换下的旧头像安排进
// 保留期。归属 / 用途 / 共用引用的核对都在文件模块（引用全集来源见
// avatarRefSources），这里只转发。
func (g agentsFileGateway) ScheduleAvatarExpiry(ctx context.Context, userID, fileID string) error {
	return g.inner.ScheduleAvatarExpiry(ctx, userID, fileID)
}

// 编译期断言：文件网关适配器同时满足可选扩展接口（主题色与头像生成、
// 被替换旧头像的保留期安排）。
var (
	_ agents.AvatarFileOps    = agentsFileGateway{}
	_ agents.AvatarRetirement = agentsFileGateway{}
)

// agentsAvatarGenGateway 把生图模块的 service 适配成 agents.AvatarImageGen
// （生成头像接口与对话 agent_avatar 工具的提交与查询）。生图服务懒构造
// （进程内一次）：registry/imagegen.go 挂载的 Handler 与 Worker 各自现场
// 构造实例；这里的实例带会话归属校验网关——对话里发起的头像任务同样要
// 挂到本轮助手消息上。构造期直接取 sharedAgentsService 会重入 Once 死锁
// （生图的完成回调指回智能体实例），所以服务在首次使用时才解析。
type agentsAvatarGenGateway struct {
	c    *app.Container
	once sync.Once
	svc  *imagegen.Service
}

// service 懒构造智能体侧专用的生图服务实例（进程内一次）。
func (g *agentsAvatarGenGateway) service() *imagegen.Service {
	g.once.Do(func() {
		svc := newImagegenService(g.c)
		svc.SetConversationGateway(imagegenConversationGateway{inner: sharedChatService(g.c)})
		g.svc = svc
	})
	return g.svc
}

// CreateForAgent 提交一个头像目标生图任务，返回任务 ID。构图约束、正方形
// 尺寸与渠道校验都在生图模块完成。
func (g *agentsAvatarGenGateway) CreateForAgent(ctx context.Context, userID, agentID, prompt, conversationID, messageID string) (string, error) {
	dto, err := g.service().SubmitForAgent(ctx, userID, agentID, prompt, conversationID, messageID)
	if err != nil {
		return "", err
	}
	return dto.ID, nil
}

// AvatarJobState 查询头像落库进展（任务行标记 / 换头像失败原因）。
func (g *agentsAvatarGenGateway) AvatarJobState(ctx context.Context, userID, jobID string) (bool, string, error) {
	return g.service().AvatarJobState(ctx, userID, jobID)
}

// Get 查询任务状态并换算成智能体模块的最小形状。
func (g *agentsAvatarGenGateway) Get(ctx context.Context, userID, jobID string) (agents.AvatarJobStatus, error) {
	dto, err := g.service().Get(ctx, userID, jobID)
	if err != nil {
		return agents.AvatarJobStatus{}, err
	}
	out := agents.AvatarJobStatus{Status: dto.Status}
	if dto.ImageFileID != nil {
		out.FileID = *dto.ImageFileID
	}
	if dto.ErrorMessage != nil {
		out.ErrMsg = *dto.ErrorMessage
	}
	return out, nil
}

// 编译期断言：适配器满足智能体模块声明的头像生成窄接口。
var _ agents.AvatarImageGen = (*agentsAvatarGenGateway)(nil)

// agentsEventNotifier 把共享会话实例的同步事件出口适配成 agents.SyncNotifier：
// 头像变更后发 agent.updated（带 agent_id），在线设备刷新智能体信息。会话
// 实例懒解析：它的智能体网关又指回本实例，构造期直接取会重入 sync.Once
// 死锁（与 conversationGateway 同理）。
type agentsEventNotifier struct {
	c     *app.Container
	once  sync.Once
	inner *chat.Service
}

// service 懒解析共享会话实例（进程内一次）。
func (g *agentsEventNotifier) service() *chat.Service {
	g.once.Do(func() { g.inner = sharedChatService(g.c) })
	return g.inner
}

// Publish 转发一次事件发布（agent.updated，经共享会话实例的 Events 出口，
// 复用同一个事件中枢与 Redis 频道）；错误按原样返回，调用方按尽力而为
// 处理（推送是通知语义，不因它让头像变更失败）。
func (g *agentsEventNotifier) Publish(ctx context.Context, userID, eventType string, data any) error {
	return g.service().Events().Publish(ctx, userID, eventType, data)
}

// 编译期断言：适配器满足智能体模块声明的同步事件窄接口。
var _ agents.SyncNotifier = (*agentsEventNotifier)(nil)
