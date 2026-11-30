package voicenote

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// repo 速记模块的数据访问（GORM）。仅本模块可用，跨模块协作走 service 接口。
type repo struct {
	db *gorm.DB
}

// NewRepo 构造数据访问，装配层（registry）调用；返回 store 接口便于测试替换。
func NewRepo(db *gorm.DB) store { return &repo{db: db} }

// errRowGone 行在事务里被并发删除等场景的内部信号。
var errRowGone = errors.New("速记记录不存在或已变更")

// dbTime 把时间截到微秒：Postgres 的 timestamptz 只有微秒精度，写进去再
// 原样拿出来做相等比较（领取后按领取时间条件落库）时必须两边一致。
func dbTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// InsertNote 在一个事务里写入速记与其全部段。
func (r *repo) InsertNote(ctx context.Context, note *VoiceNote, segments []VoiceNoteSegment) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(note).Error; err != nil {
			return err
		}
		if len(segments) == 0 {
			return nil
		}
		return tx.Create(&segments).Error
	})
}

// hasMinutesSelect 是 has_minutes 投影列的现算表达式：纪要与速记无外键，
// 列表 / 详情都不想为这个标志多打一次查询，用 EXISTS 子查询一并取回。
const hasMinutesSelect = "voice_notes.*, EXISTS(SELECT 1 FROM voice_note_minutes vm WHERE vm.voice_note_id = voice_notes.id) AS has_minutes"

