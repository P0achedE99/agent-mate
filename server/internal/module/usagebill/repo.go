package usagebill

// Repo 是本模块的数据访问层：全部转发到 usagex.BillingStore 的窄方法。
// usage_logs、usage_billing_providers、usage_billing_entries 的列语义与
// SQL 都在 usagex（表的所有者），本模块不自己拼任何一张表的 SQL。

import (
	"context"
	"time"

	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
)

// Repo 数据访问。
type Repo struct {
	billing *usagex.BillingStore
}

// NewRepo 构造仓储（装配层传 usagex.NewBillingStore(c.DB)）。
func NewRepo(billing *usagex.BillingStore) *Repo { return &Repo{billing: billing} }

// store 是服务层依赖的最小数据面，单测用假实现替换。
type store interface {
	UnknownProviders(ctx context.Context, since time.Time) ([]string, error)
	UnknownInWindow(ctx context.Context, providerIDs []string, from, to time.Time) ([]usagex.BillableRecord, error)
	ApplyBilledCost(ctx context.Context, usageLogID, cost string, detail map[string]any) (bool, error)
	UpsertBillingProviderProbe(ctx context.Context, u usagex.BillingProviderUpsert) error
	BillingStates(ctx context.Context, providerIDs []string) ([]usagex.BillingProviderState, error)
	SaveBillingSyncOK(ctx context.Context, providerID string, cursor *int64) error
	SaveBillingSyncError(ctx context.Context, providerID string, msg string) error
	ClearBillingCursor(ctx context.Context, providerID string) error
	InsertBillingEntry(ctx context.Context, e usagex.BillingEntry) (bool, error)
	BillingEntryByKey(ctx context.Context, baseHash, remoteLogID string) (*usagex.BillingEntry, error)
	UnmatchedBillingEntries(ctx context.Context, baseHash, keyHash string, since time.Time) ([]usagex.BillingEntry, error)
	AttachBillingEntry(ctx context.Context, entryID, usageLogID string) error
	PendingCounts(ctx context.Context, providerIDs []string, since time.Time) (map[string]int64, error)
	SessionBilling(ctx context.Context, userID, sessionID string) (usagex.SessionBillingSummary, error)
}

// 编译期断言：Repo 实现 store。
var _ store = (*Repo)(nil)

// UnknownProviders 最近 since 里有未计价记录的渠道 ID。
func (r *Repo) UnknownProviders(ctx context.Context, since time.Time) ([]string, error) {
	return r.billing.UnknownProviders(ctx, since)
}

// UnknownInWindow 取一批渠道在时间窗内的未计价记录。
func (r *Repo) UnknownInWindow(ctx context.Context, providerIDs []string, from, to time.Time) ([]usagex.BillableRecord, error) {
	return r.billing.UnknownInWindow(ctx, providerIDs, from, to)
}

// ApplyBilledCost 按 ID 条件回填实际金额。
func (r *Repo) ApplyBilledCost(ctx context.Context, usageLogID, cost string, detail map[string]any) (bool, error) {
	return r.billing.ApplyBilledCost(ctx, usageLogID, cost, detail)
}

// UpsertBillingProviderProbe 写探测结论。
func (r *Repo) UpsertBillingProviderProbe(ctx context.Context, u usagex.BillingProviderUpsert) error {
	return r.billing.UpsertBillingProviderProbe(ctx, u)
}

// BillingStates 批量取渠道游标行。
func (r *Repo) BillingStates(ctx context.Context, providerIDs []string) ([]usagex.BillingProviderState, error) {
	return r.billing.BillingStates(ctx, providerIDs)
}

// SaveBillingSyncOK 记一次成功拉取；cursor 非 nil 推进游标，nil 原地不动。
func (r *Repo) SaveBillingSyncOK(ctx context.Context, providerID string, cursor *int64) error {
	return r.billing.SaveBillingSyncOK(ctx, providerID, cursor)
}

// SaveBillingSyncError 记一次失败原因（不含密钥）。
func (r *Repo) SaveBillingSyncError(ctx context.Context, providerID string, msg string) error {
	return r.billing.SaveBillingSyncError(ctx, providerID, msg)
}

// ClearBillingCursor 渠道换站后清空旧站游标。
func (r *Repo) ClearBillingCursor(ctx context.Context, providerID string) error {
	return r.billing.ClearBillingCursor(ctx, providerID)
}

// InsertBillingEntry 落一条远端日志（唯一键冲突返回 false）。
func (r *Repo) InsertBillingEntry(ctx context.Context, e usagex.BillingEntry) (bool, error) {
	return r.billing.InsertBillingEntry(ctx, e)
}

// BillingEntryByKey 按唯一键读已有账本行（区分「已对上」与「还没对上」）。
func (r *Repo) BillingEntryByKey(ctx context.Context, baseHash, remoteLogID string) (*usagex.BillingEntry, error) {
	return r.billing.BillingEntryByKey(ctx, baseHash, remoteLogID)
}

// UnmatchedBillingEntries 取还没对上本地记录的账本行（重跑匹配用）。
func (r *Repo) UnmatchedBillingEntries(ctx context.Context, baseHash, keyHash string, since time.Time) ([]usagex.BillingEntry, error) {
	return r.billing.UnmatchedBillingEntries(ctx, baseHash, keyHash, since)
}

// AttachBillingEntry 把远端日志挂到本地记录。
func (r *Repo) AttachBillingEntry(ctx context.Context, entryID, usageLogID string) error {
	return r.billing.AttachBillingEntry(ctx, entryID, usageLogID)
}

// PendingCounts 渠道近期的未计价次数。
func (r *Repo) PendingCounts(ctx context.Context, providerIDs []string, since time.Time) (map[string]int64, error) {
	return r.billing.PendingCounts(ctx, providerIDs, since)
}

// SessionBilling 会话级费用汇总。
func (r *Repo) SessionBilling(ctx context.Context, userID, sessionID string) (usagex.SessionBillingSummary, error) {
	return r.billing.SessionBilling(ctx, userID, sessionID)
}
