package tool

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// Repo 是 tools 表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// Create 插入一条工具记录（ID 由应用层生成）。预查 ExistsName 之后仍可能
// 并发撞唯一索引（user_id+name），归一成与预查同样的业务错误：并发重名
// 创建得到 13601 而不是 500（与 MCP 模块同一做法）。
func (r *Repo) Create(ctx context.Context, t *Tool) error {
	if t.ID == "" {
		t.ID = idgen.NewID()
	}
	err := r.db.WithContext(ctx).Create(t).Error
	if isUniqueViolation(err) {
		return errNameConflict
	}
	return err
}

// isUniqueViolation 判断数据库错误是否为唯一约束冲突（SQLSTATE 23505）。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// GetByID 取当前用户的指定工具；不存在返回 (nil, nil)。
// 访问别人的工具与不存在的工具同样返回 nil，由上层归一为 404。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*Tool, error) {
	var t Tool
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&t).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &t, nil
}

// List 按最近更新倒序分页返回用户工具，q 模糊匹配名称与显示名，附总数。
func (r *Repo) List(ctx context.Context, userID, q string, offset, limit int) ([]Tool, int64, error) {
	query := r.db.WithContext(ctx).Model(&Tool{}).Where("user_id = ?", userID)
	if q = strings.TrimSpace(q); q != "" {
		like := "%" + escapeLike(q) + "%"
		query = query.Where("(name ILIKE ? OR display_name ILIKE ?)", like, like)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []Tool
	err := query.
		Order("updated_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// escapeLike 转义 ILIKE 模式里的通配符，避免用户输入的 % _ 当通配符用。
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "%", `\%`)
	return strings.ReplaceAll(s, "_", `\_`)
}

// Save 全量更新一条工具（先查后改的场景），并刷新 updated_at。
func (r *Repo) Save(ctx context.Context, t *Tool) error {
	return r.db.WithContext(ctx).Model(&Tool{}).
		Where("id = ? AND user_id = ?", t.ID, t.UserID).
		Updates(map[string]any{
			"name":              t.Name,
			"display_name":      t.DisplayName,
			"description":       t.Description,
			"kind":              t.Kind,
			"definition":        t.Definition,
			"api_key_encrypted": t.APIKeyEncrypted,
			"api_key_masked":    t.APIKeyMasked,
			"sensitive":         t.Sensitive,
			"updated_at":        time.Now().UTC(),
		}).Error
}

// Delete 删除当前用户的指定工具，返回是否删除了行。
func (r *Repo) Delete(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&Tool{})
	return res.RowsAffected > 0, res.Error
}

// ExistsName 检查用户内是否已有同名工具（唯一索引 user_id+name）。
func (r *Repo) ExistsName(ctx context.Context, userID, name string) (bool, error) {
	var exists bool
	err := r.db.WithContext(ctx).Model(&Tool{}).
		Where("user_id = ? AND name = ?", userID, name).
		Select("1").Limit(1).
		Scan(&exists).Error
	// Scan 到没有行时 exists 保持零值，不会报错
	return exists, err
}

// GetByName 按名取当前用户的工具（对话运行时按名解析用）；
// 不存在返回 (nil, nil)。
func (r *Repo) GetByName(ctx context.Context, userID, name string) (*Tool, error) {
	var t Tool
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND name = ?", userID, name).
		First(&t).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &t, nil
}

// ensure Repo 实现 store 接口（编译期检查）。
var _ store = (*Repo)(nil)
