package memory

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// ListFilter 是列表查询的过滤条件。Status 为空按 active 处理；
// Q 为按正文的模糊搜索词（服务层已做 LIKE 转义）；AgentID 为空查全局池，
// 非空查该智能体的独立池。
type ListFilter struct {
	Type       string
	Status     string
	Q          string
	PinnedOnly bool
	AgentID    *string
}

// PoolFilter 控制按记忆池过滤：
//   - AllPools 为真：不过滤 agent_id（导出、全池统计、每日整理合并枚举）；
//   - AllPools 为假且 AgentID == nil：只查全局池（agent_id IS NULL）；
//   - AllPools 为假且 AgentID != nil：只查指定智能体独立池（agent_id = ?）。
type PoolFilter struct {
	AllPools bool
	AgentID  *string
}

func globalPool() PoolFilter          { return PoolFilter{} }
func allPools() PoolFilter            { return PoolFilter{AllPools: true} }
func agentPool(id *string) PoolFilter { return PoolFilter{AgentID: id} }

// IsolatedPool 是存在独立池记忆的 (用户, 智能体) 组合，供每日整理清理已删智能体用。
type IsolatedPool struct {
	UserID  string
	AgentID string
}

// ScoredMemory 是近邻查询的行：记忆与其与查询向量的余弦相似度。
type ScoredMemory struct {
	Memory
	Similarity float64
}

// errRowGone 表示要更新的行已不存在（并发删除或清空）。调用方应跳过
// 这一行而不是把旧值写回（P2-B2：GORM 的 Save 更新到 0 行时会退化成
// 插入，会让刚删掉的记忆复活）。
var errRowGone = errors.New("记忆已被并发删除")

// memoryColumns 含向量的全列清单：只有近邻查询用（要在内存里精确算距离）。
const memoryColumns = `id, user_id, agent_id, type, content, content_hash, embedding, embedding_model, importance,
	confidence, mention_count, sensitive, explicit, pinned, manually_edited, status,
	source_conversation_id, source_message_id, last_mentioned_at, last_used_at,
	archived_at, created_at, updated_at`

