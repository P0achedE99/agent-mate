package agents

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 汇合接线的单测：自定义工具引用校验（ToolAccess）、知识库挂载网关
// （AgentMountGateway）与工具引用网关（ToolReferenceGateway）的服务层行为。
// 真实 jsonb SQL 的行为由 gateway_int_test.go 在真库上覆盖。

// fakeToolAccess 是 ToolAccess 的假实现：allowed 里的工具 ID 视为可用。
type fakeToolAccess struct {
	allowed map[string]bool
	err     error
	calls   int
}

func (f *fakeToolAccess) CanUse(_ context.Context, _, toolID string) (bool, error) {
	f.calls++
	if f.err != nil {
		return false, f.err
	}
	return f.allowed[toolID], nil
}

const customToolID = "01960000-0000-7000-8000-0000000000c1"

// TestValidateToolsAcceptsCustomRef custom:<工具ID> 引用经 ToolAccess 校验
// 通过后照常落库：引用原样存进 enabled_tools（对话运行时按这个格式取用）。
func TestValidateToolsAcceptsCustomRef(t *testing.T) {
	e := newTestEnv()
	ta := &fakeToolAccess{allowed: map[string]bool{customToolID: true}}
	e.svc.SetToolAccess(ta)

	ref := toolRefPrefix + customToolID
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "带自定义工具",
		SystemPrompt: "你是助手",
		EnabledTools: []string{ToolWebSearch, ref},
	})
	if err != nil {
		t.Fatalf("合法的 custom 引用应被接受: %v", err)
	}
	if len(dto.EnabledTools) != 2 || dto.EnabledTools[1] != ref {
		t.Fatalf("enabled_tools 应原样保留引用: %+v", dto.EnabledTools)
	}
	// Create 与 createValidated 各走一遍 validateContentFields，工具校验执行两次
	if ta.calls != 2 {
		t.Fatalf("ToolAccess 应被调用两次（创建路径两遍校验），got %d", ta.calls)
	}
}

// TestValidateToolsRejectsUnownedCustomRef 引用的工具不属于当前用户：
// 422/11405，与未知内置工具同一业务错误。
func TestValidateToolsRejectsUnownedCustomRef(t *testing.T) {
	e := newTestEnv()
	e.svc.SetToolAccess(&fakeToolAccess{allowed: map[string]bool{}})

	_, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "坏引用",
		SystemPrompt: "你是助手",
		EnabledTools: []string{toolRefPrefix + customToolID},
	})
	if codeOf(t, err) != errUnknownTool.Code {
		t.Fatalf("不可用的自定义工具应 422/11405: %v", err)
	}
}

// TestValidateToolsUnavailableWhenNotWired ToolAccess 未注入时引用自定义
// 工具必须明确 422/11413：不能把「没接线」当作校验通过。
func TestValidateToolsUnavailableWhenNotWired(t *testing.T) {
	e := newTestEnv() // 不调 SetToolAccess

	_, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "未接线",
		SystemPrompt: "你是助手",
		EnabledTools: []string{toolRefPrefix + customToolID},
	})
	be := errs.From(err)
	if be.Code != errToolUnavailable.Code || be.HTTP != 422 {
		t.Fatalf("未接线应 422/11413: %d/%d %v", be.Code, be.HTTP, err)
	}
}

// TestValidateToolsMalformedCustomRef custom: 前缀后不是合法 UUID 的按未知
// 工具拒绝，不打到工具模块。
func TestValidateToolsMalformedCustomRef(t *testing.T) {
	e := newTestEnv()
	ta := &fakeToolAccess{allowed: map[string]bool{}}
	e.svc.SetToolAccess(ta)

	_, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "坏格式",
		SystemPrompt: "你是助手",
		EnabledTools: []string{toolRefPrefix + "not-a-uuid"},
	})
	if codeOf(t, err) != errUnknownTool.Code {
		t.Fatalf("坏格式引用应 422/11405: %v", err)
	}
	if ta.calls != 0 {
		t.Fatalf("格式非法时不应调用 ToolAccess，got %d 次", ta.calls)
	}
}

