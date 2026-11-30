// worker.go 是子 agent 任务在 Worker 进程里的执行链路（规划书 3.9 的执行
// 一段，第二棒补齐实时步骤 / 保护上限 / 运行中暂停 / 敏感确认 / 终态汇报）：
//
//	消费者（agentmate.agenttask 队列）：
//	  认领（queued→running 原子条件更新，内置同上限复核，重复投递天然
//	  幂等）→ 已暂停（paused）的跳过本轮（等恢复补投）→ 加载任务 →
//	  经窄接口调会话模块的无头运行（首轮新建「子任务 · 目标前 20 字」
//	  会话，续跑在保存的无头会话上追加指示）→ 每轮的步骤与用量经回调
//	  落库并推送 agent_task.progress → 运行结束按结局收口（终态写回 +
//	  总览步骤兜底 + 终态汇报）。服务重启中断的运行放回 queued 并记一次
//	  中断（累计 3 次落 failed）。
//	周期任务（agenttask.schedule，30 秒一轮，带补跑）：
//	  补投滞留 queued（消息丢失的兜底，按 last_enqueued_at 逐次退避）+
//	  僵尸回收（running 超时标 failed）+ 敏感确认超时兜底（paused+confirm
//	  超过确认等待上限仍未回答 → 按拒绝续跑）。
//
// 轮间判定（运行中暂停 / 取消 / 费用上限）：都在逐轮用量回调里做——每轮
// 模型调用结束查一次任务行，发现请求暂停 / 已取消 / 费用超限就让本轮运行
// 停止（不打断正在执行的工具），已完成步骤保留。轮数上限由会话侧的工具
// 循环执行（MaxRounds），以 tool_limit 结局回来，任务收口成 paused+limit。
//
// 敏感确认（暂停并询问）：任务模式的无头运行装配敏感工具，运行器发出
// confirm.required 时经回调把任务收口成 paused+confirm、存下待确认调用、
// 向发起对话投递确认卡片并发站内通知，本轮随即停止。批准 / 驳回经对话
// 模块的确认接口（无头会话 ID + call_id，跨进程凭据在 Redis）转回
// ResumeAfterConfirm 续跑；超时由周期兜底按拒绝续跑。确认等待沿用对话
// 侧的 5 分钟上限：让子 agent 拿着拒绝结果接着做或正常收尾，不无限等
// （任务也不占用执行槽位干等用户）。
//
// 长任务与重复投递：消费框架同步逐条消费、手动 ack。重投是安全的：认领
// 是 queued→running 的条件更新，任务已在 running 时重投方认领不到，确认
// 丢弃即可；原投递侧的无头运行不受影响，结果写回只认 running。85 分钟的
// 任务不会被中途重复执行。
//
// 整条链路对重复投递与进程重启幂等：状态推进全部是条件更新。
package agenttask

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// RunStep 是一次无头运行的步骤（registry 适配成 chat.HeadlessStep；Index
// 已含续跑偏移，直接当落库 seq 用）。
type RunStep struct {
	Index         int
	Type          string
	Title         string
	InputSummary  string
	OutputSummary string
	Status        string
	DurationMS    int64
}

// RunUsage 是一轮模型调用结束后的用量快照（单轮口径；金额不在在途提供——
// 渠道费用事后对账才有，费用上限按已对账的累计费用在检查钩子里判定）。
type RunUsage struct {
	Round        int
	InputTokens  int
	OutputTokens int
	Cost         *string
}

// RunConfirm 是一次待确认的敏感工具调用要素。
type RunConfirm struct {
	ConversationID string
	CallID         string
	ToolName       string
	Summary        string
	// ArgsDigest 是参数规范化摘要（凭证比对指纹：校验凭证与暂停时那次
	// 调用一致）。
	ArgsDigest string
	// ArgsJSON 是原始参数 JSON（服务端按它执行已批准的调用）。
	ArgsJSON string
}

// ExecApprovedCall 是续跑开始时由服务端直接执行的已批准调用（原参数）：
// 恢复侧在调用无头运行**之前**已把凭证从任务行原子领取并清除（至多执行
// 一次），运行侧按原参数执行并把结果注入续跑上下文。
type ExecApprovedCall struct {
	ToolName string
	// ArgsJSON 是原始参数 JSON（与暂停时那次调用一致，经 args_digest 校验）。
	ArgsJSON string
	Summary  string
}

// RunInput 是一次无头运行的入参（agenttask 视角；registry 适配成
// chat.HeadlessRunInput）。任务模式的三个回调都由消费侧构造（闭包捕获
// 当前任务），执行侧不感知任务表以外的状态。
type RunInput struct {
	AgentID string
	Title   string
	Prompt  string
	// Headless 打开无头工具策略：生图 / 生视频工具不装配。
	Headless bool
	// Confirmable 打开任务模式的敏感工具：遇确认经 OnConfirmRequired
	// 暂停并询问（规划书 3.9 的敏感操作口径）。
	Confirmable bool
	Timeout     time.Duration
	// MaxRounds 是本次运行的轮数上限（constraints 的 max_rounds 扣除已用
	// 轮数；由会话侧的工具循环执行，达到上限以 tool_limit 结局回来）。
	MaxRounds int
	// ResumeConversationID 非空时在既有无头会话上续跑（已完成步骤保留）。
	ResumeConversationID string
	// StepOffset 是续跑时步骤序号的偏移（已完成步骤数）。
	StepOffset int
	// OnStep 是步骤回调（每步两次：running 与终态）；可空。
	OnStep func(RunStep)
	// OnUsage 是逐轮用量回调（单轮口径、金额在途为空）：任务侧只做统计
	// 累计，轮间判定统一走 OnCheckpoint；可空。
	OnUsage func(RunUsage)
	// OnCheckpoint 是每轮循环顶部的检查钩子：任务侧在此判定暂停 / 取消 /
	// 费用上限（按已对账累计费用，有对账延迟），返回 true 表示停止运行；
	// 可空。
	OnCheckpoint func() bool
	// OnConfirmRequired 是敏感调用出现时的回调；可空。
	OnConfirmRequired func(RunConfirm) error
	// ExecApproved 是续跑开始时由服务端直接执行的已批准调用（原参数）；
	// 可空。执行结果由运行侧注入续跑上下文（模型不再复现参数）。
	ExecApproved *ExecApprovedCall
	// OnConversation 是无头会话就绪的回调（新建或续用之后）：任务侧保存
	// 断点续跑的会话引用，运行中途的暂停才有恢复的载体；可空。
	OnConversation func(conversationID string)
}

