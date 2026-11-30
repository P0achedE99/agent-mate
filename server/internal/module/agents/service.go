package agents

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// ChannelModel 是本模块视角下的渠道模型：只关心 ID 与能力标签。
type ChannelModel struct {
	ID           string
	Capabilities []string
}

// Channel 是本模块视角下的对话渠道信息。窄接口的返回值，
// 由装配层把渠道模块的解析结果转换而来，本模块不依赖渠道包的具体类型。
type Channel struct {
	ID           string
	Capabilities []string
	Models       []ChannelModel
}

// HasCapability 判断渠道是否具备某能力。
func (c *Channel) HasCapability(capability string) bool {
	for _, v := range c.Capabilities {
		if v == capability {
			return true
		}
	}
	return false
}

// HasModel 判断模型 ID 是否在渠道的模型列表中。
func (c *Channel) HasModel(modelID string) bool {
	for _, m := range c.Models {
		if m.ID == modelID {
			return true
		}
	}
	return false
}

// FirstChatModelID 返回渠道模型列表里第一个具备对话能力的模型 ID；没有返回空串。
func (c *Channel) FirstChatModelID() string {
	for _, m := range c.Models {
		for _, cap := range m.Capabilities {
			if cap == capabilityChat {
				return m.ID
			}
		}
	}
	return ""
}

// ChatChannels 是本模块向渠道模块声明的能力（窄接口）：
// 渠道必须属于该用户（Resolve），或取该用户的默认对话渠道（ResolveDefault）。
// 实现由装配层注入；接口级校验需要解密密钥，由渠道模块自己完成。
type ChatChannels interface {
	Resolve(ctx context.Context, userID, providerID string) (*Channel, error)
	ResolveDefault(ctx context.Context, userID, capability string) (*Channel, error)
}

// ConversationUsage 是本模块向会话模块声明的能力（窄接口）：删除智能体前的
// 会话引用统计与强制清理。实现由装配层注入，本模块不依赖会话包的具体类型。
type ConversationUsage interface {
	// CountConversations 统计该用户挂在指定智能体下的未删除会话数
	// （不分归档与置顶）。
	CountConversations(ctx context.Context, userID, agentID string) (int64, error)
	// DeleteConversations 强制删除该用户挂在指定智能体下的全部会话（连同
	// 消息与反馈，并广播同步事件），跳过正在生成的会话；
	// 返回 (已删除数, 生成中被跳过数)。
	DeleteConversations(ctx context.Context, userID, agentID string) (deleted, generating int64, err error)
}

// KnowledgeAccess 是本模块向知识库模块声明的能力（窄接口，可选依赖）：
// 校验挂载的知识库对用户可用，并在导出时把知识库 ID 换成名称提示。
// 实现由装配层注入（registry/agents.go 里适配知识库模块的 service）；
// 未注入时挂载非空 knowledge_base_ids 返回 422（知识库功能尚未就绪），
// 导出文档的 knowledge_base_names 为空数组。
type KnowledgeAccess interface {
	// CanAccess 判断用户能否访问某个知识库：不存在、已删除或无权限一律返回
	// false，不区分原因（避免拿 ID 探测他人知识库的存在性）。
	CanAccess(ctx context.Context, userID, knowledgeBaseID string) (bool, error)
	// Names 按 ID 列表取知识库的当前名称，顺序与入参一致，查不到的 ID 跳过
	// （导出文档的 knowledge_base_names 仅作提示信息）。
	Names(ctx context.Context, userID string, knowledgeBaseIDs []string) ([]string, error)
}

// KnowledgeAccessBatch 是 KnowledgeAccess 的可选扩展接口：一次查询校验
// 一整批知识库的可访问性，挂载上限 20 个时省去逐个往返。只实现
// KnowledgeAccess 的实现方仍能工作（逐个 CanAccess 兜底），因此作为
// 单独接口而不是扩进主接口——接线方照此实现即可获得批量路径。
// 语义与逐个校验一致：列表里全部可访问返回 true，任一不可访问返回 false，
// 不区分不存在与无权限。
type KnowledgeAccessBatch interface {
	CanAccessAll(ctx context.Context, userID string, knowledgeBaseIDs []string) (bool, error)
}

// ToolAccess 是本模块向自定义工具模块声明的能力（窄接口，可选依赖）：
// 校验 enabled_tools 里 custom:<工具ID> 引用的工具确实存在且属于当前用户。
// 实现由装配层注入（registry/agents.go 里适配工具模块的 service）；未注入
// 时引用自定义工具返回 422（自定义工具功能尚未就绪）——绝不把「未接线」
// 当作校验通过。
type ToolAccess interface {
	// CanUse 判断工具存在且属于该用户；不存在与不属于一律 false，不区分
	//（避免拿 ID 探测他人工具的存在性）。
	CanUse(ctx context.Context, userID, toolID string) (bool, error)
}

// McpToolAccess 是本模块向 MCP 模块声明的能力（窄接口，可选依赖）：校验
// enabled_tools 里 mcp:<服务器ID>:<工具名> 引用的服务器属于当前用户，且
// 工具名在该服务器最近一次发现的工具清单里。实现由装配层注入
// （registry/mcp.go 里适配 MCP 模块的 service）；未注入时引用 MCP 工具
// 返回 422——绝不把「未接线」当作校验通过。
type McpToolAccess interface {
	// CanUseTool 判断服务器存在且属于该用户、工具在已发现清单里；任一
	// 不满足一律 false，不区分原因（避免拿 ID 探测他人服务器的存在性）。
	CanUseTool(ctx context.Context, userID, serverID, toolName string) (bool, error)
}

// MemoryWatermarkPusher 是本模块向对话模块声明的能力（窄接口，可选依赖）：
// 智能体的记忆开关切换时，把该智能体名下所有会话的记忆抽取水位推到各自
// 当时最新的一条消息。实现由装配层注入（适配对话模块的 service）；未注入
// 时开关照常生效（领取 SQL 的排除集兜底），只是重开后会补抽关闭前未抽取
// 的存量消息。
type MemoryWatermarkPusher interface {
	// PushMemoryWatermarksForAgent 推进该智能体全部会话的抽取水位并清掉
	// 在途标记与领取时间（语义与会话级重开一致），返回受影响的会话数。
	PushMemoryWatermarksForAgent(ctx context.Context, agentID string) (int64, error)
}

// cloneSuffix 是克隆默认名称的后缀（契约：缺省为「原名称 - 副本」）。
const cloneSuffix = " - 副本"

// Service 是智能体的业务逻辑：增删改查、克隆与内置预设的拼装。
type Service struct {
	st         store
	channels   ChatChannels          // 渠道解析；集成测试之外的装配必须提供
	files      FileGateway           // 头像文件的归属校验与预签名地址；nil 时按无头像处理
	conv       ConversationUsage     // 会话引用统计与清理；nil 时删除智能体不做会话检查（部分单测）
	knowledge  KnowledgeAccess       // 知识库可用性校验与名称解析；nil 时视为知识库功能尚未就绪
	tools      ToolAccess            // 自定义工具存在性校验；nil 时引用自定义工具返回 422（尚未就绪）
	mcpTools   McpToolAccess         // MCP 服务器与工具的引用校验；nil 时引用 mcp: 返回 422（尚未就绪）
	memWM      MemoryWatermarkPusher // 记忆开关切换时推抽取水位；nil 时只靠领取排除集兜底
	memMigrate MemoryPoolMigrator    // 记忆范围 isolated → global 切换时迁移独立池；nil 时不迁移（等每日整理兜底）
	skills     SkillMountGateway     // 技能包挂载网关（skills.go）；nil 时挂载查询为空、删除不做清理
	chatUsage  UsageTimeline         // 熟悉度的会话与消息统计（familiarity.go）；nil 时交流量指标记 0
	memInsight MemoryInsight         // 熟悉度的记忆池计数与画像就绪判定；nil 时记忆指标记 0
	avatarGen  AvatarImageGen        // 头像生成网关（avatar.go）；nil 时头像生成明确不可用
	avatarLim  AvatarRateLimiter     // 头像生成的尝试限速（与对话工具共用口径）；nil 时不限速（仅单测）
	notifier   SyncNotifier          // agent.updated 实时事件（avatar.go）；nil 时只落库不推送
	logger     zerolog.Logger
}