// memoryListColumns 是列表、导出、查重等路径用的列清单：不含 1024 维向量，
// 避免每次列表把整列向量搬出来（P3）。
const memoryListColumns = `id, user_id, agent_id, type, content, content_hash, importance,
	confidence, mention_count, sensitive, explicit, pinned, manually_edited, status,
	source_conversation_id, source_message_id, last_mentioned_at, last_used_at,
	archived_at, created_at, updated_at`

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	Create(ctx context.Context, m *Memory) error
	GetByID(ctx context.Context, userID, id string) (*Memory, error)
	// GetByIDForUpdate 事务内加行锁读取（SELECT ... FOR UPDATE），供整合
	// 事务里先读后改，避免覆盖并发写入。
	GetByIDForUpdate(ctx context.Context, userID, id string) (*Memory, error)
	List(ctx context.Context, userID string, f ListFilter, offset, limit int) ([]Memory, int64, error)
	// Save 全量更新一条记忆（服务层先查后改，改完整行落库）。
	// 行不存在时返回 errRowGone，绝不退化成插入。
	Save(ctx context.Context, m *Memory) error
	Delete(ctx context.Context, userID, id string) (bool, error)
	// Clear 删除该用户全部记忆（含归档与禁用），返回删除条数；同时记录
	// 清空时间戳，早于该时间戳的抽取批次会被丢弃。
	Clear(ctx context.Context, userID string) (int64, error)
	// ListActive 按 updated_at 倒序取指定池中生效中的记忆，导出、抽取与画像用。
	ListActive(ctx context.Context, userID string, pool PoolFilter, limit int) ([]Memory, error)
	// FindByHashes 按规范化正文哈希取该用户在指定池（nil=全局池，非空=独立池）
	// 里的已有记忆（含归档与禁用）：精确去重与唯一约束按「用户 + 池」唯一。
	FindByHashes(ctx context.Context, userID string, poolAgentID *string, hashes []string) (map[string]Memory, error)
	// Nearest 取该用户在指定池中生效、有向量的记忆里与查询向量余弦最近邻的若干条。
	// 先按用户、池与状态过滤再精确计算距离（P2-B8：全表向量索引在多用户下
	// 会取不满，个人规模的数据量在内存里算更快也更准）。
	Nearest(ctx context.Context, userID string, poolAgentID *string, vec Vector, limit int) ([]ScoredMemory, error)
	// ListActiveWithEmbedding 取该用户指定池里生效中且有向量的记忆（语义比对与整理合并用）。
	ListActiveWithEmbedding(ctx context.Context, userID string, pool PoolFilter, limit int) ([]Memory, error)
	// TouchUsed 刷新一批记忆的最近使用时间。只动这一列，不碰 updated_at
	//（P2-B9：归档判定的回退锚点用创建时间，这里改更新时间会拖慢归档）。
	TouchUsed(ctx context.Context, userID string, ids []string) error
	// GetSettings 取记忆总开关；无行返回 (nil, nil)，按开启处理。
	GetSettings(ctx context.Context, userID string) (*MemorySettings, error)
	// UpsertSettings 写入记忆总开关。
	UpsertSettings(ctx context.Context, userID string, enabled bool) error
	// CountsByType 按类型统计指定池里生效中的记忆条数。
	CountsByType(ctx context.Context, userID string, pool PoolFilter) (MemoryCountsDTO, error)
	// ---- 独立池孤儿清理（每日整理）----
	// ListIsolatedPools 返回存在独立池记忆（agent_id IS NOT NULL）的去重 (user_id, agent_id) 列表。
	ListIsolatedPools(ctx context.Context) ([]IsolatedPool, error)
	// DeleteByAgent 删除指定用户在指定智能体独立池里的全部记忆（已删智能体兜底清理）。
	DeleteByAgent(ctx context.Context, userID, agentID string) (int64, error)
	// MigratePoolToGlobal 把指定独立池的记忆迁移到该用户的全局池：全局池
	// 已有同内容哈希的条目先合并提及统计再删独立池那条（全局版本优先），
	// 其余原地并入（agent_id 置 NULL）后清空独立池，返回迁入条数（智能体
	// 从 isolated 切到 global 时的迁移，见 Service）。
	MigratePoolToGlobal(ctx context.Context, userID, agentID string) (int64, error)
	// ---- 用户画像（E7）----
	// GetProfile 取用户画像；不存在返回 (nil, nil)。
	GetProfile(ctx context.Context, userID string) (*UserProfile, error)
	// UpsertProfile 写入或更新用户画像。
	UpsertProfile(ctx context.Context, p *UserProfile) error
	// ListUsersNeedingProfileRefresh 按 user_id 升序键集分页返回需要自动刷新
	// 画像的用户：全局池有生效的画像/偏好/进行中的事，且尚无画像或画像为 auto
	// 且上次生成后有记忆变动。
	ListUsersNeedingProfileRefresh(ctx context.Context, after string, limit int) ([]string, error)
	// ---- 每日整理（跨用户，全部走 status 条件）----
	// ArchiveStaleOngoing 把「最近提及早于 before」的进行中的事归档，返回
	// 条数。置顶、明确要求与手动编辑过的条目不归档（P1-A4/P2-5）。事件类
	// 不自动归档，只靠召回时的时间衰减淡出。
	ArchiveStaleOngoing(ctx context.Context, before time.Time) (int64, error)
	// ListUsersWithEmbedding 取有「生效中且有向量」记忆的用户清单（合并用），
	// 按 user_id 升序的键集分页：after 为上次处理到的最后一个 user_id（空串
	// 从头开始），保证每一页都是确定性的子集，超过一页的用户下一页接着枚举
	//（P2-4：无序的 DISTINCT LIMIT 会取到任意子集，部分用户永远轮不到）。
	ListUsersWithEmbedding(ctx context.Context, after string, limit int) ([]string, error)
	// ListEmbeddingBacklog 取该用户向量缺失或向量模型与当前不一致的生效记忆
	//（P2-B5：换过向量模型后整体重算）。
	ListEmbeddingBacklog(ctx context.Context, userID, model string, limit int) ([]Memory, error)
	// ListUsersWithActiveMemories 取有任何生效记忆的用户清单（向量回填用，
	// 覆盖「存记忆时还没有向量渠道」与「换过向量模型」两类积压），键集分页
	// 口径同 ListUsersWithEmbedding。
	ListUsersWithActiveMemories(ctx context.Context, after string, limit int) ([]string, error)
	// DeleteArchivedBefore 删除归档时间早于 before 的记忆，返回删除条数。
	// 置顶、明确要求与手动编辑过的条目不删（P1-A4/P2-5）。
	DeleteArchivedBefore(ctx context.Context, before time.Time) (int64, error)
	// WithTx 在一个事务里执行 fn。仅抽取整合落库用，保证一批增改删原子生效。
	WithTx(ctx context.Context, fn func(tx store) error) error
}

