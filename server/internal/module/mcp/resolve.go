// resolve.go 是对话运行时装配 MCP 工具用的只读元信息入口：按服务器取名称、
// 敏感标记与已发现的工具清单，不解密鉴权材料。解密只发生在真正执行调用的
// CallTool 里——装配时每个工具引用都会解析一次服务器信息，逐一解密既浪费
// 也会把凭证暴露在不必要的调用帧里。
package mcp

import "context"

// ServerMeta 是装配对话工具所需的只读元信息：不含解密的鉴权材料与端点
// 地址等执行要素。
type ServerMeta struct {
	ID        string
	Name      string
	Sensitive bool // 为 true 时该服务器的所有工具在对话里按敏感工具处理
	Tools     McpToolList
}

// ResolveMeta 取指定 MCP 服务器的只读元信息（对话运行时按 enabled_tools
// 里的 mcp:<服务器ID>:<工具名> 解析出服务器 ID 后调用）：归属校验同
// ResolveByID，非本人的与不存在的一律 404。
func (s *Service) ResolveMeta(ctx context.Context, userID, id string) (*ServerMeta, error) {
	sv, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	return &ServerMeta{
		ID:        sv.ID,
		Name:      sv.Name,
		Sensitive: sv.Sensitive,
		Tools:     sv.Tools,
	}, nil
}