// MemoryPoolMigrator 是记忆池迁移的窄接口（由记忆模块经装配层适配）：
// 把该智能体独立池的记忆并入该用户全局池，内容哈希已存在的跳过，返回
// 迁移条数。agents 不直接写 memories 表，跨模块只走这个接口。
type MemoryPoolMigrator interface {
	// MigrateIsolatedPoolToGlobal 迁移指定智能体的独立池到全局池。
	MigrateIsolatedPoolToGlobal(ctx context.Context, userID, agentID string) (int64, error)
}

// NewService 构造服务。files 可为 nil（不校验头像、不生成预签名地址）。
func NewService(st store, channels ChatChannels, files FileGateway, logger zerolog.Logger) *Service {
	return &Service{
		st:       st,
		channels: channels,
		files:    files,
		logger:   logger.With().Str("module", "agents").Logger(),
	}
}

// SetConversationUsage 注入会话使用情况的窄接口实现（装配层调用）。
// 未注入时删除智能体跳过会话引用检查（部分单测环境）。
func (s *Service) SetConversationUsage(g ConversationUsage) { s.conv = g }

// SetKnowledgeAccess 注入知识库可用性校验的窄接口实现（装配层调用）。
// 未注入时挂载非空 knowledge_base_ids 返回 422（知识库功能尚未就绪）。
func (s *Service) SetKnowledgeAccess(g KnowledgeAccess) { s.knowledge = g }

// SetToolAccess 注入自定义工具存在性校验的窄接口实现（装配层调用）。
// 未注入时引用 custom:<工具ID> 返回 422（自定义工具功能尚未就绪）。
func (s *Service) SetToolAccess(g ToolAccess) { s.tools = g }

// SetMcpToolAccess 注入 MCP 服务器工具引用校验的窄接口实现（装配层调用）。
// 未注入时引用 mcp:<服务器ID>:<工具名> 返回 422（MCP 工具校验尚未接线）。
func (s *Service) SetMcpToolAccess(g McpToolAccess) { s.mcpTools = g }

// SetMemoryWatermarkPusher 注入记忆抽取水位推进的窄接口实现（装配层调用）。
func (s *Service) SetMemoryWatermarkPusher(g MemoryWatermarkPusher) { s.memWM = g }

// SetMemoryPoolMigrator 注入记忆池迁移的窄接口实现（装配层调用）。未注入时
// isolated → global 的切换不迁移，残留的独立池由记忆模块的每日整理兜底。
func (s *Service) SetMemoryPoolMigrator(g MemoryPoolMigrator) { s.memMigrate = g }

// SetUsageTimeline 注入熟悉度交流量统计的窄接口实现（装配层调用）。未注入时
// 熟悉度的会话与消息指标记 0（部分单测环境）。
func (s *Service) SetUsageTimeline(g UsageTimeline) { s.chatUsage = g }

// SetMemoryInsight 注入熟悉度记忆池计数与画像判定的窄接口实现（装配层调用）。
// 未注入时熟悉度的记忆指标记 0、画像记不存在（部分单测环境）。
func (s *Service) SetMemoryInsight(g MemoryInsight) { s.memInsight = g }

// SetAvatarImageGen 注入头像生成网关（装配层调用）。未注入时头像生成按
// 「该能力还没有可用的服务渠道」的口径明确拒绝。
func (s *Service) SetAvatarImageGen(g AvatarImageGen) { s.avatarGen = g }

// SetAvatarRateLimiter 注入头像生成的尝试限速器（装配层调用；实现与
// accountdata 的高危操作限速同一套）。未注入时不限速（仅单测环境）。
func (s *Service) SetAvatarRateLimiter(l AvatarRateLimiter) { s.avatarLim = l }

// SetSyncNotifier 注入 agent.updated 实时事件的发布通道（装配层适配对话
// 模块的事件中枢）。未注入时头像变更只落库不推送。
func (s *Service) SetSyncNotifier(n SyncNotifier) { s.notifier = n }

// ---- 汇合接线用的网关方法 ----
//
// 下面三个方法是给装配层的适配器调用的：知识库模块经 knowledge.AgentMountGateway
// 调前两个（删除保护与级联取消挂载），工具模块经 tool.ToolReferenceGateway
// 调后两个（工具删除保护与级联取消启用），对话模块经 AgentGateway 的
// MemoryDisabledAgentIDs 拿关闭记忆的智能体集合。数据访问在 repo，跨模块
// 不直接碰 agents 表。

// CountMountingAgents 统计挂载了指定知识库的智能体数量（跨用户，见
// Repo.CountKBMounts）。仓储错误是普通 error，经 errs.From 归一后 Detail()
// 取出原文（直接拼 err.Error() 会让业务错误的细节进不了日志）。
func (s *Service) CountMountingAgents(ctx context.Context, knowledgeBaseID string) (int64, error) {
	n, err := s.st.CountKBMounts(ctx, knowledgeBaseID)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("统计知识库挂载数失败: " + errs.From(err).Detail())
	}
	return n, nil
}

// UnmountFromAgents 把指定知识库从所有挂载它的智能体上移除（跨用户），
// 返回受影响的智能体数。
func (s *Service) UnmountFromAgents(ctx context.Context, knowledgeBaseID string) (int64, error) {
	n, err := s.st.UnmountKB(ctx, knowledgeBaseID)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("取消智能体挂载失败: " + errs.From(err).Detail())
	}
	return n, nil
}

// CountToolReferences 统计该用户启用了指定自定义工具引用的智能体数量。
func (s *Service) CountToolReferences(ctx context.Context, userID, toolRef string) (int64, error) {
	n, err := s.st.CountToolRefs(ctx, userID, toolRef)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("统计工具引用数失败: " + errs.From(err).Detail())
	}
	return n, nil
}

// UnreferenceTool 把指定自定义工具引用从该用户全部智能体的启用清单里移除。
func (s *Service) UnreferenceTool(ctx context.Context, userID, toolRef string) (int64, error) {
	n, err := s.st.UnreferenceTool(ctx, userID, toolRef)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("取消智能体启用工具失败: " + errs.From(err).Detail())
	}
	return n, nil
}

// ---- MCP 服务器引用保护（汇合接线用；由 registry 的 mcp 登记文件适配成
// mcp 模块声明的 McpReferenceGateway，删除 MCP 服务器前的 409 保护与级联）----

// mcpRefPrefix 是 enabled_tools 里 MCP 服务器工具引用的前缀，格式
// mcp:<服务器ID>:<工具名>。工具名随每次发现（discover）变化，引用保护按
// 服务器 ID 前缀匹配，而不是像 custom:<工具ID> 那样整串比对。
const mcpRefPrefix = "mcp:"

// mcpScanPageSize 是引用保护扫描用户智能体的分页大小：自建智能体数量小
// （个位数到几十），一页足够覆盖绝大多数用户。
const mcpScanPageSize = 100

// CountMcpReferences 统计该用户启用了指定 MCP 服务器任一工具的智能体数量。
// enabled_tools 里的引用是 mcp:<服务器ID>:<工具名>，工具名可变，按前缀
// mcp:<服务器ID>: 匹配。
//
// 实现走应用层维护（与知识库挂载统计同类）：分页拉取该用户的自建智能体，
// 在内存里做前缀匹配，不为此扩仓储接口——引用格式跨模块约定后，一条前缀
// 匹配 SQL 的收益（省几次分页查询）不值得为此在 agents 的 repo 上开缺口。
func (s *Service) CountMcpReferences(ctx context.Context, userID, serverID string) (int64, error) {
	prefix := mcpRefPrefix + serverID + ":"
	n := int64(0)
	for offset := 0; ; offset += mcpScanPageSize {
		page, total, err := s.st.List(ctx, userID, offset, mcpScanPageSize)
		if err != nil {
			return 0, errs.ErrInternal.WithDetail("统计 MCP 服务器引用数失败: " + errs.From(err).Detail())
		}
		for i := range page {
			if hasMcpRef(page[i].EnabledTools, prefix) {
				n++
			}
		}
		if len(page) == 0 || offset+len(page) >= int(total) {
			break
		}
	}
	return n, nil
}

