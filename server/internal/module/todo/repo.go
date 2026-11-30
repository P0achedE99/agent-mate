package todo

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// errRowGone 表示要更新的行已不存在或不再满足条件（并发删除/完成/领取权
// 已易手）。调用方跳过该行而不是把旧值写回——GORM 的 Save 更新到 0 行会
// 退化成插入，这里统一用显式 Updates 规避。
var errRowGone = errors.New("任务已被并发修改")

// taskColumns 是全列清单。
const taskColumns = `id, user_id, title, notes, due_at, remind_at, repeat_rule, status,
	delivery_status, delivery_attempts, next_attempt_at, delivery_claimed_at,
	delivered_count, last_delivered_at, source, source_conversation_id,
	completed_at, created_at, updated_at`

// ListFilter 是列表查询的过滤条件。Status 为空按 pending 处理，"all" 不过滤；
// Q 为按标题与备注的模糊搜索词（服务层已做 LIKE 转义）；From/To 按 due_at 过滤。
type ListFilter struct {
	Status string
	Q      string
	From   *time.Time
	To     *time.Time
}

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	Create(ctx context.Context, t *Task) error
	GetByID(ctx context.Context, userID, id string) (*Task, error)
	// GetByIDAny 按 ID 取任务，不带归属过滤（仅供投递路径使用：
	// 周期任务代表系统给任意用户投递，不存在越权问题）。
	GetByIDAny(ctx context.Context, id string) (*Task, error)
	List(ctx context.Context, userID string, f ListFilter, offset, limit int) ([]Task, int64, error)
	// Save 全量更新一条任务（服务层先查后改，改完整行落库）。
	// 行不存在时返回 errRowGone，绝不退化成插入。
	Save(ctx context.Context, t *Task) error
	Delete(ctx context.Context, userID, id string) (bool, error)

	// ---- 到期投递（多实例安全）----
	// ReleaseStuckClaims 释放领取超过 stuckBefore 还没结束的任务的领取标记，
	// 返回释放条数。只处理 pending：完成/取消的任务不再投递，无需释放。
	ReleaseStuckClaims(ctx context.Context, stuckBefore time.Time) (int64, error)
	// ListDueIDs 找出到期可投递的任务 ID：pending、已设提醒、到期、未被
	// 领取，且（scheduled，或 failed 且退避已到期）。超过重试上限的任务
	// next_attempt_at 为 NULL，天然不会被扫出。
	ListDueIDs(ctx context.Context, now time.Time, limit int) ([]string, error)
	// ClaimDelivery 原子领取：条件更新写 delivery_claimed_at，多实例并发
	// 只有一个生效。领取条件与 ListDueIDs 一致，投递前再核一遍状态。
	ClaimDelivery(ctx context.Context, id string, now time.Time) (bool, error)
	// MarkSent 记一次成功投递：推进 delivered_count 与 last_delivered_at，
	// 写回重复任务的下一轮时间或保持 sent；同时清领取标记。条件是领取标记
	// 仍等于 claimedAt 且任务仍为 pending（领取后用户完成/删除的跳过）。
	MarkSent(ctx context.Context, t *Task, claimedAt time.Time) error
	// MarkFailed 记一次失败：attempts 与下次重试时间（next 为 NULL 表示
	// 已超上限不再自动重试），同时清领取标记。条件同 MarkSent。
	MarkFailed(ctx context.Context, id string, claimedAt time.Time, attempts int, next *time.Time) error
	// ReleaseClaim 清领取标记、不计失败（领取后判定跳过时用）。
	ReleaseClaim(ctx context.Context, id string, claimedAt time.Time) error
}

// Repo 是 tasks 表的数据访问层（GORM），仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// Create 插入一条任务（ID 由应用层生成）。
func (r *Repo) Create(ctx context.Context, t *Task) error {
	if t.ID == "" {
		t.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(t).Error
}

// GetByID 取当前用户的指定任务；不存在返回 (nil, nil)。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*Task, error) {
	var t Task
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Select(taskColumns).
		First(&t).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &t, nil
}

