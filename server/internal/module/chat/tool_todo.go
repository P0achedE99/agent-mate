// 待办工具（F7）在对话运行时的装配与执行：enabled_tools 里的 todo_manage
// 经 TodoGateway 代用户创建、查询、完成待办（可带截止时间、提醒时间与重复
// 规则）。不走敏感操作确认：只写用户自己的本地数据、可随时在待办页改删，
// 敏感确认只留给标记为敏感的自定义工具与 MCP 工具；但结果文本写清「做了
// 什么、怎么撤销」。网关未接线时工具不装配。工具是无共享状态的纯调用
// （运行器并发执行同轮的多个工具时各自经网关访问当前用户的数据），无需加锁。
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

// agentToolTodoManage 是待办工具的模型侧名称（三份内置工具清单之一）。
const agentToolTodoManage = "todo_manage"

// 待办工具的参数口径：列表条数默认与上限（超长列表截断并说明总数）。
const (
	todoToolDefaultLimit = 20
	todoToolMaxLimit     = 50
	// todoToolTitleMaxRunes 是结果文本里标题的截断上限（按字符计）：标题
	// 本身可到 200 字，列表里原样带出会把结果撑爆。
	todoToolTitleMaxRunes = 60
	// todoToolNotesMaxRunes 是创建与完成结果里备注的截断上限：备注可到
	// 2000 字，模型只需要知道记了什么。
	todoToolNotesMaxRunes = 200
)

// toolTZCN 是结果文本里时间的展示时区（固定 UTC+8）：与记账模块的月份
// 归属同一口径，展示用固定偏移不依赖 IANA 数据。
var toolTZCN = time.FixedZone("UTC+8", 8*60*60)

// 待办状态在结果文本里的中文展示。
var todoStatusLabels = map[string]string{
	"pending":   "待完成",
	"done":      "已完成",
	"cancelled": "已取消",
}

// todoToolDescription 是工具给模型看的说明：写清三个动作、task_id 从列表
// 结果获取、只影响用户自己的数据。
const todoToolDescription = "管理用户的待办清单。当用户想创建待办或提醒（「提醒我明天交报告」）、" +
	"查看待办（「我有哪些没做完的事」）、完成待办（「把交报告这件事完成」）时使用。" +
	"action=create 创建待办（title 必填，可带截止/提醒时间与重复规则）；action=list 查询待办" +
	"（默认返回未完成的）；action=complete 完成待办（task_id 必填，先从 list 的结果里获取）。" +
	"只操作用户自己的待办；创建与完成后请告知用户可在待办页面修改或删除。"

// todoToolParams 是工具参数 schema：action 必填，其余字段按动作选用。
// remind_at 是三态语义（省略=有截止时间则在截止时间提醒、null=不提醒、
// 有值=在指定时刻提醒），与契约 TaskCreateRequest 一致。
const todoToolParams = `{"type":"object","properties":{` +
	`"action":{"type":"string","enum":["create","list","complete"],"description":"create 创建、list 查询、complete 完成"},` +
	`"title":{"type":"string","maxLength":200,"description":"待办标题（create 必填，1 到 200 字）"},` +
	`"notes":{"type":"string","maxLength":2000,"description":"备注（create 可选，最长 2000 字）"},` +
	`"due_at":{"type":"string","description":"截止时间（create 可选），带时区的 ISO-8601，如 2026-12-01T09:00:00+08:00"},` +
	`"remind_at":{"type":"string","description":"提醒时间（create 可选），带时区的 ISO-8601；传 null 表示不提醒；省略时若有截止时间则在截止时间提醒"},` +
	`"repeat_rule":{"type":"object","description":"重复提醒规则（create 可选；必须设置提醒时间才能带重复规则）","properties":{` +
	`"freq":{"type":"string","enum":["daily","weekly","monthly","yearly"],"description":"重复频率"},` +
	`"interval":{"type":"integer","minimum":1,"maximum":12,"description":"间隔数量，默认 1（如每 2 周）"},` +
	`"until":{"type":"string","description":"重复到该时刻为止，带时区的 ISO-8601（与 count 至多给一个）"},` +
	`"count":{"type":"integer","minimum":1,"maximum":365,"description":"重复次数（与 until 至多给一个）"}}},` +
	`"status":{"type":"string","enum":["pending","done","all"],"description":"list 的状态过滤：pending 未完成（默认）、done 已完成、all 全部"},` +
	`"limit":{"type":"integer","minimum":1,"maximum":50,"description":"list 返回条数上限，默认 20，最大 50"},` +
	`"task_id":{"type":"string","description":"待办任务 ID（complete 必填），从 list 结果里获取"}` +
	`},"required":["action"]}`