// Repo 是 memories 与 memory_settings 表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// Create 插入一条记忆（ID 由应用层生成）。(user_id, content_hash) 唯一冲突
// 由服务层先查后写避免，撞上视为可重试的暂时性失败。
func (r *Repo) Create(ctx context.Context, m *Memory) error {
	if m.ID == "" {
		m.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(m).Error
}

// GetByID 取当前用户的指定记忆；不存在返回 (nil, nil)。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*Memory, error) {
	var m Memory
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Select(memoryColumns).
		First(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// GetByIDForUpdate 事务内加行锁读取，供整合事务先读后改。
func (r *Repo) GetByIDForUpdate(ctx context.Context, userID, id string) (*Memory, error) {
	var m Memory
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Select(memoryColumns).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		First(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// applyPoolFilter 给查询附加上记忆池条件。
func applyPoolFilter(db *gorm.DB, pool PoolFilter) *gorm.DB {
	if pool.AllPools {
		return db
	}
	return applySinglePool(db, pool.AgentID)
}

// applySinglePool 限定到单个池：nil 为全局池，非空为该智能体的独立池。
func applySinglePool(db *gorm.DB, agentID *string) *gorm.DB {
	if agentID == nil || *agentID == "" {
		return db.Where("agent_id IS NULL")
	}
	return db.Where("agent_id = ?", *agentID)
}

// List 按置顶优先、更新时间倒序分页返回，附总数。过滤条件经 with 构造
// 两次独立查询（count 与取行），避免复用同一 statement 串味。不取向量列。
func (r *Repo) List(ctx context.Context, userID string, f ListFilter, offset, limit int) ([]Memory, int64, error) {
	with := func(db *gorm.DB) *gorm.DB {
		db = applySinglePool(db.Where("user_id = ?", userID).Where("status = ?", f.Status), f.AgentID)
		if f.Type != "" {
			db = db.Where("type = ?", f.Type)
		}
		if f.Q != "" {
			db = db.Where("content ILIKE ?", f.Q)
		}
		if f.PinnedOnly {
			db = db.Where("pinned = ?", true)
		}
		return db
	}
	var total int64
	if err := with(r.db.WithContext(ctx).Model(&Memory{})).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []Memory
	err := with(r.db.WithContext(ctx).Model(&Memory{})).
		Order("pinned DESC, updated_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Select(memoryListColumns).
		Find(&out).Error
	return out, total, err
}

// saveColumns 是 Save 全量更新的列集合：与 Memory 的可变列一一对应。
func saveColumns(m *Memory) map[string]any {
	return map[string]any{
		"type":                   m.Type,
		"content":                m.Content,
		"content_hash":           m.ContentHash,
		"embedding":              m.Embedding,
		"embedding_model":        m.EmbeddingModel,
		"importance":             m.Importance,
		"confidence":             m.Confidence,
		"mention_count":          m.MentionCount,
		"sensitive":              m.Sensitive,
		"explicit":               m.Explicit,
		"pinned":                 m.Pinned,
		"manually_edited":        m.ManuallyEdited,
		"status":                 m.Status,
		"source_conversation_id": m.SourceConversationID,
		"source_message_id":      m.SourceMessageID,
		"last_mentioned_at":      m.LastMentionedAt,
		"last_used_at":           m.LastUsedAt,
		"archived_at":            m.ArchivedAt,
		"updated_at":             m.UpdatedAt,
	}
}

// Save 全量更新一条记忆。用显式 Updates 而不是 GORM 的 Save：Save 更新到
// 0 行时会退化成插入，并发删除或清空后刚删掉的记忆会被写回（P2-B2）。
// 影响行数为 0 返回 errRowGone，调用方跳过该条。
func (r *Repo) Save(ctx context.Context, m *Memory) error {
	res := r.db.WithContext(ctx).Model(&Memory{}).
		Where("id = ? AND user_id = ?", m.ID, m.UserID).
		Updates(saveColumns(m))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// Delete 删除当前用户的指定记忆，返回是否删除了行。
func (r *Repo) Delete(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&Memory{})
	return res.RowsAffected > 0, res.Error
}

// Clear 删除该用户全部记忆（含归档与禁用），返回删除条数；先记录清空
// 时间戳，早于它的抽取批次会被丢弃（P2-B2）。
func (r *Repo) Clear(ctx context.Context, userID string) (int64, error) {
	now := time.Now().UTC()
	err := r.db.WithContext(ctx).Exec(`
		INSERT INTO memory_settings (user_id, enabled, cleared_at, updated_at)
		VALUES (?, TRUE, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET cleared_at = EXCLUDED.cleared_at, updated_at = EXCLUDED.updated_at`,
		userID, now, now).Error
	if err != nil {
		return 0, err
	}
	res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&Memory{})
	return res.RowsAffected, res.Error
}

// ListActive 按 updated_at 倒序取指定池里生效中的记忆（limit 上限由调用方给定）。
// 不取向量列。
func (r *Repo) ListActive(ctx context.Context, userID string, pool PoolFilter, limit int) ([]Memory, error) {
	var out []Memory
	err := applyPoolFilter(r.db.WithContext(ctx).
		Where("user_id = ? AND status = ?", userID, StatusActive), pool).
		Order("updated_at DESC, id DESC").Limit(limit).
		Select(memoryListColumns).
		Find(&out).Error
	return out, err
}

// FindByHashes 按哈希批量取该用户在指定池里的记忆（含全部状态），返回 哈希→行 的映射。
// 不取向量列。
func (r *Repo) FindByHashes(ctx context.Context, userID string, poolAgentID *string, hashes []string) (map[string]Memory, error) {
	out := make(map[string]Memory, len(hashes))
	if len(hashes) == 0 {
		return out, nil
	}
	var rows []Memory
	err := applySinglePool(r.db.WithContext(ctx).
		Where("user_id = ? AND content_hash IN ?", userID, hashes), poolAgentID).
		Select(memoryListColumns).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, m := range rows {
		out[m.ContentHash] = m
	}
	return out, nil
}

// nearestScanLimit 是单个用户近邻计算的扫描上限：按重要度倒序取这么多条
// 再在内存里精确算距离。个人规模远达不到；超出时牺牲长尾的召回优先级。
const nearestScanLimit = 2000

// Nearest 取该用户在指定池里的近邻：先按用户、池与状态把行取出来，再在内存里
// 精确算余弦距离（P2-B8：pgvector 的全表向量索引先取全表最近邻再按用户过滤，
// 单用户数据占比小时会取不满）。
func (r *Repo) Nearest(ctx context.Context, userID string, poolAgentID *string, vec Vector, limit int) ([]ScoredMemory, error) {
	if err := validateEmbedding(vec); err != nil {
		return nil, err
	}
	var rows []Memory
	if err := applySinglePool(r.db.WithContext(ctx).
		Where("user_id = ? AND status = ? AND embedding IS NOT NULL", userID, StatusActive), poolAgentID).
		Order("importance DESC, updated_at DESC").Limit(nearestScanLimit).
		Select(memoryColumns).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]ScoredMemory, 0, len(rows))
	for _, m := range rows {
		// 相似度可以为 0 甚至为负（余弦相似度取值 [-1,1]），都参与排序。
		// 唯一的过滤是上面的 embedding IS NOT NULL：没有向量的记忆无法
		// 比较相似度，不参与语义召回，但仍出现在管理列表里。
		out = append(out, ScoredMemory{Memory: m, Similarity: CosineSimilarity(vec, m.Embedding)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Similarity > out[j].Similarity })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListActiveWithEmbedding 取该用户指定池里生效中且有向量的记忆，重要性倒序。
func (r *Repo) ListActiveWithEmbedding(ctx context.Context, userID string, pool PoolFilter, limit int) ([]Memory, error) {
	var out []Memory
	err := applyPoolFilter(r.db.WithContext(ctx).
		Where("user_id = ? AND status = ? AND embedding IS NOT NULL", userID, StatusActive), pool).
		Order("importance DESC, updated_at DESC").Limit(limit).
		Select(memoryColumns).
		Find(&out).Error
	return out, err
}

// TouchUsed 刷新一批记忆的最近使用时间。UpdateColumn 不自动带 updated_at，
// 最近使用不该拖慢归档节奏（P2-B9）。
func (r *Repo) TouchUsed(ctx context.Context, userID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Model(&Memory{}).
		Where("user_id = ? AND id IN ?", userID, ids).
		UpdateColumn("last_used_at", time.Now().UTC()).Error
}

// GetSettings 取记忆总开关；无行返回 (nil, nil)，调用方按开启处理。
func (r *Repo) GetSettings(ctx context.Context, userID string) (*MemorySettings, error) {
	var s MemorySettings
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).First(&s).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &s, nil
}

// UpsertSettings 写入记忆总开关（无则插入，有则更新）。
func (r *Repo) UpsertSettings(ctx context.Context, userID string, enabled bool) error {
	return r.db.WithContext(ctx).Exec(`
		INSERT INTO memory_settings (user_id, enabled, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = EXCLUDED.updated_at`,
		userID, enabled, time.Now().UTC()).Error
}

// CountsByType 按类型统计指定池里生效中的记忆条数。
func (r *Repo) CountsByType(ctx context.Context, userID string, pool PoolFilter) (MemoryCountsDTO, error) {
	var rows []struct {
		Type  string
		Count int64
	}
	err := applyPoolFilter(r.db.WithContext(ctx).Model(&Memory{}).
		Select("type, count(*) AS count").
		Where("user_id = ? AND status = ?", userID, StatusActive), pool).
		Group("type").Scan(&rows).Error
	if err != nil {
		return MemoryCountsDTO{}, err
	}
	out := MemoryCountsDTO{}
	for _, row := range rows {
		switch row.Type {
		case TypeProfile:
			out.Profile = row.Count
		case TypePreference:
			out.Preference = row.Count
		case TypeOngoing:
			out.Ongoing = row.Count
		case TypeEvent:
			out.Event = row.Count
		}
		out.Total += row.Count
	}
	return out, nil
}

// CountPool 只统计指定池里生效中的记忆条数（不要分类型计数）：熟悉度的
// ContextFacts 是每轮生成的热路径，单条 COUNT 比 GROUP BY 轻。与 store
// 分开声明（poolCounter 可选接口，见 insight.go）：现有单测的假仓储不必补
// 实现，service 层取不到时退回 CountsByType 的 Total（同一口径）。
func (r *Repo) CountPool(ctx context.Context, userID string, pool PoolFilter) (int64, error) {
	var n int64
	err := applyPoolFilter(r.db.WithContext(ctx).Model(&Memory{}).
		Where("user_id = ? AND status = ?", userID, StatusActive), pool).
		Count(&n).Error
	return n, err
}

// ListIsolatedPools 返回存在独立池记忆（agent_id IS NOT NULL）的去重 (user_id, agent_id) 列表。
func (r *Repo) ListIsolatedPools(ctx context.Context) ([]IsolatedPool, error) {
	var out []IsolatedPool
	err := r.db.WithContext(ctx).Model(&Memory{}).
		Select("DISTINCT user_id, agent_id").
		Where("agent_id IS NOT NULL").
		Order("user_id, agent_id").
		Scan(&out).Error
	return out, err
}

// DeleteByAgent 删除指定用户在指定智能体独立池里的全部记忆（含全部状态）。
func (r *Repo) DeleteByAgent(ctx context.Context, userID, agentID string) (int64, error) {
	res := r.db.WithContext(ctx).
		Where("user_id = ? AND agent_id = ?", userID, agentID).
		Delete(&Memory{})
	return res.RowsAffected, res.Error
}

// MigratePoolToGlobal 把独立池的记忆并入全局池（记忆范围 isolated → global
// 的切换迁移）。事务里的三步都是对 memories 同一张表的原地操作，不复制行：
// 旧实现 INSERT…SELECT 沿用原行的 id 往同一张表里复制，主键必然撞
// memories_pkey，而 (user_id, agent_id, content_hash) 的 ON CONFLICT 拦不住
// 主键冲突，整个迁移回滚（联调实证：切换返回 200 但独立池的记忆两边都
// 看不见）。
//  1. 全局池已有同内容哈希的独立池行直接删掉（全局版本优先，正文与向量
//     以全局那条为准）。删除前先把它上面的「被反复提及」统计合并到全局
//     那条上，不丢信息：mention_count 相加（两边各自被提到过多少次，合计
//     就该是多少）；last_mentioned_at 与 last_used_at 取较晚者（GREATEST
//     忽略 NULL，任何一边没记录都不影响）。
//  2. 其余独立池行 UPDATE agent_id = NULL 原地入全局池：id、向量、置顶 /
//     明确要求 / 手动编辑等标记与来源会话全部原样保留。
//  3. 第 2 步不会撞 NULLS NOT DISTINCT 唯一约束：同内容哈希的全局行已在
//     第 1 步删除，独立池内部同哈希本就不可能（约束按池唯一）。
//
// 迁移完成后独立池为空。返回实际迁入全局池的条数（第 2 步的行数；因与
// 全局重复而删除的不算「迁入」）。
func (r *Repo) MigratePoolToGlobal(ctx context.Context, userID, agentID string) (int64, error) {
	var moved int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 统计合并必须在删除之前：独立池的行删了就合不进去了
		merge := tx.Exec(`
			UPDATE memories g
			SET mention_count = g.mention_count + i.mention_count,
				last_mentioned_at = GREATEST(g.last_mentioned_at, i.last_mentioned_at),
				last_used_at = GREATEST(g.last_used_at, i.last_used_at),
				updated_at = now()
			FROM memories i
			WHERE i.user_id = ? AND i.agent_id = ?
			  AND g.user_id = i.user_id AND g.agent_id IS NULL
			  AND g.content_hash = i.content_hash`,
			userID, agentID)
		if merge.Error != nil {
			return merge.Error
		}
		dup := tx.Exec(`
			DELETE FROM memories i
			USING memories g
			WHERE i.user_id = ? AND i.agent_id = ?
			  AND g.user_id = i.user_id AND g.agent_id IS NULL
			  AND g.content_hash = i.content_hash`,
			userID, agentID)
		if dup.Error != nil {
			return dup.Error
		}
		mov := tx.Exec(`
			UPDATE memories SET agent_id = NULL
			WHERE user_id = ? AND agent_id = ?`,
			userID, agentID)
		if mov.Error != nil {
			return mov.Error
		}
		moved = mov.RowsAffected
		return nil
	})
	if err != nil {
		return 0, err
	}
	return moved, nil
}

// GetProfile 取用户画像；不存在返回 (nil, nil)。
func (r *Repo) GetProfile(ctx context.Context, userID string) (*UserProfile, error) {
	var p UserProfile
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).First(&p).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

// UpsertProfile 写入或更新用户画像（按 user_id 幂等覆盖）。
func (r *Repo) UpsertProfile(ctx context.Context, p *UserProfile) error {
	return r.db.WithContext(ctx).Exec(`
		INSERT INTO user_profiles (user_id, content, source, generated_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET
			content = EXCLUDED.content,
			source = EXCLUDED.source,
			generated_at = EXCLUDED.generated_at,
			updated_at = EXCLUDED.updated_at`,
		p.UserID, p.Content, p.Source, p.GeneratedAt, p.UpdatedAt).Error
}

// ListUsersNeedingProfileRefresh 按 user_id 升序键集分页返回需要自动刷新画像的用户：
// 全局池中存在生效的画像/偏好/进行中的事，且该用户尚无画像或画像来源为 auto
// 且上次生成之后存在更新的生效记忆。手动改过（source='manual'）的用户永不被选中。
func (r *Repo) ListUsersNeedingProfileRefresh(ctx context.Context, after string, limit int) ([]string, error) {
	if after == "" {
		after = keysetStartUUID
	}
	var out []string
	err := r.db.WithContext(ctx).Raw(`
		SELECT m.user_id
		FROM memories m
		LEFT JOIN user_profiles p ON p.user_id = m.user_id
		WHERE m.status = ?
		  AND m.agent_id IS NULL
		  AND m.type IN (?, ?, ?)
		  AND m.user_id > ?
		  AND (p.user_id IS NULL OR p.source = ?)
		GROUP BY m.user_id, p.generated_at
		HAVING p.generated_at IS NULL OR MAX(m.updated_at) > p.generated_at
		ORDER BY m.user_id
		LIMIT ?`,
		StatusActive, TypeProfile, TypePreference, TypeOngoing, after, ProfileSourceAuto, limit).
		Scan(&out).Error
	return out, err
}

// ---- 每日整理 ----

// ArchiveStaleOngoing 把「最近提及早于 before」的进行中的事归档。
// 从未被再次提及（last_mentioned_at 为空）时按创建时间计——最近使用时间
// 会被召回刷新，不能当锚点（P2-B9）。置顶、明确要求与手动编辑过的条目
// 不归档（P1-A4；P2-5：手动编辑过的也不删，与 model.go 的注释一致）。
func (r *Repo) ArchiveStaleOngoing(ctx context.Context, before time.Time) (int64, error) {
	now := time.Now().UTC()
	res := r.db.WithContext(ctx).Model(&Memory{}).
		Where("status = ? AND type = ? AND pinned = FALSE AND explicit = FALSE AND manually_edited = FALSE AND COALESCE(last_mentioned_at, created_at) < ?",
			StatusActive, TypeOngoing, before).
		Updates(map[string]any{"status": StatusArchived, "archived_at": now, "updated_at": now})
	return res.RowsAffected, res.Error
}

// keysetStartUUID 是键集游标的起点（uuid 列不能与空串比较，空游标用
// 全零 UUID 表示「从头开始」）。
const keysetStartUUID = "00000000-0000-0000-0000-000000000000"

// ListUsersWithEmbedding 取有「生效中且有向量」记忆的用户清单（键集分页，
// P2-4）：ORDER BY user_id 加 user_id > after，跨页次不重不漏。
func (r *Repo) ListUsersWithEmbedding(ctx context.Context, after string, limit int) ([]string, error) {
	if after == "" {
		after = keysetStartUUID
	}
	var out []string
	err := r.db.WithContext(ctx).Model(&Memory{}).
		Where("status = ? AND embedding IS NOT NULL AND user_id > ?", StatusActive, after).
		Distinct("user_id").Order("user_id").Limit(limit).
		Pluck("user_id", &out).Error
	return out, err
}

// ListUsersWithActiveMemories 取有任何生效记忆的用户清单（键集分页，P2-4）。
func (r *Repo) ListUsersWithActiveMemories(ctx context.Context, after string, limit int) ([]string, error) {
	if after == "" {
		after = keysetStartUUID
	}
	var out []string
	err := r.db.WithContext(ctx).Model(&Memory{}).
		Where("status = ? AND user_id > ?", StatusActive, after).
		Distinct("user_id").Order("user_id").Limit(limit).
		Pluck("user_id", &out).Error
	return out, err
}

// ListEmbeddingBacklog 取该用户向量缺失或向量模型与当前不一致的生效记忆
// （P2-B5：换过向量模型后整体重算，避免两个模型的向量互相比较）。
func (r *Repo) ListEmbeddingBacklog(ctx context.Context, userID, model string, limit int) ([]Memory, error) {
	var out []Memory
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND status = ? AND (embedding IS NULL OR embedding_model IS NULL OR embedding_model <> ?)",
			userID, StatusActive, model).
		Order("importance DESC, updated_at DESC").Limit(limit).
		Select(memoryColumns).
		Find(&out).Error
	return out, err
}

// DeleteArchivedBefore 删除归档时间早于 before 的记忆，返回删除条数。
// 置顶、明确要求与手动编辑过的条目不删（P1-A4：用户说「记住」的事件
// 不能被物理删除；P2-5：手动编辑过的也不删，与 model.go 的注释一致）。
func (r *Repo) DeleteArchivedBefore(ctx context.Context, before time.Time) (int64, error) {
	res := r.db.WithContext(ctx).
		Where("status = ? AND pinned = FALSE AND explicit = FALSE AND manually_edited = FALSE AND archived_at IS NOT NULL AND archived_at < ?",
			StatusArchived, before).
		Delete(&Memory{})
	return res.RowsAffected, res.Error
}

// WithTx 在一个事务里执行 fn，出错回滚。
func (r *Repo) WithTx(ctx context.Context, fn func(tx store) error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(&Repo{db: tx})
	})
}

// escapeLike 转义 ILIKE 模式里的通配符与转义符，防止用户输入 % _ \ 全表扫。
func escapeLike(q string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(q) + "%"
}

// 确保 Repo 实现 store 接口（编译期检查）。
var _ store = (*Repo)(nil)
