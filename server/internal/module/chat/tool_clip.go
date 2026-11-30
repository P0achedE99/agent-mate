// 网页剪藏工具（D10）在对话运行时的装配与执行：用户发来一个网址说「存下来 /
// 收藏 / 剪藏 / 存进知识库」时，智能体经 ClipGateway 把网页读全文并存进
// 用户的知识库（抓取与入库复用知识库模块「从链接导入」的既有能力，见
// knowledge.ClipFromURL），工具当场拿回正文前 2000 字供模型直接写摘要。
// 与 memory_manage 同类的隐式工具：不在 EnabledTool 枚举里、智能体不可勾
// 选，所有会话里可用；不可信输入的无头运行不装配（外部 payload 里的链接
// 可能指挥模型乱存）；用户一个自建知识库都没有时不装配（如实告诉用户先建
// 一个）。每次生成最多调用 3 次。目标知识库按「参数指定 → 当前智能体挂载
// 的库恰好一个 → 用户自建库恰好一个 → 都不能确定则列出清单让模型问用户」
// 选取。工具是无共享状态的纯调用，无需加锁。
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

// agentToolClipPage 是剪藏工具的模型侧名称（隐式工具，不在 builtinToolNames
// / EnabledTool 枚举里）。
const agentToolClipPage = "clip_page"

// clipToolMaxCalls 是每次生成允许的调用次数上限（防循环）。
const clipToolMaxCalls = 3

// clipToolKBResolveBudget 是装配阶段取用户知识库清单的预算（一次本地查询，
// 超时按本轮没有候选库处理，不拖慢回答）。
const clipToolKBResolveBudget = 3 * time.Second

// clipToolDescription 是工具给模型看的说明：何时调用、目标库怎么定、返回
// 什么、失败怎么办。
const clipToolDescription = "把一个网页链接存进用户的知识库（网页剪藏）：读取网页全文、" +
	"建为知识库文档并返回正文供摘要。当用户发来网址并说「存下来」「收藏」「剪藏」「存进知识库」时使用；" +
	"只是想让助手读网页内容回答问题（不保存）时不要用它。knowledge_base_id 不确定时省略：" +
	"目标库会按「当前智能体挂载的库 → 用户的知识库」自动确定，都定不下来时结果里会列出可选的知识库，" +
	"请向用户确认后再调用。同一链接在同一知识库已存过时不重复保存。"

// clipToolParams 是剪藏工具的参数 schema：url 必填，knowledge_base_id 可选。
const clipToolParams = `{"type":"object","properties":{` +
	`"url":{"type":"string","description":"要剪藏的网页链接（http 或 https，必填）"},` +
	`"knowledge_base_id":{"type":"string","description":"目标知识库 ID（可选）：用户明确指定存到哪个库时传，否则省略"}}` +
	`,"required":["url"]}`

// ClipKBRef 是剪藏工具视角下的一个用户自建知识库（只取 ID 与名称）。
type ClipKBRef struct {
	ID   string
	Name string
}

// ClipPageResult 是剪藏的归一结果（对话模块视角的最小形状）。
type ClipPageResult struct {
	// DocumentID 是新建或已有文档的 ID（前端可据它跳转知识库文档详情）。
	DocumentID string
	// DocumentTitle 是文档标题（新抓取时为抓到的网页标题）。
	DocumentTitle string
	// SourceURL 是来源链接。
	SourceURL string
	// CharCount 是正文字数（按字符计）。
	CharCount int
	// Preview 是正文的前 2000 字（模型直接写摘要用）；Existed 时为空。
	Preview string
	// Existed 标记同一链接在同一知识库里已存过（本次没有重复保存）。
	Existed bool
}

