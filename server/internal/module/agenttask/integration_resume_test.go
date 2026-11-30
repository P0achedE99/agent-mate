// integration_resume_test.go 是第二棒语义的真库用例：jsonb 的约束放宽与
// 待确认调用、timestamptz 的确认超时筛选、(task_id, seq) 的步骤 upsert、
// 运行中暂停与上限收口的条件更新——这些 SQL 行为内存假仓储测不到。
// 环境变量 AGENTMATE_TEST_PG_DSN 指向一次性容器（见 integration_test.go
// 的文件头说明），未设置时整组跳过。
package agenttask

import (
	"context"
	"testing"
	"time"
)

// TestRealResumeAndConfirmSemantics 000056 之后的续跑 / 确认 / 上限 SQL 语义。
func TestRealResumeAndConfirmSemantics(t *testing.T) {
	db := setupIntDB(t)
	ctx := context.Background()
	repo := NewRepo(db)
	now := time.Now().UTC()

	convID := "01990000-0000-7000-8000-000000000001"
	task := &AgentTask{
		ID:           "01990000-0000-7000-8000-000000000002",
		UserID:       "01990000-0000-7000-8000-000000000003",
		AgentID:      "01990000-0000-7000-8000-000000000004",
		Goal:         "真库语义用例",
		Status:       TaskStatusQueued,
		ReportStatus: ReportStatusSkipped,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := repo.Create(ctx, task); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.Delete(ctx, task.ID) })

	// 认领 → 保存续跑会话 → 步骤 upsert（同 seq 后写覆盖先写）
	if ok, err := repo.ClaimTask(ctx, task.ID, task.UserID, now, 2); err != nil || !ok {
		t.Fatalf("认领失败: %v %v", ok, err)
	}
	if err := repo.SetResumeConversation(ctx, task.ID, convID, now); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.GetByID(ctx, task.UserID, task.ID)
	if got.ResumeConversationID == nil || *got.ResumeConversationID != convID {
		t.Fatalf("续跑会话应保存: %+v", got.ResumeConversationID)
	}
	step := &TaskStep{ID: "01990000-0000-7000-8000-000000000005", TaskID: task.ID, Seq: 1,
		Type: StepTypeThink, Title: "分析思考", Status: StepStatusRunning, CreatedAt: now}
	if _, err := repo.UpsertStep(ctx, step); err != nil {
		t.Fatal(err)
	}
	step.Status = StepStatusDone
	step.DurationMs = int64PtrOf(120)
	if _, err := repo.UpsertStep(ctx, step); err != nil {
		t.Fatal(err)
	}
	n, _ := repo.CountSteps(ctx, task.ID)
	if n != 1 {
		t.Fatalf("同 seq 应走更新而不是新插，仍应一条步骤: %d", n)
	}
	rows, _, _ := repo.ListSteps(ctx, task.ID, 0, 10)
	if rows[0].Status != StepStatusDone || rows[0].DurationMs == nil || *rows[0].DurationMs != 120 {
		t.Fatalf("后写应覆盖先写: %+v", rows[0])
	}

	// 运行中请求暂停：置标记保持 running；轮间收口成 paused(user)
	if ok, err := repo.RequestPause(ctx, task.UserID, task.ID, PauseReasonUser); err != nil || !ok {
		t.Fatalf("请求暂停应生效: %v %v", ok, err)
	}
	got, _ = repo.GetByID(ctx, task.UserID, task.ID)
	if got.Status != TaskStatusRunning || !got.PauseRequested {
		t.Fatalf("请求暂停保持 running 并置标记: %+v", got)
	}
	if ok, err := repo.PauseRunningTask(ctx, task.ID, PauseReasonUser, now); err != nil || !ok {
		t.Fatalf("轮间收口应成功: %v %v", ok, err)
	}

	// 敏感确认：重新认领并按执行侧真实时序收口成 paused(confirm)，再存
	// 待确认 → 按会话 + call_id 找回 → 超时筛选（timestamptz）
	if ok, err := repo.ResumeTask(ctx, task.UserID, task.ID); err != nil || !ok {
		t.Fatalf("恢复应成功: %v %v", ok, err)
	}
	if ok, err := repo.ClaimTask(ctx, task.ID, task.UserID, now, 2); err != nil || !ok {
		t.Fatalf("认领应成功: %v %v", ok, err)
	}
	if ok, err := repo.PauseRunningTask(ctx, task.ID, PauseReasonConfirm, now); err != nil || !ok {
		t.Fatalf("确认暂停收口应成功: %v %v", ok, err)
	}
	pc := PendingConfirm{ConversationID: convID, CallID: "call_x", ToolName: "custom_http",
		Summary: strPtrOf("调用外部接口"), RequestedAt: now.Add(-2 * time.Minute)}
	if err := repo.StorePendingConfirm(ctx, task.ID, pc, now); err != nil {
		t.Fatal(err)
	}
	found, err := repo.FindByPendingConfirm(ctx, convID, "call_x")
	if err != nil || found == nil || found.ID != task.ID {
		t.Fatalf("应按会话 + call_id 找回任务: %v %+v", err, found)
	}
	if none, _ := repo.FindByPendingConfirm(ctx, convID, "call_y"); none != nil {
		t.Fatal("别的 call_id 不应找回")
	}
	expired, err := repo.ListConfirmExpired(ctx, now.Add(-time.Minute), 10)
	if err != nil || len(expired) != 1 {
		t.Fatalf("超时筛选应命中: %v %d", err, len(expired))
	}
	future, _ := repo.ListConfirmExpired(ctx, now.Add(-confirmWait), 10)
	if len(future) != 0 {
		t.Fatalf("未超时的不应命中: %d", len(future))
	}

	// 上限收口与统计回填：条件 status=running，paused 后 0 行
	if err := repo.ClearPendingConfirm(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	limit := int64(100)
	if ok, err := repo.PauseFinishRunning(ctx, task.ID, PauseReasonLimit, "x", nil, 2, &limit, 0, now); err != nil || ok {
		t.Fatalf("已 paused 的任务不应再被上限收口: %v %v", ok, err)
	}
	if ok, err := repo.ResumeTask(ctx, task.UserID, task.ID); err != nil || !ok {
		t.Fatalf("恢复应成功: %v %v", ok, err)
	}
	if ok, err := repo.ClaimTask(ctx, task.ID, task.UserID, now, 2); err != nil || !ok {
		t.Fatalf("重新认领应成功: %v %v", ok, err)
	}
	if ok, err := repo.PauseFinishRunning(ctx, task.ID, PauseReasonLimit, roundLimitMessage, nil, 2, &limit, 30000, now); err != nil || !ok {
		t.Fatalf("上限收口应成功: %v %v", ok, err)
	}
	got, _ = repo.GetByID(ctx, task.UserID, task.ID)
	if got.Status != TaskStatusPaused || got.PauseReason == nil || *got.PauseReason != PauseReasonLimit {
		t.Fatalf("应 paused(limit): %+v", got)
	}
	if got.CostAmount == nil || *got.CostAmount != 100 || got.RoundsUsed != 2 {
		t.Fatalf("上限收口应回填费用与轮数: %+v", got)
	}
	if err := repo.SettleRunStats(ctx, task.ID, nil, 3, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.GetByID(ctx, task.UserID, task.ID)
	if got.RoundsUsed != 5 {
		t.Fatalf("统计应按增量累计: %d", got.RoundsUsed)
	}

	// 约束放宽：constraints 为 NULL 时只写给出的键；再放宽时合并不覆盖
	if err := repo.RelaxConstraints(ctx, task.ID, intPtrOf(30), nil); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.GetByID(ctx, task.UserID, task.ID)
	if got.Constraints.MaxRounds == nil || *got.Constraints.MaxRounds != 30 || got.Constraints.CostLimit != nil {
		t.Fatalf("NULL 约束应只写给出的键: %+v", got.Constraints)
	}
	other := int64(999)
	if err := repo.RelaxConstraints(ctx, task.ID, intPtrOf(50), &other); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.GetByID(ctx, task.UserID, task.ID)
	if got.Constraints.MaxRounds == nil || *got.Constraints.MaxRounds != 50 || got.Constraints.CostLimit == nil || *got.Constraints.CostLimit != 999 {
		t.Fatalf("放宽应覆盖给出键并保留其余: %+v", got.Constraints)
	}
}

func intPtrOf(i int) *int { return &i }

func int64PtrOf(v int64) *int64 { return &v }

// TestRealConsumeApprovedCallReturnsOldValue 联调缺陷 1 的真库回归：领取
// 已批准凭证必须拿到「更新前」的 pending_confirm（approved=true、含原参
// 数），列被清空，第二次领取拿不到——PG 的 UPDATE ... RETURNING 返回更新
// 后的值（恒 NULL），修复前的写法在这里必败。
func TestRealConsumeApprovedCallReturnsOldValue(t *testing.T) {
	db := setupIntDB(t)
	ctx := context.Background()
	repo := NewRepo(db)
	now := time.Now().UTC()

	task := &AgentTask{
		ID:           "01990000-0000-7000-8000-000000000101",
		UserID:       "01990000-0000-7000-8000-000000000102",
		AgentID:      "01990000-0000-7000-8000-000000000103",
		Goal:         "领取凭证回归",
		Status:       TaskStatusQueued,
		ReportStatus: ReportStatusSkipped,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := repo.Create(ctx, task); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.Delete(ctx, task.ID) })

	pc := PendingConfirm{
		ConversationID: "01990000-0000-7000-8000-000000000104",
		CallID:         "call_smoke_1",
		ToolName:       "custom_http",
		Args:           strPtrOf(`{"url":"https://example.com/api?token=abc"}`),
		ArgsDigest:     "digest-smoke",
		Approved:       true,
		RequestedAt:    now,
	}
	if ok, err := repo.ClaimTask(ctx, task.ID, task.UserID, now, 2); err != nil || !ok {
		t.Fatalf("认领失败: %v %v", ok, err)
	}
	if err := repo.StorePendingConfirm(ctx, task.ID, pc, now); err != nil {
		t.Fatal(err)
	}

	// 第一次领取：拿到更新前的凭证本体（approved + 原参数）
	got, ok, err := repo.ConsumeApprovedCall(ctx, task.ID)
	if err != nil || !ok {
		t.Fatalf("领取应成功并返回更新前的值: ok=%v err=%v", ok, err)
	}
	if !got.Approved || got.CallID != "call_smoke_1" || strOf(got.Args) != strOf(pc.Args) || got.ArgsDigest != "digest-smoke" {
		t.Fatalf("应返回更新前的凭证（approved + 原参数）: %+v", got)
	}

	// 列已清空；第二次领取拿不到
	after, _ := repo.GetByID(ctx, task.UserID, task.ID)
	if len(after.PendingConfirm) != 0 {
		t.Fatalf("领取后 pending_confirm 应被清空: %s", string(after.PendingConfirm))
	}
	if got2, ok2, _ := repo.ConsumeApprovedCall(ctx, task.ID); ok2 || got2 != nil {
		t.Fatalf("第二次领取应拿不到: %v %v", got2, ok2)
	}

	// 未批准的凭证不可领取
	if err := repo.StorePendingConfirm(ctx, task.ID, PendingConfirm{
		ConversationID: "01990000-0000-7000-8000-000000000104",
		CallID:         "call_smoke_2",
		ToolName:       "mcp_write",
		RequestedAt:    now,
	}, now); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := repo.ConsumeApprovedCall(ctx, task.ID); ok {
		t.Fatal("未批准的凭证不可领取")
	}
}
