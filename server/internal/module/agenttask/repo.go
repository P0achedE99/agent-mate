// repo.go 是 agent_tasks / agent_task_steps 表的数据访问层（GORM），仅供
// 本模块使用。跨模块一律经 service 接口协作，表间不建外键（仓库规约）。
package agenttask

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	Create(ctx context.Context, t *AgentTask) error
	// GetByID 取当前用户的指定任务；不存在返回 (nil, nil)——访问别人的
	// 任务与不存在的同样返回 nil，由上层归一成 404。
	GetByID(ctx context.Context, userID, id string) (*AgentTask, error)
	// List 分页返回当前用户的任务（创建时间倒序）；status 与 conversationID
	// 非空时作为过滤条件。
	List(ctx context.Context, userID, status, conversationID string, offset, limit int) ([]AgentTask, int64, error)
	// Delete 删除单条任务（入队失败回滚用，返回是否删除了行）。
	Delete(ctx context.Context, id string) (bool, error)
	// CountActiveByUser 统计某用户 queued + running 的任务数（并发上限）。
	CountActiveByUser(ctx context.Context, userID string) (int64, error)
	// CountCreatedSince 统计某用户自 since 起新建的任务数（每日上限）。
	CountCreatedSince(ctx context.Context, userID string, since time.Time) (int64, error)
	// ListSteps 返回某任务的步骤分页列表（序号升序），附总数。
	ListSteps(ctx context.Context, taskID string, offset, limit int) ([]TaskStep, int64, error)
	// InsertStep 插入一条步骤（(task_id, seq) 唯一；收尾总览只在结果写回
	// 成功后写一次，冲突即说明已写过，返回 false）。
	InsertStep(ctx context.Context, s *TaskStep) (bool, error)

	// ---- 以下为 Worker 侧（消费者与周期任务）使用的数据访问 ----

	// ClaimTask 原子认领：仅当任务仍是 queued 且该用户 running 数低于上限
	// 时置为 running 并写 started_at（事务级 advisory lock 把同一用户的
	// 认领串行化；重复投递只有一方成功），返回是否认领成功。
	ClaimTask(ctx context.Context, id, userID string, startedAt time.Time, maxRunning int) (bool, error)
	// FinishTask 写回执行结果（状态、结果、错误、用量、费用、汇报状态与
	// 结束时间），仅当任务仍处于 running 时生效（幂等：僵尸清理或取消已
	// 收口的不再覆盖），返回是否写回了行——0 行说明迟到写回，调用方不得
	// 再写步骤总览。
	FinishTask(ctx context.Context, id string, t *AgentTask) (bool, error)
	// PauseQueuedTask 暂停排队中的任务：仅当仍是 queued 时置为 paused 并写
	// 暂停原因，返回是否写回了行（0 行 = 已不在 queued，上层归一 409）。
	// 运行中的任务本阶段不支持暂停，service 层先按状态拒绝，不落到这里。
	PauseQueuedTask(ctx context.Context, userID, id, reason string) (bool, error)
	// AppendGuidance 追加一条用户指示（多条用换行分隔）。
	AppendGuidance(ctx context.Context, userID, id, line string) error
	// ResumeTask 恢复暂停中的任务：仅当仍是 paused 时置回 queued 并清除
	// 暂停标记，返回是否写回了行。
	ResumeTask(ctx context.Context, userID, id string) (bool, error)
	// CancelTask 取消任务：仅当还在 queued / running / paused 时置为
	// cancelled 并写结束时间与原因，返回是否写回了行（0 行 = 已终态，
	// 上层归一 409）。
	CancelTask(ctx context.Context, userID, id, message string, finishedAt time.Time) (bool, error)
	// ListRequeueCandidates 取补投候选：queued 且「上次入队时间（缺省取
	// 创建时间）」早于 olderThan 的任务（粗筛；退避的精确判定在服务层）。
	ListRequeueCandidates(ctx context.Context, olderThan time.Time, limit int) ([]AgentTask, error)
	// MarkEnqueued 记录一次成功入队：写 last_enqueued_at（补投节流的锚点）。
	MarkEnqueued(ctx context.Context, id string, enqueuedAt time.Time) error
	// ListRunningOlderThan 取开始执行过早仍为 running 的任务（僵尸候选）。
	ListRunningOlderThan(ctx context.Context, olderThan time.Time, limit int) ([]AgentTask, error)
	// RequeueInterrupted 把因服务重启被中断的任务（running、运行因 ctx 取消
	// 而中断）放回 queued 并把 interrupted_count 加一；累计达到上限时置为
	// failed 并写原因（不再无限重试）。仅当仍是 running 时生效，返回本次
	// 是放回排队（true）还是落了失败终态（false）。
	RequeueInterrupted(ctx context.Context, id, failMessage string, now time.Time) (bool, error)
	// ReapTask 僵尸清理的单条落终态：仅当仍是 running 时标为 failed 并写
	// error_message 与结束时间（执行方若还活着、事后写回会被条件挡住），
	// 返回是否由本调用清理。
	ReapTask(ctx context.Context, id, message string, finishedAt time.Time) (bool, error)

	// ---- 以下为第二棒（实时进度 / 保护上限 / 运行中暂停 / 敏感确认） ----

	// UpsertStep 按 (task_id, seq) 幂等写入一条实时步骤：已存在则更新
	// （同一步骤先 running 后终态，后写覆盖先写），返回是否写入了行。
	UpsertStep(ctx context.Context, s *TaskStep) (bool, error)
	// CountSteps 统计某任务已落库的步骤数（续跑的步骤序号偏移）。
	CountSteps(ctx context.Context, taskID string) (int64, error)
	// SetResumeConversation 首次认领后回填断点续跑的无头会话 ID（幂等）。
	SetResumeConversation(ctx context.Context, id, conversationID string, now time.Time) error
	// RequestPause 运行中请求暂停：仅当仍是 running 时置标记与原因，状态
	// 保持 running（执行侧在最近一轮结束收尾成 paused），返回是否置了标记。
	RequestPause(ctx context.Context, userID, id, reason string) (bool, error)
	// PauseRunningTask 把运行中的任务收尾成 paused（执行侧轮间判定：用户
	// 暂停 / 敏感确认 / 费用超限共用），返回是否收口成功（0 行 = 已被
	// 取消或已暂停）。paused 不是终态，不写结束时间。
	PauseRunningTask(ctx context.Context, id, reason string, now time.Time) (bool, error)
	// StorePendingConfirm 记录待确认的敏感调用（覆盖写：一个任务同时只有
	// 一个在等的确认）。
	StorePendingConfirm(ctx context.Context, id string, pc PendingConfirm, now time.Time) error
	// ClearPendingConfirm 清除待确认记录（批准 / 驳回 / 超时后）。
	ClearPendingConfirm(ctx context.Context, id string) error
	// FindByPendingConfirm 按无头会话 + call_id 找等待确认的任务（确认
	// 回答后的续跑入口）；不存在返回 (nil, nil)。
	FindByPendingConfirm(ctx context.Context, conversationID, callID string) (*AgentTask, error)
	// ListConfirmExpired 取敏感确认已超时仍未回答的任务（周期兜底按拒绝
	// 续跑）。
	ListConfirmExpired(ctx context.Context, olderThan time.Time, limit int) ([]AgentTask, error)
	// RelaxConstraints 放宽任务的约束（恢复接口）：给出了的键覆盖
	// constraints jsonb 里的对应键，没给的键保持不变。
	RelaxConstraints(ctx context.Context, id string, maxRounds *int, costLimit *int64) error
	// SettleRunStats 回填一次运行的统计（用量、累计轮数、费用）：状态推进
	// 被暂停 / 确认 / 取消挡住时统计照常累计。
	SettleRunStats(ctx context.Context, id string, usage json.RawMessage, rounds int, cost *int64) error
	// PauseFinishRunning 把运行中的任务因保护上限收口成 paused：写暂停
	// 原因、说明与本次运行的统计，返回是否收口成功。
	PauseFinishRunning(ctx context.Context, id, reason, message string, usage json.RawMessage, rounds int, cost *int64, runtimeMs int64, now time.Time) (bool, error)
	// MarkReported 汇报发出后回填 report_status=reported 与汇报消息 ID。
	MarkReported(ctx context.Context, id, messageID string, now time.Time) error

	// ---- 第二轮审查修复新增 ----

	// ClaimConfirmDecision 对一次确认做带状态条件的原子切换（批准与超时
	// 兜底互斥）：批准把待确认项置为放行凭证，驳回 / 超时清除；返回是否
	// 由本调用赢得切换。
	ClaimConfirmDecision(ctx context.Context, id, callID string, approve bool) (bool, error)
	// MaxStepSeq 取某任务已落库步骤的最大序号（步骤偏移取它而不是行数）。
	MaxStepSeq(ctx context.Context, taskID string) (int, error)
	// ListReportPending 取待重投的终态汇报（汇报网关失败 / 收尾中断的
	// 周期兜底；投递幂等由对话侧幂等键保证）。
	ListReportPending(ctx context.Context, olderThan time.Time, limit int) ([]AgentTask, error)
	// AddRuntime 累计一段运行时长毫秒（跨恢复的时长上限依据）。
	AddRuntime(ctx context.Context, id string, ms int64) error
	// SavePartialResult 把暂停时已产出的内容写进结果（恢复从断点续跑，
	// 不重复花模型调用）。
	SavePartialResult(ctx context.Context, id, result string) error
	// ConsumeApprovedCall 原子领取已批准的放行凭证：仅当待确认项仍是
	// approved=true 时清除它并按 RETURNING 带回原内容（先领取再执行，
	// 至多执行一次的关键一步）；没有可领取的凭证返回 (nil, false, nil)。
	ConsumeApprovedCall(ctx context.Context, id string) (*PendingConfirm, bool, error)
	// BumpReportAttempts 汇报重投前把尝试次数加一（退避与上限的依据）。
	BumpReportAttempts(ctx context.Context, id string) error
	// MarkReportFailed 汇报重试超限后落终态（仅 pending → failed）。
	MarkReportFailed(ctx context.Context, id string) error
	// DeleteTaskWithSteps 删除一条**终态**任务及其全部步骤（同事务；用户
	// 对话记录不动）。条件更新只匹配终态：非终态 0 行由上层归一 409，
	// 不存在或不属于本人也是 0 行（上层按 404 预检）。返回是否删除。
	DeleteTaskWithSteps(ctx context.Context, userID, id string) (bool, error)
}

