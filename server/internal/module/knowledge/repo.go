package knowledge

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// ListFilter 是知识库列表的过滤条件。Scope 见 Scope* 常量；
// Q 为名称/描述的模糊搜索词（服务层已做 LIKE 转义）。
type ListFilter struct {
	Scope string
	Q     string
}

// DocListFilter 是文档列表的过滤条件。Status 为空取全部；Q 按标题模糊。
type DocListFilter struct {
	Status string
	Q      string
}

// ScoredChunk 是检索命中的行：分块（匿名内嵌，GORM 展平后与 SQL 的
// c.* 列对应）、来源文档标题与两种口径的得分。
type ScoredChunk struct {
	KnowledgeChunk
	DocumentTitle string
	// Similarity 是向量口径的相似度（1 - 余弦距离，关键词路径为 0）。
	Similarity float64
	// Rank 是关键词口径的名次（1 起，向量路径为 0）。
	Rank int
}

// errDocGone 表示文档在处理途中被并发删除或状态被改变；流水线遇到它
// 直接放弃（不报错、不重试）。
var errDocGone = errors.New("文档已不存在或不在处理中")

// store 抽象数据访问，便于单元测试用内存假实现替换（不必连数据库）。
type store interface {
	// ---- 知识库 ----
	CreateKB(ctx context.Context, kb *KnowledgeBase) error
	// GetKB 按 ID 取库（无归属过滤；访问判定在服务层）。
	GetKB(ctx context.Context, id string) (*KnowledgeBase, error)
	// CountAccessibleKBs 统计 ID 列表里对该用户可访问（自己的或共享）的库
	// 数，一条 SQL 完成批量校验（智能体挂载校验的批量路径用）。
	CountAccessibleKBs(ctx context.Context, userID string, ids []string) (int64, error)
	ListKBs(ctx context.Context, userID string, f ListFilter, offset, limit int) ([]KnowledgeBase, int64, error)
	SaveKB(ctx context.Context, kb *KnowledgeBase) error
	// DeleteKB 删除库行。文档与分块的清理经 WithTx 由服务层编排，
	// 保证三者原子。
	DeleteKB(ctx context.Context, id string) error
	// DocumentCounts / ChunkCounts / DocStatusCounts 批量取库级计数。
	DocumentCounts(ctx context.Context, kbIDs []string) (map[string]int64, error)
	ChunkCounts(ctx context.Context, kbIDs []string) (map[string]int64, error)
	DocStatusCounts(ctx context.Context, kbIDs []string) (map[string]map[string]int64, error)

	// ---- 文档 ----
	CreateDoc(ctx context.Context, d *KnowledgeDocument) error
	GetDoc(ctx context.Context, id string) (*KnowledgeDocument, error)
	// FindDocBySourceURL 取库内指定来源链接的最新一个文档（剪藏的重复
	// 检测用）；不存在返回 (nil, nil)。
	FindDocBySourceURL(ctx context.Context, kbID, sourceURL string) (*KnowledgeDocument, error)
	ListDocs(ctx context.Context, kbID string, f DocListFilter, offset, limit int) ([]KnowledgeDocument, int64, error)
	// SaveDoc 全量更新文档行；行已不在时返回 errDocGone（绝不退化成插入）。
	SaveDoc(ctx context.Context, d *KnowledgeDocument) error
	// ClaimDoc 把文档从 pending 领取为 processing（attempts 加一）。
	// 条件更新保证多实例只有一个领取成功；返回 false 表示未领到。
	ClaimDoc(ctx context.Context, id string) (bool, error)
	// MarkPending 把 processing 的文档退回 pending 并设置下次尝试时间
	//（瞬时失败重试）；nextAttemptAt 为 nil 表示立即可再领取。
	MarkPending(ctx context.Context, id string, nextAttemptAt *time.Time) error
	// SetDocsPending 把库里全部文档置回 pending（重建索引/换向量模型），
	// 返回受影响的文档数。
	SetDocsPending(ctx context.Context, kbID string) (int64, error)
	DeleteDoc(ctx context.Context, id string) error
	// CountOtherDocsByFile 统计同一 file_id 还有几条文档引用（排除指定文档）：
	// 移除 / 换源 / 删除文档时判断是否撤销源文件的长期保留（同一文件可能被
	// 加进多个知识库，全部引用都没了才能撤销）。
	CountOtherDocsByFile(ctx context.Context, fileID, excludeDocID string) (int64, error)
	DeleteDocsByKB(ctx context.Context, kbID string) error
	// ListDocIDs 取库内全部文档 ID（重建索引逐个排队用）。
	ListDocIDs(ctx context.Context, kbID string) ([]string, error)
	// ListDocFileIDs 取库内去重后的源文件 ID 清单（删除整个知识库后逐个
	// 撤销源文件的长期保留用）。
	ListDocFileIDs(ctx context.Context, kbID string) ([]string, error)
	// ListDuePending 取可重新排队的文档：到期重试（next_attempt_at 已过）
	// 或漏发布的新文档（无 next_attempt_at 且停留超过 staleAfter）。
	ListDuePending(ctx context.Context, now time.Time, staleAfter time.Duration, limit int) ([]KnowledgeDocument, error)
	// ListStuckProcessing 取 processing 超过 stuckBefore 的文档。
	ListStuckProcessing(ctx context.Context, stuckBefore time.Time, limit int) ([]KnowledgeDocument, error)
	// UpdateProgress 更新处理中文档的阶段与进度；行不在（并发删除或
	// 状态已变）返回 errDocGone。
	UpdateProgress(ctx context.Context, id, stage string, progress int) error

	// ---- 分块 ----
	// ReplaceChunks 在一个事务里整体替换文档的分块并把它置为 ready：
	// 删旧分块 → 插新分块（含向量与 search_tsv）→ 更新文档计数。摄取
	// 的最后一步要求原子，重复消费同一文档只会得到一套分块。
	ReplaceChunks(ctx context.Context, doc *KnowledgeDocument, chunks []KnowledgeChunk) error
	ListChunksByDoc(ctx context.Context, docID string, offset, limit int) ([]KnowledgeChunk, int64, error)
	// GetChunk 取分块（无归属过滤；访问判定在服务层）。
	GetChunk(ctx context.Context, id string) (*KnowledgeChunk, error)
	// NeighborContents 取同文档相邻分块的正文（前一块与后一块）。
	NeighborContents(ctx context.Context, docID string, chunkIndex int) (before, after string, err error)
	DeleteChunksByKB(ctx context.Context, kbID string) error
	DeleteChunksByDoc(ctx context.Context, docID string) error
	// VectorSearch 取该库内与查询向量最近的若干条（带维度条件让规划器
	// 选中部分 HNSW 索引；其余维度精确扫描）。
	VectorSearch(ctx context.Context, kbID string, dims int, query Vector, limit int) ([]ScoredChunk, error)
	// KeywordSearch 按tsquery 取该库内关键词命中的若干条（ts_rank_cd 排序）。
	KeywordSearch(ctx context.Context, kbID string, tsQuery string, limit int) ([]ScoredChunk, error)
	WithTx(ctx context.Context, fn func(tx store) error) error
}