// RunOutput 是一次无头运行的结果。Status 取会话侧口径：completed /
// stopped / failed / timeout。
type RunOutput struct {
	ConversationID     string
	AssistantMessageID string
	Content            string
	// Usage 是用量对象的不透明 JSON（契约 usage 形状），空表示没有用量可记。
	Usage      json.RawMessage
	DurationMS int64
	// ElapsedMS 是本次运行的实际耗时（收口与中断重排都把它累加进
	// runtime_ms，跨恢复累计时长上限的依据）。
	ElapsedMS    int64
	Status       string
	ErrorMessage string
	// FinishReason 是映射后的结束原因（stop / length / tool_limit /
	// cancelled）；tool_limit 表示到达轮数上限（任务收口成 paused+limit）。
	FinishReason string
	// Rounds 是本次运行实际调用模型的次数（回填 rounds_used）。
	Rounds int
	// PausedForConfirm 非空表示本轮因敏感确认而停止。
	PausedForConfirm *RunConfirm
}

// TaskRunner 是 chat 无头运行入口的窄接口；实现由 registry 适配，未注入时
// 消费者把任务按「服务暂不可用」记为失败。
type TaskRunner interface {
	RunHeadless(ctx context.Context, userID string, in RunInput) (RunOutput, error)
}

// SetRunner 注入无头运行入口（装配层调用）。
func (s *Service) SetRunner(r TaskRunner) { s.runner = r }

// 无头运行的会话侧状态口径（chat.RunHeadless 返回的 Status 取值）。
const (
	runOutcomeCompleted = "completed"
	runOutcomeStopped   = "stopped"
	runOutcomeTimeout   = "timeout"
)

// 调度与收尾的常量与文案。
const (
	// zombieAfter 是僵尸判定的执行窗：running 超过「任务自身时限 +
	// zombieAfter」按「执行中断」标为失败（Worker 崩溃留下来的任务）。
	// 窗口随时限伸缩：时限是任务真正会跑多久，时限内不能回收（正常长
	// 任务会误伤），时限外加 10 分钟余量兜底迟到写回。
	zombieAfter = 10 * time.Minute
	// reapLimit 是僵尸清理每轮最多处理的任务数。
	reapLimit = 50
	// requeueAfter 是补投的滞留判定下限：距上次入队（last_enqueued_at，
	// 缺省创建时间）超过它才进入候选；逐任务的退避间隔见 requeueBackoff。
	requeueAfter = 2 * time.Minute
	// requeueFirstGap 是首次补投前距上次入队的间隔（也是退避序列的第一格）。
	requeueFirstGap = 2 * time.Minute
	// requeueLimit 是补投每轮最多重投的消息数。
	requeueLimit = 100
	// overviewSeq 是收尾总览步骤的序号：实时步骤自任务模式起占 seq≥1，
	// 总览只在没有任何步骤时兜底写入（(task_id, seq) 唯一键保证幂等）。
	overviewSeq = 1
	// zombieMessage 是僵尸回收的失败原因文案。
	zombieMessage = "执行中断"
	// runnerMissing 是运行器未接线的失败原因文案。
	runnerMissing = "服务暂时不可用，本次执行已终止"
	// timeoutMessage 是时长上限截断的失败原因文案。
	timeoutMessage = "已达时长上限，任务被截断"
	// roundLimitMessage 是到达轮数上限暂停的文案（恢复时可放宽后继续）。
	roundLimitMessage = "已达到轮数上限，任务已暂停；恢复时可放宽轮数上限后继续"
	// costLimitMessage 是费用超限暂停的文案（口径：只在用量对账出金额时
	// 判定，费用缺失不暂停）。
	costLimitMessage = "已达到费用上限，任务已暂停；恢复时可放宽费用上限后继续"
	// interruptFailAfter 是中断重排的上限：interrupted_count 累计达到它
	// 后不再放回 queued，按失败收口。
	interruptFailAfter = 3
	// interruptMessage 是中断累计超限的失败原因文案。
	interruptMessage = "多次被服务重启中断，已停止自动重试"
	// finishWriteTimeout 是收尾写回的独立时长上限。
	finishWriteTimeout = 30 * time.Second
	// minTimeLimitMinutes 是约束的合法下限（僵尸候选扫描窗用）。
	minTimeLimitMinutes = 1
	// confirmWait 是敏感确认的等待上限：与对话模块运行器的确认超时同源
	//（5 分钟）。超时按「用户拒绝了敏感操作」续跑——不让任务无限期挂着
	// 等用户（任务也不占执行槽位），用户批准晚到时确认接口的续跑入口
	// 会被条件更新挡下，两个入口天然互斥。
	confirmWait = 5 * time.Minute
	// confirmSweepLimit 是确认超时兜底每轮最多处理的任务数。
	confirmSweepLimit = 50
	// taskReportBudget 是终态汇报的最坏预算（总结 60 秒 + 锁等待 60 秒 +
	// 落库余量）：收尾与重投都用它，汇报不允许静默丢失——失败由独立的
	// 周期任务（agenttask.report）按预算与退避重投，超限落 failed。
	taskReportBudget = 3 * time.Minute
	// reportRetryMax 是终态汇报的重投上限（超过置 report_status=failed）。
	reportRetryMax = 5
)

// requeueBackoff 是补投的逐次退避间隔表：2 分钟起步，依次加表里的间隔
// （5 → 15 分钟封顶）。
var requeueBackoff = [2]time.Duration{5 * time.Minute, 15 * time.Minute}

// RunSchedulePass 是周期任务 agenttask.schedule 的一轮：补投滞留 queued +
// 僵尸回收 + 敏感确认超时兜底。单轮内的错误不中断整轮。
func (s *Service) RunSchedulePass(ctx context.Context) error {
	now := s.nowFn().UTC()
	if err := s.requeueStale(ctx, now); err != nil {
		s.logger.Warn().Err(err).Msg("补投滞留任务失败")
	}
	if err := s.reapZombies(ctx, now); err != nil {
		s.logger.Warn().Err(err).Msg("清理中断的任务失败")
	}
	if err := s.sweepConfirmTimeouts(ctx, now); err != nil {
		s.logger.Warn().Err(err).Msg("处理确认超时的任务失败")
	}
	// 汇报重投不放在本作业里：它带独立的重试预算（每条最长 taskReportBudget），
	// 同步执行会阻塞同一作业里的补投、僵尸回收与确认超时兜底——由注册层
	// 登记为独立周期任务 agenttask.report（见 HandleReportSweep）。
	return nil
}

// HandleReportSweep 是 agenttask.report 周期任务的入口：终态汇报的重投。
// 单轮带时间预算，不与其它周期任务互相阻塞。
func (s *Service) HandleReportSweep(ctx context.Context) error {
	return s.redeliverReports(ctx, s.nowFn().UTC())
}

