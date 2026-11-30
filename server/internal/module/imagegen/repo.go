package imagegen

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// errRowGone 表示条件更新没有命中任何行：目标任务已被并发取消、删除或
// 超时清理，调用方要跳过而不是把旧状态写回。
var errRowGone = errors.New("生图任务已被并发修改")

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	// Create 插入一条任务（ID 由应用层生成）。
	Create(ctx context.Context, j *ImageJob) error
	// GetByID 取当前用户的任务；不存在或不是本人的返回 (nil, nil)。
	GetByID(ctx context.Context, userID, id string) (*ImageJob, error)
	// List 按创建时间倒序分页取当前用户的任务；status 为空时不过滤。
	List(ctx context.Context, userID, status string, offset, limit int) ([]ImageJob, int64, error)
	// DeletePending 删除仍待执行的任务（提交后未开始的允许直接删行），
	// 返回是否删除。
	DeletePending(ctx context.Context, userID, id string) (bool, error)
	// DeleteFinished 删除终态任务，返回是否删除。
	DeleteFinished(ctx context.Context, userID, id string) (bool, error)
	// CancelRunning 把执行中的任务置为 canceled（执行方落库前的条件更新
	// 会因此跳过写结果），返回是否命中。
	CancelRunning(ctx context.Context, userID, id string, now time.Time) (bool, error)
	// CountActive 统计当前用户在途（pending+running）的任务数，提交时做
	// 并发上限判断。
	CountActive(ctx context.Context, userID string) (int64, error)
	// ClaimBatch 原子领取一批待执行任务：pending → running 并写领取时间
	// 与执行次数，多实例安全（FOR UPDATE SKIP LOCKED）。
	ClaimBatch(ctx context.Context, now time.Time, limit int) ([]ImageJob, error)
	// MarkTimeout 把领取超过 before 之前仍未结束的任务置为失败（不自动
	// 重试），错误信息固定为 msg，返回处理条数。
	MarkTimeout(ctx context.Context, before time.Time, msg string, now time.Time) (int64, error)
	// MarkSucceeded 把执行中的任务置为成功并写入结果；任务已不是 running
	//（被取消/删除/超时清理）时返回 errRowGone。
	MarkSucceeded(ctx context.Context, id string, upd SuccessUpdate) error
	// MarkFailed 把执行中的任务置为失败；任务已不是 running 时返回 errRowGone。
	MarkFailed(ctx context.Context, id, msg string, now time.Time) error
}

// SuccessUpdate 是成功落库要写入的结果字段。
type SuccessUpdate struct {
	ImageFileID   string
	RevisedPrompt *string // 上游未返回时为 nil
	DurationMS    int64
	CompletedAt   time.Time
}

// Repo 是 image_jobs 表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// imageJobColumns 是全列清单：ClaimBatch 的 RETURNING 用。
const imageJobColumns = `id, user_id, status, prompt, model, size, quality, background,
	reference_image_file_id, image_file_id, conversation_id, message_id, agent_id, provider_id,
	avatar_applied_at, revised_prompt, error_message, duration_ms, attempts, claimed_at,
	created_at, updated_at, completed_at`

