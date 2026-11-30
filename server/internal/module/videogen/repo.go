package videogen

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// errRowGone 表示条件更新没有命中任何行：目标任务已被并发取消、删除或
// 超时清理，调用方要跳过而不是把旧状态写回。
var errRowGone = errors.New("生视频任务已被并发修改")

// 提交上限的内部哨兵（仓库层不 import errs，服务层把它们映射成
// ErrDailyLimit / ErrConcurrentLimit 的业务错误）。
var (
	errDailyLimitReached  = errors.New("已达每日提交上限")
	errActiveLimitReached = errors.New("已达在途任务上限")
)

// isUniqueViolation 判断数据库错误是否为唯一约束冲突（SQLSTATE 23505）。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	// CreateJob 提交收口：去重、每日上限、并发上限的计数与插入放进同一个
	// 事务（advisory lock 串行化同一用户），见 Repo.CreateJob。
	CreateJob(ctx context.Context, j *VideoJob, dayStart, dedupeSince time.Time) (CreateJobResult, error)
	// GetByID 取当前用户的任务；不存在或不是本人的返回 (nil, nil)。
	GetByID(ctx context.Context, userID, id string) (*VideoJob, error)
	// List 按创建时间倒序分页取当前用户的任务；status 为空时不过滤。
	List(ctx context.Context, userID, status string, offset, limit int) ([]VideoJob, int64, error)
	// DeleteQueued 删除仍排队的任务（未被领取的允许直接删行），返回是否删除。
	DeleteQueued(ctx context.Context, userID, id string) (bool, error)
	// DeleteFinished 删除终态任务（含 canceled），返回是否删除。
	DeleteFinished(ctx context.Context, userID, id string) (bool, error)
	// CancelQueued 把排队中的任务置为 canceled，返回是否命中。
	CancelQueued(ctx context.Context, userID, id string, now time.Time) (bool, error)
	// CancelActive 把已提交上游的任务置为 canceled（轮询方与提交方的条件
	// 更新会因此跳过写结果），返回是否命中。
	CancelActive(ctx context.Context, userID, id string, now time.Time) (bool, error)
	// ClaimQueued 原子领取一批到期的排队任务：queued → submitted 并写提交
	// 时间，多实例安全（FOR UPDATE SKIP LOCKED）。排队超时边缘（created_at
	// 早于 sinceBefore）的行不领——它们由同一轮的超时清理置失败。
	ClaimQueued(ctx context.Context, now time.Time, sinceBefore time.Time, limit int) ([]VideoJob, error)
	// SetRemoteJob 保存创建远端任务拿到的任务号并排下一次轮询；条件是仍是
	// 本轮领取的 submitted 且尚无任务号（防并发重复写）。返回是否命中。
	SetRemoteJob(ctx context.Context, id, remoteJobID string, nextPollAt, now time.Time) (bool, error)
	// MarkSubmitFailed 把本轮领取但创建远端任务失败的任务置为 failed；条件
	// 与 SetRemoteJob 相同（任务已被取消/删除时返回 errRowGone）。
	MarkSubmitFailed(ctx context.Context, id, msg string, now time.Time) error
	// DuePolls 取到期待轮询的任务（submitted/running 且 next_poll_at 到期）。
	// 单轮互斥由 app.Job 的 Redis 锁保证，这里只做普通查询。
	DuePolls(ctx context.Context, now time.Time, limit int) ([]VideoJob, error)
	// RecordPollProgress 写回一次轮询的成功结果：上游状态、进度、下次轮询
	// 时间，并清零连续失败计数；任务已不在途时返回 errRowGone。
	RecordPollProgress(ctx context.Context, id, status, remoteStatus string, progress *int, nextPollAt, now time.Time) error
	// RecordPollFailure 累计一次轮询失败并按指数退避排下一次轮询；任务已
	// 不在途时返回 errRowGone。
	RecordPollFailure(ctx context.Context, id string, failures int, nextPollAt, now time.Time) error
	// MarkSucceeded 把在途任务置为成功并写入结果；任务已不在途（被取消/
	// 删除/超时清理）时返回 errRowGone。
	MarkSucceeded(ctx context.Context, id string, upd SuccessUpdate) error
	// MarkPollFailed 把在途任务置为失败（上游报告失败、或轮询连续失败满
	// 上限）；任务已不在途时返回 errRowGone。
	MarkPollFailed(ctx context.Context, id, remoteStatus, msg string, now time.Time) error
	// MarkQueueTimeout 把排队超过 queueTimeout 仍未被领取的任务置为失败
	// （「排队超时」），返回处理条数。
	MarkQueueTimeout(ctx context.Context, before time.Time, msg string, now time.Time) (int64, error)
	// MarkRunTimeout 把提交上游超过 runTimeout 仍未完成的任务置为 timeout
	// （只做本地标记：网关没有取消上游任务的接口），返回处理条数。
	MarkRunTimeout(ctx context.Context, before time.Time, msg string, now time.Time) (int64, error)
}

