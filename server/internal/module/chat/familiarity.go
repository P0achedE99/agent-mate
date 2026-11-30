// familiarity.go 支撑上下文里的「熟悉度事实行」：每轮生成在记忆块之后追加
// 一行事实（会话数 / 消息数 / 记得的条数），让用户问「你了解我多少 /
// 我们聊过多少次」时模型能直接答上来。数据经窄接口从智能体模块取（本模块
// 不读 agents / memory 的表）；交流量的聚合 SQL 归本模块的仓储管（会话与
// 消息两张表都在这里），由智能体模块经装配层反向调用。
package chat

import (
	"context"
	"fmt"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// AgentUsageStats 是该用户与某智能体交流量的聚合结果（智能体模块的熟悉度
// 经装配层调用）：会话数、消息数（用户与助手两侧都算）、首次对话时间与
// 最近活跃时间。口径是「真正的对话」：消息只数 origin = chat 的，会话只数
// 至少有一条对话消息的，两个时间分别取首条与末条对话消息的时间；历史分支
// （编辑重发、重新生成留下的旧消息）照常计入。没有对话过时两个时间为 nil。
type AgentUsageStats struct {
	Conversations  int64      `gorm:"column:conversations"`
	Messages       int64      `gorm:"column:messages"`
	FirstChattedAt *time.Time `gorm:"column:first_chatted_at"`
	LastActiveAt   *time.Time `gorm:"column:last_active_at"`
}

// usageStatsStore 是交流量统计需要的最小数据访问，与 store 分开声明：现有
// 单测的假仓储不必补实现（运行时经类型断言取用，参照本包 profileStore 与
// agents 模块 searchStore 的同一做法），真实 Repo 实现该方法。
type usageStatsStore interface {
	AgentUsageStats(ctx context.Context, userID, agentID string) (AgentUsageStats, error)
}

// AgentUsageStats 统计该用户与某智能体的交流量。仓储未实现该能力时（部分
// 单测的假仓储）返回明确错误而不是全零，避免接线缺失被当成「没聊过」
// 无声无息。
func (s *Service) AgentUsageStats(ctx context.Context, userID, agentID string) (AgentUsageStats, error) {
	us, ok := s.st.(usageStatsStore)
	if !ok {
		return AgentUsageStats{}, errs.ErrInternal.WithDetail("会话模块未实现智能体交流量统计")
	}
	row, err := us.AgentUsageStats(ctx, userID, agentID)
	if err != nil {
		return AgentUsageStats{}, errs.ErrInternal.WithDetail("统计智能体交流量失败: " + err.Error())
	}
	return row, nil
}

// agentUsageStatsSQL 是交流量聚合的唯一来源：Repo 执行与集成测试的 EXPLAIN
// 断言共用同一份文本，防止口径漂移。以 conversations 驱动：先按
// (user_id, agent_id) 用迁移 000061 的复合索引收敛到该用户与该智能体的会话，
// 再按 conversation_id 走既有的 idx_messages_conversation_id 连消息，只数
// origin = 'chat' 的对话消息（提醒、自动化结果、任务汇报等系统投递不计）。
// LEFT JOIN + JOIN 条件里过滤 origin，让「一条对话消息都没有的会话」在
// COUNT(DISTINCT m.conversation_id) 里不出现（NULL 不参与 DISTINCT 计数）：
// 空会话与自动化每次运行新建的归档会话因此不计入交流量。first / last 取
// 消息时间而不是会话的 created_at / last_message_at——后者会被系统投递的
// 提醒刷新，不代表「聊过天」。本查询只读当前用户自己的会话行，连表不会
// 带出别人的数据。归档会话照常计入，历史分支的消息照常计入。
const agentUsageStatsSQL = `SELECT COUNT(DISTINCT m.conversation_id) AS conversations,
	       COUNT(m.id) AS messages,
	       MIN(m.created_at) AS first_chatted_at,
	       MAX(m.created_at) AS last_active_at
	     FROM conversations c
	     LEFT JOIN messages m ON m.conversation_id = c.id AND m.origin = 'chat'
	     WHERE c.user_id = ? AND c.agent_id = ?`

// AgentUsageStats 执行交流量聚合（口径见 agentUsageStatsSQL）。
func (r *Repo) AgentUsageStats(ctx context.Context, userID, agentID string) (AgentUsageStats, error) {
	var row AgentUsageStats
	err := r.db.WithContext(ctx).
		Raw(agentUsageStatsSQL, userID, agentID).
		Scan(&row).Error
	if err != nil {
		return AgentUsageStats{}, err
	}
	return row, nil
}

// FamiliaritySource 是本模块向智能体模块声明的窄接口（可选依赖）：上下文
// 事实行需要的熟悉度事实。实现由装配层适配（registry/chat.go 转发智能体
// 模块的 ContextFacts）；nil 时（未接线，如部分单测）不附事实行，行为与
// 没有该功能完全一致。
type FamiliaritySource interface {
	// ContextFacts 返回 (会话数, 消息数, 该智能体记得的条数)。查询失败返回
	// 错误，调用方降级省略事实行，不中断生成。
	ContextFacts(ctx context.Context, userID, agentID string) (conversations, messages, memories int64, err error)
}

// SetFamiliaritySource 注入熟悉度事实窄接口（装配层调用）。
func (s *Service) SetFamiliaritySource(g FamiliaritySource) { s.familiarity = g }

// familiarityBudget 是熟悉度事实查询的时长预算：超时与失败都只省略事实行，
// 绝不拖慢或中断生成（与记忆召回的整体预算同一思路）。
const familiarityBudget = 800 * time.Millisecond

// familiarityFactLine 组装上下文的熟悉度事实行。窄接口未接线、无头运行
// （自动化、子 agent 任务、任务汇报——这行没有用处，还占无头总时长）或
// 查询失败都返回空串——这一行是锦上添花，任何异常都不该影响回答。
// 会话级（与智能体级取与）记忆开关关闭时本轮没有记忆注入，「记得 N 条」
// 不成立，只保留会话与消息两个数字，避免模型被问「你记得我什么」时照着
// 一个召回不到的数字编造。
func (s *Service) familiarityFactLine(ctx context.Context, p genParams) string {
	if s.familiarity == nil || p.agent == nil || p.headless {
		return ""
	}
	fctx, cancel := context.WithTimeout(ctx, familiarityBudget)
	defer cancel()
	conv, msgs, mems, err := s.familiarity.ContextFacts(fctx, p.userID, p.agent.ID)
	if err != nil {
		s.log.Warn().Err(err).
			Str("conversation_id", p.conversationID).
			Str("agent_id", p.agent.ID).
			Msg("熟悉度事实查询失败，本次回答不附熟悉度事实")
		return ""
	}
	line := fmt.Sprintf("你与该用户已交流 %d 次会话、%d 条消息", conv, msgs)
	if p.memoryEnabled {
		line += fmt.Sprintf("，记得 %d 条关于用户的事", mems)
	}
	return line
}

// 编译期断言：Repo 实现交流量统计的仓储能力。
var _ usageStatsStore = (*Repo)(nil)