// Create 实现 store。
func (r *Repo) Create(ctx context.Context, j *ImageJob) error {
	if j.ID == "" {
		j.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(j).Error
}

// GetByID 实现 store。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*ImageJob, error) {
	var row ImageJob
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// List 实现 store。
func (r *Repo) List(ctx context.Context, userID, status string, offset, limit int) ([]ImageJob, int64, error) {
	q := r.db.WithContext(ctx).Model(&ImageJob{}).Where("user_id = ?", userID)
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []ImageJob
	if err := q.Order("created_at DESC").
		Limit(limit).Offset(offset).
		Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// DeletePending 实现 store。
func (r *Repo) DeletePending(ctx context.Context, userID, id string) (bool, error) {
	q := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ? AND status = ?", id, userID, StatusPending).
		Delete(&ImageJob{})
	return q.RowsAffected > 0, q.Error
}

// DeleteFinished 实现 store。
func (r *Repo) DeleteFinished(ctx context.Context, userID, id string) (bool, error) {
	q := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ? AND status IN ?", id, userID, []string{StatusSucceeded, StatusFailed, StatusCanceled}).
		Delete(&ImageJob{})
	return q.RowsAffected > 0, q.Error
}

// CancelRunning 实现 store。
func (r *Repo) CancelRunning(ctx context.Context, userID, id string, now time.Time) (bool, error) {
	q := r.db.WithContext(ctx).Model(&ImageJob{}).
		Where("id = ? AND user_id = ? AND status = ?", id, userID, StatusRunning).
		Updates(map[string]any{
			"status":       StatusCanceled,
			"updated_at":   now,
			"completed_at": now,
		})
	return q.RowsAffected > 0, q.Error
}

// CountActive 实现 store。
func (r *Repo) CountActive(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&ImageJob{}).
		Where("user_id = ? AND status IN ?", userID, []string{StatusPending, StatusRunning}).
		Count(&n).Error
	return n, err
}

// ClaimBatch 实现 store。领取即执行权移交：条件更新把 pending 置为 running
// 并写领取时间、执行次数加一。子查询用 FOR UPDATE SKIP LOCKED 锁定候选行，
// 多个实例同时领取也不会拿到同一批（被别的实例锁住的行直接跳过），
// 返回的行就是本轮实例要执行的任务。
func (r *Repo) ClaimBatch(ctx context.Context, now time.Time, limit int) ([]ImageJob, error) {
	var rows []ImageJob
	err := r.db.WithContext(ctx).Raw(`
		UPDATE image_jobs
		SET status = ?, claimed_at = ?, updated_at = ?, attempts = attempts + 1
		WHERE id IN (
			SELECT id FROM image_jobs
			WHERE status = ?
			ORDER BY created_at
			LIMIT ?
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+imageJobColumns,
		StatusRunning, now, now, StatusPending, limit,
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// MarkTimeout 实现 store。条件里带 claimed_at 与 status：只有还在执行中
// 且领取时间早于 before 的行才被置为失败；pending 的任务不受影响
// （生图按张计费，不自动重试，超时即终态）。
func (r *Repo) MarkTimeout(ctx context.Context, before time.Time, msg string, now time.Time) (int64, error) {
	q := r.db.WithContext(ctx).Model(&ImageJob{}).
		Where("status = ? AND claimed_at IS NOT NULL AND claimed_at < ?", StatusRunning, before).
		Updates(map[string]any{
			"status":        StatusFailed,
			"error_message": msg,
			"updated_at":    now,
			"completed_at":  now,
		})
	return q.RowsAffected, q.Error
}

// MarkSucceeded 实现 store。条件更新 status='running'：被取消的任务不会
// 被写入结果（返回 errRowGone，调用方负责清理刚登记的文件）。
func (r *Repo) MarkSucceeded(ctx context.Context, id string, upd SuccessUpdate) error {
	q := r.db.WithContext(ctx).Model(&ImageJob{}).
		Where("id = ? AND status = ?", id, StatusRunning).
		Updates(map[string]any{
			"status":         StatusSucceeded,
			"image_file_id":  upd.ImageFileID,
			"revised_prompt": upd.RevisedPrompt,
			"duration_ms":    upd.DurationMS,
			"updated_at":     upd.CompletedAt,
			"completed_at":   upd.CompletedAt,
		})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// MarkFailed 实现 store。msg 是给用户看的中文说明（不含密钥与上游凭证）。
func (r *Repo) MarkFailed(ctx context.Context, id, msg string, now time.Time) error {
	q := r.db.WithContext(ctx).Model(&ImageJob{}).
		Where("id = ? AND status = ?", id, StatusRunning).
		Updates(map[string]any{
			"status":        StatusFailed,
			"error_message": msg,
			"updated_at":    now,
			"completed_at":  now,
		})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// avatarStore 是头像回调需要的最小数据访问（*Repo 实现），独立于 store：
// 单测的假实现按需补方法。
type avatarStore interface {
	// MarkAvatarApplied 写「头像已落到智能体」的标记时间（幂等：重复写
	// 只是刷新时间）。条件更新只命中存在且带 agent_id 的任务行。
	MarkAvatarApplied(ctx context.Context, id string, at time.Time) (bool, error)
	// SetAvatarApplyError 把换头像失败的原因记到任务行（任务状态保持
	// succeeded）：同步等待路径据此区分「还在生成」与「生成成功但换不上」。
	SetAvatarApplyError(ctx context.Context, id, msg string) (bool, error)
}

// MarkAvatarApplied 实现 avatarStore。
func (r *Repo) MarkAvatarApplied(ctx context.Context, id string, at time.Time) (bool, error) {
	q := r.db.WithContext(ctx).Model(&ImageJob{}).
		Where("id = ? AND agent_id IS NOT NULL", id).
		Updates(map[string]any{"avatar_applied_at": at})
	return q.RowsAffected > 0, q.Error
}

// SetAvatarApplyError 实现 avatarStore。
func (r *Repo) SetAvatarApplyError(ctx context.Context, id, msg string) (bool, error) {
	q := r.db.WithContext(ctx).Model(&ImageJob{}).
		Where("id = ? AND agent_id IS NOT NULL", id).
		Updates(map[string]any{"error_message": msg})
	return q.RowsAffected > 0, q.Error
}

var _ avatarStore = (*Repo)(nil)

// RecentFailureRows 跨全部用户取 since 之后失败的生图任务行（手写 SQL，
// 仅供本模块的 opsmonStore 使用）：算失败的状态只有 failed——canceled 是
// 用户主动取消、pending/running 还在途、succeeded 成功，都不进运行监控。
// 历史失败行的完成时间可为空（超时清理前的旧数据），用创建时间兜底
// （COALESCE），过滤、排序与返回的 failed_at 用同一表达式，保证不漏行、
// 口径一致；同刻并列（如批量超时）时按 id（UUID v7，时间有序）决胜，
// 每次轮询的返回顺序才稳定。image_jobs 没有 (status, completed_at) 复合
// 索引：当前数据量小，全表过滤足够，数据量大了再补索引（本次不加迁移）。
func (r *Repo) RecentFailureRows(ctx context.Context, since time.Time, limit int) ([]opsmonFailureRow, error) {
	var rows []opsmonFailureRow
	err := r.db.WithContext(ctx).Raw(`
		SELECT id, user_id,
		       COALESCE(error_message, '') AS error_message,
		       COALESCE(completed_at, created_at) AS failed_at
		FROM image_jobs
		WHERE status = ? AND COALESCE(completed_at, created_at) >= ?
		ORDER BY COALESCE(completed_at, created_at) DESC, id DESC
		LIMIT ?`, StatusFailed, since, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

var _ opsmonStore = (*Repo)(nil)
