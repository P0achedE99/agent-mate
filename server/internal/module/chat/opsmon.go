package chat

import (
	"context"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
)

// opsmonFailureRow 是最近失败查询的扫描行：error_message 列可空，SQL 里
// 已折成空串；failed_at 与仓储查询里的 created_at 表达式一一对应。
type opsmonFailureRow struct {
	ID           string
	UserID       string
	ErrorMessage string
	FailedAt     time.Time
}

// opsmonStore 是运行监控取数需要的最小数据访问（*Repo 实现），独立于
// store：单测的假实现不必覆盖大接口。store 缺这个能力时按错误返回（部分
// 单测环境；生产装配恒传 *Repo）。
type opsmonStore interface {
	RecentFailureRows(ctx context.Context, since time.Time, limit int) ([]opsmonFailureRow, error)
}

// GenerationStats 实现 opsmon.GenerationStatser：本进程在途对话生成的
// 单实例口径快照。没有在途生成时 InFlight=0、OldestStartedAt=nil。
func (s *Service) GenerationStats() opsmon.GenerationStats {
	n, oldest := s.actives.snapshot()
	return opsmon.GenerationStats{InFlight: n, OldestStartedAt: oldest}
}

// RecentFailures 实现 opsmon.FailureReporter：返回 since 之后失败的对话
// 生成消息，按失败时间倒序，最多 limit 条。为什么这里不限用户：它是管理员
// 运行监控的全局视角，只经管理员鉴权的接口可达，不挂在任何面向用户的
// handler 上。
func (s *Service) RecentFailures(ctx context.Context, since time.Time, limit int) ([]opsmon.Failure, error) {
	// limit <= 0 兜底成 DefaultLimit：PG 的 LIMIT 拒绝负数，0 条会让监控页
	// 开出空窗（五个模块同一口径）。
	if limit <= 0 {
		limit = opsmon.DefaultLimit
	}
	rs, ok := s.st.(opsmonStore)
	if !ok {
		// 静默返回空列表会把装配缺口伪装成「没有失败」：报错让监控页显示
		// 「这一类没取到」，缺口不再被掩盖。
		return nil, errs.ErrInternal.WithUserMsg("该模块未接入数据库，读不到失败记录").
			WithDetail("chat 的 store 未实现 opsmonStore（生产装配恒传 *Repo）")
	}
	rows, err := rs.RecentFailureRows(ctx, since, limit)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询最近失败的对话生成消息失败: " + err.Error())
	}
	out := make([]opsmon.Failure, 0, len(rows))
	for _, r := range rows {
		out = append(out, opsmon.Failure{
			Source:       opsmon.SourceChatMessage,
			ID:           r.ID,
			Kind:         "对话生成",
			UserID:       r.UserID,
			ErrorMessage: opsmon.TruncateMessage(r.ErrorMessage, 300),
			FailedAt:     r.FailedAt,
		})
	}
	return out, nil
}

// 编译期断言：对话模块的 service 满足运行监控的两个取数接口。
var (
	_ opsmon.FailureReporter   = (*Service)(nil)
	_ opsmon.GenerationStatser = (*Service)(nil)
)
