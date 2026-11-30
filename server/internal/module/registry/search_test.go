package registry

import (
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module/search"
)

// search_test.go：search 注册文件的用例——定义能被 Definitions() 收录、
// Order 为 160 且排在其他真实模块之后、搜索器清单含会话在内的全部六类
// （六个搜索器一一对应）。
// 装配本身要连 DB，不在单测范围。

func TestSearchDefinitionShape(t *testing.T) {
	d := searchDefinition()
	if d.Name != "search" {
		t.Fatalf("模块名应为 search，得到 %q", d.Name)
	}
	if d.Order != 160 {
		t.Fatalf("Order 应为 160，得到 %d", d.Order)
	}
	if d.Server == nil {
		t.Fatal("Server 装配函数不应为空")
	}
}

func TestSearchDefinitionRegistrable(t *testing.T) {
	reset(t)
	// 真实模块由各自 init() 登记，这里清空后重放 search 的定义验证可收录
	Register(app.Definition{Name: "demo-early", Order: 10})
	Register(searchDefinition())
	defs := Definitions()
	if len(defs) != 2 {
		t.Fatalf("应登记 2 个定义，得到 %d", len(defs))
	}
	if defs[0].Name != "demo-early" || defs[1].Name != "search" {
		t.Fatalf("应按 Order 升序收录（demo-early 在前，search 在后）: %s, %s",
			defs[0].Name, defs[1].Name)
	}
}

func TestSearchSearchersIncludeConversation(t *testing.T) {
	// 服务实例传 nil 即可：Type 是值方法，不触碰 inner
	sers := globalSearchers(nil, nil, nil, nil, nil)
	if len(sers) != 6 {
		t.Fatalf("应注册 6 个搜索器，得到 %d", len(sers))
	}
	counts := map[string]int{}
	for _, se := range sers {
		counts[se.Type()]++
	}
	for _, typ := range []string{
		search.TypeConversation, search.TypeAgent, search.TypeKnowledgeBase,
		search.TypeDocument, search.TypeVoiceNote, search.TypeNote,
	} {
		if counts[typ] != 1 {
			t.Fatalf("搜索器清单应含 %s 恰好 1 个，得到 %d: %v", typ, counts[typ], counts)
		}
	}
}
