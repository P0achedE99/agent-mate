package automation

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	Create(ctx context.Context, a *Automation) error
	GetByID(ctx context.Context, userID, id string) (*Automation, error)
	// GetByTokenHash 按触发令牌哈希查自动化（入站触发路径，跨用户唯一）。
	GetByTokenHash(ctx context.Context, tokenHash string) (*Automation, error)
	List(ctx context.Context, userID string, offset, limit int) ([]Automation, int64, error)
	// Save 只写用户可改的列（名称、描述、智能体、提示词、动作、结果落点）：
	// 调度器的 next_run_at、执行侧的 last_run_at 与轮换的 webhook_token_hash
	// 不在其中——读改写窗口里它们可能刚被并发更新，旧值写回会造成重复触发
	// 或轮换回退。开关（enabled）与触发器（trigger）也不在：两者都不经这条
	// 路径修改（开关走 Toggle 的列级更新、触发器走 SaveWithTrigger），旧值
	// 写回只会静默回退并发的开关/切换，触发器旧值还会与行上刚更新的 run_at
	// 组成违反 CHECK 约束的行。仅适用于触发器未被修改的更新。
	Save(ctx context.Context, a *Automation) error
	// SaveWithTrigger 触发器被修改时的更新：用户可改列与触发器联动的列
	// （trigger、run_at、next_run_at）在同一条 UPDATE 里写，tokenHashChanged
	// 为真时把切换导致的 webhook_token_hash 变化也写进同一条语句。000054
	// 的 CHECK 约束要求 once 与 run_at 同存同灭，分开写第一条 UPDATE 就撞
	// 约束。next_run_at / 令牌哈希在这里是用户改触发器直接推导出的新值，
	// 覆盖调度器并发的推进正是预期。
	SaveWithTrigger(ctx context.Context, a *Automation, tokenHashChanged bool) error
	// SetEnabled 列级更新开关：只动 enabled，不整行回写（开关不改触发器，
	// 读改写窗口里的旧 trigger 写回会与刚更新的 run_at 组成违反约束的行）。
	SetEnabled(ctx context.Context, userID, id string, enabled bool) error
	// DeleteCascade 删除自动化及其全部运行记录（同一事务），返回是否删除了行。
	DeleteCascade(ctx context.Context, userID, id string) (bool, error)
	ExistsName(ctx context.Context, userID, name string) (bool, error)
	// UpdateTokenHash 列级更新触发令牌哈希（轮换用；nil 表示清除）。
	UpdateTokenHash(ctx context.Context, userID, id string, tokenHash *string) error
	// UpdateNextRunAt 列级推进下次运行时间（重新启用与 Worker 调度器推进
	// 共用；next 为 nil 表示清除）。
	UpdateNextRunAt(ctx context.Context, id string, next *time.Time) error
	// UpdateDeliverTarget 列级更新「结果回到对话」的落点（对话里创建时
	// 记发起会话；带 user_id 条件，越权写不进）。
	UpdateDeliverTarget(ctx context.Context, userID, id string, conversationID *string, deliver bool) error
	// CountByUser 统计某用户的自动化总数（数量上限用）。
	CountByUser(ctx context.Context, userID string) (int64, error)
	// CountWebhookRuns 统计某自动化自 since 起的 webhook 触发运行数（限流
	// 的数据库兜底；原子计数不可用时退回这里）。
	CountWebhookRuns(ctx context.Context, automationID string, since time.Time) (int64, error)
	// CountWebhookRunsByUser 统计某用户自 since 起的 webhook 触发运行数
	// （每用户入站限流的数据库兜底）。
	CountWebhookRunsByUser(ctx context.Context, userID string, since time.Time) (int64, error)
	// CountManualRunsSince 统计某自动化自 since 起的手动运行数（手动限流）。
	CountManualRunsSince(ctx context.Context, automationID string, since time.Time) (int64, error)
	// CreateRun 插入一条运行记录。
	CreateRun(ctx context.Context, r *AutomationRun) error
	// CreateRunIfIdle 原子插入运行记录，仅当该自动化没有 queued/running 的
	// 在途运行时生效（手动运行的在途互斥；一条语句完成检查与插入，并发
	// 双击只建一条），返回是否插入了行。
	CreateRunIfIdle(ctx context.Context, r *AutomationRun) (bool, error)
	// DeleteRun 删除单条运行记录（入队失败回滚用，返回是否删除了行）。
	DeleteRun(ctx context.Context, id string) (bool, error)
	ListRuns(ctx context.Context, userID, automationID string, offset, limit int) ([]AutomationRun, int64, error)

	// ---- 以下为 Worker 侧（调度器与消费者）使用的数据访问 ----

	// ListDue 取到期的定时自动化（enabled 且 next_run_at <= now，上限 limit，
	// 按 next_run_at 升序）。webhook 触发器 next_run_at 为 NULL，天然排除。
	ListDue(ctx context.Context, now time.Time, limit int) ([]Automation, error)
	// AdvanceWithRun 在同一事务里推进 next_run_at 并建一条运行记录：推进是
	// 比较并交换（WHERE enabled 且 next_run_at 仍等于读到的旧值），0 行说明
	// 自动化已被删除/停用/改期——不建记录、调度器本轮跳过（返回 false）。
	// 只有 queued 记录刷新 last_run_at（契约口径：最近一次运行开始时间，
	// skipped 记录没运行过）。推进与建记录必须原子。
	AdvanceWithRun(ctx context.Context, a *Automation, run *AutomationRun, next *time.Time) (bool, error)
	// CountScheduledRunsSince 统计某用户自 since 起定时触发（schedule）且
	// 已执行（非 skipped）的运行数：每日自动运行上限按它计（手动与 webhook
	// 不计；skipped 是没执行的记录，不消耗当日额度）。
	CountScheduledRunsSince(ctx context.Context, userID string, since time.Time) (int64, error)
	// CountRunningRuns 统计某用户当前 running 状态的运行数（同时运行上限
	// 预检用；queued 不计——它们还没占执行资源，由补投机制稍后重试）。
	CountRunningRuns(ctx context.Context, userID string) (int64, error)
	// GetRun 按 ID 取运行记录；不存在返回 (nil, nil)。
	GetRun(ctx context.Context, id string) (*AutomationRun, error)
	// ClaimRun 原子认领：仅当记录仍是 queued 且该用户 running 数低于上限时
	// 置为 running 并写 started_at（事务级 advisory lock 把同一用户的认领
	// 串行化，上限复核与认领之间没有竞态窗口；重复投递只有一方成功），
	// 返回是否认领成功。
	ClaimRun(ctx context.Context, id, userID string, startedAt time.Time, maxRunning int) (bool, error)
	// FinishRun 写回运行结果（状态、输出、用量、会话、结束时间），仅当记录
	// 仍处于 running 时生效（幂等：僵尸清理已标 failed 的不再覆盖），返回
	// 是否写回了行——0 行说明迟到写回，调用方不得再执行动作与发事件。
	FinishRun(ctx context.Context, id string, run *AutomationRun) (bool, error)
	// SaveActionResults 写回动作结果数组（动作在结果写回之后执行），仅当
	// 记录已到终态且尚未写过 action_results 时生效（幂等）。
	SaveActionResults(ctx context.Context, id string, results ActionResults) error
	// ListQueuedRunsOlderThan 取创建早于 olderThan 的 queued 运行（上限
	// limit，创建时间升序）：补投机制据此给可能丢掉的消息重新入队。
	ListQueuedRunsOlderThan(ctx context.Context, olderThan time.Time, limit int) ([]AutomationRun, error)
	// ListRunningRunsOlderThan 取开始执行早于 olderThan 的 running 运行
	// （上限 limit）：僵尸清理据此把 Worker 崩溃留下的记录标为失败。
	ListRunningRunsOlderThan(ctx context.Context, olderThan time.Time, limit int) ([]AutomationRun, error)
	// ReapRun 僵尸清理的单条落终态：仅当仍是 running 时标为 failed 并写
	// error_message 与结束时间（执行方若还活着、事后写回会被这里的条件挡住），
	// 返回是否由本调用清理。
	ReapRun(ctx context.Context, id string, message string, finishedAt time.Time) (bool, error)
	// TrimRuns 只保留某自动化最近 keep 条运行记录（按创建时间倒序），返回
	// 被删的行（带会话 ID，供调用方把无头会话一并删掉）。
	TrimRuns(ctx context.Context, automationID string, keep int) ([]AutomationRun, error)
}

