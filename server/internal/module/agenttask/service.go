// service.go 是子 agent 任务的业务逻辑：创建（校验 → 限额 → 落库入队）、
// 查询、暂停 / 恢复 / 取消与步骤查询。跨模块协作（智能体校验、无头运行、
// 会话存在性）全部经本包声明的窄接口，由装配层（registry/agenttask.go）
// 适配；本包不导入其他业务模块的具体类型。
package agenttask

import (
	"context"
	"encoding/json"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// Publisher 是入队所需的窄接口：单测用假生产者替换，不必连真实 RabbitMQ。
// *mqx.Conn 天然满足。
type Publisher interface {
	Publish(ctx context.Context, queue string, body []byte) error
}

// SubagentValidator 是派发资格校验的窄接口：agent_id 必须是本人的自建
// 智能体且 allow_subagent = true（内置智能体不可用）。实现由装配层注入
// （registry 适配 agents.Service.Get 后做资格判断）；未注入时（部分单测
// 环境）跳过校验。
type SubagentValidator interface {
	ValidateSubagent(ctx context.Context, userID, agentID string) error
}

// ConversationLookup 是会话存在性查询的窄接口（registry 用 chat.Service.Get
// 适配）：收尾写汇报状态时校验关联会话是否还在，已删除的置 skipped。
type ConversationLookup interface {
	// ConversationExists 判断会话是否存在且属于该用户；查询故障返回错误
	//（收尾路径把查询故障按「会话仍在」处理，不因它改动汇报状态）。
	ConversationExists(ctx context.Context, userID, conversationID string) (bool, error)
}

// Limits 是服务端侧的保护参数（registry 从配置装配；单测可给假值）。
type Limits struct {
	// DefaultMaxRounds 是 max_rounds 的缺省值（配置 agent.subagent_max_rounds）。
	DefaultMaxRounds int
	// DefaultTimeLimitMinutes 是 time_limit_minutes 的缺省值（90 分钟）。
	DefaultTimeLimitMinutes int
	// UserActiveLimit 是每用户同时「排队 + 运行中」的任务上限（3）。
	UserActiveLimit int
	// WorkerRunningLimit 是消费侧每用户同时运行的任务上限（2）。
	WorkerRunningLimit int
	// ConfirmWait 是敏感确认的等待上限（与 chat 侧凭据 TTL 共用同一注入值；
	// 零值回退运行器缺省 5 分钟）。
	ConfirmWait time.Duration
	// DailyCreateLimit 是每用户每天新建任务上限（100，按 UTC+8 自然日）。
	DailyCreateLimit int
}

// defaultsLimits 补零值：装配层没给的口径回退到本包缺省。
func (l Limits) withDefaults() Limits {
	if l.DefaultMaxRounds <= 0 {
		l.DefaultMaxRounds = maxRoundsLimit
	}
	if l.DefaultTimeLimitMinutes <= 0 {
		l.DefaultTimeLimitMinutes = defaultTimeLimitMin
	}
	if l.UserActiveLimit <= 0 {
		l.UserActiveLimit = 3
	}
	if l.WorkerRunningLimit <= 0 {
		l.WorkerRunningLimit = 2
	}
	if l.DailyCreateLimit <= 0 {
		l.DailyCreateLimit = 100
	}
	if l.ConfirmWait <= 0 {
		l.ConfirmWait = 5 * time.Minute
	}
	return l
}

// bgCtx 给收尾事件一个独立的短超时 context：Create 等入口的局部变量
// context（背景文本）遮住了 context 包名，包级别给一个语义明确的替身；
// 进度事件是尽力而为的推送，不允许它挂在请求路径上无限等待（5 秒上限）。
func bgCtx() context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = cancel // 到点自动取消，无需显式释放
	return ctx
}