// flexJSONTime 是工具参数里三态时间字段的解析形状：字段缺席（Set=false）、
// 显式 null（Null=true）、有值。创建待办的 remind_at 需要区分「省略」与
// 「null」（语义不同），普通 *time.Time 无法表达。
type flexJSONTime struct {
	Set   bool
	Null  bool
	Value time.Time
}

// UnmarshalJSON 记录字段是否出现、是否为 null，时间按 RFC3339 解析。
func (t *flexJSONTime) UnmarshalJSON(b []byte) error {
	t.Set = true
	if strings.EqualFold(strings.TrimSpace(string(b)), "null") {
		t.Null = true
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return err
	}
	t.Value = v
	return nil
}

// TodoRepeatRule 是对话模块视角下的重复规则（与契约 RepeatRule 对应；
// Until 与 Count 至多一个）。
type TodoRepeatRule struct {
	Freq     string
	Interval int
	Until    *time.Time
	Count    *int
}

// TodoCreateInput 是创建待办的归一入参：remind 三态由 Set/Null/RemindAt
// 表达（Set=false 缺席 → 提醒时间取 due_at；Null=true → 不提醒）。
type TodoCreateInput struct {
	Title      string
	Notes      string
	DueAt      *time.Time
	RemindSet  bool
	RemindNull bool
	RemindAt   time.Time
	RepeatRule *TodoRepeatRule
	// SourceConversationID 是当前会话 ID（提醒到点回到该会话的依据）；
	// 无头运行（自动化触发）留空，提醒落回用户的主对话。
	SourceConversationID string
}

// TodoTaskView 是对话模块视角下的一条待办（投递内部字段不进对话）。
type TodoTaskView struct {
	ID          string
	Title       string
	Notes       string
	DueAt       *time.Time
	RemindAt    *time.Time
	RepeatRule  *TodoRepeatRule
	Status      string
	CompletedAt *time.Time
}

// TodoGateway 是本模块向待办模块声明的窄接口（F7）：创建、查询、完成。
// 实现由注册文件适配；为 nil 时（未接线）todo_manage 工具不装配。全部方法
// 都按 userID 隔离，越权与非存在由待办模块按同一 404 处理。
type TodoGateway interface {
	// Create 创建一条待办（来源记为 agent），返回创建后的完整视图。
	Create(ctx context.Context, userID string, in TodoCreateInput) (TodoTaskView, error)
	// List 按 status（pending/done/all）过滤返回至多 limit 条与总数。
	List(ctx context.Context, userID, status string, limit int) ([]TodoTaskView, int64, error)
	// Complete 完成一条待办（幂等），返回完成后的视图。
	Complete(ctx context.Context, userID, taskID string) (TodoTaskView, error)
}

// todoManageTool 装配待办工具（非敏感）。调用方已保证网关接线。
func (s *Service) todoManageTool(p *genParams) agentkit.Tool {
	return agentkit.NewFuncTool(agentToolTodoManage, todoToolDescription,
		json.RawMessage(todoToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execTodoManage(ctx, p, args)
		})
}

// todoToolArgs 是工具参数的解析形状（schema 之外的键忽略）。
type todoToolArgs struct {
	Action     string          `json:"action"`
	Title      string          `json:"title"`
	Notes      string          `json:"notes"`
	DueAt      *time.Time      `json:"due_at"`
	RemindAt   flexJSONTime    `json:"remind_at"`
	RepeatRule *TodoRepeatRule `json:"repeat_rule"`
	Status     string          `json:"status"`
	Limit      *int            `json:"limit"`
	TaskID     string          `json:"task_id"`
}

// execTodoManage 是待办工具的执行体：按 action 分发。参数不合法返回中文
// 说明让模型自行纠正；业务错误只取待办模块的中文说明，不透传内部细节。
func (s *Service) execTodoManage(ctx context.Context, p *genParams, args json.RawMessage) (agentkit.ToolResult, error) {
	var a todoToolArgs
	if err := json.Unmarshal(args, &a); err != nil {
		msg := "参数不合法："
		if f := toolJSONField(err); f != "" {
			msg += f + " 字段的 JSON 类型不对，请按参数说明传值；"
		}
		msg += "action 必填（create、list、complete 之一）；" +
			"时间字段需为带时区的 ISO-8601，如 2026-12-01T09:00:00+08:00"
		return agentkit.ToolResult{}, errors.New(msg)
	}
	switch a.Action {
	case "create":
		return s.todoCreate(ctx, p, &a)
	case "list":
		return s.todoList(ctx, p, &a)
	case "complete":
		return s.todoComplete(ctx, p, &a)
	default:
		return agentkit.ToolResult{}, errors.New("action 只支持 create、list、complete")
	}
}

