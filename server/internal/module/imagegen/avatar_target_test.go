package imagegen

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/media"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeAvatarCompleter 是 AgentAvatarCompleter 的假实现：记录回调参数。
type fakeAvatarCompleter struct {
	calls    int
	userID   string
	agentID  string
	jobID    string
	fileID   string
	respondE error
}

func (f *fakeAvatarCompleter) AvatarJobCompleted(_ context.Context, userID, agentID, jobID, imageFileID string) error {
	f.calls++
	f.userID, f.agentID, f.jobID, f.fileID = userID, agentID, jobID, imageFileID
	return f.respondE
}

// avatarTestEnv 组装头像目标用例的环境（渠道带一个生图模型、网关返回真
// PNG 头的字节）。
type avatarTestEnv struct {
	st      *fakeStore
	ch      *fakeChannels
	fs      *fakeFiles
	gw      *fakeGateway
	done    *fakeAvatarCompleter
	svc     *Service
	cleanup func()
}

func newAvatarTestEnv() *avatarTestEnv {
	// 重试参数压到毫秒级（测试不等真实退避）
	oa, or, ob := avatarApplyTimeout, avatarApplyRetries, avatarApplyBackoff
	avatarApplyTimeout, avatarApplyRetries, avatarApplyBackoff = 200*time.Millisecond, 3, time.Millisecond
	svcCleanup := func() { avatarApplyTimeout, avatarApplyRetries, avatarApplyBackoff = oa, or, ob }
	st := newFakeStore()
	ch := &fakeChannels{channel: &Channel{ID: "prov-1", Models: []ChannelModel{
		{ID: "img-model", Capabilities: []string{"image_generation"}},
	}}, stored: map[string]*Channel{}}
	fs := newFakeFiles()
	gw := &fakeGateway{resp: &media.ImageResponse{Data: []media.ImageResult{{URL: "https://upstream.test/img.png"}}},
		bytes: []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13}}
	// 执行期按任务保存的渠道取用：把 prov-1 放进 stored
	ch.stored["prov-1"] = ch.channel
	svc := NewService(st, ch, fs, nil, zerolog.Nop())
	svc.newGateway = func(*Channel) imageGateway { return gw }
	done := &fakeAvatarCompleter{}
	svc.SetAgentAvatarCompleter(done)
	t2 := &avatarTestEnv{st: st, ch: ch, fs: fs, gw: gw, done: done, svc: svc}
	t2.cleanup = svcCleanup
	return t2
}

const avatarTargetAgentID = "01970000-0000-7000-8000-00000000ab01"

// TestSubmitForAgentWrapsPrompt 提交头像任务：带 agent_id 目标、prompt 前后
// 补构图约束、尺寸固定正方形。
func TestSubmitForAgentWrapsPrompt(t *testing.T) {
	e := newAvatarTestEnv()
	dto, err := e.svc.SubmitForAgent(context.Background(), "01960000-0000-7000-8000-00000000000a",
		avatarTargetAgentID, "a blue robot", "", "")
	if err != nil {
		t.Fatalf("提交头像任务失败: %v", err)
	}
	job, err := e.st.GetByID(context.Background(), "01960000-0000-7000-8000-00000000000a", dto.ID)
	if err != nil || job == nil {
		t.Fatalf("任务应落库: %v", err)
	}
	if job.AgentID == nil || *job.AgentID != avatarTargetAgentID {
		t.Fatalf("任务应带智能体目标，实际 %v", job.AgentID)
	}
	if !contains(job.Prompt, avatarPromptPrefix) || !contains(job.Prompt, avatarPromptSuffix) || !contains(job.Prompt, "a blue robot") {
		t.Fatalf("prompt 应补齐构图约束，实际 %q", job.Prompt)
	}
	if job.Size != avatarTargetSize {
		t.Fatalf("头像任务尺寸应固定正方形，实际 %q", job.Size)
	}
	if job.ConversationID != nil || job.MessageID != nil {
		t.Fatal("独立接口路径不应带会话挂载")
	}
}

