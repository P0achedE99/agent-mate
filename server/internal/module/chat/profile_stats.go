// profile_stats.go 是使用画像的聚合查询（stats 模块经窄接口调用）：按用户
// 与时间区间在 SQL 里聚计 messages，不把消息拉进内存数。stats 模块不能直接
// 读本模块的表（模块协作只经 service 接口），所以聚合的仓储方法与对外方法
// 都收在本文件：表结构或分桶口径变化时只改这一个包。
// 分桶时区与用量统计同一口径（UTC+8 日历日 / 固定偏移；PG 对字符串时区
// 按 POSIX 西正东负解释，必须用 INTERVAL，见 infra/usagex 的 dayBucketSQL）。
package chat

import (
	"context"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// profileDayBucketSQL 把 timestamptz 换算成 UTC+8 日历日，与 usagex 的
// 用量按日聚合同一写法（INTERVAL 而非字符串时区，原因见其注释）。
const profileDayBucketSQL = `to_char(created_at AT TIME ZONE INTERVAL '+08:00', 'YYYY-MM-DD')`

// profileHourBucketSQL 取 UTC+8 时区下的小时（0-23）。EXTRACT 返回 numeric，
// 显式 ::int 让扫描进 int64 不依赖驱动推断。
const profileHourBucketSQL = `EXTRACT(HOUR FROM created_at AT TIME ZONE INTERVAL '+08:00')::int`

// profileTopAgents 是常用智能体榜单的条数上限：契约约定最多 10 个。
const profileTopAgents = 10

// ProfileTotals 使用画像的区间合计（一条 SQL 的条件聚合）。
// ProactiveMessages 是主动消息数（系统插入的提醒 / 自动化 / 任务汇报等，
// origin <> 'chat'，迁移 000044 起有该列，之前的老行恒为 chat 不影响口径）。
type ProfileTotals struct {
	UserMessages      int64 `gorm:"column:user_messages"`
	AssistantMessages int64 `gorm:"column:assistant_messages"`
	Conversations     int64 `gorm:"column:conversations"`
	ProactiveMessages int64 `gorm:"column:proactive_messages"`
	ToolCalls         int64 `gorm:"column:tool_calls"`
}

// ProfileDayCount 按日（UTC+8 日历日）聚合的一行：区间内没有消息的日子
// 不出现在结果里，补零由调用方（stats 模块）做。
type ProfileDayCount struct {
	Day   string `gorm:"column:day"`
	Count int64  `gorm:"column:count"`
}

// ProfileHourCount 按小时（UTC+8，0-23）聚合的一行。
type ProfileHourCount struct {
	Hour  int   `gorm:"column:hour"`
	Count int64 `gorm:"column:count"`
}

// ProfileAgentCount 按智能体聚合的一行：Messages 数消息条数，Conversations
// 数去重会话数（一个智能体可挂多个会话）。按消息数降序截前 10。
type ProfileAgentCount struct {
	AgentID       string `gorm:"column:agent_id"`
	Messages      int64  `gorm:"column:messages"`
	Conversations int64  `gorm:"column:conversations"`
}

// ProfileUsage 使用画像的一组聚合结果（同一区间、同一用户）。
type ProfileUsage struct {
	Totals  ProfileTotals
	ByDay   []ProfileDayCount
	ByHour  []ProfileHourCount
	ByAgent []ProfileAgentCount
}

// profileStore 是使用画像需要的最小仓储能力，与 store 分开声明：现有单测
// 的假仓储不必补实现（运行时经类型断言取用，参照 agents 模块 searchStore
// 的同一做法），真实 Repo 实现全部方法。
type profileStore interface {
	ProfileTotals(ctx context.Context, userID string, start, end time.Time) (ProfileTotals, error)
	ProfileByDay(ctx context.Context, userID string, start, end time.Time) ([]ProfileDayCount, error)
	ProfileByHour(ctx context.Context, userID string, start, end time.Time) ([]ProfileHourCount, error)
	ProfileByAgent(ctx context.Context, userID string, start, end time.Time) ([]ProfileAgentCount, error)
}

// ProfileUsage 汇总当前用户在 [start, end)（半开区间，绝对时刻）的消息
// 画像聚合。归档会话照常计入（消息表的行不分会话状态）。四个聚合都是
// 单条 SQL；仓储未实现该能力时（如部分单测的假仓储）返回明确错误而不是
// 空结果，避免接线缺失被当成「没有用量」无声无息。
func (s *Service) ProfileUsage(ctx context.Context, userID string, start, end time.Time) (*ProfileUsage, error) {
	ps, ok := s.st.(profileStore)
	if !ok {
		return nil, errs.ErrInternal.WithDetail("会话模块未实现使用画像聚合")
	}
	totals, err := ps.ProfileTotals(ctx, userID, start, end)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("使用画像合计失败: " + err.Error())
	}
	byDay, err := ps.ProfileByDay(ctx, userID, start, end)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("使用画像按日聚合失败: " + err.Error())
	}
	byHour, err := ps.ProfileByHour(ctx, userID, start, end)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("使用画像按小时聚合失败: " + err.Error())
	}
	byAgent, err := ps.ProfileByAgent(ctx, userID, start, end)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("使用画像按智能体聚合失败: " + err.Error())
	}
	return &ProfileUsage{Totals: totals, ByDay: byDay, ByHour: byHour, ByAgent: byAgent}, nil
}

