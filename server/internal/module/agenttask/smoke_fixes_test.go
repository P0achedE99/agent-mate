// smoke_fixes_test.go 是联调暴露的四个确定性缺陷的回归用例：
//  1. 凭证领取失败 / 凭证缺失不得把已认领的任务留在 running（重试放回排队、
//     缺失按 failed 写中文原因）；
//  3. 步骤置脏后节流发布真正生效——running 状态的步骤在最小间隔内就能
//     收到进度事件，结束后再收到 done；
//  4. TaskDTO 回显契约声明的 dispatch_message_id / report_message_id；
//
// 另含 DELETE /agent-tasks/{id} 的服务层用例（终态连带删步骤、非终态
// 409、别人的 404）。
package agenttask

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// flakyConsumeStore 在内嵌假仓储上注入 ConsumeApprovedCall 的瞬时故障。
type flakyConsumeStore struct {
	*fakeStore
	fail atomic.Bool
}

func (f *flakyConsumeStore) ConsumeApprovedCall(ctx context.Context, id string) (*PendingConfirm, bool, error) {
	if f.fail.Load() {
		return nil, false, errors.New("db transient")
	}
	return f.fakeStore.ConsumeApprovedCall(ctx, id)
}

// TestCredentialMissingFailsNotRunning 凭证确实没了 / 缺原参数：已认领的
// 任务按 failed 收口并写中文原因，而不是停在 running（缺陷 1b）。
func TestCredentialMissingFailsNotRunning(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	task := claimedTask(t, st, svc, "u1", nil)
	// 已批准凭证但缺原参数（联调里 RETURNING 恒 NULL 的等价形态）
	if err := st.StorePendingConfirm(ctx, task.ID, PendingConfirm{
		ConversationID: idgen.NewID(),
		CallID:         "call_1",
		ToolName:       "custom_http",
		ArgsDigest:     "d1",
		Approved:       true,
		// 故意不带 Args
		RequestedAt: time.Now().UTC(),
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// 消费路径拿到的是认领后新读的行（凭证在认领之后落库）
	task, _ = st.GetByID(ctx, "u1", task.ID)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		t.Fatal("凭证缺失时不应开始运行")
		return RunOutput{}
	}})
	svc.executeAndFinish(ctx, task)

	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusFailed {
		t.Fatalf("凭证缺失应按 failed 收口而不是停在 running: %+v", got)
	}
	if !strings.Contains(strOf(got.ErrorMessage), "批准凭证已失效") {
		t.Fatalf("应写中文原因: %q", strOf(got.ErrorMessage))
	}
	if got.FinishedAt == nil {
		t.Fatal("failed 是终态，应有结束时间")
	}
}

// TestCredentialInfraErrorRequeues 数据库瞬时错误：放回排队并计尝试次数，
// 不停在 running（缺陷 1b 的可重试分支）。
func TestCredentialInfraErrorRequeues(t *testing.T) {
	ctx := ctxOf(t)
	st := newFakeStore()
	base := st
	flaky := &flakyConsumeStore{fakeStore: st}
	svc := NewService(flaky, &fakePublisher{}, unitLimits(), zerolog.Nop())
	flaky.fail.Store(true)

	task := claimedTask(t, base, svc, "u1", nil)
	if err := base.StorePendingConfirm(ctx, task.ID, PendingConfirm{
		ConversationID: idgen.NewID(),
		CallID:         "call_2",
		ToolName:       "custom_http",
		Args:           strP(`{"url":"https://example.com"}`),
		ArgsDigest:     "d2",
		Approved:       true,
		RequestedAt:    time.Now().UTC(),
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// 消费路径拿到的是认领后新读的行（凭证在认领之后落库）
	task, _ = base.GetByID(ctx, "u1", task.ID)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		t.Fatal("可重试故障时不应开始运行")
		return RunOutput{}
	}})
	svc.executeAndFinish(ctx, task)

	got, _ := base.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusQueued {
		t.Fatalf("数据库瞬时错误应放回排队: %+v", got)
	}
	if got.InterruptedCount != 1 {
		t.Fatalf("放回排队应计尝试次数: %d", got.InterruptedCount)
	}
}

