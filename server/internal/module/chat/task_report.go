// task_report.go 是子 agent 任务在对话侧的两类落点消息（规划书 3.9 的敏感
// 确认与汇报，T4 / T6）：都以 origin=task 的助手消息落在发起任务的对话里，
// 挂操作卡片。确认询问的按钮调既有的确认接口（无头会话 ID + call_id，
// 见 service.go 的 ConfirmToolCall），不另做一套确认协议；终态汇报先让
// 发起对话的智能体做一次简短总结再投递（模型不可用退化为结果前 200 字）。
// 两类投递都幂等：同一任务（+调用）重复触达只落一条消息。
package chat

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// taskReportLockWait 是汇报投递与生成互斥的等待上限（简报口径 60 秒，
// 与主动消息缺省 20 秒不同）。变量便于测试缩短。
var taskReportLockWait = 60 * time.Second

// 汇报总结的口径（简报）：输入带结果前 2000 字、要求 ≤ 200 字、兜底取
// 结果前 200 字；总结用的无头调用 60 秒内必须出结果（超了就退化）。
const (
	taskReportResultSlice = 2000
	taskReportSummaryMax  = 200
	taskReportFallbackMax = 200
	taskReportTimeout     = 60 * time.Second
	// taskTitleRunes 是卡片标题截取的目标前缀长度。
	taskTitleRunes = 20
)

// TaskConfirmRequest 是一条敏感确认询问的要素（agenttask 模块经窄接口传入）。
type TaskConfirmRequest struct {
	TaskID string // 任务 ID
	// ConversationID 是待确认调用所在的无头会话（确认接口的会话参数）。
	ConversationID string
	CallID         string
	ToolName       string
	Summary        string
	// TargetConversationID 是发起任务的对话（卡片消息落点）。
	TargetConversationID string
	// ExpiresAt 是确认超时时刻（超过按拒绝处理）。
	ExpiresAt time.Time
}

// PostTaskConfirm 向发起任务的对话投递一条带 task_confirm 卡片的询问消息。
// 幂等键 task_confirm:<task_id>:<call_id>；等待生成的锁沿用主动消息缺省
// 口径（确认的时效性优先，拿不到锁照样插入）。
func (s *Service) PostTaskConfirm(ctx context.Context, userID string, in TaskConfirmRequest) (MessageDTO, error) {
	card := map[string]any{
		"type":            "task_confirm",
		"task_id":         in.TaskID,
		"conversation_id": in.ConversationID,
		"call_id":         in.CallID,
		"tool_name":       in.ToolName,
		"actions":         []string{"approve", "reject"},
	}
	if s := strings.TrimSpace(in.Summary); s != "" {
		card["summary"] = truncateRunesN(s, stepSummaryMaxRunes)
	}
	// 落点与汇报同一口径：发起对话还在且未归档就发原地，否则回主对话
	target, err := s.ResolveReminderTarget(ctx, userID, in.TargetConversationID)
	if err != nil {
		return MessageDTO{}, err
	}
	wait := s.confirmWait()
	content := "子任务执行中遇到了需要你确认的敏感操作（工具 " + in.ToolName + "），已暂停等待你的决定：" +
		"批准后任务会继续执行；超过 " + formatMinutes(wait) + " 未处理将按拒绝继续。"
	dto, err := s.PostProactive(ctx, userID, target, ProactiveInput{
		Origin:    OriginTask,
		Content:   content,
		Card:      card,
		DedupeKey: "task_confirm:" + in.TaskID + ":" + in.CallID,
	})
	if err == nil {
		// 登记卡片引用（发起对话 + 消息 ID）：回答与超时兜底据此把已答
		// 状态回写到这张卡片上
		s.storeTaskCardRef(ctx, in.ConversationID, in.CallID, taskCardRef{
			ConversationID: dto.ConversationID,
			MessageID:      dto.ID,
			TaskID:         in.TaskID,
		})
	}
	return dto, err
}