// confirmWait 取敏感确认的等待上限：注入值（Limits.ConfirmWait，与 chat
// 侧凭据 TTL 同源）优先，零值回退运行器缺省——兜底扫描与凭据 TTL 必须
// 同一个值，晚到的回答才能得到一致的「已超时」答复。
func (s *Service) confirmWait() time.Duration {
	if s.limits.ConfirmWait > 0 {
		return s.limits.ConfirmWait
	}
	return 5 * time.Minute
}

// cstZone 是每日上限的自然日时区（UTC+8）：「每天 100 个」按北京时间计。
var cstZone = time.FixedZone("UTC+8", 8*3600)

// utc8DayStartUTC 返回 now 所在 UTC+8 自然日的零点（UTC 形式）。
func utc8DayStartUTC(now time.Time) time.Time {
	t := now.In(cstZone)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, cstZone)
	return day.UTC()
}

// TaskMessage 是发到 TaskQueue 的消息形状（消费者按它写）。字段带 user_id
// 与 agent_id，消费者的日志与失败收口不必再查一次库就能定位归属。
type TaskMessage struct {
	TaskID  string `json:"task_id"`
	UserID  string `json:"user_id"`
	AgentID string `json:"agent_id"`
}

// Service 是子 agent 任务的业务逻辑。
type Service struct {
	st     store
	mq     Publisher // 为 nil 时（部分单测环境）创建路径返回内部错误
	agents SubagentValidator
	convs  ConversationLookup
	runner TaskRunner // chat 的无头运行入口；nil 时（部分单测环境）任务按「服务暂不可用」失败
	// progress 是同步通道的窄接口（agent_task.progress 事件）；nil 时
	// （部分单测 / 未接线环境）不发布，只落库。
	progress ProgressPublisher
	// reports 是终态汇报网关（chat 的落点消息）；nil 时不汇报（状态停在
	// pending，等汇报重试路径）。
	reports ReportGateway
	// notifier 是站内通知网关（confirm_required / subagent_report）；
	// nil 时不发通知。
	notifier Notifier
	// asker 是确认卡片落点网关（chat.PostTaskConfirm）；nil 时只发站内
	// 通知。
	asker ConfirmAsker
	// ledger 是用量台账（已对账累计费用的只读查询）；nil 时费用上限不判定。
	ledger UsageLedger
	// tombs 是确认超时墓碑的落点（chat 的 Redis 登记）；nil 时不留墓碑。
	tombs  ConfirmTombstone
	limits Limits
	logger zerolog.Logger
	nowFn  func() time.Time // 单测注入固定时钟；生产恒为 time.Now
}

// NewService 构造服务。
func NewService(st store, mq Publisher, limits Limits, logger zerolog.Logger) *Service {
	return &Service{
		st:     st,
		mq:     mq,
		limits: limits.withDefaults(),
		logger: logger.With().Str("module", "agenttask").Logger(),
		nowFn:  time.Now,
	}
}

// SetSubagentValidator 注入派发资格校验（装配层调用）。未注入时跳过校验。
func (s *Service) SetSubagentValidator(v SubagentValidator) { s.agents = v }

// SetConversationLookup 注入会话存在性查询（装配层调用）。未注入时收尾
// 不校验会话（report_status 按创建时的口径保留）。
func (s *Service) SetConversationLookup(l ConversationLookup) { s.convs = l }

// SetProgressPublisher 注入同步事件发布器（装配层调用）。未注入时不发布。
func (s *Service) SetProgressPublisher(p ProgressPublisher) { s.progress = p }

// SetReportGateway 注入终态汇报网关（装配层调用）。未注入时不汇报。
func (s *Service) SetReportGateway(g ReportGateway) { s.reports = g }

// SetNotifier 注入站内通知网关（装配层调用）。未注入时不发通知。
func (s *Service) SetNotifier(n Notifier) { s.notifier = n }

// SetConfirmAsker 注入确认卡片落点（装配层调用）。未注入时只发站内通知。
func (s *Service) SetConfirmAsker(a ConfirmAsker) { s.asker = a }

// SetUsageLedger 注入用量台账（装配层调用）。未注入时费用上限不判定。
func (s *Service) SetUsageLedger(l UsageLedger) { s.ledger = l }

