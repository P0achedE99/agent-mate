package accountdata

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// purgeRepo 是 account_purges 的数据访问抽象（*Repo 实现；接口化便于
// 单测用内存假实现替换，不必连数据库）。
type purgeRepo interface {
	Enqueue(ctx context.Context, userID string, now time.Time) error
	Get(ctx context.Context, userID string) (*accountPurge, error)
	MarkRunning(ctx context.Context, userID string, now time.Time) error
	MarkSettling(ctx context.Context, userID string, now time.Time) error
	MarkDone(ctx context.Context, userID string, now time.Time) error
	MarkFailed(ctx context.Context, userID, msg string, now time.Time) error
	ListStaleQueued(ctx context.Context, olderThan time.Time, limit int) ([]string, error)
	// DeleteRow 删除进度行（注销标记失败的补偿、清理完成后清理指向
	// 已硬删用户的行）。行不存在时是空操作。
	DeleteRow(ctx context.Context, userID string) error
}

// Repo 是 account_purges 表的数据访问层（GORM），仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// Enqueue 登记一条注销清理任务（状态 queued）。已存在的行重置回 queued：
// 服务端注销只发生一次，但兜底扫描会重投丢失的队列消息，重复入队等价于
// 「再催一次」，不影响清理的幂等性。
func (r *Repo) Enqueue(ctx context.Context, userID string, now time.Time) error {
	return r.db.WithContext(ctx).Exec(
		`INSERT INTO account_purges (user_id, state, attempts, updated_at)
		 VALUES (?, ?, 0, ?)
		 ON CONFLICT (user_id) DO UPDATE SET state = ?, updated_at = EXCLUDED.updated_at`,
		userID, purgeStateQueued, now, purgeStateQueued,
	).Error
}

// Get 取清理进度行；不存在返回 (nil, nil)。
func (r *Repo) Get(ctx context.Context, userID string) (*accountPurge, error) {
	var row accountPurge
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// MarkRunning 记一次尝试开始：状态置 running、尝试次数加一；首次进入
// running 时记下 run_started_at（settling 的 11 分钟等待以此为锚点，
// 约等于停在途工作的时刻）。
func (r *Repo) MarkRunning(ctx context.Context, userID string, now time.Time) error {
	return r.db.WithContext(ctx).Exec(
		`UPDATE account_purges SET state = ?, attempts = attempts + 1, updated_at = ?,
			run_started_at = COALESCE(run_started_at, ?) WHERE user_id = ?`,
		purgeStateRunning, now, now, userID,
	).Error
}

// MarkSettling 第一遍清理成功：进入 settling 等待在途工作收尾（第二遍
// 终局复查由兜底扫描在 settleCrossWait 之后重投触发）。
func (r *Repo) MarkSettling(ctx context.Context, userID string, now time.Time) error {
	return r.db.WithContext(ctx).Exec(
		`UPDATE account_purges SET state = ?, updated_at = ? WHERE user_id = ?`,
		purgeStateSettling, now, userID,
	).Error
}

// MarkDone 清理全部完成。行不存在时是空操作（消息重投与用户行硬删竞态的兜底）。
func (r *Repo) MarkDone(ctx context.Context, userID string, now time.Time) error {
	return r.db.WithContext(ctx).Exec(
		`UPDATE account_purges SET state = ?, last_error = NULL, updated_at = ? WHERE user_id = ?`,
		purgeStateDone, now, userID,
	).Error
}

// MarkFailed 记一次失败：状态置 failed 并写中文原因摘要（截断到
// lastErrorMaxLen）。只记原因与字段名，不含密码、令牌或密钥值。
func (r *Repo) MarkFailed(ctx context.Context, userID, msg string, now time.Time) error {
	b := []rune(msg)
	if len(b) > lastErrorMaxLen {
		b = b[:lastErrorMaxLen]
	}
	text := string(b)
	return r.db.WithContext(ctx).Exec(
		`UPDATE account_purges SET state = ?, last_error = ?, updated_at = ? WHERE user_id = ?`,
		purgeStateFailed, text, now, userID,
	).Error
}

// ListStaleQueued 找出久未推进的清理任务（兜底扫描重投用）：
//   - queued / failed：消息可能丢失（或已进死信），按 attempts 指数退避
//     （120s × 2^min(attempts,3)，经 LEAST 封顶 10 分钟）后重投；
//   - settling：第一遍已跑完、等终局复查到点，每分钟重投一次（消费者
//     未到点会安全 ACK）；
//   - running 滞留超过 15 分钟：清理器 panic 或 MarkFailed 也失败时消息
//     会进死信、行卡在 running——这类行必须回到扫描视野，否则无人重投；
//   - done 残留超过 1 分钟：硬删已完成但 DeleteRow 失败的行，重投给
//     消费者补删（幂等收口）。
//
// attempts 达到 maxPurgeAttempts 的不再返回——无限重投没有意义，留给
// 人工排查。olderThan 是 queued/failed 的基础阈值（与清理收尾窗口对齐）。
func (r *Repo) ListStaleQueued(ctx context.Context, olderThan time.Time, limit int) ([]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	var out []string
	err := r.db.WithContext(ctx).Raw(
		`SELECT user_id FROM account_purges
		 WHERE attempts < ?
		   AND (
		     (state IN (?, ?) AND updated_at < ?
		       AND updated_at < now() - LEAST(make_interval(secs => 120 * POWER(2, LEAST(attempts, 3))::int), interval '10 minutes'))
		     OR (state = ? AND updated_at < now() - interval '1 minute')
		     OR (state = ? AND updated_at < now() - interval '15 minutes')
		     OR (state = ? AND updated_at < now() - interval '1 minute')
		   )
		 ORDER BY updated_at ASC LIMIT ?`,
		maxPurgeAttempts, purgeStateQueued, purgeStateFailed, olderThan,
		purgeStateSettling, purgeStateRunning, purgeStateDone, limit,
	).Scan(&out).Error
	return out, err
}

// DeleteRow 删除进度行：注销标记失败的补偿、清理完成后去掉指向已硬删
// 用户的行，都走这里。行不存在时是空操作。
func (r *Repo) DeleteRow(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&accountPurge{}).Error
}
