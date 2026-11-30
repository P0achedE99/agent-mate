// 生视频工具在对话运行时的装配与执行：enabled_tools 里的 video_generation
// 经 VideoGenGateway 提交生视频任务（挂到本轮回答的助手消息上）后立刻返回，
// 不等待——一段 5 秒的视频要 3-6 分钟，同步等待不现实。任务由生视频模块的
// 周期任务异步执行，成功后把成片回挂到这条助手消息并广播 message.updated
// （见 attach.go），失败 / 超时不挂、只保留任务记录。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// generateVideoToolName 是对话里生视频工具的模型侧名称。
const generateVideoToolName = "generate_video"

// 生视频工具的参数边界：与契约 VideoGenerateRequest 一致（prompt 1-2000 字、
// seconds 1-120 秒默认 5、size 最长 32 字符默认 720p）。取值是否被上游接受
// 由生视频模块在轮询时验证（渠道模型的能力以联调为准）。
const (
	videoPromptMaxRunes = 2000
	videoMinSeconds     = 1
	videoMaxSeconds     = 120
	videoDefaultSeconds = 5
	videoDefaultSize    = "720p"
	videoMaxSizeRunes   = 32
)

// videoGenToolDescription 是工具给模型看的说明：写清异步口径（提交即返回、
// 完成后自动附在本条回答里）与计费保护，防止模型重复调用空等。
const videoGenToolDescription = "为用户生成一段视频。异步执行：提交后立即返回，" +
	"生成约需 3 到 6 分钟，完成后视频会自动附在这条回答里，不要为等待结果重复调用。" +
	"提示词要具体：写明主体、动作、镜头与画面风格。计费保护：同一时间只能有一个" +
	"生成中的任务、每天最多 10 个、1 分钟内相同提示词不会重复创建。" +
	"首帧图（图生视频）暂不支持。"

// videoGenToolParams 是工具参数 schema：与契约 VideoGenerateRequest 对应
// （prompt 必填；seconds/size 可选）。description 是给用户看的一句话说明，
// 由模型填写、只在工具事件的摘要里展示。首帧图这一版不开放：首帧需要先
// 走图片上传流程，交互复杂，留到以后。
const videoGenToolParams = `{"type":"object","properties":{` +
	`"prompt":{"type":"string","minLength":1,"maxLength":2000,"description":"生视频提示词（1 到 2000 字），描述画面内容、动作与镜头"},` +
	`"seconds":{"type":"integer","minimum":1,"maximum":120,"description":"视频时长（秒），省略取 5"},` +
	`"size":{"type":"string","maxLength":32,"description":"分辨率档位，如 720p；省略取 720p"},` +
	`"description":{"type":"string","maxLength":100,"description":"给用户看的一句话说明（模型填写），展示在工具过程里"}` +
	`},"required":["prompt"]}`

// videoGenTool 装配生视频工具：网关未接线时返回 nil（不装配）。非敏感：
// 生成动作没有破坏性，费用保护由生视频模块的上限兜底。
func (s *Service) videoGenTool(p *genParams) agentkit.Tool {
	if s.videoGen == nil {
		return nil
	}
	return agentkit.NewFuncTool(generateVideoToolName, videoGenToolDescription,
		json.RawMessage(videoGenToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execVideoGen(ctx, p, args)
		})
}

// videoGenArgs 是工具参数的解析形状（schema 之外的键忽略）。
type videoGenArgs struct {
	Prompt      string `json:"prompt"`
	Seconds     int    `json:"seconds"`
	Size        string `json:"size"`
	Description string `json:"description"`
}

// execVideoGen 是生视频工具的执行体：校验参数 → 提交任务（带会话归属）→
// 立即返回。不轮询不等待；成功与失败都由生视频模块的周期任务收尾（成功
// 回挂成片并发 message.updated，失败只留任务记录）。业务错误（14400-14407）
// 转成中文说明回给模型，让它转告用户，不中断对话。
func (s *Service) execVideoGen(ctx context.Context, p *genParams, args json.RawMessage) (agentkit.ToolResult, error) {
	var in videoGenArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return agentkit.ToolResult{}, errors.New("生视频参数不合法：prompt 必填（1 到 2000 字）")
	}
	in.Prompt = strings.TrimSpace(in.Prompt)
	if in.Prompt == "" {
		return agentkit.ToolResult{}, errors.New("生视频提示词不能为空，请描述想生成的画面")
	}
	if utf8.RuneCountInString(in.Prompt) > videoPromptMaxRunes {
		return agentkit.ToolResult{}, errors.New("生视频提示词不能超过 2000 字")
	}
	seconds := in.Seconds
	if seconds == 0 {
		seconds = videoDefaultSeconds
	}
	if seconds < videoMinSeconds || seconds > videoMaxSeconds {
		return agentkit.ToolResult{}, errors.New("视频时长须在 1 到 120 秒之间")
	}
	size := strings.TrimSpace(in.Size)
	if utf8.RuneCountInString(size) > videoMaxSizeRunes {
		return agentkit.ToolResult{}, errors.New("分辨率档位过长，请用 720p 这样的简短写法")
	}

	if _, err := s.videoGen.Submit(ctx, p.userID, VideoGenInput{
		Prompt:         in.Prompt,
		Seconds:        seconds,
		Size:           size,
		ConversationID: p.conversationID,
		MessageID:      p.assistantMsgID,
	}); err != nil {
		return agentkit.ToolResult{}, videoGenSubmitErrText(err)
	}
	summary := "视频生成任务已提交"
	if desc := strings.TrimSpace(in.Description); desc != "" {
		summary = "视频生成任务已提交：" + truncateRunesN(desc, 60)
	}
	return agentkit.ToolResult{
		Content: "视频已开始生成（约 3-6 分钟），完成后会自动附在这条回答里；" +
			"现在可以先回别的。请用一句话告知用户视频正在生成，不要重复调用本工具等待结果。",
		Summary: summary,
	}, nil
}

// videoGenSubmitErrText 把提交失败收敛成给模型的中文说明：生视频的业务错误
// （14401 无渠道、14402 并发上限、14403 每日上限、14404 渠道或模型不合法等）
// 自带面向用户的中文说明，原样透出让模型转告；未知错误按通用文案收敛，
// 不把内部细节泄给模型。
func videoGenSubmitErrText(err error) error {
	if msg := errs.From(err).UserMsg; msg != "" {
		return errors.New(msg)
	}
	return errors.New("视频生成任务提交失败，请稍后重试")
}