// SetConfirmTombstone 注入确认超时墓碑落点（装配层调用）。未注入时不留
// 墓碑（晚到回答保持 11521 口径）。
func (s *Service) SetConfirmTombstone(g ConfirmTombstone) { s.tombs = g }

// setNow 注入固定时钟（仅供本包测试使用）。
func (s *Service) setNow(fn func() time.Time) { s.nowFn = fn }

// ---- 面向 HTTP 的操作 ----

// List 返回当前用户的任务分页列表（创建时间倒序），可按状态与会话过滤。
func (s *Service) List(ctx context.Context, userID, status, conversationID string, page, pageSize int) ([]TaskDTO, int64, error) {
	if status != "" && !validStatus(status) {
		return nil, 0, errInvalidRequest.WithUserMsg("status 取值不合法")
	}
	rows, total, err := s.st.List(ctx, userID, status, conversationID, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询任务列表失败: " + err.Error())
	}
	out := make([]TaskDTO, 0, len(rows))
	for _, t := range rows {
		out = append(out, toTaskDTO(t))
	}
	return out, total, nil
}

// validStatus 判断状态过滤值是否合法（与迁移 CHECK 一致）。
func validStatus(s string) bool {
	switch s {
	case TaskStatusQueued, TaskStatusRunning, TaskStatusPaused,
		TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, TaskStatusTimeout:
		return true
	}
	return false
}

// Get 返回当前用户的任务详情（内嵌全部步骤）；不存在归一 404。
func (s *Service) Get(ctx context.Context, userID, id string) (TaskDetailDTO, error) {
	t, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return TaskDetailDTO{}, err
	}
	steps, _, err := s.st.ListSteps(ctx, t.ID, 0, 1<<20)
	if err != nil {
		return TaskDetailDTO{}, errs.ErrInternal.WithDetail("查询任务步骤失败: " + err.Error())
	}
	detail := TaskDetailDTO{TaskDTO: toTaskDTO(*t), Steps: make([]StepDTO, 0, len(steps))}
	detail.StepsTotal = len(steps)
	for _, st := range steps {
		detail.Steps = append(detail.Steps, toStepDTO(st))
	}
	return detail, nil
}

// ListSteps 返回当前用户指定任务的步骤分页列表（序号升序）。
func (s *Service) ListSteps(ctx context.Context, userID, taskID string, page, pageSize int) ([]StepDTO, int64, error) {
	t, err := s.mustGet(ctx, userID, taskID)
	if err != nil {
		return nil, 0, err
	}
	rows, total, err := s.st.ListSteps(ctx, t.ID, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询任务步骤失败: " + err.Error())
	}
	out := make([]StepDTO, 0, len(rows))
	for _, st := range rows {
		out = append(out, toStepDTO(st))
	}
	return out, total, nil
}

// mustGet 取当前用户的任务；不存在归一 404（业务码 14103 预留未用，口径
// 与全站一致：不区分「不存在」与「别人的」）。ID 不是 UUID 同样 404——
// 非法形状打到 uuid 列上会让 PostgreSQL 报错变成 500。
func (s *Service) mustGet(ctx context.Context, userID, id string) (*AgentTask, error) {
	if !validUUID(id) {
		return nil, errs.ErrNotFound
	}
	t, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询任务失败: " + err.Error())
	}
	if t == nil {
		return nil, errs.ErrNotFound
	}
	return t, nil
}

// Create 用户直接下达一个目标：校验 → 限额 → 落库（queued）→ 入队。
// 入队失败回滚刚落的任务（不留孤儿），返回 503 让客户端重试。
func (s *Service) Create(ctx context.Context, userID string, req CreateRequest) (TaskDTO, error) {
	return s.createCore(ctx, userID, req, "")
}

