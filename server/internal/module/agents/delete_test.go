package agents

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 删除智能体的引用保护与强制删除（跨模块窄接口）单测。

// fakeConvUsage 是 ConversationUsage 的假实现：记录调用并按预设返回。
// DeleteConversations 成功后 count 清零，与真实实现（会话被删后统计为 0）一致。
type fakeConvUsage struct {
	count      int64
	countErr   error
	deleted    int64
	generating int64
	deleteErr  error

	countCalls  int
	deleteCalls int
}

func (f *fakeConvUsage) CountConversations(_ context.Context, _, _ string) (int64, error) {
	f.countCalls++
	return f.count, f.countErr
}

func (f *fakeConvUsage) DeleteConversations(_ context.Context, _, _ string) (int64, int64, error) {
	f.deleteCalls++
	if f.deleteErr == nil && f.generating == 0 {
		f.count = 0
	}
	return f.deleted, f.generating, f.deleteErr
}

// conflictOf 取出冲突错误（含 data），不是 409 冲突错误时报错。
func conflictOf(t *testing.T, err error) *errs.Error {
	t.Helper()
	if err == nil {
		t.Fatal("应返回冲突错误")
	}
	be := errs.From(err)
	if be.HTTP != http.StatusConflict {
		t.Fatalf("应为 409 冲突错误，得到 %d: %v", be.HTTP, err)
	}
	if be.Payload() == nil {
		t.Fatalf("冲突错误应携带 data: %v", err)
	}
	return be
}

func TestDeleteConflictWithoutForce(t *testing.T) {
	e := newTestEnv()
	own := seedAgent(t, e, userA, "被会话引用")
	cu := &fakeConvUsage{count: 3}
	e.svc.SetConversationUsage(cu)

	err := e.svc.Delete(context.Background(), userA, own.ID, false)
	be := conflictOf(t, err)
	if be.Code != 11408 || be.HTTP != http.StatusConflict {
		t.Fatalf("应 409/11408，得到 %d/%d", be.Code, be.HTTP)
	}
	if be.UserMsg != "有 3 个会话正在使用这个智能体。可以删除这些会话后再试，或选择连同会话一起删除" {
		t.Fatalf("用户提示不对: %q", be.UserMsg)
	}
	data, ok := be.Payload().(AgentInUseData)
	if !ok {
		t.Fatalf("data 类型不对: %T", be.Payload())
	}
	if data.ConversationCount != 3 {
		t.Fatalf("conversation_count 应为 3，得到 %d", data.ConversationCount)
	}
	// 智能体应保持未删
	if _, err := e.st.GetByID(context.Background(), userA, own.ID); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if e.st.items[own.ID] == nil {
		t.Fatal("不带 force 时智能体不应被删除")
	}
	if cu.deleteCalls != 0 {
		t.Fatal("不带 force 时不应触发会话删除")
	}
}

func TestDeleteForceRemovesAgent(t *testing.T) {
	e := newTestEnv()
	own := seedAgent(t, e, userA, "连同会话删除")
	cu := &fakeConvUsage{count: 2, deleted: 2, generating: 0}
	e.svc.SetConversationUsage(cu)

	if err := e.svc.Delete(context.Background(), userA, own.ID, true); err != nil {
		t.Fatalf("force 删除应成功: %v", err)
	}
	if cu.deleteCalls != 1 {
		t.Fatalf("应调用一次会话清理，得到 %d 次", cu.deleteCalls)
	}
	if _, ok := e.st.items[own.ID]; ok {
		t.Fatal("force 删除后智能体应不存在")
	}
}

