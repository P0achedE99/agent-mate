package providers

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 删除渠道的引用保护（跨模块窄接口）单测。

// fakeAgentUsage 是 AgentUsage 的假实现：记录调用并按预设返回。
type fakeAgentUsage struct {
	count    int64
	countErr error
	calls    int
}

func (f *fakeAgentUsage) CountByProvider(_ context.Context, _, _ string) (int64, error) {
	f.calls++
	return f.count, f.countErr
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

func TestDeleteProviderConflictWhenReferenced(t *testing.T) {
	svc, _ := testService(t)
	st := svc.st.(*fakeStore)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("被引用渠道"))
	if err != nil {
		t.Fatal(err)
	}
	au := &fakeAgentUsage{count: 2}
	svc.SetAgentUsage(au)

	err = svc.Delete(ctx, unitTestUser, dto.ID)
	be := conflictOf(t, err)
	if be.Code != 11206 || be.HTTP != http.StatusConflict {
		t.Fatalf("应 409/11206，得到 %d/%d", be.Code, be.HTTP)
	}
	if be.UserMsg != "有 2 个智能体正在使用这个渠道，请先修改它们的模型配置" {
		t.Fatalf("用户提示不对: %q", be.UserMsg)
	}
	data, ok := be.Payload().(ProviderInUseData)
	if !ok {
		t.Fatalf("data 类型不对: %T", be.Payload())
	}
	if data.AgentCount != 2 {
		t.Fatalf("agent_count 应为 2，得到 %d", data.AgentCount)
	}
	if _, ok := st.items[dto.ID]; !ok {
		t.Fatal("被引用的渠道不应被删除")
	}
}

func TestDeleteProviderWhenUnreferenced(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("无引用渠道"))
	if err != nil {
		t.Fatal(err)
	}
	au := &fakeAgentUsage{count: 0}
	svc.SetAgentUsage(au)

	if err := svc.Delete(ctx, unitTestUser, dto.ID); err != nil {
		t.Fatalf("未被引用时删除应成功: %v", err)
	}
	if au.calls != 1 {
		t.Fatalf("应查询一次引用计数，得到 %d 次", au.calls)
	}
}

func TestDeleteProviderCountError(t *testing.T) {
	svc, _ := testService(t)
	st := svc.st.(*fakeStore)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("统计失败渠道"))
	if err != nil {
		t.Fatal(err)
	}
	svc.SetAgentUsage(&fakeAgentUsage{countErr: errors.New("db down")})

	if be := errs.From(svc.Delete(ctx, unitTestUser, dto.ID)); be.Code != errs.CodeInternal {
		t.Fatalf("统计失败应转内部错误，得到 %v", be)
	}
	if _, ok := st.items[dto.ID]; !ok {
		t.Fatal("统计失败时不应继续删除")
	}
}

// 未注入引用统计（部分单测环境）时保持旧行为：直接删除。
func TestDeleteProviderWithoutAgentUsage(t *testing.T) {
	logger := zerolog.Nop()
	svc := NewService(newFakeStore(), mustCodec(t), usagex.NewRecorder(nil, logger), logger)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("无网关渠道"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, unitTestUser, dto.ID); err != nil {
		t.Fatalf("未注入网关时删除应成功: %v", err)
	}
}

// 路径参数不是 UUID：直接 404，不打到数据库（uuid 列收到坏值会 500）。
func TestDeleteProviderInvalidUUID(t *testing.T) {
	svc, _ := testService(t)
	st := svc.st.(*fakeStore)
	ctx := context.Background()

	if err := svc.Delete(ctx, unitTestUser, "None"); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("非 UUID 应 404，得到 %v", err)
	}
	if st.getByIDCalls != 0 {
		t.Fatalf("不应查库，实际查询 %d 次", st.getByIDCalls)
	}
}
