package todo

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 到期投递的口径（任务简报「到期投递」、规划书 3.5「提醒的可靠性」）：
//   - 每 10 秒一轮，领取条件用 SQL 条件更新，多实例安全；
//   - 领取超过 5 分钟没结束的由同一任务释放（实例崩溃的兜底）；
//   - now - remind_at 超过 10 分钟视为「错过」（Worker 停过或用户离线积压）；
//   - 失败按 1、5、15、60 分钟退避，最多 5 次，超过后不再自动重试；
//   - Notifier 未接线时投递记为失败（走重试），不丢任务。
const (
	// deliveryBatchLimit 是单轮投递的任务数上限：周期任务 10 秒一轮，
	// 单轮积压过多时宁可分几轮吃完，也避免一轮跑太久被超时掐掉。
	deliveryBatchLimit = 100
	// claimStaleAfter 是领取超时的判定阈值。
	claimStaleAfter = 5 * time.Minute
	// missedAfter 是「错过」的判定阈值：超过它补发时标记 missed=true。
	missedAfter = 10 * time.Minute
	// maxDeliveryAttempts 是自动重试的总次数上限（含第一次）。
	maxDeliveryAttempts = 5
)

// deliveryBackoffs 是失败后的重试间隔表：第 n 次失败后等
// deliveryBackoffs[n-1] 再试；表只有 4 项，第 5 次失败不再重试。
var deliveryBackoffs = [maxDeliveryAttempts - 1]time.Duration{
	1 * time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	60 * time.Minute,
}

// NotificationIn 是投递给通知模块的一条通知。字段按窄接口的最小需要
// 声明，notify 模块由另一个并行任务实现，经装配层适配本接口。
type NotificationIn struct {
	Type  string         // 通知类型，提醒固定 reminder_due
	Title string         // 标题
	Body  string         // 正文
	Data  map[string]any // 附加数据（task_id、due_at、missed）
}

// Notifier 是本模块向通知模块声明的窄接口：给用户发一条站内通知。
// 实现由装配层适配（notify 模块并行开发中，接线由编排者汇合时完成）。
type Notifier interface {
	Notify(ctx context.Context, userID string, in NotificationIn) error
}

// notificationTypeReminder 是提醒类通知的 type 值。
const notificationTypeReminder = "reminder_due"

// MaxNotifyTitleRunes 是投递前通知标题的长度上限（按 rune 计）。与通知模块
// 自己的上限（notify.MaxTitleLen = 200）一致：任务标题允许 200 字，通知
// 标题是「提醒：」+ 任务标题，198 字以上的任务必然超限、提醒永远发不出去
// （退避重试耗尽后放弃），所以投递前先裁掉。registry 包的测试钉住两边同步。
const MaxNotifyTitleRunes = 200

// RunDeliveryPass 是周期任务的一轮：释放超时领取 → 领取到期任务 →
// 逐条投递。返回错误只影响日志（app.Job 的语义），下一轮照常进行。
func (s *Service) RunDeliveryPass(ctx context.Context) error {
	now := s.now().UTC()
	// 1. 释放领取超过 5 分钟还没结束的任务（领取实例崩溃的兜底）
	if n, err := s.st.ReleaseStuckClaims(ctx, now.Add(-claimStaleAfter)); err != nil {
		s.logger.Warn().Err(err).Msg("释放超时领取标记失败")
	} else if n > 0 {
		s.logger.Info().Int64("count", n).Msg("释放了超时未结束的投递领取")
	}
	// 2. 找出到期任务并逐条领取投递
	ids, err := s.st.ListDueIDs(ctx, now, deliveryBatchLimit)
	if err != nil {
		return err
	}
	for _, id := range ids {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if err := s.deliverOne(ctx, id, now); err != nil {
			s.logger.Warn().Err(err).Str("task_id", id).Msg("投递单条任务失败")
		}
	}
	return nil
}