func TestDeleteForceStopsOnGenerating(t *testing.T) {
	e := newTestEnv()
	own := seedAgent(t, e, userA, "有生成中会话")
	cu := &fakeConvUsage{count: 3, deleted: 2, generating: 1}
	e.svc.SetConversationUsage(cu)

	err := e.svc.Delete(context.Background(), userA, own.ID, true)
	be := conflictOf(t, err)
	if be.Code != 11409 || be.HTTP != http.StatusConflict {
		t.Fatalf("应 409/11409，得到 %d/%d", be.Code, be.HTTP)
	}
	if be.UserMsg != "有 1 个会话正在生成回答，请等生成完成或先停止生成，再删除这个智能体" {
		t.Fatalf("用户提示不对: %q", be.UserMsg)
	}
	data, ok := be.Payload().(AgentInUseData)
	if !ok || data.ConversationCount != 1 {
		t.Fatalf("data 应为生成中会话数 1，得到 %+v", be.Payload())
	}
	if _, ok := e.st.items[own.ID]; !ok {
		t.Fatal("有会话正在生成时智能体不应被删除")
	}
}

func TestDeleteWithoutConversations(t *testing.T) {
	e := newTestEnv()
	own := seedAgent(t, e, userA, "无会话")
	cu := &fakeConvUsage{count: 0}
	e.svc.SetConversationUsage(cu)

	if err := e.svc.Delete(context.Background(), userA, own.ID, true); err != nil {
		t.Fatalf("无会话时 force 删除应成功: %v", err)
	}
	if cu.deleteCalls != 0 {
		t.Fatal("无会话时不应触发会话清理")
	}
	if _, ok := e.st.items[own.ID]; ok {
		t.Fatal("删除后智能体应不存在")
	}
}

func TestDeleteConversationCountError(t *testing.T) {
	e := newTestEnv()
	own := seedAgent(t, e, userA, "统计失败")
	e.svc.SetConversationUsage(&fakeConvUsage{countErr: errors.New("db down")})

	err := e.svc.Delete(context.Background(), userA, own.ID, false)
	if errs.From(err).Code != errs.CodeInternal {
		t.Fatalf("统计失败应转内部错误，得到 %v", err)
	}
	if _, ok := e.st.items[own.ID]; !ok {
		t.Fatal("统计失败时不应继续删除")
	}
}

// 未注入会话网关（部分单测环境）时删除保持旧行为：不做会话检查。
func TestDeleteWithoutConversationGateway(t *testing.T) {
	e := newTestEnv()
	own := seedAgent(t, e, userA, "无网关")
	if err := e.svc.Delete(context.Background(), userA, own.ID, false); err != nil {
		t.Fatalf("未注入网关时删除应成功: %v", err)
	}
}

func TestCountByProvider(t *testing.T) {
	e := newTestEnv()
	a := seedAgent(t, e, userA, "引用渠道")
	other := seedAgent(t, e, userA, "引用另一渠道")
	other.ModelConfig.ProviderID = "p-2"
	if err := e.st.Save(context.Background(), &other); err != nil {
		t.Fatalf("改配置失败: %v", err)
	}
	// 别人的智能体不计入
	seedAgent(t, e, userB, "别人的")

	n, err := e.svc.CountByProvider(context.Background(), userA, a.ModelConfig.ProviderID)
	if err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("引用该渠道的智能体数应为 1，得到 %d", n)
	}
}

func TestAvatarFileInUse(t *testing.T) {
	e := newTestEnv()
	fileID := "01960000-0000-7000-8000-0000000000f1"
	a := seedAgent(t, e, userA, "带头像")
	a.AvatarFileID = &fileID
	if err := e.st.Save(context.Background(), &a); err != nil {
		t.Fatalf("写入头像失败: %v", err)
	}
	seedAgent(t, e, userA, "无头像")

	used, err := e.svc.AvatarFileInUse(context.Background(), userA, fileID)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if !used {
		t.Fatal("文件应被智能体头像引用")
	}
	// 别人的智能体不算
	used, _ = e.svc.AvatarFileInUse(context.Background(), userB, fileID)
	if used {
		t.Fatal("其他用户的智能体不应命中")
	}
	// 未使用的文件不命中
	used, _ = e.svc.AvatarFileInUse(context.Background(), userA, "01960000-0000-7000-8000-0000000000f2")
	if used {
		t.Fatal("未使用的文件不应命中")
	}
}
