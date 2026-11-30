// 自动化工具在对话运行时的装配与执行（主对话第二棒）：用户在对话里说
// 「明晚 8 点提醒我去取快递」「以后每天早上给我一份摘要」这类到点要做的事
// （包括每天 / 每周 / 只做一次）时，智能体经 AutomationGateway 创建一条
// 自动化（schedule_text 经自动化模块的既有解析变成触发器，解析不了把原因
// 回给模型让它换种说法）；查询最近的自动化；取消（停用）本人的自动化。
// 与 memory_manage 同类的隐式工具：不在 EnabledTool 枚举里、智能体不可
// 勾选、只在主对话里默认可用；每次生成最多调用 5 次。从对话里创建的
// 自动化固定「结果回到这个对话」（conversation_id 记发起会话、
// deliver_to_conversation=true）与「运行后通知」，两者在自动化模块固定。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// agentToolAutomationManage 是自动化工具的模型侧名称（隐式工具，不在
// builtinToolNames / EnabledTool 枚举里）。
const agentToolAutomationManage = "automation_manage"

// automationToolMaxCalls 是每次生成允许的调用次数上限（防循环）。
const automationToolMaxCalls = 5

// 自动化工具的参数口径：列表条数默认 5、上限 10；run_at 的最远期限与
// 自动化模块的校验一致（365 天），工具层先挡一层给模型更直接的提示。
const (
	automationToolDefaultLimit = 5
	automationToolMaxLimit     = 10
	automationToolNameMaxRunes = 64
	automationToolPromptMax    = 8000
	automationToolScheduleMax  = 500
)

// automationToolDescription 是工具给模型看的说明：三个动作、schedule_text
// 与 run_at 二选一、解析失败怎么办、创建后的确认方式。
const automationToolDescription = "帮用户创建、查询与取消「到点自动运行」的自动化（定时或指定时间只跑一次）。" +
	"当用户说到点要做的事（「明晚 8 点提醒我去取快递」「以后每天早上 8 点给我天气摘要」「下周一上午十点提醒我一次」）时用 action=create：" +
	"prompt 用一句话写清楚到点要做什么（模型根据用户的话扩写），时间给 schedule_text（自然语言，如「每天早上 8 点」「明晚 8 点跑一次」）" +
	"或 run_at（带时区的 ISO-8601，只跑一次），二选一；时间解析不了会给出原因，请换种更明确的说法重试或向用户确认具体时间。" +
	"action=list 查询最近的自动化；action=cancel 取消一条（automation_id 必填，从 list 结果里获取，取消即停用）。" +
	"创建与取消后请向用户一句话确认；从对话里创建的自动化运行结果会自动回到当前对话。"

// automationToolParams 是工具参数 schema：action 必填，其余字段按动作选用。
const automationToolParams = `{"type":"object","properties":{` +
	`"action":{"type":"string","enum":["create","list","cancel"],"description":"create 创建、list 查询、cancel 取消"},` +
	`"name":{"type":"string","maxLength":64,"description":"自动化名称（create 必填，1 到 64 字，同一用户内唯一）"},` +
	`"prompt":{"type":"string","maxLength":8000,"description":"到点要做什么（create 必填）：根据用户的话写清楚的一句指令"},` +
	`"schedule_text":{"type":"string","maxLength":500,"description":"自然语言的时间（create 与 run_at 二选一），如「每天早上 8 点」「明晚 8 点跑一次」「下周一上午十点」"},` +
	`"run_at":{"type":"string","description":"只跑一次的 ISO-8601 时间（create 与 schedule_text 二选一），带时区，如 2026-12-01T20:00:00+08:00"},` +
	`"agent_id":{"type":"string","description":"运行用的智能体 ID（create 可选），省略用内置的通用助手"},` +
	`"limit":{"type":"integer","minimum":1,"maximum":10,"description":"list 返回条数上限，默认 5，最大 10"},` +
	`"automation_id":{"type":"string","description":"自动化 ID（cancel 必填），从 list 结果里获取"}` +
	`},"required":["action"]}`

// AutomationCreateInput 是对话里创建自动化的归一入参：ScheduleText 与 RunAt
// 二选一（ScheduleText 优先）；ConversationID 是发起会话（结果回到这个
// 对话的依据）；AgentID 为空由实现侧填内置通用助手。
type AutomationCreateInput struct {
	Name           string
	Prompt         string
	ScheduleText   string
	RunAt          *time.Time
	AgentID        string
	ConversationID string
}

