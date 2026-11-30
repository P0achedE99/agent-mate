// worker.go 是自动化在 Worker 进程里的执行链路（规划书 M3 第二棒）：
//
//	调度器（周期任务 automation.schedule，30 秒一轮，带补跑）：
//	  1. 到期扫描：取 enabled 且 next_run_at 到期的定时自动化（上限 100），
//	     逐条「比较并交换推进 next_run_at + 建运行记录」（同一事务；条件
//	     不命中说明自动化已被删除/停用/改期，本轮跳过不建记录）；停机错过
//	     的（过期超 10 分钟）建 skipped 记录、只推进不入队；触发前查每日
//	     自动运行上限（skipped 不计），超出建 skipped 记录；入队消息发布
//	     失败不回滚——记录留在 queued，由补投机制重投。
//	  2. 补投：把「queued 且创建超过 2 分钟」的记录重新发布到队列
//	     （覆盖消息丢失；记录保持 queued，不重复建）。
//	  3. 僵尸清理：running 超过 10 分钟的记录标为 failed「执行中断」
//	     （Worker 崩溃留下来的），补上 notify 与 action_results，并发结束事件。
//	消费者（agentmate.automation.run 队列）：
//	  同时运行上限预检 → 认领（queued→running 原子条件更新，内置同上限
//	  复核，重复投递天然幂等）→ webhook 运行从补投缓存取回 payload →
//	  无头运行智能体（120 秒上限，超时标 timeout）→ 写回结果（0 行说明
//	  已被清理收口，不再执行动作与发事件）→ 按顺序执行动作 → 发结束
//	  事件 → 修剪运行记录历史（连带删被修剪运行的归档会话）。
//	  认领成功后的读取故障一律按失败收口，不返回错误给框架（重投只会
//	  让记录卡在 running）。
//
// 整条链路对重复投递与进程重启幂等：状态推进全部是条件更新。
package automation

