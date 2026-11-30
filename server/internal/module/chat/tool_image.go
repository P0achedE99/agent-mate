// 生图工具（F12）在对话运行时的装配与执行：enabled_tools 里的 image_generation
// 经 ImageGenGateway 创建生图任务（挂到本轮回答的助手消息上），同步等待最多
// 55 秒；生成成功把图片文件登记进收尾要写的 attachments，超时则告知模型任务
// 仍在后台继续（不取消）。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// generateImageToolName 是对话里生图工具的模型侧名称。
const generateImageToolName = "generate_image"

// 生图工具的等待口径：生图 28-43 秒出图，同步等 55 秒能覆盖绝大多数请求；
// 超时的任务在后台继续（生图模块自己执行），只是本轮回答不再等它。
// 用变量便于测试缩短（生产值 55 秒 / 轮询 2 秒）。
var (
	imageGenWaitBudget = 55 * time.Second
	imageGenPollStep   = 2 * time.Second
	// imageGenPresignTTL 是工具结果里给模型转述的图片访问地址有效期。
	imageGenPresignTTL = time.Hour
)

// imageGenToolDescription 是工具给模型看的说明：写清每次只生成 1 张、按张
// 计费，提示词要具体（生图按张计费，描述含糊导致的返工就是真实费用）。
const imageGenToolDescription = "为用户生成一张图片。每次调用只生成 1 张、按张计费，" +
	"不要为同一需求重复调用。提示词要具体：写明主体、场景、风格、构图与色调，" +
	"得到的效果远好于笼统描述。生成约需半分钟；超过约 1 分钟未完成时任务会在后台继续，" +
	"完成后会自动附在这条回答里。"

// imageGenToolParams 是工具参数 schema：与契约 ImageGenerateRequest 的可选
// 参数一一对应（prompt 必填；size/quality/background/reference_image_file_id
// 可选，取值即契约枚举）。model 不开放：统一用用户生图渠道的第一模型。
// reference_image_file_id 的已知限制：对话里的图片附件只以内容块注入模型，
// 模型看不到文件 ID，所以这个参数只有在用户正文里显式给出 ID 时才会带值；
// 描述按「用户提供的文件 ID」口径书写，归属与类型校验在生图模块完成。
const imageGenToolParams = `{"type":"object","properties":{` +
	`"prompt":{"type":"string","minLength":1,"maxLength":4000,"description":"生图提示词（1 到 4000 字），要具体"},` +
	`"size":{"type":"string","enum":["auto","1024x1024","1024x1536","1536x1024"],"description":"图片尺寸；省略或 auto 交由上游决定"},` +
	`"quality":{"type":"string","enum":["auto","low","medium","high"],"description":"生成质量；省略或 auto 交由上游决定"},` +
	`"background":{"type":"string","enum":["auto","transparent","opaque"],"description":"背景处理；transparent 为透明底"},` +
	`"reference_image_file_id":{"type":"string","description":"参考图文件 ID（图生图）：用户在消息里提供的本会话图片文件 ID，提供后按参考图生成"}` +
	`},"required":["prompt"]}`

// imageGenTool 装配生图工具：网关未接线时返回 nil（不装配）。非敏感：
// 生成动作没有破坏性，计费上限由生图模块的在途上限兜底。
func (s *Service) imageGenTool(p *genParams) agentkit.Tool {
	if s.imagegen == nil {
		return nil
	}
	return agentkit.NewFuncTool(generateImageToolName, imageGenToolDescription,
		json.RawMessage(imageGenToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execImageGen(ctx, p, args)
		})
}

// imageGenArgs 是工具参数的解析形状（schema 之外的键忽略）。
type imageGenArgs struct {
	Prompt               string `json:"prompt"`
	Size                 string `json:"size"`
	Quality              string `json:"quality"`
	Background           string `json:"background"`
	ReferenceImageFileID string `json:"reference_image_file_id"`
}