// AutomationTriggerView 是对话模块视角下的触发器（schedule 带 cron、once 带
// RunAt，webhook 不会从对话创建）。
type AutomationTriggerView struct {
	Type  string
	Cron  string
	RunAt *time.Time
}

// AutomationView 是对话模块视角下的一条自动化（模型确认与列表需要的最小
// 投影：名称、时间、启用与下次运行）。
type AutomationView struct {
	ID             string
	Name           string
	Enabled        bool
	Trigger        AutomationTriggerView
	NextRunAt      *time.Time
	LastRunAt      *time.Time
	DeliverToConv  bool
	ConversationID string
}

// AutomationGateway 是本模块向自动化模块声明的窄接口：解析并创建、最近
// 列表、取消（停用）。实现由注册文件适配；为 nil 时（未接线）
// automation_manage 工具不装配。全部方法按 userID 隔离。
type AutomationGateway interface {
	// CreateFromConversation 解析时间并创建一条「结果回到 ConversationID」
	// 的自动化；时间解析不了返回业务错误（UserMsg 是给模型看的中文说明）。
	CreateFromConversation(ctx context.Context, userID string, in AutomationCreateInput) (AutomationView, error)
	// List 返回最近的自动化（时间升序的现有排序，至多 limit 条）。
	List(ctx context.Context, userID string, limit int) ([]AutomationView, error)
	// Cancel 停用一条本人的自动化（幂等；不存在或不属于本人按 404）。
	Cancel(ctx context.Context, userID, automationID string) error
}

// automationManageTool 装配自动化工具（非敏感）。调用方已保证网关接线；
// guard 是本轮的调用计数（buildTools 每轮新建）。
func (s *Service) automationManageTool(p *genParams, guard *callCounter) agentkit.Tool {
	return agentkit.NewFuncTool(agentToolAutomationManage, automationToolDescription,
		json.RawMessage(automationToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execAutomationManage(ctx, p, guard, args)
		})
}

// automationToolArgs 是工具参数的解析形状（schema 之外的键忽略）。
type automationToolArgs struct {
	Action       string     `json:"action"`
	Name         string     `json:"name"`
	Prompt       string     `json:"prompt"`
	ScheduleText string     `json:"schedule_text"`
	RunAt        *time.Time `json:"run_at"`
	AgentID      string     `json:"agent_id"`
	Limit        *int       `json:"limit"`
	AutomationID string     `json:"automation_id"`
}

// execAutomationManage 是自动化工具的执行体：按 action 分发。超限、参数
// 不合法返回中文说明让模型自行纠正；业务错误只取自动化模块的中文说明。
func (s *Service) execAutomationManage(ctx context.Context, p *genParams, guard *callCounter, args json.RawMessage) (agentkit.ToolResult, error) {
	if guard != nil && !guard.allow() {
		return agentkit.ToolResult{}, fmt.Errorf("这轮回答里操作自动化的次数已达上限（%d 次），请先把结果告诉用户", automationToolMaxCalls)
	}
	var a automationToolArgs
	if err := json.Unmarshal(args, &a); err != nil {
		msg := "参数不合法："
		if f := toolJSONField(err); f != "" {
			msg += f + " 字段的 JSON 类型不对，请按参数说明传值；"
		}
		msg += "action 必填（create、list、cancel 之一）；run_at 需为带时区的 ISO-8601"
		return agentkit.ToolResult{}, errors.New(msg)
	}
	switch a.Action {
	case "create":
		return s.automationCreate(ctx, p, &a)
	case "list":
		return s.automationList(ctx, p, &a)
	case "cancel":
		return s.automationCancel(ctx, p, &a)
	default:
		return agentkit.ToolResult{}, errors.New("action 只支持 create、list、cancel")
	}
}

