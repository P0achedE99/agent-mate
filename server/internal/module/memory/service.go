package memory

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// sourceSnippetMaxRunes 是溯源接口返回的原文片段长度上限。
const sourceSnippetMaxRunes = 200

// KVStore 是本模块向基础设施声明的窄接口：整理游标的读写（P2-4）。
// 可为 nil：没有它时整理每轮从头扫，正确性不受影响，只是没有续跑。
type KVStore interface {
	// Get 返回键的值；键不存在或出错返回空串（调用方按无游标处理）。
	Get(ctx context.Context, key string) string
	// Set 写入键值并设置存活时间；失败返回错误。
	Set(ctx context.Context, key, val string, ttl time.Duration) error
	// Del 删除键；失败返回错误。
	Del(ctx context.Context, key string) error
}

// Service 是长期记忆的业务逻辑。
type Service struct {
	st     store
	chat   ChatGateway  // 可为 nil：仅管理接口可用（抽取与整理依赖对话模块）
	models ModelGateway // 可为 nil：召回返回不可用，抽取只做精确去重
	agents AgentGateway // 可为 nil：智能体范围按全局池处理（装配层通过 SetAgentGateway 注入）
	mq     MQPublisher  // 可为 nil：领取任务只记录日志（仅 Worker 需要）
	kv     KVStore      // 可为 nil：整理游标没有续跑（仅 Worker 需要）
	logger zerolog.Logger
	now    func() time.Time // 时间源，测试注入
}

// NewService 构造服务。chat/models/mq/kv 允许为 nil：接口服务只需要管理
// 接口，Worker 需要全部依赖；依赖缺失时对应能力返回明确错误而不是 panic。
func NewService(st store, chat ChatGateway, models ModelGateway, mq MQPublisher, kv KVStore, logger zerolog.Logger) *Service {
	return &Service{
		st:     st,
		chat:   chat,
		models: models,
		mq:     mq,
		kv:     kv,
		logger: logger.With().Str("module", "memory").Logger(),
		now:    time.Now,
	}
}

// SetAgentGateway 注入智能体范围查询与归属校验窄接口（装配层在构造后调用）。
func (s *Service) SetAgentGateway(g AgentGateway) { s.agents = g }

// MigrateIsolatedPoolToGlobal 把某智能体独立池的记忆并入该用户的全局池
// （智能体从 isolated 切到 global 时由 agents 模块经窄接口调用）：内容哈希
// 在全局池已存在的合并提及统计后删独立池那条（全局版本优先），其余原地
// 并入并清空独立池，返回迁入条数。不校验智能体归属（调用方已校验），
// 非法 ID 原样返回 0。
func (s *Service) MigrateIsolatedPoolToGlobal(ctx context.Context, userID, agentID string) (int64, error) {
	if !validUUID(agentID) {
		return 0, nil
	}
	return s.st.MigratePoolToGlobal(ctx, userID, agentID)
}

// resolvePoolForAgent 按会话智能体的记忆范围解析目标池（召回与抽取用）：
// global、内置、已删除、非法 ID 或网关未接线一律回落全局池（nil）；
// 仅自建且 memory_scope=isolated 返回该智能体的独立池指针。
func (s *Service) resolvePoolForAgent(ctx context.Context, userID, agentID string) (*string, error) {
	if agentID == "" || s.agents == nil || !validUUID(agentID) {
		return nil, nil
	}
	info, err := s.agents.GetAgent(ctx, userID, agentID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询智能体记忆范围失败: " + err.Error())
	}
	if info == nil || info.IsBuiltin || info.MemoryScope != MemoryScopeIsolated {
		return nil, nil
	}
	id := info.ID
	return &id, nil
}

// resolveExplicitPool 解析显式记住/忘掉请求指定的智能体池：
// 未指定 agentID 走全局池；指定了但不存在或不属于当前用户返回 404；
// 内置或 global 智能体走全局池；自建 isolated 智能体走其独立池。
func (s *Service) resolveExplicitPool(ctx context.Context, userID, agentID string) (*string, error) {
	if agentID == "" {
		return nil, nil
	}
	if !validUUID(agentID) {
		return nil, errAgentNotFound
	}
	if s.agents == nil {
		return nil, errs.ErrInternal.WithDetail("智能体模块网关未接线")
	}
	info, err := s.agents.GetAgent(ctx, userID, agentID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询智能体失败: " + err.Error())
	}
	if info == nil {
		return nil, errAgentNotFound
	}
	if info.IsBuiltin || info.MemoryScope != MemoryScopeIsolated {
		return nil, nil
	}
	id := info.ID
	return &id, nil
}

