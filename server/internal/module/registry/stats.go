package registry

import (
	"context"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/stats"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

// 用量统计模块：Order 65，只读聚合 usage_logs，挂 /api/v1/usage/summary 与
// /api/v1/usage/profile（使用画像），无引导步骤、无队列消费者。
func init() {
	Register(app.Definition{
		Name:  "stats",
		Order: 65,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			// 渠道名称查询走 providers 的 service（经窄接口适配），usage_logs
			// 的聚合走 usagex 的只读 Reader；本模块自己不写任何表。
			// 使用画像的消息聚合走会话模块的 service（chatProfileGateway），
			// 智能体名称走智能体模块的 service（agentNameGateway），两个适配器
			// 都在本文件，stats 包不导入这两个模块。
			svc := stats.NewService(
				stats.NewRepo(usagex.NewReader(c.DB)),
				providerNameGateway{inner: newProvidersService(c)},
				c.Logger,
			)
			svc.SetChat(chatProfileGateway{inner: sharedChatService(c)})
			svc.SetAgentNames(agentNameGateway{inner: sharedAgentsService(c)})
			h := stats.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
	})
}

// chatProfileGateway 把会话模块的 service 适配成 stats.ChatUsageStats：使用
// 画像的 messages 聚合只能在 chat 模块做（stats 不读别人的表），换算发生在
// 本文件。共享会话实例无循环依赖（它不指向本模块），现场取用即可。
type chatProfileGateway struct{ inner *chat.Service }

// ProfileUsage 转发会话模块的聚合并把结果投影成 stats 包自己的形状。
func (g chatProfileGateway) ProfileUsage(ctx context.Context, userID string, start, end time.Time) (stats.ChatProfileUsage, error) {
	raw, err := g.inner.ProfileUsage(ctx, userID, start, end)
	if err != nil {
		return stats.ChatProfileUsage{}, err
	}
	out := stats.ChatProfileUsage{
		Totals: stats.ChatProfileTotals{
			UserMessages:      raw.Totals.UserMessages,
			AssistantMessages: raw.Totals.AssistantMessages,
			Conversations:     raw.Totals.Conversations,
			ProactiveMessages: raw.Totals.ProactiveMessages,
			ToolCalls:         raw.Totals.ToolCalls,
		},
		ByDay:   make([]stats.ChatProfileDayCount, 0, len(raw.ByDay)),
		ByHour:  make([]stats.ChatProfileHourCount, 0, len(raw.ByHour)),
		ByAgent: make([]stats.ChatProfileAgentCount, 0, len(raw.ByAgent)),
	}
	for _, r := range raw.ByDay {
		out.ByDay = append(out.ByDay, stats.ChatProfileDayCount{Day: r.Day, Count: r.Count})
	}
	for _, r := range raw.ByHour {
		out.ByHour = append(out.ByHour, stats.ChatProfileHourCount{Hour: r.Hour, Count: r.Count})
	}
	for _, r := range raw.ByAgent {
		out.ByAgent = append(out.ByAgent, stats.ChatProfileAgentCount{AgentID: r.AgentID, Messages: r.Messages, Conversations: r.Conversations})
	}
	return out, nil
}

// agentNameGateway 把智能体模块的 service 适配成 stats.AgentNamer：使用画像
// 响应里的智能体名称（含内置标记）靠它批量补齐。
type agentNameGateway struct{ inner *agents.Service }

// Names 转发批量取名并换算成本模块视角的映射单元。
func (g agentNameGateway) Names(ctx context.Context, userID string, agentIDs []string) ([]stats.AgentNameRef, error) {
	refs, err := g.inner.Names(ctx, userID, agentIDs)
	if err != nil {
		return nil, err
	}
	out := make([]stats.AgentNameRef, 0, len(refs))
	for _, r := range refs {
		out = append(out, stats.AgentNameRef{ID: r.ID, Name: r.Name, Builtin: r.Builtin})
	}
	return out, nil
}

// providerNameGateway 把渠道模块的 service 适配成 stats.ProviderLister：
// 统计响应里的 provider_name 靠它把渠道 ID 映射成名称。适配放在注册文件，
// stats 包不导入 providers 包。
type providerNameGateway struct{ inner *providers.Service }

// List 按页拉当前用户的渠道清单并裁剪成 ID+名称。
func (g providerNameGateway) List(ctx context.Context, userID string, page, pageSize int) ([]stats.ProviderRef, int64, error) {
	dtos, total, err := g.inner.List(ctx, userID, page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	refs := make([]stats.ProviderRef, len(dtos))
	for i, d := range dtos {
		refs[i] = stats.ProviderRef{ID: d.ID, Name: d.Name}
	}
	return refs, total, nil
}
