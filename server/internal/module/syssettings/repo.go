package syssettings

import (
	"context"
	"encoding/json"
	"fmt"

	"gorm.io/gorm"
)

// Repo 是 system_settings 表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// storedSetting 是一行存储值的扫描载体：value 是 JSONB 标量的原始字节。
type storedSetting struct {
	Key   string          `gorm:"column:key"`
	Value json.RawMessage `gorm:"column:value"`
}

// TableName 绑定真表名：只读扫描载体，不映射结构体复数默认表名。
func (storedSetting) TableName() string { return "system_settings" }

// LoadKnown 读给定键集合的存储值，返回 键 → jsonb 标量原始字节；
// 没有对应行的键不出现在结果里（读取方按默认值处理）。
func (r *Repo) LoadKnown(ctx context.Context, ks []string) (map[string]json.RawMessage, error) {
	var rows []storedSetting
	if err := r.db.WithContext(ctx).
		Where("key IN ?", ks).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]json.RawMessage, len(rows))
	for _, row := range rows {
		out[row.Key] = row.Value
	}
	return out, nil
}

// UpsertAll 在一个事务里写一批键的 jsonb 标量值（值必须已是合法 JSON）。
// 与 app 引导步骤同一条 SQL 形状：冲突时只更新值与更新时间（key 不是
// PostgreSQL 的保留字，无需引号）。整体事务保证「要么全写、要么全不写」，
// 不会留下半截更新。
func (r *Repo) UpsertAll(ctx context.Context, kv map[string]string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for k, raw := range kv {
			if err := tx.Exec(
				`INSERT INTO system_settings (key, value, updated_at) VALUES (?, ?::jsonb, now())
				 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
				k, raw).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// decodeScalar 把 jsonb 标量解码成 any（bool/string/数字等）。
func decodeScalar(raw json.RawMessage) (any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("设置值不是合法 JSON: %w", err)
	}
	return v, nil
}

// 编译期确认 *Repo 实现 store 接口。
var _ store = (*Repo)(nil)
