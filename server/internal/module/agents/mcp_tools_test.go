package agents

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// mcp_tools_test.go：validateTools 放行 mcp:<服务器ID>:<工具名> 引用的用例。
// McpToolAccess 用假实现，不连数据库，不真实发现。

// fakeMcpTools 是 McpToolAccess 的假实现：按预置清单判定。
type fakeMcpTools struct {
	tools   map[string][]string // userID|serverID → 工具名清单
	err     error               // 非空时返回错误（模拟基础设施故障）
	calls   int
	lastSID string
	lastTn  string
}

func (f *fakeMcpTools) CanUseTool(_ context.Context, userID, serverID, toolName string) (bool, error) {
	f.calls++
	f.lastSID, f.lastTn = serverID, toolName
	if f.err != nil {
		return false, f.err
	}
	for _, t := range f.tools[userID+"|"+serverID] {
		if t == toolName {
			return true, nil
		}
	}
	return false, nil
}

// newMcpEnv 构造带渠道与 McpToolAccess 的测试环境。
func newMcpEnv(t *testing.T, gw *fakeMcpTools) *testEnv {
	t.Helper()
	e := newTestEnv()
	e.svc.SetMcpToolAccess(gw)
	e.channels.resolveResult = chatChannel("prov-1", "glm-x")
	return e
}

// TestValidateToolsMcpAccepted 合法引用：服务器与工具都在 → 通过，且落库
// 规范化为小写连字符形式（UUID 大写等写法被重建）。
func TestValidateToolsMcpAccepted(t *testing.T) {
	gw := &fakeMcpTools{tools: map[string][]string{
		userA + "|01960000-0000-7000-8000-00000000d001": {"read_file"},
	}}
	e := newMcpEnv(t, gw)
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "MCP 助手",
		EnabledTools: []string{"mcp:01960000-0000-7000-8000-00000000D001:read_file", ToolCalculator},
	})
	if err != nil {
		t.Fatalf("合法 mcp: 引用应通过: %v", err)
	}
	if len(dto.EnabledTools) != 2 || dto.EnabledTools[0] != "mcp:01960000-0000-7000-8000-00000000d001:read_file" {
		t.Fatalf("引用应规范化落库: %+v", dto.EnabledTools)
	}
	// Create 的轻量校验与最终校验各走一次网关（既有行为），只断言确实校验过
	if gw.calls < 1 || gw.lastTn != "read_file" {
		t.Fatalf("应经网关校验: calls=%d last=%s/%s", gw.calls, gw.lastSID, gw.lastTn)
	}
}

// TestValidateToolsMcpRejected 引用不合法的三类拒绝，全部 422/11405。
func TestValidateToolsMcpRejected(t *testing.T) {
	gw := &fakeMcpTools{tools: map[string][]string{
		userA + "|01960000-0000-7000-8000-00000000d001": {"read_file"},
	}}
	e := newMcpEnv(t, gw)
	cases := []struct {
		name string
		ref  string
	}{
		{"不是本人的服务器", "mcp:01960000-0000-7000-8000-00000000d002:read_file"},
		{"未发现的工具名", "mcp:01960000-0000-7000-8000-00000000d001:no_such_tool"},
		{"缺工具名", "mcp:01960000-0000-7000-8000-00000000d001:"},
		{"缺分隔符", "mcp:01960000-0000-7000-8000-00000000d001read_file"},
		{"服务器 ID 不是 UUID", "mcp:not-a-uuid:read_file"},
		{"只有前缀", "mcp:"},
	}
	for _, c := range cases {
		_, err := e.svc.Create(context.Background(), userA, CreateRequest{
			Name: "拒绝-" + c.name, EnabledTools: []string{c.ref},
		})
		if codeOf(t, err) != 11405 {
			t.Fatalf("%s 应 422/11405，得到 %v", c.name, err)
		}
	}
}

// TestValidateToolsMcpNotWired 网关未注入时引用 mcp: 返回 422/11413「尚未
// 就绪」（与自定义工具同一口径，绝不把「未接线」当作校验通过）。
func TestValidateToolsMcpNotWired(t *testing.T) {
	e := newTestEnv()
	e.channels.resolveResult = chatChannel("prov-1", "glm-x")
	_, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "未接线",
		EnabledTools: []string{"mcp:01960000-0000-7000-8000-00000000d001:read_file"},
	})
	if codeOf(t, err) != 11413 {
		t.Fatalf("未接线应 422/11413: %v", err)
	}
}

// TestValidateToolsMcpGatewayError 网关基础设施故障按内部错误处理，
// 不静默放行。
func TestValidateToolsMcpGatewayError(t *testing.T) {
	gw := &fakeMcpTools{err: errs.ErrInternal.WithDetail("db down")}
	e := newMcpEnv(t, gw)
	_, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "网关故障",
		EnabledTools: []string{"mcp:01960000-0000-7000-8000-00000000d001:read_file"},
	})
	if codeOf(t, err) != errs.CodeInternal {
		t.Fatalf("网关故障应按内部错误: %v", err)
	}
}

// TestValidateToolsDeduped 清单去重：同一内置工具或同一引用重复出现只保留
// 首次出现的一次（大小写等非规范写法规范化后算同一引用）——重复项会让
// 对话运行时装配出两个同名工具。
func TestValidateToolsDeduped(t *testing.T) {
	gw := &fakeMcpTools{tools: map[string][]string{
		userA + "|01960000-0000-7000-8000-00000000d001": {"read_file"},
	}}
	e := newMcpEnv(t, gw)
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "去重",
		EnabledTools: []string{
			ToolCalculator,
			"calculator", // 内置工具重复
			"mcp:01960000-0000-7000-8000-00000000D001:read_file", // 大写
			"mcp:01960000-0000-7000-8000-00000000d001:read_file", // 小写（规范化后同一引用）
		},
	})
	if err != nil {
		t.Fatalf("重复项应被去重而不是拒绝: %v", err)
	}
	want := []string{
		ToolCalculator,
		"mcp:01960000-0000-7000-8000-00000000d001:read_file",
	}
	if len(dto.EnabledTools) != len(want) {
		t.Fatalf("去重后应剩 %d 项: %+v", len(want), dto.EnabledTools)
	}
	for i := range want {
		if dto.EnabledTools[i] != want[i] {
			t.Fatalf("第 %d 项应保留首次出现的规范形式 %s，得到 %s", i, want[i], dto.EnabledTools[i])
		}
	}
}

// TestValidateToolsMcpUpdate 更新启用清单走同一套校验。
func TestValidateToolsMcpUpdate(t *testing.T) {
	gw := &fakeMcpTools{tools: map[string][]string{
		userA + "|01960000-0000-7000-8000-00000000d001": {"read_file"},
	}}
	e := newMcpEnv(t, gw)
	a := seedAgent(t, e, userA, "已有")
	list := []string{"mcp:01960000-0000-7000-8000-00000000d001:read_file"}
	if _, err := e.svc.Update(context.Background(), userA, a.ID, UpdateRequest{EnabledTools: &list}); err != nil {
		t.Fatalf("更新放行合法引用失败: %v", err)
	}
	bad := []string{"mcp:01960000-0000-7000-8000-00000000d001:gone"}
	if _, err := e.svc.Update(context.Background(), userA, a.ID, UpdateRequest{EnabledTools: &bad}); codeOf(t, err) != 11405 {
		t.Fatalf("更新拒绝不合法引用: %v", err)
	}
}
