package registry

import (
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
)

// mcp_test.go：mcp 注册文件的用例——定义形状（名字、Order 82、装配函数）
// 与可收录性（清空注册表后按 Order 排序收录）。装配本身要连 DB，不在单测
// 范围；引用网关适配器的编译期断言在 mcp.go 里。

func TestMcpDefinitionShape(t *testing.T) {
	d := mcpDefinition()
	if d.Name != "mcp" {
		t.Fatalf("模块名应为 mcp，得到 %q", d.Name)
	}
	if d.Order != 82 {
		t.Fatalf("Order 应为 82（在 tool 80 与 voice 85 之间），得到 %d", d.Order)
	}
	if d.Server == nil {
		t.Fatal("Server 装配函数不应为空")
	}
}

func TestMcpDefinitionRegistrable(t *testing.T) {
	reset(t)
	// 真实模块由各自 init() 登记，这里清空后重放 mcp 的定义验证可收录，
	// 且排在更小 Order 的模块之后、更大 Order 的模块之前。
	Register(app.Definition{Name: "demo-tool", Order: 80})
	Register(app.Definition{Name: "demo-voice", Order: 85})
	Register(mcpDefinition())
	defs := Definitions()
	if len(defs) != 3 {
		t.Fatalf("应登记 3 个定义，得到 %d", len(defs))
	}
	if defs[0].Name != "demo-tool" || defs[1].Name != "mcp" || defs[2].Name != "demo-voice" {
		t.Fatalf("应按 Order 升序收录（tool 80 → mcp 82 → voice 85）: %s, %s, %s",
			defs[0].Name, defs[1].Name, defs[2].Name)
	}
}