// requireOwnedCustomAgent 校验 agentID 必须是当前用户自己的自建智能体（管理列表与手动新增用）。
// 内置智能体、不存在、已删除或属于他人都返回 404。
func (s *Service) requireOwnedCustomAgent(ctx context.Context, userID, agentID string) (*AgentMemoryInfo, error) {
	if !validUUID(agentID) {
		return nil, errAgentNotFound
	}
	if s.agents == nil {
		return nil, errs.ErrInternal.WithDetail("智能体模块网关未接线")
	}
	info, err := s.agents.GetAgent(ctx, userID, agentID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询智能体失败: " + err.Error())
	}
	if info == nil || info.IsBuiltin {
		return nil, errAgentNotFound
	}
	return info, nil
}

// ---- 管理接口的业务逻辑 ----

// List 分页返回当前用户的记忆列表。不带 agent_id 只返回全局池；带 agent_id
// 只返回该智能体独立池里的记忆（必须是本人的自建智能体，否则 404）。
func (s *Service) List(ctx context.Context, userID string, f ListFilter, page, pageSize int) ([]MemoryDTO, int64, error) {
	if f.Status == "" {
		f.Status = StatusActive
	}
	if !isValidStatus(f.Status) {
		return nil, 0, errInvalidMemory.WithUserMsg("status 只允许 active、archived、disabled").WithDetail("status 只允许 active、archived、disabled")
	}
	if f.Type != "" && !isValidType(f.Type) {
		return nil, 0, errInvalidMemory.WithUserMsg("type 只允许 profile、preference、ongoing、event").WithDetail("type 只允许 profile、preference、ongoing、event")
	}
	if f.AgentID != nil && *f.AgentID != "" {
		info, err := s.requireOwnedCustomAgent(ctx, userID, *f.AgentID)
		if err != nil {
			return nil, 0, err
		}
		id := info.ID
		f.AgentID = &id
	} else {
		f.AgentID = nil
	}
	if f.Q != "" {
		f.Q = escapeLike(strings.TrimSpace(f.Q))
	}
	rows, total, err := s.st.List(ctx, userID, f, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询记忆列表失败: " + err.Error())
	}
	out := make([]MemoryDTO, 0, len(rows))
	for _, m := range rows {
		out = append(out, toDTO(m))
	}
	return out, total, nil
}

// Create 手动新增一条记忆。手动新增视为明确要求保存：explicit 为真、
// 置顶、标记手动编辑过（不被模型覆盖与自动归档删除）。内容经统一的
// 净化入口（折叠、截断、硬拦截、指令形检查）后才落库（P1-A3/A5）。
// 携带 agent_id 时只能往本人自建且 memory_scope=isolated 的智能体独立池写入。
func (s *Service) Create(ctx context.Context, userID string, req CreateMemoryRequest) (MemoryDTO, error) {
	if !isValidType(req.Type) {
		return MemoryDTO{}, errInvalidMemory.WithUserMsg("type 只允许 profile、preference、ongoing、event").WithDetail("type 只允许 profile、preference、ongoing、event")
	}
	var poolAgentID *string
	if req.AgentID != nil && *req.AgentID != "" {
		info, err := s.requireOwnedCustomAgent(ctx, userID, *req.AgentID)
		if err != nil {
			return MemoryDTO{}, err
		}
		if info.MemoryScope != MemoryScopeIsolated {
			return MemoryDTO{}, errAgentMemoryNotIsolated
		}
		id := info.ID
		poolAgentID = &id
	}
	return s.createExplicitMemory(ctx, userID, poolAgentID, req.Type, req.Content)
}