// TaskReportRequest 是一次终态汇报的要素（agenttask 模块经窄接口传入）。
type TaskReportRequest struct {
	TaskID string
	Status string // completed / failed / timeout
	Goal   string
	Result string
	// AgentID 是执行任务的智能体；发起对话取不到（已删除）时兜底用。
	AgentID string
}

// DeliverTaskReport 把一个到达终态的任务汇报到发起对话（或主对话）：
// 用发起对话的智能体做一次简短的无头调用总结结果（输入：任务目标 + 结果
// 前 2000 字，要求 ≤ 200 字；模型不可用或超时退化为结果前 200 字），然后
// 以 origin=task 的助手消息落卡（type=task）。幂等键 task_report:<task_id>
// ——重复投递（重启后重放等）只会落一条消息。返回汇报消息 ID。
func (s *Service) DeliverTaskReport(ctx context.Context, userID, sourceConversationID string, in TaskReportRequest) (string, error) {
	target, err := s.ResolveReminderTarget(ctx, userID, sourceConversationID)
	if err != nil {
		return "", err
	}
	content := s.summarizeTaskResult(ctx, userID, target, in)
	title := truncateRunesN(strings.TrimSpace(in.Goal), taskTitleRunes)
	dto, err := s.PostProactive(ctx, userID, target, ProactiveInput{
		Origin:  OriginTask,
		Content: content,
		Card: map[string]any{
			"type":    "task",
			"task_id": in.TaskID,
			"status":  in.Status,
			"title":   title,
		},
		DedupeKey: "task_report:" + in.TaskID,
		LockWait:  taskReportLockWait,
	})
	if err != nil {
		return "", err
	}
	return dto.ID, nil
}

// summarizeTaskResult 生成汇报正文：优先用发起对话的智能体总结（它的
// 语气与该对话一致）；模型调用失败或没给出正文时退化为结果前 200 字；
// 连结果都没有时给一句按终态的兜底文案（PostProactive 拒绝空正文）。
// formatMinutes 把时长折成中文可读的分钟数（确认询问的文案用）。
func formatMinutes(d time.Duration) string {
	return strconv.FormatInt(int64((d+time.Minute-1)/time.Minute), 10) + " 分钟"
}

func (s *Service) summarizeTaskResult(ctx context.Context, userID, targetConversationID string, in TaskReportRequest) string {
	result := strings.TrimSpace(in.Result)
	fallback := truncateRunesN(result, taskReportFallbackMax)
	if fallback == "" {
		if in.Status == "completed" {
			fallback = "任务已完成（子 agent 没有返回内容）。"
		} else {
			fallback = "任务没有执行成功，详情可在任务页面查看。"
		}
	}
	agentID := in.AgentID
	if c, err := s.st.GetConversationAny(ctx, targetConversationID); err == nil && c != nil {
		agentID = c.AgentID
	}
	if agentID == "" || !validUUID(agentID) {
		return fallback
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskReportTimeout)
	defer cancel()
	res, err := s.RunHeadless(sctx, userID, HeadlessRunInput{
		AgentID:  agentID,
		Title:    "任务汇报",
		Headless: true,
		Timeout:  taskReportTimeout,
		Prompt: fmt.Sprintf("子 agent 任务已结束，请用不超过 200 字向用户总结结果，直接给正文，不要调用任何工具。\n\n【任务目标】\n%s\n\n【执行结果】\n%s",
			truncateRunesN(strings.TrimSpace(in.Goal), taskReportResultSlice),
			truncateRunesN(result, taskReportResultSlice)),
	})
	// 总结用的归档会话用完即删（尽力而为，下一轮修剪还有机会）：不清理会
	// 随每次汇报无限增长
	if derr := s.DeleteArchivedConversation(sctx, userID, res.ConversationID); derr != nil {
		_ = derr // 删除失败只影响存储占用，不影响汇报正文
	}
	if err != nil {
		return fallback
	}
	if c := strings.TrimSpace(res.Content); c != "" {
		return truncateRunesN(c, taskReportSummaryMax)
	}
	return fallback
}