// TestRunningStepProgressEvent 缺陷 3：步骤置脏后节流发布生效——running
// 状态的步骤立即出现在进度事件里，结束后轮末再收到 done 的那条；同一节
// 流窗口内的后续变化合并。
func TestRunningStepProgressEvent(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, pr, _, _ := progressFixture(t)
	task := claimedTask(t, st, svc, "u1", nil)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		// 步骤开始（running）：置脏后第一次 flush 立即发布
		in.OnStep(RunStep{Index: 1, Type: StepTypeThink, Title: "分析思考", Status: StepStatusRunning})
		evs := pr.all()
		if len(evs) == 0 {
			t.Fatal("running 步骤应在最小间隔内触发一次进度事件")
		}
		if evs[len(evs)-1].Steps[0].Status != StepStatusRunning {
			t.Fatalf("事件应带 running 状态的步骤: %+v", evs[len(evs)-1].Steps)
		}
		// 同一节流窗口内的第二次变化不发布（合并）
		in.OnStep(RunStep{Index: 1, Type: StepTypeThink, Title: "分析思考", Status: StepStatusDone, DurationMS: 40})
		if len(pr.all()) != len(evs) {
			t.Fatal("最小间隔内的变化应被合并")
		}
		// 轮末（单轮用量到达）强制下发一次，带上 done 的步骤
		in.OnUsage(RunUsage{Round: 1})
		evs = pr.all()
		if len(evs) != len(evs)+0 {
			t.Fatal("unreachable")
		}
		if evs[len(evs)-1].Steps[0].Status != StepStatusDone {
			t.Fatalf("轮末应下发 done 的步骤: %+v", evs[len(evs)-1].Steps)
		}
		return RunOutput{Status: runOutcomeCompleted, FinishReason: "stop", Rounds: 1}
	}})
	svc.executeAndFinish(ctx, task)
}

// TestTaskDTORoundTripsDispatchAndReportIDs 缺陷 4：契约声明的
// dispatch_message_id / report_message_id 在列表与详情的 DTO 里回显。
func TestTaskDTORoundTripsDispatchAndReportIDs(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	agentID := idgen.NewID()
	req := createReq(agentID)
	req.ConversationID = idgen.NewID()
	dto, err := svc.Create(ctx, "u1", req)
	if err != nil {
		t.Fatal(err)
	}
	dm, rm := idgen.NewID(), idgen.NewID()
	stored, _ := st.GetByID(ctx, "u1", dto.ID)
	stored.DispatchMessageID = &dm
	stored.ReportMessageID = &rm
	if err := st.UpdateStored(ctx, stored); err != nil {
		t.Fatal(err)
	}

	list, _, err := svc.List(ctx, "u1", "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if list[0].DispatchMessageID == nil || *list[0].DispatchMessageID != dm {
		t.Fatalf("列表应回显 dispatch_message_id: %+v", list[0].DispatchMessageID)
	}
	if list[0].ReportMessageID == nil || *list[0].ReportMessageID != rm {
		t.Fatalf("列表应回显 report_message_id: %+v", list[0].ReportMessageID)
	}
	detail, err := svc.Get(ctx, "u1", dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.DispatchMessageID == nil || *detail.DispatchMessageID != dm ||
		detail.ReportMessageID == nil || *detail.ReportMessageID != rm {
		t.Fatalf("详情应回显两个消息 ID: %+v %+v", detail.DispatchMessageID, detail.ReportMessageID)
	}
}

// TestDeleteTerminalTaskWithSteps DELETE /agent-tasks/{id}：终态任务连带
// 步骤删除；非终态 409；别人的 404。
func TestDeleteTerminalTaskWithSteps(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)

	// 终态（cancelled）：删除成功且步骤连带消失
	task := claimedTask(t, st, svc, "u1", nil)
	if _, err := st.UpsertStep(ctx, &TaskStep{ID: idgen.NewID(), TaskID: task.ID, Seq: 1,
		Type: StepTypeMessage, Title: "总览", Status: StepStatusDone, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Cancel(ctx, "u1", task.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, "u1", task.ID); err != nil {
		t.Fatalf("终态任务应可删除: %v", err)
	}
	if got, _ := st.GetByID(ctx, "u1", task.ID); got != nil {
		t.Fatal("删除后任务行应消失")
	}
	if n, _ := st.CountSteps(ctx, task.ID); n != 0 {
		t.Fatalf("步骤应连带删除: %d", n)
	}

	// 非终态（running）：409
	task2 := claimedTask(t, st, svc, "u1", nil)
	if _, err := st.UpsertStep(ctx, &TaskStep{ID: idgen.NewID(), TaskID: task2.ID, Seq: 1,
		Type: StepTypeThink, Title: "分析思考", Status: StepStatusRunning, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	err := svc.Delete(ctx, "u1", task2.ID)
	if err == nil || !strings.Contains(errs.From(err).UserMsg, "先取消") {
		t.Fatalf("非终态删除应 409 并提示先取消: %v", err)
	}
	if got, _ := st.GetByID(ctx, "u1", task2.ID); got == nil {
		t.Fatal("非终态任务不得被删除")
	}
	if n, _ := st.CountSteps(ctx, task2.ID); n != 1 {
		t.Fatalf("非终态任务的步骤不得被删除: %d", n)
	}

	// 别人的：404
	if err := svc.Delete(ctx, "u2", task2.ID); errs.HTTPStatus(err) != 404 {
		t.Fatalf("别人的任务删除应 404: %v", err)
	}
}