// redeliverReports 终态汇报的周期兜底：汇报在收尾 ctx 里失败或被收尾超时
// 截断时 report_status 停在 pending，这里按 finished_at 重投（对话侧幂等键
// 保证不重复落消息）。重投有门槛、退避与上限：
//   - 门槛不小于首投预算（taskReportBudget）：首投自身最长跑这么久，门槛
//     短了会把还在投的任务又投一遍；
//   - 退避按已尝试次数线性放大（每次多等一个预算）；
//   - 超过上限置 report_status=failed 终态，停止重试。
func (s *Service) redeliverReports(ctx context.Context, now time.Time) error {
	pending, err := s.st.ListReportPending(ctx, now.Add(-taskReportBudget), reapLimit)
	if err != nil {
		return err
	}
	for i := range pending {
		t := &pending[i]
		// 退避：第 n 次重投要求距结束已过 n 个预算（n=ReportAttempts）
		if elapsed := now.Sub(*t.FinishedAt); elapsed < time.Duration(t.ReportAttempts)*taskReportBudget {
			continue
		}
		if t.ReportAttempts >= reportRetryMax {
			if err := s.st.MarkReportFailed(ctx, t.ID); err != nil {
				s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("汇报重试超限落终态失败")
			} else {
				s.logger.Warn().Str("task_id", t.ID).Msg("汇报重试次数已达上限，停止重试")
			}
			continue
		}
		if err := s.st.BumpReportAttempts(ctx, t.ID); err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("记录汇报重投次数失败")
			continue
		}
		s.deliverReport(reportRetryCtx(), t, t.Status, strOf(t.Result))
	}
	return nil
}

// reportRetryCtx 是汇报重投的独立 context：不随消费 ctx 取消，超时覆盖
// 「总结 + 锁等待」的最坏情况。
func reportRetryCtx() context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), taskReportBudget)
	_ = cancel
	return ctx
}

// requeueStale 补投：把滞留 queued 的任务重新发布到队列（退避见
// nextEnqueueSlot）。
func (s *Service) requeueStale(ctx context.Context, now time.Time) error {
	stale, err := s.st.ListRequeueCandidates(ctx, now.Add(-requeueAfter), requeueLimit)
	if err != nil {
		return err
	}
	for i := range stale {
		t := &stale[i]
		if due := nextEnqueueSlot(t.CreatedAt, t.LastEnqueuedAt); now.Before(due) {
			continue
		}
		if err := s.publish(ctx, t.ID, t.UserID, t.AgentID); err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("补投任务消息失败")
			continue
		}
		s.logger.Info().Str("task_id", t.ID).Msg("滞留的任务已重新入队（补投）")
	}
	return nil
}

// nextEnqueueSlot 计算一条任务的下一个补投槽位（2 → 5 → 15 分钟封顶，
// 锚点是 last_enqueued_at）。
func nextEnqueueSlot(created time.Time, last *time.Time) time.Time {
	slot := created.Add(requeueFirstGap)
	for i := 0; last != nil && !slot.After(*last); i++ {
		gap := requeueBackoff[len(requeueBackoff)-1]
		if i < len(requeueBackoff) {
			gap = requeueBackoff[i]
		}
		slot = slot.Add(gap)
	}
	return slot
}

// reapZombies 僵尸清理：running 超过「任务自身时限 + zombieAfter」的按
// 「执行中断」标为失败。
func (s *Service) reapZombies(ctx context.Context, now time.Time) error {
	window := time.Duration(minTimeLimitMinutes)*time.Minute + zombieAfter
	candidates, err := s.st.ListRunningOlderThan(ctx, now.Add(-window), reapLimit)
	if err != nil {
		return err
	}
	for i := range candidates {
		z := &candidates[i]
		if z.StartedAt == nil || now.Sub(*z.StartedAt) <= s.timeLimitOf(z)+zombieAfter {
			continue // 还在自身时限 + 余量内：正常运行中
		}
		ok, err := s.st.ReapTask(ctx, z.ID, zombieMessage, now)
		if err != nil {
			s.logger.Warn().Err(err).Str("task_id", z.ID).Msg("清理中断的任务失败")
			continue
		}
		if ok {
			s.publishProgress(ctx, z.UserID, z.ID, TaskStatusFailed)
			s.logger.Info().Str("task_id", z.ID).Msg("任务执行中断，已按失败收口")
		}
	}
	return nil
}

// sweepConfirmTimeouts 敏感确认超时兜底：paused+confirm 超过确认等待上限
// 仍未回答的任务按「用户拒绝了敏感操作」续跑（子 agent 收到拒绝结果后
// 接着做或正常收尾）。批准与这里的互斥靠 ClaimConfirmDecision(approve=false)
// 的带状态条件切换：兜底先抢切换，赢了才追加指示、才恢复；输的一方（批准
// 已生效）什么都不写。赢的同时在 Redis 留下「已超时」墓碑（经窄接口），
// 晚到的批准得到明确的「已超时」答复而不是静默丢弃；等待上限读注入值
// （Limits.ConfirmWait），与 chat 侧凭据 TTL 同源。
func (s *Service) sweepConfirmTimeouts(ctx context.Context, now time.Time) error {
	expired, err := s.st.ListConfirmExpired(ctx, now.Add(-s.confirmWait()), confirmSweepLimit)
	if err != nil {
		return err
	}
	for i := range expired {
		t := &expired[i]
		pc := decodePendingConfirm(t.PendingConfirm)
		won, err := s.st.ClaimConfirmDecision(ctx, t.ID, pc.CallID, false)
		if err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("确认超时切换失败")
			continue
		}
		if !won {
			continue // 已被用户的批准抢收：不重复处理
		}
		if s.tombs != nil {
			// 超时墓碑：确认接口据此把晚到回答归一为「已超时」（11524）
			if err := s.tombs.MarkConfirmExpired(ctx, t.UserID, pc.ConversationID, pc.CallID); err != nil {
				s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("登记确认超时墓碑失败")
			}
		}
		tool := pc.ToolName
		if tool == "" {
			tool = "未知工具"
		}
		line := "系统提示：你此前请求的敏感操作（工具 " + tool + "）未获用户确认（超时视为拒绝），" +
			"请不要执行该操作，调整方案继续完成任务，或直接给出最终结果。"
		if err := s.st.AppendGuidance(ctx, t.UserID, t.ID, line); err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("追加确认超时指示失败")
			continue
		}
		ok, err := s.st.ResumeTask(ctx, t.UserID, t.ID)
		if err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("确认超时续跑失败")
			continue
		}
		if !ok {
			continue // 已被其它路径收口：不重复恢复
		}
		if err := s.publish(ctx, t.ID, t.UserID, t.AgentID); err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("确认超时续跑入队失败，等待补投")
		}
		s.publishProgress(ctx, t.UserID, t.ID, TaskStatusQueued)
		s.logger.Info().Str("task_id", t.ID).Msg("敏感确认超时，已按拒绝续跑")
	}
	return nil
}

