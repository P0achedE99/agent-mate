package videogen

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// conversation_test.go：对话发起的生视频任务（conversation_id / message_id）
// 的成对校验（14400）、归属校验（14406）与落库。会话网关用假实现，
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

// TestSubmitConversationRefPair 只给一个关联 ID → 422/14400。
func TestSubmitConversationRefPair(t *testing.T) {
	convs := &fakeConvs{allow: true}
	st := newFakeStore()
	svc := newConvService(st, convs)
	ctx := context.Background()

	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{
		Prompt: "画", ConversationID: testID(30)}); errs.From(err).Code != 14400 {
		t.Fatalf("只给 conversation_id 应 14400，得到 %v", err)
	}
	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{
		Prompt: "画", MessageID: testID(31)}); errs.From(err).Code != 14400 {
		t.Fatalf("只给 message_id 应 14400，得到 %v", err)
	}
	if convs.calls != 0 {
		t.Fatal("参数不合法不应触达会话网关")
	}
}

// TestSubmitConversationRefScope 会话归属不通过 → 422/14406；网关基础设施
// 故障 → 内部错误；归属通过 → 落库带会话与消息。
func TestSubmitConversationRefScope(t *testing.T) {
	ctx := context.Background()
	convID, msgID := testID(30), testID(31)

	// 归属不通过
	convs := &fakeConvs{allow: false}
	st := newFakeStore()
	svc := newConvService(st, convs)
	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{
		Prompt: "画", ConversationID: convID, MessageID: msgID}); errs.From(err).Code != 14406 {
		t.Fatalf("归属不通过应 14406，得到 %v", err)
	}
	if convs.calls != 1 {
		t.Fatalf("应校验一次归属，得到 %d", convs.calls)
	}

	// 基础设施故障
	convs = &fakeConvs{allow: true, err: errs.ErrInternal}
	svc = newConvService(newFakeStore(), convs)
	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{
		Prompt: "画", ConversationID: convID, MessageID: msgID}); errs.From(err).Code != errs.CodeInternal {
		t.Fatalf("网关故障应内部错误，得到 %v", err)
	}

	// 通过：任务带会话归属
	convs = &fakeConvs{allow: true}
	st = newFakeStore()
	svc = newConvService(st, convs)
	res, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{
		Prompt: "画", ConversationID: convID, MessageID: msgID})
	if err != nil {
		t.Fatalf("归属通过提交不应失败: %v", err)
	}
	if res.Job.ConversationID == nil || *res.Job.ConversationID != convID ||
		res.Job.MessageID == nil || *res.Job.MessageID != msgID {
		t.Fatalf("任务应带会话归属: %+v", res.Job)
	}
}

// TestSubmitConversationGatewayMissing 未注入会话网关 → 归属不通过（14406）。
func TestSubmitConversationGatewayMissing(t *testing.T) {
	svc := newTestService(newFakeStore(), okChannel(), newFakeFiles(), &fakeUsage{})
	_, err := svc.Submit(context.Background(), testUserID, VideoGenerateRequest{
		Prompt: "画", ConversationID: testID(30), MessageID: testID(31)})
	if errs.From(err).Code != 14406 {
		t.Fatalf("网关未注入应 14406，得到 %v", err)
	}
}
