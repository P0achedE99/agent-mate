package agents

import (
	"context"
	"strings"
	"testing"
)

// 接线审查修复的服务层用例：custom:<工具ID> 引用规范化落库（删除保护对
// 各种写法都命中）与智能体记忆开关切换时推进抽取水位。

// TestCustomToolRefNormalizedOnSave uuid.Parse 放行大写、花括号、urn:uuid:
// 三种非规范写法；保存后必须都是规范形式（小写连字符），否则删除工具时
// 按规范形式的引用统计为 0——既不 409 也不级联，留下悬空引用。
func TestCustomToolRefNormalizedOnSave(t *testing.T) {
	e := newTestEnv()
	id2 := "01960000-0000-7000-8000-0000000000c2"
	id3 := "01960000-0000-7000-8000-0000000000c3"
	ta := &fakeToolAccess{allowed: map[string]bool{customToolID: true, id2: true, id3: true}}
	e.svc.SetToolAccess(ta)

	upper := strings.ToUpper(customToolID)
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "非规范写法",
		SystemPrompt: "你是助手",
		EnabledTools: []string{
			toolRefPrefix + upper,             // 大写
			toolRefPrefix + "{" + id2 + "}",   // 花括号
			toolRefPrefix + "urn:uuid:" + id3, // urn 前缀（数据库原本会拒收）
		},
	})
	if err != nil {
		t.Fatalf("三种非规范写法都应被接受并规范化: %v", err)
	}
	want := []string{
		toolRefPrefix + customToolID,
		toolRefPrefix + id2,
		toolRefPrefix + id3,
	}
	if len(dto.EnabledTools) != len(want) {
		t.Fatalf("enabled_tools 应有 %d 项: %+v", len(want), dto.EnabledTools)
	}
	for i := range want {
		if dto.EnabledTools[i] != want[i] {
			t.Fatalf("第 %d 项应规范成 %s，得到 %s", i, want[i], dto.EnabledTools[i])
		}
	}

	// Update 路径同样规范化
	up, err := e.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{
		EnabledTools: &[]string{toolRefPrefix + "{" + strings.ToUpper(id2) + "}"},
	})
	if err != nil {
		t.Fatalf("Update 应接受并规范化: %v", err)
	}
	if len(up.EnabledTools) != 1 || up.EnabledTools[0] != want[1] {
		t.Fatalf("Update 后引用应是规范形式: %+v", up.EnabledTools)
	}
}

// TestDeleteProtectionHitsNormalizedRefs 各种写法保存的引用（落库前已
// 规范化）都能被删除工具时的规范形式比对命中：非 cascade 返回 409，
// cascade 把引用移除。
func TestDeleteProtectionHitsNormalizedRefs(t *testing.T) {
	e := newTestEnv()
	ta := &fakeToolAccess{allowed: map[string]bool{customToolID: true}}
	e.svc.SetToolAccess(ta)
	// 用大写花括号写法创建（保存后是规范形式）
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "引用者",
		SystemPrompt: "你是助手",
		EnabledTools: []string{toolRefPrefix + "{" + strings.ToUpper(customToolID) + "}"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := toolRefPrefix + customToolID
	// 删除保护按规范形式统计：必须命中
	if n, err := e.svc.CountToolReferences(context.Background(), userA, ref); err != nil || n != 1 {
		t.Fatalf("规范形式的引用统计应命中 1: %d %v", n, err)
	}
	removed, err := e.svc.UnreferenceTool(context.Background(), userA, ref)
	if err != nil || removed != 1 {
		t.Fatalf("级联取消启用应命中 1: %d %v", removed, err)
	}
	got, _ := e.st.GetByID(context.Background(), userA, dto.ID)
	if len(got.EnabledTools) != 0 {
		t.Fatalf("引用应被移除: %+v", got.EnabledTools)
	}
}

// fakeWatermarkPusher 记录水位推进调用。
type fakeWatermarkPusher struct {
	calls  int
	agents []string
	err    error
}

func (f *fakeWatermarkPusher) PushMemoryWatermarksForAgent(_ context.Context, agentID string) (int64, error) {
	f.calls++
	f.agents = append(f.agents, agentID)
	if f.err != nil {
		return 0, f.err
	}
	return 1, nil
}

// TestUpdateMemoryTogglePushesWatermarks 智能体记忆开关切换（开→关与
// 关→开）都经窄接口推进该智能体全部会话的抽取水位；开关没变的更新不推。
// 关→开也推是会话级开关的同一语义（语义 22）：关闭期间说的话不补抽。
func TestUpdateMemoryTogglePushesWatermarks(t *testing.T) {
	e := newTestEnv()
	pusher := &fakeWatermarkPusher{}
	e.svc.SetMemoryWatermarkPusher(pusher)

	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "记忆开关", SystemPrompt: "你是助手",
	})
	if err != nil {
		t.Fatal(err)
	}
	if pusher.calls != 0 {
		t.Fatalf("创建不应推水位，got %d", pusher.calls)
	}
	// 开→关
	off := false
	if _, err := e.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{MemoryEnabled: &off}); err != nil {
		t.Fatal(err)
	}
	if pusher.calls != 1 || pusher.agents[0] != dto.ID {
		t.Fatalf("开→关应推一次水位: %+v", pusher.agents)
	}
	// 关→开
	on := true
	if _, err := e.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{MemoryEnabled: &on}); err != nil {
		t.Fatal(err)
	}
	if pusher.calls != 2 {
		t.Fatalf("关→开也应推水位，got %d", pusher.calls)
	}
	// 保持开启的普通更新：不推
	if _, err := e.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{
		Description: &[]string{"换个描述"}[0],
	}); err != nil {
		t.Fatal(err)
	}
	if pusher.calls != 2 {
		t.Fatalf("开关未变的更新不应推水位，got %d", pusher.calls)
	}
	// 推水位失败不阻断开关更新（开关已生效，靠领取排除与抽取复核兜底）
	e2 := newTestEnv()
	failing := &fakeWatermarkPusher{err: errUnknownTool}
	e2.svc.SetMemoryWatermarkPusher(failing)
	dto2, err := e2.svc.Create(context.Background(), userA, CreateRequest{Name: "失败路径", SystemPrompt: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e2.svc.Update(context.Background(), userA, dto2.ID, UpdateRequest{MemoryEnabled: &off}); err != nil {
		t.Fatalf("推水位失败不应让开关更新失败: %v", err)
	}
}
