// purge.go 是智能体模块的注销清理入口（数据自主权）：删除该用户创建的
// 全部智能体。必须幂等——清理消息可能被重试多次。
package agents

import (
	"context"
	"errors"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// purgeStore 是清理需要的最小数据访问（*Repo 实现）。
type purgeStore interface {
	DeleteAllByUser(ctx context.Context, userID string) (int64, error)
}

// PurgeUserData 删除该用户的全部智能体。会话对智能体只有 ID 引用（无
// 外键），会话由 chat 模块的清理负责，这里只删智能体行。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	ps, ok := any(s.st).(purgeStore)
	if !ok {
		return errors.New("智能体模块的清理能力未接线（store 未实现 purgeStore）")
	}
	if _, err := ps.DeleteAllByUser(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除智能体失败: " + err.Error())
	}
	return nil
}

// DeleteAllByUser 实现 purgeStore：按 user_id 全量删除。
func (r *Repo) DeleteAllByUser(ctx context.Context, userID string) (int64, error) {
	res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&Agent{})
	return res.RowsAffected, res.Error
}

// ListForExport 实现 userDataStore（agents/export.go）：全量取该用户的
// 智能体行。
func (r *Repo) ListForExport(ctx context.Context, userID string) ([]Agent, error) {
	var out []Agent
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// 编译期检查两个小接口都由 *Repo 实现。
var (
	_ userDataStore = (*Repo)(nil)
	_ purgeStore    = (*Repo)(nil)
)