// HandleTaskDelivery 是 agentmate.agenttask 队列的消费函数。返回 nil 表示
// 确认消息；返回错误进入框架的重试/死信流程（只用于数据库等暂时性故障，
// 且仅限认领之前——认领成功后一律本地收口，见 failClaimedTask）。
func (s *Service) HandleTaskDelivery(ctx context.Context, body []byte) error {
	var msg TaskMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		// 毒消息：解析不了的内容重试也不会成功，记警告后确认丢弃
		s.logger.Warn().Msg("子 agent 任务消息不是合法 JSON，已丢弃")
		return nil
	}
	if msg.TaskID == "" || msg.UserID == "" {
		s.logger.Warn().Msg("子 agent 任务消息缺关键字段，已丢弃")
		return nil
	}
	// 暂停预检：排队期间被暂停的任务不认领不执行（认领是状态推进，先认领
	// 再查状态会把任务卡在 running）。恢复接口会补发消息，补投机制也是
	// 兜底；暂停发生在认领之后的毫秒级窗口里也无碍——认领的条件更新只匹配
	// queued，paused 天然认领不到，消息被确认丢弃即可。
	if cur, err := s.st.GetByID(ctx, msg.UserID, msg.TaskID); err == nil && cur != nil && cur.Status == TaskStatusPaused {
		s.logger.Info().Str("task_id", msg.TaskID).Msg("任务处于暂停状态，本轮不执行")
		return nil
	}
	claimed, err := s.st.ClaimTask(ctx, msg.TaskID, msg.UserID, s.nowFn().UTC(), s.limits.WorkerRunningLimit)
	if err != nil {
		return errs.ErrInternal.WithDetail("认领任务失败: " + err.Error())
	}
	if !claimed {
		s.logger.Info().Str("task_id", msg.TaskID).Msg("任务未认领（已收口或并发超限），确认消息")
		return nil
	}
	// 认领成功后不再向上返回错误：此时重投只会因任务已不是 queued 而被
	// 确认丢弃，返回错误只会让任务卡在 running（由僵尸清理兜底）
	t, err := s.st.GetByID(ctx, msg.UserID, msg.TaskID)
	if err != nil {
		return s.failClaimedTask(ctx, msg, "查询任务失败: "+err.Error())
	}
	if t == nil {
		s.logger.Warn().Str("task_id", msg.TaskID).Msg("已认领的任务不存在，跳过执行")
		return nil
	}
	s.claimed(ctx, t)
	s.executeAndFinish(ctx, t)
	return nil
}

// claimed 认领后的前置落库：回填断点续跑的无头会话引用（首轮还没有会话
// 不写）、把任务状态推给在线设备。失败只记日志（写回路径会再补）。
func (s *Service) claimed(ctx context.Context, t *AgentTask) {
	s.publishProgress(ctx, t.UserID, t.ID, TaskStatusRunning)
}

// failClaimedTask 认领成功后的读取故障按失败收口。
func (s *Service) failClaimedTask(ctx context.Context, msg TaskMessage, detail string) error {
	s.logger.Warn().Str("task_id", msg.TaskID).Msg(detail)
	now := s.nowFn().UTC()
	r := &AgentTask{
		Status:       TaskStatusFailed,
		ErrorMessage: strPtrOf(runnerMissing),
		FinishedAt:   &now,
	}
	if _, err := s.st.FinishTask(ctx, msg.TaskID, r); err != nil {
		return errs.ErrInternal.WithDetail("任务失败收口写回失败: " + err.Error())
	}
	return nil
}

// runScope 聚一次执行的轮间判定状态（步骤是否出现过、暂停 / 取消是否在
// 轮间被发现、费用累计）。用量按「累计快照的增量」折算：运行时的用量
// 事件若带累计值，相邻两次的差就是本轮增量；带单轮值时 tokens 只增不减，
// 直接累计金额即可。
type runScope struct {
	svc           *Service
	task          *AgentTask
	stepSeen      bool
	pauseSeen     bool
	stepsDirty    bool // 有未下发的步骤变化（带最小间隔节流下发）
	lastFlush     time.Time
	rounds        int
	costLimitSeen bool // 检查钩子判定费用超限（收口成 paused+limit 的依据）
}

// accUsage 累计一轮的用量统计：在途金额为空（渠道费用事后对账才有），
// 费用判定不在这里做——检查钩子按「本任务已对账的累计费用」判定。
func (sc *runScope) accUsage(u RunUsage) {
	sc.rounds = u.Round
}

// executeAndFinish 执行一个任务：无头运行（带步骤 / 用量 / 确认回调）→
// 按结局收口（终态写回或轮间暂停收口）→ 总览步骤兜底 → 终态汇报。
//
// 停机中断的处理：消费者 ctx 在服务重启时被取消，运行因此中断的错误不算
// 业务失败——把任务放回 queued 并记一次中断（累计 3 次落 failed）。收尾
// 写回用脱离取消的 context（带独立超时）。
func (s *Service) executeAndFinish(ctx context.Context, t *AgentTask) {
	if s.runner == nil {
		s.failUnavailable(ctx, t)
		return
	}
	sc := &runScope{svc: s, task: t}
	in, startErr := s.buildRunInput(ctx, t, sc)
	if startErr != nil {
		// 任何原因导致本次运行无法开始都不能把任务留在 running：
		//   - 可重试（数据库瞬时错误）→ 放回排队并计尝试次数；
		//   - 凭证确实没了 / 形状不对 → failed + 中文原因。
		// 写回用脱离消费 ctx 的独立超时（进程停机时也能落库）
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishWriteTimeout)
		defer cancel()
		var se *runStartError
		if errors.As(startErr, &se) && se.retryable {
			s.logger.Warn().Err(startErr).Str("task_id", t.ID).Msg("开始本次运行失败（可重试），放回排队")
			s.requeueInterrupted(finishCtx, t, RunOutput{})
			return
		}
		s.logger.Warn().Err(startErr).Str("task_id", t.ID).Msg("开始本次运行失败（不可重试），按失败收口")
		s.finishFailed(finishCtx, t, errs.From(startErr).UserMsg)
		return
	}
	out, err := s.runner.RunHeadless(ctx, t.UserID, in)
	// 服务重启中断的判定在「读结局」之前：运行器把 ctx 取消按 stopped 收口
	// 且不返回错误（内容保留、消息落库），任务侧必须先看消费 ctx 再看结局
	// ——否则中断会被当成正常停止按 completed 收口并发汇报
	if err != nil && ctx.Err() != nil {
		s.logger.Info().Str("task_id", t.ID).Msg("任务执行被服务重启中断，放回排队")
		s.requeueInterrupted(ctx, t, out)
		return
	}
	if err == nil && ctx.Err() != nil {
		s.logger.Info().Str("task_id", t.ID).Msg("任务随服务重启中断（结局按停止收口），放回排队")
		s.requeueInterrupted(ctx, t, out)
		return
	}
	// 收尾写回脱离消费 ctx：进程停机时 ctx 已取消，任务不能因此卡在
	// running 等僵尸清理；独立超时兜住卡死的数据库连接
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishWriteTimeout)
	defer cancel()
	if err != nil {
		s.finishFailed(finishCtx, t, errs.From(err).UserMsg)
		return
	}
	s.settleRun(finishCtx, t, out, sc)
}