// CreateDispatched 主 agent 经 task_dispatch 工具派发任务（chat 模块经
// 窄接口调用）：与 Create 同一条校验与限额链路，额外把派发消息 ID 挂到
// 任务上（dispatch_message_id 是只读回显字段，HTTP 创建请求不接受它，
// 所以单独开内部入口而不是复用请求体）。
func (s *Service) CreateDispatched(ctx context.Context, userID string, req CreateRequest, dispatchMessageID string) (TaskDTO, error) {
	return s.createCore(ctx, userID, req, dispatchMessageID)
}

// createCore 是创建的共用主体：dispatchMessageID 非空时挂派发消息。
func (s *Service) createCore(ctx context.Context, userID string, req CreateRequest, dispatchMessageID string) (TaskDTO, error) {
	goal := strings.TrimSpace(req.Goal)
	if n := utf8.RuneCountInString(goal); n < 1 || n > goalMaxRunes {
		return TaskDTO{}, errInvalidRequest.WithUserMsg("goal 长度必须在 1 到 4000 字之间")
	}
	context := strings.TrimSpace(req.Context)
	if context != "" && utf8.RuneCountInString(context) > contextMaxRunes {
		return TaskDTO{}, errInvalidRequest.WithUserMsg("context 长度不能超过 4000 字")
	}
	cons := Constraints{}
	if req.Constraints != nil {
		// max_rounds / cost_limit 自第二棒起真实生效：轮数上限由运行器在
		// 工具循环里执行（到达暂停 paused+limit，恢复可放宽），费用上限
		// 由消费侧逐轮判定（用量尚未对账出金额时不判定，只在有费用时生效）；
		// time_limit_minutes 通过时长上限生效（超时是终态 timeout）。
		cons = Constraints{
			MaxRounds:        req.Constraints.MaxRounds,
			TimeLimitMinutes: req.Constraints.TimeLimitMinutes,
			CostLimit:        req.Constraints.CostLimit,
		}
	}

	// 派发资格：本人自建智能体且 allow_subagent = true（内置不可用）
	if s.agents != nil {
		if err := s.agents.ValidateSubagent(ctx, userID, req.AgentID); err != nil {
			if errs.HTTPStatus(err) == 404 || errs.HTTPStatus(err) == 422 {
				return TaskDTO{}, errAgentNotAllowed
			}
			return TaskDTO{}, err
		}
	}

	// 关联会话存在才允许挂汇报（会话查询已接线时）
	if req.ConversationID != "" && s.convs != nil {
		exists, err := s.convs.ConversationExists(ctx, userID, req.ConversationID)
		if err != nil {
			return TaskDTO{}, errs.ErrInternal.WithDetail("校验关联会话失败: " + err.Error())
		}
		if !exists {
			return TaskDTO{}, errInvalidRequest.WithUserMsg("关联会话不存在")
		}
	}

	// 并发上限：排队 + 运行中 ≤ 3（数据库计数为准，并发创建最多短暂超出）
	n, err := s.st.CountActiveByUser(ctx, userID)
	if err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("统计进行中的任务失败: " + err.Error())
	}
	if n >= int64(s.limits.UserActiveLimit) {
		return TaskDTO{}, errConcurrencyLimit
	}

	// 每日上限：按 UTC+8 自然日计
	day, err := s.st.CountCreatedSince(ctx, userID, utc8DayStartUTC(s.nowFn()))
	if err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("统计今日新建任务失败: " + err.Error())
	}
	if day >= int64(s.limits.DailyCreateLimit) {
		return TaskDTO{}, errDailyLimit
	}

	now := s.nowFn().UTC()
	t := AgentTask{
		ID:           idgen.NewID(),
		UserID:       userID,
		AgentID:      req.AgentID,
		Goal:         goal,
		Context:      strPtrOf(context),
		Constraints:  cons,
		Status:       TaskStatusQueued,
		ReportStatus: ReportStatusSkipped,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if req.ConversationID != "" {
		cid := req.ConversationID
		t.ConversationID = &cid
		t.ReportStatus = ReportStatusPending
	}
	if dispatchMessageID != "" && validUUID(dispatchMessageID) {
		dm := dispatchMessageID
		t.DispatchMessageID = &dm
	}
	if err := s.st.Create(ctx, &t); err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("写入任务失败: " + err.Error())
	}
	if err := s.publish(ctx, t.ID, userID, req.AgentID); err != nil {
		// 入队失败回滚：不留永远没人消费的孤儿任务；503 让客户端重试
		if _, derr := s.st.Delete(ctx, t.ID); derr != nil {
			s.logger.Error().Err(derr).Str("task_id", t.ID).Msg("回滚入队失败的任务失败")
		}
		return TaskDTO{}, errs.ErrServiceDirty.WithDetail("任务入队失败: " + errs.From(err).Detail())
	}
	s.publishProgress(bgCtx(), userID, t.ID, TaskStatusQueued)
	return toTaskDTO(t), nil
}