// ClipGateway 是本模块向知识库模块声明的剪藏窄接口：用户自建知识库清单与
// 剪藏入库。实现由注册文件适配；为 nil 时（未接线）clip_page 工具不装配。
// 全部方法按 userID 隔离，越权与非存在由知识库模块处理。
type ClipGateway interface {
	// ListOwnKBs 返回用户自建知识库的 ID 与名称（装配判断与目标库选取用）。
	ListOwnKBs(ctx context.Context, userID string) ([]ClipKBRef, error)
	// Clip 抓取网页并存进指定知识库（同一链接已存过时返回已有文档，
	// Existed 为 true）。抓取失败的错误 UserMsg 是给模型看的中文原因。
	Clip(ctx context.Context, userID, kbID, pageURL string) (ClipPageResult, error)
}

// clipPageTool 装配剪藏工具（非敏感）。调用方已保证网关接线且用户至少有
// 一个自建知识库；guard 是本轮的调用计数（buildTools 每轮新建）。
func (s *Service) clipPageTool(p *genParams, guard *callCounter) agentkit.Tool {
	return agentkit.NewFuncTool(agentToolClipPage, clipToolDescription,
		json.RawMessage(clipToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execClipPage(ctx, p, guard, args)
		})
}

// clipOwnKBs 取用户自建知识库清单（runGeneration 预取，装配判断与目标库
// 选取共用这一份）。网关未接线或查询失败都返回 nil（本轮不装配，失败只记
// 警告，剪藏绝不能拖慢或中断回答）。
func (s *Service) clipOwnKBs(ctx context.Context, p *genParams) []ClipKBRef {
	if s.clipOps == nil {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, clipToolKBResolveBudget)
	defer cancel()
	kbs, err := s.clipOps.ListOwnKBs(rctx, p.userID)
	if err != nil {
		ev := s.log.Warn().Err(err).Str("detail", errs.From(err).Detail())
		if p.conversationID != "" {
			ev = ev.Str("conversation_id", p.conversationID)
		}
		ev.Msg("取用户知识库清单失败，本轮不装配剪藏工具")
		p.trace.noteEvent(traceEventKBListFailed, "取用户知识库清单失败，本轮不装配剪藏工具")
		return nil
	}
	return kbs
}

// clipKBOptions 把候选库清单渲染成给模型看的选择列表（ID 与名称）。
func clipKBOptions(kbs []ClipKBRef) string {
	var b strings.Builder
	for i, kb := range kbs {
		fmt.Fprintf(&b, "\n%d. %s（knowledge_base_id：%s）", i+1, kb.Name, kb.ID)
	}
	return b.String()
}

// resolveClipKB 按简报的选取顺序定目标知识库：参数指定 → 当前智能体挂载的
// 知识库恰好一个 → 用户自建库恰好一个；都定不下来返回 ok=false（needAsk
// 区分「需要模型问用户」与「参数指定的库不可用」）。
func resolveClipKB(given string, mounted []string, own []ClipKBRef) (kbID string, ok, needAsk bool, msg string) {
	ownSet := make(map[string]string, len(own))
	for _, kb := range own {
		ownSet[kb.ID] = kb.Name
	}
	if given != "" {
		if name, hit := ownSet[given]; hit {
			return given, true, false, name
		}
		return "", false, false, "指定的知识库不存在、不是用户自建的或已删除，不能存入。用户可用的知识库：" + clipKBOptions(own)
	}
	// 智能体挂载的库里属于用户自建的恰好一个：优先用它（上下文最相关的库）
	mountedOwned := make([]string, 0, len(mounted))
	for _, id := range mounted {
		if _, hit := ownSet[id]; hit {
			mountedOwned = append(mountedOwned, id)
		}
	}
	if len(mountedOwned) == 1 {
		return mountedOwned[0], true, false, ownSet[mountedOwned[0]]
	}
	if len(own) == 1 {
		return own[0].ID, true, false, own[0].Name
	}
	// 都定不下来：让模型向用户确认（列出用户的知识库）
	return "", false, true, "需要先确认存到哪个知识库。用户的知识库：" + clipKBOptions(own) +
		"\n请向用户确认要存到哪一个，再带上 knowledge_base_id 重新调用。"
}