// TestSubmitForAgentWithConversation 对话路径：会话与消息成对挂载。
func TestSubmitForAgentWithConversation(t *testing.T) {
	e := newAvatarTestEnv()
	e.svc.SetConversationGateway(fakeConversationGateway{ok: true})
	dto, err := e.svc.SubmitForAgent(context.Background(), "01960000-0000-7000-8000-00000000000a",
		avatarTargetAgentID, "a blue robot", "01970000-0000-7000-8000-00000000ab02", "01970000-0000-7000-8000-00000000ab03")
	if err != nil {
		t.Fatalf("对话路径提交失败: %v", err)
	}
	job, _ := e.st.GetByID(context.Background(), "01960000-0000-7000-8000-00000000000a", dto.ID)
	if job.ConversationID == nil || job.MessageID == nil {
		t.Fatal("对话路径应带会话挂载")
	}
}

// TestSubmitForAgentValidation 防御性校验：agent_id 非法、渠道缺失、并发
// 超限都拒绝。
func TestSubmitForAgentValidation(t *testing.T) {
	e := newAvatarTestEnv()
	uid := "01960000-0000-7000-8000-00000000000a"
	if _, err := e.svc.SubmitForAgent(context.Background(), uid, "not-a-uuid", "x", "", ""); errs.From(err).HTTP != 422 {
		t.Fatalf("非法 agent_id 应 422，得到 %v", err)
	}
	// 渠道模块对「没有该能力的渠道」按 404 报错，SubmitForAgent 应转成 422
	e.ch.channel, e.ch.err = nil, errs.New(11205, http.StatusNotFound, "该能力还没有可用的服务渠道")
	if _, err := e.svc.SubmitForAgent(context.Background(), uid, avatarTargetAgentID, "x", "", ""); errs.From(err).HTTP != 422 {
		t.Fatalf("无渠道应 422，得到 %v", err)
	}
	e.ch.err = nil
	e.ch.channel = &Channel{ID: "prov-1", Models: []ChannelModel{{ID: "img-model", Capabilities: []string{"image_generation"}}}}
	e.st.activeCount = maxActiveJobsPerUser // CountActive 的桩：直接顶满在途上限
	if _, err := e.svc.SubmitForAgent(context.Background(), uid, avatarTargetAgentID, "x", "", ""); errs.From(err).Code != errs.CodeRateLimited {
		t.Fatalf("在途超限应 429/10006，得到 %v", err)
	}
}

// TestExecuteAvatarCallback 执行成功路径：带 agent_id 的任务触发回调（参数
// 齐全）；回调报错不影响任务成功落库；普通任务不触发回调；任务失败也不触发。
func TestExecuteAvatarCallback(t *testing.T) {
	ctx := context.Background()
	uid := "01960000-0000-7000-8000-00000000000a"

	// 成功：回调带任务归属与产物文件，任务行留下落库标记
	e := newAvatarTestEnv()
	t.Cleanup(e.cleanup)
	job := ImageJob{ID: testID(1), UserID: uid, Status: StatusRunning,
		Prompt: avatarPromptPrefix + "x" + avatarPromptSuffix, Model: "img-model",
		AgentID: strPtr(avatarTargetAgentID), ProviderID: strPtr("prov-1")}
	if err := e.st.Create(ctx, &job); err != nil {
		t.Fatal(err)
	}
	e.svc.execute(ctx, job)
	if e.done.calls != 1 || e.done.agentID != avatarTargetAgentID || e.done.userID != uid ||
		e.done.jobID != job.ID || e.done.fileID == "" {
		t.Fatalf("回调应带齐全参数，实际 %+v", e.done)
	}
	got, _ := e.st.GetByID(ctx, uid, job.ID)
	if got.Status != StatusSucceeded {
		t.Fatalf("任务应已成功，实际 %s", got.Status)
	}
	if got.AvatarAppliedAt == nil {
		t.Fatal("成功落头像后任务行应有落库标记")
	}
	if applied, msg, serr := e.svc.AvatarJobState(ctx, uid, job.ID); !applied || msg != "" || serr != nil {
		t.Fatalf("AvatarJobState 应报告已落库，得到 %v %q %v", applied, msg, serr)
	}

	// 普通任务（无 agent_id）：不触发回调
	e2 := newAvatarTestEnv()
	t.Cleanup(e2.cleanup)
	job2 := ImageJob{ID: testID(2), UserID: uid, Status: StatusRunning,
		Prompt: "x", Model: "img-model", ProviderID: strPtr("prov-1")}
	if err := e2.st.Create(ctx, &job2); err != nil {
		t.Fatal(err)
	}
	e2.svc.execute(ctx, job2)
	if e2.done.calls != 0 {
		t.Fatalf("普通任务不应触发头像回调，实际 %d 次", e2.done.calls)
	}

	// 失败任务：不触发回调
	e3 := newAvatarTestEnv()
	t.Cleanup(e3.cleanup)
	e3.gw.genErr = errs.New(errs.CodeServiceDirty, http.StatusBadGateway, "上游失败")
	job3 := ImageJob{ID: testID(3), UserID: uid, Status: StatusRunning,
		Prompt: "x", Model: "img-model", AgentID: strPtr(avatarTargetAgentID), ProviderID: strPtr("prov-1")}
	if err := e3.st.Create(ctx, &job3); err != nil {
		t.Fatal(err)
	}
	e3.svc.execute(ctx, job3)
	if e3.done.calls != 0 {
		t.Fatalf("失败任务不应触发头像回调，实际 %d 次", e3.done.calls)
	}
	got3, _ := e3.st.GetByID(ctx, uid, job3.ID)
	if got3.Status != StatusFailed {
		t.Fatalf("失败任务应置为 failed，实际 %s", got3.Status)
	}
}