// publish 发布任务消息。发布成功后记 last_enqueued_at（迁移 000050），
// 补投周期任务按它节流；记时间失败只记日志——下次补投退回到按创建时间
// 判定，不影响正确性。
func (s *Service) publish(ctx context.Context, taskID, userID, agentID string) error {
	if s.mq == nil {
		return errs.ErrServiceDirty.WithDetail("消息生产者未配置")
	}
	msg, err := json.Marshal(TaskMessage{TaskID: taskID, UserID: userID, AgentID: agentID})
	if err != nil {
		return errs.ErrInternal.WithDetail("任务消息序列化失败: " + err.Error())
	}
	if err := s.mq.Publish(ctx, TaskQueue, msg); err != nil {
		return err
	}
	if err := s.st.MarkEnqueued(ctx, taskID, s.nowFn().UTC()); err != nil {
		s.logger.Warn().Err(err).Str("task_id", taskID).Msg("记录上次入队时间失败，补投按创建时间兜底")
	}
	return nil
}

// Pause 暂停一个任务。排队中的任务直接置为 paused（消费侧认领前看到
// paused 不执行；恢复时置回 queued 并补投）；运行中的任务置「请求暂停」
// 标记（状态保持 running），消费侧在最近一轮结束把它收尾成 paused
// （pause_reason=user）——已完成步骤保留，恢复从无头会话断点续跑。
// 等待敏感确认（confirm）的任务不允许再叠加用户暂停（同一个收口点只能
// 有一个原因），返回 409。guidance 追加到用户指示。
func (s *Service) Pause(ctx context.Context, userID, id string, req ActionRequest) (TaskDTO, error) {
	cur, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, err
	}
	if err := validateGuidance(req.Guidance); err != nil {
		return TaskDTO{}, err
	}
	switch cur.Status {
	case TaskStatusQueued:
		// 排队中 → paused：条件更新只在仍是 queued 时生效，重复暂停与
		// 认领竞态（刚被消费侧领走）天然 0 行归一 409
		ok, err := s.st.PauseQueuedTask(ctx, userID, id, PauseReasonUser)
		if err != nil {
			return TaskDTO{}, errs.ErrInternal.WithDetail("暂停任务失败: " + err.Error())
		}
		if !ok {
			return TaskDTO{}, errStateNotAllowed
		}
	case TaskStatusRunning:
		// 运行中 → 置请求暂停标记（条件更新只在仍是 running 时生效：
		// 轮间收口与取消的竞态天然 0 行归一 409）
		ok, err := s.st.RequestPause(ctx, userID, id, PauseReasonUser)
		if err != nil {
			return TaskDTO{}, errs.ErrInternal.WithDetail("请求暂停任务失败: " + err.Error())
		}
		if !ok {
			return TaskDTO{}, errStateNotAllowed
		}
	default:
		// paused / 终态：不允许再暂停
		return TaskDTO{}, errStateNotAllowed
	}
	if req.Guidance != "" {
		if err := s.st.AppendGuidance(ctx, userID, id, strings.TrimSpace(req.Guidance)); err != nil {
			return TaskDTO{}, errs.ErrInternal.WithDetail("追加用户指示失败: " + err.Error())
		}
	}
	t2, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, err
	}
	s.publishProgress(bgCtx(), userID, id, t2.Status)
	return toTaskDTO(*t2), nil
}

