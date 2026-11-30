// 换头像工具（agent_avatar）在对话运行时的装配与执行：用户明确要求「给这个
// 智能体换个头像 / 生成个头像」时，经智能体模块的生成编排发起生图（与独立
// 接口同一入口：同一份每用户每小时 5 次的限速、同一套构图约束），同步等待
// 最多约 50 秒；换上返回成功，超时告知模型头像会在后台自动换上。生成的图片
// 同时登记进本轮 attachments（复用对话生图的挂回流程，等待窗口外完成的由
// 生图模块异步回挂），用户在对话里能看到画了什么。
// 三个装配条件缺一不可：当前智能体是用户自己的自建智能体（内置不可改）、
// 智能体勾选了 image_generation（按张计费的功能不默认打开）、生图渠道可用。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// agentAvatarToolName 是换头像工具的模型侧名称（隐式工具，不在
// builtinToolNames / EnabledTool 枚举里）。
const agentAvatarToolName = "agent_avatar"

// agentAvatarToolMaxCalls 是每次生成允许的调用次数上限（防循环；每张图都
// 按张计费，一轮内反复换头像没有合理场景）。
const agentAvatarToolMaxCalls = 1

// capabilityImageGeneration 与渠道模块的能力取值一致（装配判断用）。
const capabilityImageGeneration = "image_generation"

// agentAvatarToolDescription 是工具给模型看的说明：仅在用户明确要求换头像
// / 生成头像时调用、按张计费、提示词语言口径。
const agentAvatarToolDescription = "为当前智能体生成一张新头像并自动换上。" +
	"仅在用户明确要求给智能体换头像 / 生成头像时调用；每张按张计费，同一需求不要重复调用。" +
	"prompt 用英文或中英文混合的画面描述，写明主体、风格、配色与构图（服务端会自动加上" +
	"「正方形、主体居中、背景简洁」的构图约束）。生成约需半分钟；超时后任务会在后台继续，" +
	"完成后头像自动换上、图片也会附在这条回答里。"

// agentAvatarToolParams 是工具参数 schema：只有一段画面描述（1-500 字，
// 与独立接口契约一致）。
const agentAvatarToolParams = `{"type":"object","properties":{` +
	`"prompt":{"type":"string","minLength":1,"maxLength":500,"description":"头像的画面描述（1 到 500 字），英文或中英文混合，写明主体、风格与配色"}` +
	`},"required":["prompt"]}`

// AgentAvatarOutcome 是一次头像生成的归一结果（对话模块视角的最小形状）。
type AgentAvatarOutcome struct {
	// Applied 为 true 表示头像已换上。
	Applied bool
	// JobID 是生图任务 ID（未完成时的关注入口）。
	JobID string
	// FileID 是任务成功时生成的图片文件 ID（挂到本轮助手消息展示用；
	// 任务未完成时为空）。
	FileID string
	// ApplyFailed 为 true 表示图片已生成但后台换头像失败（原因见
	// ApplyErrMsg）：工具结果要说「头像已生成，但没能换上」，不能让用户
	// 以为稍后会自动换上。
	ApplyFailed bool
	ApplyErrMsg string
}

// AgentAvatarGen 是本模块向智能体模块声明的头像生成窄接口（隐式工具
// agent_avatar）。实现由注册文件适配；为 nil 时（未接线）工具不装配。
type AgentAvatarGen interface {
	// GenerateFromConversation 与独立接口同一编排：归属校验（内置与别人的
	// 智能体一律拒绝）、限速（与独立接口共用每用户每小时 5 次的桶）、渠道
	// 校验、提交生图任务并同步等待。conversationID/messageID 是本轮助手
	// 消息（任务挂上去，等待窗口外完成的图由生图模块异步回挂）。
	GenerateFromConversation(ctx context.Context, userID, agentID, conversationID, messageID, prompt string) (AgentAvatarOutcome, error)
}