// UnreferenceMcp 把指定 MCP 服务器的全部工具引用从该用户全部智能体的启用
// 清单里移除，返回受影响的智能体数。与 UnreferenceTool 同构：一条前缀匹配
// 的 jsonb SQL 原子完成——此前按页扫描再逐个整行 Save，发现（最长 15 秒）
// 与级联删除并发时会拿旧清单回滚用户刚保存的其它字段。
func (s *Service) UnreferenceMcp(ctx context.Context, userID, serverID string) (int64, error) {
	prefix := mcpRefPrefix + serverID + ":"
	n, err := s.st.UnreferenceMcp(ctx, userID, prefix)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("取消智能体启用 MCP 工具失败: " + errs.From(err).Detail())
	}
	return n, nil
}

// hasMcpRef 判断启用清单里是否有以 prefix 开头的 MCP 工具引用。
func hasMcpRef(tools StringList, prefix string) bool {
	for _, t := range tools {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

// MemoryDisabledAgentIDs 返回关闭了记忆的自建智能体 ID 集合（内置智能体
// 恒为开启）。查询失败按内部错误上抛：抽取领取宁可这一轮不跑（下轮重试），
// 也不把关闭记忆的智能体的会话抽成记忆。
func (s *Service) MemoryDisabledAgentIDs(ctx context.Context) ([]string, error) {
	ids, err := s.st.ListMemoryDisabledIDs(ctx)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询关闭记忆的智能体失败: " + errs.From(err).Detail())
	}
	return ids, nil
}

// List 返回「内置智能体在前、用户自建按创建时间倒序在后」的分页列表。
// total 是两者之和。分页在合并视图上做：内置数量小（当前 8 个），
// 先在内存里切内置段，剩下的配额再落到数据库查询。
func (s *Service) List(ctx context.Context, userID string, page, pageSize int) ([]AgentDTO, int64, error) {
	offset := (page - 1) * pageSize
	n := BuiltinCount()

	bStart := offset
	if bStart > n {
		bStart = n
	}
	bEnd := offset + pageSize
	if bEnd > n {
		bEnd = n
	}
	presets := BuiltinList()
	builtins := presets[bStart:bEnd]

	uOffset := offset - n
	if uOffset < 0 {
		uOffset = 0
	}
	uLimit := pageSize - len(builtins)
	rows, total, err := s.st.List(ctx, userID, uOffset, uLimit)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询智能体列表失败: " + err.Error())
	}

	out := make([]AgentDTO, 0, len(builtins)+len(rows))
	for _, p := range builtins {
		out = append(out, toDTO(p))
	}
	for _, a := range rows {
		out = append(out, toDTO(a))
	}
	// 列表里每个有头像的智能体各签一次名；地址是临时地址，过期后由客户端
	// 重新拉列表刷新
	for i := range out {
		out[i].AvatarURL = s.avatarURLBestEffort(ctx, userID, out[i].AvatarFileID)
	}
	return out, total + int64(n), nil
}

// Get 取智能体完整信息：内置的直接返回预设，自建的做归属校验。
// 供 HTTP 详情与其他模块（会话运行时）共用。
func (s *Service) Get(ctx context.Context, userID, agentID string) (*Agent, error) {
	if p := findBuiltin(agentID); p != nil {
		return p, nil
	}
	if !validUUID(agentID) {
		return nil, errs.ErrNotFound.WithDetail("智能体不存在")
	}
	a, err := s.st.GetByID(ctx, userID, agentID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询智能体失败: " + err.Error())
	}
	if a == nil {
		return nil, errs.ErrNotFound.WithDetail("智能体不存在")
	}
	return a, nil
}

// ListBuiltin 返回全部内置智能体（供其他模块展示或做克隆来源）。
func (s *Service) ListBuiltin() []Agent { return BuiltinList() }

// ---- 全局搜索（search 模块经窄接口调用） ----

// 全局搜索的口径（与 search 模块一致）：查询词去首尾空白后 1–200 字，
// search 模块已做 422 校验，这里超长按截断做防御性规整；limit 只兜底默认值。
const (
	maxQueryRunes      = 200 // 查询词的字符数上限（与契约一致）
	defaultSearchLimit = 20  // 每类条数上限的默认值（与契约一致）
)

// truncateRunes 按字符数截断字符串（查询词超长的防御性规整用）。
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// searchStore 是全局搜索需要的最小数据访问，作为可选能力接口与 store
// 分开声明：现有单测的假仓储不必补实现（运行时经类型断言取用，未实现时
// 搜索只覆盖内置智能体），真实 Repo 实现全部方法。
type searchStore interface {
	Search(ctx context.Context, userID, q string, limit int) ([]Agent, error)
}