// automationCreate 创建自动化：name / prompt 必填，schedule_text 与 run_at
// 二选一（都给以 schedule_text 优先；都不给请模型补时间）。创建成功回给
// 模型「名称 + 时间的中文描述 + 下次运行时间」，模型能一句话向用户确认。
// 解析失败（13808）时把原因连同「换种说法」的建议一起回给模型。
func (s *Service) automationCreate(ctx context.Context, p *genParams, a *automationToolArgs) (agentkit.ToolResult, error) {
	name := strings.TrimSpace(a.Name)
	if name == "" {
		return agentkit.ToolResult{}, errors.New("创建自动化需要 name：请给这条自动化起个简短的名字")
	}
	if len([]rune(name)) > automationToolNameMaxRunes {
		return agentkit.ToolResult{}, fmt.Errorf("name 不能超过 %d 字", automationToolNameMaxRunes)
	}
	prompt := strings.TrimSpace(a.Prompt)
	if prompt == "" {
		return agentkit.ToolResult{}, errors.New("创建自动化需要 prompt：请用一句话写清楚到点要做什么")
	}
	if len([]rune(prompt)) > automationToolPromptMax {
		return agentkit.ToolResult{}, fmt.Errorf("prompt 不能超过 %d 字", automationToolPromptMax)
	}
	schedule := strings.TrimSpace(a.ScheduleText)
	if schedule == "" && a.RunAt == nil {
		return agentkit.ToolResult{}, errors.New("缺少时间：请给 schedule_text（自然语言，如「每天早上 8 点」「明晚 8 点跑一次」）或 run_at（只跑一次的 ISO-8601 时间）")
	}
	if len([]rune(schedule)) > automationToolScheduleMax {
		return agentkit.ToolResult{}, fmt.Errorf("schedule_text 不能超过 %d 字", automationToolScheduleMax)
	}
	if a.RunAt != nil && a.RunAt.Before(time.Now()) {
		return agentkit.ToolResult{}, errors.New("run_at 必须是将来的时间，请与用户确认具体时刻")
	}
	in := AutomationCreateInput{
		Name:         name,
		Prompt:       prompt,
		AgentID:      strings.TrimSpace(a.AgentID),
		ScheduleText: schedule,
		RunAt:        a.RunAt,
		// 结果回到发起会话（无头运行不记——主对话永不是无头会话，判断只是防御）
		ConversationID: p.conversationID,
	}
	if p.headless {
		in.ConversationID = ""
	}
	v, err := s.automationOps.CreateFromConversation(ctx, p.userID, in)
	if err != nil {
		if be := errs.From(err); be.Code == 13808 { // 自动化模块「暂时无法解析」
			return agentkit.ToolResult{}, errors.New("时间没有解析出来：" + be.UserMsg +
				"。请换一种更明确的时间说法（带具体日期与几点）重试，或先向用户确认具体时间")
		}
		return agentkit.ToolResult{}, s.automationToolErrText(p, "create", err)
	}
	var b strings.Builder
	b.WriteString("已创建自动化「" + name + "」。")
	b.WriteString("\n时间：" + automationScheduleText(v))
	if v.NextRunAt != nil {
		b.WriteString("\n下次运行：" + toolTimeText(v.NextRunAt))
	}
	b.WriteString("\n到点运行后结果会回到当前对话，也可以在自动化页面修改或停用。")
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: "已创建自动化「" + truncateRunesN(name, 30) + "」",
	}, nil
}

// automationList 查询最近的自动化：默认 5 条、上限 10 条；结果带名称、
// 时间描述、启用状态与下次运行时间。
func (s *Service) automationList(ctx context.Context, p *genParams, a *automationToolArgs) (agentkit.ToolResult, error) {
	limit := automationToolDefaultLimit
	if a.Limit != nil {
		if *a.Limit < 1 || *a.Limit > automationToolMaxLimit {
			return agentkit.ToolResult{}, fmt.Errorf("limit 需在 1 到 %d 之间", automationToolMaxLimit)
		}
		limit = *a.Limit
	}
	list, err := s.automationOps.List(ctx, p.userID, limit)
	if err != nil {
		return agentkit.ToolResult{}, s.automationToolErrText(p, "list", err)
	}
	if len(list) == 0 {
		return agentkit.ToolResult{
			Content: "还没有任何自动化。用户说到点要做的事时可以用 create 动作创建。",
			Summary: "查询自动化：还没有自动化",
		}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "最近的自动化（%d 条）：", len(list))
	for i, v := range list {
		b.WriteString(fmt.Sprintf("\n%d. %s（ID：%s；%s；状态：%s",
			i+1, v.Name, v.ID, automationScheduleText(v), automationEnabledText(v.Enabled)))
		if v.NextRunAt != nil {
			b.WriteString("；下次运行：" + toolTimeText(v.NextRunAt))
		}
		b.WriteString("）")
	}
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: fmt.Sprintf("查询自动化返回 %d 条", len(list)),
	}, nil
}

