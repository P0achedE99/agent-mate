package agenttask

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// state_machine_fix_test.go：代码审查修复项的复现用例——
//   - 排队任务暂停直接置 paused、运行中暂停 409（14106）、暂停后取消可用；
//   - 创建请求携带 max_rounds / cost_limit 拒收 422/14107（约束在逐轮回调
//     接入前不生效，不接受假约束）；
//   - 补投按 last_enqueued_at 逐次退避（2 → 5 → 15 分钟封顶），不再每轮
//     全量重发；
//   - 服务重启中断的运行放回 queued 并记一次中断，累计 3 次落 failed；
//   - 路径参数与查询参数不是 UUID 归一 404，不打到数据库。

// cancelRunner 收到已取消的 ctx 时返回错误（模拟服务重启打断运行）。
type cancelRunner struct{ calls int }

func (r *cancelRunner) RunHeadless(ctx context.Context, _ string, _ RunInput) (RunOutput, error) {
	r.calls++
	<-ctx.Done() // 等 ctx 取消（测试在运行中途 cancel）
	return RunOutput{}, ctx.Err()
}

func TestPauseRunningRequestsStop(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	dto, _ := svc.Create(ctx, "u1", createReq(idgen.NewID()))
	if ok, err := st.ClaimTask(ctx, dto.ID, "u1", time.Now().UTC(), 2); err != nil || !ok {
		t.Fatalf("认领失败: %v %v", ok, err)
	}
	// 运行中的任务可以请求暂停：置标记，状态保持 running（消费侧轮间收口）
	got, err := svc.Pause(ctx, "u1", dto.ID, ActionRequest{})
	if err != nil {
		t.Fatalf("运行中的任务应可请求暂停: %v", err)
	}
	if got.Status != TaskStatusRunning || got.PauseReason == nil || *got.PauseReason != PauseReasonUser {
		t.Fatalf("请求暂停只置标记与原因，状态保持 running: %+v", got)
	}
	stored, _ := st.GetByID(ctx, "u1", dto.ID)
	if !stored.PauseRequested {
		t.Fatalf("应置 pause_requested 标记: %+v", stored)
	}
	// 标记置位后消费侧把它收口成 paused(user)
	if ok, err := st.PauseRunningTask(ctx, dto.ID, PauseReasonUser, time.Now().UTC()); err != nil || !ok {
		t.Fatalf("轮间收口应成功: %v %v", ok, err)
	}
	stored, _ = st.GetByID(ctx, "u1", dto.ID)
	if stored.Status != TaskStatusPaused || stored.PauseRequested {
		t.Fatalf("收口后应 paused 且清除标记: %+v", stored)
	}
}

func TestPausePausedConflictAndCancelStillWorks(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	dto, _ := svc.Create(ctx, "u1", createReq(idgen.NewID()))
	if _, err := svc.Pause(ctx, "u1", dto.ID, ActionRequest{}); err != nil {
		t.Fatal(err)
	}
	// 已暂停再暂停：409
	if _, err := svc.Pause(ctx, "u1", dto.ID, ActionRequest{}); CodeOf(err) != 14104 {
		t.Fatalf("重复暂停应 409/14104: %v", err)
	}
	// 暂停中的任务可以取消
	got, err := svc.Cancel(ctx, "u1", dto.ID)
	if err != nil {
		t.Fatalf("暂停任务取消应可用: %v", err)
	}
	if got.Status != TaskStatusCancelled {
		t.Fatalf("应 cancelled: %+v", got)
	}
}

func TestCreateAcceptsRoundAndCostLimits(t *testing.T) {
	ctx := context.Background()
	agentID := idgen.NewID()
	cases := []struct {
		name string
		cons *ConstraintsInput
	}{
		{"max_rounds", &ConstraintsInput{MaxRounds: intP(5)}},
		{"cost_limit", &ConstraintsInput{CostLimit: new(int64)}},
		{"两个都给", &ConstraintsInput{MaxRounds: intP(5), CostLimit: new(int64)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newFakeStore()
			svc, pub, _ := svcFixture(st, unitLimits())
			req := createReq(agentID)
			req.Constraints = tc.cons
			dto, err := svc.Create(ctx, "u1", req)
			if err != nil {
				t.Fatalf("轮数 / 费用上限自第二棒起真实生效，应接受: %v", err)
			}
			got, _ := st.GetByID(ctx, "u1", dto.ID)
			if got.Constraints.MaxRounds == nil && got.Constraints.CostLimit == nil {
				t.Fatalf("约束应落库: %+v", got.Constraints)
			}
			if pub.count() != 1 {
				t.Fatalf("创建应入队: %d", pub.count())
			}
		})
	}
	// time_limit_minutes 保留：照常接受并回显
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	req := createReq(agentID)
	req.Constraints = &ConstraintsInput{TimeLimitMinutes: intP(30)}
	dto, err := svc.Create(ctx, "u1", req)
	if err != nil {
		t.Fatalf("time_limit_minutes 应照常接受: %v", err)
	}
	if dto.Constraints.TimeLimitMinutes == nil || *dto.Constraints.TimeLimitMinutes != 30 {
		t.Fatalf("应回显 time_limit_minutes: %+v", dto.Constraints)
	}
}

