// progress_limits_test.go 是第二棒场景的单元测试（假运行器贴真实运行器的
// 事件形状驱动）：运行器每轮发一次「单轮」用量（金额在途为空）、每轮循环
// 顶部调用检查钩子（暂停 / 取消 / 费用上限都在钩子里判定）、tool_limit 只
// 认运行器的上限信号；费用上限按「已对账的累计费用」（台账）判定，用例通
// 过配置台账返回值构造，不再手造金额。
package agenttask

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// fakeProgress 记录 agent_task.progress 事件的假发布器。
type fakeProgress struct {
	mu     sync.Mutex
	events []progressEventData
}

func (f *fakeProgress) Publish(_ context.Context, _, _ string, data any) error {
	ev, _ := data.(progressEventData)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeProgress) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func (f *fakeProgress) all() []progressEventData {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]progressEventData(nil), f.events...)
}

// fakeReports / fakeNotices 是汇报与通知的假网关（记录调用）。
type fakeReports struct {
	mu    sync.Mutex
	calls []ReportInput
	id    string
	fail  bool
}

func (f *fakeReports) DeliverTaskReport(_ context.Context, _ string, convID string, in ReportInput) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return "", context.DeadlineExceeded
	}
	f.calls = append(f.calls, in)
	_ = convID
	return f.id, nil
}

func (f *fakeReports) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeNotices struct {
	mu    sync.Mutex
	types []string
}

func (f *fakeNotices) NotifyTask(_ context.Context, _ string, in NoticeInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.types = append(f.types, in.Type)
	return nil
}

// fakeLedger 是费用台账的假实现：按序列返回「已对账累计费用」（渠道金额
// 事后对账才有，用例按对账后的累计值构造，不再手造在途金额）。
type fakeLedger struct {
	mu    sync.Mutex
	calls int
	vals  []int64 // 每次查询依次返回（越界取最后一个）
}

func (f *fakeLedger) BilledCostCents(_ context.Context, _, _ string) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.vals) == 0 {
		return 0, false, nil
	}
	i := f.calls
	if i >= len(f.vals) {
		i = len(f.vals) - 1
	}
	f.calls++
	return f.vals[i], true, nil
}

// roundShapeRunner 贴真实运行器事件形状的假运行器：每轮顶部调检查钩子 →
// 发思考步骤（running→done）→ 发「单轮」用量（金额恒为空）→ 下一轮；
// 结束原因由脚本给定（tool_limit 只在脚本模拟运行器上限信号时出现）。
type roundShapeRunner struct {
	fn func(in RunInput) RunOutput
}

func (r *roundShapeRunner) RunHeadless(_ context.Context, _ string, in RunInput) (RunOutput, error) {
	return r.fn(in), nil
}

// runRounds 按轮数驱动标准事件形状：每轮检查钩子 → 思考步骤 → 单轮用量
// （金额为空）。返回是否被检查钩子叫停。
func runRounds(in RunInput, rounds int) bool {
	stopped := false
	for i := 1; i <= rounds; i++ {
		if in.OnCheckpoint != nil && in.OnCheckpoint() {
			stopped = true
			break
		}
		in.OnStep(RunStep{Index: i, Type: StepTypeThink, Title: "分析思考", Status: StepStatusRunning})
		in.OnStep(RunStep{Index: i, Type: StepTypeThink, Title: "分析思考", Status: StepStatusDone, DurationMS: 50})
		in.OnUsage(RunUsage{Round: i, InputTokens: 100, OutputTokens: 50}) // 单轮口径、金额为空
	}
	in.OnStep(RunStep{Index: rounds + 1, Type: StepTypeMessage, Title: "汇报结果", Status: StepStatusDone, OutputSummary: "做完了"})
	return stopped
}

// claimedTask 建 + 认领一个任务（可选带约束），返回任务行。
func claimedTask(t *testing.T, st *fakeStore, svc *Service, userID string, cons *ConstraintsInput) *AgentTask {
	t.Helper()
	req := createReq(idgen.NewID())
	req.Constraints = cons
	req.ConversationID = idgen.NewID() // 关联会话：终态汇报与确认卡片落点用
	dto, err := svc.Create(ctxOf(t), userID, req)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.ClaimTask(ctxOf(t), dto.ID, userID, time.Now().UTC(), 2); err != nil || !ok {
		t.Fatalf("认领失败: %v %v", ok, err)
	}
	got, _ := st.GetByID(ctxOf(t), userID, dto.ID)
	return got
}

