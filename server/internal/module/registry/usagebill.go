// usagebill 模块的自我登记：挂 /api/v1/usage/billing/status 与
// /api/v1/usage/conversations/:id/summary，登记每 60 秒一次的实际消耗
// 对账周期任务。对账任务需要跨用户列出全部启用中的 openai_compatible
// 渠道（含解密后的密钥）与会话归属校验，两个跨模块依赖在本文件里适配
// 成本模块声明的窄接口，usagebill 包自身不导入 providers/chat 包。
package registry

import (
	"context"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagequery"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/usagebill"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func init() {
	Register(app.Definition{
		Name:  "usagebill",
		Order: 200, // 依赖渠道（20）与会话（50）之后装配
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newUsageBillService(c)
			h := usagebill.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 周期任务：实际消耗对账（60 秒一轮，单次超时 2 分钟）。
		// 多实例互斥由 app.Job 的 Redis 锁保证。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newUsageBillService(w.C())
			return []app.Job{
				{Name: "usagebill.reconcile", Every: 60 * time.Second, Timeout: 2 * time.Minute, Run: svc.RunBillingReconcile},
			}
		},
	})
}

// newUsageBillService 构造对账模块服务并完成窄接口适配。渠道来源与会话
// 网关分别适配 providers 与 chat 的 service（providers 无状态，按各注册
// 文件的同一方式现场构造实例）。
func newUsageBillService(c *app.Container) *usagebill.Service {
	return usagebill.NewService(
		usagebill.NewRepo(usagex.NewBillingStore(c.DB)),
		usagebillProvidersGateway{inner: newProvidersService(c)},
		usagebillProvidersGateway{inner: newProvidersService(c)},
		usagebillConversationGateway{inner: sharedChatService(c)},
		usagequery.NewClient(usagequery.Options{}),
		c.Logger,
	)
}

// 编译期断言：适配器必须实现 usagebill 声明的窄接口。
var (
	_ usagebill.ChannelSource       = usagebillProvidersGateway{}
	_ usagebill.ProviderLister      = usagebillProvidersGateway{}
	_ usagebill.ConversationGateway = usagebillConversationGateway{}
)

// usagebillProvidersGateway 把渠道模块的 service 适配成 usagebill 的
// ChannelSource（对账任务取渠道与密钥）与 ProviderLister（状态接口取
// 当前用户渠道名）。
type usagebillProvidersGateway struct{ inner *providers.Service }

// ListBillingChannels 转发（按渠道 ID 列表取，只解密活动渠道的密钥）并逐
// 元素换算成 usagebill.Channel。
func (g usagebillProvidersGateway) ListBillingChannels(ctx context.Context, providerIDs []string) ([]usagebill.Channel, error) {
	rows, err := g.inner.ListBillingChannels(ctx, providerIDs)
	if err != nil {
		return nil, err
	}
	out := make([]usagebill.Channel, len(rows))
	for i, r := range rows {
		out[i] = usagebill.Channel{ID: r.ID, BaseURL: r.BaseURL, APIKey: r.APIKey, Type: r.Type}
	}
	return out, nil
}

// List 按页拉当前用户的渠道清单并裁剪成 ID+名称。
func (g usagebillProvidersGateway) List(ctx context.Context, userID string, page, pageSize int) ([]usagebill.ProviderRef, int64, error) {
	dtos, total, err := g.inner.List(ctx, userID, page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	refs := make([]usagebill.ProviderRef, len(dtos))
	for i, d := range dtos {
		refs[i] = usagebill.ProviderRef{ID: d.ID, Name: d.Name}
	}
	return refs, total, nil
}

// usagebillConversationGateway 把对话模块的 service 适配成
// usagebill.ConversationGateway（会话费用汇总的归属校验）。
// 会话不存在或不属于当前用户一律 false，不区分原因
// （避免拿 ID 探测他人会话的存在性）。
type usagebillConversationGateway struct{ inner *chat.Service }

// Exists 实现 usagebill.ConversationGateway。带归属校验的会话查询由
// chat.Service.GetConversation 完成（404 视为不通过，其余错误上抛）。
func (g usagebillConversationGateway) Exists(ctx context.Context, userID, conversationID string) (bool, error) {
	if _, err := g.inner.GetConversation(ctx, userID, conversationID); err != nil {
		if errs.From(err).Code == errs.CodeNotFound {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
