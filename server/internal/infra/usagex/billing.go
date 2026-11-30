package usagex

// 实际消耗对账的窄读写。usage_logs 的所有读写都留在本包：对账模块
// （usagebill）取候选、回填金额、读写游标与远端日志账本、按会话与渠道
// 汇总展示口径，一律经 BillingStore，不自己拼 usage_logs 的 SQL。
// 金额全部走十进制字符串（NUMERIC 不经 float64），条件更新保证「一条本地
// 记录只被对一次」「同一条远端日志只被消费一次」。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 费用来源（usage_logs.cost_source）。
const (
	CostSourceUnknown  = "unknown"  // 未知：待对账，或渠道不支持
	CostSourceBilled   = "billed"   // 渠道实际扣费（对账回填）
	CostSourceReported = "reported" // 调用方自己算的
)

// BillingStore 对账与展示用的窄读写器，构造后可并发使用。
type BillingStore struct{ db *gorm.DB }

// NewBillingStore 构造对账读写器。
func NewBillingStore(db *gorm.DB) *BillingStore { return &BillingStore{db: db} }

// BaseHash 渠道根地址的去重键：SHA-256 十六进制。同一中转站的多个渠道
// 共用这个键，配合远端日志的唯一键做跨渠道去重。
func BaseHash(rootURL string) string {
	sum := sha256.Sum256([]byte(rootURL))
	return hex.EncodeToString(sum[:])
}

// KeyHash 渠道密钥的去重键：SHA-256 十六进制（不是密文也不是明文）。
// 两个渠道共用一把 Key 时它们拉到的是同一批远端日志，对账候选按
// （根地址哈希，密钥哈希）圈定，第二个渠道的记录才对得上。
func KeyHash(apiKey string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(apiKey)))
	return hex.EncodeToString(sum[:])
}

// BillableRecord 是一条待对账的本地用量记录（cost_source = unknown）。
// 只带匹配需要的最小字段，不含任何密钥。
type BillableRecord struct {
	ID           string    `gorm:"column:id"`
	UserID       string    `gorm:"column:user_id"`
	ProviderID   string    `gorm:"column:provider_id"` // 空串表示无渠道
	BusinessType string    `gorm:"column:business_type"`
	Model        string    `gorm:"column:model"`
	InputTokens  int64     `gorm:"column:input_tokens"`
	OutputTokens int64     `gorm:"column:output_tokens"`
	SessionID    string    `gorm:"column:session_id"` // 空串表示无会话
	CreatedAt    time.Time `gorm:"column:created_at"`
}

// UnknownProviders 返回 since 以来还有未计价记录的渠道 ID（去重）。
// 对账周期任务用它决定「哪些渠道本轮需要打扰上游」。
func (s *BillingStore) UnknownProviders(ctx context.Context, since time.Time) ([]string, error) {
	if s.db == nil {
		return nil, ErrNoDB
	}
	var ids []string
	err := s.db.WithContext(ctx).Table("usage_logs").
		Where("provider_id IS NOT NULL AND cost_source = ? AND created_at >= ?", CostSourceUnknown, since).
		Distinct().
		Pluck("provider_id::text", &ids).Error
	return ids, err
}

// UnknownInWindow 取一批渠道在 [from, to) 内的未计价记录，按时间升序
// （多条候选取时间最近的匹配，稳定顺序让结果可复现）。
func (s *BillingStore) UnknownInWindow(ctx context.Context, providerIDs []string, from, to time.Time) ([]BillableRecord, error) {
	if s.db == nil {
		return nil, ErrNoDB
	}
	if len(providerIDs) == 0 {
		return nil, nil
	}
	var rows []BillableRecord
	err := s.db.WithContext(ctx).Table("usage_logs").
		Where("provider_id IN ? AND cost_source = ? AND created_at >= ? AND created_at < ?",
			providerIDs, CostSourceUnknown, from, to).
		Select(`id, user_id, COALESCE(provider_id::text, '') AS provider_id,
		       business_type, model, input_tokens, output_tokens,
		       COALESCE(session_id::text, '') AS session_id, created_at`).
		Order("created_at").
		Scan(&rows).Error
	return rows, err
}

// ApplyBilledCost 按 ID 回填实际金额，仅当记录仍是 unknown 时生效
// （并发对账、重复处理都只会成功一次）。cost 是 6 位小数的十进制字符串，
// detail 为对账明细（可 nil）。返回是否真的更新了。
func (s *BillingStore) ApplyBilledCost(ctx context.Context, usageLogID, cost string, detail map[string]any) (bool, error) {
	if s.db == nil {
		return false, ErrNoDB
	}
	var detailJSON *string
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return false, err
		}
		s := string(b)
		detailJSON = &s
	}
	res := s.db.WithContext(ctx).Exec(
		`UPDATE usage_logs SET cost = ?::numeric, cost_source = ?, billing_detail = ?::jsonb
		 WHERE id = ? AND cost_source = ?`,
		cost, CostSourceBilled, detailJSON, usageLogID, CostSourceUnknown)
	return res.RowsAffected == 1, res.Error
}