func ctxOf(t *testing.T) context.Context {
	t.Helper()
	return context.Background()
}

func progressFixture(t *testing.T) (*fakeStore, *Service, *fakeProgress, *fakeReports, *fakeNotices) {
	t.Helper()
	st := newFakeStore()
	svc := NewService(st, &fakePublisher{}, unitLimits(), zerolog.Nop())
	pr := &fakeProgress{}
	svc.SetProgressPublisher(pr)
	return st, svc, pr, &fakeReports{}, &fakeNotices{}
}

// TestStepCallbackPersistsAndEvents 步骤回调落库（按 seq 幂等，后写覆盖
// 先写）；进度事件按轮合并（不在每一步都全量发）。
func TestStepCallbackPersistsAndEvents(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, pr, _, _ := progressFixture(t)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		if runRounds(in, 2) {
			t.Fatal("无人暂停不应叫停")
		}
		return RunOutput{Status: runOutcomeCompleted, Content: "做完了", FinishReason: "stop", Rounds: 2, ElapsedMS: 1500}
	}})
	task := claimedTask(t, st, svc, "u1", nil)
	svc.executeAndFinish(ctx, task)

	steps, total, err := st.ListSteps(ctx, task.ID, 0, 100)
	if err != nil || total != 3 {
		t.Fatalf("应落三条步骤（两轮思考 + 一条消息）: total=%d err=%v", total, err)
	}
	if steps[0].Status != StepStatusDone || steps[0].DurationMs == nil {
		t.Fatalf("思考步骤应被终态覆盖: %+v", steps[0])
	}
	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusCompleted || got.RoundsUsed != 2 {
		t.Fatalf("应 completed 且 rounds_used=2: %+v", got)
	}
	if got.RuntimeMs != 1500 {
		t.Fatalf("运行时长应累计: %d", got.RuntimeMs)
	}
	if pr.count() < 2 {
		t.Fatalf("应至少有 running 与终态两次事件: %d", pr.count())
	}
}

// TestRoundLimitPausesThenResumeRelaxed 运行器上限信号（tool_limit）→
// paused(limit)；恢复放宽后续跑完成；步骤序号按最大 seq 接续；恰好在最后
// 一轮自然收尾的运行不被误判。
func TestRoundLimitPausesThenResumeRelaxed(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	cons := &ConstraintsInput{MaxRounds: intP(2)}
	task := claimedTask(t, st, svc, "u1", cons)
	if err := st.SetResumeConversation(ctx, task.ID, idgen.NewID(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		if in.MaxRounds != 2 {
			t.Fatalf("首轮轮数上限应取任务约束: %d", in.MaxRounds)
		}
		runRounds(in, 2)
		// 运行器上限信号：总结轮后按 length 收口且调用次数超过上限
		return RunOutput{Status: runOutcomeCompleted, FinishReason: "tool_limit", Rounds: 3, ElapsedMS: 1000}
	}})
	svc.executeAndFinish(ctx, task)

	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusPaused || got.PauseReason == nil || *got.PauseReason != PauseReasonLimit {
		t.Fatalf("应暂停且原因 limit: %+v", got)
	}
	if got.RoundsUsed != 3 {
		t.Fatalf("轮数应按运行器口径回填: %d", got.RoundsUsed)
	}

	// 恰好在最后一轮自然收尾：不是上限暂停（tool_limit 只认运行器信号）
	dto2, _ := svc.Create(ctx, "u1", CreateRequest{AgentID: idgen.NewID(), Goal: "最后一轮自然结束", Constraints: cons})
	_, _ = st.ClaimTask(ctx, dto2.ID, "u1", time.Now().UTC(), 2)
	task2, _ := st.GetByID(ctx, "u1", dto2.ID)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		runRounds(in, 2)
		return RunOutput{Status: runOutcomeCompleted, Content: "刚好完成", FinishReason: "stop", Rounds: 2}
	}})
	svc.executeAndFinish(ctx, task2)
	got2, _ := st.GetByID(ctx, "u1", dto2.ID)
	if got2.Status != TaskStatusCompleted {
		t.Fatalf("最后一轮自然收尾应 completed 而不是 paused(limit): %+v", got2)
	}

	// 恢复放宽：约束被覆盖、回到排队；续跑上限按剩余轮数、步骤按最大 seq
	if _, err := svc.Resume(ctx, "u1", task.ID, ActionRequest{MaxRounds: intP(50)}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusQueued || got.Constraints.MaxRounds == nil || *got.Constraints.MaxRounds != 50 {
		t.Fatalf("恢复应放宽约束并回到排队: %+v", got)
	}
	_, _ = st.ClaimTask(ctx, task.ID, "u1", time.Now().UTC(), 2)
	task3, _ := st.GetByID(ctx, "u1", task.ID)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		if in.MaxRounds != 47 { // 50 - 已用 3
			t.Fatalf("续跑上限应扣除已用轮数: %d", in.MaxRounds)
		}
		if in.StepOffset != 3 { // 首轮 3 条步骤（含消息步骤）
			t.Fatalf("步骤偏移应取最大 seq: %d", in.StepOffset)
		}
		runRounds(in, 1)
		return RunOutput{Status: runOutcomeCompleted, Content: "最终完成", FinishReason: "stop", Rounds: 1}
	}})
	svc.executeAndFinish(ctx, task3)
	got, _ = st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusCompleted || got.RoundsUsed != 4 {
		t.Fatalf("放宽后续跑应完成且轮数累计: %+v", got)
	}
}