// todoCreate 创建待办：title 必填；提醒三态与重复规则原样传给待办模块
// （「没有提醒时间的任务不能带重复规则」等校验沿用待办模块的现有规则）。
func (s *Service) todoCreate(ctx context.Context, p *genParams, a *todoToolArgs) (agentkit.ToolResult, error) {
	title := strings.TrimSpace(a.Title)
	if title == "" {
		return agentkit.ToolResult{}, errors.New("创建待办需要 title：请给出待办标题")
	}
	in := TodoCreateInput{
		Title:      title,
		Notes:      strings.TrimSpace(a.Notes),
		DueAt:      a.DueAt,
		RemindSet:  a.RemindAt.Set,
		RemindNull: a.RemindAt.Null,
		RemindAt:   a.RemindAt.Value,
		RepeatRule: a.RepeatRule,
		// 提醒到点回到发起会话（T1）：无头运行不记（自动化会话是归档的
		// 运行记录，提醒应落回用户的主对话）
		SourceConversationID: p.conversationID,
	}
	if p.headless {
		in.SourceConversationID = ""
	}
	t, err := s.todoOps.Create(ctx, p.userID, in)
	if err != nil {
		return agentkit.ToolResult{}, s.todoToolErrText(p, "create", err)
	}
	var b strings.Builder
	b.WriteString("已创建待办「" + truncateRunesN(t.Title, todoToolTitleMaxRunes) + "」。")
	b.WriteString("\n任务 ID：" + t.ID)
	b.WriteString("\n截止时间：" + toolTimeText(t.DueAt))
	b.WriteString("；提醒：" + toolTimeText(t.RemindAt))
	if rep := todoRepeatText(t.RepeatRule); rep != "" {
		b.WriteString("；重复：" + rep)
	}
	if n := strings.TrimSpace(t.Notes); n != "" {
		b.WriteString("\n备注：" + truncateRunesN(n, todoToolNotesMaxRunes))
	}
	b.WriteString("\n可以在待办页面修改或删除这条待办。")
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: "已创建待办「" + truncateRunesN(t.Title, 30) + "」",
	}, nil
}

// todoList 查询待办：状态默认未完成，条数默认 20 上限 50；返回带池内
// 排序（提醒时间 → 创建时间）的现有顺序，超长说明总数。
func (s *Service) todoList(ctx context.Context, p *genParams, a *todoToolArgs) (agentkit.ToolResult, error) {
	status := a.Status
	if status == "" {
		status = "pending"
	}
	switch status {
	case "pending", "done", "all":
	default:
		return agentkit.ToolResult{}, errors.New("status 只支持 pending（未完成）、done（已完成）、all（全部）")
	}
	limit := todoToolDefaultLimit
	if a.Limit != nil {
		if *a.Limit < 1 || *a.Limit > todoToolMaxLimit {
			return agentkit.ToolResult{}, errors.New("limit 需在 1 到 50 之间")
		}
		limit = *a.Limit
	}
	list, total, err := s.todoOps.List(ctx, p.userID, status, limit)
	if err != nil {
		return agentkit.ToolResult{}, s.todoToolErrText(p, "list", err)
	}
	if len(list) == 0 {
		return agentkit.ToolResult{
			Content: "当前没有符合条件的待办。",
			Summary: "查询待办：没有符合条件的待办",
		}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "共有 %d 条待办（状态：%s），显示前 %d 条：", total, todoStatusLabel(status), len(list))
	for i, t := range list {
		b.WriteString(fmt.Sprintf("\n%d. %s（任务 ID：%s；状态：%s",
			i+1, truncateRunesN(t.Title, todoToolTitleMaxRunes), t.ID, todoStatusLabel(t.Status)))
		if t.DueAt != nil {
			b.WriteString("；截止：" + toolTimeText(t.DueAt))
		}
		if t.RemindAt != nil {
			b.WriteString("；提醒：" + toolTimeText(t.RemindAt))
		}
		if rep := todoRepeatText(t.RepeatRule); rep != "" {
			b.WriteString("；重复：" + rep)
		}
		b.WriteString("）")
	}
	if total > int64(len(list)) {
		b.WriteString(fmt.Sprintf("\n（共 %d 条，仅显示前 %d 条，可用 status 或更小的范围让用户缩小查询）",
			total, len(list)))
	}
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: fmt.Sprintf("查询待办返回 %d 条（共 %d 条）", len(list), total),
	}, nil
}

