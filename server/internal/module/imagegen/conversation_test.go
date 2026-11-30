package imagegen

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// conversation_test.go：对话发起的生图任务（conversation_id / message_id）
// 的成对校验（13400）、归属校验（13403）与落库。会话网关用假实现，
// 不连数据库。

// fakeConvs 是 ConversationGateway 的假实现：allow 决定归属校验结果。
type fakeConvs struct {
	allow bool
	err   error
	calls int
}

func (f *fakeConvs) AssistantMessage(_ context.Context, _, _, _ string) (bool, error) {
	f.calls++
	return f.allow, f.err
}

// newConvService 构造带会话网关的提交服务（只测提交，不执行）。
func newConvService(st *fakeStore, convs *fakeConvs) *Service {
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	svc.SetConversationGateway(convs)
	return svc
}

// TestSubmitConversationRefPair 只给一个关联 ID → 422/13400。
func TestSubmitConversationRefPair(t *testing.T) {
	convs := &fakeConvs{allow: true}
	st := newFakeStore()
	svc := newConvService(st, convs)
	ctx := context.Background()

	if _, err := svc.Submit(ctx, testUserID, ImageGenerateRequest{
		Prompt: "一张猫", ConversationID: testJobID,
	}); errs.From(err).Code != 13400 {
		t.Fatalf("只给 conversation_id 应 13400: %v", err)
	}
	if _, err := svc.Submit(ctx, testUserID, ImageGenerateRequest{
		Prompt: "一张猫", MessageID: testJobID,
	}); errs.From(err).Code != 13400 {
		t.Fatalf("只给 message_id 应 13400: %v", err)
	}
	if convs.calls != 0 {
		t.Fatalf("成对校验失败时不应再查归属: %d", convs.calls)
	}
}

// TestSubmitConversationScope 归属不通过（不是本人的会话或消息不是助手
// 消息）→ 422/13403。
func TestSubmitConversationScope(t *testing.T) {
	convs := &fakeConvs{allow: false}
	st := newFakeStore()
	svc := newConvService(st, convs)
	_, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{
		Prompt:         "一张猫",
		ConversationID: testUserID,
		MessageID:      testJobID,
	})
	if errs.From(err).Code != 13403 {
		t.Fatalf("归属不通过应 13403: %v", err)
	}

	// 网关故障按内部错误处理，不静默放行
	convs.err = errs.ErrInternal.WithDetail("db down")
	if _, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{
		Prompt: "一张猫", ConversationID: testUserID, MessageID: testJobID,
	}); errs.From(err).Code != errs.CodeInternal {
		t.Fatalf("网关故障应按内部错误: %v", err)
	}
}

// TestSubmitConversationGatewayMissing 网关未注入时带关联参数的提交按
// 13403 拒绝（绝不把「未接线」当作通过）；独立提交不受影响。
func TestSubmitConversationGatewayMissing(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	ctx := context.Background()
	if _, err := svc.Submit(ctx, testUserID, ImageGenerateRequest{
		Prompt: "一张猫", ConversationID: testUserID, MessageID: testJobID,
	}); errs.From(err).Code != 13403 {
		t.Fatalf("未接线应 13403: %v", err)
	}
	dto, err := svc.Submit(ctx, testUserID, ImageGenerateRequest{Prompt: "一张猫"})
	if err != nil {
		t.Fatalf("独立提交不受影响: %v", err)
	}
	if dto.ConversationID != nil || dto.MessageID != nil {
		t.Fatalf("独立提交的关联字段应为 null: %+v", dto)
	}
}

// TestSubmitConversationOK 校验通过：两个字段落库并随任务输出。
func TestSubmitConversationOK(t *testing.T) {
	convs := &fakeConvs{allow: true}
	st := newFakeStore()
	svc := newConvService(st, convs)
	ctx := context.Background()
	dto, err := svc.Submit(ctx, testUserID, ImageGenerateRequest{
		Prompt:         "一张猫",
		ConversationID: testUserID,
		MessageID:      testJobID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if convs.calls != 1 {
		t.Fatalf("应经网关校验一次: %d", convs.calls)
	}
	if dto.ConversationID == nil || *dto.ConversationID != testUserID ||
		dto.MessageID == nil || *dto.MessageID != testJobID {
		t.Fatalf("关联字段应落库并输出: %+v", dto)
	}
	// 落库行同样带两个字段
	row, err := st.GetByID(ctx, testUserID, dto.ID)
	if err != nil || row == nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	if row.ConversationID == nil || *row.ConversationID != testUserID ||
		row.MessageID == nil || *row.MessageID != testJobID {
		t.Fatalf("落库行缺关联字段: %+v", row)
	}
	// 独立提交的关联字段保持 null（对照）
	solo, err := svc.Submit(ctx, testUserID, ImageGenerateRequest{Prompt: "一朵云"})
	if err != nil {
		t.Fatal(err)
	}
	if solo.ConversationID != nil || solo.MessageID != nil {
		t.Fatalf("独立提交不应带关联字段: %+v", solo)
	}
}