// SuccessUpdate 是成功落库要写入的结果字段。
type SuccessUpdate struct {
	VideoFileID  string
	RemoteStatus string // 上游的 completed 原样保留
	DurationMS   int64
	CompletedAt  time.Time
}

// CreateJobResult 是提交收口的结果：Created 与 Duplicate 二选一。Duplicate
// 非 nil 表示命中 60 秒去重（先查或撞部分唯一索引），Job 是已有的在途任务。
type CreateJobResult struct {
	Created   *VideoJob
	Duplicate *VideoJob
}

// Repo 是 video_jobs 表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// videoJobColumns 是全列清单：ClaimQueued 的 RETURNING 用。
const videoJobColumns = `id, user_id, status, prompt, model, seconds, size,
	first_frame_file_id, video_file_id, conversation_id, message_id, provider_id,
	remote_job_id, remote_status, progress, error_message, duration_ms,
	next_poll_at, poll_failures, submitted_at, created_at, updated_at, completed_at`

// findActiveDuplicate 在事务里找当前用户同一提示词、创建于 since 之后且
// 仍在途的任务（60 秒重复提交去重）；没有返回 nil。
func findActiveDuplicate(q *gorm.DB, userID, prompt string, since time.Time) (*VideoJob, error) {
	var row VideoJob
	err := q.Where("user_id = ? AND prompt = ? AND created_at >= ?", userID, prompt, since).
		Where("status IN ?", activeStatuses).
		Order("created_at DESC").
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// CreateJob 实现 store，是提交的唯一收口：advisory lock 把同一用户的提交
// 串行化后，在同一个事务里完成 60 秒去重查询、每日上限计数、并发上限计数
// 与插入——「先查后插」的并发窗口关掉，并发请求不再能同时通过产生重复
// 付费任务。插入撞部分唯一索引（并发下的最后防线）时读出已有在途任务按
// 去重返回。达到每日上限返回 errDailyLimitReached，达到在途上限返回
// errActiveLimitReached，服务层映射成各自的 429 业务错误。
func (r *Repo) CreateJob(ctx context.Context, j *VideoJob, dayStart, dedupeSince time.Time) (CreateJobResult, error) {
	if j.ID == "" {
		j.ID = idgen.NewID()
	}
	var res CreateJobResult
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// hashtext 对任意文本给稳定 int4；同一用户共用一把锁，不同用户互不影响
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, j.UserID).Error; err != nil {
			return err
		}
		// 60 秒去重（拿锁后查，重复提交只有一方能新建）
		dup, err := findActiveDuplicate(tx, j.UserID, j.Prompt, dedupeSince)
		if err != nil {
			return err
		}
		if dup != nil {
			res.Duplicate = dup
			return nil
		}
		// 每日上限（UTC+8 日界）：一天最多 10 个
		var today int64
		if err := tx.Model(&VideoJob{}).
			Where("user_id = ? AND created_at >= ?", j.UserID, dayStart).
			Count(&today).Error; err != nil {
			return err
		}
		if today >= dailyLimitPerUser {
			return errDailyLimitReached
		}
		// 并发上限：在途任务达到上限即拒绝（视频贵且慢，只允许 1 个）
		var active int64
		if err := tx.Model(&VideoJob{}).
			Where("user_id = ? AND status IN ?", j.UserID, activeStatuses).
			Count(&active).Error; err != nil {
			return err
		}
		if active >= maxActiveJobsPerUser {
			return errActiveLimitReached
		}
		if err := tx.Create(j).Error; err != nil {
			if !isUniqueViolation(err) {
				return err
			}
			// 部分唯一索引兜底命中（极端竞态）：读出已有任务按去重返回
			dup, derr := findActiveDuplicate(tx, j.UserID, j.Prompt, dedupeSince)
			if derr != nil {
				return derr
			}
			if dup == nil {
				return err
			}
			res.Duplicate = dup
		}
		res.Created = j
		return nil
	})
	return res, err
}

