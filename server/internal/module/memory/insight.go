// insight.go 是熟悉度（展示智能体有多了解用户）需要的只读统计：按池计数
// 与用户画像就绪判定。智能体模块经装配层的窄接口调用这些方法，memory
// 包自身不依赖 agents 包的类型。只读不改状态，失败按普通错误上抛，由
// 调用方决定降级还是报错。
package memory

import (
	"context"
	"strings"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// poolCounter 是单池计数的最小仓储能力（可选接口，与 store 分开声明）：
// 真实 Repo 实现了它（一条 COUNT），现有单测的假仓储不必补实现——取不到时
// 退回 CountsByType 的 Total，口径一致，只是多一次分组。
type poolCounter interface {
	CountPool(ctx context.Context, userID string, pool PoolFilter) (int64, error)
}

// countPool 取指定池的生效条数：仓储支持单条 COUNT 时走它，否则退回
// CountsByType 的 Total（同一口径，部分单测环境）。
func (s *Service) countPool(ctx context.Context, userID string, pool PoolFilter) (int64, error) {
	if pc, ok := s.st.(poolCounter); ok {
		n, err := pc.CountPool(ctx, userID, pool)
		if err != nil {
			return 0, err
		}
		return n, nil
	}
	row, err := s.st.CountsByType(ctx, userID, pool)
	if err != nil {
		return 0, err
	}
	return row.Total, nil
}

// PoolCounts 统计该用户两个记忆池里生效中的记忆条数：own 为指定智能体的
// 独立池（agent_id = 智能体 ID），shared 为全局池（agent_id IS NULL，全局池
// 的记忆不属于任何智能体）。熟悉度的「记忆分项」按智能体的记忆范围取其中
// 一个：isolated 取 own，global 取 shared。归档与禁用的记忆不计（与
// CountsByType 同一口径，只数 status = active）。
func (s *Service) PoolCounts(ctx context.Context, userID, agentID string) (own, shared int64, err error) {
	own, err = s.countPool(ctx, userID, agentPool(&agentID))
	if err != nil {
		return 0, 0, errs.ErrInternal.WithDetail("统计智能体独立池记忆条数失败: " + err.Error())
	}
	shared, err = s.countPool(ctx, userID, globalPool())
	if err != nil {
		return 0, 0, errs.ErrInternal.WithDetail("统计全局池记忆条数失败: " + err.Error())
	}
	return own, shared, nil
}

// PoolCount 只统计一个池的生效条数：ownPool 为真取指定智能体的独立池，
// 否则取全局池。ContextFacts（每轮生成的热路径）只需要计分口径那一个池，
// 用它省掉另一次 COUNT。口径与 PoolCounts 一致（status = active）。
func (s *Service) PoolCount(ctx context.Context, userID, agentID string, ownPool bool) (int64, error) {
	pool := globalPool()
	if ownPool {
		agentIDCopy := agentID
		pool = agentPool(&agentIDCopy)
	}
	n, err := s.countPool(ctx, userID, pool)
	if err != nil {
		if ownPool {
			return 0, errs.ErrInternal.WithDetail("统计智能体独立池记忆条数失败: " + err.Error())
		}
		return 0, errs.ErrInternal.WithDetail("统计全局池记忆条数失败: " + err.Error())
	}
	return n, nil
}

// ProfileReady 判断用户画像是否存在且非空：user_profiles 无行、或正文
// 清洗掉首尾空白后为空都算「没有画像」（熟悉度的画像分项与建议项口径一致；
// ContextFacts 不调用本方法——事实行用不到画像判定）。
func (s *Service) ProfileReady(ctx context.Context, userID string) (bool, error) {
	p, err := s.st.GetProfile(ctx, userID)
	if err != nil {
		return false, errs.ErrInternal.WithDetail("查询用户画像失败: " + err.Error())
	}
	if p == nil {
		return false, nil
	}
	return strings.TrimSpace(p.Content) != "", nil
}