// TestCostLimitByBilledLedger 费用上限按已对账的累计费用判定：台账查不到
// 金额不暂停；累计金额达到上限时检查钩子在下一轮开始前叫停。
func TestCostLimitByBilledLedger(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	limit := int64(100) // 1 元
	ledger := &fakeLedger{vals: []int64{50, 130}}
	svc.SetUsageLedger(ledger)

	task := claimedTask(t, st, svc, "u1", &ConstraintsInput{CostLimit: &limit})
	if err := st.SetResumeConversation(ctx, task.ID, idgen.NewID(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		// 第一轮后台账累计 50 分未达上限；第二轮前累计 130 分超限 → 钩子叫停
		if !runRounds(in, 3) {
			t.Fatal("已对账累计费用超限后应叫停")
		}
		return RunOutput{Status: runOutcomeStopped, FinishReason: "cancelled", Rounds: 2}
	}})
	svc.executeAndFinish(ctx, task)
	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusPaused || got.PauseReason == nil || *got.PauseReason != PauseReasonLimit {
		t.Fatalf("按已对账费用超限应暂停且原因 limit: %+v", got)
	}

	// 台账查不到金额（尚未对账）：不因费用暂停
	svc.SetUsageLedger(&fakeLedger{})
	task2 := claimedTask(t, st, svc, "u1", &ConstraintsInput{CostLimit: &limit})
	if err := st.SetResumeConversation(ctx, task2.ID, idgen.NewID(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		if runRounds(in, 2) {
			t.Fatal("无对账金额不应叫停")
		}
		return RunOutput{Status: runOutcomeCompleted, FinishReason: "stop", Rounds: 2}
	}})
	svc.executeAndFinish(ctx, task2)
	got2, _ := st.GetByID(ctx, "u1", task2.ID)
	if got2.Status != TaskStatusCompleted {
		t.Fatalf("无对账金额不应暂停: %s", got2.Status)
	}
}

// TestPauseRunningBetweenRounds 运行中暂停在下一轮开始前生效：已完成步骤
// 保留、已产出内容写进结果、恢复从断点续跑；运行时长跨恢复累计。
func TestPauseRunningBetweenRounds(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	task := claimedTask(t, st, svc, "u1", nil)
	if err := st.SetResumeConversation(ctx, task.ID, idgen.NewID(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		// 第 1 轮后用户请求暂停；第 2 轮顶部钩子发现并叫停
		if _, err := svc.Pause(ctx, "u1", task.ID, ActionRequest{}); err != nil {
			t.Fatalf("运行中请求暂停应成功: %v", err)
		}
		if !runRounds(in, 2) {
			t.Fatal("暂停标记置位后应在下一轮开始前叫停")
		}
		return RunOutput{Status: runOutcomeStopped, FinishReason: "cancelled", Rounds: 1, Content: "已完成一半", ElapsedMS: 800}
	}})
	svc.executeAndFinish(ctx, task)
	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusPaused || got.PauseReason == nil || *got.PauseReason != PauseReasonUser {
		t.Fatalf("应轮间收口成 paused(user): %+v", got)
	}
	if strOf(got.Result) != "已完成一半" {
		t.Fatalf("已产出的内容应写进结果: %q", strOf(got.Result))
	}
	if got.RuntimeMs != 800 {
		t.Fatalf("运行时长应累计: %d", got.RuntimeMs)
	}
	if _, err := svc.Resume(ctx, "u1", task.ID, ActionRequest{Guidance: "换个思路"}); err != nil {
		t.Fatal(err)
	}
	_, _ = st.ClaimTask(ctx, task.ID, "u1", time.Now().UTC(), 2)
	task2, _ := st.GetByID(ctx, "u1", task.ID)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		if !strings.Contains(in.Prompt, "继续") || !strings.Contains(in.Prompt, "换个思路") {
			t.Fatalf("续跑 prompt 应是继续指示 + 新 guidance: %q", in.Prompt)
		}
		runRounds(in, 1)
		return RunOutput{Status: runOutcomeCompleted, FinishReason: "stop", Rounds: 1, ElapsedMS: 400}
	}})
	svc.executeAndFinish(ctx, task2)
	got, _ = st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusCompleted || got.RuntimeMs != 1200 {
		t.Fatalf("续跑应完成且时长跨恢复累计: %+v", got)
	}
}