// TestKBMountGatewayMethods 知识库挂载网关：计数只算含目标库的智能体，
// 级联取消挂载只移除目标库、保留其余挂载。
func TestKBMountGatewayMethods(t *testing.T) {
	e := newTestEnv()
	kb1, kb2 := idgen.NewID(), idgen.NewID()
	a1 := seedAgent(t, e, userA, "甲")
	a1.KnowledgeBaseIDs = StringList{kb1, kb2}
	_ = e.st.Save(context.Background(), &a1)
	a2 := seedAgent(t, e, userA, "乙")
	a2.KnowledgeBaseIDs = StringList{kb1}
	_ = e.st.Save(context.Background(), &a2)
	a3 := seedAgent(t, e, userB, "丙") // 不挂载

	n, err := e.svc.CountMountingAgents(context.Background(), kb1)
	if err != nil || n != 2 {
		t.Fatalf("kb1 应有 2 个挂载者: %d %v", n, err)
	}
	if n, _ := e.svc.CountMountingAgents(context.Background(), kb2); n != 1 {
		t.Fatalf("kb2 应有 1 个挂载者")
	}

	removed, err := e.svc.UnmountFromAgents(context.Background(), kb1)
	if err != nil || removed != 2 {
		t.Fatalf("应取消 2 个挂载: %d %v", removed, err)
	}
	got1, _ := e.st.GetByID(context.Background(), userA, a1.ID)
	got2, _ := e.st.GetByID(context.Background(), userA, a2.ID)
	got3, _ := e.st.GetByID(context.Background(), userB, a3.ID)
	if len(got1.KnowledgeBaseIDs) != 1 || got1.KnowledgeBaseIDs[0] != kb2 {
		t.Fatalf("甲应只剩 kb2: %+v", got1.KnowledgeBaseIDs)
	}
	if len(got2.KnowledgeBaseIDs) != 0 {
		t.Fatalf("乙的挂载应清空: %+v", got2.KnowledgeBaseIDs)
	}
	if len(got3.KnowledgeBaseIDs) != 0 {
		t.Fatalf("丙本来就不挂载，级联不应动它: %+v", got3.KnowledgeBaseIDs)
	}
}

// TestToolRefGatewayMethods 工具引用网关：按用户统计与移除
// enabled_tools 里的 custom:<工具ID> 引用。
func TestToolRefGatewayMethods(t *testing.T) {
	e := newTestEnv()
	ref := toolRefPrefix + customToolID
	a1 := seedAgent(t, e, userA, "甲")
	a1.EnabledTools = StringList{ToolCalculator, ref}
	_ = e.st.Save(context.Background(), &a1)
	a2 := seedAgent(t, e, userA, "乙")
	a2.EnabledTools = StringList{ref}
	_ = e.st.Save(context.Background(), &a2)
	seedAgent(t, e, userB, "丙") // userB 未启用

	if n, err := e.svc.CountToolReferences(context.Background(), userA, ref); err != nil || n != 2 {
		t.Fatalf("userA 应有 2 个引用者: %d %v", n, err)
	}
	// userB 的统计不受别人影响
	if n, _ := e.svc.CountToolReferences(context.Background(), userB, ref); n != 0 {
		t.Fatalf("userB 应没有引用者")
	}

	removed, err := e.svc.UnreferenceTool(context.Background(), userA, ref)
	if err != nil || removed != 2 {
		t.Fatalf("应取消 2 个启用: %d %v", removed, err)
	}
	got1, _ := e.st.GetByID(context.Background(), userA, a1.ID)
	if len(got1.EnabledTools) != 1 || got1.EnabledTools[0] != ToolCalculator {
		t.Fatalf("甲应只剩 calculator: %+v", got1.EnabledTools)
	}
}

// TestMemoryDisabledAgentIDs 排除集只含关闭记忆的自建智能体。
func TestMemoryDisabledAgentIDs(t *testing.T) {
	e := newTestEnv()
	on := seedAgent(t, e, userA, "开着")
	on.MemoryEnabled = true // 布尔列非空，显式写开
	_ = e.st.Save(context.Background(), &on)
	off := seedAgent(t, e, userA, "关着")
	off.MemoryEnabled = false
	_ = e.st.Save(context.Background(), &off)

	ids, err := e.svc.MemoryDisabledAgentIDs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != off.ID {
		t.Fatalf("排除集应只含关闭记忆的智能体: %+v", ids)
	}
}