// Repo 是 automations / automation_runs 表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// Create 插入一条自动化（ID 由应用层生成）。预查 ExistsName 之后仍可能
// 并发撞唯一索引（user_id+name），归一成与预查同样的业务错误，并发重名
// 创建得到 13801 而不是 500。
func (r *Repo) Create(ctx context.Context, a *Automation) error {
	if a.ID == "" {
		a.ID = idgen.NewID()
	}
	err := r.db.WithContext(ctx).Create(a).Error
	if isUniqueViolation(err) {
		return errNameConflict
	}
	return normalizeTriggerConstraint(err)
}

// isUniqueViolation 判断数据库错误是否为唯一约束冲突（SQLSTATE 23505）。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// isCheckViolation 判断数据库错误是否为 CHECK 约束冲突（SQLSTATE 23514）。
func isCheckViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514"
}

// normalizedError 是仓储归一出的业务错误副本：normalizeTriggerConstraint
// 经 WithUserMsg/WithDetail 得到的是哨兵的复制（指针不相等），而
// *errs.Error 没有 Is/Unwrap，服务层的 errors.Is 判不出归一来源，会把归一
// 好的 422 重新包成 500。包一层实现 Is 指回哨兵供 errors.Is 判定；Unwrap
// 透传副本，resp 组装响应时用到的仍是归一时的文案与细节。
type normalizedError struct {
	err      *errs.Error
	sentinel *errs.Error
}

