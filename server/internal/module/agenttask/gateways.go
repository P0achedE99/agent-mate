// gateways.go 是子 agent 任务第二棒（实时进度 / 敏感确认 / 终态汇报）声明
// 的跨模块窄接口与适配数据形状：同步事件发布器（agent_task.progress）、
// 终态汇报网关（chat 的落点消息）与站内通知网关（notify）。实现由装配层
// （registry/agenttask.go）适配，本包不导入其他业务模块的具体类型。
package agenttask

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

// ProgressPublisher 是用户同步通道的窄接口（registry 用 chat.Events 适配）：
// 发布 agent_task.progress 事件给该用户的在线设备。发布失败由调用方记日志
// （进度是尽力而为的推送，真相在任务表与步骤表里，客户端上线拉取兜底）。
type ProgressPublisher interface {
	Publish(ctx context.Context, userID, event string, data any) error
}

// ConfirmAsker 是敏感确认询问的落点网关（registry 用 chat.PostTaskConfirm
// 适配）：在发起任务的对话里插一条带 task_confirm 卡片的主动消息，客户端
// 渲染确认按钮（按钮调对话模块既有的确认接口）。nil 时只落库不发卡片。
type ConfirmAsker interface {
	PostTaskConfirm(ctx context.Context, userID string, in ConfirmCard) error
}

// ConfirmCard 是确认卡片与询问消息的要素。
type ConfirmCard struct {
	TaskID string
	// ConversationID 是待确认调用所在的无头会话（确认接口的会话参数）。
	ConversationID string
	CallID         string
	ToolName       string
	Summary        string
	// TargetConversationID 是发起任务的对话（卡片消息落点）。
	TargetConversationID string
	ExpiresAt            time.Time
}

// ReportGateway 是终态汇报网关（registry 用 chat.DeliverTaskReport 适配）：
// 主 agent 总结结果并发到发起对话（会话已删的落主对话），返回汇报消息 ID。
type ReportGateway interface {
	DeliverTaskReport(ctx context.Context, userID, conversationID string, in ReportInput) (messageID string, err error)
}

// ReportInput 是一次终态汇报的要素。
type ReportInput struct {
	TaskID  string
	Status  string // completed / failed / timeout
	Goal    string
	Result  string
	AgentID string
}

// Notifier 是站内通知网关（registry 用 notify.Service.Notify 适配）：
// 用户不在线时的兜底触达（confirm_required 与 subagent_report）。
type Notifier interface {
	NotifyTask(ctx context.Context, userID string, in NoticeInput) error
}

// UsageLedger 是用量台账的窄接口（registry 用 usagex 的只读查询适配）：
// 按「本任务已对账的累计费用」判定费用上限——渠道金额事后对账才有，
// 有延迟，查不到（尚无对账金额）时返回 (0, false, nil)。
type UsageLedger interface {
	BilledCostCents(ctx context.Context, userID, sessionID string) (cents int64, ok bool, err error)
}

// NoticeInput 是一条站内通知的要素。MergeKey 非空时同一键的未读未处理
// 通知会被合并（重投场景不再刷屏）。
type NoticeInput struct {
	Type     string
	Title    string
	Body     string
	Data     map[string]any
	MergeKey string
}

// ConfirmTombstone 是确认超时墓碑的窄接口（registry 用 chat 的 Redis 登记
// 适配）：兜底按拒绝收口时留下「这确实是任务确认且已超时」的凭据，晚到
// 的回答据此得到明确的「已超时」答复（其余情况保持 11521 不变）。
type ConfirmTombstone interface {
	MarkConfirmExpired(ctx context.Context, userID, conversationID, callID string) error
}

// progressEventData 对应契约 TaskUpdateEventData（agent_task.progress 的
// 载荷）：任务状态 + 全量步骤（步骤小、全量下发让客户端整页替换）。
type progressEventData struct {
	TaskID string    `json:"task_id"`
	Status string    `json:"status"`
	Steps  []StepDTO `json:"steps"`
}

// 通知标题 / 摘要的截断长度（站内通知的标题 ≤ 200、正文 ≤ 4000 字，这里
// 取更紧凑的展示口径）。
const (
	taskTitleRunes     = 20
	noticeSummaryRunes = 200
)

// progressStepLimit 是单次事件携带的步骤上限：步骤远超它时只带最新的
// （事件是实时进度，全量历史走步骤接口；正常任务远到不了这个量级）。
const progressStepLimit = 200

// publishProgress 向任务属主发布一次 agent_task.progress：按当前落库的
// 步骤列表组装载荷。发布失败只记日志（尽力而为的推送）。steps 为空且
// 查询失败也照发（客户端以任务状态为准）。
func (s *Service) publishProgress(ctx context.Context, userID, taskID, status string) {
	if s.progress == nil {
		return
	}
	dto := progressEventData{TaskID: taskID, Status: status, Steps: []StepDTO{}}
	if steps, _, err := s.st.ListSteps(ctx, taskID, 0, progressStepLimit); err == nil {
		for _, st := range steps {
			dto.Steps = append(dto.Steps, toStepDTO(st))
		}
	} else {
		s.logger.Warn().Err(err).Str("task_id", taskID).Msg("组装进度事件步骤失败")
	}
	if err := s.progress.Publish(ctx, userID, "agent_task.progress", dto); err != nil {
		s.logger.Warn().Err(err).Str("task_id", taskID).Msg("发布任务进度事件失败")
	}
}

