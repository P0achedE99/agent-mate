// avatar_retire.go 是「被替换的旧头像进入保留期」的智能体侧收口：Update 换
// 头像与头像生成回调落库（ApplyGeneratedAvatar）两处都会让旧头像失去
// agents.avatar_file_id 引用，由这里把「换下来的旧头像 ID」交给文件模块安排
// 进保留期（7 天，与对话媒体一致）。是否仍被别处引用（用户头像与智能体头像
// 共用、多个智能体共用同一张图）由文件模块经头像引用全集核对，本模块不做
// 判断；漏掉的（含删除智能体留下的头像）由文件模块的孤儿清理任务兜底。
package agents

import (
	"context"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// AvatarRetirement 是文件网关的可选扩展接口：把被替换的旧头像安排进保留期。
// 独立于 AvatarFileOps 声明（不并进主接口）：现有单测的假网关不必跟着补方法，
// 服务层运行时经类型断言取用；未实现时旧头像不安排保留期，由文件模块的孤儿
// 清理任务兜底，属清晰降级。
type AvatarRetirement interface {
	// ScheduleAvatarExpiry 把本人一个 avatar 用途的文件安排进保留期；
	// 行不存在、非本人或仍被引用时是幂等空操作，err 非 nil 由调用方记日志。
	ScheduleAvatarExpiry(ctx context.Context, userID, fileID string) error
}

// avatarRefStore 是「当前被用作头像的文件 ID 全集」查询需要的最小数据访问
// （*Repo 实现，独立于 store：现有单测的假实现不必跟着补方法，与 themeStore
// 同一做法）。
type avatarRefStore interface {
	// ListAvatarFileIDs 返回当前被用作头像的全部文件 ID（跨用户，文件模块
	// 的「安排过期」共用核对与孤儿头像清理用）。
	ListAvatarFileIDs(ctx context.Context) ([]string, error)
}

// AvatarFileIDsInUse 返回当前仍被自建智能体用作头像的文件 ID 全集（跨模块
// 查询，装配层适配成文件模块的 AvatarRefSource）。store 未实现头像引用查询
// （部分单测的假仓储）时按内部错误返回，文件模块会放弃安排与清理——宁可
// 不清也不误清。
func (s *Service) AvatarFileIDsInUse(ctx context.Context) (map[string]struct{}, error) {
	rs, ok := any(s.st).(avatarRefStore)
	if !ok {
		return nil, errs.ErrInternal.WithDetail("store 未实现头像引用查询")
	}
	ids, err := rs.ListAvatarFileIDs(ctx)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询智能体头像引用失败: " + errs.From(err).Detail())
	}
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out, nil
}

// retireReplacedAvatar 更换头像生效后把被换下的旧头像交给文件模块安排保留期
// （尽力而为）：换头像的写入已生效，安排失败只记日志不回滚——旧头像若已无
// 引用，文件模块的孤儿清理任务每轮都会把它安排过期，这里失败最多晚一轮。
// prev 为空（原来没有头像）或与 new 相同（重复设置同一文件）时不安排。
func (s *Service) retireReplacedAvatar(ctx context.Context, userID string, prev, new *string) {
	if prev == nil || *prev == "" {
		return
	}
	if new != nil && *new == *prev {
		return
	}
	retire := s.resolveAvatarRetirement()
	if retire == nil {
		return // 未接线（部分测试环境）：等孤儿清理任务兜底
	}
	if err := retire.ScheduleAvatarExpiry(ctx, userID, *prev); err != nil {
		s.logger.Warn().Err(err).Str("user_id", userID).Str("file_id", *prev).
			Msg("被替换的智能体头像安排保留期失败，等孤儿清理任务兜底")
	}
}

// resolveAvatarRetirement 从文件网关上断言可选扩展（见 AvatarRetirement）。
func (s *Service) resolveAvatarRetirement() AvatarRetirement {
	if s.files == nil {
		return nil
	}
	r, _ := s.files.(AvatarRetirement)
	return r
}