func (e *normalizedError) Error() string { return e.err.Error() }

// Is 让 errors.Is(err, 哨兵) 按归一时的哨兵判定。
func (e *normalizedError) Is(target error) bool { return target == error(e.sentinel) }

func (e *normalizedError) Unwrap() error { return e.err }

// normalizeTriggerConstraint 把触发器相关的 CHECK 约束冲突归一成 422/13800
// （与唯一索引冲突归一 errNameConflict 同一做法）：撞上这些约束意味着请求
// 想把 trigger 与 run_at / 类型 / cron 写成数据库不接受的组合（000035 的
// 类型枚举与 schedule 必带 cron、000054 的 once 与 run_at 配对），属于客户端
// 错误；即便服务端有 bug 也不该是裸的 10000。约束名来自 pgconn.PgError；
// 非触发器约束（如运行状态枚举）不在此列，仍按原始错误上抛。
func normalizeTriggerConstraint(err error) error {
	if !isCheckViolation(err) {
		return err
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	msg := ""
	switch pgErr.ConstraintName {
	case "ck_automations_trigger_type":
		msg = "触发器配置不合法：type 只支持 schedule、once、webhook"
	case "ck_automations_trigger_cron":
		msg = "触发器配置不合法：schedule 触发器必须提供 cron 表达式"
	case "ck_automations_trigger_once_run_at",
		"ck_automations_run_at_only_once":
		msg = "触发器配置不合法：run_at 只能属于 once 触发器"
	default:
		return err
	}
	return &normalizedError{
		err: errInvalidAutomation.
			WithUserMsg(msg).
			WithDetail("触发器约束冲突: " + pgErr.ConstraintName),
		sentinel: errInvalidAutomation,
	}
}

// GetByID 取当前用户的指定自动化；不存在返回 (nil, nil)。
// 访问别人的自动化与不存在的同样返回 nil，由上层归一为 404。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*Automation, error) {
	var a Automation
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&a).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &a, nil
}

// GetByTokenHash 按触发令牌哈希查自动化（入站触发：令牌哈希有唯一索引，
// 跨用户唯一）。查不到返回 (nil, nil)；是否启用、触发器类型由上层判断
// （无效令牌与停用的自动化都按 404 处理，避免被枚举）。
func (r *Repo) GetByTokenHash(ctx context.Context, tokenHash string) (*Automation, error) {
	var a Automation
	err := r.db.WithContext(ctx).
		Where("webhook_token_hash = ?", tokenHash).
		First(&a).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &a, nil
}