// chunkSearchColumns 是检索路径取的列清单：不取向量与 tsvector 本体
// （相似度在 SQL 里算好，避免把整列向量搬出来）。
const chunkSearchColumns = `c.id, c.knowledge_base_id, c.document_id, c.user_id, c.chunk_index,
	c.content, c.page, c.section, c.token_count, c.created_at, d.title AS document_title`

// Repo 是 knowledge 三张表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// ---- 知识库 ----

// CreateKB 插入知识库（ID 由应用层生成）。
func (r *Repo) CreateKB(ctx context.Context, kb *KnowledgeBase) error {
	if kb.ID == "" {
		kb.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(kb).Error
}

// GetKB 按 ID 取库；不存在返回 (nil, nil)。
func (r *Repo) GetKB(ctx context.Context, id string) (*KnowledgeBase, error) {
	var kb KnowledgeBase
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&kb).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &kb, nil
}

// CountAccessibleKBs 统计 ID 列表里对该用户可访问（自己的或 visibility=shared）
// 的库数。口径与 loadKB 的读判定一致：访问不到的（不存在、非本人且非共享）
// 天然不计数。
func (r *Repo) CountAccessibleKBs(ctx context.Context, userID string, ids []string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&KnowledgeBase{}).
		Where("id IN ? AND (user_id = ? OR visibility = ?)", ids, userID, VisibilityShared).
		Count(&n).Error
	return n, err
}