func TestMustGetRejectsNonUUID(t *testing.T) {
	svc, _, _ := svcFixture(newFakeStore(), unitLimits())
	if _, err := svc.Get(context.Background(), "u1", "not-a-uuid"); errs.HTTPStatus(err) != 404 {
		t.Fatalf("非 UUID 应 404: %v", err)
	}
}

func TestNextEnqueueSlotBackoff(t *testing.T) {
	created := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		last *time.Time
		want time.Time
	}{
		{"从未入队按创建时间", nil, created.Add(2 * time.Minute)},
		{"首次补投后等 5 分钟", strP2(created.Add(2 * time.Minute)), created.Add(7 * time.Minute)},
		{"第二次补投后等 15 分钟", strP2(created.Add(7 * time.Minute)), created.Add(22 * time.Minute)},
		{"封顶后仍 15 分钟", strP2(created.Add(22 * time.Minute)), created.Add(37 * time.Minute)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextEnqueueSlot(created, tc.last); !got.Equal(tc.want) {
				t.Fatalf("下一槽位应 %s，得到 %s", tc.want, got)
			}
		})
	}
}

func strP2(t time.Time) *time.Time { return &t }

func TestRequeueStaleThrottled(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	svc, pub, _ := svcFixture(st, unitLimits())
	now := time.Now().UTC()

	// t1：从未入队、创建 10 分钟前 → 到退避槽位（+2 分钟），应补投
	t1 := &AgentTask{ID: idgen.NewID(), UserID: "u1", AgentID: idgen.NewID(),
		Goal: "g", Status: TaskStatusQueued, ReportStatus: ReportStatusSkipped,
		CreatedAt: now.Add(-10 * time.Minute), UpdatedAt: now}
	// t2：上次入队 30 秒前 → 还没到 2 分钟，不应补投
	t2 := &AgentTask{ID: idgen.NewID(), UserID: "u1", AgentID: idgen.NewID(),
		Goal: "g", Status: TaskStatusQueued, ReportStatus: ReportStatusSkipped,
		CreatedAt: now.Add(-time.Hour), LastEnqueuedAt: strP2(now.Add(-30 * time.Second)), UpdatedAt: now}
	// t3：9 分钟前创建、6 分钟前补投过（第一次退避 2 分钟已用掉）→ 下一槽
	// 在 2 分钟前，已到期，应补投
	t3 := &AgentTask{ID: idgen.NewID(), UserID: "u1", AgentID: idgen.NewID(),
		Goal: "g", Status: TaskStatusQueued, ReportStatus: ReportStatusSkipped,
		CreatedAt: now.Add(-9 * time.Minute), LastEnqueuedAt: strP2(now.Add(-6 * time.Minute)), UpdatedAt: now}
	for _, tc := range []*AgentTask{t1, t2, t3} {
		if err := st.Create(ctx, tc); err != nil {
			t.Fatal(err)
		}
	}
	svc.setNow(func() time.Time { return now })
	if err := svc.RunSchedulePass(ctx); err != nil {
		t.Fatal(err)
	}
	if pub.count() != 2 {
		t.Fatalf("应只补投 t1 与 t3（共 2 条），实发 %d", pub.count())
	}
	// 补投成功后 last_enqueued_at 已刷新
	fresh, _ := st.GetByID(ctx, "u1", t1.ID)
	if fresh.LastEnqueuedAt == nil {
		t.Fatalf("补投后应记录 last_enqueued_at")
	}
}

// blockingRunner 阻塞到 ctx 取消（模拟停机打断运行）。
type blockingRunner struct{ calls int }

