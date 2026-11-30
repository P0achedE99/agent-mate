package videogen

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 存储额度预检（两道拦截）的行为钉子：预估体量按本模块现成的单条成片上限，
// 预检失败时上游网关必须零调用——上游创建远端任务即计费，不能让用户先花
// 了钱再因为存不下而丢成片。

// TestSubmitStorageHeadroomRejected 受理处第一道：额度预检失败时任务不落库，
// 估算量按单条成片上限 MaxVideoBytes。
func TestSubmitStorageHeadroomRejected(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	fs.headroomErr = errs.New(11310, http.StatusRequestEntityTooLarge, "存储空间不足")
	svc := newTestService(st, okChannel(), fs, &fakeUsage{})

	_, err := svc.Submit(context.Background(), testUserID, VideoGenerateRequest{Prompt: "生成"})
	if errs.From(err).Code != 11310 {
		t.Fatalf("提交应被 11310 拒绝，得到 %v", err)
	}
	if len(st.jobs) != 0 {
		t.Fatalf("预检失败的任务不应落库，得到 %d 条", len(st.jobs))
	}
	if len(fs.headroomCalls) != 1 || fs.headroomCalls[0] != storageEstimateBytes {
		t.Fatalf("受理处应按单条上限 %d 估算一次，得到 %v", storageEstimateBytes, fs.headroomCalls)
	}
	if fs.headroomCalls[0] != MaxVideoBytes {
		t.Fatalf("估算量应取现成的成片上限 MaxVideoBytes，得到 %d", fs.headroomCalls[0])
	}
}

// TestSubmitOneStorageHeadroomRejected 提交处第二道：排队期间额度被占满时，
// 远端提交零调用（上游零计费），任务按提交失败终态落库。
func TestSubmitOneStorageHeadroomRejected(t *testing.T) {
	svc, st, _, fs, _, _ := newPassFixture(t)
	gw := okGateway(&fakeUsage{})
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()

	job := queuedJob(t, st, "一只柯基在雪地奔跑")
	// 排队期间额度被占满：提交前预检失败
	fs.headroomErr = errs.New(11310, http.StatusRequestEntityTooLarge, "存储空间不足")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("执行轮不应失败: %v", err)
	}
	if len(gw.createReqs) != 0 {
		t.Fatalf("预检失败时远端提交必须零调用，得到 %d 次", len(gw.createReqs))
	}
	got, err := st.GetByID(ctx, testUserID, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusFailed {
		t.Fatalf("任务应按提交失败终态落库，得到 %s", got.Status)
	}
	if got.ErrorMessage == nil || !strings.Contains(*got.ErrorMessage, "存储空间不足") {
		t.Fatalf("失败原因应透传给用户，得到 %v", got.ErrorMessage)
	}
	if len(fs.headroomCalls) != 1 || fs.headroomCalls[0] != storageEstimateBytes {
		t.Fatalf("提交处应按单条上限估算一次，得到 %v", fs.headroomCalls)
	}
}
