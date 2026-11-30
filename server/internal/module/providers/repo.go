package providers

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// Repo 是 providers 表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// Create 插入一条渠道记录（ID 由应用层生成）。
func (r *Repo) Create(ctx context.Context, p *Provider) error {
	if p.ID == "" {
		p.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(p).Error
}

// GetByID 取当前用户的指定渠道；不存在返回 (nil, nil)。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*Provider, error) {
	var p Provider
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&p).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

// List 返回当前用户自己的渠道分页列表（按创建时间倒序），附总数。
func (r *Repo) List(ctx context.Context, userID string, offset, limit int) ([]Provider, int64, error) {
	var total int64
	if err := r.db.WithContext(ctx).Model(&Provider{}).
		Where("user_id = ?", userID).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []Provider
	err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("created_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// Save 全量更新一条渠道（先查后改的场景），并刷新 updated_at。
// 按主键匹配：懒迁移回写等场景对象同样来自本用户的查询，归属校验已在
// service 层完成。
func (r *Repo) Save(ctx context.Context, p *Provider) error {
	return r.db.WithContext(ctx).Model(&Provider{}).
		Where("id = ?", p.ID).
		Updates(map[string]any{
			"name":              p.Name,
			"type":              p.Type,
			"base_url":          p.BaseURL,
			"api_key_encrypted": p.APIKeyEncrypted,
			"api_key_masked":    p.APIKeyMasked,
			"capabilities":      p.Capabilities,
			"models":            p.Models,
			"speech_voice":      p.SpeechVoice,
			"is_default":        p.IsDefault,
			"status":            p.Status,
			"updated_at":        time.Now().UTC(),
		}).Error
}

// Delete 删除当前用户的指定渠道，返回是否删除了行。
func (r *Repo) Delete(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&Provider{})
	return res.RowsAffected > 0, res.Error
}

// CountByUser 统计用户渠道数（引导幂等判断用）。
func (r *Repo) CountByUser(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Provider{}).
		Where("user_id = ?", userID).Count(&n).Error
	return n, err
}

// ExistsName 检查用户内是否已有同名渠道（唯一索引 user_id+name）。
func (r *Repo) ExistsName(ctx context.Context, userID, name string) (bool, error) {
	var exists bool
	err := r.db.WithContext(ctx).Model(&Provider{}).
		Where("user_id = ? AND name = ?", userID, name).
		Select("1").Limit(1).
		Scan(&exists).Error
	// Scan 到没有行时 exists 保持零值，不会报错
	return exists, err
}

// ClearDefaults 清掉用户全部渠道的默认标记（SetDefault 用）。
func (r *Repo) ClearDefaults(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Model(&Provider{}).
		Where("user_id = ?", userID).
		Update("is_default", false).Error
}

// SetDefaultFlag 把指定渠道标记为默认（同一事务里配合 ClearDefaults 使用）。
func (r *Repo) SetDefaultFlag(ctx context.Context, userID, id string) error {
	return r.db.WithContext(ctx).Model(&Provider{}).
		Where("id = ? AND user_id = ?", id, userID).
		Update("is_default", true).Error
}

// WithTx 在事务里执行（SetDefault 需要清默认+置默认原子完成）。
func (r *Repo) WithTx(ctx context.Context, fn func(tx store) error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(&Repo{db: tx})
	})
}

// FindDefault 取用户在指定能力下的默认渠道（is_default 为真且具备该能力，
// 取最新的一个）；没有返回 (nil, nil)。
func (r *Repo) FindDefault(ctx context.Context, userID, capability string) (*Provider, error) {
	return r.findWithCapability(ctx, userID, capability, true)
}

// FindNewestEnabled 取用户具备指定能力的最新启用渠道；没有返回 (nil, nil)。
func (r *Repo) FindNewestEnabled(ctx context.Context, userID, capability string) (*Provider, error) {
	return r.findWithCapability(ctx, userID, capability, false)
}

// findWithCapability 按 jsonb 包含语义筛能力。默认渠道优先 is_default 标记，
// 兜底按创建时间取最新启用的。
func (r *Repo) findWithCapability(ctx context.Context, userID, capability string, onlyDefault bool) (*Provider, error) {
	capJSON, err := json.Marshal([]string{capability})
	if err != nil {
		return nil, err
	}
	q := r.db.WithContext(ctx).
		Where("user_id = ? AND status = ? AND capabilities @> ?::jsonb", userID, statusEnabled, string(capJSON))
	if onlyDefault {
		q = q.Where("is_default = ?", true)
	}
	var p Provider
	err = q.Order("created_at DESC, id DESC").First(&p).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

// ListEnabledByIDs 按渠道 ID 列表取启用中的指定类型渠道（跨用户，不分页）。
// 仅供 Worker 的用量对账任务经 service 的窄方法使用：只取本轮有活动用量的
// 渠道并解密它们的密钥，没有活动的渠道不解密（缩小明文密钥暴露面）；
// 按创建时间升序让每轮对账的处理顺序稳定。
func (r *Repo) ListEnabledByIDs(ctx context.Context, providerType string, providerIDs []string) ([]Provider, error) {
	var out []Provider
	err := r.db.WithContext(ctx).
		Where("status = ? AND type = ? AND id IN ?", statusEnabled, providerType, providerIDs).
		Order("created_at ASC, id ASC").
		Find(&out).Error
	return out, err
}