// askConfirm 发出敏感确认询问：对话卡片 + 站内通知 + 进度事件。各落点
// 独立尽力而为：卡片失败不挡通知（多一个触达渠道就多一分用户看到的
// 概率），都不挡本轮运行的停止收口。
func (s *Service) askConfirm(ctx context.Context, t *AgentTask, pc PendingConfirm) {
	if s.reports == nil && s.asker == nil {
		return
	}
	card := ConfirmCard{
		TaskID:               t.ID,
		ConversationID:       pc.ConversationID,
		CallID:               pc.CallID,
		ToolName:             pc.ToolName,
		Summary:              strOf(pc.Summary),
		TargetConversationID: conversationOrEmpty(t),
		ExpiresAt:            pc.RequestedAt.Add(confirmWait),
	}
	if s.asker != nil {
		if err := s.asker.PostTaskConfirm(ctx, t.UserID, card); err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("投递确认卡片失败")
		}
	}
	if s.notifier != nil {
		summary := strOf(pc.Summary)
		err := s.notifier.NotifyTask(ctx, t.UserID, NoticeInput{
			Type:     "confirm_required",
			Title:    "子任务等待确认：" + pc.ToolName,
			Body:     summary,
			MergeKey: "task_confirm:" + t.ID + ":" + pc.CallID,
			Data: map[string]any{
				"task_id":         t.ID,
				"conversation_id": pc.ConversationID,
				"call_id":         pc.CallID,
				"tool_name":       pc.ToolName,
				"summary":         summary,
				"expires_at":      card.ExpiresAt.Format(time.RFC3339),
			},
		})
		if err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("发送确认站内通知失败")
		}
	}
}

// deliverReport 终态汇报：主 agent 总结结果发到发起对话（网关内部做落点
// 解析与幂等），成功后回填 report_status 与汇报消息 ID，并给用户补一条
// 站内通知（不在线的兜底触达）。已取消的任务在调用前就被排除。
func (s *Service) deliverReport(ctx context.Context, t *AgentTask, status, result string) {
	if s.reports == nil || t.ConversationID == nil {
		return
	}
	// 汇报用脱离消费 ctx 的独立 context：总结（60 秒）+ 锁等待（60 秒）
	// 最坏要两分钟以上，塞进 30 秒的收尾 ctx 只会静默丢失——丢失不致命
	//（report_status 停在 pending 由周期任务重投），但能一次成功就不该丢
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskReportBudget)
	defer cancel()
	msgID, err := s.reports.DeliverTaskReport(rctx, t.UserID, *t.ConversationID, ReportInput{
		TaskID:  t.ID,
		Status:  status,
		Goal:    t.Goal,
		Result:  result,
		AgentID: t.AgentID,
	})
	if err != nil {
		s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("投递终态汇报失败")
		return
	}
	if err := s.st.MarkReported(rctx, t.ID, msgID, s.nowFn().UTC()); err != nil {
		s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("回填汇报状态失败")
	}
	if s.notifier != nil {
		summary := firstRunes(strings.TrimSpace(result), noticeSummaryRunes)
		title := "子任务" + statusLabel(status) + "：" + firstRunes(t.Goal, taskTitleRunes)
		if err := s.notifier.NotifyTask(rctx, t.UserID, NoticeInput{
			Type:     "subagent_report",
			Title:    title,
			Body:     summary,
			MergeKey: "task_report:" + t.ID,
			Data: map[string]any{
				"task_id": t.ID,
				"status":  status,
				"summary": summary,
			},
		}); err != nil {
			s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("发送汇报站内通知失败")
		}
	}
}

// statusLabel 把终态折成中文短语（通知标题用）。
func statusLabel(status string) string {
	switch status {
	case TaskStatusCompleted:
		return "已完成"
	case TaskStatusFailed:
		return "执行失败"
	case TaskStatusTimeout:
		return "已超时"
	default:
		return "已结束"
	}
}

// firstRunes 按 rune 截断到 limit（通知标题 / 摘要用）。
func firstRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit])
}

// strOf 取指针字符串（nil 给空串）。
func strOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// conversationOrEmpty 取任务的关联会话 ID（nil 给空串）。
func conversationOrEmpty(t *AgentTask) string {
	return strOf(t.ConversationID)
}

// decodePendingConfirm 把 pending_confirm 列解码成结构（坏数据按零值，
// 不因一条坏记录挡住扫捕）。
func decodePendingConfirm(raw JSONRaw) PendingConfirm {
	var pc PendingConfirm
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &pc)
	}
	return pc
}