// BillingProviderState 是 usage_billing_providers 一行（渠道对账游标）。
// QuotaPerUnit/Rate 用字符串承载 NUMERIC（SQL 里 ::text），金额运算不过 float64。
type BillingProviderState struct {
	ProviderID   string     `gorm:"column:provider_id"`
	BaseHash     string     `gorm:"column:base_hash"`
	Supported    bool       `gorm:"column:supported"`
	QuotaPerUnit *string    `gorm:"column:quota_per_unit"`
	Currency     string     `gorm:"column:currency"`
	Rate         *string    `gorm:"column:rate"`
	Cursor       *int64     `gorm:"column:cursor"`
	LastSyncedAt *time.Time `gorm:"column:last_synced_at"`
	LastProbedAt *time.Time `gorm:"column:last_probed_at"` // 复探只看它；拉取成功不刷新
	KeyHash      string     `gorm:"column:key_hash"`
	LastError    *string    `gorm:"column:last_error"`
	UpdatedAt    time.Time  `gorm:"column:updated_at"`
}

// BillingProviderUpsert 是探测结论的写入参数。QuotaPerUnit/Rate 空串表示 NULL
// （探测到「不支持」时没有换算参数可写）。
type BillingProviderUpsert struct {
	ProviderID   string
	BaseHash     string
	KeyHash      string // 本轮拉取所用密钥的 SHA-256；空串写空串（还没拉过）
	Supported    bool
	QuotaPerUnit string
	Currency     string
	Rate         string
}

// UpsertBillingProviderProbe 写入/更新探测结论，同步 last_probed_at 与
// last_synced_at 并清空 last_error（探测是成功完成的请求，失败走
// SaveBillingSyncError）。last_probed_at 只在探测时刷新：是否复探按它算，
// 每轮拉取成功不碰它，活跃渠道才会按 24 小时的节奏复探。
func (s *BillingStore) UpsertBillingProviderProbe(ctx context.Context, u BillingProviderUpsert) error {
	if s.db == nil {
		return ErrNoDB
	}
	var qpu, rate any
	if u.QuotaPerUnit != "" {
		qpu = u.QuotaPerUnit
	}
	if u.Rate != "" {
		rate = u.Rate
	}
	return s.db.WithContext(ctx).Exec(
		`INSERT INTO usage_billing_providers
		   (provider_id, base_hash, key_hash, supported, quota_per_unit, currency, rate,
		    last_probed_at, last_synced_at, updated_at)
		 VALUES (?, ?, ?, ?, ?::numeric, ?, ?::numeric, now(), now(), now())
		 ON CONFLICT (provider_id) DO UPDATE SET
		   base_hash = EXCLUDED.base_hash,
		   key_hash = EXCLUDED.key_hash,
		   supported = EXCLUDED.supported,
		   quota_per_unit = EXCLUDED.quota_per_unit,
		   currency = EXCLUDED.currency,
		   rate = EXCLUDED.rate,
		   last_probed_at = EXCLUDED.last_probed_at,
		   last_synced_at = EXCLUDED.last_synced_at,
		   last_error = NULL,
		   updated_at = now()`,
		u.ProviderID, u.BaseHash, u.KeyHash, u.Supported, qpu, u.Currency, rate).Error
}

// BillingStates 批量取渠道的对账游标行（展示接口用）。
func (s *BillingStore) BillingStates(ctx context.Context, providerIDs []string) ([]BillingProviderState, error) {
	if s.db == nil {
		return nil, ErrNoDB
	}
	if len(providerIDs) == 0 {
		return nil, nil
	}
	var rows []BillingProviderState
	err := s.db.WithContext(ctx).Table("usage_billing_providers").
		Where("provider_id IN ?", providerIDs).
		Select(`provider_id::text AS provider_id, base_hash, supported,
		       quota_per_unit::text AS quota_per_unit, currency, rate::text AS rate,
		       cursor, last_synced_at, last_probed_at, key_hash, last_error, updated_at`).
		Scan(&rows).Error
	return rows, err
}

// SaveBillingSyncOK 记一次成功拉取：刷新 last_synced_at 并清空 last_error。
// cursor 非 nil 时推进游标（本轮见过的最大远端秒级时间）；nil 表示本轮没
// 拉到日志，游标原地不动（不再每轮后退 60 秒，重叠窗靠下轮的起点偏移覆盖）。
func (s *BillingStore) SaveBillingSyncOK(ctx context.Context, providerID string, cursor *int64) error {
	if s.db == nil {
		return ErrNoDB
	}
	return s.db.WithContext(ctx).Exec(
		`UPDATE usage_billing_providers
		 SET cursor = COALESCE(?, cursor), last_synced_at = now(), last_error = NULL, updated_at = now()
		 WHERE provider_id = ?`, cursor, providerID).Error
}