// failUnavailable 运行器未接线（装配缺失）：按「服务暂不可用」收口。
func (s *Service) failUnavailable(ctx context.Context, t *AgentTask) {
	s.finishFailed(ctx, t, runnerMissing)
}

// finishFailed 以失败收口并补总览步骤与进度事件。
func (s *Service) finishFailed(ctx context.Context, t *AgentTask, msg string) {
	now := s.nowFn().UTC()
	r := &AgentTask{
		Status:       TaskStatusFailed,
		ErrorMessage: strPtrOf(msg),
		FinishedAt:   &now,
		ReportStatus: s.reportStatusFor(ctx, t),
	}
	written, err := s.st.FinishTask(ctx, t.ID, r)
	if err != nil {
		s.logger.Error().Err(err).Str("task_id", t.ID).Msg("任务结果写回失败")
		return
	}
	if written {
		s.maybeOverviewStep(ctx, t, TaskStatusFailed, "", msg)
		s.publishProgress(ctx, t.UserID, t.ID, TaskStatusFailed)
	}
}

// settleRun 按运行结局收口。优先级：取消（用户在轮间取消，终态已写）→
// 敏感确认暂停 → 轮间用户暂停 → 轮数上限 → 正常终态。每条分支都回填本次
// 运行的统计并推一次进度事件。
func (s *Service) settleRun(ctx context.Context, t *AgentTask, out RunOutput, sc *runScope) {
	usage, cost := usageAndCost(out.Usage)
	cur, err := s.st.GetByID(ctx, t.UserID, t.ID)
	if err != nil || cur == nil {
		// 读取故障：任务留在 running，僵尸清理按「执行中断」兜底
		if err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("收口前读取任务失败")
		}
		return
	}
	now := s.nowFn().UTC()
	switch {
	case cur.Status == TaskStatusCancelled:
		// 用户在轮间取消：终态已由取消接口写入，迟到写回本就不覆盖；
		// 只回填统计并补发取消事件
		_ = s.st.SettleRunStats(ctx, t.ID, usage, out.Rounds, cost)
		s.publishProgress(ctx, t.UserID, t.ID, TaskStatusCancelled)
		return
	case cur.Status == TaskStatusPaused && cur.PauseReason != nil && *cur.PauseReason == PauseReasonConfirm:
		// 敏感确认暂停（确认回调已收口并存了待确认调用）：回填统计与本轮
		// 耗时，不写终态——批准 / 驳回后续跑
		_ = s.st.SettleRunStats(ctx, t.ID, usage, out.Rounds, cost)
		_ = s.st.AddRuntime(ctx, t.ID, out.ElapsedMS)
		s.publishProgress(ctx, t.UserID, t.ID, TaskStatusPaused)
		return
	case cur.Status == TaskStatusPaused && cur.PauseReason != nil && *cur.PauseReason == PauseReasonLimit:
		// 费用上限在轮间已收口（OnUsage 判定当场暂停）：只回填本次运行
		// 的统计与进度事件
		_ = s.st.SettleRunStats(ctx, t.ID, usage, out.Rounds, cost)
		s.publishProgress(ctx, t.UserID, t.ID, TaskStatusPaused)
		return
	case sc.pauseSeen && cur.Status == TaskStatusRunning:
		// 运行中用户暂停，轮间收口成 paused(user)：已完成步骤保留，已产出
		// 的内容写进结果（恢复从断点续跑，不重复花模型调用）
		ok, err := s.st.PauseRunningTask(ctx, t.ID, PauseReasonUser, now)
		if err != nil || !ok {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("运行中暂停收口失败")
			return
		}
		_ = s.st.SettleRunStats(ctx, t.ID, usage, out.Rounds, cost)
		_ = s.st.AddRuntime(ctx, t.ID, out.ElapsedMS)
		if c := strings.TrimSpace(out.Content); c != "" {
			_ = s.st.SavePartialResult(ctx, t.ID, truncateUTF8(c, resultMaxBytes))
		}
		s.publishProgress(ctx, t.UserID, t.ID, TaskStatusPaused)
		return
	case out.PausedForConfirm != nil && cur.Status == TaskStatusRunning:
		// 敏感确认的暂停收口没有完成（回调中途失败等）：这里兜底收口。
		// 用户已请求暂停时不落确认（确认不覆盖用户的暂停意图），按用户
		// 暂停收口
		if cur.PauseRequested {
			if ok, perr := s.st.PauseRunningTask(ctx, t.ID, PauseReasonUser, now); perr == nil && ok {
				_ = s.st.SettleRunStats(ctx, t.ID, usage, out.Rounds, cost)
				_ = s.st.AddRuntime(ctx, t.ID, out.ElapsedMS)
				s.publishProgress(ctx, t.UserID, t.ID, TaskStatusPaused)
			}
			return
		}
		pc := PendingConfirm{
			ConversationID: out.PausedForConfirm.ConversationID,
			CallID:         out.PausedForConfirm.CallID,
			ToolName:       out.PausedForConfirm.ToolName,
			Summary:        strPtrOf(out.PausedForConfirm.Summary),
			Args:           strPtrOf(out.PausedForConfirm.ArgsJSON),
			ArgsDigest:     out.PausedForConfirm.ArgsDigest,
			RequestedAt:    now,
		}
		_ = s.st.StorePendingConfirm(ctx, t.ID, pc, now)
		if ok, perr := s.st.PauseRunningTask(ctx, t.ID, PauseReasonConfirm, now); perr == nil && ok {
			s.askConfirm(ctx, cur, pc)
			s.publishProgress(ctx, t.UserID, t.ID, TaskStatusPaused)
		}
		_ = s.st.SettleRunStats(ctx, t.ID, usage, out.Rounds, cost)
		_ = s.st.AddRuntime(ctx, t.ID, out.ElapsedMS)
		return
	case sc.costLimitSeen && cur.Status == TaskStatusRunning:
		// 费用超限（按已对账累计费用，有对账延迟）：收口成 paused(limit)
		ok, err := s.st.PauseFinishRunning(ctx, t.ID, PauseReasonLimit, costLimitMessage, usage, out.Rounds, cost, out.ElapsedMS, now)
		if err != nil || !ok {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("费用上限收口失败")
			return
		}
		s.maybeOverviewStep(ctx, t, TaskStatusPaused, out.Content, costLimitMessage)
		s.publishProgress(ctx, t.UserID, t.ID, TaskStatusPaused)
		return
	case out.FinishReason == "tool_limit":
		// 到达轮数上限（只认运行器的上限信号）：收口成 paused(limit) 等
		// 用户决定（恢复可放宽后续跑）
		ok, err := s.st.PauseFinishRunning(ctx, t.ID, PauseReasonLimit, roundLimitMessage, usage, out.Rounds, cost, out.ElapsedMS, now)
		if err != nil || !ok {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("轮数上限收口失败")
			return
		}
		s.maybeOverviewStep(ctx, t, TaskStatusPaused, out.Content, roundLimitMessage)
		s.publishProgress(ctx, t.UserID, t.ID, TaskStatusPaused)
		return
	}
	// 正常终态：completed / failed / timeout
	status, result, errMsg := classifyOutcome(out)
	r := &AgentTask{
		Status:       status,
		Result:       strPtrOf(truncateUTF8(strings.TrimSpace(result), resultMaxBytes)),
		ErrorMessage: strPtrOf(errMsg),
		// 统计按增量累加（repo 侧用 Expr 加）：本次运行的轮数、费用与耗时；
		// usage 是最新非空快照（repo 只在非空时覆盖，失败路径不清零）
		Usage:        JSONRaw(usage),
		RoundsUsed:   out.Rounds,
		CostAmount:   cost,
		RuntimeMs:    out.ElapsedMS,
		FinishedAt:   &now,
		ReportStatus: s.reportStatusFor(ctx, t),
	}
	written, err := s.st.FinishTask(ctx, t.ID, r)
	if err != nil {
		s.logger.Error().Err(err).Str("task_id", t.ID).Msg("任务结果写回失败")
		return
	}
	if !written {
		// 写回 0 行：任务已被用户取消或僵尸清理收口，不再写总览步骤
		s.logger.Info().Str("task_id", t.ID).Msg("任务结果写回 0 行（已被收口），跳过总览步骤")
		return
	}
	s.maybeOverviewStep(ctx, t, status, result, errMsg)
	s.publishProgress(ctx, t.UserID, t.ID, status)
	// 已取消的任务不汇报（走不到这里）；暂停也不汇报（还没到终态）
	if status == TaskStatusCompleted || status == TaskStatusFailed || status == TaskStatusTimeout {
		s.deliverReport(ctx, t, status, result)
	}
}

