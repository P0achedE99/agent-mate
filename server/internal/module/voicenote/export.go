// export.go 是速记模块的数据导出与注销清理入口（数据自主权）：速记元
// 数据与转写文本、分段、纪要。录音文件本体由文件模块统一清理。
package voicenote

import (
	"context"
	"errors"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gorm.io/gorm"
)

// userDataStore 是导出与清理需要的最小数据访问（*repo 实现）。
type userDataStore interface {
	ListNotesForExport(ctx context.Context, userID string) ([]VoiceNote, error)
	ListSegmentsForExport(ctx context.Context, userID string) ([]VoiceNoteSegment, error)
	ListMinutesForExport(ctx context.Context, userID string) ([]VoiceNoteMinute, error)
	PurgeUserData(ctx context.Context, userID string) error
}

// ExportUserData 导出速记（元数据、转写与润色文本）、分段与纪要。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("速记模块的导出能力未接线（store 未实现 userDataStore）")
	}
	notes, err := uds.ListNotesForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	segments, err := uds.ListSegmentsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	minutes, err := uds.ListMinutesForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"voice_notes": notes, "segments": segments, "minutes": minutes}, nil
}

// PurgeUserData 注销清理：纪要 → 分段 → 速记，按 user_id 全删。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("速记模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if err := uds.PurgeUserData(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除速记失败: " + err.Error())
	}
	return nil
}

// ListNotesForExport 实现 userDataStore。
func (r *repo) ListNotesForExport(ctx context.Context, userID string) ([]VoiceNote, error) {
	var out []VoiceNote
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// ListSegmentsForExport 实现 userDataStore（分段没有 user_id，按速记集合取）。
func (r *repo) ListSegmentsForExport(ctx context.Context, userID string) ([]VoiceNoteSegment, error) {
	var out []VoiceNoteSegment
	err := r.db.WithContext(ctx).Where(
		"voice_note_id IN (SELECT id FROM voice_notes WHERE user_id = ?)", userID).
		Order("voice_note_id ASC, position ASC").Find(&out).Error
	return out, err
}

// ListMinutesForExport 实现 userDataStore。
func (r *repo) ListMinutesForExport(ctx context.Context, userID string) ([]VoiceNoteMinute, error) {
	var out []VoiceNoteMinute
	err := r.db.WithContext(ctx).Where(
		"voice_note_id IN (SELECT id FROM voice_notes WHERE user_id = ?)", userID).
		Order("voice_note_id ASC").Find(&out).Error
	return out, err
}

// PurgeUserData 实现 userDataStore。
func (r *repo) PurgeUserData(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 纪要与分段没有 user_id 列，按该用户的速记集合级联删除
		if err := tx.Where("voice_note_id IN (SELECT id FROM voice_notes WHERE user_id = ?)", userID).
			Delete(&VoiceNoteMinute{}).Error; err != nil {
			return err
		}
		if err := tx.Where("voice_note_id IN (SELECT id FROM voice_notes WHERE user_id = ?)", userID).
			Delete(&VoiceNoteSegment{}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", userID).Delete(&VoiceNote{}).Error
	})
}

var _ userDataStore = (*repo)(nil)