// List 按下次运行时间升序（NULL 最后）、创建时间倒序分页返回用户的自动化，
// 附总数。定时任务在前、越早要跑的越靠前；webhook 触发器（next_run_at 为
// NULL）与旧任务排在其后。
func (r *Repo) List(ctx context.Context, userID string, offset, limit int) ([]Automation, int64, error) {
	query := r.db.WithContext(ctx).Model(&Automation{}).Where("user_id = ?", userID)
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []Automation
	err := query.
		Order("next_run_at ASC NULLS LAST, created_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// Save 更新一条自动化的用户可改列（先查后改的场景），并刷新 updated_at。
// 刻意不写 next_run_at / last_run_at / webhook_token_hash / run_at /
// conversation_id：读（GetByID）与写之间调度器可能刚推进 next_run_at（旧值
// 写回会让同一时刻重复触发）、轮换端点可能刚换了 webhook_token_hash（旧哈希
// 写回让刚轮换的令牌失效）、执行侧可能刚写了 last_run_at、once 的 run_at 与
// 对话落点的 conversation_id 各有自己的列级更新路径。enabled 与 trigger 也
// 不写：触发器未被修改的更新里它们不是用户在改的列——读改写窗口里另一请求
// 可能刚 Toggle(false)（旧值写回把它静默回退），也可能刚切换了触发器（把
// 读到的旧 trigger 写回会与行上刚更新的 run_at 组成违反 000054 CHECK 约束
// 的行）；不写这两列，这类竞态从根上消失。触发器被修改的更新不走这里
// （trigger 与 run_at 必须同一条 UPDATE，见 SaveWithTrigger）。
// 并发重名撞唯一索引（23505）归一成 errNameConflict，与 Create 同口径。
func (r *Repo) Save(ctx context.Context, a *Automation) error {
	err := r.db.WithContext(ctx).Model(&Automation{}).
		Where("id = ? AND user_id = ?", a.ID, a.UserID).
		Updates(map[string]any{
			"name":                    a.Name,
			"description":             a.Description,
			"agent_id":                a.AgentID,
			"prompt":                  a.Prompt,
			"actions":                 a.Actions,
			"deliver_to_conversation": a.DeliverToConversation,
			"updated_at":              time.Now().UTC(),
		}).Error
	if isUniqueViolation(err) {
		return errNameConflict
	}
	return normalizeTriggerConstraint(err)
}

// SaveWithTrigger 触发器被修改时的更新：用户可改列与触发器联动的列
// （trigger、run_at、next_run_at）在同一条 UPDATE 里写，tokenHashChanged
// 为真时把切换导致的 webhook_token_hash 变化也写进同一条语句。
// 迁移 000054 的 CHECK 约束要求 once 与 run_at 同存同灭（once ⇒ run_at
// 非空，非 once ⇒ run_at 为空）：触发器类型变化时若先写 trigger 再清
// run_at，第一条 UPDATE 之后的行状态本身就不合法——once→webhook/schedule
// 撞 ck_automations_run_at_only_once，schedule/webhook→once 撞
// ck_automations_trigger_once_run_at，客户端得到 500 且数据未变。
// 这里写入的 next_run_at / run_at / 令牌哈希都是本次触发器修改直接推导出
// 的新值，覆盖调度器并发的推进正是预期；不动触发器的修改仍走 Save，
// 不回写这些列（并发保护口径不变）。
func (r *Repo) SaveWithTrigger(ctx context.Context, a *Automation, tokenHashChanged bool) error {
	updates := map[string]any{
		"name":                    a.Name,
		"description":             a.Description,
		"enabled":                 a.Enabled,
		"agent_id":                a.AgentID,
		"prompt":                  a.Prompt,
		"trigger":                 a.Trigger,
		"actions":                 a.Actions,
		"deliver_to_conversation": a.DeliverToConversation,
		"run_at":                  a.RunAt,
		"next_run_at":             a.NextRunAt,
		"updated_at":              time.Now().UTC(),
	}
	if tokenHashChanged {
		updates["webhook_token_hash"] = a.WebhookTokenHash
	}
	err := r.db.WithContext(ctx).Model(&Automation{}).
		Where("id = ? AND user_id = ?", a.ID, a.UserID).
		Updates(updates).Error
	if isUniqueViolation(err) {
		return errNameConflict
	}
	return normalizeTriggerConstraint(err)
}

// SetEnabled 列级更新开关：只动 enabled 与 updated_at。开关不改触发器，
// 不整行回写——读改写窗口里用户可能刚改了触发器（旧 trigger 写回会与刚
// 更新的 run_at 组成违反 000054 CHECK 约束的行，开关得到 500），也可能
// 刚改了名称/提示词（旧值写回会静默回退用户的修改）。重新启用需要联动
// 推进 next_run_at 时由调用方再走 UpdateNextRunAt（触发器未变，分开写
// 不涉及约束）。
func (r *Repo) SetEnabled(ctx context.Context, userID, id string, enabled bool) error {
	return r.db.WithContext(ctx).Model(&Automation{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(map[string]any{
			"enabled":    enabled,
			"updated_at": time.Now().UTC(),
		}).Error
}

// DeleteCascade 删除自动化及其全部运行记录。两者没有数据库外键（模块间
// 不建外键是仓库规约），级联在这里手动完成并包在同一事务里：删一半失败
// 会整体回滚，不会留下孤儿运行记录。
func (r *Repo) DeleteCascade(ctx context.Context, userID, id string) (bool, error) {
	deleted := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.WithContext(ctx).
			Where("automation_id = ? AND user_id = ?", id, userID).
			Delete(&AutomationRun{}).Error; err != nil {
			return err
		}
		res := tx.WithContext(ctx).
			Where("id = ? AND user_id = ?", id, userID).
			Delete(&Automation{})
		if res.Error != nil {
			return res.Error
		}
		deleted = res.RowsAffected > 0
		return nil
	})
	if err != nil {
		if isUniqueViolation(err) {
			return false, errNameConflict
		}
		return false, err
	}
	return deleted, nil
}

// ExistsName 检查用户内是否已有同名自动化（唯一索引 user_id+name）。
func (r *Repo) ExistsName(ctx context.Context, userID, name string) (bool, error) {
	var exists bool
	err := r.db.WithContext(ctx).Model(&Automation{}).
		Where("user_id = ? AND name = ?", userID, name).
		Select("1").Limit(1).
		Scan(&exists).Error
	// Scan 到没有行时 exists 保持零值，不会报错
	return exists, err
}

// CountWebhookRuns 统计某自动化自 since 起的 webhook 触发运行数。
// 入站限流的数据库兜底按「已入队的运行数」计：被拒的请求不建记录，不会
// 自我累积。
func (r *Repo) CountWebhookRuns(ctx context.Context, automationID string, since time.Time) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&AutomationRun{}).
		Where("automation_id = ? AND trigger_type = ? AND created_at >= ?", automationID, RunTriggerWebhook, since).
		Count(&n).Error
	return n, err
}