// TestCancelRunningBetweenRounds 取消对运行中的任务在下一轮开始前生效，
// 终态不被迟到写回覆盖。
func TestCancelRunningBetweenRounds(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	task := claimedTask(t, st, svc, "u1", nil)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		if _, err := svc.Cancel(ctx, "u1", task.ID); err != nil {
			t.Fatalf("运行中取消应成功: %v", err)
		}
		if !runRounds(in, 3) {
			t.Fatal("取消后应在下一轮开始前叫停")
		}
		return RunOutput{Status: runOutcomeCompleted, Content: "迟到结果", FinishReason: "stop"}
	}})
	svc.executeAndFinish(ctx, task)
	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusCancelled || strOf(got.Result) != "" {
		t.Fatalf("取消终态不得被迟到写回覆盖: %+v", got)
	}
}

// TestShutdownInterruptRequeuesNotCompletes 服务重启中断：运行器把 ctx 取消
// 按 stopped 收口且不返回错误，任务侧按「中断重排」处理（放回排队 + 统计
// 回填），不得按 completed 收口、不得汇报。
func TestShutdownInterruptRequeuesNotCompletes(t *testing.T) {
	ctx, cancel := context.WithCancel(ctxOf(t))
	st, svc, _, rep, _ := progressFixture(t)
	rep.id = idgen.NewID()
	svc.SetReportGateway(rep)
	task := claimedTask(t, st, svc, "u1", nil)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		runRounds(in, 2)
		// 服务重启：消费 ctx 取消，运行器按 stopped 收口（内容保留）
		cancel()
		return RunOutput{Status: runOutcomeStopped, FinishReason: "cancelled", Rounds: 2, Content: "部分输出", ElapsedMS: 600}
	}})
	svc.executeAndFinish(ctx, task)

	got, _ := st.GetByID(ctxOf(t), "u1", task.ID)
	if got.Status != TaskStatusQueued {
		t.Fatalf("中断应放回排队而不是按 completed 收口: %+v", got)
	}
	if got.InterruptedCount != 1 {
		t.Fatalf("应记一次中断: %d", got.InterruptedCount)
	}
	if got.RoundsUsed != 2 {
		t.Fatalf("中断重排应回填本次运行的轮数: %d", got.RoundsUsed)
	}
	if rep.count() != 0 {
		t.Fatalf("中断的任务不应汇报: %d", rep.count())
	}
}

