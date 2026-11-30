// mcp 模块的自我登记：挂 /api/v1/mcp-servers 六个操作。
// 智能体引用网关（删除 MCP 服务器的 409 保护与级联取消启用）在这里接线：
// 统计与移除都落在智能体模块自己的 service（enabled_tools 是 agents 表的
// jsonb 列），本文件只做接口适配；引用格式 mcp:<服务器ID>:<工具名> 由 mcp
// 包约定。落点在本文件是因为注入点是 mcp.NewService 之后的
// SetReferenceGateway。智能体侧的 mcp: 引用校验（McpToolAccess）与对话侧
// 的工具网关（chat.McpToolGateway，F9）也在本文件适配。
package registry

import (
	"context"
	"encoding/json"
	"sync"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/mcp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(mcpDefinition())
}

// mcpDefinition 组装 mcp 模块的装配定义。独立成函数便于注册测试在清空
// 注册表后验证收录与排序（包内测试会重置全局注册表）。
func mcpDefinition() Definition {
	return Definition{
		Name:  "mcp",
		Order: 82, // 在自定义工具（80）与语音（85）之间
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := mcp.NewService(mcp.NewRepo(c.DB), c.Codec, c.Logger)
			// 引用网关用全进程共享的 agents 实例（见 registry/agents.go），
			// 与挂载工具的智能体服务同源：删除保护与级联取消启用统计的
			// 就是同一批引用。
			svc.SetReferenceGateway(mcpRefGateway{inner: sharedAgentsService(c)})
			// 智能体保存时的 mcp: 引用校验同样指向共享 agents 实例：本实例
			// 只读数据库与已发现的工具清单，独立构造无一致性问题
			sharedAgentsService(c).SetMcpToolAccess(agentsMcpAccess{svc: svc})
			h := mcp.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
	}
}

// 编译期断言：适配器实现了 mcp 声明的窄接口。
var (
	_ mcp.McpReferenceGateway = mcpRefGateway{}
	// agentsMcpAccess 实现 agents.McpToolAccess（mcp: 引用校验）。
	_ agents.McpToolAccess = agentsMcpAccess{}
	// chatMcpToolGateway 实现 chat.McpToolGateway（对话里调用 MCP 工具，F9）。
	_ chat.McpToolGateway = (*chatMcpToolGateway)(nil)
)

// mcpRefGateway 把智能体模块的 service 适配成 mcp.McpReferenceGateway。
type mcpRefGateway struct{ inner *agents.Service }

// CountReferences 统计该用户启用了指定 MCP 服务器任一工具的智能体数量
// （enabled_tools 里 mcp:<服务器ID>:<工具名> 前缀匹配）。
func (g mcpRefGateway) CountReferences(ctx context.Context, userID, serverID string) (int64, error) {
	return g.inner.CountMcpReferences(ctx, userID, serverID)
}

// Unreference 把该 MCP 服务器的全部工具引用从该用户全部智能体的启用清单
// 里移除。
func (g mcpRefGateway) Unreference(ctx context.Context, userID, serverID string) (int64, error) {
	return g.inner.UnreferenceMcp(ctx, userID, serverID)
}

// agentsMcpAccess 把 MCP 模块的 service 适配成 agents.McpToolAccess：校验
// enabled_tools 里 mcp:<服务器ID>:<工具名> 引用的服务器属于当前用户，且
// 工具在最近一次发现的清单里。实现只读数据库（不解密鉴权头），无状态。
type agentsMcpAccess struct{ svc *mcp.Service }

// CanUseTool 实现 agents.McpToolAccess。
func (g agentsMcpAccess) CanUseTool(ctx context.Context, userID, serverID, toolName string) (bool, error) {
	return g.svc.CanUseTool(ctx, userID, serverID, toolName)
}

// chatMcpToolGateway 把 MCP 模块的 service 适配成 chat.McpToolGateway
// （F9：mcp:<服务器ID>:<工具名> 引用进对话运行时）。MCP 服务懒构造（进程内
// 一次）：registry/mcp.go 挂载的 Handler 与 agents 侧的校验适配器用的是
// 各自实例，服务本身无状态，一致性由同一份数据库数据保证；鉴权材料只在
// CallTool 内部解密与使用（装配走只读的 ResolveMeta），换算给对话模块的
// 只有给模型看的元信息与收敛后的结果文本。
type chatMcpToolGateway struct {
	c    *app.Container
	once sync.Once
	svc  *mcp.Service
}

// service 懒构造对话侧专用的 MCP 服务实例（进程内一次）。
func (g *chatMcpToolGateway) service() *mcp.Service {
	g.once.Do(func() { g.svc = mcp.NewService(mcp.NewRepo(g.c.DB), g.c.Codec, g.c.Logger) })
	return g.svc
}

// Resolve 取服务器与其已发现的工具清单，换算成对话模块的形状（归属校验在
// mcp 模块完成，非本人服务器按不存在处理）。走只读的 ResolveMeta 而不是
// 解密版 ResolveByID：enabled_tools 里的每个工具引用装配时都会解析一次
// 服务器信息，解密只该发生在真正执行调用的 Execute（CallTool）里。
func (g *chatMcpToolGateway) Resolve(ctx context.Context, userID, serverID string) (*chat.McpServerSpec, error) {
	sv, err := g.service().ResolveMeta(ctx, userID, serverID)
	if err != nil {
		return nil, err
	}
	tools := make([]chat.McpToolSpec, 0, len(sv.Tools))
	for _, t := range sv.Tools {
		desc := ""
		if t.Description != nil {
			desc = *t.Description
		}
		tools = append(tools, chat.McpToolSpec{Name: t.Name, Description: desc, InputSchema: t.InputSchema})
	}
	return &chat.McpServerSpec{ID: sv.ID, Name: sv.Name, Sensitive: sv.Sensitive, Tools: tools}, nil
}

// Execute 执行一次工具调用：结果文本已在 mcp 模块收敛（防护说明 + 截断），
// 失败的业务错误原样上抛（中文说明，不带上游原文与鉴权头）。
func (g *chatMcpToolGateway) Execute(ctx context.Context, userID, serverID, toolName string, args json.RawMessage) (chat.McpToolResult, error) {
	text, err := g.service().CallTool(ctx, userID, serverID, toolName, args)
	if err != nil {
		return chat.McpToolResult{}, err
	}
	return chat.McpToolResult{Text: text}, nil
}