import (
	"context"
	"encoding/json"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 调度与清理的提示文案（运行记录的 error_message）。
const (
	missedMessage  = "停机期间错过，未执行"
	dailyMessage   = "已达到每日自动运行上限"
	reapedMessage  = "执行中断"
	runnerMissing  = "运行器未配置，服务暂不可用"
	convIDNotFound = "自动化不存在或已删除"
)

// RunSchedulePass 是调度器的一轮（周期任务 automation.schedule 的任务体）：
// 到期触发 → 补投 → 僵尸清理。单轮内的错误不中断整轮：单条自动化的失败
// 只记日志，下一轮照常处理。
func (s *Service) RunSchedulePass(ctx context.Context) error {
	now := s.nowFn().UTC()
	due, err := s.st.ListDue(ctx, now, scheduleScanLimit)
	if err != nil {
		return errs.ErrInternal.WithDetail("查询到期的自动化失败: " + err.Error())
	}
	for i := range due {
		s.triggerDue(ctx, &due[i], now)
	}
	if err := s.requeueStale(ctx, now); err != nil {
		s.logger.Warn().Err(err).Msg("补投滞留运行失败")
	}
	if err := s.reapZombies(ctx, now); err != nil {
		s.logger.Warn().Err(err).Msg("清理中断的运行失败")
	}
	return nil
}

// triggerDue 处理一条到期的定时自动化：决定建 queued 还是 skipped 记录，
// 与 next_run_at 的推进放进同一事务，然后发布运行消息。推进是比较并交换
// （0 行 = 自动化已被删除/停用/改期）：不建记录、本轮跳过。发布失败不
// 回滚：记录已在库（queued），补投机制会重投。
func (s *Service) triggerDue(ctx context.Context, a *Automation, now time.Time) {
	var run *AutomationRun
	switch {
	case now.Sub(derefTime(a.NextRunAt)) > missedWindow:
		// 停机错过：只记账（skipped）与推进，不执行——过期的时刻没有执行
		// 价值（如「每天 9 点」的服务器到 13 点才起来），补跑一轮旧时刻
		// 的输出对用户没有意义
		run = s.newRun(a, RunStatusSkipped)
		run.ErrorMessage = strPtrOf(missedMessage)
		s.logger.Info().Str("automation_id", a.ID).Str("run_id", run.ID).
			Dur("overdue", now.Sub(derefTime(a.NextRunAt))).Msg("定时自动化停机期间错过，记为跳过")
	case s.dailyLimitReached(ctx, a, now):
		run = s.newRun(a, RunStatusSkipped)
		run.ErrorMessage = strPtrOf(dailyMessage)
	default:
		run = s.newRun(a, RunStatusQueued)
	}
	// once 触发器没有「下一次」：推进值给 nil（next_run_at 清空），自动停用
	// 由 AdvanceWithRun 与推进同一事务落库
	next := (*time.Time)(nil)
	if a.Trigger.Type == TriggerSchedule {
		next = s.computeNextRunValue(a.Trigger.Cron, now)
	}
	advanced, err := s.st.AdvanceWithRun(ctx, a, run, next)
	if err != nil {
		s.logger.Error().Err(err).Str("automation_id", a.ID).
			Msg("定时自动化触发推进失败，等待下一轮")
		return
	}
	if !advanced {
		// 条件未命中：ListDue 之后用户删除/停用了自动化或改了 cron——
		// 不建孤儿记录，旧 cron 的下一次时刻也不得覆盖用户刚改的新值
		s.logger.Info().Str("automation_id", a.ID).
			Msg("自动化已删除、停用或改期，本轮不触发")
		return
	}
	if run.Status != RunStatusQueued {
		// skipped：不入队，也不会经过消费者的修剪路径，这里顺手修剪一次
		// 历史（skipped 记录只增不减会把上限外的会话一直留着）
		s.trimRunHistory(ctx, a.ID, a.UserID)
		return
	}
	if err := s.publishRunMessage(ctx, run, a.ID, a.UserID, RunTriggerSchedule, nil); err != nil {
		// 发布失败不回滚：记录保持 queued，补投在两分钟后重投
		s.logger.Warn().Err(err).Str("run_id", run.ID).Msg("定时运行入队失败，等待补投")
	}
}

// dailyLimitReached 判断该用户本自然日（UTC+8）的定时触发次数已达上限。
// 查询失败按未达上限处理（宁多勿漏：多跑受同时运行上限与历史修剪约束，
// 漏跑用户无感知渠道），并记一条警告。
func (s *Service) dailyLimitReached(ctx context.Context, a *Automation, now time.Time) bool {
	n, err := s.st.CountScheduledRunsSince(ctx, a.UserID, utc8DayStartUTC(now))
	if err != nil {
		s.logger.Warn().Err(err).Str("user_id", a.UserID).Msg("查询每日运行次数失败，本轮按未达上限处理")
		return false
	}
	return n >= dailyScheduledLimit
}

// computeNextRunValue 推进用：按当前时间算下一次触发时刻。表达式再也算
// 不出时刻时清除 next_run_at（nil），自动化不再被调度扫描到（用户改回
// 合法表达式或重新启用时会重算）。
func (s *Service) computeNextRunValue(cron string, now time.Time) *time.Time {
	next, ok := NextRunAfter(cron, now)
	if !ok {
		return nil
	}
	t := next.UTC()
	return &t
}

// newRun 建一条运行记录（ID 由应用层生成，入队时间取当前时间）。
func (s *Service) newRun(a *Automation, status string) *AutomationRun {
	return &AutomationRun{
		ID:           idgen.NewID(),
		AutomationID: a.ID,
		UserID:       a.UserID,
		Status:       status,
		TriggerType:  RunTriggerSchedule,
		CreatedAt:    s.nowFn().UTC(),
	}
}

// publishRunMessage 把一条运行消息发布到队列。
func (s *Service) publishRunMessage(ctx context.Context, run *AutomationRun, automationID, userID, triggerType string, payload []byte) error {
	if s.mq == nil {
		return errs.ErrServiceDirty.WithDetail("消息生产者未配置")
	}
	msg, err := json.Marshal(RunMessage{
		RunID:        run.ID,
		AutomationID: automationID,
		UserID:       userID,
		TriggerType:  triggerType,
		Payload:      payload,
	})
	if err != nil {
		return errs.ErrInternal.WithDetail("运行消息序列化失败: " + err.Error())
	}
	return s.mq.Publish(ctx, RunQueue, msg)
}

// requeueStale 补投：把滞留 queued 且创建超过 requeueAfter 的运行重新发布
// 到队列（覆盖「记录已建但消息丢失」的窗口）。重投消息不带 payload——
// webhook 触发的 payload 在入队时已按 run ID 存进补投缓存（TTL 24 小时），
// 消费时从这里取回（被并发上限挡下的运行正是走补投重试的常规路径）。
func (s *Service) requeueStale(ctx context.Context, now time.Time) error {
	stale, err := s.st.ListQueuedRunsOlderThan(ctx, now.Add(-requeueAfter), requeueLimit)
	if err != nil {
		return err
	}
	for i := range stale {
		run := &stale[i]
		if err := s.publishRunMessage(ctx, run, run.AutomationID, run.UserID, run.TriggerType, nil); err != nil {
			s.logger.Warn().Err(err).Str("run_id", run.ID).Msg("补投运行消息失败")
			continue
		}
		s.logger.Info().Str("run_id", run.ID).Msg("滞留的运行已重新入队（补投）")
	}
	return nil
}

// reapZombies 僵尸清理：running 超过 zombieAfter 的记录按「执行中断」标为
// 失败（Worker 崩溃后再也不会有人写回它们），补上与正常失败一致的收尾：
// notify 动作照发（用户能从通知得知中断）、action_results 写回（其余动作
// 各记一条「未执行」）、结束事件照发。
func (s *Service) reapZombies(ctx context.Context, now time.Time) error {
	zombies, err := s.st.ListRunningRunsOlderThan(ctx, now.Add(-zombieAfter), reapLimit)
	if err != nil {
		return err
	}
	for i := range zombies {
		z := &zombies[i]
		ok, err := s.st.ReapRun(ctx, z.ID, reapedMessage, now)
		if err != nil {
			s.logger.Warn().Err(err).Str("run_id", z.ID).Msg("清理中断的运行失败")
			continue
		}
		if ok {
			s.finishReapedRun(ctx, z)
			s.publishCompletionBestEffort(ctx, z, RunStatusFailed, "")
		}
	}
	return nil
}

// finishReapedRun 僵尸清理的收尾配套：与正常失败路径的动作语义一致——
// 结果通知照发（中断也进收件箱），其余动作不执行但各记一条结果，避免
// 「终态记录没有 action_results」的缺口。与迟到写回的互斥由 FinishRun /
// SaveActionResults 的条件更新保证（清理器先到则动作路径的写回 0 行被跳过）。
func (s *Service) finishReapedRun(ctx context.Context, z *AutomationRun) {
	a, err := s.st.GetByID(ctx, z.UserID, z.AutomationID)
	if err != nil || a == nil {
		return // 自动化已删除：无从得知动作配置与名称，记录本身已落终态
	}
	// 中断也按终态通知（正文取失败原因「执行中断」，与正常失败同文案）
	s.notifyRunFinished(ctx, a, z, "", reapedMessage)
	s.deliverRunToConversation(ctx, a, z, "", reapedMessage)
	var results ActionResults
	for _, act := range a.Actions {
		switch act.Type {
		case ActionNotify:
			// 通知已无条件发过（见 runActions 的同款处理），只补结果记录
			results = append(results, ActionResult{Type: ActionNotify, OK: true})
		default:
			results = append(results, ActionResult{Type: act.Type, Error: "运行中断，动作未执行"})
		}
	}
	if len(results) > 0 {
		if err := s.st.SaveActionResults(ctx, z.ID, results); err != nil {
			s.logger.Warn().Err(err).Str("run_id", z.ID).Msg("中断运行的动作结果写回失败")
		}
	}
}

// HandleRunDelivery 是 agentmate.automation.run 的消费函数（registry 适配
// amqp.Delivery 后调用）。返回 nil 表示确认消息；返回错误进入框架的
// 重试/死信流程（只用于数据库等暂时性故障，且仅限认领之前——认领成功后
// 一律本地收口，见 failClaimedRun）。
func (s *Service) HandleRunDelivery(ctx context.Context, body []byte) error {
	var msg RunMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		// 毒消息：解析不了的内容重试也不会成功，记警告后确认丢弃
		s.logger.Warn().Msg("自动化运行消息不是合法 JSON，已丢弃")
		return nil
	}
	if msg.RunID == "" || msg.AutomationID == "" || msg.UserID == "" {
		s.logger.Warn().Msg("自动化运行消息缺关键字段，已丢弃")
		return nil
	}
	// 保护③的前置：同时运行上限在认领之前查——认领是状态推进，超限的
	// 记录要保持 queued 原状（不执行也不退回），由补投机制稍后重试
	n, err := s.st.CountRunningRuns(ctx, msg.UserID)
	if err != nil {
		return errs.ErrInternal.WithDetail("检查同时运行上限失败: " + err.Error())
	}
	if n >= maxConcurrentRuns {
		s.logger.Info().Str("user_id", msg.UserID).Str("run_id", msg.RunID).
			Msg("同时运行已达上限，本次运行保持排队")
		return nil
	}
	// 1. 认领：条件更新只在仍是 queued 且 running 数低于上限时生效——重复
	//    投递只有一方成功（幂等的关键一步）；advisory lock 把同一用户的
	//    认领串行化，预检与认领之间没有越限竞态
	claimed, err := s.st.ClaimRun(ctx, msg.RunID, msg.UserID, s.nowFn().UTC(), maxConcurrentRuns)
	if err != nil {
		return errs.ErrInternal.WithDetail("认领运行记录失败: " + err.Error())
	}
	if !claimed {
		return nil
	}
	// 认领成功后不再向上返回错误：此时重投只会因记录已不是 queued 而被
	// 确认丢弃，返回错误只会让记录卡在 running（占用并发名额、手动重跑
	// 得 409），所以后续读取故障都按失败收口
	run, err := s.st.GetRun(ctx, msg.RunID)
	if err != nil {
		return s.failClaimedRun(ctx, msg, "查询运行记录失败", err)
	}
	if run == nil {
		s.logger.Warn().Str("run_id", msg.RunID).Msg("已认领的运行记录不存在，跳过执行")
		return nil
	}
	// 2. 加载自动化；已删除（级联失败的极小窗口）按失败收口。不通知：
	//    自动化已删除，无从拼标题与归属的收件箱项
	a, err := s.st.GetByID(ctx, msg.UserID, msg.AutomationID)
	if err != nil {
		return s.failClaimedRun(ctx, msg, "查询自动化失败", err)
	}
	if a == nil {
		written := s.finishRun(ctx, run, RunStatusFailed, "", convIDNotFound, nil, "")
		if written {
			s.publishCompletionBestEffort(ctx, run, RunStatusFailed, "")
		}
		return nil
	}
	// 3. webhook 触发的运行：优先取消息里的 payload，没有则从补投缓存取回；
	//    两处都没有说明触发数据已丢失，按失败收口且不执行任何动作（终态
	//    通知照发——失败原因要进收件箱）
	payload := msg.Payload
	if run.TriggerType == RunTriggerWebhook {
		payload = s.restoreWebhookPayload(ctx, run.ID, payload)
		if len(payload) == 0 {
			written := s.finishRun(ctx, run, RunStatusFailed, "", payloadLostMessage, nil, "")
			if written {
				s.notifyRunFinished(ctx, a, run, "", payloadLostMessage)
				s.deliverRunToConversation(ctx, a, run, "", payloadLostMessage)
				s.publishCompletionBestEffort(ctx, run, RunStatusFailed, "")
				s.trimRunHistory(ctx, run.AutomationID, run.UserID)
			}
			return nil
		}
	}
	// 4. 无头运行 + 写回 + 动作 + 事件
	s.executeAndFinish(ctx, a, run, buildRunPrompt(a.Prompt, run.TriggerType, payload, payloadNonce()))
	return nil
}