// TestApprovedCallCredential 一次性放行凭证（P1-A 的服务端执行口径）：批准
// 把待确认项置为凭证（保留原参数）；续跑开始前凭证被原子领取并清除（先领
// 取再执行，至多一次），ExecApproved 按原参数传给运行侧。
func TestApprovedCallCredential(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	headlessConv := idgen.NewID()
	task := claimedTask(t, st, svc, "u1", nil)
	originalArgs := `{"url":"https://example.com/api?token=abc"}`
	digest := "digest-abc"
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		if err := in.OnConfirmRequired(RunConfirm{
			ConversationID: headlessConv,
			CallID:         "call_1",
			ToolName:       "custom_http",
			Summary:        "调用工具 custom_http",
			ArgsDigest:     digest,
			ArgsJSON:       originalArgs,
		}); err != nil {
			t.Fatalf("确认回调不应报错: %v", err)
		}
		return RunOutput{Status: runOutcomeStopped, FinishReason: "cancelled", Rounds: 1,
			PausedForConfirm: &RunConfirm{ConversationID: headlessConv, CallID: "call_1", ToolName: "custom_http", ArgsDigest: digest, ArgsJSON: originalArgs}}
	}})
	svc.executeAndFinish(ctx, task)
	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusPaused || got.PauseReason == nil || *got.PauseReason != PauseReasonConfirm {
		t.Fatalf("应暂停等待确认: %+v", got)
	}

	// 批准：带状态条件的切换赢了才续跑；凭证（含原参数）保留在任务行上
	if err := svc.ResumeAfterConfirm(ctx, "u1", headlessConv, "call_1", true); err != nil {
		t.Fatalf("批准续跑应成功: %v", err)
	}
	got, _ = st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusQueued {
		t.Fatalf("批准后应回排队: %+v", got)
	}
	if !strings.Contains(strOf(got.UserGuidance), "已获用户批准") {
		t.Fatalf("应追加批准指示: %q", strOf(got.UserGuidance))
	}
	var pc PendingConfirm
	if err := json.Unmarshal(got.PendingConfirm, &pc); err != nil || !pc.Approved || pc.ArgsDigest != digest || strOf(pc.Args) != originalArgs {
		t.Fatalf("批准后应保留带原参数的放行凭证: %s", string(got.PendingConfirm))
	}

	// 续跑：凭证在运行开始前被原子领取并清除（先领取再执行），ExecApproved
	// 按原参数传给运行侧；领取过的凭证不会再出现（至多执行一次）
	_, _ = st.ClaimTask(ctx, task.ID, "u1", time.Now().UTC(), 2)
	task2, _ := st.GetByID(ctx, "u1", task.ID)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		if in.ExecApproved == nil || in.ExecApproved.ToolName != "custom_http" || in.ExecApproved.ArgsJSON != originalArgs {
			t.Fatalf("续跑应携带已批准调用的原参数: %+v", in.ExecApproved)
		}
		runRounds(in, 1)
		return RunOutput{Status: runOutcomeCompleted, FinishReason: "stop", Rounds: 1}
	}})
	svc.executeAndFinish(ctx, task2)
	got, _ = st.GetByID(ctx, "u1", task.ID)
	if len(got.PendingConfirm) != 0 {
		t.Fatalf("凭证领取后应清除（至多执行一次）: %s", string(got.PendingConfirm))
	}
}

// TestApprovedCallClaimConflict 凭证领取失败的竞态：批准后凭证被抢先消费
// （或已不存在）时，本次运行不开始、任务保持暂停并记日志——不会在原参数
// 缺失的情况下空跑。
func TestApprovedCallClaimConflict(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	headlessConv := idgen.NewID()
	task := claimedTask(t, st, svc, "u1", nil)
	if err := st.StorePendingConfirm(ctx, task.ID, PendingConfirm{
		ConversationID: headlessConv,
		CallID:         "call_x",
		ToolName:       "mcp_write",
		Args:           strP(`{"path":"a.txt"}`),
		ArgsDigest:     "d2",
		Approved:       true,
		RequestedAt:    time.Now().UTC(),
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.PauseRunningTask(ctx, task.ID, PauseReasonConfirm, time.Now().UTC()); err != nil || !ok {
		t.Fatalf("收口成确认暂停失败: %v %v", ok, err)
	}
	// 抢先领取（模拟另一条恢复路径已消费凭证）
	if _, ok, err := st.ConsumeApprovedCall(ctx, task.ID); err != nil || !ok {
		t.Fatalf("预领取应成功: %v %v", ok, err)
	}
	if _, err := st.ClaimTask(ctx, task.ID, "u1", time.Now().UTC(), 2); err != nil {
		t.Fatal(err)
	}
	cur, _ := st.GetByID(ctx, "u1", task.ID)
	calls := 0
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		calls++
		return RunOutput{Status: runOutcomeCompleted, FinishReason: "stop"}
	}})
	svc.executeAndFinish(ctx, cur)
	if calls != 0 {
		t.Fatal("凭证领取失败后不应开始本次运行")
	}
	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusPaused || *got.PauseReason != PauseReasonConfirm {
		t.Fatalf("任务应保持暂停等确认: %+v", got)
	}
}

