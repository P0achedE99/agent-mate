// 记忆管理工具（E6）在对话运行时的装配与执行：用户在对话里明确说「记住……」
// 「忘掉……」时，智能体经 MemoryOpsGateway 代用户写入或删除一条长期记忆。
// 与 read_attachment 同类的隐式工具：不在 EnabledTool 枚举里、智能体不可
// 勾选；可用条件与记忆召回相同——会话开启记忆、智能体开启记忆、记忆模块
// 已接线（网关注入）。每次生成最多调用 5 次（防止模型在「记住 → 复述 →
// 再记」的循环里空转）。写入走记忆模块与手动新增完全相同的净化与硬拦截
// （密码 / 证件号一律拒绝、指令式内容按拒绝处理），拒绝说明原样回给模型。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// agentToolMemoryManage 是记忆管理工具的模型侧名称（隐式工具，不在
// builtinToolNames / EnabledTool 枚举里）。
const agentToolMemoryManage = "memory_manage"

// memoryToolMaxCalls 是每次生成允许的调用次数上限（防循环）。
const memoryToolMaxCalls = 5

// memoryToolContentMaxRunes 是 remember/forget 文本参数的长度上限（与记忆
// 模块的一句话正文上限一致：200 字）。
const memoryToolContentMaxRunes = 200

// memoryToolDescription 是工具给模型看的说明：两个动作、何时调用、被拒时
// 如实转达。
const memoryToolDescription = "帮用户管理长期记忆。当用户明确说「记住……」「记一下……」时用 action=remember " +
	"把那句话存成长期记忆；当用户明确说「忘掉……」「删掉那条记忆」时用 action=forget 按描述查找并删除。" +
	"用户没有明确要求记住或忘掉时不要主动调用。记住的内容与忘掉的描述都是一句话（不超过 200 字）；" +
	"忘记成功后告知用户忘掉了哪一条，多个候选时先向用户确认再删。"

// memoryToolParams 是工具参数 schema：action 必填，remember 用 content、
// forget 用 query。
const memoryToolParams = `{"type":"object","properties":{` +
	`"action":{"type":"string","enum":["remember","forget"],"description":"remember 记住一句话、forget 按描述忘掉"},` +
	`"content":{"type":"string","maxLength":200,"description":"要记住的一句话（remember 必填），如「我对花生过敏」"},` +
	`"query":{"type":"string","maxLength":200,"description":"要忘掉的内容的描述（forget 必填），尽量接近原句"}}` +
	`,"required":["action"]}`

// MemoryRememberResult 是记住一条记忆的归一结果（对话模块视角的最小形状）。
type MemoryRememberResult struct {
	// Content 是落库后的正文（记忆模块归一后的版本）。
	Content string
	// Sensitive 是敏感标记（手机号、详细住址等允许保存但打标记）。
	Sensitive bool
}

// MemoryForgetCandidate 是忘掉操作的一个候选记忆。
type MemoryForgetCandidate struct {
	ID      string
	Content string
}

// MemoryForgetResult 是忘掉操作的归一结果：deleted 已删（Deleted 有值）、
// ambiguous 不确定（Candidates 给候选清单，由模型向用户确认）、not_found
// 没有相近记忆。
type MemoryForgetResult struct {
	Status     string
	Deleted    *MemoryForgetCandidate
	Candidates []MemoryForgetCandidate
}

// MemoryOpsGateway 是本模块向记忆模块声明的写入窄接口（E6）：显式记住与
// 按描述忘掉。实现由注册文件适配；为 nil 时（未接线）memory_manage 工具
// 不装配。全部方法按 userID 隔离，agentID 决定记忆落哪个池。
type MemoryOpsGateway interface {
	// Remember 显式记住一句话（走与手动新增相同的净化、硬拦截与指令形
	// 校验；被拒返回业务错误，UserMsg 是给用户看的中文说明）。
	Remember(ctx context.Context, userID, agentID, content string) (MemoryRememberResult, error)
	// Forget 按描述查找并尝试忘掉：只有明显唯一时才直接删除，否则返回
	// 候选清单不删。
	Forget(ctx context.Context, userID, agentID, query string) (MemoryForgetResult, error)
}

// callCounter 是工具的每轮调用计数（memory_manage 防循环用）。运行器可能
// 并发执行同轮的多个工具调用，计数加锁。
type callCounter struct {
	mu     sync.Mutex
	limit  int
	called int
}

// allow 消耗一次调用额度；超限返回 false。
func (c *callCounter) allow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.called >= c.limit {
		return false
	}
	c.called++
	return true
}

// memoryManageTool 装配记忆管理工具（非敏感）。调用方已保证网关接线且
// 记忆可用；guard 是本轮的调用计数（buildTools 每轮新建）。
func (s *Service) memoryManageTool(p *genParams, guard *callCounter) agentkit.Tool {
	return agentkit.NewFuncTool(agentToolMemoryManage, memoryToolDescription,
		json.RawMessage(memoryToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execMemoryManage(ctx, p, guard, args)
		})
}

