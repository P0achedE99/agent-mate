// 速记工具在对话运行时的装配与执行（主对话第二棒）：用户在对话里说
// 「这家店不错记一下」「把我刚说的存成速记」时，智能体经 VoiceNoteGateway
// 代用户把一段文字存成速记（来源标 text、记下来源会话），或按标签查询
// 最近记下的速记。与 memory_manage 同类的隐式工具：不在 EnabledTool 枚举
// 里、智能体不可勾选、只在主对话里默认可用；每次生成最多调用 5 次（防
// 「记一条 → 复述 → 再记」的循环空转）。不走敏感操作确认：只写用户自己
// 的速记数据、可随时在速记页改删。网关未接线时工具不装配。工具是无共享
// 状态的纯调用（运行器并发执行同轮的多个工具时各自经网关访问当前用户的
// 数据），无需加锁。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
)

// agentToolVoiceNoteManage 是速记工具的模型侧名称（隐式工具，不在
// builtinToolNames / EnabledTool 枚举里）。
const agentToolVoiceNoteManage = "voice_note_manage"

// voiceNoteToolMaxCalls 是每次生成允许的调用次数上限（防循环）。
const voiceNoteToolMaxCalls = 5

// 速记工具的参数口径：创建正文的长度上限与速记模块的 from-text 接口一致
// （4000 字）；列表条数默认 5、上限 10（对话里只做「最近记了什么」的查询）。
const (
	voiceNoteToolTextMaxRunes  = 4000
	voiceNoteToolDefaultLimit  = 5
	voiceNoteToolMaxLimit      = 10
	voiceNoteToolTextMaxShow   = 120 // 结果文本里正文的截断上限（模型只需知道大意）
	voiceNoteToolTitleMaxRunes = 60  // 结果文本里标题的截断上限
)

// voiceNoteToolDescription 是工具给模型看的说明：两个动作、何时调用、
// 与待办 / 记账的分工（速记是「原话存档」，不是结构化任务）。
const voiceNoteToolDescription = "帮用户把一段话原样存成速记（文字便签）。当用户想随手记一段不需要结构化的内容" +
	"（「这家店不错记一下」「把我刚说的存下来」）、或想查最近记过什么（「我昨天记了什么」）时使用。" +
	"action=create 把用户的话作为 text 原样存成速记（不超过 4000 字），不要改写或总结；" +
	"action=list 查询最近的速记。要记待办或提醒请用 todo_manage，要记账请用 expense_manage。" +
	"只操作用户自己的速记；记下后告知用户可在速记页查看或修改。"

// voiceNoteToolParams 是工具参数 schema：action 必填，其余字段按动作选用。
const voiceNoteToolParams = `{"type":"object","properties":{` +
	`"action":{"type":"string","enum":["create","list"],"description":"create 记一条速记、list 查询最近的速记"},` +
	`"title":{"type":"string","maxLength":200,"description":"速记标题（create 可选），省略由服务端按日期命名"},` +
	`"text":{"type":"string","maxLength":4000,"description":"速记正文（create 必填，1 到 4000 字），原样记录用户说的话"},` +
	`"tags":{"type":"array","maxItems":20,"items":{"type":"string","maxLength":30},"description":"标签（create 可选），每项 1 到 30 字"},` +
	`"limit":{"type":"integer","minimum":1,"maximum":10,"description":"list 返回条数上限，默认 5，最大 10"},` +
	`"tag":{"type":"string","maxLength":30,"description":"list 按标签过滤（可选）"}` +
	`},"required":["action"]}`

// VoiceNoteCreateInput 是对话里创建文字速记的归一入参；SourceConversationID
// 由执行体填当前会话（速记详情可追溯到发起对话）。
type VoiceNoteCreateInput struct {
	Title                string
	Text                 string
	Tags                 []string
	SourceConversationID string
}

// VoiceNoteView 是对话模块视角下的一条速记（对话用不到的投影列不进视图）。
type VoiceNoteView struct {
	ID        string
	Title     string
	Text      string
	Tags      []string
	Source    string
	CreatedAt time.Time
}

// VoiceNoteGateway 是本模块向速记模块声明的窄接口：文字创建与最近列表。
// 实现由注册文件适配；为 nil 时（未接线）voice_note_manage 工具不装配。
// 全部方法按 userID 隔离，越权与非存在由速记模块处理。
type VoiceNoteGateway interface {
	// CreateFromText 以一段文字创建速记（来源标 text），返回创建后的视图。
	CreateFromText(ctx context.Context, userID string, in VoiceNoteCreateInput) (VoiceNoteView, error)
	// List 返回最近的速记（创建时间倒序至多 limit 条）与总数；tag 非空按标签过滤。
	List(ctx context.Context, userID string, limit int, tag string) ([]VoiceNoteView, int64, error)
}

// voiceNoteManageTool 装配速记工具（非敏感）。调用方已保证网关接线；
// guard 是本轮的调用计数（buildTools 每轮新建）。
func (s *Service) voiceNoteManageTool(p *genParams, guard *callCounter) agentkit.Tool {
	return agentkit.NewFuncTool(agentToolVoiceNoteManage, voiceNoteToolDescription,
		json.RawMessage(voiceNoteToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execVoiceNoteManage(ctx, p, guard, args)
		})
}

// voiceNoteToolArgs 是工具参数的解析形状（schema 之外的键忽略）。
type voiceNoteToolArgs struct {
	Action string   `json:"action"`
	Title  string   `json:"title"`
	Text   string   `json:"text"`
	Tags   []string `json:"tags"`
	Limit  *int     `json:"limit"`
	Tag    string   `json:"tag"`
}

