// tool_task.go 是主 agent 派发子 agent 任务的对话工具（规划书 3.9 的派发
// 一段 / T3）：用户要一件「目标明确、需要多步工具调用才能完成」的事时，
// 主 agent 经本工具把目标派给子 agent（异步执行），自己当轮只回一句确认，
// 不等待结果。与 memory_manage / automation_manage 同类的隐式工具：不在
// EnabledTool 枚举里、智能体不可勾选，只在当前智能体 allow_subagent=true
// 的普通对话里装配（无头运行本来就不装配本工具，子 agent 不能再派发
// 子 agent——只允许一层）；每次生成最多调用 1 次。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// taskContextMaxRunes 是派发任务自动背景的总长上限（与创建接口的 context
// 上限一致：4000 字，超长截断）。
const taskContextMaxRunes = 4000

// agentToolTaskDispatch 是派发工具的模型侧名称（隐式工具）。
const agentToolTaskDispatch = "task_dispatch"

// taskDispatchMaxCalls 是每次生成允许的调用次数上限（1 次：派发是重操作，
// 且当轮应结束在一句确认上）。
const taskDispatchMaxCalls = 1

// taskDispatchPromptNote 是工具可用时追加的系统提示词说明（与装配条件同
// 口径）：只有目标明确、要多步工具调用的事情才派发。
const taskDispatchPromptNote = "【派发任务】目标明确、需要多步工具调用才能完成的事情（如「把这两个网站的价格对比整理成表格」），" +
	"用 task_dispatch 派给子 agent 在后台执行：goal 写清要做成什么，context 补上必要的背景，" +
	"可选给 time_limit_minutes / max_rounds / cost_limit 约束。调用后会立刻返回任务编号，" +
	"你只需向用户回一句已派发的确认，不要等待或编造任务结果；一句话能回答的事情不要派发。"

// taskDispatchToolDescription 是工具给模型看的说明。
const taskDispatchToolDescription = "把一件目标明确、需要多步工具调用才能完成的事情派给子 agent 在后台执行。" +
	"goal 必填（要做成什么），context 可选（必要的背景），time_limit_minutes / max_rounds / cost_limit 可选（执行约束）。" +
	"调用后立即返回任务 ID：当轮只需向用户回一句「已派发」的确认，不要等待任务结果，任务完成会自动回到对话汇报。"

// taskDispatchToolParams 是工具参数 schema。
const taskDispatchToolParams = `{"type":"object","properties":{` +
	`"goal":{"type":"string","maxLength":4000,"description":"要做成什么（必填，1 到 4000 字）"},` +
	`"context":{"type":"string","maxLength":4000,"description":"必要的背景（可选）：相关事实、约束、已有结论"},` +
	`"time_limit_minutes":{"type":"integer","minimum":1,"maximum":480,"description":"时长上限（分钟，可选），缺省 90"},` +
	`"max_rounds":{"type":"integer","minimum":1,"maximum":100,"description":"工具循环轮数上限（可选）"},` +
	`"cost_limit":{"type":"integer","minimum":0,"description":"费用上限（单位分，可选）"}` +
	`},"required":["goal"]}`

// TaskDispatchInput 是派发一次任务的归一入参（agent_id / conversation_id /
// dispatch_message_id 由本模块按当前生成语境填好，实现侧不重复推断）。
type TaskDispatchInput struct {
	Goal             string
	Context          string
	TimeLimitMinutes *int
	MaxRounds        *int
	CostLimit        *int64
}

// TaskDispatchGateway 是本模块向子 agent 任务模块声明的窄接口：创建一条
// 与当前会话关联的任务并立即返回任务 ID。实现由注册文件适配；为 nil 时
// （未接线）工具不装配。
type TaskDispatchGateway interface {
	Dispatch(ctx context.Context, userID, conversationID, agentID, dispatchMessageID string, in TaskDispatchInput) (taskID string, err error)
}

// taskDispatchTool 装配派发工具（非敏感、立即返回）。guard 是本轮的调用
// 计数（buildTools 每轮新建，上限 1 次）。
func (s *Service) taskDispatchTool(p *genParams, guard *callCounter) agentkit.Tool {
	return agentkit.NewFuncTool(agentToolTaskDispatch, taskDispatchToolDescription,
		json.RawMessage(taskDispatchToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execTaskDispatch(ctx, p, guard, args)
		})
}

// taskDispatchArgs 是工具参数的解析形状。
type taskDispatchArgs struct {
	Goal             string `json:"goal"`
	Context          string `json:"context"`
	TimeLimitMinutes *int   `json:"time_limit_minutes"`
	MaxRounds        *int   `json:"max_rounds"`
	CostLimit        *int64 `json:"cost_limit"`
}

// execTaskDispatch 是派发工具的执行体：校验目标 → 拼背景（滚动摘要 +
// 用户原话，拿不到摘要只带用户原话）→ 经网关创建任务 → 立即返回。
func (s *Service) execTaskDispatch(ctx context.Context, p *genParams, guard *callCounter, args json.RawMessage) (agentkit.ToolResult, error) {
	// 先校验参数、通过后才消耗本轮的派发机会（P3：参数错误不该烧掉配额）
	var a taskDispatchArgs
	if err := json.Unmarshal(args, &a); err != nil {
		msg := "参数不合法："
		if f := toolJSONField(err); f != "" {
			msg += f + " 字段的 JSON 类型不对，请按参数说明传值；"
		}
		msg += "goal 必填（要做成什么）"
		return agentkit.ToolResult{}, errors.New(msg)
	}
	goal := strings.TrimSpace(a.Goal)
	if goal == "" {
		return agentkit.ToolResult{}, errors.New("goal 必填：请用一句话写清楚要做成什么")
	}
	if guard != nil && !guard.allow() {
		return agentkit.ToolResult{}, fmt.Errorf("这轮回答里派发任务的次数已达上限（%d 次），请把结果直接告诉用户", taskDispatchMaxCalls)
	}
	in := TaskDispatchInput{
		Goal:             goal,
		Context:          s.taskDispatchContext(p, a.Context),
		TimeLimitMinutes: a.TimeLimitMinutes,
		MaxRounds:        a.MaxRounds,
		CostLimit:        a.CostLimit,
	}
	taskID, err := s.taskOps.Dispatch(ctx, p.userID, p.conversationID, p.agent.ID, p.assistantMsgID, in)
	if err != nil {
		return agentkit.ToolResult{}, errors.New(errs.From(err).UserMsg)
	}
	content := "已派发子 agent 任务（任务 ID：" + taskID + "）。" +
		"当轮只需向用户回一句已派发的确认，不要等待或编造任务结果；任务完成会自动回到本对话汇报。"
	return agentkit.ToolResult{
		Content: content,
		Summary: "已派发子任务",
	}, nil
}

// taskDispatchContext 拼派发任务的背景：模型给的重点在前，自动附上会话
// 滚动摘要（拿不到就没有这段），总长截到背景上限内。
func (s *Service) taskDispatchContext(p *genParams, extra string) string {
	var b strings.Builder
	if c := strings.TrimSpace(extra); c != "" {
		b.WriteString(c)
	}
	if s := strings.TrimSpace(p.summaryText); s != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("【近期对话摘要】\n")
		b.WriteString(s)
	}
	out := b.String()
	if utf8.RuneCountInString(out) > taskContextMaxRunes {
		out = string([]rune(out)[:taskContextMaxRunes])
	}
	return out
}
