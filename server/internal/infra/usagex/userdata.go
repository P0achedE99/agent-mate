// userdata.go 是 usage_logs 的用户数据导出与清理入口（数据自主权功能）。
// usage_logs 表归本包所有（用量记录器是它的唯一写入方），导出与注销清理
// 也应当在这里完成——业务模块不直接拼这张表的 SQL，同理本表的删除也走
// 这里的窄方法。registry 把 UserDataStore 适配进 accountdata 的导出器表
// 与清理表。
package usagex

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// exportedUsageLog 是导出文档里的一条用量记录：只挑业务字段，不含
// request_id / session_id 这类排障字段（它们对用户没有回看价值）。
type exportedUsageLog struct {
	ID           string  `json:"id"`
	ProviderID   *string `json:"provider_id"`
	BusinessType string  `json:"business_type"`
	Model        string  `json:"model"`
	Quantity     float64 `json:"quantity"`
	Unit         string  `json:"unit"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	Cost         float64 `json:"cost"`
	CostSource   string  `json:"cost_source"`
	CreatedAt    string  `json:"created_at"`
}

// UserDataStore 是 usage_logs 的导出与清理数据访问。实现 ExportUserData /
// PurgeUserData 后即满足 accountdata 的窄接口（Exporter / Purger）。
type UserDataStore struct {
	db *gorm.DB
}

// NewUserDataStore 构造（registry 装配调用）。
func NewUserDataStore(db *gorm.DB) *UserDataStore { return &UserDataStore{db: db} }

// usageExportPageLimit 是单次导出查询的分页大小：用量行可能很多，
// 按页循环取全，避免一次性把整表装进内存。
const usageExportPageLimit = 2000

// ExportUserData 导出该用户的全部本地用量记录（按时间升序、分页取全）。
func (s *UserDataStore) ExportUserData(ctx context.Context, userID string) (any, error) {
	out := make([]exportedUsageLog, 0, 128)
	var after string
	for {
		page := make([]struct {
			exportedUsageLog
			CreatedAtRaw time.Time `gorm:"column:created_at"`
		}, 0, usageExportPageLimit)
		q := s.db.WithContext(ctx).Table("usage_logs").
			Select(`id, provider_id, business_type, model, quantity, unit,
				input_tokens, output_tokens, cost, cost_source, created_at`).
			Where("user_id = ?", userID).
			// 游标与排序键一致：只按 id 排序（uuid v7 时间有序），分页
			// 游标用 id，同一行不会因 created_at 相同而被跳过或重复
			Order("id ASC").
			Limit(usageExportPageLimit)
		if after != "" {
			q = q.Where("id > ?", after)
		}
		if err := q.Scan(&page).Error; err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		for i := range page {
			row := page[i]
			row.exportedUsageLog.CreatedAt = row.CreatedAtRaw.UTC().Format(time.RFC3339)
			out = append(out, row.exportedUsageLog)
		}
		after = page[len(page)-1].ID
		if len(page) < usageExportPageLimit {
			break
		}
	}
	return out, nil
}

// rfc3339 统一导出里的时间格式（RFC 3339 UTC）。
func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// PurgeUserData 硬删该用户的全部用量记录。幂等：行不存在时是空操作。
// 渠道对账的账本与游标由 usagebill 模块自己的清理负责（先于本表删除，
// 它要借渠道清单定位）。
func (s *UserDataStore) PurgeUserData(ctx context.Context, userID string) error {
	return s.db.WithContext(ctx).Table("usage_logs").
		Where("user_id = ?", userID).Delete(nil).Error
}

// ---- 渠道对账（usage_billing_*）的导出与清理 ----
// 两张表归 BillingStore 所有；清理按渠道 ID 集合进行（渠道行属 providers
// 模块，ID 清单由 usagebill 服务经既有的 ProviderLister 窄接口取到）。

// exportedBillingProvider 是导出文档里的一条对账游标记录（不含密钥类字段，
// 表里本就没有；base_hash 是地址哈希，保留供用户核对是哪个中转站）。
type exportedBillingProvider struct {
	ProviderID   string   `json:"provider_id"`
	BaseHash     string   `json:"base_hash"`
	Supported    bool     `json:"supported"`
	QuotaPerUnit *float64 `json:"quota_per_unit"`
	Currency     string   `json:"currency"`
	Rate         *float64 `json:"rate"`
	Cursor       *int64   `json:"cursor"`
	LastSyncedAt *string  `json:"last_synced_at"`
	LastError    *string  `json:"last_error"`
	UpdatedAt    string   `json:"updated_at"`
}

// exportedBillingEntry 是导出文档里的一条对账账本记录。
type exportedBillingEntry struct {
	ID          string  `json:"id"`
	BaseHash    string  `json:"base_hash"`
	RemoteLogID string  `json:"remote_log_id"`
	ProviderID  *string `json:"provider_id"`
	UsageLogID  *string `json:"usage_log_id"`
	Model       string  `json:"model"`
	Quota       float64 `json:"quota"`
	Cost        float64 `json:"cost"`
	BilledAt    string  `json:"billed_at"`
	CreatedAt   string  `json:"created_at"`
}

// ExportBillingData 导出给定渠道的对账游标与账本记录。
func (s *BillingStore) ExportBillingData(ctx context.Context, providerIDs []string) (any, error) {
	if len(providerIDs) == 0 {
		return map[string]any{"billing_providers": []any{}, "billing_entries": []any{}}, nil
	}
	var providers []struct {
		exportedBillingProvider
		LastSyncedRaw *time.Time `gorm:"column:last_synced_at"`
		UpdatedAtRaw  time.Time  `gorm:"column:updated_at"`
	}
	if err := s.db.WithContext(ctx).Table("usage_billing_providers").
		Where("provider_id IN ?", providerIDs).
		Order("provider_id ASC").Scan(&providers).Error; err != nil {
		return nil, err
	}
	provOut := make([]exportedBillingProvider, 0, len(providers))
	for _, p := range providers {
		row := p.exportedBillingProvider
		if p.LastSyncedRaw != nil {
			v := rfc3339(*p.LastSyncedRaw)
			row.LastSyncedAt = &v
		}
		row.UpdatedAt = rfc3339(p.UpdatedAtRaw)
		provOut = append(provOut, row)
	}
	var entries []struct {
		exportedBillingEntry
		BilledAtRaw  time.Time `gorm:"column:billed_at"`
		CreatedAtRaw time.Time `gorm:"column:created_at"`
	}
	if err := s.db.WithContext(ctx).Table("usage_billing_entries").
		Where("provider_id IN ?", providerIDs).
		Order("id ASC").Scan(&entries).Error; err != nil {
		return nil, err
	}
	entryOut := make([]exportedBillingEntry, 0, len(entries))
	for _, e := range entries {
		row := e.exportedBillingEntry
		row.BilledAt = rfc3339(e.BilledAtRaw)
		row.CreatedAt = rfc3339(e.CreatedAtRaw)
		entryOut = append(entryOut, row)
	}
	return map[string]any{"billing_providers": provOut, "billing_entries": entryOut}, nil
}

// PurgeBillingData 删除给定渠道的对账游标与账本记录。幂等。
func (s *BillingStore) PurgeBillingData(ctx context.Context, providerIDs []string) error {
	if len(providerIDs) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Table("usage_billing_entries").
			Where("provider_id IN ?", providerIDs).Delete(nil).Error; err != nil {
			return err
		}
		return tx.Table("usage_billing_providers").
			Where("provider_id IN ?", providerIDs).Delete(nil).Error
	})
}