// ClearBillingCursor 清空渠道的拉取游标：渠道换了站点（根地址哈希变化）时，
// 旧站的游标对新站没有意义，必须从首拉窗重来；顺带清掉旧站的失败原因。
func (s *BillingStore) ClearBillingCursor(ctx context.Context, providerID string) error {
	if s.db == nil {
		return ErrNoDB
	}
	return s.db.WithContext(ctx).Exec(
		`UPDATE usage_billing_providers
		 SET cursor = NULL, last_error = NULL, updated_at = now()
		 WHERE provider_id = ?`, providerID).Error
}

// SaveBillingSyncError 记一次失败原因（中文说明，不含密钥），游标不动，
// 下一轮从原游标的重叠窗重拉。
func (s *BillingStore) SaveBillingSyncError(ctx context.Context, providerID string, msg string) error {
	if s.db == nil {
		return ErrNoDB
	}
	return s.db.WithContext(ctx).Exec(
		`UPDATE usage_billing_providers
		 SET last_error = ?, updated_at = now()
		 WHERE provider_id = ?`, msg, providerID).Error
}

// BillingEntry 是 usage_billing_entries 一行（远端消耗日志账本）。
type BillingEntry struct {
	ID       string `gorm:"column:id"`
	BaseHash string `gorm:"column:base_hash"`
	KeyHash  string `gorm:"column:key_hash"`
	// RemoteLogID 是远端日志的稳定键（最长 128 字符，迁移 000052）：优先
	// upstream_request_id，其次 request_id，都没有时为计费要素的 SHA-256。
	// 远端返回的原始 id 实测是「按时间倒序的行号」（会平移），只作展示
	// 不参与去重；列本身是 TEXT，长度上限约束在写入侧。
	RemoteLogID      string    `gorm:"column:remote_log_id"`
	ProviderID       *string   `gorm:"column:provider_id"`
	UsageLogID       *string   `gorm:"column:usage_log_id"`
	Model            string    `gorm:"column:model"`
	Quota            string    `gorm:"column:quota"` // 十进制字符串（NUMERIC）
	Cost             string    `gorm:"column:cost"`  // 十进制字符串（NUMERIC）
	PromptTokens     *int64    `gorm:"column:prompt_tokens"`
	CompletionTokens *int64    `gorm:"column:completion_tokens"`
	BilledAt         time.Time `gorm:"column:billed_at"`
	Detail           *string   `gorm:"column:detail"` // JSON 字符串，可空
	CreatedAt        time.Time `gorm:"column:created_at"`
}

// InsertBillingEntry 落一条远端日志。(base_hash, remote_log_id) 唯一：
// remote_log_id 必须是调用方算好的稳定键（upstream_request_id 优先，其次
// request_id，兜底计费要素 SHA-256；见 usagequery.Log.StableKey），冲突
// 说明这条远端日志已被处理过（别的渠道先用同一把 Key 拉到了它），不动
// 任何行并返回 false——调用方读出已有行区分「已对上」与「还没对上」，
// 还没对上的下一轮重跑匹配，防止重复计费也不漏计费。
func (s *BillingStore) InsertBillingEntry(ctx context.Context, e BillingEntry) (bool, error) {
	if s.db == nil {
		return false, ErrNoDB
	}
	var prov, detail any
	if e.ProviderID != nil && *e.ProviderID != "" {
		prov = *e.ProviderID
	}
	if e.Detail != nil && *e.Detail != "" {
		detail = *e.Detail
	}
	res := s.db.WithContext(ctx).Exec(
		`INSERT INTO usage_billing_entries
		   (id, base_hash, key_hash, remote_log_id, provider_id, model, quota, cost,
		    prompt_tokens, completion_tokens, billed_at, detail)
		 VALUES (?, ?, ?, ?, ?, ?, ?::numeric, ?::numeric, ?, ?, ?, ?::jsonb)
		 ON CONFLICT (base_hash, remote_log_id) DO NOTHING`,
		e.ID, e.BaseHash, e.KeyHash, e.RemoteLogID, prov, e.Model, e.Quota, e.Cost,
		e.PromptTokens, e.CompletionTokens, e.BilledAt, detail)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected == 1, nil
}