// Resume 恢复暂停中的任务：清除标记置回 queued 并补发消息。guidance 追加
// 到用户指示（续跑时作为新的指示带进无头会话）；max_rounds / cost_limit
// 放宽（覆盖）对应约束——因轮数 / 费用上限暂停（limit）的任务给更大的值
// 续跑。恢复从保存的无头会话断点续跑（已完成步骤保留），不是从头重来。
// 发布失败不回滚：任务留在 queued，周期任务会把滞留 queued 的消息补投。
func (s *Service) Resume(ctx context.Context, userID, id string, req ActionRequest) (TaskDTO, error) {
	cur, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, err
	}
	if err := validateGuidance(req.Guidance); err != nil {
		return TaskDTO{}, err
	}
	ok, err := s.st.ResumeTask(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("恢复任务失败: " + err.Error())
	}
	if !ok {
		return TaskDTO{}, errStateNotAllowed
	}
	// 放宽约束在状态切换之后做：即使这里失败任务也已在排队（约束维持
	// 原值，最多到达上限时再暂停一次）
	if req.MaxRounds != nil || req.CostLimit != nil {
		if err := s.st.RelaxConstraints(ctx, cur.ID, req.MaxRounds, req.CostLimit); err != nil {
			s.logger.Warn().Err(err).Str("task_id", cur.ID).Msg("放宽任务约束失败，沿用原约束")
		}
	}
	if req.Guidance != "" {
		if err := s.st.AppendGuidance(ctx, userID, id, strings.TrimSpace(req.Guidance)); err != nil {
			return TaskDTO{}, errs.ErrInternal.WithDetail("追加用户指示失败: " + err.Error())
		}
	}
	t, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, err
	}
	if err := s.publish(ctx, t.ID, t.UserID, t.AgentID); err != nil {
		s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("恢复任务入队失败，等待补投")
	}
	s.publishProgress(bgCtx(), userID, id, TaskStatusQueued)
	return toTaskDTO(*t), nil
}

// 确认恢复的业务错误哨兵（P3-L：业务码集中在包级，不再内联字面量）。
var (
	// errTaskConfirmExpired 是晚到的确认回答：超时兜底已按拒绝续跑（或
	// 已批准生效），给确认接口明确的「已超时」答复而不是静默成功。
	errTaskConfirmExpired = errs.NewConflict(14108, "该确认已超时，任务已按拒绝继续", nil)
	// errConfirmSupersededByUserPause 是确认回调的哨兵：用户已请求暂停，
	// 敏感调用不再落确认（确认不覆盖用户的暂停意图）；运行侧照常停止。
	errConfirmSupersededByUserPause = errs.NewConflict(14109, "用户已请求暂停，敏感操作不再执行", nil)
)

