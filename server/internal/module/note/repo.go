package note

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// repo 笔记模块的数据访问（GORM）。仅本模块可用，跨模块协作走 service 接口。
type repo struct {
	db *gorm.DB
}

// NewRepo 构造数据访问，装配层（registry）调用；返回 store 接口便于测试替换。
func NewRepo(db *gorm.DB) store { return &repo{db: db} }

// errRowGone 行不存在或不属于当前用户的内部信号：上层映射为通用 404
// （越权与不存在同一响应，不泄露存在性）。
var errRowGone = errors.New("笔记不存在")

// newID 生成一个应用层 ID（uuid v7 字符串）。
func newID() string { return idgen.NewID() }

// CreateNote 写入一条笔记（ID 与时间戳由 service 填好）。
func (r *repo) CreateNote(ctx context.Context, n *Note) error {
	return r.db.WithContext(ctx).Create(n).Error
}

// GetNote 按 ID 取本人笔记；非本人或不存在返回 errRowGone（上层映射
// 404，越权与不存在同一响应，不泄露存在性）。
func (r *repo) GetNote(ctx context.Context, userID, id string) (*Note, error) {
	var n Note
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&n).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errRowGone
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// ListNotes 本人笔记分页列表：updated_at 倒序（同刻按 id 倒序稳定排序，
// 翻页不重不漏依赖稳定顺序）；tag 精确匹配、q 标题与正文模糊匹配。
func (r *repo) ListNotes(ctx context.Context, userID string, f ListFilter, page, pageSize int) ([]Note, int64, error) {
	q := r.db.WithContext(ctx).Model(&Note{}).Where("user_id = ?", userID)
	if f.Tag != "" {
		// 包含语义（tags @>）与「精确匹配一个标签」等价（标签是标量），
		// 且能走 tags 的 GIN 索引
		q = q.Where("tags @> ARRAY[?]::text[]", f.Tag)
	}
	if f.Q != "" {
		pat := escapeLike(f.Q)
		q = q.Where("title ILIKE ? OR content ILIKE ?", pat, pat)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []Note
	err := q.Order("updated_at DESC, id DESC").
		Limit(pageSize).Offset((page - 1) * pageSize).
		Find(&out).Error
	return out, total, err
}

// UpdateNoteFields 按 ID 修改本人笔记的指定列（PATCH 语义）。
func (r *repo) UpdateNoteFields(ctx context.Context, userID, id string, fields map[string]any) error {
	res := r.db.WithContext(ctx).Model(&Note{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(fields)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// DeleteNote 删除本人的一条笔记。
func (r *repo) DeleteNote(ctx context.Context, userID, id string) error {
	res := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&Note{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// CountNotes 统计本人的笔记总数（数量上限用）。
func (r *repo) CountNotes(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Note{}).
		Where("user_id = ?", userID).
		Count(&n).Error
	return n, err
}

// ListTags 本人的全部标签及各标签下的笔记数（侧栏用）：unnest 展开
// tags 后按标签聚合，笔记数倒序、同数按标签名升序稳定排序。
func (r *repo) ListTags(ctx context.Context, userID string) ([]TagCount, error) {
	var out []TagCount
	err := r.db.WithContext(ctx).Raw(`
		SELECT t.tag AS tag, count(*) AS note_count
		FROM (SELECT unnest(tags) AS tag FROM notes WHERE user_id = ?) t
		GROUP BY t.tag
		ORDER BY note_count DESC, t.tag ASC`, userID).Scan(&out).Error
	return out, err
}

// SearchNotes 全局搜索本人的笔记：标题与正文都匹配（ILIKE，不建索引
// —— 数组标签不参与匹配），updated_at 降序、同刻按 id 倒序，最多返回
// limit 条。
func (r *repo) SearchNotes(ctx context.Context, userID, q string, limit int) ([]Note, error) {
	pat := escapeLike(q)
	var out []Note
	err := r.db.WithContext(ctx).Model(&Note{}).
		Where("user_id = ? AND (title ILIKE ? OR content ILIKE ?)", userID, pat, pat).
		Order("updated_at DESC, id DESC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// TagCount 是标签聚合的一行：标签名与该标签下的笔记数。
type TagCount struct {
	Tag       string
	NoteCount int64
}

// escapeLike 转义 ILIKE 模式里的通配符与转义符，防止用户输入 % _ \ 全表扫。
func escapeLike(q string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(q) + "%"
}