// automationCancel 取消（停用）一条本人的自动化：不存在或不属于本人按
// 同一口径回复（自动化模块对两者都返回 404，不泄露他人自动化的存在性）。
func (s *Service) automationCancel(ctx context.Context, p *genParams, a *automationToolArgs) (agentkit.ToolResult, error) {
	id := strings.TrimSpace(a.AutomationID)
	if id == "" {
		return agentkit.ToolResult{}, errors.New("取消自动化需要 automation_id：先用 list 动作查询列表获取 ID")
	}
	if !validUUID(id) {
		return agentkit.ToolResult{}, errors.New("automation_id 需是自动化 ID（UUID 格式），请从 list 的结果里原样取用")
	}
	if err := s.automationOps.Cancel(ctx, p.userID, id); err != nil {
		if errs.From(err).Code == errs.CodeNotFound {
			return agentkit.ToolResult{}, errors.New("没有找到这条自动化：ID 可能不对，或不属于当前用户。" +
				"可以先用 list 动作查看自动化列表")
		}
		return agentkit.ToolResult{}, s.automationToolErrText(p, "cancel", err)
	}
	return agentkit.ToolResult{
		Content: "已停用这条自动化（ID：" + id + "），它不会再运行。\n可以在自动化页面重新启用。",
		Summary: "已停用一条自动化",
	}, nil
}

// automationToolErrText 把自动化模块的错误收敛成给模型的中文说明（与待办
// 工具同一口径）：业务错误只取中文说明；内部错误服务端留痕后按通用文案回复。
func (s *Service) automationToolErrText(p *genParams, action string, err error) error {
	return s.toolGatewayErrText(p, action, "自动化操作失败，请稍后重试", err)
}

// automationScheduleText 渲染自动化的时间中文描述：once 是「一次性：<时刻>」，
// schedule 按常见形态转中文（每天 / 每周 / 每月 + 时刻），其余原样带表达式。
func automationScheduleText(v AutomationView) string {
	switch v.Trigger.Type {
	case "once":
		if v.Trigger.RunAt != nil {
			return "一次性：" + v.Trigger.RunAt.In(toolTZCN).Format("2006-01-02 15:04") + "（只运行一次）"
		}
		return "一次性（时间未设置）"
	case "schedule":
		if txt := cronChinese(v.Trigger.Cron); txt != "" {
			return txt + "（北京时间）"
		}
		if v.Trigger.Cron != "" {
			return "定时（cron：" + v.Trigger.Cron + "）"
		}
		return "定时（表达式未设置）"
	default:
		return "按触发器：" + v.Trigger.Type
	}
}

// automationEnabledText 是启用状态的中文展示。
func automationEnabledText(enabled bool) string {
	if enabled {
		return "已启用"
	}
	return "已停用"
}

// cronChinese 把常见形态的 5 段 cron 转成中文描述（分 时 日 月 周固定顺序；
// 复杂表达式返回空串由调用方回退成原样展示）。周字段 0 与 7 都是周日。
func cronChinese(expr string) string {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return ""
	}
	minute, hour, dom, month, dow := fields[0], fields[1], fields[2], fields[3], fields[4]
	// 时刻部分：分 时 都必须是具体数字
	for _, f := range []string{minute, hour} {
		if !isCronNumber(f) {
			return ""
		}
	}
	clock := zeroPad2(hour) + ":" + zeroPad2(minute)
	week := map[string]string{"0": "日", "1": "一", "2": "二", "3": "三", "4": "四", "5": "五", "6": "六", "7": "日"}
	switch {
	case dom == "*" && month == "*" && dow == "*":
		return "每天 " + clock
	case dom == "*" && month == "*" && week[dow] != "":
		return "每周" + week[dow] + " " + clock
	case month == "*" && dow == "*" && isCronNumber(dom):
		return "每月 " + dom + " 日 " + clock
	default:
		return ""
	}
}

// isCronNumber 判断字段是不是不带通配与步进的具体数字。
func isCronNumber(f string) bool {
	if f == "" {
		return false
	}
	for _, c := range f {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// zeroPad2 把 0-99 的数字字符串补齐两位（「8 点」展示成 08:00）。
func zeroPad2(f string) string {
	if len(f) == 1 {
		return "0" + f
	}
	return f
}