// execVoiceNoteManage 是速记工具的执行体：按 action 分发。超限、参数不合法
// 返回中文说明让模型自行纠正；业务错误只取速记模块的中文说明，不透传内部
// 细节（与待办工具同一口径）。
func (s *Service) execVoiceNoteManage(ctx context.Context, p *genParams, guard *callCounter, args json.RawMessage) (agentkit.ToolResult, error) {
	if guard != nil && !guard.allow() {
		return agentkit.ToolResult{}, fmt.Errorf("这轮回答里记速记的次数已达上限（%d 次），请先把结果告诉用户", voiceNoteToolMaxCalls)
	}
	var a voiceNoteToolArgs
	if err := json.Unmarshal(args, &a); err != nil {
		msg := "参数不合法："
		if f := toolJSONField(err); f != "" {
			msg += f + " 字段的 JSON 类型不对，请按参数说明传值；"
		}
		msg += "action 必填（create、list 之一）"
		return agentkit.ToolResult{}, errors.New(msg)
	}
	switch a.Action {
	case "create":
		return s.voiceNoteCreate(ctx, p, &a)
	case "list":
		return s.voiceNoteList(ctx, p, &a)
	default:
		return agentkit.ToolResult{}, errors.New("action 只支持 create、list")
	}
}

// voiceNoteCreate 记一条文字速记：text 必填（模型应原样记录用户的话），
// 来源会话带当前会话 ID（无头运行不记——主对话永不是无头会话，判断只是
// 防御）。结果文本按简报口径回「已记下速记：<标题>（可在速记页查看）」。
func (s *Service) voiceNoteCreate(ctx context.Context, p *genParams, a *voiceNoteToolArgs) (agentkit.ToolResult, error) {
	text := strings.TrimSpace(a.Text)
	if text == "" {
		return agentkit.ToolResult{}, errors.New("创建速记需要 text：请把用户要记的内容原样放进 text")
	}
	if len([]rune(text)) > voiceNoteToolTextMaxRunes {
		return agentkit.ToolResult{}, fmt.Errorf("text 不能超过 %d 字：请让用户精简后再记", voiceNoteToolTextMaxRunes)
	}
	in := VoiceNoteCreateInput{
		Title:                strings.TrimSpace(a.Title),
		Text:                 text,
		Tags:                 a.Tags,
		SourceConversationID: p.conversationID,
	}
	if p.headless {
		in.SourceConversationID = ""
	}
	v, err := s.voiceNoteOps.CreateFromText(ctx, p.userID, in)
	if err != nil {
		return agentkit.ToolResult{}, s.voiceNoteToolErrText(p, "create", err)
	}
	title := v.Title
	if title == "" {
		title = truncateRunesN(text, voiceNoteToolTitleMaxRunes)
	}
	return agentkit.ToolResult{
		Content: "已记下速记：「" + truncateRunesN(title, voiceNoteToolTitleMaxRunes) + "」（可在速记页查看）" +
			"\n正文：" + truncateRunesN(text, voiceNoteToolTextMaxShow) +
			"\n可以在速记页面修改或删除这条速记。",
		Summary: "已记下速记「" + truncateRunesN(title, 30) + "」",
	}, nil
}

// voiceNoteList 查询最近的速记：默认 5 条、上限 10 条，可按标签过滤；
// 超长说明总数。
func (s *Service) voiceNoteList(ctx context.Context, p *genParams, a *voiceNoteToolArgs) (agentkit.ToolResult, error) {
	limit := voiceNoteToolDefaultLimit
	if a.Limit != nil {
		if *a.Limit < 1 || *a.Limit > voiceNoteToolMaxLimit {
			return agentkit.ToolResult{}, fmt.Errorf("limit 需在 1 到 %d 之间", voiceNoteToolMaxLimit)
		}
		limit = *a.Limit
	}
	list, total, err := s.voiceNoteOps.List(ctx, p.userID, limit, strings.TrimSpace(a.Tag))
	if err != nil {
		return agentkit.ToolResult{}, s.voiceNoteToolErrText(p, "list", err)
	}
	if len(list) == 0 {
		return agentkit.ToolResult{
			Content: "没有找到符合条件的速记。",
			Summary: "查询速记：没有符合条件的速记",
		}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "最近的速记（共 %d 条，显示 %d 条）：", total, len(list))
	for i, v := range list {
		b.WriteString(fmt.Sprintf("\n%d. %s（ID：%s；记于 %s",
			i+1, truncateRunesN(v.Title, voiceNoteToolTitleMaxRunes), v.ID,
			v.CreatedAt.In(toolTZCN).Format("2006-01-02 15:04")))
		if len(v.Tags) > 0 {
			b.WriteString("；标签：" + strings.Join(v.Tags, "、"))
		}
		if t := strings.TrimSpace(v.Text); t != "" {
			b.WriteString("）\n   " + truncateRunesN(t, voiceNoteToolTextMaxShow))
		} else {
			b.WriteString("）")
		}
	}
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: fmt.Sprintf("查询速记返回 %d 条（共 %d 条）", len(list), total),
	}, nil
}

// voiceNoteToolErrText 把速记模块的错误收敛成给模型的中文说明：业务错误
// 只取中文说明（如「正文不能为空」）；内部错误在服务端留痕后按通用文案
// 回复（与待办工具同一口径）。
func (s *Service) voiceNoteToolErrText(p *genParams, action string, err error) error {
	return s.toolGatewayErrText(p, action, "速记操作失败，请稍后重试", err)
}