// todoComplete 完成待办：task_id 必填；不存在或不属于当前用户按同一口径
// 回复（待办模块对两者都返回 404，这里不区分，不泄露他人任务的存在性）。
func (s *Service) todoComplete(ctx context.Context, p *genParams, a *todoToolArgs) (agentkit.ToolResult, error) {
	taskID := strings.TrimSpace(a.TaskID)
	if taskID == "" {
		return agentkit.ToolResult{}, errors.New("完成任务需要 task_id：先用 list 动作查询待办列表获取任务 ID")
	}
	if !validUUID(taskID) {
		return agentkit.ToolResult{}, errors.New("task_id 需是任务 ID（UUID 格式），请从 list 的结果里原样取用")
	}
	t, err := s.todoOps.Complete(ctx, p.userID, taskID)
	if err != nil {
		if errs.From(err).Code == errs.CodeNotFound {
			return agentkit.ToolResult{}, errors.New("没有找到这条待办：任务 ID 可能不对，或不属于当前用户。" +
				"可以先用 list 动作查看待办列表")
		}
		return agentkit.ToolResult{}, s.todoToolErrText(p, "complete", err)
	}
	var b strings.Builder
	b.WriteString("已完成待办「" + truncateRunesN(t.Title, todoToolTitleMaxRunes) + "」。")
	b.WriteString("\n可以在待办页面重新打开。")
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: "已完成待办「" + truncateRunesN(t.Title, 30) + "」",
	}, nil
}

// toolJSONField 从工具参数的 JSON 解码错误里提取能定位到的字段名（顶层
// 不是对象等情形取不到，返回空串）。只取字段名不给值：带上值等于把用户
// 输入原样回显进模型上下文。
func toolJSONField(err error) string {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) && te.Field != "" {
		return te.Field
	}
	return ""
}

// toolGatewayErrText 是待办与记账两个内置工具共用的错误收敛。业务校验类
// 错误（非 10000）把模块给的中文说明交给模型，模型据此纠正参数；内部错误
// 必须在服务端留一条 Warn（数据库故障等不能无声吞掉），给模型只回通用
// 文案——errs.From 对未知错误恒返回内部错误，原始错误可能带 SQL 等细节，
// 也不能把用户输入全文写进日志，只带会话 ID 与动作。
func (s *Service) toolGatewayErrText(p *genParams, action, fallback string, err error) error {
	be := errs.From(err)
	if be.Code != errs.CodeInternal {
		if be.UserMsg != "" {
			return errors.New(be.UserMsg)
		}
		return errors.New(fallback)
	}
	ev := s.log.Warn().Err(err).Str("detail", be.Detail())
	if p.conversationID != "" {
		ev = ev.Str("conversation_id", p.conversationID)
	}
	ev.Str("action", action).Msg("内置工具调用失败：网关返回内部错误")
	return errors.New(fallback)
}

// todoToolErrText 把待办模块的错误收敛成给模型的中文说明：业务错误只取
// 中文说明（如「title 不能超过 200 个字符」，模型据此纠正参数）；内部错误
// 在服务端留痕后按通用文案回复（见 toolGatewayErrText）。
func (s *Service) todoToolErrText(p *genParams, action string, err error) error {
	return s.toolGatewayErrText(p, action, "待办操作失败，请稍后重试", err)
}

// toolTimeText 输出带时区的 ISO-8601（展示时区固定 UTC+8，与记账月份归属
// 同一口径）；t 为 nil 返回「未设置」。
func toolTimeText(t *time.Time) string {
	if t == nil {
		return "未设置"
	}
	return t.In(toolTZCN).Format(time.RFC3339)
}

// todoStatusLabel 返回状态的中文展示，未知状态原样返回。
func todoStatusLabel(status string) string {
	if label, ok := todoStatusLabels[status]; ok {
		return label
	}
	return status
}

// todoRepeatText 渲染重复规则的可读说明（如「每 2 周」「每天，共 5 次」）；
// 没有重复规则返回空串。
func todoRepeatText(r *TodoRepeatRule) string {
	if r == nil {
		return ""
	}
	freq := map[string]string{
		"daily": "天", "weekly": "周", "monthly": "月", "yearly": "年",
	}[r.Freq]
	if freq == "" {
		return r.Freq
	}
	interval := r.Interval
	text := "每" + freq
	if interval > 1 {
		text = fmt.Sprintf("每 %d %s", interval, freq)
	}
	// 次数与终止时刻无条件追加：interval ≤ 1 时也带 count/until（用户要求
	// 「提醒 5 次」时，结果文本不提次数模型和用户都没法核对落库是否符合）
	if r.Count != nil {
		text += fmt.Sprintf("，共 %d 次", *r.Count)
	}
	if r.Until != nil {
		text += "，至 " + toolTimeText(r.Until)
	}
	return text
}