// ResumeAfterConfirm 敏感确认被回答后的续跑入口（chat 的确认接口经
// registry 转交）：按无头会话 + call_id 找等待确认的任务，把批准 / 驳回
// 写成一条系统指示追加给子 agent，然后恢复排队。找不到匹配的任务返回
// errTaskConfirmExpired（超时兜底已按拒绝续跑——两个入口靠条件更新互斥）。
// 错误沿回调透传到确认接口响应（晚到的回答不再被吞成 200）。
func (s *Service) ResumeAfterConfirm(ctx context.Context, userID, conversationID, callID string, approved bool) error {
	t, err := s.st.FindByPendingConfirm(ctx, conversationID, callID)
	if err != nil {
		return errs.ErrInternal.WithDetail("查询待确认任务失败: " + err.Error())
	}
	if t == nil {
		// 凭据已不在（超时兜底按拒绝续跑过）：给明确的「已超时」答复，
		// 不静默成功
		return errTaskConfirmExpired
	}
	// 先做带状态条件的切换（赢家才继续写）：批准把待确认项置为放行凭证
	//（工具名、原参数与摘要保留，续跑开始时由服务端按原参数执行），
	// 驳回 / 超时清除——输的一方什么都不写
	won, err := s.st.ClaimConfirmDecision(ctx, t.ID, callID, approved)
	if err != nil {
		return errs.ErrInternal.WithDetail("确认决定切换失败: " + err.Error())
	}
	if !won {
		return errTaskConfirmExpired // 超时兜底已收口：确认回答晚到，不重复处理
	}
	var pc PendingConfirm
	if len(t.PendingConfirm) > 0 {
		_ = json.Unmarshal(t.PendingConfirm, &pc)
	}
	tool := pc.ToolName
	if tool == "" {
		tool = "未知工具"
	}
	line := "系统提示：你此前请求的敏感操作（工具 " + tool + "）已获用户批准，" +
		"续跑开始时会由系统按原参数执行该操作并把结果带给你，请基于结果继续完成任务。"
	if !approved {
		line = "系统提示：你此前请求的敏感操作（工具 " + tool + "）被用户拒绝，" +
			"请不要执行该操作，调整方案继续完成任务，或直接给出最终结果。"
	}
	if err := s.st.AppendGuidance(ctx, userID, t.ID, line); err != nil {
		return errs.ErrInternal.WithDetail("追加确认结果指示失败: " + err.Error())
	}
	ok, err := s.st.ResumeTask(ctx, userID, t.ID)
	if err != nil {
		return errs.ErrInternal.WithDetail("恢复任务失败: " + err.Error())
	}
	if !ok {
		return errTaskConfirmExpired // 超时兜底已收口：确认回答晚到，不重复恢复
	}
	if err := s.publish(ctx, t.ID, t.UserID, t.AgentID); err != nil {
		s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("确认后续跑任务入队失败，等待补投")
	}
	s.publishProgress(bgCtx(), userID, t.ID, TaskStatusQueued)
	return nil
}

// Cancel 取消一个任务（queued / running / paused 可取消，终态 409）。
// 运行中的任务：取消先落终态，执行侧稍后的结果写回被条件更新挡住。
func (s *Service) Cancel(ctx context.Context, userID, id string) (TaskDTO, error) {
	if _, err := s.mustGet(ctx, userID, id); err != nil {
		return TaskDTO{}, err
	}
	ok, err := s.st.CancelTask(ctx, userID, id, "任务已被取消", s.nowFn().UTC())
	if err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("取消任务失败: " + err.Error())
	}
	if !ok {
		return TaskDTO{}, errStateNotAllowed
	}
	t, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, err
	}
	s.publishProgress(bgCtx(), userID, id, t.Status)
	return toTaskDTO(*t), nil
}

// Delete 删除一条**终态**任务及其全部步骤（关联的会话与消息不动）。
// running / queued / paused 一律 409（14104，paused 提示先取消——暂停中
// 的任务还可能被恢复续跑，直接删会丢上下文）；不存在或不属于本人按既有
// 口径归一 404。
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	t, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return err
	}
	switch t.Status {
	case TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, TaskStatusTimeout:
	default:
		return errStateNotAllowed.WithUserMsg("任务尚未结束，请先取消再删除")
	}
	deleted, err := s.st.DeleteTaskWithSteps(ctx, userID, id)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除任务失败: " + err.Error())
	}
	if !deleted {
		// mustGet 与删除之间被取消竞态收口等：按状态冲突归一
		return errStateNotAllowed
	}
	return nil
}

// validateGuidance 校验追加的用户指示长度。
func validateGuidance(g string) error {
	if utf8.RuneCountInString(strings.TrimSpace(g)) > guidanceMaxRunes {
		return errInvalidRequest.WithUserMsg("guidance 长度不能超过 2000 字")
	}
	return nil
}

// ---- 转换与小工具 ----