// ListKBs 按 scope 过滤分页返回库列表。shared 表示「共享给我但不属于我」；
// all 表示两者合集。q 匹配名称或描述。
func (r *Repo) ListKBs(ctx context.Context, userID string, f ListFilter, offset, limit int) ([]KnowledgeBase, int64, error) {
	with := func(db *gorm.DB) *gorm.DB {
		switch f.Scope {
		case ScopeMine:
			db = db.Where("user_id = ?", userID)
		case ScopeShared:
			db = db.Where("visibility = ? AND user_id <> ?", VisibilityShared, userID)
		default: // all：自己的 + 共享的
			db = db.Where("user_id = ? OR visibility = ?", userID, VisibilityShared)
		}
		if f.Q != "" {
			db = db.Where("name ILIKE ? OR description ILIKE ?", f.Q, f.Q)
		}
		return db
	}
	var total int64
	if err := with(r.db.WithContext(ctx).Model(&KnowledgeBase{})).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []KnowledgeBase
	err := with(r.db.WithContext(ctx).Model(&KnowledgeBase{})).
		Order("updated_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// SearchKBs 全局搜索：当前用户可访问（自己的 + 共享的）的库里按名称或
// 描述模糊匹配（ILIKE，不建索引——pg_trgm 未装且扩展只能在初始化迁移里建），
// 按 updated_at 降序最多返回 limit 条。like 是服务层已做转义与补百分号的
// ILIKE 模式（与 ListKBs 的 Q 同一约定）。
func (r *Repo) SearchKBs(ctx context.Context, userID, like string, limit int) ([]KnowledgeBase, error) {
	var out []KnowledgeBase
	err := r.db.WithContext(ctx).
		Where("(user_id = ? OR visibility = ?) AND (name ILIKE ? OR description ILIKE ?)",
			userID, VisibilityShared, like, like).
		Order("updated_at DESC, id DESC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// SearchDocs 全局搜索文档：跨库按标题模糊匹配，只返回所属库对该用户可访问
// （自己的或共享的）的文档，按文档 updated_at 降序最多返回 limit 条。
// like 约定同 SearchKBs。
func (r *Repo) SearchDocs(ctx context.Context, userID, like string, limit int) ([]KnowledgeDocument, error) {
	var out []KnowledgeDocument
	err := r.db.WithContext(ctx).
		Table("knowledge_documents AS d").
		Joins("JOIN knowledge_bases AS kb ON kb.id = d.knowledge_base_id").
		Where("(kb.user_id = ? OR kb.visibility = ?) AND d.title ILIKE ?",
			userID, VisibilityShared, like).
		Order("d.updated_at DESC, d.id DESC").
		Limit(limit).
		Select("d.*").
		Scan(&out).Error
	return out, err
}

// SaveKB 全量更新库行（服务层先查后改）。
func (r *Repo) SaveKB(ctx context.Context, kb *KnowledgeBase) error {
	return r.db.WithContext(ctx).Model(&KnowledgeBase{}).
		Where("id = ?", kb.ID).
		Updates(map[string]any{
			"name":                  kb.Name,
			"description":           kb.Description,
			"visibility":            kb.Visibility,
			"embedding_provider_id": kb.EmbeddingProviderID,
			"embedding_model":       kb.EmbeddingModel,
			"embedding_dims":        kb.EmbeddingDims,
			"chunk_config":          kb.ChunkConfig,
			"rerank":                kb.Rerank,
			"updated_at":            kb.UpdatedAt,
		}).Error
}

// DeleteKB 删除库行（文档与分块经 WithTx 由服务层一并清理）。
func (r *Repo) DeleteKB(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&KnowledgeBase{}).Error
}

// DocumentCounts 统计各库的文档总数。
func (r *Repo) DocumentCounts(ctx context.Context, kbIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(kbIDs))
	if len(kbIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		KnowledgeBaseID string
		Count           int64
	}
	err := r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Select("knowledge_base_id, count(*) AS count").
		Where("knowledge_base_id IN ?", kbIDs).
		Group("knowledge_base_id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.KnowledgeBaseID] = row.Count
	}
	return out, nil
}

// ChunkCounts 统计各库的分块总数。
func (r *Repo) ChunkCounts(ctx context.Context, kbIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(kbIDs))
	if len(kbIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		KnowledgeBaseID string
		Count           int64
	}
	err := r.db.WithContext(ctx).Model(&KnowledgeChunk{}).
		Select("knowledge_base_id, count(*) AS count").
		Where("knowledge_base_id IN ?", kbIDs).
		Group("knowledge_base_id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.KnowledgeBaseID] = row.Count
	}
	return out, nil
}

// DocStatusCounts 统计各库四种状态的文档数（列表响应的 document_status_counts）。
func (r *Repo) DocStatusCounts(ctx context.Context, kbIDs []string) (map[string]map[string]int64, error) {
	out := make(map[string]map[string]int64, len(kbIDs))
	if len(kbIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		KnowledgeBaseID string
		Status          string
		Count           int64
	}
	err := r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Select("knowledge_base_id, status, count(*) AS count").
		Where("knowledge_base_id IN ?", kbIDs).
		Group("knowledge_base_id, status").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		m, ok := out[row.KnowledgeBaseID]
		if !ok {
			m = map[string]int64{}
			out[row.KnowledgeBaseID] = m
		}
		m[row.Status] = row.Count
	}
	return out, nil
}

