package videogen

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// attach_test.go：对话发起的生视频任务成功后的异步回挂（AttachGeneratedFile
// 由对话模块实现，这里断言本模块在任务落库成功后把登记好的成片文件 ID 交给
// 回挂窄接口，且只对带会话归属的任务回挂）。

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

// convJob 落一条带会话归属的排队任务（对话发起：挂到本轮助手消息，工具
// 提交即返回，成片完成后回挂到那条消息）。
func convJob(t *testing.T, st *fakeStore) VideoJob {
	t.Helper()
	j := queuedJob(t, st, "柯基在雪地里奔跑五秒")
	convID, msgID := testID(30), testID(31)
	j.ConversationID = &convID
	j.MessageID = &msgID
	st.jobs[j.ID] = j
	return j
}

// TestRunPassAttachesToConversation 任务成功后把成片回挂到发起的助手消息：
// 文件 ID 是登记后的成片，归属是任务上保存的会话与消息。
func TestRunPassAttachesToConversation(t *testing.T) {
	svc, st, _, fs, _, clock := newPassFixture(t)
	gw := okGateway(nil)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	job := convJob(t, st)
	att := &fakeAttacher{}
	svc.SetConversationAttacher(att)
	ctx := context.Background()

	// 第一轮：领取并提交上游；拨到轮询到期，上游完成 → 同一轮下载、登记、落库
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Add(pollInterval + time.Second)
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusSucceeded || len(fs.saved) != 1 {
		t.Fatalf("任务应成功且成片已登记: %+v saved=%v", got, fs.saved)
	}
	calls := att.recorded()
	if len(calls) != 1 {
		t.Fatalf("应回挂一次，得到 %d", len(calls))
	}
	c := calls[0]
	if c.UserID != testUserID || c.ConversationID != *job.ConversationID || c.MessageID != *job.MessageID {
		t.Fatalf("回挂归属不对: %+v", c)
	}
	if c.FileID != fs.saved[0] || got.VideoFileID == nil || c.FileID != *got.VideoFileID {
		t.Fatalf("回挂的应是登记好的成片: %v vs %v", c.FileID, fs.saved)
	}
}

// TestRunPassSkipsAttachWithoutConversationRef 独立提交（无会话归属）不回挂。
func TestRunPassSkipsAttachWithoutConversationRef(t *testing.T) {
	svc, st, _, _, _, clock := newPassFixture(t)
	gw := okGateway(nil)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	job := queuedJob(t, st, "没有会话归属的") // 独立生视频页的提交
	att := &fakeAttacher{}
	svc.SetConversationAttacher(att)

	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	clock.Add(pollInterval + time.Second)
	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), testUserID, job.ID)
	if got.Status != StatusSucceeded {
		t.Fatalf("任务应成功，得到 %s", got.Status)
	}
	if calls := att.recorded(); len(calls) != 0 {
		t.Fatalf("无会话归属不应回挂: %+v", calls)
	}
}

// TestRunPassAttachFailureKeepsSuccess 回挂失败（对话侧基础设施故障）不影响
// 任务成功：任务与成片记录都在，可经任务查询接口拿预签名地址。
func TestRunPassAttachFailureKeepsSuccess(t *testing.T) {
	svc, st, _, _, _, clock := newPassFixture(t)
	gw := okGateway(nil)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	job := convJob(t, st)
	att := &fakeAttacher{err: errors.New("attach unit-test boom")}
	svc.SetConversationAttacher(att)

	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatalf("回挂失败不应让整轮失败: %v", err)
	}
	clock.Add(pollInterval + time.Second)
	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), testUserID, job.ID)
	if got.Status != StatusSucceeded || got.VideoFileID == nil {
		t.Fatalf("回挂失败不应改写任务结果: %+v", got)
	}
	if calls := att.recorded(); len(calls) != 1 {
		t.Fatalf("回挂应被尝试一次: %d", len(calls))
	}
}

// TestRunPassSkipsAttachWhenGatewayMissing 未接线（单测环境）时跳过回挂，
// 任务照常成功。
func TestRunPassSkipsAttachWhenGatewayMissing(t *testing.T) {
	svc, st, _, _, _, clock := newPassFixture(t)
	gw := okGateway(nil)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	job := convJob(t, st)
	// 不注入 attacher

	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	clock.Add(pollInterval + time.Second)
	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), testUserID, job.ID)
	if got.Status != StatusSucceeded {
		t.Fatalf("未接线也应照常成功，得到 %s", got.Status)
	}
}
