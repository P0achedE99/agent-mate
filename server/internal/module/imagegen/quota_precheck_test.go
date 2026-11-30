package imagegen

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 存储额度预检（两道拦截）的行为钉子：预估体量按单张上限，预检失败时
// 上游网关必须零调用——不能让用户先花了上游的钱再因为存不下而失败。

// quotaExceeded 是模拟文件模块 413/11310 的预检错误。
func quotaExceeded() error {
	return errs.New(11310, http.StatusRequestEntityTooLarge, "存储空间不足")
}

// TestSubmitStorageHeadroomRejected 受理处第一道：额度预检失败时任务不落库、
// 不再触达后续受理逻辑，估算量按单张上限。
func TestSubmitStorageHeadroomRejected(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	fs.headroomErr = quotaExceeded()
	svc := newTestService(st, okChannel(), fs, &fakeUsage{})

	_, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画"})
	if errs.From(err).Code != 11310 {
		t.Fatalf("提交应被 11310 拒绝，得到 %v", err)
	}
	if len(st.jobs) != 0 {
		t.Fatalf("预检失败的任务不应落库，得到 %d 条", len(st.jobs))
	}
	if len(fs.headroomCalls) != 1 || fs.headroomCalls[0] != storageEstimateBytes {
		t.Fatalf("受理处应按单张上限 %d 估算一次，得到 %v", storageEstimateBytes, fs.headroomCalls)
	}
	if fs.headroomCalls[0] != MaxImageBytes {
		t.Fatalf("估算量应取现成的单张上限 MaxImageBytes，得到 %d", fs.headroomCalls[0])
	}
}

// TestSubmitForAgentStorageHeadroomRejected 头像任务受理处同样拦截。
func TestSubmitForAgentStorageHeadroomRejected(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	fs.headroomErr = quotaExceeded()
	svc := newTestService(st, okChannel(), fs, &fakeUsage{})

	_, err := svc.SubmitForAgent(context.Background(), testUserID, testID(3), "头像", "", "")
	if errs.From(err).Code != 11310 {
		t.Fatalf("提交应被 11310 拒绝，得到 %v", err)
	}
	if len(st.jobs) != 0 {
		t.Fatalf("预检失败的任务不应落库，得到 %d 条", len(st.jobs))
	}
}

// TestRunJobStorageHeadroomRejected 执行处第二道：排队期间额度被占满时，
// gw.Generate / gw.Edit 零调用（上游零计费），任务置失败且错误透传 11310。
func TestRunJobStorageHeadroomRejected(t *testing.T) {
	st := newFakeStore()
	ch := okChannel()
	ch.stored = map[string]*Channel{"prov_image_1": ch.channel} // 执行期按保存的渠道 ID 解析
	fs := newFakeFiles()
	svc := newTestService(st, ch, fs, &fakeUsage{})
	dto, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画"})
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}

	// 排队期间额度被占满：执行前预检失败
	fs.headroomErr = quotaExceeded()
	gw := okGateway()
	svc.newGateway = func(*Channel) imageGateway { return gw }
	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("执行轮不应失败: %v", err)
	}
	if len(gw.genReq) != 0 || len(gw.editReq) != 0 || gw.imgCalls != 0 {
		t.Fatalf("预检失败时上游网关必须零调用: generate=%d edit=%d imageBytes=%d",
			len(gw.genReq), len(gw.editReq), gw.imgCalls)
	}
	done := st.jobs[dto.ID]
	if done.Status != StatusFailed {
		t.Fatalf("任务应置失败，得到 %s", done.Status)
	}
	if done.ErrorMessage == nil || !strings.Contains(*done.ErrorMessage, "存储空间不足") {
		t.Fatalf("失败原因应透传给用户，得到 %v", done.ErrorMessage)
	}
}