// failClaimedRun 认领成功后的读取故障按失败收口：把运行记为失败并发结束
// 事件，然后确认消息。只有「失败本身写不进数据库」时才返回错误（框架重
// 试 + 僵尸清理是最后的兜底）。
func (s *Service) failClaimedRun(ctx context.Context, msg RunMessage, detail string, cause error) error {
	s.logger.Warn().Err(cause).Str("run_id", msg.RunID).Msg(detail)
	now := s.nowFn().UTC()
	r := &AutomationRun{
		ID:           msg.RunID,
		AutomationID: msg.AutomationID,
		UserID:       msg.UserID,
		Status:       RunStatusFailed,
		ErrorMessage: strPtrOf(hookUnavailableMessage),
		FinishedAt:   &now,
	}
	written, err := s.st.FinishRun(ctx, msg.RunID, r)
	if err != nil {
		return errs.ErrInternal.WithDetail("运行失败收口写回失败: " + err.Error())
	}
	if written {
		// 终态通知尽力而为：数据库故障可能连带自动化也读不到，读不到就
		// 放弃（运行记录本身已落终态，用户可从运行记录列表得知）
		if a, aerr := s.st.GetByID(ctx, msg.UserID, msg.AutomationID); aerr == nil && a != nil {
			s.notifyRunFinished(ctx, a, r, "", hookUnavailableMessage)
			s.deliverRunToConversation(ctx, a, r, "", hookUnavailableMessage)
		}
		s.publishCompletionBestEffort(ctx, r, RunStatusFailed, "")
	}
	return nil
}