// GetByIDAny 按 ID 取任务，不带归属过滤（投递路径专用，语义见接口注释）。
func (r *Repo) GetByIDAny(ctx context.Context, id string) (*Task, error) {
	var t Task
	err := r.db.WithContext(ctx).
		Where("id = ?", id).
		Select(taskColumns).
		First(&t).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &t, nil
}

// List 分页返回当前用户的任务：提醒时间升序、没有提醒时间的排最后、
// 再按创建时间。过滤条件经 with 构造两次独立查询（count 与取行），
// 避免复用同一 statement 串味。
func (r *Repo) List(ctx context.Context, userID string, f ListFilter, offset, limit int) ([]Task, int64, error) {
	with := func(db *gorm.DB) *gorm.DB {
		db = db.Where("user_id = ?", userID)
		if f.Status != "" && f.Status != "all" {
			db = db.Where("status = ?", f.Status)
		}
		if f.Q != "" {
			db = db.Where("title ILIKE ? OR notes ILIKE ?", f.Q, f.Q)
		}
		if f.From != nil {
			db = db.Where("due_at >= ?", f.From)
		}
		if f.To != nil {
			db = db.Where("due_at <= ?", f.To)
		}
		return db
	}
	var total int64
	if err := with(r.db.WithContext(ctx).Model(&Task{})).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []Task
	err := with(r.db.WithContext(ctx).Model(&Task{})).
		Order("remind_at ASC NULLS LAST, created_at ASC, id ASC").
		Offset(offset).Limit(limit).
		Select(taskColumns).
		Find(&out).Error
	return out, total, err
}

// saveColumns 是 Save 全量更新的列集合：与 Task 的全部可变列一一对应。
func saveColumns(t *Task) map[string]any {
	return map[string]any{
		"user_id":             t.UserID,
		"title":               t.Title,
		"notes":               t.Notes,
		"due_at":              t.DueAt,
		"remind_at":           t.RemindAt,
		"repeat_rule":         t.RepeatRule,
		"status":              t.Status,
		"delivery_status":     t.DeliveryStatus,
		"delivery_attempts":   t.DeliveryAttempts,
		"next_attempt_at":     t.NextAttemptAt,
		"delivery_claimed_at": t.DeliveryClaimedAt,
		"delivered_count":     t.DeliveredCount,
		"last_delivered_at":   t.LastDeliveredAt,
		"source":              t.Source,
		"completed_at":        t.CompletedAt,
		"updated_at":          t.UpdatedAt,
	}
}

// Save 全量更新一条任务。显式 Updates 而不是 GORM 的 Save（0 行退化为
// 插入会把并发删除的行复活）；影响行数为 0 返回 errRowGone。
func (r *Repo) Save(ctx context.Context, t *Task) error {
	res := r.db.WithContext(ctx).Model(&Task{}).
		Where("id = ? AND user_id = ?", t.ID, t.UserID).
		Updates(saveColumns(t))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// Delete 删除当前用户的指定任务，返回是否删除了行。
func (r *Repo) Delete(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&Task{})
	return res.RowsAffected > 0, res.Error
}

// ---- 到期投递 ----

// ReleaseStuckClaims 释放领取超过 stuckBefore 还没结束的任务（领取实例
// 崩溃的兜底，领取超过 5 分钟由同一周期任务释放）。只处理 pending。
func (r *Repo) ReleaseStuckClaims(ctx context.Context, stuckBefore time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Model(&Task{}).
		Where("status = ? AND delivery_claimed_at IS NOT NULL AND delivery_claimed_at < ?",
			StatusPending, stuckBefore).
		UpdateColumn("delivery_claimed_at", nil)
	return res.RowsAffected, res.Error
}

