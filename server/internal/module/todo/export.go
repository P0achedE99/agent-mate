// export.go 是待办模块的数据导出入口（数据自主权）。数据访问经独立小
// 接口由 *Repo 实现，不动 repo.go 的既有 store 接口。
package todo

import (
	"context"
	"errors"
	"time"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListForExport(ctx context.Context, userID string) ([]Task, error)
	DeleteAllByUser(ctx context.Context, userID string) (int64, error)
}

// exportedTask 是导出文档里的一条待办。
type exportedTask struct {
	ID          string      `json:"id"`
	Title       string      `json:"title"`
	Notes       string      `json:"notes,omitempty"`
	DueAt       *time.Time  `json:"due_at"`
	RemindAt    *time.Time  `json:"remind_at"`
	RepeatRule  *RepeatRule `json:"repeat_rule"`
	Status      string      `json:"status"`
	Source      string      `json:"source"`
	CompletedAt *time.Time  `json:"completed_at"`
	CreatedAt   time.Time   `json:"created_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
}

// ExportUserData 导出该用户的全部待办（含已完成）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("待办模块的导出能力未接线（store 未实现 userDataStore）")
	}
	rows, err := uds.ListForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]exportedTask, 0, len(rows))
	for _, t := range rows {
		out = append(out, exportedTask{
			ID:          t.ID,
			Title:       t.Title,
			Notes:       t.Notes,
			DueAt:       t.DueAt,
			RemindAt:    t.RemindAt,
			RepeatRule:  t.RepeatRule,
			Status:      t.Status,
			Source:      t.Source,
			CompletedAt: t.CompletedAt,
			CreatedAt:   t.CreatedAt,
			UpdatedAt:   t.UpdatedAt,
		})
	}
	return out, nil
}

// PurgeUserData 注销清理：删除该用户的全部待办。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("待办模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if _, err := uds.DeleteAllByUser(ctx, userID); err != nil {
		return err
	}
	return nil
}

// ListForExport 实现 userDataStore。
func (r *Repo) ListForExport(ctx context.Context, userID string) ([]Task, error) {
	var out []Task
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Select(taskColumns).Find(&out).Error
	return out, err
}

// DeleteAllByUser 实现 userDataStore。
func (r *Repo) DeleteAllByUser(ctx context.Context, userID string) (int64, error) {
	res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&Task{})
	return res.RowsAffected, res.Error
}

// 编译期检查 *Repo 实现了导出与清理的小接口。
var _ userDataStore = (*Repo)(nil)