// restoreWebhookPayload 取回 webhook 运行的 payload：优先消息自带（原路径
// 与重复投递都完整），缺失时从补投缓存按 run ID 取回（入队时写入，TTL
// 24 小时，取回后顺手清理）。都取不到返回 nil，由调用方按失败收口。
func (s *Service) restoreWebhookPayload(ctx context.Context, runID string, inline []byte) []byte {
	if len(inline) > 0 {
		return inline
	}
	if s.payloads == nil {
		return nil
	}
	raw, err := s.payloads.Load(ctx, payloadKey(runID))
	if err != nil {
		s.logger.Warn().Err(err).Str("run_id", runID).Msg("webhook payload 补投缓存读取失败")
		return nil
	}
	if len(raw) > 0 {
		if err := s.payloads.Delete(ctx, payloadKey(runID)); err != nil {
			s.logger.Warn().Err(err).Str("run_id", runID).Msg("webhook payload 补投缓存清理失败")
		}
	}
	return raw
}

// trimRunHistory 修剪运行记录历史（每个自动化只保留最近 runHistoryKeep 条），
// 并把被修剪运行的归档会话经窄接口一并删掉（动作里的「查看完整回答」只对
// 保留的记录有效）。修剪失败只记警告，不影响结果。
func (s *Service) trimRunHistory(ctx context.Context, automationID, userID string) {
	trimmed, err := s.st.TrimRuns(ctx, automationID, runHistoryKeep)
	if err != nil {
		s.logger.Warn().Err(err).Str("automation_id", automationID).Msg("修剪运行记录失败")
		return
	}
	if s.conversations == nil {
		return
	}
	for _, r := range trimmed {
		if r.ConversationID == nil || *r.ConversationID == "" {
			continue
		}
		if err := s.conversations.DeleteArchived(ctx, userID, *r.ConversationID); err != nil {
			s.logger.Warn().Err(err).Str("conversation_id", *r.ConversationID).
				Msg("删除被修剪运行的会话失败")
		}
	}
}

