package agents

// Names 批量取名（使用画像的常用智能体列表用）的单测：归属校验、内置
// 智能体分支、非法 ID 过滤与错误透传。内置智能体不落库，走预设；自建的
// 只回当前用户自己的（别人的 ID 当查不到，不回名称）。

import (
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// namesErrStore 在 fakeStore 之上把 GetByID 换成恒返回错误，验证错误透传
// （其余方法透传给内嵌的 fakeStore）。
type namesErrStore struct {
	*fakeStore
	err error
}

func (f *namesErrStore) GetByID(_ context.Context, _, _ string) (*Agent, error) {
	return nil, f.err
}

// byID 把结果转成 id→ref 的映射，断言更直观。
func byID(refs []AgentNameRef) map[string]AgentNameRef {
	out := make(map[string]AgentNameRef, len(refs))
	for _, r := range refs {
		out[r.ID] = r
	}
	return out
}

func TestNamesBatchLookup(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()
	// userA 的自建智能体与 userB 的自建智能体（同样的名字，验证隔离不看名字）
	own := &Agent{Name: "自建甲", UserID: userA}
	if err := e.st.Create(ctx, own); err != nil {
		t.Fatalf("构造自建智能体失败: %v", err)
	}
	others := &Agent{Name: "别人的智能体", UserID: userB}
	if err := e.st.Create(ctx, others); err != nil {
		t.Fatalf("构造他人智能体失败: %v", err)
	}

	refs, err := e.svc.Names(ctx, userA, []string{
		BuiltinGeneralID, // 内置：走预设
		own.ID,           // 本人自建：回名称
		others.ID,        // 别人的自建：不回名称
		"not-a-uuid",     // 非法 UUID：跳过
		"",               // 空串：跳过
	})
	if err != nil {
		t.Fatalf("Names 不应报错: %v", err)
	}
	got := byID(refs)

	builtin, ok := got[BuiltinGeneralID]
	if !ok || !builtin.Builtin || builtin.Name != "通用助手" {
		t.Fatalf("内置智能体应命中预设并带内置标记：%+v", builtin)
	}
	mine, ok := got[own.ID]
	if !ok || mine.Builtin || mine.Name != "自建甲" {
		t.Fatalf("本人的自建智能体应回名称：%+v", mine)
	}
	if leaked, ok := got[others.ID]; ok {
		t.Fatalf("别人的自建智能体不应回名称，得到 %+v", leaked)
	}
	if len(refs) != 2 {
		t.Fatalf("非法 UUID 与空串应被跳过，只回 2 条：%+v", refs)
	}
}

func TestNamesOwnershipFilters(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()
	others := &Agent{Name: "userB 的智能体", UserID: userB}
	if err := e.st.Create(ctx, others); err != nil {
		t.Fatalf("构造他人智能体失败: %v", err)
	}

	// 以 userB 身份查询：只能看到 userB 自己的
	refs, err := e.svc.Names(ctx, userB, []string{others.ID, userA + "-owned-uuid"})
	if err != nil {
		t.Fatalf("Names 不应报错: %v", err)
	}
	if len(refs) != 1 || refs[0].ID != others.ID || refs[0].Name != "userB 的智能体" {
		t.Fatalf("userB 应只看到自己的智能体：%+v", refs)
	}
}

func TestNamesEmptyAndMissing(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()
	// 全部 ID 都查不到：返回空切片而不是 nil（调用方遍历安全）
	refs, err := e.svc.Names(ctx, userA, []string{
		"01970000-0000-7000-8000-0000000000ff",
	})
	if err != nil {
		t.Fatalf("Names 不应报错: %v", err)
	}
	if refs == nil || len(refs) != 0 {
		t.Fatalf("查不到应返回空切片：%+v", refs)
	}
	// 空入参同理
	if refs, err = e.svc.Names(ctx, userA, nil); err != nil || len(refs) != 0 {
		t.Fatalf("空入参应返回空切片：%+v, %v", refs, err)
	}
}

func TestNamesErrorPassthrough(t *testing.T) {
	st := &namesErrStore{fakeStore: newFakeStore(), err: errors.New("db down")}
	svc := NewService(st, &fakeChannels{}, nil, zerolog.Nop())
	_, err := svc.Names(context.Background(), userA, []string{
		"01970000-0000-7000-8000-0000000000ff",
	})
	if err == nil {
		t.Fatal("存储错误应上抛")
	}
	if be := errs.From(err); be.Code != errs.CodeInternal {
		t.Fatalf("存储错误应归一为内部错误，得到 %d", be.Code)
	}
}