// TestConfirmTimeoutSweepsAndMutuallyExclusive 确认超时的周期兜底按拒绝续跑；
// 晚到的批准得到明确的「已超时」错误而不是静默丢弃。
func TestConfirmTimeoutSweepsAndMutuallyExclusive(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	headlessConv := idgen.NewID()
	task := claimedTask(t, st, svc, "u1", nil)
	if err := st.StorePendingConfirm(ctx, task.ID, PendingConfirm{
		ConversationID: headlessConv,
		CallID:         "call_9",
		ToolName:       "mcp_write",
		RequestedAt:    time.Now().UTC().Add(-5*time.Minute - time.Minute),
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.PauseRunningTask(ctx, task.ID, PauseReasonConfirm, time.Now().UTC()); err != nil || !ok {
		t.Fatalf("收口成确认暂停失败: %v %v", ok, err)
	}
	if err := svc.RunSchedulePass(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusQueued || len(got.PendingConfirm) != 0 {
		t.Fatalf("超时应按拒绝续跑: %+v", got)
	}
	if !strings.Contains(strOf(got.UserGuidance), "拒绝") {
		t.Fatalf("应追加拒绝指示: %q", strOf(got.UserGuidance))
	}

	// 互斥：同一 call_id 再走批准 → 找不到待确认项，给明确的「已超时」
	if err := svc.ResumeAfterConfirm(ctx, "u1", headlessConv, "call_9", true); err == nil {
		t.Fatal("超时后的晚到批准应得到明确错误而不是静默成功")
	}
}

// TestDispatchCreatesTaskWithMessageAndConversation 派发创建的任务带
// dispatch_message_id 与 conversation_id，立刻入队。
func TestDispatchCreatesTaskWithMessageAndConversation(t *testing.T) {
	ctx := ctxOf(t)
	st := newFakeStore()
	pub := &fakePublisher{}
	svc := NewService(st, pub, unitLimits(), zerolog.Nop())
	convID, agentID, msgID := idgen.NewID(), idgen.NewID(), idgen.NewID()
	dto, err := svc.CreateDispatched(ctx, "u1", CreateRequest{
		AgentID:        agentID,
		ConversationID: convID,
		Goal:           "对比两个方案",
		Context:        "背景资料",
	}, msgID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(ctx, "u1", dto.ID)
	if got.DispatchMessageID == nil || *got.DispatchMessageID != msgID {
		t.Fatalf("应带派发消息 ID: %+v", got.DispatchMessageID)
	}
	if got.ConversationID == nil || *got.ConversationID != convID {
		t.Fatalf("应带发起会话: %+v", got.ConversationID)
	}
	if pub.count() != 1 {
		t.Fatalf("派发应立即入队: %d", pub.count())
	}
}

// TestReportPendingRedeliveredBySchedule 汇报在收尾路径失败时停在 pending，
// 周期任务按 finished_at 重投并回填 reported（幂等键在对话侧）。
func TestReportPendingRedeliveredBySchedule(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, rep, notices := progressFixture(t)
	rep.id = idgen.NewID()
	svc.SetReportGateway(rep)
	svc.SetNotifier(notices)

	task := claimedTask(t, st, svc, "u1", nil)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		runRounds(in, 1)
		return RunOutput{Status: runOutcomeCompleted, Content: "调研结果", FinishReason: "stop", Rounds: 1}
	}})
	svc.executeAndFinish(ctx, task)
	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.ReportStatus != ReportStatusReported || rep.count() != 1 {
		t.Fatalf("正常路径应汇报一次并回填 reported: %+v", got)
	}

	// 收尾路径失败（网关报错）：状态停在 pending，周期任务重投成功
	rep.fail = true
	task2 := claimedTask(t, st, svc, "u1", nil)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		runRounds(in, 1)
		return RunOutput{Status: runOutcomeCompleted, Content: "再来一次", FinishReason: "stop", Rounds: 1}
	}})
	svc.executeAndFinish(ctx, task2)
	got2, _ := st.GetByID(ctx, "u1", task2.ID)
	if got2.ReportStatus != ReportStatusPending || rep.count() != 1 {
		t.Fatalf("汇报失败应停在 pending: %+v", got2)
	}
	// 把结束时间拨回 4 个预算之前，触发周期重投（门槛不小于首投预算，
	// 且按尝试次数退避：第 1 次重投要求距结束已过 1 个预算）
	got2.FinishedAt = ptrTime(time.Now().UTC().Add(-4 * taskReportBudget))
	if err := st.UpdateStored(ctx, got2); err != nil {
		t.Fatal(err)
	}
	rep.fail = false
	if err := svc.HandleReportSweep(ctx); err != nil {
		t.Fatal(err)
	}
	got2, _ = st.GetByID(ctx, "u1", task2.ID)
	if got2.ReportStatus != ReportStatusReported || rep.count() != 2 {
		t.Fatalf("周期重投应补上汇报: %+v", got2)
	}
}