// execClipPage 是剪藏工具的执行体：校验链接 → 定目标库 → 经网关剪藏 →
// 按结果组装给模型的文本。网关的业务错误只取中文说明（抓取失败的原因，
// 如 404、超时），工具以错误形式回给模型但不中断对话。
func (s *Service) execClipPage(ctx context.Context, p *genParams, guard *callCounter, args json.RawMessage) (agentkit.ToolResult, error) {
	if guard != nil && !guard.allow() {
		return agentkit.ToolResult{}, fmt.Errorf("这轮回答里剪藏网页的次数已达上限（%d 次），请先把结果告诉用户", clipToolMaxCalls)
	}
	var a struct {
		URL             string `json:"url"`
		KnowledgeBaseID string `json:"knowledge_base_id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return agentkit.ToolResult{}, errors.New("参数不合法：url 必填（http 或 https 链接），knowledge_base_id 可选")
	}
	pageURL := strings.TrimSpace(a.URL)
	if !strings.HasPrefix(pageURL, "http://") && !strings.HasPrefix(pageURL, "https://") {
		return agentkit.ToolResult{}, errors.New("只支持 http 或 https 链接，请检查用户给的网址")
	}
	if len(a.KnowledgeBaseID) > 0 && !validUUID(strings.TrimSpace(a.KnowledgeBaseID)) {
		return agentkit.ToolResult{}, errors.New("knowledge_base_id 需是合法的知识库 ID（UUID）")
	}
	kbID, ok, needAsk, msg := resolveClipKB(strings.TrimSpace(a.KnowledgeBaseID), p.agent.KnowledgeBaseIDs, p.clipKBs)
	if !ok {
		if needAsk {
			// 不是失败：目标库定不下来，模型按结果文本向用户确认
			return agentkit.ToolResult{
				Content: "还没有确定要存到哪个知识库。" + msg,
				Summary: "剪藏：需要确认目标知识库",
			}, nil
		}
		return agentkit.ToolResult{
			Content: msg,
			Summary: "剪藏：目标知识库不可用",
		}, nil
	}
	res, err := s.clipOps.Clip(ctx, p.userID, kbID, pageURL)
	if err != nil {
		be := errs.From(err)
		if be.Code != errs.CodeInternal {
			if be.UserMsg != "" {
				return agentkit.ToolResult{}, errors.New(be.UserMsg)
			}
			return agentkit.ToolResult{}, errors.New("这个链接保存失败，请向用户说明")
		}
		ev := s.log.Warn().Err(err).Str("detail", be.Detail())
		if p.conversationID != "" {
			ev = ev.Str("conversation_id", p.conversationID)
		}
		ev.Msg("剪藏工具调用失败：网关返回内部错误")
		return agentkit.ToolResult{}, errors.New("网页保存失败，请稍后再试")
	}
	if res.Existed {
		return agentkit.ToolResult{
			Content: "这个链接之前已经存过：知识库里已有《" + res.DocumentTitle + "》" +
				"（文档 ID：" + res.DocumentID + "，来源链接：" + res.SourceURL + "），本次没有重复保存。" +
				"请告诉用户之前存过，不必再总结一篇新的。",
			Summary: "剪藏：链接之前已存过（" + truncateRunesN(res.DocumentTitle, 30) + "）",
		}, nil
	}
	var b strings.Builder
	b.WriteString("已存入知识库。\n- 文档标题：《" + res.DocumentTitle + "》" +
		"\n- 文档 ID：" + res.DocumentID +
		"\n- 来源链接：" + res.SourceURL +
		fmt.Sprintf("\n- 正文字数：%d 字", res.CharCount) +
		"\n- 正文开头（前 2000 字，供写摘要用）：\n" + res.Preview +
		"\n请用两三句话向用户概括这篇内容，并说明存到了哪个知识库；" +
		"文档正在后台建立索引，稍后可用 knowledge_search 从知识库里检索它的更多内容。")
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: "已剪藏《" + truncateRunesN(res.DocumentTitle, 30) + "》进知识库",
	}, nil
}
