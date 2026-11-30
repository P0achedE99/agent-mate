// avatar_expiry.go 是头像的保留期安排与孤儿清理。avatar 用途写入时不带保留期
// （expiryAtFor 返回 nil），在用的头像由 users.avatar_file_id 与
// agents.avatar_file_id 引用、必须长期保留；被替换或清除后旧头像不再被任何
// 地方引用，却永久占着对象存储与额度。回收路径有两条：
//  1. ScheduleAvatarExpiry：更换头像的即时路径。持有旧头像 ID 的模块
//     （auth / agents）在头像写入生效后调用，把被换下的旧头像安排进保留期
//     （created_at + 7 天，与 ReleasePersistent 同口径——被替换的头像在替换
//     时刻已无引用，保留期从上传时刻起算：存量旧头像立即过线、额度立刻释放，
//     刚上传就换上的仍有完整的 7 天）；
//  2. RunAvatarOrphanSweep：周期任务（file.expire_media 同轮串跑）的兜底
//     路径。引用持有方经装配层提供「当前仍被引用的头像文件 ID 全集」，
//     不在集合里的 avatar 文件安排进保留期（历史遗留的孤儿、删除智能体
//     留下的头像等一切错过即时路径的行）；反过来，在集合里却带着保留期的
//     行把保留期清回 NULL。两个方向合起来维持不变式「被引用的头像永不过期、
//     不被引用的头像迟早进保留期」，重复执行幂等。
package file

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// AvatarRefSource 是「当前仍被用作头像的文件 ID 全集」的来源（窄接口）：
// users.avatar_file_id 与 agents.avatar_file_id 两个引用持有方各提供一个实现，
// 由装配层注入。文件模块不查这两张表，引用关系由持有方自己判定；查询失败必须
// 返回错误——调用方在引用状态不明时会放弃安排与清理（宁保留勿误清）。
type AvatarRefSource interface {
	// ReferencedAvatarFileIDs 返回当前仍被头像引用（用户头像或任一智能体头像）
	// 的文件 ID 集合。只读查询，不做归属过滤（清理是跨用户的维护扫描）。
	ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error)
}

const (
	// avatarOrphanGrace 孤儿清理对新上传头像的宽限窗口：上传与「设置头像」
	// 是两个请求，新文件在这段路上还没有任何引用，直接扫会把正在设置的头像
	// 安排过期。只对「安排过期」方向生效（恢复长期保留是安全方向，不受限）。
	avatarOrphanGrace = 24 * time.Hour
	// avatarSweepBatchSize 孤儿清理单批扫描的行数（与一键清除的批次同量级）。
	avatarSweepBatchSize = 200
	// avatarSweepTotalCap 孤儿清理单轮处理的行数上限：头像存量再大也是小集合，
	// 上限只是防御；没扫完的下一轮（每小时）接着推进。
	avatarSweepTotalCap = 5000
)

// ScheduleAvatarExpiry 实现 Service：把本人一个 avatar 用途的文件安排进保留期
// （expires_at 写回 created_at + 7 天）。归属与用途在这里核对（非本人 / 非头像
// 用途按不存在处理，与 MarkPersistent 同口径）；是否仍被引用经 AvatarRefSource
// 全集核对（用户头像与智能体头像共用同一文件时不安排）。已安排过或已清理的行
// 是幂等空操作。引用来源未装配或查询失败时拒绝安排：错误由调用方记日志，
// 主流程（换头像）不受影响，漏掉的由孤儿清理兜底。
func (s *service) ScheduleAvatarExpiry(ctx context.Context, userID, fileID string) error {
	if len(s.avatarRefs) == 0 {
		// 引用来源一个都没有（装配不完整 / 部分单测环境）：无法核对共用，
		// 宁可让旧头像多留（孤儿清理兜底），也不冒「把在用的共享头像安排
		// 过期」的险
		return errs.ErrInternal.WithDetail("头像引用来源未装配，拒绝安排过期")
	}
	if _, err := uuid.Parse(fileID); err != nil {
		return errs.ErrNotFound
	}
	rec, err := s.repo.getByID(ctx, fileID, userID)
	if err != nil {
		if err == errFileNotFound {
			return errs.ErrNotFound
		}
		return errs.ErrInternal.WithDetail("文件查询失败: " + err.Error())
	}
	if rec.Purpose != "avatar" {
		// 与 MarkPersistent / GetDocumentFile 同口径：用途不对按不存在处理
		return errs.ErrNotFound
	}
	if rec.ExpiredAt != nil || rec.ExpiresAt != nil {
		return nil // 已清理或已安排进保留期：重复调用是空操作（幂等）
	}
	referenced, err := s.avatarReferenced(ctx, fileID)
	if err != nil {
		return err
	}
	if referenced {
		return nil // 仍被引用（用户头像与智能体头像共用、多个智能体共用等）：不安排
	}
	res := s.repo.db.WithContext(ctx).Model(&File{}).
		Where("id = ? AND user_id = ? AND purpose = ? AND expired_at IS NULL AND expires_at IS NULL",
			fileID, userID, "avatar").
		Update("expires_at", gorm.Expr("created_at + ?", MediaRetention))
	if res.Error != nil {
		return errs.ErrInternal.WithDetail("安排头像过期失败: " + res.Error.Error())
	}
	return nil
}