// GetNote 按 ID 取本人速记；非本人或不存在返回 errRowGone（上层映射 404，
// 越权与不存在同一响应，不泄露存在性）。
func (r *repo) GetNote(ctx context.Context, userID, noteID string) (*VoiceNote, error) {
	var n VoiceNote
	err := r.db.WithContext(ctx).
		Select(hasMinutesSelect).
		Where("id = ? AND user_id = ?", noteID, userID).
		First(&n).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errRowGone
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// ListSegments 按段序返回速记的全部段。
func (r *repo) ListSegments(ctx context.Context, noteID string) ([]VoiceNoteSegment, error) {
	var out []VoiceNoteSegment
	err := r.db.WithContext(ctx).
		Where("voice_note_id = ?", noteID).
		Order("position ASC").Find(&out).Error
	return out, err
}

// ListFilter 是列表的过滤条件。
type ListFilter struct {
	Q      string // 匹配标题与转写文字
	Tag    string // 按标签精确过滤（jsonb 包含）
	Status string // 按转写状态过滤
}

// List 本人速记分页列表，创建时间倒序。
func (r *repo) List(ctx context.Context, userID string, f ListFilter, page, pageSize int) ([]VoiceNote, int64, error) {
	q := r.db.WithContext(ctx).Model(&VoiceNote{}).Where("user_id = ?", userID)
	if f.Q != "" {
		pat := escapeLike(f.Q)
		q = q.Where("title ILIKE ? OR text ILIKE ?", pat, pat)
	}
	if f.Tag != "" {
		// 标签按 jsonb 包含过滤：["标签"] 是被包含方，走 GIN (jsonb_path_ops) 索引
		cond, err := json.Marshal([]string{f.Tag})
		if err != nil {
			return nil, 0, err
		}
		q = q.Where("tags @> ?::jsonb", string(cond))
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []VoiceNote
	// Select 放在 Count 之后：Count 只关心行数，投影列交给 Find
	err := q.Select(hasMinutesSelect).Order("created_at DESC").
		Limit(pageSize).Offset((page - 1) * pageSize).
		Find(&out).Error
	return out, total, err
}

// Search 全局搜索本人的速记：标题与转写文本都匹配（ILIKE，不建索引——
// pg_trgm 未装且扩展只能在初始化迁移里建），按 updated_at 降序最多返回
// limit 条。少于 2 个字的查询只匹配标题——单字在长文本里命中太泛，
// 按契约口径不进正文匹配。
func (r *repo) Search(ctx context.Context, userID, q string, limit int) ([]VoiceNote, error) {
	pat := escapeLike(q)
	db := r.db.WithContext(ctx).Model(&VoiceNote{}).Where("user_id = ?", userID)
	if utf8.RuneCountInString(q) >= searchMinBodyRunes {
		db = db.Where("title ILIKE ? OR text ILIKE ?", pat, pat)
	} else {
		db = db.Where("title ILIKE ?", pat)
	}
	var out []VoiceNote
	err := db.Order("updated_at DESC, id DESC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// escapeLike 转义 ILIKE 模式里的通配符与转义符，防止用户输入 % _ \ 全表扫。
func escapeLike(q string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(q) + "%"
}

// UpdateFields 按 ID 修改本人速记的指定列（PATCH：title/text/tags）。
func (r *repo) UpdateFields(ctx context.Context, userID, noteID string, fields map[string]any) error {
	res := r.db.WithContext(ctx).Model(&VoiceNote{}).
		Where("id = ? AND user_id = ?", noteID, userID).
		Updates(fields)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// DeleteNote 在一个事务里删除速记与其全部段，返回待删的音频文件 ID 列表
// （对象本体在 MinIO 与 files 表，由上层经文件模块的 service 删除）。
func (r *repo) DeleteNote(ctx context.Context, userID, noteID string) ([]string, error) {
	var fileIDs []string
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var segs []VoiceNoteSegment
		if err := tx.Where("voice_note_id = ? AND user_id = ?", noteID, userID).
			Find(&segs).Error; err != nil {
			return err
		}
		if err := tx.Where("voice_note_id = ? AND user_id = ?", noteID, userID).
			Delete(&VoiceNoteSegment{}).Error; err != nil {
			return err
		}
		// 纪要与速记同模块，删除速记连带删纪要（已建成的待办属于 todo 模块，
		// 无外键、不受影响）；先删子行，速记行的删除结果才是存在性判据
		if err := tx.Where("voice_note_id = ? AND user_id = ?", noteID, userID).
			Delete(&VoiceNoteMinute{}).Error; err != nil {
			return err
		}
		res := tx.Where("id = ? AND user_id = ?", noteID, userID).Delete(&VoiceNote{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errRowGone
		}
		fileIDs = make([]string, 0, len(segs))
		for _, s := range segs {
			fileIDs = append(fileIDs, s.FileID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return fileIDs, nil
}

// claimRow 是领取查询的 RETURNING 行；领取时间原样带回，结果落库时
// 用它做条件（领取被卡住释放并被别的实例接手后，旧实例落不了库）。
type claimRow struct {
	ID              string
	UserID          string
	ClaimedAt       *time.Time
	RefineClaimedAt *time.Time
}

// ClaimTranscribe 领取一批待转写的速记：条件更新 pending → transcribing 并
// 写领取时间。子查询 FOR UPDATE SKIP LOCKED 保证多实例领取互斥（同一行
// 只会被一个实例的 UPDATE 命中），按创建时间先进先出。
func (r *repo) ClaimTranscribe(ctx context.Context, now time.Time, limit int) ([]claimRow, error) {
	now = dbTime(now)
	var out []claimRow
	err := r.db.WithContext(ctx).Raw(`
		UPDATE voice_notes SET status = ?, claimed_at = ?, updated_at = ?
		WHERE id IN (
			SELECT id FROM voice_notes WHERE status = ?
			ORDER BY created_at ASC LIMIT ?
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, user_id, claimed_at`,
		StatusTranscribing, now, now, StatusPending, limit).Scan(&out).Error
	return out, err
}

// ClaimRefine 领取一批待润色的速记：条件更新 pending → processing，同上互斥。
func (r *repo) ClaimRefine(ctx context.Context, now time.Time, limit int) ([]claimRow, error) {
	now = dbTime(now)
	var out []claimRow
	err := r.db.WithContext(ctx).Raw(`
		UPDATE voice_notes SET refine_status = ?, refine_claimed_at = ?, updated_at = ?
		WHERE id IN (
			SELECT id FROM voice_notes WHERE refine_status = ?
			ORDER BY created_at ASC LIMIT ?
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, user_id, refine_claimed_at`,
		RefineProcessing, now, now, RefinePending, limit).Scan(&out).Error
	return out, err
}

// ReleaseStuckTranscribe 把领取后超过阈值还没结束的转写释放回 pending
// （不计失败）：claimed_at 早于 before 的 transcribing 行回到 pending。
// 返回释放的行数。
func (r *repo) ReleaseStuckTranscribe(ctx context.Context, before, now time.Time) (int64, error) {
	now = dbTime(now)
	res := r.db.WithContext(ctx).Exec(`
		UPDATE voice_notes SET status = ?, claimed_at = NULL, updated_at = ?
		WHERE status = ? AND claimed_at IS NOT NULL AND claimed_at < ?`,
		StatusPending, now, StatusTranscribing, dbTime(before))
	return res.RowsAffected, res.Error
}

// ReleaseStuckRefine 把领取后超过阈值还没结束的润色释放回 pending（不计失败）。
func (r *repo) ReleaseStuckRefine(ctx context.Context, before, now time.Time) (int64, error) {
	now = dbTime(now)
	res := r.db.WithContext(ctx).Exec(`
		UPDATE voice_notes SET refine_status = ?, refine_claimed_at = NULL, updated_at = ?
		WHERE refine_status = ? AND refine_claimed_at IS NOT NULL AND refine_claimed_at < ?`,
		RefinePending, now, RefineProcessing, dbTime(before))
	return res.RowsAffected, res.Error
}

// SaveSegmentResult 写一段的转写结果（成功的段落保留文字，供重试续传与拼接）。
func (r *repo) SaveSegmentResult(ctx context.Context, segID, status, text string, errMsg *string) error {
	return r.db.WithContext(ctx).Model(&VoiceNoteSegment{}).
		Where("id = ?", segID).
		Updates(map[string]any{
			"status":        status,
			"text":          text,
			"error_message": errMsg,
		}).Error
}

// FinishTranscribe 结束一篇速记的转写（条件更新：仍处于本次领取的状态——
// 卡住释放后别的实例重新领取时 claimed_at 变化，旧实例的结果不再落库）。
// ok=全部段成功；失败时保留已转写的段文字在 segments 里供重试续传。
func (r *repo) FinishTranscribe(ctx context.Context, noteID string, claimedAt time.Time, ok bool, text string, errMsg *string, durationMS int64, finishedAt time.Time) (bool, error) {
	now := dbTime(finishedAt)
	fields := map[string]any{
		"claimed_at": nil,
		"updated_at": now,
	}
	if ok {
		fields["status"] = StatusReady
		fields["text"] = text
		fields["error_message"] = nil
		fields["duration_ms"] = durationMS
		fields["transcribed_at"] = now
	} else {
		fields["status"] = StatusFailed
		fields["error_message"] = errMsg
	}
	res := r.db.WithContext(ctx).Model(&VoiceNote{}).
		Where("id = ? AND status = ? AND claimed_at = ?", noteID, StatusTranscribing, dbTime(claimedAt)).
		Updates(fields)
	return res.RowsAffected > 0, res.Error
}

// FinishRefine 结束一篇速记的润色（条件更新同 FinishTranscribe）。
// retry=失败但未超自动重试上限（回 pending 等下一轮），否则保持 failed。
func (r *repo) FinishRefine(ctx context.Context, noteID string, claimedAt time.Time, ok, retry bool, refinedText string, errMsg *string, finishedAt time.Time) (bool, error) {
	now := dbTime(finishedAt)
	fields := map[string]any{
		"refine_claimed_at": nil,
		"updated_at":        now,
		"refine_error":      errMsg,
	}
	switch {
	case ok:
		fields["refine_status"] = RefineReady
		fields["refined_text"] = refinedText
		fields["refine_error"] = nil
		fields["refine_attempts"] = 0
	case retry:
		fields["refine_status"] = RefinePending
		fields["refine_attempts"] = gorm.Expr("refine_attempts + 1")
	default:
		fields["refine_status"] = RefineFailed
		fields["refine_attempts"] = gorm.Expr("refine_attempts + 1")
	}
	res := r.db.WithContext(ctx).Model(&VoiceNote{}).
		Where("id = ? AND refine_status = ? AND refine_claimed_at = ?", noteID, RefineProcessing, dbTime(claimedAt)).
		Updates(fields)
	return res.RowsAffected > 0, res.Error
}

// ResetFailedTranscribe 重试入口：把失败的速记放回 pending，并把未完成的段
// （pending/failed）重置为待转写；已完成的段保留文字与状态，重试续传。
func (r *repo) ResetFailedTranscribe(ctx context.Context, userID, noteID string, now time.Time) (bool, error) {
	now = dbTime(now)
	changed := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&VoiceNote{}).
			Where("id = ? AND user_id = ? AND status = ?", noteID, userID, StatusFailed).
			Updates(map[string]any{
				"status":        StatusPending,
				"error_message": nil,
				"claimed_at":    nil,
				"updated_at":    now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errRowGone
		}
		changed = true
		return tx.Model(&VoiceNoteSegment{}).
			Where("voice_note_id = ? AND status <> ?", noteID, SegmentDone).
			Updates(map[string]any{
				"status":        SegmentPending,
				"error_message": nil,
			}).Error
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// ResetFailedRefine 重试入口：把润色失败的速记放回 pending 并清零自动重试
// 计数（用户手动重试重新获得完整的重试预算）。
func (r *repo) ResetFailedRefine(ctx context.Context, userID, noteID string, now time.Time) (bool, error) {
	now = dbTime(now)
	res := r.db.WithContext(ctx).Model(&VoiceNote{}).
		Where("id = ? AND user_id = ? AND refine_status = ?", noteID, userID, RefineFailed).
		Updates(map[string]any{
			"refine_status":     RefinePending,
			"refine_error":      nil,
			"refine_attempts":   0,
			"refine_claimed_at": nil,
			"updated_at":        now,
		})
	return res.RowsAffected > 0, res.Error
}

// newIDs 生成 n 个应用层 ID（uuid v7 字符串）。
func newIDs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = idgen.NewID()
	}
	return out
}

// CountCreatedBetween 统计用户在时间区间内（左闭右开）创建的速记数，
// 默认标题的当天序号用它。
func (r *repo) CountCreatedBetween(ctx context.Context, userID string, from, to time.Time) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&VoiceNote{}).
		Where("user_id = ? AND created_at >= ? AND created_at < ?", userID, dbTime(from), dbTime(to)).
		Count(&n).Error
	return n, err
}

// ---- 会议纪要（S17，迁移 000046）----

// GetMinutes 取本人速记的纪要；非本人或没有纪要返回 errRowGone（上层映射
// 404，越权与不存在同一响应）。
func (r *repo) GetMinutes(ctx context.Context, userID, noteID string) (*VoiceNoteMinute, error) {
	var m VoiceNoteMinute
	err := r.db.WithContext(ctx).
		Where("voice_note_id = ? AND user_id = ?", noteID, userID).
		First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errRowGone
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// UpsertMinutes 写纪要（一篇速记一份）：先按 (voice_note_id, user_id) 尝试
// 更新，没有行再插入——生成与手工保存都走覆盖语义，唯一约束兜底并发插入。
func (r *repo) UpsertMinutes(ctx context.Context, m *VoiceNoteMinute) error {
	m.CreatedAt, m.UpdatedAt = dbTime(m.CreatedAt), dbTime(m.UpdatedAt)
	res := r.db.WithContext(ctx).Model(&VoiceNoteMinute{}).
		Where("voice_note_id = ? AND user_id = ?", m.VoiceNoteID, m.UserID).
		Updates(map[string]any{
			"title":        m.Title,
			"summary":      m.Summary,
			"topics":       m.Topics,
			"decisions":    m.Decisions,
			"action_items": m.ActionItems,
			"source":       m.Source,
			"usage":        m.Usage,
			"updated_at":   m.UpdatedAt,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected > 0 {
		return nil
	}
	return r.db.WithContext(ctx).Create(m).Error
}

// DeleteMinutes 删除本人速记的纪要；没有纪要返回 errRowGone（上层映射 404）。
func (r *repo) DeleteMinutes(ctx context.Context, userID, noteID string) error {
	res := r.db.WithContext(ctx).
		Where("voice_note_id = ? AND user_id = ?", noteID, userID).
		Delete(&VoiceNoteMinute{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}