// executeAndFinish 执行一轮：无头运行智能体 → 写回结果（状态、输出、用量、
// 会话、结束时间）→ 按顺序执行动作并写回结果 → 发结束事件 → 修剪历史。
// 运行器未接线按「服务暂不可用」记为失败；无头运行返回错误（如渠道未配置）
// 同样按失败收口——动作与事件照常走，用户能从通知得知失败原因。
func (s *Service) executeAndFinish(ctx context.Context, a *Automation, run *AutomationRun, prompt string) {
	var status, output, errMsg, convID string
	var usage json.RawMessage
	switch {
	case s.runner == nil:
		// 运行器未接线（装配缺失）：按「服务暂不可用」收口，动作与事件照常
		status, errMsg = RunStatusFailed, runnerMissing
	default:
		out, err := s.runner.RunHeadless(ctx, a.UserID, RunInput{
			AgentID:        a.AgentID,
			Title:          headlessTitle(a.Name),
			Prompt:         prompt,
			Headless:       true,
			Timeout:        headlessTimeout,
			UntrustedInput: run.TriggerType == RunTriggerWebhook,
		})
		if err != nil {
			// 无头运行的入参错误（智能体不存在、渠道未配置等）按失败收口；
			// 用户文案取业务错误给用户的说明，不带上游内部细节
			status, errMsg = RunStatusFailed, errs.From(err).UserMsg
		} else {
			status = runStatusOf(out.Status)
			output, errMsg = out.Content, out.ErrorMessage
			usage, convID = usageJSON(out.Usage), out.ConversationID
		}
	}
	if !s.finishRun(ctx, run, status, output, errMsg, usage, convID) {
		// 写回 0 行：僵尸清理已把记录按「执行中断」收口（条件更新挡下迟到
		// 写回）。清理器已发过失败事件，这里不再执行动作与发事件——否则
		// 与已发的中断事件自相矛盾
		s.logger.Info().Str("run_id", run.ID).Msg("运行结果写回 0 行（已被清理收口），跳过动作与事件")
		return
	}
	// 终态无条件发一条结果通知进收件箱（自动化结果全部进收件箱的口径；
	// notify 动作不再重复发）。动作在结果写回之后执行；结果数组单独写回
	s.notifyRunFinished(ctx, a, run, output, errMsg)
	s.deliverRunToConversation(ctx, a, run, output, errMsg)
	results := s.runActions(ctx, a, run, output, errMsg)
	if err := s.st.SaveActionResults(ctx, run.ID, results); err != nil {
		s.logger.Warn().Err(err).Str("run_id", run.ID).Msg("动作结果写回失败")
	}
	s.publishCompletionBestEffort(ctx, run, status, output)
	s.trimRunHistory(ctx, a.ID, a.UserID)
}