// BillingEntryByKey 按唯一键读一条账本行；没有返回 (nil, nil)。插入冲突时
// 调用方用它区分「已对上」（usage_log_id 非空）与「还没对上」。
func (s *BillingStore) BillingEntryByKey(ctx context.Context, baseHash, remoteLogID string) (*BillingEntry, error) {
	if s.db == nil {
		return nil, ErrNoDB
	}
	var row BillingEntry
	err := s.db.WithContext(ctx).Table("usage_billing_entries").
		Where("base_hash = ? AND remote_log_id = ?", baseHash, remoteLogID).
		Select(`id, base_hash, key_hash, remote_log_id, provider_id::text AS provider_id,
		       usage_log_id::text AS usage_log_id, model, quota::text AS quota,
		       cost::text AS cost, prompt_tokens, completion_tokens, billed_at, detail, created_at`).
		Scan(&row).Error
	if err != nil {
		return nil, err
	}
	if row.ID == "" {
		return nil, nil
	}
	return &row, nil
}

// UnmatchedBillingEntries 取一个站点（同根地址哈希）同一把 Key 下还没对上
// 本地记录的账本行，billed_at 不早于 since（匹配窗内才值得重试），按时间
// 升序返回。每轮对账开头拿它们重跑匹配：本地用量是异步批量落库的，远端
// 日志常常先到，上一轮对不上的下一轮就对了。
func (s *BillingStore) UnmatchedBillingEntries(ctx context.Context, baseHash, keyHash string, since time.Time) ([]BillingEntry, error) {
	if s.db == nil {
		return nil, ErrNoDB
	}
	var rows []BillingEntry
	err := s.db.WithContext(ctx).Table("usage_billing_entries").
		Where("base_hash = ? AND key_hash = ? AND usage_log_id IS NULL AND billed_at >= ?",
			baseHash, keyHash, since).
		Select(`id, base_hash, key_hash, remote_log_id, provider_id::text AS provider_id,
		       usage_log_id::text AS usage_log_id, model, quota::text AS quota,
		       cost::text AS cost, prompt_tokens, completion_tokens, billed_at, detail, created_at`).
		Order("billed_at ASC").
		Scan(&rows).Error
	return rows, err
}

// AttachBillingEntry 匹配成功后把远端日志挂到本地记录上。
func (s *BillingStore) AttachBillingEntry(ctx context.Context, entryID, usageLogID string) error {
	if s.db == nil {
		return ErrNoDB
	}
	return s.db.WithContext(ctx).Exec(
		`UPDATE usage_billing_entries SET usage_log_id = ? WHERE id = ?`,
		usageLogID, entryID).Error
}

// PendingCounts 一批渠道在 since 之后未计价的调用次数（按渠道分组）。
// 渠道对账状态接口用它提示「还有 N 次费用待对账」。
func (s *BillingStore) PendingCounts(ctx context.Context, providerIDs []string, since time.Time) (map[string]int64, error) {
	if s.db == nil {
		return nil, ErrNoDB
	}
	out := make(map[string]int64, len(providerIDs))
	if len(providerIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ProviderID string `gorm:"column:provider_id"`
		Calls      int64  `gorm:"column:calls"`
	}
	err := s.db.WithContext(ctx).Table("usage_logs").
		Where("provider_id IN ? AND cost_source = ? AND created_at >= ?",
			providerIDs, CostSourceUnknown, since).
		Select("provider_id::text AS provider_id, COUNT(*) AS calls").
		Group("provider_id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ProviderID] = r.Calls
	}
	return out, nil
}

// SessionBillingSummary 一个会话的实时费用汇总。
// Cost 是全部记录的费用合计（十进制字符串）；HasBilled 为假表示一条都没
// 对上实际金额，对外应展示 null 而不是 0。
type SessionBillingSummary struct {
	InputTokens   int64  `gorm:"column:input_tokens"`
	OutputTokens  int64  `gorm:"column:output_tokens"`
	Cost          string `gorm:"column:cost"`
	BilledCalls   int64  `gorm:"column:billed_calls"`
	UnbilledCalls int64  `gorm:"column:unbilled_calls"`
}

// SessionBilling 按用户 + 会话聚合本地用量。user_id 条件与归属校验网关
// 双保险：即使网关误判，别人的会话也查不出任何记录。
func (s *BillingStore) SessionBilling(ctx context.Context, userID, sessionID string) (SessionBillingSummary, error) {
	if s.db == nil {
		return SessionBillingSummary{}, ErrNoDB
	}
	var row SessionBillingSummary
	err := s.db.WithContext(ctx).Table("usage_logs").
		Where("user_id = ? AND session_id = ?", userID, sessionID).
		Select(`COALESCE(SUM(input_tokens), 0) AS input_tokens,
		       COALESCE(SUM(output_tokens), 0) AS output_tokens,
		       COALESCE(SUM(cost), 0)::text AS cost,
		       COUNT(*) FILTER (WHERE cost_source <> ?) AS billed_calls,
		       COUNT(*) FILTER (WHERE cost_source = ?) AS unbilled_calls`,
			CostSourceUnknown, CostSourceUnknown).
		Scan(&row).Error
	return row, err
}
