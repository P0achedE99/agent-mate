package agenttask

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// worker_test.go：消费链路的单测（假仓储 + 假运行器，不连数据库）。真库上
// 的条件更新、唯一键与并发语义在 integration_test.go 覆盖。

// deliver 把一条任务消息序列化后交给消费者。
func deliver(t *testing.T, svc *Service, taskID, userID, agentID string) error {
	t.Helper()
	body, err := json.Marshal(TaskMessage{TaskID: taskID, UserID: userID, AgentID: agentID})
	if err != nil {
		t.Fatal(err)
	}
	return svc.HandleTaskDelivery(context.Background(), body)
}

// newTask 直建一条 queued 任务（绕过 HTTP 层）。
func newTask(t *testing.T, st *fakeStore, userID, agentID string) *AgentTask {
	t.Helper()
	now := time.Now().UTC()
	a := &AgentTask{
		ID:           idgen.NewID(),
		UserID:       userID,
		AgentID:      agentID,
		Goal:         "帮我整理周报",
		Status:       TaskStatusQueued,
		ReportStatus: ReportStatusSkipped,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := st.Create(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

// TestConsumeSuccess 消费成功路径：认领 → 无头运行 → 写回结果、用量、费用
// 与总览步骤；重复投递不重复执行。
func TestConsumeSuccess(t *testing.T) {
	st := newFakeStore()
	svc, _, runner := svcFixture(st, unitLimits())
	runner.outs = []RunOutput{{
		Content: "周报整理好了",
		Usage:   json.RawMessage(`{"input_tokens":10,"output_tokens":20,"cost":"0.015"}`),
		Status:  runOutcomeCompleted,
	}}
	a := newTask(t, st, "u1", idgen.NewID())
	ctx := context.Background()

	if err := deliver(t, svc, a.ID, "u1", a.AgentID); err != nil {
		t.Fatalf("消费失败: %v", err)
	}
	got, _ := st.GetByID(ctx, "u1", a.ID)
	if got.Status != TaskStatusCompleted || got.Result == nil || *got.Result != "周报整理好了" {
		t.Fatalf("应 completed 且写回结果: %+v", got)
	}
	if got.CostAmount == nil || *got.CostAmount != 2 { // 0.015 元 → 2 分（四舍五入）
		t.Fatalf("费用应折算为 2 分: %v", got.CostAmount)
	}
	var usage map[string]any
	if err := json.Unmarshal(got.Usage, &usage); err != nil {
		t.Fatalf("usage 应是对象: %v (stored=%q len=%d)", err, string(got.Usage), len(got.Usage))
	}
	if usage["input_tokens"] != float64(10) {
		t.Fatalf("usage 应透传: %v", usage)
	}
	if got.FinishedAt == nil {
		t.Fatal("结束时间应有值")
	}
	steps, total, _ := st.ListSteps(ctx, a.ID, 0, 10)
	if total != 1 || steps[0].Seq != overviewSeq || steps[0].Type != StepTypeMessage ||
		steps[0].Status != StepStatusDone {
		t.Fatalf("应有一条完成的总览步骤: %+v (%d)", steps, total)
	}
	if steps[0].OutputSummary == nil || *steps[0].OutputSummary != "周报整理好了" {
		t.Fatalf("总览应带结果摘要: %+v", steps[0].OutputSummary)
	}

	// 重复投递：认领条件更新不命中，运行器不再次调用
	if err := deliver(t, svc, a.ID, "u1", a.AgentID); err != nil {
		t.Fatalf("重复投递应被确认丢弃: %v", err)
	}
	if runner.calls() != 1 {
		t.Fatalf("重复投递不得再次运行: %d", runner.calls())
	}
}

// TestConsumeTimeout 无头运行超时映射任务 timeout。
func TestConsumeTimeout(t *testing.T) {
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	svc.SetRunner(&fakeRunner{outs: []RunOutput{{Status: runOutcomeTimeout, Content: "部分输出"}}})
	a := newTask(t, st, "u1", idgen.NewID())
	if err := deliver(t, svc, a.ID, "u1", a.AgentID); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), "u1", a.ID)
	if got.Status != TaskStatusTimeout || got.ErrorMessage == nil || *got.ErrorMessage != timeoutMessage {
		t.Fatalf("应 timeout 且带原因: %+v", got)
	}
}

// TestConsumeFailed 无头运行失败映射任务 failed；运行器未接线按「服务
// 暂不可用」失败。
func TestConsumeFailed(t *testing.T) {
	st := newFakeStore()
	// 不注入运行器：装配缺失时任务按「服务暂不可用」失败收口
	svc := NewService(st, &fakePublisher{}, unitLimits(), zerolog.Nop())
	a := newTask(t, st, "u1", idgen.NewID())
	if err := deliver(t, svc, a.ID, "u1", a.AgentID); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), "u1", a.ID)
	if got.Status != TaskStatusFailed || got.ErrorMessage == nil || *got.ErrorMessage != runnerMissing {
		t.Fatalf("运行器未接线应失败收口: %+v", got)
	}
}