// deliverOne 领取并投递一条到期任务。领取是条件更新：没抢到（被别的
// 实例领走或状态已变）直接跳过。
func (s *Service) deliverOne(ctx context.Context, id string, now time.Time) error {
	ok, err := s.st.ClaimDelivery(ctx, id, now)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	// 领取时间用领取时的值（ClaimDelivery 写入的 now）作为所有权凭据，
	// 成功/失败的回写都以「标记仍等于它」为条件
	t, err := s.st.GetByIDAny(ctx, id)
	if err != nil {
		_ = s.releaseQuietly(ctx, id, now)
		return err
	}
	// 投递前再检查一次状态：领取后任务被完成/取消的跳过（简报第 6 点）
	if t == nil || t.Status != StatusPending {
		_ = s.releaseQuietly(ctx, id, now)
		return nil
	}
	// Notifier 未接线：记为失败走重试，不丢任务
	if s.notify == nil {
		return s.recordFailure(ctx, id, now, t.DeliveryAttempts+1, nil)
	}
	missed := now.Sub(*t.RemindAt) > missedAfter
	in := NotificationIn{
		Type:  notificationTypeReminder,
		Title: truncateRunes("提醒："+t.Title, MaxNotifyTitleRunes),
		Body:  t.Notes,
		Data: map[string]any{
			"task_id": t.ID,
			"due_at":  formatTimePtr(t.DueAt),
			"missed":  missed,
		},
	}
	if err := s.notify.Notify(ctx, t.UserID, in); err != nil {
		// 失败原因带进日志：不带原因的失败日志无法区分是通知模块校验拒绝
		// 还是上游抖动，排查时只能靠猜
		return s.recordFailure(ctx, id, now, t.DeliveryAttempts+1, err)
	}
	// 站内通知成功后再把提醒送回对话（T1）：投递成败以站内通知为准，主动
	// 消息失败只记日志、不触发重试（幂等键保证重试路径也不重复落消息）
	s.postReminderToConversation(ctx, t, now, missed)
	return s.recordSuccess(ctx, t, now)
}

// recordSuccess 记一次成功投递：推进计数与最近投递时间；重复任务算出
// 下一轮的 remind_at 与 due_at（保持原来的提前量），仍在规则范围内就
// 写回并置回 scheduled，超出范围保持 sent 不再排期。
func (s *Service) recordSuccess(ctx context.Context, t *Task, now time.Time) error {
	t.DeliveredCount++
	delivered := now
	t.LastDeliveredAt = &delivered
	t.DeliveryAttempts = 0
	t.NextAttemptAt = nil
	t.DeliveryClaimedAt = nil
	t.DeliveryStatus = DeliverySent
	if t.RepeatRule != nil && t.RemindAt != nil {
		if next, ok := t.RepeatRule.NextAfter(*t.RemindAt, t.DeliveredCount); ok {
			// 保持原来的提前量：due_at 与 remind_at 的差值不变
			if t.DueAt != nil {
				lead := t.DueAt.Sub(*t.RemindAt)
				nd := next.Add(lead)
				t.DueAt = &nd
			}
			nr := next
			t.RemindAt = &nr
			t.DeliveryStatus = DeliveryScheduled
		}
	}
	if err := s.st.MarkSent(ctx, t, now); err != nil {
		return err
	}
	if t.DeliveryStatus == DeliveryScheduled {
		s.logger.Info().Str("task_id", t.ID).Time("next_remind_at", *t.RemindAt).
			Msg("提醒已投递，重复任务已排期下一轮")
	} else {
		s.logger.Info().Str("task_id", t.ID).Msg("提醒已投递")
	}
	return nil
}

// recordFailure 记一次失败投递：按退避表写下次重试时间；达到上限后
// next_attempt_at 置 NULL（不再自动重试，等用户 snooze 或改时间）。
// cause 是投递失败的原因（可为 nil），进日志帮助定位。
func (s *Service) recordFailure(ctx context.Context, id string, now time.Time, attempts int, cause error) error {
	var next *time.Time
	if attempts < maxDeliveryAttempts {
		n := now.Add(deliveryBackoffs[attempts-1])
		next = &n
	}
	if err := s.st.MarkFailed(ctx, id, now, attempts, next); err != nil {
		return err
	}
	log := s.logger.Warn().Str("task_id", id).Int("attempts", attempts)
	if cause != nil {
		log = log.Str("reason", cause.Error())
	}
	if next == nil {
		log.Msg("提醒投递失败且重试次数已达上限，等待用户手动处理")
	} else {
		log.Time("next_attempt_at", *next).Msg("提醒投递失败，按退避重试")
	}
	return nil
}