// buildRunInput 组装无头运行入参：首轮新建会话，恢复 / 续跑在保存的无头
// 会话上追加指示；各回调捕获当前任务与轮间判定状态。返回 ok=false 表示
// runStartError 区分「开始本次运行失败」的两类处理：retryable（数据库等
// 瞬时错误）放回排队计尝试次数；不可重试（凭证确实没了 / 形状不对）按
// failed 收口并给中文原因。executeAndFinish 据此写回状态——任何失败路径
// 都不能把已认领的任务留在 running 等僵尸清理。
type runStartError struct {
	retryable bool
	err       error
}

func (e *runStartError) Error() string { return e.err.Error() }
func (e *runStartError) Unwrap() error { return e.err }

// credentialGone 是「批准凭证已失效」的失败原因（用户可见文案）。
var credentialGone = errs.New(14110, 0, "批准凭证已失效，请重新发起")

// buildRunInput 组装无头运行入参：首轮新建会话，恢复 / 续跑在保存的无头
// 会话上追加指示；各回调捕获当前任务与轮间判定状态。返回非 nil 错误表示
// 不能开始本次运行（按 runStartError.retryable 分流写回状态）。
func (s *Service) buildRunInput(ctx context.Context, t *AgentTask, sc *runScope) (RunInput, error) {
	// 防御：等待确认的任务不该进入执行（恢复入口先做批准 / 驳回切换再入队）
	if t.Status == TaskStatusPaused && t.PauseReason != nil && *t.PauseReason == PauseReasonConfirm {
		s.logger.Warn().Str("task_id", t.ID).Msg("任务仍在等待确认，不执行")
		return RunInput{}, &runStartError{err: credentialGone}
	}
	resume := t.ResumeConversationID != nil && *t.ResumeConversationID != ""
	offset := 0
	if n, err := s.st.MaxStepSeq(ctx, t.ID); err == nil {
		offset = n
	}
	in := RunInput{
		AgentID:    t.AgentID,
		Title:      headlessTitle(t.Goal),
		Prompt:     buildRunPrompt(t.Goal, t.Context, t.UserGuidance, resume),
		Headless:   true,
		Timeout:    s.remainingTimeOf(t),
		StepOffset: offset,
		OnConversation: func(conversationID string) {
			if t.ResumeConversationID != nil && *t.ResumeConversationID == conversationID {
				return
			}
			if err := s.st.SetResumeConversation(ctx, t.ID, conversationID, s.nowFn().UTC()); err != nil {
				s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("续跑会话保存失败")
			}
		},
		OnStep: func(st RunStep) {
			// 步骤落库（按 (task_id, seq) 幂等）。写库失败只记日志；进度
			// 事件带最小间隔节流（P3-J：步骤变化尽快发，同一轮内多次变化
			// 合并，不像之前攒到轮末才发）
			rec := TaskStep{
				ID:            idgen.NewID(),
				TaskID:        t.ID,
				Seq:           st.Index,
				Type:          st.Type,
				Title:         st.Title,
				InputSummary:  strPtrOf(truncateStepText(st.InputSummary)),
				OutputSummary: strPtrOf(truncateStepText(st.OutputSummary)),
				Status:        st.Status,
				DurationMs:    i64Ptr(st.DurationMS),
				CreatedAt:     s.nowFn().UTC(),
			}
			if _, err := s.st.UpsertStep(ctx, &rec); err != nil {
				s.logger.Warn().Err(err).Str("task_id", t.ID).Int("seq", st.Index).Msg("步骤写入失败")
				return
			}
			sc.stepSeen = true
			sc.stepsDirty = true // 步骤变化置脏：节流发布据此真正生效
			sc.flushProgress(ctx, t, false)
		},
		OnUsage: func(u RunUsage) {
			// 每轮的单轮用量（金额在途为空）：只做统计与步骤事件的下发收口
			//（轮末强制发一次，渠道不返回用量的轮也不会丢步骤）
			sc.accUsage(u)
			sc.flushProgress(ctx, t, true)
		},
		// 每轮循环顶部的轮间判定：暂停 / 取消 / 费用上限（按已对账累计
		// 费用，有对账延迟）。轮数上限不在这里判定：由运行器自己执行
		//（tool_limit 只认运行器的上限信号）
		OnCheckpoint: func() bool {
			cur, err := s.st.GetByID(ctx, t.UserID, t.ID)
			if err != nil || cur == nil {
				return false // 读取故障不停止运行：僵尸清理兜底
			}
			switch cur.Status {
			case TaskStatusCancelled:
				return true
			case TaskStatusRunning:
				if cur.PauseRequested {
					sc.pauseSeen = true
					return true
				}
			}
			if s.costLimitReached(ctx, cur) {
				sc.costLimitSeen = true
				return true
			}
			return false
		},
		OnConfirmRequired: func(rc RunConfirm) error {
			// 敏感操作「暂停并询问」：存待确认调用（含参数摘要指纹）→
			// 收口成 paused+confirm → 卡片 + 通知 + 进度事件。用户已请求
			// 暂停时不落确认（确认不覆盖用户的暂停意图），直接停止运行
			now := s.nowFn().UTC()
			cur, err := s.st.GetByID(ctx, t.UserID, t.ID)
			if err == nil && cur != nil && cur.PauseRequested {
				sc.pauseSeen = true
				return errConfirmSupersededByUserPause
			}
			pc := PendingConfirm{
				ConversationID: rc.ConversationID,
				CallID:         rc.CallID,
				ToolName:       rc.ToolName,
				Summary:        strPtrOf(rc.Summary),
				Args:           strPtrOf(rc.ArgsJSON),
				ArgsDigest:     rc.ArgsDigest,
				RequestedAt:    now,
			}
			if err := s.st.StorePendingConfirm(ctx, t.ID, pc, now); err != nil {
				s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("待确认调用写入失败")
				return err
			}
			if ok, err := s.st.PauseRunningTask(ctx, t.ID, PauseReasonConfirm, now); err != nil || !ok {
				s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("确认暂停收口失败")
				return errs.ErrInternal.WithDetail("确认暂停收口失败")
			}
			s.askConfirm(ctx, t, pc)
			s.publishProgress(ctx, t.UserID, t.ID, TaskStatusPaused)
			return nil
		},
	}
	if resume {
		in.ResumeConversationID = *t.ResumeConversationID
	}
	// 任务模式的敏感工具开关（遇确认暂停并询问）
	in.Confirmable = true
	// 放行凭证（P1-A）：续跑开始时由服务端按原参数直接执行已批准的那次
	// 调用，不再依赖模型复现参数。顺序必须是「先领取并清除凭证 → 再执行」
	//（ConsumeApprovedCall 的 CTE 先取更新前值再原子清除，至多领取一次）。
	// 领取失败分流：数据库瞬时错误可重试（放回排队）；凭证确实没了 / 缺
	// 原参数不可重试（failed + 中文原因）——两条路都不把任务留在 running
	if len(t.PendingConfirm) > 0 {
		var pc PendingConfirm
		if err := json.Unmarshal(t.PendingConfirm, &pc); err == nil && pc.Approved {
			consumed, ok, err := s.st.ConsumeApprovedCall(ctx, t.ID)
			if err != nil {
				s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("领取放行凭证失败，放回排队")
				return RunInput{}, &runStartError{retryable: true, err: err}
			}
			if !ok || consumed == nil || strOf(consumed.Args) == "" {
				s.logger.Warn().Str("task_id", t.ID).Msg("放行凭证不存在或缺原参数，按失败收口")
				return RunInput{}, &runStartError{err: credentialGone}
			}
			in.ExecApproved = &ExecApprovedCall{
				ToolName: consumed.ToolName,
				ArgsJSON: strOf(consumed.Args),
				Summary:  strOf(consumed.Summary),
			}
		}
	}
	// 轮数上限：constraints 显式给的优先，缺省取服务端配置；续跑按剩余
	// 轮数执行（至少 1 轮，让子 agent 至少能收个尾）
	limit := s.limits.DefaultMaxRounds
	if t.Constraints.MaxRounds != nil && *t.Constraints.MaxRounds > 0 {
		limit = *t.Constraints.MaxRounds
	}
	in.MaxRounds = limit - t.RoundsUsed
	if in.MaxRounds < 1 {
		in.MaxRounds = 1
	}
	return in, nil
}