// TestConsumeSkipsPausedQueued 排队期间被暂停的任务：消费者不认领不执行，
// 任务保持 queued。
func TestConsumeSkipsPausedQueued(t *testing.T) {
	st := newFakeStore()
	svc, _, runner := svcFixture(st, unitLimits())
	runner.outs = []RunOutput{{Status: runOutcomeCompleted, Content: "不该出现"}}
	a := newTask(t, st, "u1", idgen.NewID())
	if _, err := svc.Pause(context.Background(), "u1", a.ID, ActionRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := deliver(t, svc, a.ID, "u1", a.AgentID); err != nil {
		t.Fatal(err)
	}
	if runner.calls() != 0 {
		t.Fatalf("已暂停的任务不得执行: %d", runner.calls())
	}
	got, _ := st.GetByID(context.Background(), "u1", a.ID)
	if got.Status != TaskStatusPaused {
		t.Fatalf("应保持 paused（等恢复补投）: %s", got.Status)
	}
}

// TestConsumeCancelledWriteBackBlocked 取消与执行赛跑：取消先落终态时，
// 执行侧的结果写回被条件挡住，不覆盖 cancelled，也不写总览步骤。
func TestConsumeCancelledWriteBackBlocked(t *testing.T) {
	st := newFakeStore()
	svc, _, runner := svcFixture(st, unitLimits())
	runner.outs = []RunOutput{{Status: runOutcomeCompleted, Content: "迟到的结果"}}
	a := newTask(t, st, "u1", idgen.NewID())
	// 先认领（模拟执行中），再由用户取消，最后消费路径写回
	if ok, err := st.ClaimTask(context.Background(), a.ID, "u1", time.Now().UTC(), 2); err != nil || !ok {
		t.Fatalf("认领失败: %v %v", ok, err)
	}
	if _, err := svc.Cancel(context.Background(), "u1", a.ID); err != nil {
		t.Fatal(err)
	}
	if err := deliver(t, svc, a.ID, "u1", a.AgentID); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), "u1", a.ID)
	if got.Status != TaskStatusCancelled {
		t.Fatalf("取消终态不得被覆盖: %s", got.Status)
	}
	if _, total, _ := st.ListSteps(context.Background(), a.ID, 0, 10); total != 0 {
		t.Fatalf("被取消收口的任务不得写总览步骤: %d", total)
	}
}

// TestConsumeReportStatus 收尾定稿汇报状态：有关联会话一律 pending——
// 会话已删除的由汇报落点解析兜到主对话（与提醒同一做法），不再因会话
// 消失吞掉汇报。
func TestConsumeReportStatus(t *testing.T) {
	convID := idgen.NewID()
	agentID := idgen.NewID()
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	svc.SetConversationLookup(fakeConversations{missing: map[string]bool{convID: true}})
	svc.SetRunner(&fakeRunner{outs: []RunOutput{{Status: runOutcomeCompleted, Content: "结果"}}})
	a := newTask(t, st, "u1", agentID)
	a.ConversationID = &convID
	a.ReportStatus = ReportStatusPending
	if err := st.Create(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	_ = a
	// 直建任务绕过了 Create 的字段（ConversationID），重新取消息投递
	if err := deliver(t, svc, a.ID, "u1", agentID); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), "u1", a.ID)
	if got.ReportStatus != ReportStatusPending {
		t.Fatalf("已删除的会话应保持 pending（汇报兜到主对话）: %s", got.ReportStatus)
	}

	conv2 := idgen.NewID()
	a2 := newTask(t, st, "u1", agentID)
	a2.ConversationID = &conv2
	a2.ReportStatus = ReportStatusPending
	if err := st.Create(context.Background(), a2); err != nil {
		t.Fatal(err)
	}
	if err := deliver(t, svc, a2.ID, "u1", agentID); err != nil {
		t.Fatal(err)
	}
	got2, _ := st.GetByID(context.Background(), "u1", a2.ID)
	if got2.ReportStatus != ReportStatusPending {
		t.Fatalf("会话仍在应保持 pending（终态汇报由汇报网关完成）: %s", got2.ReportStatus)
	}
}

// TestSchedulePass 周期任务：滞留 queued 补投、僵尸回收。
func TestSchedulePass(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	svc, pub, _ := svcFixture(st, unitLimits())

	// 滞留 queued（创建时间早于补投窗口）→ 补投
	stale := newTask(t, st, "u1", idgen.NewID())
	st.mu.Lock()
	st.tasks[stale.ID].CreatedAt = time.Now().UTC().Add(-3 * time.Minute)
	st.mu.Unlock()
	// 僵尸（running 且 started_at 过旧）→ failed「执行中断」
	zombie := newTask(t, st, "u1", idgen.NewID())
	if ok, err := st.ClaimTask(ctx, zombie.ID, "u1", time.Now().UTC(), 2); err != nil || !ok {
		t.Fatalf("认领失败: %v %v", ok, err)
	}
	st.mu.Lock()
	// 用例时限是 30 分钟（unitLimits），回收窗 = 30 分钟 + zombieAfter
	old := time.Now().UTC().Add(-zombieAfter - 30*time.Minute - time.Minute)
	st.tasks[zombie.ID].StartedAt = &old
	st.mu.Unlock()
	// 新鲜 queued → 不补投
	fresh := newTask(t, st, "u1", idgen.NewID())

	if err := svc.RunSchedulePass(ctx); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	if pub.count() < 1 {
		t.Fatal("滞留 queued 应被补投")
	}
	found := false
	for i := range pub.bodies {
		var m TaskMessage
		if json.Unmarshal(pub.bodies[i], &m) == nil && m.TaskID == stale.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("补投的应是滞留任务")
	}
	zgot, _ := st.GetByID(ctx, "u1", zombie.ID)
	if zgot.Status != TaskStatusFailed || zgot.ErrorMessage == nil || *zgot.ErrorMessage != zombieMessage {
		t.Fatalf("僵尸应按「执行中断」失败: %+v", zgot)
	}
	fgot, _ := st.GetByID(ctx, "u1", fresh.ID)
	if fgot.Status != TaskStatusQueued {
		t.Fatalf("新鲜 queued 不得被动: %s", fgot.Status)
	}
}