// toTaskDTO 把表模型转成传输对象：耗时从 started_at / finished_at 折算
// （表里不存 duration_ms 列），未结束为 nil。
func toTaskDTO(t AgentTask) TaskDTO {
	dto := TaskDTO{
		ID:             t.ID,
		ConversationID: t.ConversationID,
		AgentID:        t.AgentID,
		Goal:           t.Goal,
		Context:        t.Context,
		Constraints: ConstraintsDTO{
			MaxRounds:        t.Constraints.MaxRounds,
			TimeLimitMinutes: t.Constraints.TimeLimitMinutes,
			CostLimit:        t.Constraints.CostLimit,
		},
		Status:            t.Status,
		PauseReason:       t.PauseReason,
		Guidance:          t.UserGuidance,
		RoundsUsed:        t.RoundsUsed,
		DispatchMessageID: t.DispatchMessageID,
		ReportMessageID:   t.ReportMessageID,
		Usage:             t.Usage,
		CostAmount:        t.CostAmount,
		Result:            t.Result,
		ErrorMessage:      t.ErrorMessage,
		ReportStatus:      t.ReportStatus,
		StartedAt:         t.StartedAt,
		FinishedAt:        t.FinishedAt,
		CreatedAt:         t.CreatedAt,
		UpdatedAt:         t.UpdatedAt,
	}
	dto.InterruptedCount = t.InterruptedCount
	if t.StartedAt != nil && t.FinishedAt != nil {
		ms := t.FinishedAt.Sub(*t.StartedAt).Milliseconds()
		if ms < 0 {
			ms = 0
		}
		dto.DurationMs = &ms
	}
	return dto
}

// toStepDTO 把步骤行转成传输对象（seq 对外叫 index）。
func toStepDTO(s TaskStep) StepDTO {
	return StepDTO{
		Index:         s.Seq,
		Type:          s.Type,
		Title:         s.Title,
		InputSummary:  s.InputSummary,
		OutputSummary: s.OutputSummary,
		Status:        s.Status,
		DurationMs:    s.DurationMs,
		CreatedAt:     s.CreatedAt,
	}
}

// strPtrOf 把非空串转成指针（空串给 nil，避免写出空字符串列）。
func strPtrOf(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// CostToCents 把用量里的费用（元，十进制字符串）折成「分」（四舍五入）。
// 无法解析返回 false（cost_amount 留空，口径与用量模块一致——费用缺失
// 不是任务失败的理由）。导出给装配层的台账适配器复用同一折算口径。
func CostToCents(yuan string) (int64, bool) {
	s := strings.TrimSpace(yuan)
	if s == "" {
		return 0, false
	}
	neg := false
	if strings.HasPrefix(s, "-") {
		neg, s = true, s[1:]
	}
	intPart, fracPart := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, fracPart = s[:i], s[i+1:]
	}
	if intPart == "" || !allDigits(intPart) {
		return 0, false
	}
	cents := new(big.Int)
	if _, ok := cents.SetString(intPart, 10); !ok {
		return 0, false
	}
	cents.Mul(cents, big.NewInt(100))
	// 小数部分：前两位进「分」，第三位四舍五入
	digits := make([]byte, 0, 3)
	for i := 0; i < 3; i++ {
		if i < len(fracPart) {
			if fracPart[i] < '0' || fracPart[i] > '9' {
				return 0, false
			}
			digits = append(digits, fracPart[i])
		} else {
			digits = append(digits, '0')
		}
	}
	if len(fracPart) > 3 && !allDigits(fracPart[3:]) {
		return 0, false
	}
	cents.Add(cents, big.NewInt(int64(digits[0]-'0')*10+int64(digits[1]-'0')))
	if digits[2] >= '5' {
		cents.Add(cents, big.NewInt(1))
	}
	if neg {
		cents.Neg(cents)
	}
	if !cents.IsInt64() {
		return 0, false
	}
	return cents.Int64(), true
}

// allDigits 判断字符串是否全为十进制数字。
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