// ---- 聚合 SQL（messages 表的聚合归本模块的仓储管，集中在本文件） ----

// profileWhere 绑定 messages 表并追加用户与时间条件。索引现状与建议
// （2026-11 使用画像接入时盘点）：
//   - 现有索引只有单列 idx_messages_user_id (user_id)（迁移 000010）：
//     查询先按用户收窄，再在这些行上逐行过滤 created_at 范围；
//     ByAgent 的 JOIN 走 conversations 主键，不依赖额外索引。
//   - 单用户消息量级下单列索引已够用；若将来画像查询成为高频路径或
//     单用户消息量显著增长，建议补 (user_id, created_at) 复合索引
//     （范围条件直接在索引内收敛，连 COUNT(DISTINCT conversation_id)
//     的中间行集也随之变小）。迁移号由编排者分配，不要自行挑号。
func profileWhere(db *gorm.DB, userID string, start, end time.Time) *gorm.DB {
	return db.Table("messages").
		Where("user_id = ? AND created_at >= ? AND created_at < ?", userID, start, end)
}

// ProfileTotals 区间合计：分角色的消息数、涉及会话数（去重）、主动消息数
// 与工具调用次数（tool_calls JSONB 数组长度求和）。没有工具调用的消息写入的
// 是 JSON 的 null（不是空数组），jsonb_array_length 对非数组会直接报错，所以
// 只对数组求长度（真实库上一条 JSON null 就让整个使用画像 500）。
func (r *Repo) ProfileTotals(ctx context.Context, userID string, start, end time.Time) (ProfileTotals, error) {
	var row ProfileTotals
	err := profileWhere(r.db.WithContext(ctx), userID, start, end).
		Select(`COUNT(*) FILTER (WHERE role = 'user') AS user_messages,
		       COUNT(*) FILTER (WHERE role = 'assistant') AS assistant_messages,
		       COUNT(DISTINCT conversation_id) AS conversations,
		       COUNT(*) FILTER (WHERE origin <> 'chat') AS proactive_messages,
		       COALESCE(SUM(jsonb_array_length(tool_calls)) FILTER (WHERE jsonb_typeof(tool_calls) = 'array'), 0) AS tool_calls`).
		Scan(&row).Error
	if err != nil {
		return ProfileTotals{}, err
	}
	return row, nil
}

// ProfileByDay 按日（UTC+8 日历日）聚合区间内的消息数，按日期升序。
// 只返回有消息的日子，补零由调用方（stats 模块）做，与 usagex.ByDay 同一口径。
func (r *Repo) ProfileByDay(ctx context.Context, userID string, start, end time.Time) ([]ProfileDayCount, error) {
	var rows []ProfileDayCount
	err := profileWhere(r.db.WithContext(ctx), userID, start, end).
		Select(profileDayBucketSQL + ` AS day, COUNT(*) AS count`).
		Group(profileDayBucketSQL).
		Order("day").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ProfileByHour 按小时（UTC+8，0-23）聚合区间内的消息数，按小时升序。
// 只返回有消息的小时桶，补零由调用方做。
func (r *Repo) ProfileByHour(ctx context.Context, userID string, start, end time.Time) ([]ProfileHourCount, error) {
	var rows []ProfileHourCount
	err := profileWhere(r.db.WithContext(ctx), userID, start, end).
		Select(profileHourBucketSQL + ` AS hour, COUNT(*) AS count`).
		Group(profileHourBucketSQL).
		Order("hour").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ProfileByAgent 按智能体聚合区间内的消息数与去重会话数，消息数降序、
// 智能体 ID 升序并列时稳定，截前 10 条。会话归属智能体要连 conversations
// 表取 agent_id（messages 冗余的是 user_id 不是 agent_id）；本查询只读
// 当前用户自己的消息行，连表不会带出别人的数据。
func (r *Repo) ProfileByAgent(ctx context.Context, userID string, start, end time.Time) ([]ProfileAgentCount, error) {
	var rows []ProfileAgentCount
	err := r.db.WithContext(ctx).
		Raw(`SELECT c.agent_id::text AS agent_id,
		       COUNT(*) AS messages,
		       COUNT(DISTINCT m.conversation_id) AS conversations
		     FROM messages m
		     JOIN conversations c ON c.id = m.conversation_id
		     WHERE m.user_id = ? AND m.created_at >= ? AND m.created_at < ?
		     GROUP BY c.agent_id
		     ORDER BY messages DESC, agent_id
		     LIMIT ?`, userID, start, end, profileTopAgents).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}
