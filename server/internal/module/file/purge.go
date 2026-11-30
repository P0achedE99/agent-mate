// purge.go 是文件模块的注销清理入口（数据自主权）：删除对象存储里的全部
// 文件与 files 表记录。先删对象后删行：对象删除失败返回错误让整个清理
// 重试（RemoveObject 幂等，重复删除不存在的对象是成功）。
package file

import (
	"context"
	"time"

	"github.com/minio/minio-go/v7"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// PurgeUserData 注销清理：删对象 → 删行。幂等。
func (s *service) PurgeUserData(ctx context.Context, userID string) error {
	rows, err := s.userDataRepo().ListByUser(ctx, userID)
	if err != nil {
		return errs.ErrInternal.WithDetail("注销清理：查询文件清单失败: " + err.Error())
	}
	for _, f := range rows {
		bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := s.oss.RemoveObject(bg, s.bucket, f.ObjectKey, minio.RemoveObjectOptions{}); err != nil {
			cancel()
			return errs.ErrInternal.WithDetail("注销清理：删除对象失败: " + err.Error())
		}
		cancel()
	}
	if _, err := s.userDataRepo().DeleteAllByUser(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("注销清理：删除文件记录失败: " + err.Error())
	}
	return nil
}

// DeleteAllByUser 实现 fileUserDataRepo。
func (r *repo) DeleteAllByUser(ctx context.Context, userID string) (int64, error) {
	res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&File{})
	return res.RowsAffected, res.Error
}