// GetByID 实现 store。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*VideoJob, error) {
	var row VideoJob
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
func (r *Repo) List(ctx context.Context, userID, status string, offset, limit int) ([]VideoJob, int64, error) {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).Where("user_id = ?", userID)
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []VideoJob
	if err := q.Order("created_at DESC").
		Limit(limit).Offset(offset).
		Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// DeleteQueued 实现 store。
func (r *Repo) DeleteQueued(ctx context.Context, userID, id string) (bool, error) {
	q := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ? AND status = ?", id, userID, StatusQueued).
		Delete(&VideoJob{})
	return q.RowsAffected > 0, q.Error
}

// DeleteFinished 实现 store。
func (r *Repo) DeleteFinished(ctx context.Context, userID, id string) (bool, error) {
	q := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ? AND status IN ?", id, userID,
			[]string{StatusSucceeded, StatusFailed, StatusCanceled, StatusTimeout}).
		Delete(&VideoJob{})
	return q.RowsAffected > 0, q.Error
}

// CancelQueued 实现 store。
func (r *Repo) CancelQueued(ctx context.Context, userID, id string, now time.Time) (bool, error) {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("id = ? AND user_id = ? AND status = ?", id, userID, StatusQueued).
		Updates(map[string]any{
			"status":       StatusCanceled,
			"updated_at":   now,
			"completed_at": now,
		})
	return q.RowsAffected > 0, q.Error
}

// CancelActive 实现 store。
func (r *Repo) CancelActive(ctx context.Context, userID, id string, now time.Time) (bool, error) {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("id = ? AND user_id = ? AND status IN ?", id, userID, []string{StatusSubmitted, StatusRunning}).
		Updates(map[string]any{
			"status":       StatusCanceled,
			"updated_at":   now,
			"completed_at": now,
		})
	return q.RowsAffected > 0, q.Error
}

