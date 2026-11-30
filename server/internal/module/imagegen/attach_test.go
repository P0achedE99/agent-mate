package imagegen

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// attach_test.go：对话发起的生图任务在工具等待窗口外完成时的异步回挂
//（AttachGeneratedFile 由对话模块实现，这里断言本模块在任务成功后把登记好
// 的文件 ID 交给回挂窄接口，且只对带会话归属的任务回挂）。

// fakeAttacher 是 ConversationAttacher 的假实现：记录回挂请求，可注入错误。
type fakeAttacher struct {
	mu    sync.Mutex
	calls []AttachRequest
	err   error
}

func (f *fakeAttacher) Attach(_ context.Context, req AttachRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	return f.err
}

func (f *fakeAttacher) recorded() []AttachRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]AttachRequest(nil), f.calls...)
}

// convJob 落一条带会话归属的待执行任务（对话发起：任务挂到本轮助手消息）。
func convJob(t *testing.T, st *fakeStore) ImageJob {
	t.Helper()
	j := pendingJob(t, st)
	convID, msgID := testID(30), testID(31)
	j.ConversationID = &convID
	j.MessageID = &msgID
	st.jobs[j.ID] = j
	return j
}

// TestExecuteAttachesToConversation 窗口外完成的对话生图：任务成功后把生成图
// 回挂到发起的助手消息（文件 ID 是登记后的那个）。
func TestExecuteAttachesToConversation(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	job := convJob(t, st)
	svc := newTestService(st, okChannel(), fs, &fakeUsage{})
	svc.newGateway = func(*Channel) imageGateway { return okGateway() }
	att := &fakeAttacher{}
	svc.SetConversationAttacher(att)

	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("执行不应失败: %v", err)
	}
	done := st.jobs[job.ID]
	if done.Status != StatusSucceeded {
		t.Fatalf("任务应成功，得到 %s（error=%v）", done.Status, done.ErrorMessage)
	}
	calls := att.recorded()
	if len(calls) != 1 {
		t.Fatalf("应回挂一次，得到 %d", len(calls))
	}
	c := calls[0]
	if c.UserID != testUserID || c.ConversationID != *job.ConversationID || c.MessageID != *job.MessageID {
		t.Fatalf("回挂归属不对: %+v", c)
	}
	if c.FileID != fs.saved[0] || c.FileID != *done.ImageFileID {
		t.Fatalf("回挂的应是登记好的生成图: %v vs %v", c.FileID, fs.saved)
	}
}

// TestExecuteSkipsAttachWithoutConversationRef 独立生图（无会话归属）不回挂。
func TestExecuteSkipsAttachWithoutConversationRef(t *testing.T) {
	st := newFakeStore()
	job := pendingJob(t, st) // 没有 ConversationID / MessageID
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	svc.newGateway = func(*Channel) imageGateway { return okGateway() }
	att := &fakeAttacher{}
	svc.SetConversationAttacher(att)

	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st.jobs[job.ID].Status != StatusSucceeded {
		t.Fatal("任务应成功")
	}
	if calls := att.recorded(); len(calls) != 0 {
		t.Fatalf("无会话归属不应回挂: %+v", calls)
	}
}

// TestExecuteAttachFailureKeepsSuccess 回挂失败（对话侧基础设施故障）不影响
// 任务成功：任务与图片记录都在，用户可稍后手动查看。
func TestExecuteAttachFailureKeepsSuccess(t *testing.T) {
	st := newFakeStore()
	job := convJob(t, st)
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	svc.newGateway = func(*Channel) imageGateway { return okGateway() }
	att := &fakeAttacher{err: errors.New("attach unit-test boom")}
	svc.SetConversationAttacher(att)

	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("回挂失败不应让整轮失败: %v", err)
	}
	done := st.jobs[job.ID]
	if done.Status != StatusSucceeded || done.ImageFileID == nil {
		t.Fatalf("回挂失败不应改写任务结果: %+v", done)
	}
	if calls := att.recorded(); len(calls) != 1 {
		t.Fatalf("回挂应被尝试一次: %d", len(calls))
	}
}

// TestExecuteSkipsAttachWhenGatewayMissing 未接线（本模块单测环境）时跳过
// 回挂，不 panic。
func TestExecuteSkipsAttachWhenGatewayMissing(t *testing.T) {
	st := newFakeStore()
	job := convJob(t, st)
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	svc.newGateway = func(*Channel) imageGateway { return okGateway() }
	// 不注入 attacher

	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st.jobs[job.ID].Status != StatusSucceeded {
		t.Fatal("未接线也应照常成功")
	}
}
