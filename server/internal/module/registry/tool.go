// tool 模块的自我登记：挂 /api/v1/tools 七个操作。
// 智能体引用网关（删除工具的 409 保护与级联取消启用）在这里接线：统计与
// 移除都落在智能体模块自己的 repo（enabled_tools 是 agents 表的 jsonb 列），
// 本文件只做接口适配；引用格式 custom:<工具ID> 由 tool 包约定。落点在本
// 文件是因为注入点是 tool.NewService 之后的 SetReferenceGateway。
package registry

import (
	"context"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/tool"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(app.Definition{
		Name:  "tool",
		Order: 80,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := tool.NewService(tool.NewRepo(c.DB), c.Codec, c.Logger)
			// 引用网关用全进程共享的 agents 实例（见 registry/agents.go），
			// 与挂载该工具的智能体服务同源：删除保护与级联取消启用统计的
			// 就是同一批引用。
			svc.SetReferenceGateway(toolRefGateway{inner: sharedAgentsService(c)})
			h := tool.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
	})
}

// 编译期断言：适配器实现了 tool 声明的窄接口。
var _ tool.ToolReferenceGateway = toolRefGateway{}

// toolRefGateway 把智能体模块的 service 适配成 tool.ToolReferenceGateway。
type toolRefGateway struct{ inner *agents.Service }

// CountReferences 统计该用户启用了 toolRef（custom:<工具ID>）的智能体数量。
func (g toolRefGateway) CountReferences(ctx context.Context, userID, toolRef string) (int64, error) {
	return g.inner.CountToolReferences(ctx, userID, toolRef)
}

// Unreference 把 toolRef 从该用户全部智能体的启用清单里移除。
func (g toolRefGateway) Unreference(ctx context.Context, userID, toolRef string) (int64, error) {
	return g.inner.UnreferenceTool(ctx, userID, toolRef)
}