// TestExecuteAvatarCallbackRetries 回调报错不影响任务成功落库，但会按
// 有界重试重试 3 次，全部失败把原因记到任务行（状态保持 succeeded）；
// AvatarJobState 据此报告「生成成功但换不上」。
func TestExecuteAvatarCallbackRetries(t *testing.T) {
	ctx := context.Background()
	uid := "01960000-0000-7000-8000-00000000000a"
	e := newAvatarTestEnv()
	t.Cleanup(e.cleanup)
	e.done.respondE = errs.New(errs.CodeInternal, 500, "智能体写库失败")
	job := ImageJob{ID: testID(4), UserID: uid, Status: StatusRunning,
		Prompt: "x", Model: "img-model", AgentID: strPtr(avatarTargetAgentID), ProviderID: strPtr("prov-1")}
	if err := e.st.Create(ctx, &job); err != nil {
		t.Fatal(err)
	}
	e.svc.execute(ctx, job)
	if e.done.calls != 3 {
		t.Fatalf("回调应重试 3 次，实际 %d 次", e.done.calls)
	}
	got, _ := e.st.GetByID(ctx, uid, job.ID)
	if got.Status != StatusSucceeded {
		t.Fatalf("回调报错不影响任务成功落库，实际 %s", got.Status)
	}
	if got.ErrorMessage == nil || !contains(*got.ErrorMessage, "没能自动换上") {
		t.Fatalf("失败原因应记到任务行，实际 %v", got.ErrorMessage)
	}
	if applied, msg, serr := e.svc.AvatarJobState(ctx, uid, job.ID); applied || msg == "" || serr != nil {
		t.Fatalf("AvatarJobState 应报告未落库且带原因，得到 %v %q %v", applied, msg, serr)
	}
}

// TestExecuteAvatarCallbackIdempotent 标记已写的任务不再触发回调（恰好落一次）。
func TestExecuteAvatarCallbackIdempotent(t *testing.T) {
	ctx := context.Background()
	uid := "01960000-0000-7000-8000-00000000000a"
	e := newAvatarTestEnv()
	t.Cleanup(e.cleanup)
	now := time.Now().UTC()
	job := ImageJob{ID: testID(5), UserID: uid, Status: StatusSucceeded,
		Prompt: "x", Model: "img-model", AgentID: strPtr(avatarTargetAgentID),
		ProviderID: strPtr("prov-1"), AvatarAppliedAt: &now}
	if err := e.st.Create(ctx, &job); err != nil {
		t.Fatal(err)
	}
	e.svc.applyAvatar(ctx, job, "file-x")
	if e.done.calls != 0 {
		t.Fatalf("已标记的任务不应再触发回调，实际 %d 次", e.done.calls)
	}
}

// fakeConversationGateway 是 ConversationGateway 的假实现（对话路径归属
// 校验恒按 ok 走）。
type fakeConversationGateway struct{ ok bool }

func (f fakeConversationGateway) AssistantMessage(context.Context, string, string, string) (bool, error) {
	return f.ok, nil
}

func strPtr(s string) *string { return &s }

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
