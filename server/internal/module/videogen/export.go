// export.go 是生视频模块的数据导出与注销清理入口（数据自主权）。
package videogen

import (
	"context"
	"errors"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListForExport(ctx context.Context, userID string) ([]VideoJob, error)
	DeleteAllByUser(ctx context.Context, userID string) (int64, error)
	// CancelActiveForUser 把该用户在途（排队 / 已提交上游 / 生成中）的
	// 作业置为已取消终态：完成路径的条件更新不再生效，不会写入结果文件。
	CancelActiveForUser(ctx context.Context, userID, message string, now time.Time) (int64, error)
}

// ExportUserData 导出视频生成任务记录（生成的视频文件本体不打包）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("生视频模块的导出能力未接线（store 未实现 userDataStore）")
	}
	rows, err := uds.ListForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// CancelRunningForUser 取消该用户全部在途生视频作业（数据自主权：注销 /
// 清空前由 accountdata 调用）。返回取消的作业数。
func (s *Service) CancelRunningForUser(ctx context.Context, userID string) (int, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return 0, errors.New("生视频模块的取消能力未接线（store 未实现 userDataStore）")
	}
	n, err := uds.CancelActiveForUser(ctx, userID, "账号操作：作业已被取消", time.Now().UTC())
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// PurgeUserData 注销清理：删除该用户的全部生视频任务。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("生视频模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if _, err := uds.DeleteAllByUser(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除生视频任务失败: " + err.Error())
	}
	return nil
}

// ListForExport 实现 userDataStore。
func (r *Repo) ListForExport(ctx context.Context, userID string) ([]VideoJob, error) {
	var out []VideoJob
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// DeleteAllByUser 实现 userDataStore。
func (r *Repo) DeleteAllByUser(ctx context.Context, userID string) (int64, error) {
	res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&VideoJob{})
	return res.RowsAffected, res.Error
}

// CancelActiveForUser 实现 userDataStore：在途作业置为已取消终态（清掉
// 轮询时间），轮询 / 完成路径按状态做条件更新，被取消的作业不再写入。
func (r *Repo) CancelActiveForUser(ctx context.Context, userID, message string, now time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Model(&VideoJob{}).
		Where("user_id = ? AND status IN (?, ?, ?)", userID, StatusQueued, StatusSubmitted, StatusRunning).
		Updates(map[string]any{
			"status":        StatusCanceled,
			"error_message": message,
			"next_poll_at":  nil,
			"completed_at":  now,
			"updated_at":    now,
		})
	return res.RowsAffected, res.Error
}

var _ userDataStore = (*Repo)(nil)