// releaseQuietly 清领取标记，失败只记日志（下一轮的超时释放会兜底）。
func (s *Service) releaseQuietly(ctx context.Context, id string, claimedAt time.Time) error {
	if err := s.st.ReleaseClaim(ctx, id, claimedAt); err != nil {
		s.logger.Warn().Err(err).Str("task_id", id).Msg("清理领取标记失败，等超时释放兜底")
		return err
	}
	return nil
}

// formatTimePtr 输出 RFC3339 字符串（带时区），nil 输出 nil。
func formatTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Format(time.RFC3339)
}

// ---- 提醒回到对话（T1 第一棒） ----

// cnZone 是提醒文案与卡片时间的展示时区（固定 UTC+8）：与对话模块工具
// 结果、记账月份归属同一口径，固定偏移不依赖 IANA 数据。
var cnZone = time.FixedZone("UTC+8", 8*60*60)

// reminderCardActions 是提醒卡片建议按钮的固定清单：完成、推迟 1 小时、
// 推迟到明天同一时刻。动作走待办模块的现有接口（见契约 ReminderCard）。
var reminderCardActions = []string{"complete", "snooze_1h", "snooze_tomorrow"}

// postReminderToConversation 把一条到点提醒作为主动消息送回对话：优先回到
// 创建该待办的会话，会话没了（已删或已归档）落到用户的主对话（没有会顺手
// 建一个）。网关未接线时跳过；失败只记 Warn——站内通知已经发成功了，主动
// 消息不触发投递重试，同一轮重试的幂等由 DedupeKey（任务 + 本次提醒时刻
// 的毫秒时间戳）兜底。重复任务每次到点的 remind_at 不同，键自然不同。
func (s *Service) postReminderToConversation(ctx context.Context, t *Task, now time.Time, missed bool) {
	if s.proactive == nil {
		return
	}
	source := ""
	if t.SourceConversationID != nil {
		source = *t.SourceConversationID
	}
	in := ProactiveMessage{
		ConversationID: source,
		Content:        reminderContent(t, now, missed),
		Card: map[string]any{
			"type":    "reminder",
			"task_id": t.ID,
			"title":   t.Title,
			"due_at":  formatTimePtr(t.DueAt),
			"repeat":  t.RepeatRule != nil,
			"missed":  missed,
			"actions": reminderCardActions,
		},
		DedupeKey: fmt.Sprintf("reminder:%s:%d", t.ID, t.RemindAt.UnixMilli()),
	}
	if err := s.proactive.Post(ctx, t.UserID, in); err != nil {
		s.logger.Warn().Str("task_id", t.ID).Str("detail", errs.From(err).Detail()).
			Msg("提醒送回对话失败（站内通知已成功，不重试）")
	}
}

// reminderContent 组装提醒的固定模板正文（不走模型）。错过超过 10 分钟的
// 补发改用「错过的提醒」并带上原定时间；有备注时换行附上。
func reminderContent(t *Task, now time.Time, missed bool) string {
	var b strings.Builder
	if missed {
		b.WriteString("⏰ 错过的提醒：" + t.Title + "（原定 " + friendlyTime(*t.RemindAt, now) + "）")
	} else {
		b.WriteString("⏰ 提醒：" + t.Title)
	}
	if n := strings.TrimSpace(t.Notes); n != "" {
		b.WriteString("\n" + n)
	}
	return b.String()
}

// friendlyTime 把时刻渲染成人话（固定 UTC+8）：今天的说「今天 15:04」，
// 明天的说「明天 07:00」，更远的按「11月29日 07:00」（跨年带年份）。
// 提醒文案面向用户阅读，ISO-8601 不如相对说法直观；时区口径与工具结果
// 一致，不再另标时区。
func friendlyTime(t, now time.Time) string {
	t, nt := t.In(cnZone), now.In(cnZone)
	hm := t.Format("15:04")
	today := time.Date(nt.Year(), nt.Month(), nt.Day(), 0, 0, 0, 0, cnZone)
	switch days := int(t.Sub(today).Hours() / 24); {
	case t.Before(today):
		if t.Year() == nt.Year() {
			return t.Format("1月2日 ") + hm
		}
		return t.Format("2006年1月2日 ") + hm
	case days == 0:
		return "今天 " + hm
	case days == 1:
		return "明天 " + hm
	case t.Year() == nt.Year():
		return t.Format("1月2日 ") + hm
	default:
		return t.Format("2006年1月2日 ") + hm
	}
}