// progressMinInterval 是进度事件的节流间隔：步骤变化比它更近就先攒着
// （下一步或轮末再发），更远就立即发——兼顾实时性与事件量。
const progressMinInterval = 500 * time.Millisecond

// flushProgress 下发一次进度事件：force=true（轮末）必发；否则带最小间隔
// 节流（步骤 running 状态也能及时出现，不再攒到轮末）。
func (sc *runScope) flushProgress(ctx context.Context, t *AgentTask, force bool) {
	if !sc.stepsDirty {
		return
	}
	now := time.Now()
	if !force && now.Sub(sc.lastFlush) < progressMinInterval {
		return
	}
	sc.stepsDirty = false
	sc.lastFlush = now
	sc.svc.publishProgress(ctx, t.UserID, t.ID, TaskStatusRunning)
}

// costLimitReached 判断已对账的累计费用是否达到上限：上限给了且用量台账
// 里查得到本任务的费用（按无头会话聚合）才判定——金额事后对账才有、有
// 延迟，查不到时不因费用暂停。
func (s *Service) costLimitReached(ctx context.Context, cur *AgentTask) bool {
	limit := cur.Constraints.CostLimit
	if limit == nil || *limit <= 0 || s.ledger == nil {
		return false
	}
	convID := strOf(cur.ResumeConversationID)
	if convID == "" {
		return false
	}
	cents, ok, err := s.ledger.BilledCostCents(ctx, cur.UserID, convID)
	if err != nil || !ok {
		return false
	}
	return cents >= *limit
}

// truncateStepText 截断步骤摘要（契约上限 200 字）。
func truncateStepText(s string) string {
	return truncateRunes(strings.TrimSpace(s), summaryMaxRunes)
}

// i64Ptr 把毫秒数转成指针（0 表示未计时，给 nil）。
func i64Ptr(ms int64) *int64 {
	if ms <= 0 {
		return nil
	}
	return &ms
}

// requeueInterrupted 把被中断的任务放回排队：记一次中断（达到上限落
// failed），用脱离取消的 ctx 补投一条消息。
func (s *Service) requeueInterrupted(ctx context.Context, t *AgentTask, out RunOutput) {
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishWriteTimeout)
	defer cancel()
	requeued, err := s.st.RequeueInterrupted(finishCtx, t.ID, interruptMessage, s.nowFn().UTC())
	if err != nil {
		// 写不进数据库时任务留在 running，僵尸清理按「执行中断」兜底
		s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("中断任务放回排队失败，等僵尸清理兜底")
		return
	}
	if !requeued {
		// 落失败终态也把本次运行的轮数与用量带上（中断不算白跑）
		_ = s.st.SettleRunStats(finishCtx, t.ID, out.Usage, out.Rounds, nil)
		s.publishProgress(finishCtx, t.UserID, t.ID, TaskStatusFailed)
		s.logger.Info().Str("task_id", t.ID).Msg("任务中断次数已达上限，已按失败收口")
		return
	}
	// 放回排队：本次运行的轮数与用量快照照常累计；耗时已由
	// RequeueInterrupted 在清 started_at 时累加进 runtime_ms
	_ = s.st.SettleRunStats(finishCtx, t.ID, out.Usage, out.Rounds, nil)
	if err := s.publish(finishCtx, t.ID, t.UserID, t.AgentID); err != nil {
		s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("中断任务补投失败，等周期补投兜底")
	}
}