// avatarReferenced 核对文件是否仍被任一来源（users / agents）用作头像。
// 任一来源查询失败即整体失败：引用状态不明时不能做不可逆的安排。
func (s *service) avatarReferenced(ctx context.Context, fileID string) (bool, error) {
	for _, src := range s.avatarRefs {
		ids, err := src.ReferencedAvatarFileIDs(ctx)
		if err != nil {
			return false, errs.ErrInternal.WithDetail("头像引用查询失败: " + err.Error())
		}
		if _, ok := ids[fileID]; ok {
			return true, nil
		}
	}
	return false, nil
}

// RunAvatarOrphanSweep 实现 Service（周期任务入口，registry 与 file.expire_media
// 同轮串跑）：把不被任何头像引用的 avatar 文件安排进保留期、把仍被引用却带着
// 保留期的行恢复长期保留（历史遗留的孤儿没有「被替换」的触发点，只能靠这里）。
// 未装配引用来源时直接跳过（引用集合拿不到，绝不把「查不到引用」当「没有引用」）；
// 任一来源查询失败则放弃整轮（下轮重试），误清一个在用头像的代价远大于晚一小时。
func (s *service) RunAvatarOrphanSweep(ctx context.Context) error {
	if len(s.avatarRefs) == 0 {
		return nil
	}
	refSet := make(map[string]struct{})
	for _, src := range s.avatarRefs {
		ids, err := src.ReferencedAvatarFileIDs(ctx)
		if err != nil {
			return errs.ErrInternal.WithDetail("孤儿头像清理的引用查询失败，本轮放弃: " + err.Error())
		}
		for id := range ids {
			refSet[id] = struct{}{}
		}
	}
	var scheduled, restored int64
	err := avatarSweepLoop(ctx, avatarSweepTotalCap, avatarSweepBatchSize, time.Now().UTC(), refSet,
		s.repo.listAvatarFiles,
		func(ctx context.Context, id string, expiresAt time.Time) error {
			res := s.repo.db.WithContext(ctx).Model(&File{}).
				Where("id = ? AND expired_at IS NULL AND expires_at IS NULL", id).
				Update("expires_at", expiresAt)
			scheduled += res.RowsAffected
			return res.Error
		},
		func(ctx context.Context, id string) error {
			res := s.repo.db.WithContext(ctx).Model(&File{}).
				Where("id = ? AND expired_at IS NULL AND expires_at IS NOT NULL", id).
				Update("expires_at", nil)
			restored += res.RowsAffected
			return res.Error
		})
	if err != nil {
		if ctx.Err() != nil {
			return err // 取消 / 超时：原样上抛让任务记为失败
		}
		return errs.ErrInternal.WithDetail("孤儿头像清理失败: " + err.Error())
	}
	if scheduled > 0 || restored > 0 {
		s.log.Info().Int64("scheduled", scheduled).Int64("restored", restored).
			Msg("孤儿头像清理完成：无引用的头像已安排进保留期")
	}
	return nil
}

// avatarSweepLoop 孤儿清理的主循环：键集分页（按 created_at, id 前进）逐批
// 扫描 avatar 文件行，按行决定「安排过期 / 恢复长期保留 / 跳过」。扫描只读
// 与单行条件更新（写入不改排序键），游标稳定；任一行更新失败立即上抛
// （任务整体记为失败，条件更新保证已处理过的行下轮幂等跳过）；达到 totalCap
// 或临近 ctx 超时（expireDeadlineMargin，与到期媒体清理同一余量）停手，
// 剩下的下一轮接着推进。
func avatarSweepLoop(
	ctx context.Context,
	totalCap, batchSize int,
	now time.Time,
	refSet map[string]struct{},
	fetch func(ctx context.Context, limit int, afterCreated time.Time, afterID string) ([]File, error),
	schedule func(ctx context.Context, id string, expiresAt time.Time) error,
	restore func(ctx context.Context, id string) error,
) error {
	var (
		processed    int
		cursorTime   time.Time
		cursorID     string
		nearDeadline = func() bool {
			dl, ok := ctx.Deadline()
			return ok && time.Until(dl) < expireDeadlineMargin
		}
	)
	for processed < totalCap {
		if err := ctx.Err(); err != nil {
			return err
		}
		if nearDeadline() {
			return nil
		}
		limit := batchSize
		if remaining := totalCap - processed; remaining < limit {
			limit = remaining
		}
		rows, err := fetch(ctx, limit, cursorTime, cursorID)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for i := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			f := &rows[i]
			_, referenced := refSet[f.ID]
			switch {
			case referenced:
				// 被引用却带着保留期（安排过期之后又被重新设为头像的行）：
				// 清回长期保留——在用头像绝不能被清理任务删掉对象
				if f.ExpiresAt != nil {
					if err := restore(ctx, f.ID); err != nil {
						return err
					}
				}
			case f.ExpiresAt == nil:
				// 宽限窗口内的新上传可能正在「上传 → 设置头像」的路上：本轮
				// 跳过，宽限期满仍无引用才安排（过线时刻 = 上传 + 7 天）
				if f.CreatedAt.Before(now.Add(-avatarOrphanGrace)) {
					if err := schedule(ctx, f.ID, f.CreatedAt.Add(MediaRetention)); err != nil {
						return err
					}
				}
			}
		}
		last := rows[len(rows)-1]
		cursorTime, cursorID = last.CreatedAt, last.ID
		processed += len(rows)
		if len(rows) < limit {
			break
		}
	}
	return nil
}