// execImageGen 是生图工具的执行体：创建任务 → 每 2 秒查一次、最多等 55 秒。
//   - 成功：工具结果给出图片访问地址并说明已附在本条回答里；文件 ID 登记
//     进收尾的 attachments；
//   - 超时：返回「仍在生成」的结果（不是错误），任务继续跑、不取消；
//   - 失败：中文说明；在途上限（429/10006）明确告诉模型让用户稍后再试。
func (s *Service) execImageGen(ctx context.Context, p *genParams, args json.RawMessage) (agentkit.ToolResult, error) {
	var in imageGenArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return agentkit.ToolResult{}, errors.New("生图参数不合法：prompt 必填（1 到 4000 字）")
	}
	in.Prompt = strings.TrimSpace(in.Prompt)
	if in.Prompt == "" {
		return agentkit.ToolResult{}, errors.New("生图提示词不能为空，请描述想生成的画面")
	}
	jobID, err := s.imagegen.Create(ctx, p.userID, ImageGenInput{
		Prompt:               in.Prompt,
		Size:                 in.Size,
		Quality:              in.Quality,
		Background:           in.Background,
		ReferenceImageFileID: in.ReferenceImageFileID,
		ConversationID:       p.conversationID,
		MessageID:            p.assistantMsgID,
	})
	if err != nil {
		return agentkit.ToolResult{}, imageGenCreateErrText(err)
	}

	deadline := time.Now().Add(imageGenWaitBudget)
	for {
		st, gerr := s.imagegen.Get(ctx, p.userID, jobID)
		if gerr == nil {
			switch st.Status {
			case "succeeded":
				return s.imageGenSucceeded(ctx, p, st.FileID)
			case "failed":
				msg := st.ErrMsg
				if msg == "" {
					msg = "图片生成失败，请调整提示词后重试"
				}
				return agentkit.ToolResult{}, errors.New(msg)
			case "canceled":
				return agentkit.ToolResult{}, errors.New("图片生成任务已被用户取消")
			}
		}
		// 查询失败（网络/数据库抖动）不放弃：到点前继续轮询
		if time.Now().After(deadline) {
			// 超时不是错误：任务在后台继续，不取消。等待窗口外完成的图由
			// 生图的周期任务异步回挂到这条助手消息（见 imagegen 的
			// ConversationAttacher），所以这里承诺「完成后自动附上」
			return agentkit.ToolResult{
				Content: "图片仍在生成中，本次回答先不等待。任务会在后台继续完成，完成后会自动附在这条回答里。",
				Summary: "图片生成超时，任务仍在后台进行",
			}, nil
		}
		select {
		case <-ctx.Done():
			// 停止生成与整体超时都走到这里：不取消远端任务，停止轮询。
			// 摘要要区分两种情形——只有用户真的点了停止才说「回答已停止」，
			// 整体时长上限截断时不能伪装成用户停止
			summary := "生成已超时，图片任务仍在后台进行"
			if userStopped(p.act) {
				summary = "回答已停止，图片任务仍在后台进行"
			}
			return agentkit.ToolResult{
				Content: "图片仍在生成中，任务会在后台继续完成，完成后会自动附在这条回答里。",
				Summary: summary,
			}, nil
		case <-time.After(imageGenPollStep):
		}
	}
}

// imageGenSucceeded 组装成功结果：给模型一段可转述的文本（预签名地址 +
// 「已附在本条回答里」），并把文件 ID 登记进收尾的 attachments。
func (s *Service) imageGenSucceeded(ctx context.Context, p *genParams, fileID string) (agentkit.ToolResult, error) {
	if fileID == "" {
		return agentkit.ToolResult{}, errors.New("图片生成完成但未能登记文件，请稍后重试")
	}
	if p.genImages != nil {
		p.genImages.add(fileID)
	}
	url, perr := s.files.Presign(ctx, p.userID, fileID, imageGenPresignTTL)
	content := "图片已生成完成"
	if perr == nil && url != "" {
		content += "，访问地址：" + url
	}
	content += "。\n图片已附在本条回答里，请告知用户，不要在回答里重复贴出地址。"
	return agentkit.ToolResult{
		Content: content,
		Summary: "图片生成完成，已附在回答里",
	}, nil
}

// imageGenCreateErrText 把创建任务的失败收敛成给模型的中文说明：
// 在途上限（10006）明确让用户稍后再试，其余只取业务错误的中文说明
// （如「当前没有可用的生图渠道」），未知错误按通用文案。
func imageGenCreateErrText(err error) error {
	if errs.From(err).Code == errs.CodeRateLimited {
		return errors.New("用户的同时生图任务已达上限（2 个），请告知用户稍后再试")
	}
	if msg := errs.From(err).UserMsg; msg != "" {
		return errors.New(msg)
	}
	return errors.New("图片生成任务创建失败，请稍后重试")
}

// generatedImages 收集本轮工具执行生成的图片文件 ID（生图工具在运行时的
// goroutine 写入，收尾 finalizeMessage 读取后写进助手消息的 attachments）。
// 锁保护：与 citationPool 同一并发口径。
type generatedImages struct {
	mu  sync.Mutex
	ids []string
}

// newGeneratedImages 构造收集器。
func newGeneratedImages() *generatedImages { return &generatedImages{} }

// add 登记一个文件 ID（去重）。
func (g *generatedImages) add(id string) {
	if id == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, cur := range g.ids {
		if cur == id {
			return
		}
	}
	g.ids = append(g.ids, id)
}

// snapshot 返回已登记文件 ID 的稳定副本（工具可能在途，停止生成不等待，
// 读取必须在锁内）。
func (g *generatedImages) snapshot() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.ids...)
}
