// service_chat.go 是主对话第二棒在自动化模块一侧的入口：对话里的
// automation_manage 工具经 registry 适配调到这里。创建走「自然语言解析 →
// 常规创建」的既有路径（解析复用 ParseDraft，与 /automations/parse 同一口径），
// 并固定两件事：结果回到发起会话（conversation_id 记当前会话、
// deliver_to_conversation=true），动作固定为「运行后通知」（终态通知本来
// 无条件发，配置里的 notify 动作保留契约语义）。每用户 50 个的上限、名称
// 唯一与智能体归属校验都在常规创建路径里生效，这里不另立口径。
package automation

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// ChatCreateInput 是对话里创建自动化的归一入参：ScheduleText（自然语言）
// 与 RunAt（明确时刻）二选一，ScheduleText 优先；AgentID 为空时由装配层
// 填内置「通用助手」；ConversationID 是发起会话（结果回到这个对话）。
type ChatCreateInput struct {
	Name           string
	Prompt         string
	ScheduleText   string
	RunAt          *time.Time
	AgentID        string
	ConversationID string
}

// CreateFromConversation 从对话创建一条自动化：解析时间 → 常规创建 →
// 记录结果落点。时间解析不了返回 errParseUnavailable（13808，UserMsg 是
// 「换个说法」的中文说明，对话侧原样交给模型）；解析出 webhook 触发器
// 也按解析失败处理（对话里建不了 webhook，让模型换一种时间说法）。
func (s *Service) CreateFromConversation(ctx context.Context, userID string, in ChatCreateInput) (AutomationDTO, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		return AutomationDTO{}, errInvalidAutomation.WithUserMsg("name 长度必须在 1 到 64 之间")
	}
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" || utf8.RuneCountInString(prompt) > 8000 {
		return AutomationDTO{}, errInvalidAutomation.WithUserMsg("prompt 长度必须在 1 到 8000 之间")
	}
	trigger, err := s.resolveChatTrigger(ctx, userID, in)
	if err != nil {
		return AutomationDTO{}, err
	}
	req := AutomationCreateRequest{
		Name:    name,
		Prompt:  prompt,
		AgentID: strings.TrimSpace(in.AgentID),
		Trigger: trigger,
		Actions: []ActionInput{{Type: ActionNotify}},
	}
	dto, err := s.Create(ctx, userID, req)
	if err != nil {
		return AutomationDTO{}, err
	}
	// 结果回到发起会话：无头运行（不会发生，防御）或调用方没给会话 ID 时
	// 不记录落点，投递时按「落到主对话」处理
	if sid := strings.TrimSpace(in.ConversationID); sid != "" && validID(sid) {
		conv := sid
		if err := s.st.UpdateDeliverTarget(ctx, userID, dto.ID, &conv, true); err != nil {
			return AutomationDTO{}, errs.ErrInternal.WithDetail("记录结果落点会话失败: " + err.Error())
		}
		dto.DeliverToConversation = true
		dto.ConversationID = &conv
	}
	return dto.AutomationDTO, nil
}

// resolveChatTrigger 把对话给的时间归一成触发器输入：RunAt 明确给的时刻
// 直接走 once；否则用既有的自然语言解析（ParseDraft，与 /automations/parse
// 同一条模型路径）。解析不出时间（cron / run_at 缺）或解析成 webhook 时
// 返回 503/13808，让模型换种说法再问用户。
func (s *Service) resolveChatTrigger(ctx context.Context, userID string, in ChatCreateInput) (TriggerInput, error) {
	if in.RunAt != nil {
		return TriggerInput{Type: TriggerOnce, RunAt: in.RunAt}, nil
	}
	text := strings.TrimSpace(in.ScheduleText)
	if text == "" {
		return TriggerInput{}, errParseUnavailable.WithUserMsg("缺少时间：请给出自然语言的时间（如「每天早上 8 点」）或明确的时刻")
	}
	draft, err := s.ParseDraft(ctx, userID, AutomationParseRequest{Text: text})
	if err != nil {
		return TriggerInput{}, err
	}
	switch draft.Trigger.Type {
	case TriggerSchedule:
		if draft.Trigger.Cron == nil || *draft.Trigger.Cron == "" {
			return TriggerInput{}, errParseUnavailable.WithUserMsg("没能从这句话里解析出时间，请换个说法（带具体日期与几点）再试")
		}
		return TriggerInput{Type: TriggerSchedule, Cron: *draft.Trigger.Cron}, nil
	case TriggerOnce:
		if draft.Trigger.RunAt == nil {
			return TriggerInput{}, errParseUnavailable.WithUserMsg("没能从这句话里解析出时间，请换个说法（带具体日期与几点）再试")
		}
		return TriggerInput{Type: TriggerOnce, RunAt: draft.Trigger.RunAt}, nil
	default:
		// webhook 之类解析结果对「从对话建自动化」没有意义：按解析失败处理
		return TriggerInput{}, errParseUnavailable.WithUserMsg("这句话不像一个定时任务的时间，请换个说法（带具体日期与几点）再试")
	}
}

// validID 判断字符串是否为合法 UUID（非法 ID 不打到数据库）。
func validID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}