// createExplicitMemory 是手动新增（Create）与显式记住（RememberExplicit）共用的
// 写入路径：净化、硬拦截、指令形检查、按「用户 + 池」查重复活或新建并尽力补向量。
func (s *Service) createExplicitMemory(ctx context.Context, userID string, poolAgentID *string, memType, rawContent string) (MemoryDTO, error) {
	content, rule, rejected := sanitizeContent(rawContent)
	if rejected {
		return MemoryDTO{}, s.rejectReason(userID, rule)
	}
	sensitive := AssessSensitive(content)
	hash := ContentHash(content)

	// (user_id, agent_id, content_hash) 唯一约束：同池同内容已存在时复活原记录
	// 而不是插入新行——对用户来说行为等价于「保存成功」，且不破坏唯一约束。
	now := s.now().UTC()
	revive := func(old Memory) (MemoryDTO, error) {
		old.Content = content
		old.Type = memType // 复活时采用本次请求里的类型
		old.Status = StatusActive
		old.ArchivedAt = nil // 复活要清掉归档时间
		old.Pinned = true
		old.MentionCount++
		old.Sensitive = old.Sensitive || sensitive
		old.Explicit = true
		old.ManuallyEdited = true
		old.UpdatedAt = now
		if err := s.st.Save(ctx, &old); err != nil {
			return MemoryDTO{}, errs.ErrInternal.WithDetail("更新重复记忆失败: " + err.Error())
		}
		return toDTO(old), nil
	}
	existing, err := s.st.FindByHashes(ctx, userID, poolAgentID, []string{hash})
	if err != nil {
		return MemoryDTO{}, errs.ErrInternal.WithDetail("查重失败: " + err.Error())
	}
	if old, ok := existing[hash]; ok {
		return revive(old)
	}

	m := Memory{
		ID:             idgen.NewID(),
		UserID:         userID,
		AgentID:        cloneStrPtr(poolAgentID),
		Type:           memType,
		Content:        content,
		ContentHash:    hash,
		Importance:     baseImportance(memType, true, 1),
		Confidence:     1,
		MentionCount:   1,
		Sensitive:      sensitive,
		Explicit:       true,
		Pinned:         true,
		ManuallyEdited: true,
		Status:         StatusActive,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	// 向量尽力而为：手动保存失败不阻塞主流程，缺失的向量由每日整理回填
	if s.models != nil {
		s.embedBestEffort(ctx, userID, &m)
	}
	if err := s.st.Create(ctx, &m); err != nil {
		// 并发下撞唯一约束（P2-B1）：重查一次走复活，而不是对外报错
		if again, ferr := s.st.FindByHashes(ctx, userID, poolAgentID, []string{hash}); ferr == nil {
			if old, ok := again[hash]; ok {
				return revive(old)
			}
		}
		return MemoryDTO{}, errs.ErrInternal.WithDetail("写入记忆失败: " + err.Error())
	}
	return toDTO(m), nil
}

// rejectReason 把净化命中的规则转成对外的业务错误：硬拦截与指令形各给
// 指明原因的中文说明（P3），日志只记规则名。
func (s *Service) rejectReason(userID, rule string) error {
	s.logReject(userID, rule)
	switch rule {
	case "empty_content":
		return errInvalidMemory.WithUserMsg("content 不能为空").WithDetail("content 为空")
	case "instruction_like":
		return errInstructionLike.WithDetail("正文像指令或提示词片段")
	default:
		return errInvalidMemory.WithUserMsg("内容包含不应保存的敏感信息（密码、证件号或银行卡号）").WithDetail("命中硬拦截规则 " + rule)
	}
}

// logReject 记一条拦截审计日志：只有用户 ID、规则名与条数，绝不记正文
// （patterns.go 的注释承诺过审计；此前是空函数，P3）。手动新增与手动
// 修改每次命中一条，条数恒为 1。
func (s *Service) logReject(userID, rule string) {
	s.logger.Info().Str("user_id", userID).Str("rule", rule).Int("count", 1).
		Msg("记忆内容命中拦截规则，已拒绝保存（不记录正文）")
}

// Update 修改一条记忆。改正文要重算哈希与向量；向量渠道不可用时仅保留
// 精确去重能力（embedding 保持原值或置空）。
func (s *Service) Update(ctx context.Context, userID, id string, req UpdateMemoryRequest) (MemoryDTO, error) {
	if req.Content == nil && req.Type == nil && req.Pinned == nil && req.Status == nil {
		return MemoryDTO{}, errInvalidMemory.WithDetail("至少要提供一个修改字段")
	}
	if req.Status != nil && !isValidStatus(*req.Status) {
		return MemoryDTO{}, errInvalidMemory.WithDetail("status 只允许 active、disabled、archived")
	}
	if req.Type != nil && !isValidType(*req.Type) {
		return MemoryDTO{}, errInvalidMemory.WithUserMsg("type 只允许 profile、preference、ongoing、event").WithDetail("type 只允许 profile、preference、ongoing、event")
	}
	m, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return MemoryDTO{}, errs.ErrInternal.WithDetail("查询记忆失败: " + err.Error())
	}
	if m == nil {
		return MemoryDTO{}, errMemoryNotFound
	}
	now := s.now().UTC()
	if req.Content != nil {
		content, rule, rejected := sanitizeContent(*req.Content)
		if rejected {
			return MemoryDTO{}, s.rejectReason(userID, rule)
		}
		// 换成与同池另一条现存记忆完全相同的内容会撞唯一约束，直接拒绝
		hash := ContentHash(content)
		if hash != m.ContentHash {
			existing, err := s.st.FindByHashes(ctx, userID, m.AgentID, []string{hash})
			if err != nil {
				return MemoryDTO{}, errs.ErrInternal.WithDetail("查重失败: " + err.Error())
			}
			if _, ok := existing[hash]; ok {
				return MemoryDTO{}, errInvalidMemory.WithUserMsg("已存在内容相同的记忆，请直接修改那一条").WithDetail("content 与已有记忆哈希相同")
			}
		}
		m.Content = content
		m.ContentHash = hash
		m.ManuallyEdited = true
		// 正文变了，向量必须跟着重算，否则语义检索还会检索到旧语义
		m.Embedding = nil
		m.EmbeddingModel = ""
		if s.models != nil {
			s.embedBestEffort(ctx, userID, m)
		}
	}
	if req.Type != nil {
		m.Type = *req.Type
	}
	if req.Pinned != nil {
		m.Pinned = *req.Pinned
	}
	if req.Status != nil {
		if err := applyStatus(m, *req.Status, now); err != nil {
			return MemoryDTO{}, err
		}
	}
	m.ManuallyEdited = true
	m.UpdatedAt = now
	if err := s.st.Save(ctx, m); err != nil {
		if errors.Is(err, errRowGone) {
			return MemoryDTO{}, errMemoryNotFound // 并发删除：对外就是 404
		}
		return MemoryDTO{}, errs.ErrInternal.WithDetail("更新记忆失败: " + err.Error())
	}
	return toDTO(*m), nil
}