// ClaimQueued 实现 store。领取即提交权移交：条件更新把 queued 置为 submitted
// 并写提交时间。子查询用 FOR UPDATE SKIP LOCKED 锁定候选行，多个实例同时
// 领取也不会拿到同一批（被别的实例锁住的行直接跳过），返回的行就是本轮
// 实例要向上游提交的任务。
func (r *Repo) ClaimQueued(ctx context.Context, now time.Time, sinceBefore time.Time, limit int) ([]VideoJob, error) {
	var rows []VideoJob
	err := r.db.WithContext(ctx).Raw(`
		UPDATE video_jobs
		SET status = ?, submitted_at = ?, updated_at = ?
		WHERE id IN (
			SELECT id FROM video_jobs
			WHERE status = ? AND created_at >= ?
			ORDER BY created_at
			LIMIT ?
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+videoJobColumns,
		StatusSubmitted, now, now, StatusQueued, sinceBefore, limit,
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// SetRemoteJob 实现 store。
func (r *Repo) SetRemoteJob(ctx context.Context, id, remoteJobID string, nextPollAt, now time.Time) (bool, error) {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("id = ? AND status = ? AND remote_job_id IS NULL", id, StatusSubmitted).
		Updates(map[string]any{
			"remote_job_id": remoteJobID,
			"next_poll_at":  nextPollAt,
			"updated_at":    now,
		})
	return q.RowsAffected > 0, q.Error
}

// MarkSubmitFailed 实现 store。
func (r *Repo) MarkSubmitFailed(ctx context.Context, id, msg string, now time.Time) error {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("id = ? AND status = ? AND remote_job_id IS NULL", id, StatusSubmitted).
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

// DuePolls 实现 store。
func (r *Repo) DuePolls(ctx context.Context, now time.Time, limit int) ([]VideoJob, error) {
	var rows []VideoJob
	err := r.db.WithContext(ctx).
		Where("status IN ?", []string{StatusSubmitted, StatusRunning}).
		Where("next_poll_at IS NULL OR next_poll_at <= ?", now).
		Order("next_poll_at ASC NULLS FIRST").
		Limit(limit).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// RecordPollProgress 实现 store。
func (r *Repo) RecordPollProgress(ctx context.Context, id, status, remoteStatus string, progress *int, nextPollAt, now time.Time) error {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("id = ? AND status IN ?", id, []string{StatusSubmitted, StatusRunning}).
		Updates(map[string]any{
			"status":        status,
			"remote_status": remoteStatus,
			"progress":      progress,
			"poll_failures": 0,
			"next_poll_at":  nextPollAt,
			"updated_at":    now,
		})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// RecordPollFailure 实现 store。
func (r *Repo) RecordPollFailure(ctx context.Context, id string, failures int, nextPollAt, now time.Time) error {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("id = ? AND status IN ?", id, []string{StatusSubmitted, StatusRunning}).
		Updates(map[string]any{
			"poll_failures": failures,
			"next_poll_at":  nextPollAt,
			"updated_at":    now,
		})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// MarkSucceeded 实现 store。条件更新限定在途状态：被取消的任务不会被写入
// 结果（返回 errRowGone，调用方负责清理刚登记的文件）。
func (r *Repo) MarkSucceeded(ctx context.Context, id string, upd SuccessUpdate) error {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("id = ? AND status IN ?", id, []string{StatusSubmitted, StatusRunning}).
		Updates(map[string]any{
			"status":        StatusSucceeded,
			"video_file_id": upd.VideoFileID,
			"remote_status": upd.RemoteStatus,
			"progress":      100,
			"duration_ms":   upd.DurationMS,
			"updated_at":    upd.CompletedAt,
			"completed_at":  upd.CompletedAt,
		})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// MarkPollFailed 实现 store。msg 是给用户看的中文说明（不含密钥与上游凭证）。
func (r *Repo) MarkPollFailed(ctx context.Context, id, remoteStatus, msg string, now time.Time) error {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("id = ? AND status IN ?", id, []string{StatusSubmitted, StatusRunning}).
		Updates(map[string]any{
			"status":        StatusFailed,
			"remote_status": remoteStatus,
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

// MarkQueueTimeout 实现 store。只有还在排队且创建时间早于 before 的行才被
// 置为失败；已领取的任务不受影响。
func (r *Repo) MarkQueueTimeout(ctx context.Context, before time.Time, msg string, now time.Time) (int64, error) {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("status = ? AND created_at < ?", StatusQueued, before).
		Updates(map[string]any{
			"status":        StatusFailed,
			"error_message": msg,
			"updated_at":    now,
			"completed_at":  now,
		})
	return q.RowsAffected, q.Error
}

// MarkRunTimeout 实现 store。只做本地标记：网关没有取消上游任务的接口，
// 上游任务会继续跑完（费用已产生），但结果不再写入也不再展示。
func (r *Repo) MarkRunTimeout(ctx context.Context, before time.Time, msg string, now time.Time) (int64, error) {
	q := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("status IN ? AND submitted_at IS NOT NULL AND submitted_at < ?",
			[]string{StatusSubmitted, StatusRunning}, before).
		Updates(map[string]any{
			"status":        StatusTimeout,
			"error_message": msg,
			"updated_at":    now,
			"completed_at":  now,
		})
	return q.RowsAffected, q.Error
}

// RecentFailureRows 跨全部用户取 since 之后失败的生视频任务行（手写 SQL，
// 仅供本模块的 opsmonStore 使用）：算失败的状态是 failed 与 timeout——
// canceled 是用户主动取消、succeeded 成功、queued/submitted/running 还在途，
// 都不进运行监控；timeout（提交上游后超时未完成）虽然不是网关报错，但对
// 管理员而言同样是「没跑出来」的失败。完成时间为空的行用创建时间兜底
// （COALESCE），过滤、排序与返回的 failed_at 用同一表达式，保证不漏行、
// 口径一致；同刻并列（如批量超时）时按 id（UUID v7，时间有序）决胜，
// 每次轮询的返回顺序才稳定。video_jobs 没有 (status, completed_at) 复合
// 索引：当前数据量小，全表过滤足够，数据量大了再补索引（本次不加迁移）。
func (r *Repo) RecentFailureRows(ctx context.Context, since time.Time, limit int) ([]opsmonFailureRow, error) {
	var rows []opsmonFailureRow
	err := r.db.WithContext(ctx).Raw(`
		SELECT id, user_id,
		       COALESCE(error_message, '') AS error_message,
		       COALESCE(completed_at, created_at) AS failed_at
		FROM video_jobs
		WHERE status IN ? AND COALESCE(completed_at, created_at) >= ?
		ORDER BY COALESCE(completed_at, created_at) DESC, id DESC
		LIMIT ?`, []string{StatusFailed, StatusTimeout}, since, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

var _ opsmonStore = (*Repo)(nil)