// ListDueIDs 找出到期可投递的任务 ID，按提醒时间升序。failed 且
// next_attempt_at IS NOT NULL AND next_attempt_at <= now 表示退避已到期；
// 超过重试上限的任务 next_attempt_at 为 NULL，天然不被扫出。
func (r *Repo) ListDueIDs(ctx context.Context, now time.Time, limit int) ([]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	var out []string
	err := r.db.WithContext(ctx).Model(&Task{}).
		Where(`status = ? AND delivery_claimed_at IS NULL
			AND remind_at IS NOT NULL AND remind_at <= ?
			AND (delivery_status = ?
				OR (delivery_status = ? AND next_attempt_at IS NOT NULL AND next_attempt_at <= ?))`,
			StatusPending, now, DeliveryScheduled, DeliveryFailed, now).
		Order("remind_at ASC").Limit(limit).
		Pluck("id", &out).Error
	return out, err
}

// ClaimDelivery 原子领取：带「仍未被领取、仍是待投递」条件的更新，
// 多实例同时领取同一任务时只有一个生效。
func (r *Repo) ClaimDelivery(ctx context.Context, id string, now time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Task{}).
		Where(`id = ? AND status = ? AND delivery_claimed_at IS NULL
			AND remind_at IS NOT NULL AND remind_at <= ?
			AND (delivery_status = ?
				OR (delivery_status = ? AND next_attempt_at IS NOT NULL AND next_attempt_at <= ?))`,
			id, StatusPending, now, DeliveryScheduled, DeliveryFailed, now).
		UpdateColumn("delivery_claimed_at", now)
	return res.RowsAffected > 0, res.Error
}

// MarkSent 记一次成功投递并写回下一轮排期。条件是领取标记仍等于
// claimedAt 且任务仍为 pending：领取之后用户完成了任务、或领取被超时
// 清理后别的实例接手时，本更新不生效（0 行 → errRowGone，调用方跳过）。
func (r *Repo) MarkSent(ctx context.Context, t *Task, claimedAt time.Time) error {
	res := r.db.WithContext(ctx).Model(&Task{}).
		Where("id = ? AND status = ? AND delivery_claimed_at = ?", t.ID, StatusPending, claimedAt).
		Updates(map[string]any{
			"remind_at":           t.RemindAt,
			"due_at":              t.DueAt,
			"delivery_status":     t.DeliveryStatus,
			"delivery_attempts":   t.DeliveryAttempts,
			"next_attempt_at":     t.NextAttemptAt,
			"delivered_count":     t.DeliveredCount,
			"last_delivered_at":   t.LastDeliveredAt,
			"delivery_claimed_at": nil,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// MarkFailed 记一次失败：写尝试次数与下次重试时间（next 为 NULL 表示
// 超过上限不再自动重试），清领取标记。条件同 MarkSent。
func (r *Repo) MarkFailed(ctx context.Context, id string, claimedAt time.Time, attempts int, next *time.Time) error {
	res := r.db.WithContext(ctx).Model(&Task{}).
		Where("id = ? AND status = ? AND delivery_claimed_at = ?", id, StatusPending, claimedAt).
		Updates(map[string]any{
			"delivery_status":     DeliveryFailed,
			"delivery_attempts":   attempts,
			"next_attempt_at":     next,
			"delivery_claimed_at": nil,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// ReleaseClaim 清领取标记、不计失败（领取后判定为跳过时用）。
func (r *Repo) ReleaseClaim(ctx context.Context, id string, claimedAt time.Time) error {
	res := r.db.WithContext(ctx).Model(&Task{}).
		Where("id = ? AND delivery_claimed_at = ?", id, claimedAt).
		UpdateColumn("delivery_claimed_at", nil)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// escapeLike 转义 ILIKE 模式里的通配符与转义符，防止用户输入 % _ \ 全表扫。
func escapeLike(q string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(q) + "%"
}

// 确保 Repo 实现 store 接口（编译期检查）。
var _ store = (*Repo)(nil)