// finishRun 写回运行结果并刷新本地副本，返回是否写回了行。仅当记录仍是
// running 时生效：僵尸清理已标「执行中断」的迟到写回不覆盖终态（幂等），
// 0 行时调用方不得执行动作与发事件。finishedAt 由服务时钟给出，耗时从
// started_at 起算。
func (s *Service) finishRun(ctx context.Context, run *AutomationRun, status, output, errMsg string, usage json.RawMessage, conversationID string) bool {
	now := s.nowFn().UTC()
	r := &AutomationRun{
		Status:     status,
		Output:     truncateUTF8(output, maxOutputBytes),
		Usage:      JSONRaw(usage),
		FinishedAt: &now,
	}
	if errMsg != "" {
		r.ErrorMessage = strPtrOf(errMsg)
	}
	if conversationID != "" {
		r.ConversationID = strPtrOf(conversationID)
	}
	if run.StartedAt != nil {
		ms := now.Sub(*run.StartedAt).Milliseconds()
		if ms < 0 {
			ms = 0
		}
		r.DurationMs = &ms
	}
	written, err := s.st.FinishRun(ctx, run.ID, r)
	if err != nil {
		s.logger.Error().Err(err).Str("run_id", run.ID).Msg("运行结果写回失败")
		return false
	}
	if !written {
		return false
	}
	// 回写本地副本：动作与事件路径要读 status / conversation_id
	run.Status = status
	run.Output = r.Output
	run.ErrorMessage = r.ErrorMessage
	run.Usage = r.Usage
	run.ConversationID = r.ConversationID
	run.FinishedAt = r.FinishedAt
	run.DurationMs = r.DurationMs
	return true
}

// ---- 小工具 ----

// derefTime 安全解引用时间指针（nil 取零值）。
func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// strPtrOf 把非空串转成指针（空串给 nil，避免写出空字符串列）。
func strPtrOf(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// usageJSON 把无头运行的用量整理成运行记录 usage 列的 JSON；空用量给 nil
// （写 NULL，契约「未回填为 null」）。
func usageJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}