// SearchHit 是全局搜索里一条智能体命中，字段是 search 模块的统一形状在本
// 模块的投影；智能体没有正文，命中只来自名称或描述，因此没有 snippet。
type SearchHit struct {
	ID        string
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Search 全局搜索当前用户可访问的智能体：自建的按名称或描述在库中匹配
// （ILIKE），内置的不落库、在内存里同样按名称或描述匹配。两边合并后按
// updated_at 降序最多返回 limit 条。q 由调用方（search 模块）保证去首尾
// 空白后 1–200 字；这里再做一遍防御性规整，超长截断而不是报错。
func (s *Service) Search(ctx context.Context, userID, q string, limit int) ([]SearchHit, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return []SearchHit{}, nil
	}
	if utf8.RuneCountInString(q) > maxQueryRunes {
		q = truncateRunes(q, maxQueryRunes)
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	var rows []Agent
	if ss, ok := s.st.(searchStore); ok {
		var err error
		rows, err = ss.Search(ctx, userID, q, limit)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("搜索智能体失败: " + err.Error())
		}
	}
	lower := strings.ToLower(q)
	hits := make([]SearchHit, 0, len(rows)+BuiltinCount())
	for _, a := range rows {
		hits = append(hits, SearchHit{ID: a.ID, Title: a.Name, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt})
	}
	for _, p := range BuiltinList() {
		if strings.Contains(strings.ToLower(p.Name), lower) ||
			strings.Contains(strings.ToLower(p.Description), lower) {
			hits = append(hits, SearchHit{ID: p.ID, Title: p.Name, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt})
		}
	}
	// 混合扁平列表按 updated_at 降序（同刻按 ID 稳定排序），截到 limit 条
	sort.SliceStable(hits, func(i, j int) bool {
		if !hits[i].UpdatedAt.Equal(hits[j].UpdatedAt) {
			return hits[i].UpdatedAt.After(hits[j].UpdatedAt)
		}
		return hits[i].ID < hits[j].ID
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// GetDTO 取智能体详情的传输对象并补齐 avatar_url（展示字段）。
func (s *Service) GetDTO(ctx context.Context, userID, agentID string) (AgentDTO, error) {
	a, err := s.Get(ctx, userID, agentID)
	if err != nil {
		return AgentDTO{}, err
	}
	dto := toDTO(*a)
	// 头像文件属于智能体创建者；内置智能体没有头像，这里恒为 nil
	dto.AvatarURL = s.avatarURLBestEffort(ctx, a.UserID, a.AvatarFileID)
	return dto, nil
}

// Brief 返回智能体摘要（ID、名称、头像文件 ID 与展示地址、变量清单），
// 会话列表展示与建会话时过滤变量用。内置的直接取预设；自建的只按 ID 查
// 展示字段（调用方是会话模块，能进到会话列表说明用户有权限，
// 摘要本身也不含敏感内容）。
func (s *Service) Brief(ctx context.Context, agentID string) (AgentBriefDTO, error) {
	if p := findBuiltin(agentID); p != nil {
		return AgentBriefDTO{
			ID:           p.ID,
			Name:         p.Name,
			AvatarFileID: p.AvatarFileID,
			AvatarURL:    s.avatarURLBestEffort(ctx, p.UserID, p.AvatarFileID),
			ThemeColor:   p.ThemeColor,
			Variables:    ParseVariables(p.SystemPrompt),
		}, nil
	}
	if !validUUID(agentID) {
		return AgentBriefDTO{}, errs.ErrNotFound.WithDetail("智能体不存在")
	}
	a, err := s.st.GetByIDAny(ctx, agentID)
	if err != nil {
		return AgentBriefDTO{}, errs.ErrInternal.WithDetail("查询智能体摘要失败: " + err.Error())
	}
	if a == nil {
		return AgentBriefDTO{}, errs.ErrNotFound.WithDetail("智能体不存在")
	}
	return AgentBriefDTO{
		ID:           a.ID,
		Name:         a.Name,
		AvatarFileID: a.AvatarFileID,
		// 预签名按文件归属人（智能体创建者）签发：头像文件在建智能体时
		// 校验过属于创建者，与当前查看会话的用户通常一致
		AvatarURL:  s.avatarURLBestEffort(ctx, a.UserID, a.AvatarFileID),
		ThemeColor: a.ThemeColor,
		Variables:  ParseVariables(a.SystemPrompt),
	}, nil
}

// AgentNameRef 批量取名的一个映射单元：ID、名称与内置标记（使用画像的
// 常用智能体列表用，内置智能体不落库，调用方需要这个标记区分展示口径）。
type AgentNameRef struct {
	ID      string
	Name    string
	Builtin bool
}

// Names 批量取当前用户的智能体名称（跨模块 service 接口，使用画像用）：
// 自建的做归属校验（非本人的 ID 当查不到，不回名称），内置的直接返回预设。
// 查不到的 ID 不出现在结果里，由调用方兜底占位文案；最多一屏 10 个 ID，
// 逐个查询的代价可忽略，不值得为此加一条 IN 批查 SQL。
func (s *Service) Names(ctx context.Context, userID string, agentIDs []string) ([]AgentNameRef, error) {
	out := make([]AgentNameRef, 0, len(agentIDs))
	for _, id := range agentIDs {
		if id == "" {
			continue
		}
		if p := findBuiltin(id); p != nil {
			out = append(out, AgentNameRef{ID: p.ID, Name: p.Name, Builtin: true})
			continue
		}
		if !validUUID(id) {
			continue
		}
		a, err := s.st.GetByID(ctx, userID, id)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("批量查询智能体名称失败: " + err.Error())
		}
		if a != nil {
			out = append(out, AgentNameRef{ID: a.ID, Name: a.Name, Builtin: false})
		}
	}
	return out, nil
}

// validateContentFields 对创建请求做轻量校验（名称、描述、提示词占位符与
// 工具清单），返回规范化后的名称与工具清单（custom:<工具ID> 统一成规范
// 写法）。Create 在解析渠道之前先跑一遍：渠道解析要查库加解密，轻量校验
// 放前面才能保证多字段同时非法时字段错误优先于渠道错误；createValidated
// 也复用它完成同一套校验。工具清单里 custom: 引用要查工具模块（经
// ToolAccess 窄接口），所以需要 ctx 与 userID。
func (s *Service) validateContentFields(ctx context.Context, userID string, req CreateRequest) (string, StringList, error) {
	name, err := normalizeName(req.Name)
	if err != nil {
		return "", nil, err
	}
	if utf8.RuneCountInString(req.Description) > 200 {
		return "", nil, errInvalidAgent.WithUserMsg("description 超过 200 字").WithDetail("描述超过 200 字")
	}
	if err := ValidatePlaceholders(req.SystemPrompt); err != nil {
		return "", nil, err
	}
	tools, err := s.validateTools(ctx, userID, req.EnabledTools)
	if err != nil {
		return "", nil, err
	}
	return name, tools, nil
}

// Create 新建自建智能体：先做轻量字段校验，再校验模型配置（含渠道解析），
// 最后走与 Import 共用的落库路径完成剩余校验并写入。
func (s *Service) Create(ctx context.Context, userID string, req CreateRequest) (AgentDTO, error) {
	if _, _, err := s.validateContentFields(ctx, userID, req); err != nil {
		return AgentDTO{}, err
	}
	mc := DefaultModelConfig()
	if req.ModelConfig != nil {
		var err error
		if mc, err = s.validateModelConfig(ctx, userID, req.ModelConfig); err != nil {
			return AgentDTO{}, err
		}
	}
	return s.createValidated(ctx, userID, req, mc)
}

// createValidated 是 Create 与 Import 共用的落库路径：mc 是已经解析好的
// 模型配置（Create 经渠道校验得到，Import 直接来自文档且渠道留空）。
// 这里完成名称、描述、占位符、工具、头像与知识库挂载的校验并写入新行。
func (s *Service) createValidated(ctx context.Context, userID string, req CreateRequest, mc ModelConfig) (AgentDTO, error) {
	name, tools, err := s.validateContentFields(ctx, userID, req)
	if err != nil {
		return AgentDTO{}, err
	}
	if req.AvatarFileID != nil && *req.AvatarFileID != "" {
		if err := s.validateAvatar(ctx, userID, *req.AvatarFileID); err != nil {
			return AgentDTO{}, err
		}
	}
	kbIDs, err := validateKnowledgeBaseIDs(req.KnowledgeBaseIDs)
	if err != nil {
		return AgentDTO{}, err
	}
	if err := s.checkKnowledgeAccess(ctx, userID, kbIDs); err != nil {
		return AgentDTO{}, err
	}
	memScope, err := normalizeMemoryScope(req.MemoryScope, true)
	if err != nil {
		return AgentDTO{}, err
	}
	tonePtr, toneCustom, err := normalizeToneInputs(DerefTone(req.Tone), req.ToneCustom)
	if err != nil {
		return AgentDTO{}, err
	}
	now := time.Now().UTC()
	a := Agent{
		ID:                 "", // 由仓储生成
		UserID:             userID,
		Name:               name,
		Description:        req.Description,
		AvatarFileID:       req.AvatarFileID,
		SystemPrompt:       req.SystemPrompt,
		ModelConfig:        mc,
		Greeting:           req.Greeting,
		SuggestedQuestions: StringList(req.SuggestedQuestions),
		EnabledTools:       tools,
		KnowledgeBaseIDs:   kbIDs,
		MemoryEnabled:      boolOrDefault(req.MemoryEnabled, true),
		MemoryScope:        memScope,
		AllowSubagent:      boolOrDefault(req.AllowSubagent, false),
		Tone:               tonePtr,
		ToneCustom:         toneCustom,
		IsBuiltin:          false,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	// 主题色跟随头像：带了头像就现算主色（失败置空，不让请求失败），见
	// themeColorFor（新建没有「原来的头像」，联动规则退化为有头像就算）
	s.themeColorFor(ctx, &a, a.AvatarFileID, nil, nil)
	if err := s.st.Create(ctx, &a); err != nil {
		return AgentDTO{}, errs.ErrInternal.WithDetail("写入智能体失败: " + err.Error())
	}
	dto := toDTO(a)
	dto.AvatarURL = s.avatarURLBestEffort(ctx, a.UserID, a.AvatarFileID)
	return dto, nil
}

// Update 按契约做部分更新：只更新出现的字段；model_config 整体替换并重新校验。
// 内置智能体不可修改；至少要出现一个修改字段。
func (s *Service) Update(ctx context.Context, userID, agentID string, req UpdateRequest) (AgentDTO, error) {
	if !updateHasAnyField(req) {
		return AgentDTO{}, errInvalidAgent.WithDetail("至少要提供一个修改字段")
	}
	if findBuiltin(agentID) != nil {
		return AgentDTO{}, errBuiltinImmutable
	}
	if !validUUID(agentID) {
		return AgentDTO{}, errs.ErrNotFound.WithDetail("智能体不存在")
	}
	a, err := s.st.GetByID(ctx, userID, agentID)
	if err != nil {
		return AgentDTO{}, errs.ErrInternal.WithDetail("查询智能体失败: " + err.Error())
	}
	if a == nil {
		return AgentDTO{}, errs.ErrNotFound.WithDetail("智能体不存在")
	}
	// 主题色联动的基线：落库前的头像与主题色（头像没变就沿用现值）
	prevAvatar, prevTheme := a.AvatarFileID, a.ThemeColor

	if req.Name != nil {
		name, err := normalizeName(*req.Name)
		if err != nil {
			return AgentDTO{}, err
		}
		a.Name = name
	}
	if req.Description != nil {
		if utf8.RuneCountInString(*req.Description) > 200 {
			return AgentDTO{}, errInvalidAgent.WithUserMsg("description 超过 200 字").WithDetail("描述超过 200 字")
		}
		a.Description = *req.Description
	}
	if req.AvatarFileID.Set {
		if req.AvatarFileID.Null {
			a.AvatarFileID = nil
		} else {
			v := req.AvatarFileID.Value
			if v != "" {
				if err := s.validateAvatar(ctx, userID, v); err != nil {
					return AgentDTO{}, err
				}
			}
			a.AvatarFileID = &v
		}
		// 头像三态合并后统一联动主题色：清空置空、换了现算、没变沿用
		// （失败置空，不让请求失败）
		s.themeColorFor(ctx, a, a.AvatarFileID, prevAvatar, prevTheme)
	}
	if req.SystemPrompt != nil {
		if err := ValidatePlaceholders(*req.SystemPrompt); err != nil {
			return AgentDTO{}, err
		}
		a.SystemPrompt = *req.SystemPrompt
	}
	if req.ModelConfig != nil {
		mc, err := s.validateModelConfig(ctx, userID, req.ModelConfig)
		if err != nil {
			return AgentDTO{}, err
		}
		a.ModelConfig = mc
	}
	if req.Greeting != nil {
		a.Greeting = *req.Greeting
	}
	if req.SuggestedQuestions != nil {
		a.SuggestedQuestions = StringList(*req.SuggestedQuestions)
	}
	if req.EnabledTools != nil {
		tools, err := s.validateTools(ctx, userID, *req.EnabledTools)
		if err != nil {
			return AgentDTO{}, err
		}
		a.EnabledTools = tools
	}
	if req.KnowledgeBaseIDs != nil {
		kbIDs, err := validateKnowledgeBaseIDs(*req.KnowledgeBaseIDs)
		if err != nil {
			return AgentDTO{}, err
		}
		if err := s.checkKnowledgeAccess(ctx, userID, kbIDs); err != nil {
			return AgentDTO{}, err
		}
		a.KnowledgeBaseIDs = kbIDs
	}
	memToggled := false
	if req.MemoryEnabled != nil {
		// 记忆开关切换（两个方向都要推水位）：关闭时推，是让在途/已排队的
		// 抽取任务被幂等跳过；重新打开时推，是会话级开关的同一语义（语义
		// 22）——关闭期间说的话不补抽，否则关闭期间的消息会在重开后被领取
		// 抽取。关→开推水位也覆盖「关闭前就积压着没抽取」的存量：重开即视
		// 为从当下开始记。
		memToggled = a.MemoryEnabled != *req.MemoryEnabled
		a.MemoryEnabled = *req.MemoryEnabled
	}
	prevScope := memoryScopeOrDefault(a.MemoryScope)
	if req.MemoryScope != nil {
		scope, err := normalizeMemoryScope(*req.MemoryScope, false)
		if err != nil {
			return AgentDTO{}, err
		}
		a.MemoryScope = scope
	}
	if req.AllowSubagent != nil {
		a.AllowSubagent = *req.AllowSubagent
	}
	// 语气三态合并：tone 未出现沿用现值、null 改回「跟随」（空串），字符串
	// 值校验枚举；tone_custom 未出现沿用现值。合并后再统一过组合不变式
	//（tone 不是 custom 时描述归一空串；custom 而描述为空 422）。
	toneIn := DerefTone(a.Tone)
	if req.Tone.Set {
		if req.Tone.Null {
			toneIn = ""
		} else {
			toneIn = req.Tone.Value
		}
	}
	customIn := a.ToneCustom
	if req.ToneCustom != nil {
		customIn = *req.ToneCustom
	}
	tonePtr, toneCustom, err := normalizeToneInputs(toneIn, customIn)
	if err != nil {
		return AgentDTO{}, err
	}
	a.Tone = tonePtr
	a.ToneCustom = toneCustom
	if err := s.st.Save(ctx, a); err != nil {
		return AgentDTO{}, errs.ErrInternal.WithDetail("更新智能体失败: " + err.Error())
	}
	// 头像换了（含清空）：被换下的旧头像不再被本行引用，交给文件模块安排进
	// 保留期（尽力而为）。共用与否的核对在文件模块——旧头像若还被其他智能体
	// 或用户头像引用，安排过期会是空操作
	s.retireReplacedAvatar(ctx, userID, prevAvatar, a.AvatarFileID)
	if memToggled && s.memWM != nil {
		if _, err := s.memWM.PushMemoryWatermarksForAgent(ctx, a.ID); err != nil {
			// 开关本身已生效，推水位失败只记日志不回滚：抽取领取的排除集与
			// 抽取执行前的开关复核仍会拦住已排队的任务；失败的窗口比回滚
			// 半截状态更可控
			s.logger.Warn().Err(err).Str("agent_id", a.ID).
				Msg("记忆开关切换后推进抽取水位失败，已排队的抽取任务靠开关复核拦截")
		}
	}
	// isolated → global：把独立池的记忆迁到全局池，否则旧独立池从此没人
	// 读也没人写，变成孤儿。迁移经窄接口由记忆模块完成（agents 不写
	// memories 表），内容哈希在全局池已存在的条目由唯一约束跳过。global →
	// isolated 不迁移（全局池是共享的，别人的记忆不能搬进独立池）。迁移
	// 失败只记日志不回滚：范围切换已生效，残留由每日整理兜底清一遍。
	if prevScope == MemoryScopeIsolated && memoryScopeOrDefault(a.MemoryScope) == MemoryScopeGlobal && s.memMigrate != nil {
		if n, err := s.memMigrate.MigrateIsolatedPoolToGlobal(ctx, userID, a.ID); err != nil {
			s.logger.Warn().Err(err).Str("agent_id", a.ID).
				Msg("记忆范围切到全局后迁移独立池失败，等每日整理兜底")
		} else if n > 0 {
			s.logger.Info().Str("agent_id", a.ID).Int64("count", n).
				Msg("记忆范围切到全局，独立池记忆已迁入全局池")
		}
	}
	dto := toDTO(*a)
	dto.AvatarURL = s.avatarURLBestEffort(ctx, a.UserID, a.AvatarFileID)
	return dto, nil
}

// Delete 删除自建智能体。内置智能体不可删除；该用户有会话在用这个智能体时：
// 不带 force 返回 409（data 带 conversation_count）；force=true 时连同会话、
// 消息与反馈一起删除（与删除会话接口的清理范围一致，见会话模块的
// DeleteByAgent），但有会话正在生成回答时不强删，智能体保持不动并返回 409。
func (s *Service) Delete(ctx context.Context, userID, agentID string, force bool) error {
	if findBuiltin(agentID) != nil {
		return errBuiltinUndeletab
	}
	if !validUUID(agentID) {
		return errs.ErrNotFound.WithDetail("智能体不存在")
	}
	referenced := false
	if s.conv != nil {
		n, err := s.conv.CountConversations(ctx, userID, agentID)
		if err != nil {
			return errs.ErrInternal.WithDetail("统计智能体的会话数失败: " + err.Error())
		}
		if n > 0 {
			if !force {
				return errAgentConversationsInUse(n)
			}
			referenced = true
			// 先清会话再删智能体：即使中途失败，留下的也只是「智能体还在、
			// 会话已清」的可自愈中间态（重试即可完成），不会出现指向已删
			// 智能体的孤儿会话
			_, generating, err := s.conv.DeleteConversations(ctx, userID, agentID)
			if err != nil {
				return errs.ErrInternal.WithDetail("清理智能体的会话失败: " + err.Error())
			}
			if generating > 0 {
				// 正在生成的会话不强删：智能体保持不动，等生成结束后重试
				return errAgentConversationsGenerating(generating)
			}
		}
	}
	deleted, err := s.st.Delete(ctx, userID, agentID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除智能体失败: " + err.Error())
	}
	if !deleted {
		return errs.ErrNotFound.WithDetail("智能体不存在")
	}
	// 兜底：统计会话与删除智能体之间若有并发新建的会话（窗口极小；新建会话
	// 必须先查到智能体，智能体行删除后不可能再出现新的），补删一轮，
	// 保证不留半截状态
	if referenced && s.conv != nil {
		if n, err := s.conv.CountConversations(ctx, userID, agentID); err == nil && n > 0 {
			if _, gen, err := s.conv.DeleteConversations(ctx, userID, agentID); err != nil || gen > 0 {
				s.logger.Warn().Str("agent_id", agentID).
					Msg("删除智能体后仍有残留会话未清理完成")
			}
		}
	}
	// 技能包挂载清理（skills.go）：智能体行已删除，挂载行不会再被读到，
	// 尽力而为即可（失败只记警告）
	s.unmountAllSkills(ctx, agentID)
	return nil
}

// ---- 跨模块查询（供渠道/文件模块的引用检查，不暴露成 HTTP） ----

// CountByProvider 统计该用户模型配置引用某渠道的自建智能体数量
// （删除渠道前的引用检查用）。内置智能体的 provider_id 为空串、不落库，
// 不计入。
func (s *Service) CountByProvider(ctx context.Context, userID, providerID string) (int64, error) {
	return s.st.CountByProvider(ctx, userID, providerID)
}

// AvatarFileInUse 判断文件是否被该用户的自建智能体用作头像
// （文件模块删除前的引用检查用）。
func (s *Service) AvatarFileInUse(ctx context.Context, userID, fileID string) (bool, error) {
	return s.st.AvatarFileInUse(ctx, userID, fileID)
}

// Clone 复制一个智能体（含内置）为当前用户的私有副本：
// 新 ID、is_builtin=false、归属当前用户；名称缺省为「原名称 - 副本」。
// 克隆内置智能体时把模型配置落到该用户的默认对话渠道上。
func (s *Service) Clone(ctx context.Context, userID, agentID string, req CloneRequest) (AgentDTO, error) {
	src, err := s.Get(ctx, userID, agentID)
	if err != nil {
		return AgentDTO{}, err
	}

	mc := src.ModelConfig
	if src.IsBuiltin {
		// 内置的 provider_id 是空串（表示运行时取默认渠道），克隆成用户的
		// 普通智能体后要落成具体渠道：当前用户没有任何对话渠道时明确报错。
		ch, err := s.channels.ResolveDefault(ctx, userID, capabilityChat)
		if err != nil {
			if errs.From(err).HTTP == http.StatusNotFound {
				return AgentDTO{}, errNoChatChannel
			}
			return AgentDTO{}, err // 解密等内部错误原样透传（保持 500）
		}
		modelID := ch.FirstChatModelID()
		if modelID == "" {
			return AgentDTO{}, errNoChatChannel.WithDetail("默认渠道没有具备对话能力的模型")
		}
		mc = ModelConfig{ProviderID: ch.ID, ModelID: modelID, Temperature: src.ModelConfig.Temperature,
			TopP: src.ModelConfig.TopP, MaxOutputTokens: src.ModelConfig.MaxOutputTokens}
	}

	name := src.Name + cloneSuffix
	if req.Name != "" {
		n, err := normalizeName(req.Name)
		if err != nil {
			return AgentDTO{}, err
		}
		name = n
	}
	if over := utf8.RuneCountInString(name) - 64; over > 0 {
		// 后缀保留，截原名称的前段，保证克隆名不超契约上限
		base := trimRunes(src.Name, utf8.RuneCountInString(src.Name)-over)
		name = base + cloneSuffix
	}

	now := time.Now().UTC()
	// 头像文件跟着来源走，但克隆者可能不是原创建者（克隆他人的智能体）：
	// 头像文件不属于克隆者时不带过来，避免克隆体挂着无效头像
	avatar := src.AvatarFileID
	if avatar != nil && *avatar != "" {
		if err := s.validateAvatar(ctx, userID, *avatar); err != nil {
			avatar = nil
		}
	}
	// 主题色跟着头像走：头像带过来了就沿用来源的主题色（同一张图不重算）；
	// 来源还没有主题色（本功能上线前的存量行）时现算一次，别把空值传下去；
	// 头像没带过来（克隆他人智能体且文件不属于克隆者）就不带主题色。克隆
	// 内置智能体固定不带主题色——这是口径（主题色跟随头像，内置没有头像，
	// 预设里那个固定色是内置专属的展示值，不跟到克隆体上），用户给克隆体
	// 换头像后主题色自然出现
	var theme *string
	switch {
	case avatar == nil || *avatar == "":
		theme = nil
	case src.ThemeColor != nil && *src.ThemeColor != "":
		t := *src.ThemeColor
		theme = &t
	default:
		theme = s.computeThemeColorBestEffort(ctx, userID, *avatar)
	}
	// 知识库挂载按 Create/Update 的同一套校验复核可访问性：来源创建之后
	// 挂载的库可能已被删除或收回权限，克隆体不能带着不可访问的库，
	// 不可访问时与 Update 一样返回 422
	kbIDs, err := validateKnowledgeBaseIDs(src.KnowledgeBaseIDs)
	if err != nil {
		return AgentDTO{}, err
	}
	if err := s.checkKnowledgeAccess(ctx, userID, kbIDs); err != nil {
		return AgentDTO{}, err
	}
	// 语气跟着来源走（含内置智能体的「跟随 / 空」），换新底层数组避免克隆体
	// 与来源共享同一指针
	tone := DerefTone(src.Tone)
	tonePtr, toneCustom, err := normalizeToneInputs(tone, src.ToneCustom)
	if err != nil {
		return AgentDTO{}, err
	}
	a := Agent{
		UserID:             userID,
		Name:               name,
		Description:        src.Description,
		AvatarFileID:       avatar,
		SystemPrompt:       src.SystemPrompt,
		ModelConfig:        mc,
		Greeting:           src.Greeting,
		SuggestedQuestions: StringList(nonNilStrings(src.SuggestedQuestions)),
		EnabledTools:       StringList(nonNilStrings(src.EnabledTools)),
		KnowledgeBaseIDs:   kbIDs,
		MemoryEnabled:      src.MemoryEnabled,
		MemoryScope:        memoryScopeOrDefault(src.MemoryScope),
		AllowSubagent:      src.AllowSubagent,
		Tone:               tonePtr,
		ToneCustom:         toneCustom,
		ThemeColor:         theme,
		IsBuiltin:          false,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := s.st.Create(ctx, &a); err != nil {
		return AgentDTO{}, errs.ErrInternal.WithDetail("写入克隆智能体失败: " + err.Error())
	}
	dto := toDTO(a)
	dto.AvatarURL = s.avatarURLBestEffort(ctx, a.UserID, a.AvatarFileID)
	return dto, nil
}

// ---- 导出与导入（规划书 M2A-C6）----

// Export 生成智能体导出文档：覆盖全部用户可编辑内容；knowledge_base_names
// 是尽力而为的提示信息（知识库能力接口未接线或解析失败时为空数组）。
func (s *Service) Export(ctx context.Context, userID, agentID string) (*AgentExportDocument, error) {
	a, err := s.Get(ctx, userID, agentID)
	if err != nil {
		return nil, err
	}
	temp := a.ModelConfig.Temperature
	topP := a.ModelConfig.TopP
	maxTok := a.ModelConfig.MaxOutputTokens
	sysPrompt := a.SystemPrompt
	mem := a.MemoryEnabled
	sub := a.AllowSubagent
	// 语气按「跟随 = 不出现在文档里」导出：落库不变式保证非 custom 时
	// tone_custom 恒为空串，omitempty 后文档形状即「跟随 / 空」。
	tone := DerefTone(a.Tone)
	return &AgentExportDocument{
		Format:     ExportFormat,
		Version:    ExportVersion,
		ExportedAt: ExportTime{Time: time.Now().UTC()},
		Agent: AgentExportData{
			Name:               a.Name,
			Description:        a.Description,
			SystemPrompt:       &sysPrompt,
			Greeting:           a.Greeting,
			SuggestedQuestions: nonNilStrings(a.SuggestedQuestions),
			Variables:          ParseVariables(a.SystemPrompt),
			ModelConfig: ExportModelConfig{
				ModelID:         a.ModelConfig.ModelID,
				Temperature:     &temp,
				TopP:            &topP,
				MaxOutputTokens: &maxTok,
			},
			EnabledTools:       nonNilStrings(a.EnabledTools),
			KnowledgeBaseNames: s.knowledgeBaseNames(ctx, a.ID, a.UserID, a.KnowledgeBaseIDs),
			MemoryEnabled:      &mem,
			MemoryScope:        memoryScopeOrDefault(a.MemoryScope),
			AllowSubagent:      &sub,
			Tone:               tone,
			ToneCustom:         a.ToneCustom,
		},
	}, nil
}

// knowledgeBaseNames 取被挂载知识库的当前名称。能力接口未注入（未接线）
// 或解析失败时返回空数组：名称只是导出文档里的提示信息，不因它让导出失败。
// 查到 0 个名称（例如知识库已被删除）不算失败，不打告警——那只是文档里
// 少一行提示；只有接口本身报错才值得留排查线索。
func (s *Service) knowledgeBaseNames(ctx context.Context, agentID, ownerUserID string, ids StringList) []string {
	if s.knowledge == nil || len(ids) == 0 {
		return []string{}
	}
	names, err := s.knowledge.Names(ctx, ownerUserID, ids)
	if err != nil {
		s.logger.Warn().Err(err).Str("agent_id", agentID).Str("user_id", ownerUserID).
			Msg("导出智能体时解析知识库名称失败，按空数组导出")
		return []string{}
	}
	if len(names) == 0 {
		return []string{}
	}
	return names
}

// Import 把导出文档落地成一个全新的自定义智能体：即使文档来自内置智能体，
// 导入后也是普通自建智能体。不恢复头像、渠道与知识库挂载（模型设置里渠道
// 留空表示用户的默认对话渠道，与新建智能体不传 model_config 的默认行为
// 一致）；format 或 version 不匹配、exported_at 缺失或不是合法时间、
// agent.system_prompt 缺失都返回 422（11411）并指出字段名；两个能力开关
// 缺省时与创建接口同一口径（memory_enabled=true、allow_subagent=false），
// 名称、描述、提示词占位符与工具清单按创建智能体的同一套校验处理。
func (s *Service) Import(ctx context.Context, userID string, doc *AgentExportDocument) (AgentDTO, error) {
	if doc.Format != ExportFormat {
		return AgentDTO{}, errExportDocInvalid.
			WithUserMsg(`导入文档的 format 不匹配，需要 "agentmate.agent"`).
			WithDetail("format=" + doc.Format)
	}
	if doc.Version != ExportVersion {
		return AgentDTO{}, errExportDocInvalid.
			WithUserMsg("导入文档的 version 不匹配，需要 1").
			WithDetail(fmt.Sprintf("version=%d", doc.Version))
	}
	if doc.ExportedAt.IsZero() || doc.ExportedAt.invalid {
		return AgentDTO{}, errExportDocInvalid.
			WithUserMsg("导入文档的 exported_at 缺失或不是合法时间").
			WithDetail("exported_at 缺失或不是合法时间")
	}
	src := doc.Agent
	if src.SystemPrompt == nil {
		return AgentDTO{}, errExportDocInvalid.
			WithUserMsg("导入文档缺少 agent.system_prompt").
			WithDetail("agent.system_prompt 缺失")
	}
	mc := DefaultModelConfig()
	mc.ProviderID = "" // 渠道留空，运行时取用户的默认对话渠道
	mc.ModelID = src.ModelConfig.ModelID
	if src.ModelConfig.Temperature != nil {
		mc.Temperature = *src.ModelConfig.Temperature
	}
	if src.ModelConfig.TopP != nil {
		mc.TopP = *src.ModelConfig.TopP
	}
	if src.ModelConfig.MaxOutputTokens != nil {
		mc.MaxOutputTokens = *src.ModelConfig.MaxOutputTokens
	}
	req := CreateRequest{
		Name:               src.Name,
		Description:        src.Description,
		SystemPrompt:       *src.SystemPrompt,
		Greeting:           src.Greeting,
		SuggestedQuestions: src.SuggestedQuestions,
		EnabledTools:       src.EnabledTools,
		MemoryEnabled:      src.MemoryEnabled,
		MemoryScope:        src.MemoryScope,
		AllowSubagent:      src.AllowSubagent,
		ToneCustom:         src.ToneCustom,
		// knowledge_base_ids 不带：文档里只有名称提示，导入不恢复挂载
	}
	// 语气：旧文档没有 tone（空串）按「跟随」导入；有值时按创建的同一套
	// 枚举与组合校验处理（createValidated 内完成）。
	if src.Tone != "" {
		t := src.Tone
		req.Tone = &t
	}
	return s.createValidated(ctx, userID, req, mc)
}

// ---- 内部工具 ----

// updateHasAnyField 判断修改请求是否至少出现一个字段（契约 minProperties: 1）。
func updateHasAnyField(req UpdateRequest) bool {
	return req.Name != nil || req.Description != nil || req.AvatarFileID.Set ||
		req.SystemPrompt != nil || req.ModelConfig != nil || req.Greeting != nil ||
		req.SuggestedQuestions != nil || req.EnabledTools != nil ||
		req.KnowledgeBaseIDs != nil || req.MemoryEnabled != nil ||
		req.MemoryScope != nil || req.AllowSubagent != nil ||
		req.Tone.Set || req.ToneCustom != nil
}

// normalizeMemoryScope 校验记忆范围：新建/导入时允许空串并兜底为 global，
// 修改时显式传入了该字段则必须为 global 或 isolated。
func normalizeMemoryScope(scope string, allowEmpty bool) (string, error) {
	if scope == "" && allowEmpty {
		return MemoryScopeGlobal, nil
	}
	if scope == MemoryScopeGlobal || scope == MemoryScopeIsolated {
		return scope, nil
	}
	return "", errInvalidAgent.WithUserMsg("memory_scope 只允许 global 或 isolated").
		WithDetail("memory_scope 取值不合法: " + scope)
}

// DerefTone 把语气指针换算成空串语义：nil（跟随用户偏好）→ 空串。
// 跨模块消费方（对话模块的画像网关）也用这个换算，空串即「跟随」。
func DerefTone(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// normalizeToneInputs 校验并归一「语气 + 自定义描述」的输入组合，返回
// 落库值（tone 为 NULL 用 nil 表示）。toneIn 允许空串（跟随用户偏好）或
// 枚举值；customIn 过不可见字符清洗、trim 与限长校验后按组合不变式归一
// （tone=custom 而清洗后为空 → 422）。创建、修改、克隆共用同一入口，
// 保证任何写路径落库前都满足不变式。
func normalizeToneInputs(toneIn, customIn string) (*string, string, error) {
	if toneIn != "" && !isKnownTone(toneIn) {
		return nil, "", errInvalidAgent.WithUserMsg(
			"tone 只允许 auto、warm、professional、concise、playful、gentle、custom 或留空跟随用户设置").
			WithDetail("tone 取值不合法: " + toneIn)
	}
	custom, err := normalizeToneCustom(customIn)
	if err != nil {
		return nil, "", err
	}
	return applyToneInvariant(toneIn, custom)
}

// validateModelConfig 校验请求里的模型配置并换算成落库值：
// provider_id 必须是当前用户自己的、启用的、具备对话能力的渠道（经渠道模块
// 的 Resolve，顺带完成归属校验），model_id 必须在该渠道的模型列表里；
// 三个采样参数可省略，缺省取契约默认值。
func (s *Service) validateModelConfig(ctx context.Context, userID string, in *modelConfigIn) (ModelConfig, error) {
	if in.ProviderID == "" || in.ModelID == "" {
		return ModelConfig{}, errInvalidAgent.WithUserMsg("provider_id 与 model_id 必填").WithDetail("provider_id 与 model_id 必填")
	}
	mc := ModelConfig{
		ProviderID:      in.ProviderID,
		ModelID:         in.ModelID,
		Temperature:     0.7,
		TopP:            1,
		MaxOutputTokens: 4096,
	}
	if in.Temperature != nil {
		mc.Temperature = *in.Temperature
	}
	if in.TopP != nil {
		mc.TopP = *in.TopP
	}
	if in.MaxOutputTokens != nil {
		mc.MaxOutputTokens = *in.MaxOutputTokens
	}

	ch, err := s.channels.Resolve(ctx, userID, in.ProviderID)
	if err != nil {
		// 渠道不存在或不属于该用户：契约要求 422，细节只进日志
		return ModelConfig{}, errChannelInvalid.WithDetail("渠道不可用: " + errs.From(err).Error())
	}
	if !ch.HasCapability(capabilityChat) {
		return ModelConfig{}, errChannelInvalid.WithUserMsg("所选渠道不具备对话能力").WithDetail("渠道不具备对话能力")
	}
	if !ch.HasModel(in.ModelID) {
		return ModelConfig{}, errChannelInvalid.WithUserMsg("所选模型不在渠道的模型列表中").WithDetail("模型不在渠道的模型列表中")
	}
	return mc, nil
}

// validateAvatar 校验头像文件：必须是当前用户自己的、用途为 avatar 的文件，
// 否则一律 422（不区分不存在与不属于，避免拿文件 ID 探测他人文件）。
func (s *Service) validateAvatar(ctx context.Context, userID, fileID string) error {
	if s.files == nil {
		// 未装配文件网关（部分单测）：跳过校验，头像保持原样
		return nil
	}
	fi, err := s.files.Get(ctx, userID, fileID)
	if err != nil {
		return errAvatarInvalid.WithDetail("查询头像文件失败: " + errs.From(err).Error())
	}
	if fi == nil {
		return errAvatarInvalid.WithDetail("头像文件不存在或不属于当前用户")
	}
	if fi.Purpose != FilePurposeAvatar {
		return errAvatarInvalid.WithDetail("文件用途是 " + fi.Purpose + "，不是 avatar")
	}
	return nil
}

// FilePurposeAvatar 是头像用途的文件标签（与文件模块的用途取值一致）。
const FilePurposeAvatar = "avatar"

// avatarURLBestEffort 为头像生成预签名展示地址，有效期沿用文件模块按用途的
// 默认做法。失败只记日志并返回 nil：地址是展示增强信息，不因签名失败拖垮
// 列表与详情；客户端重新拉取即可拿到新地址。
func (s *Service) avatarURLBestEffort(ctx context.Context, ownerUserID string, fileID *string) *string {
	if s.files == nil || fileID == nil || *fileID == "" {
		return nil
	}
	u, err := s.files.Presign(ctx, ownerUserID, *fileID, 0)
	if err != nil || u == "" {
		s.logger.Warn().Err(err).Str("file_id", *fileID).Msg("头像预签名地址生成失败，按无头像返回")
		return nil
	}
	return &u
}

// normalizeName 去掉首尾空白并校验长度（1..64 字），空名称返回 422。
func normalizeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errInvalidAgent.WithUserMsg("name 不能为空").WithDetail("名称不能为空")
	}
	if utf8.RuneCountInString(name) > 64 {
		return "", errInvalidAgent.WithUserMsg("name 超过 64 字").WithDetail("名称超过 64 字")
	}
	return name, nil
}

// validateTools 校验并规范化启用的工具清单，返回以规范形式重建的清单。
// 内置工具名必须在 KnownTools 里；custom:<工具ID> 引用要求 ID 是合法 UUID
// 且工具存在、属于当前用户（经 ToolAccess 窄接口校验，未注入时明确 422，
// 不把「未接线」当作通过）；mcp:<服务器ID>:<工具名> 引用要求服务器 ID 是
// 合法 UUID、服务器属于当前用户且工具名在该服务器已发现的清单里（经
// McpToolAccess 窄接口校验，未注入时与自定义工具同一口径 422「尚未就绪」）；
// 其余一律 422/11405。
//
// 引用必须以 uuid.UUID.String() 的规范形式（小写、连字符、无花括号）重建
// 后落库——uuid.Parse 放行大写、花括号、无连字符、urn:uuid: 四种写法，
// 不规范化的话：urn:uuid: 写法会被数据库拒收；其余写法与删除工具时按
// 规范形式的引用比对不上，409 保护与级联取消启用都会统计为 0，留下
// 悬空引用。清单去重（保持首次出现的顺序）：同一引用写两遍不该被当成
// 两个启用项，重复项还会让对话运行时装配出两个同名工具。
// 与 validateKnowledgeBaseIDs 是同一套做法。
func (s *Service) validateTools(ctx context.Context, userID string, tools []string) (StringList, error) {
	out := make([]string, 0, len(tools))
	seen := make(map[string]struct{}, len(tools))
	add := func(t string) {
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	for _, t := range tools {
		if strings.HasPrefix(t, toolRefPrefix) {
			id := strings.TrimPrefix(t, toolRefPrefix)
			u, err := uuid.Parse(id)
			if err != nil {
				return nil, errUnknownTool.WithDetail("自定义工具引用格式不正确，应为 custom:<工具ID>: " + t)
			}
			if s.tools == nil {
				return nil, errToolUnavailable.WithDetail("ToolAccess 能力接口未注入")
			}
			canonical := toolRefPrefix + u.String()
			ok, err := s.tools.CanUse(ctx, userID, u.String())
			if err != nil {
				return nil, errs.ErrInternal.WithDetail("校验自定义工具失败: " + errs.From(err).Detail())
			}
			if !ok {
				return nil, errUnknownTool.WithDetail("自定义工具不存在或不属于当前用户: " + t)
			}
			add(canonical)
			continue
		}
		if strings.HasPrefix(t, mcpRefPrefix) {
			serverID, toolName, ok := strings.Cut(strings.TrimPrefix(t, mcpRefPrefix), ":")
			if !ok || serverID == "" || toolName == "" {
				return nil, errUnknownTool.WithDetail("MCP 工具引用格式不正确，应为 mcp:<服务器ID>:<工具名>: " + t)
			}
			u, err := uuid.Parse(serverID)
			if err != nil {
				return nil, errUnknownTool.WithDetail("MCP 工具引用格式不正确，服务器 ID 必须是 UUID: " + t)
			}
			if s.mcpTools == nil {
				return nil, errToolUnavailable.WithUserMsg("MCP 工具功能尚未就绪，暂时不能引用 MCP 工具").
					WithDetail("McpToolAccess 能力接口未注入")
			}
			canonical := mcpRefPrefix + u.String() + ":" + toolName
			ok, err = s.mcpTools.CanUseTool(ctx, userID, u.String(), toolName)
			if err != nil {
				return nil, errs.ErrInternal.WithDetail("校验 MCP 工具引用失败: " + errs.From(err).Detail())
			}
			if !ok {
				return nil, errUnknownTool.WithDetail("MCP 服务器不存在或不属于当前用户，或工具不在已发现的清单里: " + t)
			}
			add(canonical)
			continue
		}
		found := false
		for _, k := range KnownTools {
			if t == k {
				found = true
				break
			}
		}
		if !found {
			return nil, errUnknownTool.WithDetail("未知工具 " + t)
		}
		add(t)
	}
	return StringList(out), nil
}

// validateKnowledgeBaseIDs 校验并规范化挂载的知识库 ID：每一项必须是合法
// UUID（uuid.Parse 还放行大写、花括号、urn 前缀、无连字符等写法，这里统一
// 换成小写连字符的规范形式，避免同一个库的两种写法被当成两个、重复占挂载
// 名额）、去重（保持首次出现的顺序）、去重后最多 20 个，否则 422 并指出
// knowledge_base_ids 字段。
func validateKnowledgeBaseIDs(ids []string) (StringList, error) {
	if len(ids) == 0 {
		return StringList{}, nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		u, err := uuid.Parse(id)
		if err != nil {
			return nil, errInvalidAgent.WithUserMsg("knowledge_base_ids 里含不合法的知识库 ID").
				WithDetail("knowledge_base_ids 里有不是 UUID 的值")
		}
		id = u.String()
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) > maxKnowledgeBaseIDs {
		return nil, errInvalidAgent.WithUserMsg("knowledge_base_ids 最多挂载 20 个知识库").
			WithDetail(fmt.Sprintf("knowledge_base_ids 去重后 %d 个，超过上限 %d", len(out), maxKnowledgeBaseIDs))
	}
	return StringList(out), nil
}

// checkKnowledgeAccess 校验挂载的知识库对当前用户可用。知识库能力接口未
// 注入（模块未接线）时，非空列表直接 422「知识库功能尚未就绪」；接线后
// 优先走批量校验（实现方可一次查询，挂载上限 20 时省去逐个往返），
// 只实现单查的走逐个校验，不可访问的一律 422（不区分不存在与无权限）。
func (s *Service) checkKnowledgeAccess(ctx context.Context, userID string, ids StringList) error {
	if len(ids) == 0 {
		return nil
	}
	if s.knowledge == nil {
		return errKnowledgeUnavailable.WithDetail("KnowledgeAccess 能力接口未注入")
	}
	if batch, batchable := s.knowledge.(KnowledgeAccessBatch); batchable {
		all, err := batch.CanAccessAll(ctx, userID, ids)
		if err != nil {
			return errs.ErrInternal.WithDetail("校验知识库访问权限失败: " + err.Error())
		}
		if !all {
			return errKnowledgeInaccessible
		}
		return nil
	}
	for _, id := range ids {
		ok, err := s.knowledge.CanAccess(ctx, userID, id)
		if err != nil {
			return errs.ErrInternal.WithDetail("校验知识库访问权限失败: " + err.Error())
		}
		if !ok {
			return errKnowledgeInaccessible
		}
	}
	return nil
}

// boolOrDefault 读取可省略的布尔字段：未出现时取默认值。
func boolOrDefault(p *bool, def bool) bool {
	if p != nil {
		return *p
	}
	return def
}

// validUUID 判断字符串是不是合法 UUID（表列是 uuid 类型，非法值查库会报 500）。
func validUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

// trimRunes 按字数截取字符串前缀（克隆名的超长截断用）。
func trimRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}
