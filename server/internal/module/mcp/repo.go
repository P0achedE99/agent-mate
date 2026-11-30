package mcp

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	Create(ctx context.Context, s *McpServer) error
	GetByID(ctx context.Context, userID, id string) (*McpServer, error)
	List(ctx context.Context, userID, q string, offset, limit int) ([]McpServer, int64, error)
	Save(ctx context.Context, s *McpServer) error
	// UpdateDiscoverResult 只更新发现相关的列（发现是 15 秒级的长操作，
	// 期间用户的配置修改不能被旧值整行回滚）。
	UpdateDiscoverResult(ctx context.Context, userID, id string, tools McpToolList, status string, lastErr *string, discoveredAt *time.Time) error
	Delete(ctx context.Context, userID, id string) (bool, error)
	ExistsName(ctx context.Context, userID, name string) (bool, error)
}

// Repo 是 mcp_servers 表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// Create 插入一条 MCP 服务器记录（ID 由应用层生成）。预查 ExistsName 之后
// 仍可能并发撞唯一索引（user_id+name），把它归一成与预查同样的业务错误，
// 并发重名创建得到 13601 而不是 500。
func (r *Repo) Create(ctx context.Context, s *McpServer) error {
	if s.ID == "" {
		s.ID = idgen.NewID()
	}
	err := r.db.WithContext(ctx).Create(s).Error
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

// GetByID 取当前用户的指定 MCP 服务器；不存在返回 (nil, nil)。
// 访问别人的服务器与不存在的同样返回 nil，由上层归一为 404。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*McpServer, error) {
	var s McpServer
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&s).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &s, nil
}

// List 按最近更新倒序分页返回用户的 MCP 服务器，q 模糊匹配名称，附总数。
func (r *Repo) List(ctx context.Context, userID, q string, offset, limit int) ([]McpServer, int64, error) {
	query := r.db.WithContext(ctx).Model(&McpServer{}).Where("user_id = ?", userID)
	if q = strings.TrimSpace(q); q != "" {
		like := "%" + escapeLike(q) + "%"
		query = query.Where("name ILIKE ?", like)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []McpServer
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

// Save 全量更新一条 MCP 服务器（先查后改的场景），并刷新 updated_at。
func (r *Repo) Save(ctx context.Context, s *McpServer) error {
	return r.db.WithContext(ctx).Model(&McpServer{}).
		Where("id = ? AND user_id = ?", s.ID, s.UserID).
		Updates(map[string]any{
			"name":                  s.Name,
			"description":           s.Description,
			"transport":             s.Transport,
			"url":                   s.URL,
			"auth_header_encrypted": s.AuthHeaderEncrypted,
			"auth_header_masked":    s.AuthHeaderMasked,
			"sensitive":             s.Sensitive,
			"tools":                 s.Tools,
			"status":                s.Status,
			"last_error":            s.LastError,
			"discovered_at":         s.DiscoveredAt,
			"updated_at":            time.Now().UTC(),
		}).Error
}

// UpdateDiscoverResult 只写发现相关的列（tools/status/last_error/
// discovered_at 与 updated_at）。发现要连真实上游、最长 15 秒，期间用户
// 改的名称/地址/鉴权头不能被读改写时的旧值回滚——所以不整行 Save。
// discoveredAt 为 nil 时不清空该列（发现失败保留上次成功时间）。
func (r *Repo) UpdateDiscoverResult(ctx context.Context, userID, id string, tools McpToolList, status string, lastErr *string, discoveredAt *time.Time) error {
	updates := map[string]any{
		"tools":      tools,
		"status":     status,
		"last_error": lastErr,
		"updated_at": time.Now().UTC(),
	}
	if discoveredAt != nil {
		updates["discovered_at"] = *discoveredAt
	}
	return r.db.WithContext(ctx).Model(&McpServer{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(updates).Error
}

// Delete 删除当前用户的指定 MCP 服务器，返回是否删除了行。
func (r *Repo) Delete(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&McpServer{})
	return res.RowsAffected > 0, res.Error
}

// ExistsName 检查用户内是否已有同名 MCP 服务器（唯一索引 user_id+name）。
func (r *Repo) ExistsName(ctx context.Context, userID, name string) (bool, error) {
	var exists bool
	err := r.db.WithContext(ctx).Model(&McpServer{}).
		Where("user_id = ? AND name = ?", userID, name).
		Select("1").Limit(1).
		Scan(&exists).Error
	// Scan 到没有行时 exists 保持零值，不会报错
	return exists, err
}

// ensure Repo 实现 store 接口（编译期检查）。
var _ store = (*Repo)(nil)