// applyStatus 按请求设置状态并维护归档时间。
func applyStatus(m *Memory, status string, now time.Time) error {
	if !isValidStatus(status) {
		return errInvalidMemory.WithDetail("status 只允许 active、disabled、archived")
	}
	m.Status = status
	switch status {
	case StatusArchived:
		if m.ArchivedAt == nil {
			t := now
			m.ArchivedAt = &t
		}
	case StatusActive:
		m.ArchivedAt = nil
	}
	return nil
}

// Delete 删除一条记忆。读写别人的记忆一律 404。
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	deleted, err := s.st.Delete(ctx, userID, id)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除记忆失败: " + err.Error())
	}
	if !deleted {
		return errMemoryNotFound
	}
	return nil
}

// Clear 清空当前用户全部记忆，返回删除条数。
func (s *Service) Clear(ctx context.Context, userID string) (int64, error) {
	n, err := s.st.Clear(ctx, userID)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("清空记忆失败: " + err.Error())
	}
	return n, nil
}

// Export 导出全部记忆池（全局池与各智能体独立池）中生效中的记忆，每条带 agent_id 与 scope。
func (s *Service) Export(ctx context.Context, userID string) ([]MemoryDTO, error) {
	rows, err := s.st.ListActive(ctx, userID, allPools(), 10000)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("导出记忆失败: " + err.Error())
	}
	out := make([]MemoryDTO, 0, len(rows))
	for _, m := range rows {
		out = append(out, toDTO(m))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

// Source 查一条记忆的来源对话与依据片段。会话已删除时标题为空且
// conversation_deleted 为真。依据片段按 source_message_id 从对话模块
// 现取（记忆表没有单独的依据列，原文以消息为准）。
func (s *Service) Source(ctx context.Context, userID, id string) (MemorySourceDTO, error) {
	m, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return MemorySourceDTO{}, errs.ErrInternal.WithDetail("查询记忆失败: " + err.Error())
	}
	if m == nil {
		return MemorySourceDTO{}, errMemoryNotFound
	}
	out := MemorySourceDTO{Snippet: ""}
	if m.SourceConversationID != nil {
		out.ConversationID = *m.SourceConversationID
		out.ConversationDeleted = true // 默认已删除，查到会话再改回
		if s.chat != nil {
			conv, err := s.chat.GetConversation(ctx, userID, *m.SourceConversationID)
			if err != nil {
				if errs.From(err).HTTP != 404 {
					return MemorySourceDTO{}, errs.ErrInternal.WithDetail("查询来源会话失败: " + err.Error())
				}
				// 会话确实不存在：保持已删除状态
			} else {
				out.ConversationTitle = conv.Title
				out.ConversationDeleted = false
			}
		}
	}
	if m.SourceMessageID != nil {
		out.MessageID = *m.SourceMessageID
		out.Snippet = s.messageSnippet(ctx, userID, m)
	}
	return out, nil
}