// memoryToolArgs 是工具参数的解析形状（schema 之外的键忽略）。
type memoryToolArgs struct {
	Action  string `json:"action"`
	Content string `json:"content"`
	Query   string `json:"query"`
}

// execMemoryManage 是记忆管理工具的执行体：按 action 分发。超限、参数不
// 合法返回中文说明让模型自行纠正；记忆模块的业务拒绝（硬拦截、指令式
// 内容）把它的中文说明原样交给模型转达用户。
func (s *Service) execMemoryManage(ctx context.Context, p *genParams, guard *callCounter, args json.RawMessage) (agentkit.ToolResult, error) {
	if guard != nil && !guard.allow() {
		return agentkit.ToolResult{}, fmt.Errorf("这轮回答里记住 / 忘掉的次数已达上限（%d 次），请先把结果告诉用户", memoryToolMaxCalls)
	}
	var a memoryToolArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return agentkit.ToolResult{}, errors.New("参数不合法：action 必填（remember、forget 之一），remember 用 content、forget 用 query")
	}
	switch a.Action {
	case "remember":
		return s.memoryRemember(ctx, p, a.Content)
	case "forget":
		return s.memoryForget(ctx, p, a.Query)
	default:
		return agentkit.ToolResult{}, errors.New("action 只支持 remember、forget")
	}
}

// memoryRemember 记住一句话：正文按记忆模块的上限裁剪后交给网关（模块侧
// 还有同样的校验兜底），成功回「已记住：<内容>」，被拒把记忆模块的中文
// 说明原样回给模型（密码 / 证件号 / 指令式内容）。
func (s *Service) memoryRemember(ctx context.Context, p *genParams, content string) (agentkit.ToolResult, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return agentkit.ToolResult{}, errors.New("记住内容需要 content：请给出用户要记住的那句话")
	}
	res, err := s.memoryOps.Remember(ctx, p.userID, p.agent.ID, truncateRunesN(content, memoryToolContentMaxRunes))
	if err != nil {
		return agentkit.ToolResult{}, s.memoryToolErrText(p, "remember", err)
	}
	out := "已记住：" + res.Content
	if res.Sensitive {
		out += "（已标注为敏感信息，召回时会提醒不要主动提起）"
	}
	return agentkit.ToolResult{
		Content: out,
		Summary: "已记住：" + truncateRunesN(res.Content, 30),
	}, nil
}

// memoryForget 按描述忘掉：deleted 回已忘掉哪一条；ambiguous 列出候选让
// 模型向用户确认（不替用户决定）；not_found 回没有找到相近的记忆。
func (s *Service) memoryForget(ctx context.Context, p *genParams, query string) (agentkit.ToolResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return agentkit.ToolResult{}, errors.New("忘掉记忆需要 query：请按用户说的内容给出描述")
	}
	res, err := s.memoryOps.Forget(ctx, p.userID, p.agent.ID, truncateRunesN(query, memoryToolContentMaxRunes))
	if err != nil {
		return agentkit.ToolResult{}, s.memoryToolErrText(p, "forget", err)
	}
	switch res.Status {
	case "deleted":
		content := ""
		if res.Deleted != nil {
			content = res.Deleted.Content
		}
		return agentkit.ToolResult{
			Content: "已忘掉：" + content + "\n用户以后不会再被这条记忆影响，可在记忆页面查看剩余记忆。",
			Summary: "已忘掉一条记忆",
		}, nil
	case "ambiguous":
		var b strings.Builder
		b.WriteString("没有直接删除：相近的记忆不止一条，请向用户确认要忘掉哪一条，再用更接近原句的 query 重试。候选：")
		for i, c := range res.Candidates {
			fmt.Fprintf(&b, "\n%d. %s", i+1, c.Content)
		}
		return agentkit.ToolResult{
			Content: b.String(),
			Summary: fmt.Sprintf("忘掉记忆：有 %d 条相近候选，需要用户确认", len(res.Candidates)),
		}, nil
	default:
		return agentkit.ToolResult{
			Content: "没有找到相近的记忆：记忆里可能没有这条内容，请告诉用户并确认要忘掉的说法。",
			Summary: "忘掉记忆：没有找到相近记忆",
		}, nil
	}
}

// memoryToolErrText 把记忆模块的错误收敛成给模型的中文说明：业务拒绝（如
// 「内容像是对助手的指令」「不能保存密码」）原样转达；内部错误服务端留痕
// 后按通用文案回复（与待办 / 记账工具同一口径）。
func (s *Service) memoryToolErrText(p *genParams, action string, err error) error {
	be := errs.From(err)
	if be.Code != errs.CodeInternal {
		if be.UserMsg != "" {
			return errors.New(be.UserMsg)
		}
		return errors.New("记忆操作被拒绝，请如实告诉用户")
	}
	ev := s.log.Warn().Err(err).Str("detail", be.Detail())
	if p.conversationID != "" {
		ev = ev.Str("conversation_id", p.conversationID)
	}
	ev.Str("action", action).Msg("内置工具调用失败：网关返回内部错误")
	return errors.New("记忆操作失败，请稍后重试")
}