// ---- 文档 ----

// CreateDoc 插入文档（ID 由应用层生成）。
func (r *Repo) CreateDoc(ctx context.Context, d *KnowledgeDocument) error {
	if d.ID == "" {
		d.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(d).Error
}

// GetDoc 按 ID 取文档；不存在返回 (nil, nil)。
func (r *Repo) GetDoc(ctx context.Context, id string) (*KnowledgeDocument, error) {
	var d KnowledgeDocument
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&d).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &d, nil
}

// FindDocBySourceURL 取库内指定来源链接的最新一个文档（剪藏的重复检测用）；
// 不存在返回 (nil, nil)。取最新的一个：历史上同一链接允许重复导入，剪藏
// 的「之前存过」口径指向其中最近的一份。
func (r *Repo) FindDocBySourceURL(ctx context.Context, kbID, sourceURL string) (*KnowledgeDocument, error) {
	var d KnowledgeDocument
	err := r.db.WithContext(ctx).
		Where("knowledge_base_id = ? AND source_url = ?", kbID, sourceURL).
		Order("created_at DESC, id DESC").
		First(&d).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &d, nil
}

// ListDocs 分页返回库内文档，创建时间倒序。
func (r *Repo) ListDocs(ctx context.Context, kbID string, f DocListFilter, offset, limit int) ([]KnowledgeDocument, int64, error) {
	with := func(db *gorm.DB) *gorm.DB {
		db = db.Where("knowledge_base_id = ?", kbID)
		if f.Status != "" {
			db = db.Where("status = ?", f.Status)
		}
		if f.Q != "" {
			db = db.Where("title ILIKE ?", f.Q)
		}
		return db
	}
	var total int64
	if err := with(r.db.WithContext(ctx).Model(&KnowledgeDocument{})).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []KnowledgeDocument
	err := with(r.db.WithContext(ctx).Model(&KnowledgeDocument{})).
		Order("created_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// SaveDoc 全量更新文档行；行不在时返回 errDocGone。用显式 Updates 而不是
// GORM Save：Save 更新到 0 行会退化成插入，并发删除的文档会被写回。
func (r *Repo) SaveDoc(ctx context.Context, d *KnowledgeDocument) error {
	res := r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Where("id = ?", d.ID).
		Updates(map[string]any{
			"title":           d.Title,
			"status":          d.Status,
			"stage":           d.Stage,
			"progress":        d.Progress,
			"error_code":      d.ErrorCode,
			"error_message":   d.ErrorMessage,
			"ocr_applied":     d.OCRApplied,
			"page_count":      d.PageCount,
			"chunk_count":     d.ChunkCount,
			"token_count":     d.TokenCount,
			"char_count":      d.CharCount,
			"attempts":        d.Attempts,
			"next_attempt_at": d.NextAttemptAt,
			"processed_at":    d.ProcessedAt,
			"file_id":         d.FileID,
			"filename":        d.Filename,
			"content_type":    d.ContentType,
			"size_bytes":      d.SizeBytes,
			"kind":            d.Kind,
			"updated_at":      d.UpdatedAt,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errDocGone
	}
	return nil
}

// ClaimDoc 领取：条件更新 pending → processing 并把 attempts 加一。
// 多实例重复消费同一文档时只有一个领取成功。
func (r *Repo) ClaimDoc(ctx context.Context, id string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Where("id = ? AND status = ?", id, StatusPending).
		Updates(map[string]any{
			"status":     StatusProcessing,
			"attempts":   gorm.Expr("attempts + 1"),
			"stage":      nil,
			"progress":   0,
			"updated_at": time.Now().UTC(),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// MarkPending 把 processing 的文档退回 pending（瞬时失败重试或卡住回收）。
func (r *Repo) MarkPending(ctx context.Context, id string, nextAttemptAt *time.Time) error {
	return r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Where("id = ? AND status = ?", id, StatusProcessing).
		Updates(map[string]any{
			"status":          StatusPending,
			"stage":           nil,
			"progress":        0,
			"next_attempt_at": nextAttemptAt,
			"updated_at":      time.Now().UTC(),
		}).Error
}

// SetDocsPending 把库里全部文档置回 pending（换向量模型/重建索引前调用），
// 返回受影响行数。
func (r *Repo) SetDocsPending(ctx context.Context, kbID string) (int64, error) {
	res := r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Where("knowledge_base_id = ?", kbID).
		Updates(map[string]any{
			"status":          StatusPending,
			"stage":           nil,
			"progress":        0,
			"error_code":      nil,
			"error_message":   nil,
			"attempts":        0,
			"next_attempt_at": nil,
			"processed_at":    nil,
			"updated_at":      time.Now().UTC(),
		})
	return res.RowsAffected, res.Error
}

// DeleteDoc 删除文档行。
func (r *Repo) DeleteDoc(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&KnowledgeDocument{}).Error
}

// CountOtherDocsByFile 统计同一 file_id 还有几条文档引用（排除指定文档），
// 全部为 0 时调用方才撤销源文件的长期保留。
func (r *Repo) CountOtherDocsByFile(ctx context.Context, fileID, excludeDocID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Where("file_id = ? AND id <> ?", fileID, excludeDocID).
		Count(&n).Error
	return n, err
}

// DeleteDocsByKB 删除库的全部文档行（删库事务里调用）。
func (r *Repo) DeleteDocsByKB(ctx context.Context, kbID string) error {
	return r.db.WithContext(ctx).Where("knowledge_base_id = ?", kbID).Delete(&KnowledgeDocument{}).Error
}

// ListDocFileIDs 取库内去重后的源文件 ID 清单（file_id 非空的文档；删除整个
// 知识库后逐个撤销长期保留用）。单库文档量有限，不分页。
func (r *Repo) ListDocFileIDs(ctx context.Context, kbID string) ([]string, error) {
	var out []string
	err := r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Where("knowledge_base_id = ? AND file_id IS NOT NULL", kbID).
		Distinct().
		Pluck("file_id", &out).Error
	return out, err
}

// ListDocIDs 取库内全部文档 ID（重建索引逐个排队用；单库文档量有限，
// 不分页）。
func (r *Repo) ListDocIDs(ctx context.Context, kbID string) ([]string, error) {
	var out []string
	err := r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Where("knowledge_base_id = ?", kbID).
		Order("created_at ASC").
		Pluck("id", &out).Error
	return out, err
}

// ListDuePending 取可重新排队的文档：到期重试或漏发布的新文档。
func (r *Repo) ListDuePending(ctx context.Context, now time.Time, staleAfter time.Duration, limit int) ([]KnowledgeDocument, error) {
	var out []KnowledgeDocument
	err := r.db.WithContext(ctx).
		Where("status = ? AND ((next_attempt_at IS NOT NULL AND next_attempt_at <= ?) OR (next_attempt_at IS NULL AND updated_at <= ?))",
			StatusPending, now, now.Add(-staleAfter)).
		Order("next_attempt_at ASC NULLS FIRST").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// ListStuckProcessing 取处理超过 stuckBefore 的文档（周期任务回收）。
func (r *Repo) ListStuckProcessing(ctx context.Context, stuckBefore time.Time, limit int) ([]KnowledgeDocument, error) {
	var out []KnowledgeDocument
	err := r.db.WithContext(ctx).
		Where("status = ? AND updated_at < ?", StatusProcessing, stuckBefore).
		Order("updated_at ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// UpdateProgress 更新处理中文档的阶段与进度；行不在时返回 errDocGone。
func (r *Repo) UpdateProgress(ctx context.Context, id, stage string, progress int) error {
	res := r.db.WithContext(ctx).Model(&KnowledgeDocument{}).
		Where("id = ? AND status = ?", id, StatusProcessing).
		Updates(map[string]any{"stage": stage, "progress": progress, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errDocGone
	}
	return nil
}

// ---- 分块 ----

// ReplaceChunks 在一个事务里整体替换文档的分块并置为 ready。摄取的幂等
// 关键点：同一文档重复消费只会在一个事务里删旧插新，不会留下两套分块。
func (r *Repo) ReplaceChunks(ctx context.Context, doc *KnowledgeDocument, chunks []KnowledgeChunk) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("document_id = ?", doc.ID).Delete(&KnowledgeChunk{}).Error; err != nil {
			return err
		}
		for i := range chunks {
			c := chunks[i]
			if c.ID == "" {
				c.ID = idgen.NewID()
			}
			if err := tx.Exec(`
				INSERT INTO knowledge_chunks
					(id, knowledge_base_id, document_id, user_id, chunk_index, content,
					 page, section, token_count, embedding, embedding_dims, search_tsv, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?::vector, ?, to_tsvector('simple', ?), ?)`,
				c.ID, c.KnowledgeBaseID, c.DocumentID, c.UserID, c.ChunkIndex, c.Content,
				c.Page, c.Section, c.TokenCount, c.Embedding, c.EmbeddingDims, SegmentText(c.Content), c.CreatedAt,
			).Error; err != nil {
				return err
			}
		}
		now := time.Now().UTC()
		processed := now
		return tx.Model(&KnowledgeDocument{}).Where("id = ?", doc.ID).
			Updates(map[string]any{
				// title 一起写：url 来源的文档在抓到网页标题后由流水线
				// 就地补上（请求未显式给标题时）
				"title":         doc.Title,
				"status":        StatusReady,
				"stage":         nil,
				"progress":      100,
				"error_code":    nil,
				"error_message": nil,
				"page_count":    doc.PageCount,
				"chunk_count":   len(chunks),
				"token_count":   doc.TokenCount,
				"char_count":    doc.CharCount,
				"ocr_applied":   doc.OCRApplied,
				"processed_at":  processed,
				"updated_at":    now,
			}).Error
	})
}

// ListChunksByDoc 按块序分页返回文档的分块。
func (r *Repo) ListChunksByDoc(ctx context.Context, docID string, offset, limit int) ([]KnowledgeChunk, int64, error) {
	var total int64
	if err := r.db.WithContext(ctx).Model(&KnowledgeChunk{}).
		Where("document_id = ?", docID).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []KnowledgeChunk
	err := r.db.WithContext(ctx).
		Where("document_id = ?", docID).
		Order("chunk_index ASC").
		Offset(offset).Limit(limit).
		Select("id, knowledge_base_id, document_id, user_id, chunk_index, content, page, section, token_count, created_at").
		Find(&out).Error
	return out, total, err
}

// GetChunk 按 ID 取分块；不存在返回 (nil, nil)。
func (r *Repo) GetChunk(ctx context.Context, id string) (*KnowledgeChunk, error) {
	var c KnowledgeChunk
	err := r.db.WithContext(ctx).
		Select("id, knowledge_base_id, document_id, user_id, chunk_index, content, page, section, token_count, created_at").
		Where("id = ?", id).First(&c).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &c, nil
}

// NeighborContents 取同文档相邻分块的正文（前一块与后一块各一整块）。
func (r *Repo) NeighborContents(ctx context.Context, docID string, chunkIndex int) (string, string, error) {
	var before, after string
	var rows []struct {
		ChunkIndex int
		Content    string
	}
	err := r.db.WithContext(ctx).Model(&KnowledgeChunk{}).
		Select("chunk_index, content").
		Where("document_id = ? AND chunk_index IN (?, ?)", docID, chunkIndex-1, chunkIndex+1).
		Order("chunk_index ASC").
		Scan(&rows).Error
	if err != nil {
		return "", "", err
	}
	for _, row := range rows {
		switch row.ChunkIndex {
		case chunkIndex - 1:
			before = row.Content
		case chunkIndex + 1:
			after = row.Content
		}
	}
	return before, after, nil
}

// DeleteChunksByKB 删除库的全部分块（换向量模型时调用）。
func (r *Repo) DeleteChunksByKB(ctx context.Context, kbID string) error {
	return r.db.WithContext(ctx).Where("knowledge_base_id = ?", kbID).Delete(&KnowledgeChunk{}).Error
}

// DeleteChunksByDoc 删除文档的全部分块（删除文档、替换源文件时调用）。
func (r *Repo) DeleteChunksByDoc(ctx context.Context, docID string) error {
	return r.db.WithContext(ctx).Where("document_id = ?", docID).Delete(&KnowledgeChunk{}).Error
}

// defaultVectorDims 是建了表达式 HNSW 部分索引的维度（迁移 000017）。
// 该维度的查询用索引表达式（embedding::vector(1024)）命中索引；
// 其他维度没有索引，走精确扫描。
const defaultVectorDims = 1024

// VectorSearch 取该库内与查询向量最近的若干条。embedding_dims 条件既是
// 正确性要求（不同库的维度不同），也是让规划器选中部分 HNSW 索引的前提；
// 默认维度的查询用与索引一致的表达式，其余维度精确扫描。
func (r *Repo) VectorSearch(ctx context.Context, kbID string, dims int, query Vector, limit int) ([]ScoredChunk, error) {
	var rows []ScoredChunk
	if dims == defaultVectorDims {
		err := r.db.WithContext(ctx).Raw(`
			SELECT `+chunkSearchColumns+`, 1 - (c.embedding::vector(1024) <=> ?::vector(1024)) AS similarity, 0 AS rank
			FROM knowledge_chunks c
			JOIN knowledge_documents d ON d.id = c.document_id
			WHERE c.knowledge_base_id = ? AND c.embedding_dims = ?
			ORDER BY c.embedding::vector(1024) <=> ?::vector(1024)
			LIMIT ?`,
			query, kbID, dims, query, limit,
		).Scan(&rows).Error
		return rows, err
	}
	err := r.db.WithContext(ctx).Raw(`
		SELECT `+chunkSearchColumns+`, 1 - (c.embedding <=> ?::vector) AS similarity, 0 AS rank
		FROM knowledge_chunks c
		JOIN knowledge_documents d ON d.id = c.document_id
		WHERE c.knowledge_base_id = ? AND c.embedding_dims = ?
		ORDER BY c.embedding <=> ?::vector
		LIMIT ?`,
		query, kbID, dims, query, limit,
	).Scan(&rows).Error
	return rows, err
}

// KeywordSearch 按已拼好的 tsquery 做关键词检索，ts_rank_cd 排序。
func (r *Repo) KeywordSearch(ctx context.Context, kbID string, tsQuery string, limit int) ([]ScoredChunk, error) {
	if tsQuery == "" {
		return nil, nil
	}
	var rows []ScoredChunk
	err := r.db.WithContext(ctx).Raw(`
		SELECT `+chunkSearchColumns+`, 0 AS similarity, row_number() OVER (ORDER BY ts_rank_cd(c.search_tsv, q) DESC, c.chunk_index ASC) AS rank
		FROM knowledge_chunks c
		JOIN knowledge_documents d ON d.id = c.document_id
		CROSS JOIN to_tsquery('simple', ?) q
		WHERE c.knowledge_base_id = ? AND c.search_tsv @@ q
		ORDER BY rank
		LIMIT ?`,
		tsQuery, kbID, limit,
	).Scan(&rows).Error
	return rows, err
}

// WithTx 在一个事务里执行 fn，出错回滚。知识库删除（库 + 文档 + 分块）
// 用它保证原子。
func (r *Repo) WithTx(ctx context.Context, fn func(tx store) error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(&Repo{db: tx})
	})
}

// 确保 Repo 实现 store 接口（编译期检查）。
var _ store = (*Repo)(nil)