// agentAvatarTool 装配换头像工具：网关未接线时返回 nil（不装配）。
// 非敏感（改的是用户自己的智能体形象），按张计费的花费保护靠装配条件
// （image_generation 勾选 + 渠道可用 + 每小时限速）与无头闸门（headless
// 不装配，与生图工具同一口径：按张计费而用户不在场不能花钱）。
func (s *Service) agentAvatarTool(p *genParams, guard *callCounter) agentkit.Tool {
	if s.avatarOps == nil {
		return nil
	}
	return agentkit.NewFuncTool(agentAvatarToolName, agentAvatarToolDescription,
		json.RawMessage(agentAvatarToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execAgentAvatar(ctx, p, guard, args)
		})
}

// agentAvatarArgs 是工具参数的解析形状（schema 之外的键忽略）。
type agentAvatarArgs struct {
	Prompt string `json:"prompt"`
}

// execAgentAvatar 是换头像工具的执行体：调智能体模块的编排，按结局拼工具
// 结果。失败把中文原因交给模型转达用户。
func (s *Service) execAgentAvatar(ctx context.Context, p *genParams, guard *callCounter, args json.RawMessage) (agentkit.ToolResult, error) {
	if guard != nil && !guard.allow() {
		return agentkit.ToolResult{}, fmt.Errorf("这轮回答里生成头像的次数已达上限（%d 次），请先把结果告诉用户", agentAvatarToolMaxCalls)
	}
	var a agentAvatarArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return agentkit.ToolResult{}, errors.New("参数不合法：prompt 必填（1 到 500 字的画面描述）")
	}
	a.Prompt = strings.TrimSpace(a.Prompt)
	if a.Prompt == "" {
		return agentkit.ToolResult{}, errors.New("头像画面描述不能为空，请写明主体、风格与配色")
	}
	out, err := s.avatarOps.GenerateFromConversation(ctx, p.userID, p.agent.ID, p.conversationID, p.assistantMsgID, a.Prompt)
	if err != nil {
		return agentkit.ToolResult{}, agentAvatarErrText(err)
	}
	// 任务已成功（或压线成功）：把生成图登记进本轮 attachments，用户在
	// 对话里能看到画了什么；窗口外完成的由生图模块异步回挂（同一入口幂等）
	if out.FileID != "" && p.genImages != nil {
		p.genImages.add(out.FileID)
	}
	if out.Applied {
		return agentkit.ToolResult{
			Content: "新头像已生成并换上，图片已附在本条回答里。请告知用户头像已更新，界面主题色也会跟随新头像。",
			Summary: "已更换头像",
		}, nil
	}
	if out.ApplyFailed {
		return agentkit.ToolResult{
			Content: "头像图片已生成完成（已附在本条回答里），但没能自动换上：" + out.ApplyErrMsg +
				"。请把这个结果如实告诉用户，不要说稍后会自动换上。",
			Summary: "头像已生成，但没能换上：" + out.ApplyErrMsg,
		}, nil
	}
	if out.FileID != "" {
		return agentkit.ToolResult{
			Content: "头像图片已生成完成（已附在本条回答里），正在后台自动换上，稍后生效。",
			Summary: "头像生成中，稍后自动换上",
		}, nil
	}
	return agentkit.ToolResult{
		Content: "头像仍在生成中，本次回答先不等待。任务会在后台继续完成，完成后头像会自动换上，图片也会自动附在这条回答里。",
		Summary: "头像生成中，稍后自动换上",
	}, nil
}

// agentAvatarErrText 把编排失败收敛成给模型的中文说明：限速（10006）明确
// 让用户稍后再试，其余取业务错误的中文说明（如 404「智能体不存在」、
// 「该能力还没有可用的服务渠道」），未知错误按通用文案。
func agentAvatarErrText(err error) error {
	if errs.From(err).Code == errs.CodeRateLimited {
		return errors.New("生成头像的次数已达上限（每小时 5 次），请告知用户稍后再试")
	}
	if msg := errs.From(err).UserMsg; msg != "" {
		return errors.New(msg)
	}
	return errors.New("头像生成任务发起失败，请稍后重试")
}
