// export.go 是子 agent 任务模块的数据导出与注销清理入口（数据自主权），
// 并提供「取消该用户全部进行中任务」的窄接口（清空对话与注销前调用，
// 任务记录保留，由用户自行删除）。
package agenttask

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userDataStore 是导出、清理与批量取消需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListForExport(ctx context.Context, userID string) ([]AgentTask, error)
	ListStepsForExport(ctx context.Context, userID string) ([]TaskStep, error)
	// DeleteAllByUser 删除该用户的全部任务，返回被删任务的 ID 列表
	//（步骤表没有 user_id，清理步骤要按这些 ID 定位）。
	DeleteAllByUser(ctx context.Context, userID string) ([]string, error)
	// DeleteOrphanStepsByTasks 清掉这批任务（已删除）的步骤行。
	DeleteOrphanStepsByTasks(ctx context.Context, taskIDs []string) (int64, error)
	ListActiveIDs(ctx context.Context, userID string) ([]string, error)
	CancelAllActive(ctx context.Context, userID, message string, finishedAt time.Time) (int64, error)
}

// ExportUserData 导出该用户的全部任务与步骤。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("任务模块的导出能力未接线（store 未实现 userDataStore）")
	}
	tasks, err := uds.ListForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	steps, err := uds.ListStepsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tasks": tasks, "steps": steps}, nil
}

// CancelRunningForUser 取消该用户全部进行中（queued / running / paused）的
// 任务：清空对话与注销前调用，避免清理后任务还在向库里写。任务记录保留
// （终态为已取消），用户可自行删除。返回取消的任务数。
func (s *Service) CancelRunningForUser(ctx context.Context, userID string) (int, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return 0, errors.New("任务模块的批量取消能力未接线（store 未实现 userDataStore）")
	}
	n, err := uds.CancelAllActive(ctx, userID, "账号操作：任务已被取消", s.nowFn().UTC())
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// PurgeUserData 注销清理：任务与步骤按 user_id 全删。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("任务模块的清理能力未接线（store 未实现 userDataStore）")
	}
	taskIDs, err := uds.DeleteAllByUser(ctx, userID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除任务失败: " + err.Error())
	}
	// 步骤表没有 user_id：按刚删掉的任务 ID 清理步骤（幂等收口；
	// 按本次删除的范围删，不做全库扫描）
	if _, err := uds.DeleteOrphanStepsByTasks(ctx, taskIDs); err != nil {
		return errs.ErrInternal.WithDetail("清理任务步骤失败: " + err.Error())
	}
	return nil
}

// ListForExport 实现 userDataStore。
func (r *Repo) ListForExport(ctx context.Context, userID string) ([]AgentTask, error) {
	var out []AgentTask
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// ListStepsForExport 实现 userDataStore（步骤没有 user_id，按任务集合取）。
func (r *Repo) ListStepsForExport(ctx context.Context, userID string) ([]TaskStep, error) {
	var out []TaskStep
	err := r.db.WithContext(ctx).Where(
		"task_id IN (SELECT id FROM agent_tasks WHERE user_id = ?)", userID).
		Order("task_id ASC, seq ASC").Find(&out).Error
	return out, err
}

// DeleteAllByUser 实现 userDataStore：先取任务 ID，步骤按 ID 删、任务随后删，
// 返回被删任务的 ID 列表。
func (r *Repo) DeleteAllByUser(ctx context.Context, userID string) ([]string, error) {
	var taskIDs []string
	err := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("user_id = ?", userID).Pluck("id", &taskIDs).Error
	if err != nil {
		return nil, err
	}
	if len(taskIDs) == 0 {
		return nil, nil
	}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("task_id IN ?", taskIDs).Delete(&TaskStep{}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", userID).Delete(&AgentTask{}).Error
	})
	if err != nil {
		return nil, err
	}
	return taskIDs, nil
}

// DeleteOrphanStepsByTasks 实现 userDataStore：按被删任务的 ID 清理步骤
// （步骤表没有 user_id，只能按任务 ID 定位；范围限定本次删除的任务，
// 不做全库扫描）。
func (r *Repo) DeleteOrphanStepsByTasks(ctx context.Context, taskIDs []string) (int64, error) {
	if len(taskIDs) == 0 {
		return 0, nil
	}
	res := r.db.WithContext(ctx).Where("task_id IN ?", taskIDs).Delete(&TaskStep{})
	return res.RowsAffected, res.Error
}

// ListActiveIDs 实现 userDataStore：未终态（可取消）的任务 ID。
func (r *Repo) ListActiveIDs(ctx context.Context, userID string) ([]string, error) {
	var out []string
	err := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("user_id = ? AND status IN (?, ?, ?)", userID, TaskStatusQueued, TaskStatusRunning, TaskStatusPaused).
		Pluck("id", &out).Error
	return out, err
}

// CancelAllActive 实现 userDataStore：条件更新把未终态任务收口为已取消
// （与单任务取消同一口径），返回取消数。
func (r *Repo) CancelAllActive(ctx context.Context, userID, message string, finishedAt time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("user_id = ? AND status IN (?, ?, ?)", userID, TaskStatusQueued, TaskStatusRunning, TaskStatusPaused).
		Updates(map[string]any{
			"status":          TaskStatusCancelled,
			"error_message":   message,
			"finished_at":     finishedAt,
			"pending_confirm": nil,
			"pause_requested": false,
			"updated_at":      finishedAt,
		})
	return res.RowsAffected, res.Error
}

var _ userDataStore = (*Repo)(nil)