func (r *blockingRunner) RunHeadless(ctx context.Context, _ string, _ RunInput) (RunOutput, error) {
	r.calls++
	<-ctx.Done()
	return RunOutput{}, ctx.Err()
}

func TestConsumeInterruptedRequeues(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	st := newFakeStore()
	svc, pub, _ := svcFixture(st, unitLimits())
	runner := &blockingRunner{}
	svc.SetRunner(runner)
	a := newTask(t, st, "u1", idgen.NewID())
	body, _ := json.Marshal(TaskMessage{TaskID: a.ID, UserID: "u1", AgentID: a.AgentID})
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel() // 模拟服务重启：消费 ctx 被取消
	}()
	if err := svc.HandleTaskDelivery(ctx, body); err != nil {
		t.Fatalf("中断收口不得向框架报错: %v", err)
	}
	got, _ := st.GetByID(context.Background(), "u1", a.ID)
	if got.Status != TaskStatusQueued || got.InterruptedCount != 1 {
		t.Fatalf("中断后应放回 queued 并记一次中断: %+v", got)
	}
	if pub.count() != 1 { // 任务是直建的（不经 svc.Create），这里只有中断补投一条
		t.Fatalf("中断后应补投一条消息，实发 %d", pub.count())
	}
}

func TestConsumeInterruptedThreeTimesFails(t *testing.T) {
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	svc.SetRunner(&cancelRunner{})
	a := newTask(t, st, "u1", idgen.NewID())
	body, _ := json.Marshal(TaskMessage{TaskID: a.ID, UserID: "u1", AgentID: a.AgentID})
	for i := 0; i < 3; i++ {
		runCtx, runCancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(20 * time.Millisecond)
			runCancel()
		}()
		_ = svc.HandleTaskDelivery(runCtx, body)
	}
	got, _ := st.GetByID(context.Background(), "u1", a.ID)
	if got.Status != TaskStatusFailed || got.InterruptedCount != 3 {
		t.Fatalf("累计 3 次中断应落 failed: %+v", got)
	}
	if got.ErrorMessage == nil || *got.ErrorMessage != interruptMessage {
		t.Fatalf("失败原因应是中文说明: %v", got.ErrorMessage)
	}
}

// TestConsumeTimeoutNotInterrupted 真超时（任务时限截断）不算中断：运行器
// 返回 timeout 状态、父 ctx 完好，任务落 timeout 而不是放回排队。
func TestConsumeTimeoutNotInterrupted(t *testing.T) {
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	svc.SetRunner(&fakeRunner{outs: []RunOutput{{Status: runOutcomeTimeout, Content: "部分输出"}}})
	a := newTask(t, st, "u1", idgen.NewID())
	if err := deliver(t, svc, a.ID, "u1", a.AgentID); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), "u1", a.ID)
	if got.Status != TaskStatusTimeout || got.InterruptedCount != 0 {
		t.Fatalf("时限截断应落 timeout 且不计中断: %+v", got)
	}
}

// TestMustGetAndConstraintUnit 杂项：uuid 判定与限流外的小工具。
func TestValidUUIDShape(t *testing.T) {
	if !validUUID(idgen.NewID()) {
		t.Fatal("uuid v7 应判合法")
	}
	if validUUID("") || validUUID("abc") {
		t.Fatal("空串与任意串应判非法")
	}
}

// 编译期引用守卫：保持对 errs 包的使用不被误删（错误码断言在上面）。
var _ = errors.New
var _ = zerolog.Nop

// TestHandlerRejectsNonUUIDID 形状非法的路径参数与查询参数直接 404，
// 不打到数据库（uuid 列类型错误会变成 500）。
func TestHandlerRejectsNonUUIDID(t *testing.T) {
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	r := newTestRouter(t, svc, "u1")
	cases := []struct{ method, path string }{
		{"GET", "/api/v1/agent-tasks/not-a-uuid"},
		{"POST", "/api/v1/agent-tasks/not-a-uuid/pause"},
		{"POST", "/api/v1/agent-tasks/not-a-uuid/resume"},
		{"POST", "/api/v1/agent-tasks/not-a-uuid/cancel"},
		{"GET", "/api/v1/agent-tasks/not-a-uuid/steps"},
		{"GET", "/api/v1/agent-tasks?conversation_id=oops"},
	}
	for _, tc := range cases {
		code, _ := doJSON(t, r, tc.method, tc.path, nil)
		if code != 404 {
			t.Fatalf("%s %s 应 404，得到 %d", tc.method, tc.path, code)
		}
	}
}