// remainingTimeOf 取本次运行的时长上限：时限减去跨恢复累计的已运行时长
// （下限 1 分钟，保证续跑至少能收个尾），不是每次恢复重置满额。
func (s *Service) remainingTimeOf(t *AgentTask) time.Duration {
	total := s.timeLimitOf(t)
	if t.RuntimeMs > 0 {
		remaining := total - time.Duration(t.RuntimeMs)*time.Millisecond
		if remaining < time.Minute {
			remaining = time.Minute
		}
		return remaining
	}
	return total
}

// timeLimitOf 取任务的时长上限（分钟 → Duration）。
func (s *Service) timeLimitOf(t *AgentTask) time.Duration {
	minutes := s.limits.DefaultTimeLimitMinutes
	if t.Constraints.TimeLimitMinutes != nil && *t.Constraints.TimeLimitMinutes > 0 {
		minutes = *t.Constraints.TimeLimitMinutes
	}
	return time.Duration(minutes) * time.Minute
}

// classifyOutcome 把无头运行的会话侧状态映射成任务状态与失败原因：
// completed 与 stopped（含轮间暂停 / 确认 / 取消停止——它们在 settleRun
// 的更早分支已收口，走到这里的 stopped 只有极小窗口的手动停止）→
// completed；timeout（时长上限截断）→ timeout；其余 → failed。
func classifyOutcome(out RunOutput) (status, result, errMsg string) {
	switch out.Status {
	case runOutcomeCompleted, runOutcomeStopped:
		return TaskStatusCompleted, out.Content, ""
	case runOutcomeTimeout:
		return TaskStatusTimeout, out.Content, timeoutMessage
	default:
		msg := out.ErrorMessage
		if msg == "" {
			msg = "执行失败，请稍后在任务详情里查看"
		}
		return TaskStatusFailed, out.Content, msg
	}
}

// usageAndCost 把无头运行的用量整理成 usage 列的 JSON 与费用（分）。
func usageAndCost(raw json.RawMessage) (json.RawMessage, *int64) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var shape struct {
		Cost string `json:"cost"`
	}
	_ = json.Unmarshal(raw, &shape)
	if c, ok := CostToCents(shape.Cost); ok {
		return raw, &c
	}
	return raw, nil
}

// headlessTitle 拼无头会话的标题：「子任务 · <目标前 20 字>」。
func headlessTitle(goal string) string {
	g := strings.TrimSpace(goal)
	if utf8.RuneCountInString(g) > titleGoalPrefixRunes {
		g = string([]rune(g)[:titleGoalPrefixRunes])
	}
	return "子任务 · " + g
}

// buildRunPrompt 拼装无头运行的用户消息：首轮是目标 + 背景 + 用户指示；
// 续跑（resume）在既有无头会话上追加一条继续执行的指示——目标回顾 +
// 全部用户指示（确认结果、放宽上限说明等都走这条通道），会话里已有的
// 历史不再重复带。
func buildRunPrompt(goal string, context, guidance *string, resume bool) string {
	var b strings.Builder
	if resume {
		b.WriteString("【继续执行】请接着上次的进度继续完成目标：")
		b.WriteString(strings.TrimSpace(goal))
		b.WriteString("\n\n已完成的工作与会话里的历史保留，不要重做已经完成的步骤。")
	} else {
		b.WriteString(strings.TrimSpace(goal))
		if context != nil && strings.TrimSpace(*context) != "" {
			b.WriteString("\n\n【背景】\n")
			b.WriteString(strings.TrimSpace(*context))
		}
	}
	if guidance != nil && strings.TrimSpace(*guidance) != "" {
		b.WriteString("\n\n【用户指示】\n")
		b.WriteString(strings.TrimSpace(*guidance))
	}
	return b.String()
}

// maybeOverviewStep 收尾写一条结果总览步骤：只在没有任何步骤时兜底
// （实时步骤自任务模式起占满步骤列表；全空说明执行没走任务模式或步骤
// 全部写失败，给界面一个最低限度的结果展示）。(task_id, seq) 唯一键保证
// 重复路径不会写出第二条。
func (s *Service) maybeOverviewStep(ctx context.Context, t *AgentTask, status, result, errMsg string) {
	if n, err := s.st.CountSteps(ctx, t.ID); err == nil && n > 0 {
		return
	}
	title := "任务完成"
	stepStatus := StepStatusDone
	summary := result
	switch status {
	case TaskStatusTimeout:
		title, stepStatus, summary = "任务超时", StepStatusFailed, errMsg
	case TaskStatusFailed:
		title, stepStatus, summary = "任务失败", StepStatusFailed, errMsg
	case TaskStatusCompleted:
		// completed：结果摘要进 output_summary
	default:
		title, stepStatus, summary = "任务结束", StepStatusSkipped, errMsg
	}
	step := TaskStep{
		ID:            idgen.NewID(),
		TaskID:        t.ID,
		Seq:           overviewSeq,
		Type:          StepTypeMessage,
		Title:         title,
		InputSummary:  strPtrOf(truncateUTF8(strings.TrimSpace(t.Goal), summaryMaxRunes)),
		OutputSummary: strPtrOf(truncateUTF8(strings.TrimSpace(summary), summaryMaxRunes)),
		Status:        stepStatus,
		CreatedAt:     s.nowFn().UTC(),
	}
	if _, err := s.st.InsertStep(ctx, &step); err != nil {
		s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("结果总览步骤写入失败")
	}
}

// reportStatusFor 定稿汇报状态：创建时没有关联会话直接 skipped；有关联
// 会话保持 pending——会话已删除的由汇报落点解析兜到主对话（与提醒同一
// 做法），不再因会话消失吞掉汇报。
func (s *Service) reportStatusFor(_ context.Context, t *AgentTask) string {
	if t.ConversationID == nil || *t.ConversationID == "" {
		return ReportStatusSkipped
	}
	return ReportStatusPending
}

// truncateUTF8 按 rune 截断后再按字节兜底（结果列截到 64 KiB）。
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return truncateRunes(s, limit/4)
}

// truncateRunes 按 rune 截断到 limit。
func truncateRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	rs := []rune(s)
	return string(rs[:limit])
}