// Repo 是 agent_tasks / agent_task_steps 表的数据访问层。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// 编译期保证 Repo 实现 store 接口。
var _ store = (*Repo)(nil)

// Create 插入一条任务（ID 由应用层生成）。
func (r *Repo) Create(ctx context.Context, t *AgentTask) error {
	if t.ID == "" {
		t.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(t).Error
}

// GetByID 取当前用户的指定任务；不存在返回 (nil, nil)。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*AgentTask, error) {
	var t AgentTask
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&t).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &t, nil
}

// List 按创建时间倒序分页返回当前用户的任务，附总数；status 与
// conversationID 非空时作为过滤条件。
func (r *Repo) List(ctx context.Context, userID, status, conversationID string, offset, limit int) ([]AgentTask, int64, error) {
	query := r.db.WithContext(ctx).Model(&AgentTask{}).Where("user_id = ?", userID)
	if status != "" {
		query = query.Where("status = ?", status)
	}
	if conversationID != "" {
		query = query.Where("conversation_id = ?", conversationID)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []AgentTask
	err := query.
		Order("created_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// Delete 删除单条任务（入队失败时回滚刚建的 queued 任务，避免留下永远
// 没人消费的孤儿记录）。
func (r *Repo) Delete(ctx context.Context, id string) (bool, error) {
	res := r.db.WithContext(ctx).Where("id = ?", id).Delete(&AgentTask{})
	return res.RowsAffected > 0, res.Error
}

// CountActiveByUser 统计某用户 queued + running 的任务数（并发上限口径：
// 排队与执行都占用户的名额）。
func (r *Repo) CountActiveByUser(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("user_id = ? AND status IN ?", userID, []string{TaskStatusQueued, TaskStatusRunning}).
		Count(&n).Error
	return n, err
}

// CountCreatedSince 统计某用户自 since 起新建的任务数（每日上限，按
// UTC+8 自然日计，since 由调用方折算）。
func (r *Repo) CountCreatedSince(ctx context.Context, userID string, since time.Time) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("user_id = ? AND created_at >= ?", userID, since).
		Count(&n).Error
	return n, err
}

// ListSteps 返回某任务的步骤分页列表（序号升序），附总数。
func (r *Repo) ListSteps(ctx context.Context, taskID string, offset, limit int) ([]TaskStep, int64, error) {
	query := r.db.WithContext(ctx).Model(&TaskStep{}).Where("task_id = ?", taskID)
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []TaskStep
	err := query.
		Order("seq ASC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// InsertStep 插入一条步骤。(task_id, seq) 有唯一索引：收尾总览只在结果
// 写回成功后执行一次，冲突即说明已写过——ON CONFLICT DO NOTHING 让重复
// 路径以 0 行收场，按幂等返回 false。
func (r *Repo) InsertStep(ctx context.Context, s *TaskStep) (bool, error) {
	if s.ID == "" {
		s.ID = idgen.NewID()
	}
	res := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{DoNothing: true}).
		Create(s)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// ClaimTask 原子认领任务（与自动化 ClaimRun 同一手法）：事务级 advisory
// lock 把同一用户的认领串行化（预检与认领之间没有越限窗口），条件更新只
// 在仍是 queued 且该用户 running 数低于上限时生效——重复投递的两份消息
// 只有一份拿到 RowsAffected>0。
func (r *Repo) ClaimTask(ctx context.Context, id, userID string, startedAt time.Time, maxRunning int) (bool, error) {
	claimed := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// hashtext 把用户 ID 折叠成 int4 作锁键：只要求同一用户映射到同一把锁
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, userID).Error; err != nil {
			return err
		}
		res := tx.Model(&AgentTask{}).
			Where("id = ? AND status = ?", id, TaskStatusQueued).
			Where("(SELECT count(*) FROM agent_tasks WHERE user_id = ? AND status = ?) < ?",
				userID, TaskStatusRunning, maxRunning).
			// started_at 每次认领都按本轮起点重置：跨恢复的累计时长在
			// runtime_ms 里，时长上限按剩余量判定
			Updates(map[string]any{
				"status":     TaskStatusRunning,
				"started_at": startedAt,
			})
		if res.Error != nil {
			return res.Error
		}
		claimed = res.RowsAffected > 0
		return nil
	})
	return claimed, err
}

// FinishTask 写回执行结果：status / result / error_message / usage /
// cost_amount / conversation_id（无头运行会话的回填留待后续里程碑，本阶段
// 不动）/ report_status / finished_at / updated_at。条件 status='running'：
// 僵尸清理已标 failed、用户已取消的迟到写回不覆盖终态。
func (r *Repo) FinishTask(ctx context.Context, id string, t *AgentTask) (bool, error) {
	updates := map[string]any{
		"status":        t.Status,
		"result":        t.Result,
		"error_message": t.ErrorMessage,
		"report_status": t.ReportStatus,
		"finished_at":   t.FinishedAt,
		"updated_at":    time.Now().UTC(),
	}
	// 统计全部累加：轮数与费用按增量加（失败路径不带统计就不动原值，
	// 不清零）；usage 是结果快照，只在有新快照时覆盖为最新非空值
	if t.RoundsUsed > 0 {
		updates["rounds_used"] = gorm.Expr("rounds_used + ?", t.RoundsUsed)
	}
	if t.CostAmount != nil {
		updates["cost_amount"] = gorm.Expr("COALESCE(cost_amount, 0) + ?", *t.CostAmount)
	}
	if len(t.Usage) > 0 {
		updates["usage"] = t.Usage
	}
	if t.RuntimeMs > 0 {
		updates["runtime_ms"] = gorm.Expr("runtime_ms + ?", t.RuntimeMs)
	}
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND status = ?", id, TaskStatusRunning).
		Updates(updates)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// PauseQueuedTask 暂停排队中的任务：直接把状态置为 paused 并写暂停原因
// （消费侧认领前看到 paused 不执行；恢复接口把它置回 queued 并补投）。
// 条件更新只在仍是 queued 时生效：运行中的任务不经过这里（service 层按
// 状态先拒绝），重复暂停与终态任务天然 0 行归一 409。
func (r *Repo) PauseQueuedTask(ctx context.Context, userID, id, reason string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND user_id = ? AND status = ?", id, userID, TaskStatusQueued).
		Updates(map[string]any{
			"status":       TaskStatusPaused,
			"pause_reason": reason,
			"updated_at":   time.Now().UTC(),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// AppendGuidance 追加一条用户指示：多条用换行分隔（列级更新，不整行回写）。
func (r *Repo) AppendGuidance(ctx context.Context, userID, id, line string) error {
	return r.db.WithContext(ctx).Exec(
		`UPDATE agent_tasks SET
		     user_guidance = CASE
		         WHEN user_guidance IS NULL OR user_guidance = '' THEN ?
		         ELSE user_guidance || ? || ? END,
		     updated_at = ?
		 WHERE id = ? AND user_id = ?`,
		line, guidanceSep, line, time.Now().UTC(), id, userID,
	).Error
}

// ResumeTask 恢复暂停中的任务：置回 queued 并清除暂停标记。恢复后的消息
// 由 service 层补发（发布失败也不回滚：滞留 queued 由周期任务补投）。
func (r *Repo) ResumeTask(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND user_id = ? AND status = ?", id, userID, TaskStatusPaused).
		Updates(map[string]any{
			"status":          TaskStatusQueued,
			"pause_reason":    nil,
			"pause_requested": false,
			"updated_at":      time.Now().UTC(),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// CancelTask 取消任务：queued / running / paused 都可取消，置为 cancelled
// 并写结束时间与原因。运行中的任务由执行侧稍后写回结果——条件更新
// （status='running'）会挡住那份迟到写回，取消终态不被覆盖。
func (r *Repo) CancelTask(ctx context.Context, userID, id, message string, finishedAt time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND user_id = ? AND status IN ?",
			id, userID, []string{TaskStatusQueued, TaskStatusRunning, TaskStatusPaused}).
		Updates(map[string]any{
			"status":        TaskStatusCancelled,
			"error_message": message,
			"finished_at":   finishedAt,
			"updated_at":    time.Now().UTC(),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// ListRequeueCandidates 取补投候选：queued 且「上次入队时间（缺省取创建
// 时间，迁移 000050 的 last_enqueued_at）」早于 olderThan 的任务，创建时间
// 升序。这里只做粗筛（两次补投的最小间隔），逐任务的退避在服务层判定。
func (r *Repo) ListRequeueCandidates(ctx context.Context, olderThan time.Time, limit int) ([]AgentTask, error) {
	var out []AgentTask
	err := r.db.WithContext(ctx).
		Where("status = ? AND COALESCE(last_enqueued_at, created_at) < ?", TaskStatusQueued, olderThan).
		Order("created_at ASC, id ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// MarkEnqueued 记录一次成功入队：写 last_enqueued_at 作为补投节流的锚点。
// 发布成功后才调用；写失败只影响下一次补投的间隔判定（按创建时间兜底），
// 由调用方记日志。
func (r *Repo) MarkEnqueued(ctx context.Context, id string, enqueuedAt time.Time) error {
	return r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ?", id).
		UpdateColumn("last_enqueued_at", enqueuedAt.UTC()).Error
}

// RequeueInterrupted 把被中断的任务放回 queued 并把 interrupted_count 加一；
// 累计达到 requeueInterruptLimit（3 次）时置为 failed 并写原因。条件更新
// 只在仍是 running 时生效：僵尸清理或用户取消已收口的不覆盖。finished_at
// 只在落失败终态时写（queued 是未结束状态）。
func (r *Repo) RequeueInterrupted(ctx context.Context, id, failMessage string, now time.Time) (bool, error) {
	var requeued bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 先条件地占用这一行（running → 中间态锁进事务），读中断计数再分支
		res := tx.Model(&AgentTask{}).
			Where("id = ? AND status = ?", id, TaskStatusRunning).
			UpdateColumn("interrupted_count", gorm.Expr("interrupted_count + 1"))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			requeued = false
			return nil // 已被僵尸清理或取消收口：迟到中断不覆盖终态
		}
		var cur AgentTask
		if err := tx.Where("id = ?", id).First(&cur).Error; err != nil {
			return err
		}
		updatedAt := now.UTC()
		if cur.InterruptedCount >= interruptFailAfter {
			res = tx.Model(&AgentTask{}).
				Where("id = ?", id).
				Updates(map[string]any{
					"status":        TaskStatusFailed,
					"error_message": failMessage,
					"finished_at":   updatedAt,
					"updated_at":    updatedAt,
				})
			requeued = false
		} else {
			// 放回排队：清 started_at（回到排队语义），本轮已运行的时长
			// 累加进 runtime_ms（中断不算白跑——时长上限按累计判）
			runtime := int64(0)
			if cur.StartedAt != nil {
				runtime = now.Sub(*cur.StartedAt).Milliseconds()
				if runtime < 0 {
					runtime = 0
				}
			}
			updates := map[string]any{
				"status":     TaskStatusQueued,
				"started_at": nil,
				"updated_at": updatedAt,
			}
			if runtime > 0 {
				updates["runtime_ms"] = gorm.Expr("runtime_ms + ?", runtime)
			}
			res = tx.Model(&AgentTask{}).
				Where("id = ?", id).
				Updates(updates)
			requeued = true
		}
		return res.Error
	})
	return requeued, err
}

// ListRunningOlderThan 取开始执行过早仍为 running 的任务（僵尸候选）。
func (r *Repo) ListRunningOlderThan(ctx context.Context, olderThan time.Time, limit int) ([]AgentTask, error) {
	var out []AgentTask
	err := r.db.WithContext(ctx).
		Where("status = ? AND started_at IS NOT NULL AND started_at < ?", TaskStatusRunning, olderThan).
		Order("started_at ASC, id ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// ReapTask 僵尸清理的单条落终态：条件更新只在仍是 running 时生效。
func (r *Repo) ReapTask(ctx context.Context, id, message string, finishedAt time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND status = ?", id, TaskStatusRunning).
		Updates(map[string]any{
			"status":        TaskStatusFailed,
			"error_message": message,
			"finished_at":   finishedAt,
			"updated_at":    time.Now().UTC(),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// UpsertStep 按 (task_id, seq) 幂等写入实时步骤：冲突时更新内容与终态
// （同一步骤先 running 后 done/failed，后写覆盖先写），返回是否写入了行
// （插入与更新都算写入了——消费侧不区分两者，只关心有没有落库）。
func (r *Repo) UpsertStep(ctx context.Context, s *TaskStep) (bool, error) {
	if s.ID == "" {
		s.ID = idgen.NewID()
	}
	res := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "task_id"}, {Name: "seq"}},
			DoUpdates: clause.AssignmentColumns([]string{"title", "input_summary", "output_summary", "status", "duration_ms"}),
		}).
		Create(s)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// CountSteps 统计某任务已落库的步骤数。
func (r *Repo) CountSteps(ctx context.Context, taskID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&TaskStep{}).Where("task_id = ?", taskID).Count(&n).Error
	return n, err
}

// SetResumeConversation 回填断点续跑的无头会话 ID（幂等，重复回填无害）。
func (r *Repo) SetResumeConversation(ctx context.Context, id, conversationID string, now time.Time) error {
	return r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ?", id).
		Updates(map[string]any{"resume_conversation_id": conversationID, "updated_at": now.UTC()}).Error
}

// RequestPause 运行中请求暂停：仅当仍是 running 时置标记与原因（状态保持
// running，执行侧轮间收口），重复请求幂等生效。
func (r *Repo) RequestPause(ctx context.Context, userID, id, reason string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND user_id = ? AND status = ?", id, userID, TaskStatusRunning).
		Updates(map[string]any{
			"pause_requested": true,
			"pause_reason":    reason,
			"updated_at":      time.Now().UTC(),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// PauseRunningTask 把运行中的任务收尾成 paused：执行侧轮间判定的三个来源
// （用户暂停 / 敏感确认 / 费用超限）共用；条件 status=running，取消与僵尸
// 清理已收口的不覆盖。paused 不是终态，不写结束时间。
func (r *Repo) PauseRunningTask(ctx context.Context, id, reason string, now time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND status = ?", id, TaskStatusRunning).
		Updates(map[string]any{
			"status":          TaskStatusPaused,
			"pause_reason":    reason,
			"pause_requested": false,
			"updated_at":      now.UTC(),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// StorePendingConfirm 记录待确认的敏感调用（覆盖写：一个任务同时只有一个
// 在等的确认）。
func (r *Repo) StorePendingConfirm(ctx context.Context, id string, pc PendingConfirm, now time.Time) error {
	b, err := json.Marshal(pc)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ?", id).
		Updates(map[string]any{"pending_confirm": JSONRaw(b), "updated_at": now.UTC()}).Error
}

// ClearPendingConfirm 清除待确认记录（批准 / 驳回 / 超时后）。
func (r *Repo) ClearPendingConfirm(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ?", id).
		Updates(map[string]any{"pending_confirm": nil, "updated_at": time.Now().UTC()}).Error
}

// FindByPendingConfirm 按无头会话 + call_id 找等待确认的任务（确认回答后
// 的续跑入口）；不存在返回 (nil, nil)。
func (r *Repo) FindByPendingConfirm(ctx context.Context, conversationID, callID string) (*AgentTask, error) {
	var t AgentTask
	err := r.db.WithContext(ctx).
		Where("status = ? AND pause_reason = ? AND pending_confirm->>'conversation_id' = ? AND pending_confirm->>'call_id' = ?",
			TaskStatusPaused, PauseReasonConfirm, conversationID, callID).
		First(&t).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &t, nil
}

// ListConfirmExpired 取敏感确认超时的任务：pause_reason=confirm 且
// requested_at 早于 olderThan（周期兜底按拒绝续跑）。
func (r *Repo) ListConfirmExpired(ctx context.Context, olderThan time.Time, limit int) ([]AgentTask, error) {
	var out []AgentTask
	err := r.db.WithContext(ctx).
		Where("status = ? AND pause_reason = ? AND pending_confirm IS NOT NULL AND (pending_confirm->>'requested_at')::timestamptz < ?",
			TaskStatusPaused, PauseReasonConfirm, olderThan).
		Order("updated_at ASC, id ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// RelaxConstraints 放宽任务约束：constraints 整列为 NULL 时只写给出的键，
// 已有对象时只覆盖给出的键、其余保持不变（恢复接口的「放宽」语义）。
func (r *Repo) RelaxConstraints(ctx context.Context, id string, maxRounds *int, costLimit *int64) error {
	cons := Constraints{MaxRounds: maxRounds, CostLimit: costLimit}
	b, err := json.Marshal(cons)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Exec(
		`UPDATE agent_tasks SET constraints = COALESCE(constraints, '{}'::jsonb) || ?::jsonb,
		     updated_at = ? WHERE id = ?`,
		string(b), time.Now().UTC(), id,
	).Error
}

// SettleRunStats 回填一次运行的统计（用量、累计轮数、费用）：状态推进被
// 暂停 / 确认 / 取消挡住时统计照常累计，不改动状态。
func (r *Repo) SettleRunStats(ctx context.Context, id string, usage json.RawMessage, rounds int, cost *int64) error {
	updates := map[string]any{"updated_at": time.Now().UTC()}
	if len(usage) > 0 {
		updates["usage"] = JSONRaw(usage)
	}
	// 全部累加（与 FinishTask 同口径）：费用按增量加（已对账累计），失败
	// 路径不带统计就不动原值，不清零
	if cost != nil && *cost != 0 {
		updates["cost_amount"] = gorm.Expr("COALESCE(cost_amount, 0) + ?", *cost)
	}
	if rounds > 0 {
		updates["rounds_used"] = gorm.Expr("rounds_used + ?", rounds)
	}
	return r.db.WithContext(ctx).Model(&AgentTask{}).Where("id = ?", id).Updates(updates).Error
}

// PauseFinishRunning 因保护上限收口成 paused(limit)：写原因、说明与统计，
// 不写结束时间（paused 不是终态，恢复后继续）。条件 status=running。
func (r *Repo) PauseFinishRunning(ctx context.Context, id, reason, message string, usage json.RawMessage, rounds int, cost *int64, runtimeMs int64, now time.Time) (bool, error) {
	updates := map[string]any{
		"status":          TaskStatusPaused,
		"pause_reason":    reason,
		"pause_requested": false,
		"error_message":   message,
		"updated_at":      now.UTC(),
	}
	if len(usage) > 0 {
		updates["usage"] = JSONRaw(usage)
	}
	if cost != nil && *cost != 0 {
		updates["cost_amount"] = gorm.Expr("COALESCE(cost_amount, 0) + ?", *cost)
	}
	if rounds > 0 {
		updates["rounds_used"] = gorm.Expr("rounds_used + ?", rounds)
	}
	if runtimeMs > 0 {
		updates["runtime_ms"] = gorm.Expr("runtime_ms + ?", runtimeMs)
	}
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND status = ?", id, TaskStatusRunning).
		Updates(updates)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// MarkReported 汇报发出后回填汇报状态与消息 ID（仅 pending → reported，
// 重复投递不会二次改写）。
func (r *Repo) MarkReported(ctx context.Context, id, messageID string, now time.Time) error {
	return r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND report_status = ?", id, ReportStatusPending).
		Updates(map[string]any{
			"report_status":     ReportStatusReported,
			"report_message_id": messageID,
			"updated_at":        now.UTC(),
		}).Error
}

// ClaimConfirmDecision 对一次确认做带状态条件的原子切换（批准与超时兜底
// 互斥的关键一步）：仅当任务仍是 paused+confirm 且待确认项还是同一个
// call_id 时生效——批准把待确认项置为放行凭证（保留工具名与参数摘要，
// approved=true），驳回 / 超时清除待确认项；已批准过的重复切换 0 行。
// 返回是否由本调用赢得切换（赢的一方才继续追加指示与恢复，输的一方
// 什么都不写）。
func (r *Repo) ClaimConfirmDecision(ctx context.Context, id, callID string, approve bool) (bool, error) {
	res := r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND status = ? AND pause_reason = ? AND pending_confirm->>'call_id' = ?",
			id, TaskStatusPaused, PauseReasonConfirm, callID)
	if approve {
		res = res.Where("(pending_confirm->>'approved') IS NULL OR (pending_confirm->>'approved') = 'false'").
			Update("pending_confirm", gorm.Expr(
				`jsonb_set(pending_confirm, '{approved}', 'true'::jsonb)`))
	} else {
		res = res.UpdateColumn("pending_confirm", nil)
	}
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// MaxStepSeq 取某任务已落库步骤的最大序号（续跑的步骤偏移取它而不是
// 行数：序号可能不连续——总览兜底用 seq=1，而实时步骤从更大序号开始）。
func (r *Repo) MaxStepSeq(ctx context.Context, taskID string) (int, error) {
	var max *int
	err := r.db.WithContext(ctx).Model(&TaskStep{}).
		Where("task_id = ?", taskID).
		Select("MAX(seq)").Scan(&max).Error
	if err != nil {
		return 0, err
	}
	if max == nil {
		return 0, nil
	}
	return *max, nil
}

// ListReportPending 取待重投的终态汇报：已完成 / 失败 / 超时且
// report_status=pending、结束时间早于 olderThan（汇报网关调用失败或
// 进程收尾中断的兜底；投递幂等由对话侧的幂等键保证）。
func (r *Repo) ListReportPending(ctx context.Context, olderThan time.Time, limit int) ([]AgentTask, error) {
	var out []AgentTask
	err := r.db.WithContext(ctx).
		Where("status IN ? AND report_status = ? AND conversation_id IS NOT NULL AND finished_at IS NOT NULL AND finished_at < ?",
			[]string{TaskStatusCompleted, TaskStatusFailed, TaskStatusTimeout}, ReportStatusPending, olderThan).
		Order("finished_at ASC, id ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// AddRuntime 累计一段运行时长（毫秒，收口 / 中断重排按本轮实际耗时累加）。
func (r *Repo) AddRuntime(ctx context.Context, id string, ms int64) error {
	if ms <= 0 {
		return nil
	}
	return r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ?", id).
		UpdateColumn("runtime_ms", gorm.Expr("runtime_ms + ?", ms)).Error
}

// SavePartialResult 把暂停时已产出的内容写进结果列（部分结果，终态写回
// 若晚到会被条件更新挡住；暂停收口不写终态，这里的结果就是最新进度）。
func (r *Repo) SavePartialResult(ctx context.Context, id, result string) error {
	return r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ?", id).
		UpdateColumn("result", strPtr(result)).Error
}

// strPtr 是 repo 内的字符串指针小工具（非空给指针，空给 nil）。
func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ConsumeApprovedCall 原子领取已批准的放行凭证（P1-A 的「先领取并清除 →
// 再执行」）：CTE 先 FOR UPDATE 锁定并取出「更新前」的 pending_confirm，
// 外层 UPDATE 清除它，RETURNING 引用 CTE 的旧值——清除与读取在同一条
// 原子语句里完成、至多领取一次，且拿到的一定是带原参数的凭证本体
// （PG 的 RETURNING 返回更新后的行；直接 RETURNING 被清的列恒为 NULL，
// 这正是联调暴露的缺陷）。
func (r *Repo) ConsumeApprovedCall(ctx context.Context, id string) (*PendingConfirm, bool, error) {
	var rows []struct {
		Pending json.RawMessage `gorm:"column:pending_confirm"`
	}
	err := r.db.WithContext(ctx).Raw(
		`WITH old AS (
		     SELECT pending_confirm FROM agent_tasks
		     WHERE id = ? AND pending_confirm->>'approved' = 'true'
		     FOR UPDATE
		 )
		 UPDATE agent_tasks t SET pending_confirm = NULL, updated_at = ?
		 FROM old
		 WHERE t.id = ?
		 RETURNING old.pending_confirm AS pending_confirm`,
		id, time.Now().UTC(), id).Scan(&rows).Error
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	var pc PendingConfirm
	if err := json.Unmarshal(rows[0].Pending, &pc); err != nil {
		return nil, false, err
	}
	return &pc, true, nil
}

// BumpReportAttempts 汇报重投前把尝试次数加一。
func (r *Repo) BumpReportAttempts(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ?", id).
		UpdateColumn("report_attempts", gorm.Expr("report_attempts + 1")).Error
}

// MarkReportFailed 汇报重试超限后落终态（仅 pending → failed，已 reported
// 的不覆盖）。
func (r *Repo) MarkReportFailed(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Model(&AgentTask{}).
		Where("id = ? AND report_status = ?", id, ReportStatusPending).
		UpdateColumn("report_status", ReportStatusFailed).Error
}

// deleteTaskStatuses 是可删除的任务状态：终态 + failed 汇报终态同属
// 「不再推进」的任务（running / queued / paused 一律 409 提示先取消）。
var deleteTaskStatuses = []string{TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, TaskStatusTimeout}

// DeleteTaskWithSteps 删除一条终态任务及其全部步骤（同事务；条件更新只
// 匹配终态，非终态 / 不存在 / 别人的都 0 行，由上层归一 409 / 404）。
// 关联的会话与消息是用户的对话记录，不动。
func (r *Repo) DeleteTaskWithSteps(ctx context.Context, userID, id string) (bool, error) {
	deleted := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(
			`DELETE FROM agent_task_steps WHERE task_id = ?`,
			id,
		)
		if res.Error != nil {
			return res.Error
		}
		res = tx.Exec(
			`DELETE FROM agent_tasks
			 WHERE id = ? AND user_id = ? AND status IN ?`,
			id, userID, deleteTaskStatuses,
		)
		if res.Error != nil {
			return res.Error
		}
		deleted = res.RowsAffected > 0
		return nil
	})
	return deleted, err
}

// RecentFailureRows 跨全部用户取 since 之后失败的任务行（手写 SQL，仅供
// 本模块的 opsmonStore 使用）：算失败的状态是 failed 与 timeout——
// cancelled 是用户主动取消、paused 是挂起（可恢复）、queued/running 还在
// 途、completed 成功，都不进运行监控；timeout（超出时限被叫停）对管理员
// 而言同样是「没跑出来」的失败。结束时间为空的行用创建时间兜底（COALESCE），
// 过滤、排序与返回的 failed_at 用同一表达式，保证不漏行、口径一致；同刻
// 并列（如批量超时）时按 id（UUID v7，时间有序）决胜，每次轮询的返回顺序
// 才稳定。agent_tasks 没有 (status, finished_at) 复合索引：当前数据量小，
// 全表过滤足够，数据量大了再补索引（本次不加迁移）。
func (r *Repo) RecentFailureRows(ctx context.Context, since time.Time, limit int) ([]opsmonFailureRow, error) {
	var rows []opsmonFailureRow
	err := r.db.WithContext(ctx).Raw(`
		SELECT id, user_id,
		       COALESCE(error_message, '') AS error_message,
		       COALESCE(finished_at, created_at) AS failed_at
		FROM agent_tasks
		WHERE status IN ? AND COALESCE(finished_at, created_at) >= ?
		ORDER BY COALESCE(finished_at, created_at) DESC, id DESC
		LIMIT ?`, []string{TaskStatusFailed, TaskStatusTimeout}, since, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

var _ opsmonStore = (*Repo)(nil)
