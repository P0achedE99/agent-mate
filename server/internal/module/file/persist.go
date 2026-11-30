// persist.go 是知识库引用的文档的「长期保留」开关：文档加入知识库时由
// 知识库模块经 service 接口调 MarkPersistent 清除保留期（expires_at 置 NULL），
// 从知识库移除 / 换源时调 ReleasePersistent 把保留期写回（created_at + 7 天，
// 已过线的即刻过期）。文件模块不查知识库的表，引用关系由知识库模块自己判定
// 后驱动这两个方法。
package file

import (
	"context"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// MarkPersistent 把一个本人的 document 文件标记为长期保留（知识库引用）：
// 清除其预计过期时刻。只对未过期的 document 生效——其他用途与已过期的文件
// 分别按不存在（404，不泄露存在性）与已过期（410）处理，与读取闸同口径。
// 条件更新带 expired_at IS NULL 并校验影响行数：一键清除与标记并发时，
// 清除的单行事务先提交则这里影响 0 行，必须按已过期（410）拒绝——静默成功
// 会让知识库挂上一个对象已删的源文件。
func (s *service) MarkPersistent(ctx context.Context, userID, fileID string) error {
	rec, err := s.getOwned(ctx, userID, fileID)
	if err != nil {
		return err
	}
	if rec.Purpose != "document" {
		// 与 GetDocumentFile 同口径：用途不对按不存在处理
		return errs.ErrNotFound
	}
	res := s.repo.db.WithContext(ctx).Model(&File{}).
		Where("id = ? AND user_id = ? AND purpose = ? AND expired_at IS NULL", fileID, userID, "document").
		Update("expires_at", nil)
	if res.Error != nil {
		return errs.ErrInternal.WithDetail("标记文件长期保留失败: " + res.Error.Error())
	}
	if res.RowsAffected == 0 {
		// getOwned 已通过（未过期、是本人 document），走到这里只能是标记
		// 与一键清除并发且清除已提交：按已过期口径答复
		return ErrFileExpired.WithData(FileExpiredData{FileID: fileID, Expired: true})
	}
	return nil
}

// ReleasePersistent 撤销长期保留（文档从知识库移除 / 换源 / 删除后调用）：
// 把预计过期时刻写回 created_at + 7 天（可能已过线，即刻过期，由清理任务
// 删除对象）。行不存在或不是 document 时是空操作——释放是引用移除的收尾，
// 文件先被删掉（并发清理）不该让引用侧的主流程失败。
func (s *service) ReleasePersistent(ctx context.Context, userID, fileID string) error {
	if err := s.repo.db.WithContext(ctx).Model(&File{}).
		Where("id = ? AND user_id = ? AND purpose = ?", fileID, userID, "document").
		Update("expires_at", gorm.Expr("created_at + ?", MediaRetention)).Error; err != nil {
		return errs.ErrInternal.WithDetail("撤销文件长期保留失败: " + err.Error())
	}
	return nil
}
