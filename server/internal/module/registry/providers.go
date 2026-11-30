package registry

import (
	"context"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

// 服务渠道模块：Order 20，挂 /api/v1/providers 五个操作，引导步骤
// 「写入预置渠道」给管理员创建配置里的预置渠道。全局渠道与管理员渠道
// 接口已整体移除：所有模型调用只解析用户自己的渠道。
func init() {
	Register(app.Definition{
		Name:  "providers",
		Order: 20,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newProvidersService(c)
			// 删除渠道前的引用统计走智能体模块的 service（窄接口适配见
			// agentUsageGateway）；用全进程共享的 agents 实例（见
			// registry/agents.go），引用统计的口径与挂载方一致。
			svc.SetAgentUsage(agentUsageGateway{inner: sharedAgentsService(c)})
			h := providers.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		Bootstrap: func(a *app.App) []app.BootstrapStep {
			c := a.C()
			fn := providers.NewBootstrapStep(c.DB, c.Codec, c.Cfg, c.Logger)
			if fn == nil {
				return nil
			}
			return []app.BootstrapStep{{Name: "写入预置渠道", Fn: fn}}
		},
	})
}

// newProvidersService 构造渠道服务实例。各注册文件里的渠道解析实例统一
// 从这里构造，见各文件的引用点。
func newProvidersService(c *app.Container) *providers.Service {
	return providers.NewService(providers.NewRepo(c.DB), c.Codec, c.Usage, c.Logger)
}

// agentUsageGateway 把智能体模块的 service 适配成 providers.AgentUsage：
// 删除渠道前统计引用它的自建智能体数量。适配放在注册文件，
// providers 包不导入 agents 包。
type agentUsageGateway struct{ inner *agents.Service }

// CountByProvider 统计该用户模型配置引用此渠道的自建智能体数量。
func (g agentUsageGateway) CountByProvider(ctx context.Context, userID, providerID string) (int64, error) {
	return g.inner.CountByProvider(ctx, userID, providerID)
}