// CountWebhookRunsByUser 统计某用户自 since 起的 webhook 触发运行数
// （每用户入站限流的数据库兜底）。
func (r *Repo) CountWebhookRunsByUser(ctx context.Context, userID string, since time.Time) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&AutomationRun{}).
		Where("user_id = ? AND trigger_type = ? AND created_at >= ?", userID, RunTriggerWebhook, since).
		Count(&n).Error
	return n, err
}

// CountManualRunsSince 统计某自动化自 since 起的手动运行数（手动限流）。
func (r *Repo) CountManualRunsSince(ctx context.Context, automationID string, since time.Time) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&AutomationRun{}).
		Where("automation_id = ? AND trigger_type = ? AND created_at >= ?", automationID, RunTriggerManual, since).
		Count(&n).Error
	return n, err
}

// CountByUser 统计某用户的自动化总数（数量上限用）。
func (r *Repo) CountByUser(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Automation{}).
		Where("user_id = ?", userID).
		Count(&n).Error
	return n, err
}

// CreateRun 插入一条运行记录（ID 由应用层生成）。
func (r *Repo) CreateRun(ctx context.Context, run *AutomationRun) error {
	if run.ID == "" {
		run.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(run).Error
}

// CreateRunIfIdle 原子插入运行记录：单条 INSERT … SELECT … WHERE NOT EXISTS
// 把「检查在途」与「建记录」合成一步，并发双击只有一方插入成功。返回是否
// 插入了行。
func (r *Repo) CreateRunIfIdle(ctx context.Context, run *AutomationRun) (bool, error) {
	if run.ID == "" {
		run.ID = idgen.NewID()
	}
	res := r.db.WithContext(ctx).Exec(
		`INSERT INTO automation_runs (id, automation_id, user_id, status, trigger_type, created_at)
		 SELECT ?, ?, ?, ?, ?, ?
		 WHERE NOT EXISTS (
		     SELECT 1 FROM automation_runs
		     WHERE automation_id = ? AND status IN (?, ?)
		 )`,
		run.ID, run.AutomationID, run.UserID, run.Status, run.TriggerType, run.CreatedAt,
		run.AutomationID, RunStatusQueued, RunStatusRunning,
	)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// DeleteRun 删除单条运行记录（入队失败时回滚刚建的 queued 记录，
// 避免留下永远没人消费的孤儿记录）。
func (r *Repo) DeleteRun(ctx context.Context, id string) (bool, error) {
	res := r.db.WithContext(ctx).Where("id = ?", id).Delete(&AutomationRun{})
	return res.RowsAffected > 0, res.Error
}

// ListRuns 按入队时间倒序分页返回某自动化的运行记录，附总数。
func (r *Repo) ListRuns(ctx context.Context, userID, automationID string, offset, limit int) ([]AutomationRun, int64, error) {
	query := r.db.WithContext(ctx).Model(&AutomationRun{}).
		Where("automation_id = ? AND user_id = ?", automationID, userID)
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []AutomationRun
	err := query.
		Order("created_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// ensure Repo 实现 store 接口（编译期检查）。
var _ store = (*Repo)(nil)

// UpdateTokenHash 列级更新触发令牌哈希（轮换用）：只动 webhook_token_hash
// 与 updated_at，不整行回写，避免覆盖并发的其他修改。nil 表示清除
// （触发器不再指向 webhook 时）。
func (r *Repo) UpdateTokenHash(ctx context.Context, userID, id string, tokenHash *string) error {
	return r.db.WithContext(ctx).Model(&Automation{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(map[string]any{
			"webhook_token_hash": tokenHash,
			"updated_at":         time.Now().UTC(),
		}).Error
}

// UpdateNextRunAt 列级推进下次运行时间：只动 next_run_at 与 updated_at。
// 第二棒 Worker 调度器每次触发后调用（读改写之间用户可能改了配置，
// 整行回写会覆盖它，所以必须是列级）。
func (r *Repo) UpdateNextRunAt(ctx context.Context, id string, next *time.Time) error {
	return r.db.WithContext(ctx).Model(&Automation{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"next_run_at": next,
			"updated_at":  time.Now().UTC(),
		}).Error
}

// UpdateDeliverTarget 列级更新「结果回到对话」的落点：只动 conversation_id、
// deliver_to_conversation 与 updated_at（对话里创建时记录发起会话）。
func (r *Repo) UpdateDeliverTarget(ctx context.Context, userID, id string, conversationID *string, deliver bool) error {
	return r.db.WithContext(ctx).Model(&Automation{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(map[string]any{
			"conversation_id":         conversationID,
			"deliver_to_conversation": deliver,
			"updated_at":              time.Now().UTC(),
		}).Error
}

// ---- Worker 侧（调度器与消费者）的数据访问 ----

// ListDue 取到期的定时自动化（schedule 与 once 两类都按 next_run_at 到期）：
// enabled、next_run_at 非空且不晚于 now，按 next_run_at 升序取前 limit 条。
// webhook 触发器 next_run_at 为 NULL，天然排除。trigger 是 SQL 保留字，
// 条件里带引号。
func (r *Repo) ListDue(ctx context.Context, now time.Time, limit int) ([]Automation, error) {
	var out []Automation
	err := r.db.WithContext(ctx).
		Where("enabled = ? AND \"trigger\"->>'type' IN ? AND next_run_at IS NOT NULL AND next_run_at <= ?",
			true, []string{TriggerSchedule, TriggerOnce}, now).
		Order("next_run_at ASC, id ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// AdvanceWithRun 在同一事务里推进 next_run_at（并视情况刷新 last_run_at）
// 与建运行记录。推进是比较并交换：WHERE 里要求 enabled 且 next_run_at 仍
// 等于调度器读到的旧值——ListDue 与本调用之间用户可能删除了自动化、停用
// 了它或改了 cron（用户改触发器会立即写入新的 next_run_at）；0 行时绝不
// 建运行记录（否则留下永远没人消费的 queued 孤儿、旧 cron 的下一次时刻
// 还会覆盖用户刚改的新值），返回 false 让调度器本轮跳过。
// once 触发器在推进的同时自动停用（enabled=false）：它只有 run_at 这一次
// 机会，排队执行、执行失败或停机跳过都不再来第二次——与建记录同一事务，
// 并发下不可能重复触发。
// last_run_at 只在真正建了 queued 记录时刷新（契约口径是「最近一次运行
// 开始时间」，skipped 记录没有运行过）。run 为 nil（不会发生，防御跳过）
// 时只做条件推进。
func (r *Repo) AdvanceWithRun(ctx context.Context, a *Automation, run *AutomationRun, next *time.Time) (bool, error) {
	now := time.Now().UTC()
	advanced := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{
			"next_run_at": next,
			"updated_at":  now,
		}
		if run != nil && run.Status == RunStatusQueued {
			updates["last_run_at"] = now
		}
		if a.Trigger.Type == TriggerOnce {
			// 跑完（或跳过）即停用：queue 里的这次执行就是唯一一次
			updates["enabled"] = false
		}
		cond := tx.Model(&Automation{}).
			Where("id = ? AND enabled = ?", a.ID, true)
		if a.NextRunAt == nil {
			// 读到 NULL 的行不会出现在调度扫描里，防御路径按 IS NULL 比较
			cond = cond.Where("next_run_at IS NULL")
		} else {
			cond = cond.Where("next_run_at = ?", *a.NextRunAt)
		}
		res := cond.Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil // 状态已变化：不建记录，调度器本轮跳过
		}
		advanced = true
		if run != nil {
			if run.ID == "" {
				run.ID = idgen.NewID()
			}
			return tx.Create(run).Error
		}
		return nil
	})
	return advanced, err
}

// CountScheduledRunsSince 统计某用户自 since 起定时触发且已执行（非
// skipped）的运行数：每日上限只数真正执行过的（skipped 是「没执行」的
// 记账，不消耗当日额度）。
func (r *Repo) CountScheduledRunsSince(ctx context.Context, userID string, since time.Time) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&AutomationRun{}).
		Where("user_id = ? AND trigger_type = ? AND status <> ? AND created_at >= ?",
			userID, RunTriggerSchedule, RunStatusSkipped, since).
		Count(&n).Error
	return n, err
}

// CountRunningRuns 统计某用户当前 running 的运行数。
func (r *Repo) CountRunningRuns(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&AutomationRun{}).
		Where("user_id = ? AND status = ?", userID, RunStatusRunning).
		Count(&n).Error
	return n, err
}

// GetRun 按 ID 取运行记录；不存在返回 (nil, nil)。
func (r *Repo) GetRun(ctx context.Context, id string) (*AutomationRun, error) {
	var run AutomationRun
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&run).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &run, nil
}

// ClaimRun 原子认领运行记录：事务级 advisory lock 把同一用户的认领串行化
// （预检 CountRunningRuns 与认领之间 otherwise 有竞态窗口，两个消费协程
// 会同时通过预检），认领语句再复核「该用户 running 数 < 上限」——预检、
// 复核与状态推进合起来没有越限窗口。条件更新只在仍是 queued 时生效，
// 重复投递的两份消息只有一份拿到 RowsAffected>0。
func (r *Repo) ClaimRun(ctx context.Context, id, userID string, startedAt time.Time, maxRunning int) (bool, error) {
	claimed := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// hashtext 把用户 ID 折叠成 int4 作锁键：只要求同一用户映射到同一
		// 把锁（可哈希碰撞，碰撞只是让不同用户互相等一下，不影响正确性）
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, userID).Error; err != nil {
			return err
		}
		res := tx.Model(&AutomationRun{}).
			Where("id = ? AND status = ?", id, RunStatusQueued).
			Where("(SELECT count(*) FROM automation_runs WHERE user_id = ? AND status = ?) < ?",
				userID, RunStatusRunning, maxRunning).
			Updates(map[string]any{
				"status":     RunStatusRunning,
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

// FinishRun 写回运行结果：output / error_message / usage / conversation_id /
// status / finished_at / duration_ms。条件 status='running'：僵尸清理已经
// 把记录标为 failed（执行中断）时，迟到写回不覆盖终态；返回是否写回了行，
// 0 行时调用方不得再执行动作与发事件（与清理器已发的失败事件矛盾）。
func (r *Repo) FinishRun(ctx context.Context, id string, run *AutomationRun) (bool, error) {
	res := r.db.WithContext(ctx).Model(&AutomationRun{}).
		Where("id = ? AND status = ?", id, RunStatusRunning).
		Updates(map[string]any{
			"status":          run.Status,
			"output":          run.Output,
			"error_message":   run.ErrorMessage,
			"usage":           run.Usage,
			"conversation_id": run.ConversationID,
			"finished_at":     run.FinishedAt,
			"duration_ms":     run.DurationMs,
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// SaveActionResults 写回动作结果数组：条件「已到终态且还没写过」——重复
// 执行路径不会覆盖第一份结果。
func (r *Repo) SaveActionResults(ctx context.Context, id string, results ActionResults) error {
	return r.db.WithContext(ctx).Model(&AutomationRun{}).
		Where("id = ? AND status IN ? AND action_results IS NULL", id,
			[]string{RunStatusSuccess, RunStatusFailed, RunStatusTimeout}).
		Update("action_results", results).Error
}

// ListQueuedRunsOlderThan 取滞留 queued 的运行（补投候选）。
func (r *Repo) ListQueuedRunsOlderThan(ctx context.Context, olderThan time.Time, limit int) ([]AutomationRun, error) {
	var out []AutomationRun
	err := r.db.WithContext(ctx).
		Where("status = ? AND created_at < ?", RunStatusQueued, olderThan).
		Order("created_at ASC, id ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// ListRunningRunsOlderThan 取开始执行过早仍为 running 的运行（僵尸候选）。
func (r *Repo) ListRunningRunsOlderThan(ctx context.Context, olderThan time.Time, limit int) ([]AutomationRun, error) {
	var out []AutomationRun
	err := r.db.WithContext(ctx).
		Where("status = ? AND started_at IS NOT NULL AND started_at < ?", RunStatusRunning, olderThan).
		Order("started_at ASC, id ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// ReapRun 僵尸清理的单条落终态：条件更新只在仍是 running 时生效。
func (r *Repo) ReapRun(ctx context.Context, id, message string, finishedAt time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&AutomationRun{}).
		Where("id = ? AND status = ?", id, RunStatusRunning).
		Updates(map[string]any{
			"status":        RunStatusFailed,
			"error_message": message,
			"finished_at":   finishedAt,
		})
	return res.RowsAffected > 0, res.Error
}

// TrimRuns 只保留最近 keep 条运行记录（按创建时间倒序），删除其余并返回
// 被删的行（只带 ID、归属与会话 ID）：调用方据 conversation_id 把无头会话
// 一并删掉（「查看完整回答」只对保留的记录有效）。RETURNING 保证返回的
// 恰是真正删掉的行；保留集按 (created_at DESC, id DESC) 排序。
func (r *Repo) TrimRuns(ctx context.Context, automationID string, keep int) ([]AutomationRun, error) {
	var out []AutomationRun
	err := r.db.WithContext(ctx).Raw(
		`DELETE FROM automation_runs
		 WHERE automation_id = ? AND id NOT IN (
		     SELECT id FROM automation_runs WHERE automation_id = ?
		     ORDER BY created_at DESC, id DESC LIMIT ?
		 )
		 RETURNING id, user_id, automation_id, conversation_id`,
		automationID, automationID, keep,
	).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RecentFailureRows 跨全部用户取 since 之后失败的运行记录行（手写 SQL，
// 仅供本模块的 opsmonStore 使用）：算失败的状态是 failed 与 timeout——
// skipped 是停机错过 / 达每日上限的记账（根本没执行）、queued/running 还
// 在途、success 成功，都不进运行监控；timeout（无头运行超出时限被叫停）
// 对管理员而言同样是「没跑出来」的失败。结束时间为空的行用创建时间兜底
// （COALESCE），过滤、排序与返回的 failed_at 用同一表达式，保证不漏行、
// 口径一致；同刻并列（如批量超时）时按 id（UUID v7，时间有序）决胜，
// 每次轮询的返回顺序才稳定。automation_runs 没有 (status, finished_at)
// 复合索引：当前数据量小，全表过滤足够，数据量大了再补索引（本次不加迁移）。
func (r *Repo) RecentFailureRows(ctx context.Context, since time.Time, limit int) ([]opsmonFailureRow, error) {
	var rows []opsmonFailureRow
	err := r.db.WithContext(ctx).Raw(`
		SELECT id, user_id,
		       COALESCE(error_message, '') AS error_message,
		       COALESCE(finished_at, created_at) AS failed_at
		FROM automation_runs
		WHERE status IN ? AND COALESCE(finished_at, created_at) >= ?
		ORDER BY COALESCE(finished_at, created_at) DESC, id DESC
		LIMIT ?`, []string{RunStatusFailed, RunStatusTimeout}, since, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

var _ opsmonStore = (*Repo)(nil)