// messageSnippet 取依据消息的正文片段（最多 200 字）。对话模块实现了
// 单条读取（MessageFetcher，P3）就只取那一条；未实现时退回区间读取。
// 消息已删除或不可用时返回空串（溯源定位仍由 conversation_id 与
// message_id 承担）。
func (s *Service) messageSnippet(ctx context.Context, userID string, m *Memory) string {
	if s.chat == nil || m.SourceConversationID == nil || m.SourceMessageID == nil {
		return ""
	}
	var content string
	if mf, ok := s.chat.(MessageFetcher); ok {
		msg, err := mf.Message(ctx, userID, *m.SourceConversationID, *m.SourceMessageID)
		if err != nil {
			return ""
		}
		content = msg.Content
	} else {
		msgs, err := s.chat.MessagesBetween(ctx, *m.SourceConversationID, "", *m.SourceMessageID)
		if err != nil || len(msgs) == 0 || msgs[len(msgs)-1].ID != *m.SourceMessageID {
			return ""
		}
		content = msgs[len(msgs)-1].Content
	}
	return truncateRunes(content, sourceSnippetMaxRunes)
}

// ---- 记忆总开关 ----

// GetSettings 返回记忆总开关与各类型计数。无设置行按开启处理。
func (s *Service) GetSettings(ctx context.Context, userID string) (MemorySettingsDTO, error) {
	set, err := s.st.GetSettings(ctx, userID)
	if err != nil {
		return MemorySettingsDTO{}, errs.ErrInternal.WithDetail("查询记忆设置失败: " + err.Error())
	}
	counts, err := s.st.CountsByType(ctx, userID, allPools())
	if err != nil {
		return MemorySettingsDTO{}, errs.ErrInternal.WithDetail("统计记忆条数失败: " + err.Error())
	}
	enabled := true
	if set != nil {
		enabled = set.Enabled
	}
	return MemorySettingsDTO{Enabled: enabled, Counts: counts}, nil
}

// UpdateSettings 修改记忆总开关。关闭后：不召回、不抽取，已有记忆保留。
func (s *Service) UpdateSettings(ctx context.Context, userID string, enabled bool) (MemorySettingsDTO, error) {
	if err := s.st.UpsertSettings(ctx, userID, enabled); err != nil {
		return MemorySettingsDTO{}, errs.ErrInternal.WithDetail("保存记忆设置失败: " + err.Error())
	}
	return s.GetSettings(ctx, userID)
}

// ---- 内部工具 ----

// embedBestEffort 尽力为一条记忆补向量：没有向量渠道或调用失败时静默跳过
// （embedding 保持空，语义检索与语义去重自然跳过这条），日志不含正文。
func (s *Service) embedBestEffort(ctx context.Context, userID string, m *Memory) {
	emb, modelID, err := s.models.EmbedderFor(ctx, userID)
	if err != nil || emb == nil {
		s.logger.Debug().Msg("向量渠道不可用，跳过记忆向量化")
		return
	}
	vecs, _, err := emb.Embed(ctx, modelID, []string{m.Content})
	if err != nil || len(vecs) == 0 || validateEmbedding(vecs[0]) != nil {
		s.logger.Warn().Msg("记忆向量化失败或向量不合法，这条记忆暂不参与语义检索")
		return
	}
	m.Embedding = vecs[0]
	m.EmbeddingModel = modelID
}

// baseImportance 按类型给重要度基础值：画像 0.8、偏好 0.7、进行中的事 0.6、
// 事件 0.4；明确要求 +0.2；重复提到每次 +0.05；上限 1.0。
func baseImportance(memType string, explicit bool, mentionCount int) float32 {
	var base float32
	switch memType {
	case TypeProfile:
		base = 0.8
	case TypePreference:
		base = 0.7
	case TypeOngoing:
		base = 0.6
	default:
		base = 0.4
	}
	if explicit {
		base += 0.2
		if base < 0.9 {
			base = 0.9 // 明确要求保存的记忆重要度不低于 0.9（P2-B11）
		}
	}
	if mentionCount > 1 {
		base += 0.05 * float32(mentionCount-1)
	}
	return clamp01(base)
}