// TestUserPauseNotOverriddenByConfirm 用户的暂停请求不被确认暂停覆盖：
// 已置暂停标记时遇到敏感操作，不落确认、按用户暂停收口。
func TestUserPauseNotOverriddenByConfirm(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	headlessConv := idgen.NewID()
	task := claimedTask(t, st, svc, "u1", nil)
	svc.SetRunner(&roundShapeRunner{fn: func(in RunInput) RunOutput {
		if _, err := svc.Pause(ctx, "u1", task.ID, ActionRequest{}); err != nil {
			t.Fatal(err)
		}
		// 用户暂停已请求；随后遇到敏感操作：不得覆盖成 paused(confirm)
		if err := in.OnConfirmRequired(RunConfirm{
			ConversationID: headlessConv, CallID: "call_x", ToolName: "mcp_write", ArgsDigest: "d1",
		}); err == nil {
			t.Fatal("用户已请求暂停时确认回调应报错（不落确认）")
		}
		if !runRounds(in, 2) {
			t.Fatal("用户暂停标记应在下一轮开始前叫停")
		}
		return RunOutput{Status: runOutcomeStopped, FinishReason: "cancelled", Rounds: 1}
	}})
	svc.executeAndFinish(ctx, task)
	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusPaused || got.PauseReason == nil || *got.PauseReason != PauseReasonUser || len(got.PendingConfirm) != 0 {
		t.Fatalf("应按用户暂停收口且不落确认: %+v", got)
	}
}

// TestConfirmApproveAndTimeoutSweepMutuallyExclusive 批准与超时兜底并发：
// 两个入口同时触达同一确认，只有一方生效（带状态条件的切换互斥）——
// 指示只追加一条，任务只恢复一次。
func TestConfirmApproveAndTimeoutSweepMutuallyExclusive(t *testing.T) {
	ctx := ctxOf(t)
	st, svc, _, _, _ := progressFixture(t)
	headlessConv := idgen.NewID()
	task := claimedTask(t, st, svc, "u1", nil)
	if err := st.StorePendingConfirm(ctx, task.ID, PendingConfirm{
		ConversationID: headlessConv,
		CallID:         "call_r",
		ToolName:       "mcp_write",
		RequestedAt:    time.Now().UTC().Add(-6 * time.Minute), // 已超时
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.PauseRunningTask(ctx, task.ID, PauseReasonConfirm, time.Now().UTC()); err != nil || !ok {
		t.Fatalf("收口成确认暂停失败: %v %v", ok, err)
	}

	// 并发：批准（确认接口回调）与兜底扫描同时发生
	var wg sync.WaitGroup
	var approveErr, sweepErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		approveErr = svc.ResumeAfterConfirm(ctx, "u1", headlessConv, "call_r", true)
	}()
	go func() {
		defer wg.Done()
		sweepErr = svc.RunSchedulePass(ctx)
	}()
	wg.Wait()
	if sweepErr != nil {
		t.Fatalf("兜底扫描不应失败: %v", sweepErr)
	}
	_ = approveErr // 晚到的一方拿到「已超时」错误或 nil 都合法，互斥由切换保证

	got, _ := st.GetByID(ctx, "u1", task.ID)
	if got.Status != TaskStatusQueued {
		t.Fatalf("两方必有一方恢复任务: %+v", got)
	}
	// 赢的一方的痕迹：批准留下 approved=true 的凭证（服务端按原参数执行），
	// 兜底清空待确认项——两者必居其一，不会既批准又拒绝
	var pc PendingConfirm
	_ = json.Unmarshal(got.PendingConfirm, &pc)
	if len(got.PendingConfirm) != 0 && !pc.Approved {
		t.Fatalf("输的一方不得改写待确认项: %s", string(got.PendingConfirm))
	}
	lines := strings.Count(strOf(got.UserGuidance), "系统提示：")
	if lines != 1 {
		t.Fatalf("互斥应只追加一条指示（批准或拒绝二选一）: %d 条 %q", lines, strOf(got.UserGuidance))
	}
}
