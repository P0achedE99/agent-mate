package agenttask

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// service_test.go：纯函数与服务逻辑的单测（假仓储，不连数据库）。SQL 层的
// 条件更新、唯一键与并发语义在 integration_test.go 的真库用例覆盖。

// ---- 假仓储：按接口语义用内存结构复刻条件更新 ----

// fakeStore 是 store 的内存实现：条件更新语义在 Go 里复刻，供服务与
// Worker 单测使用；真库语义由集成测试补齐。
type fakeStore struct {
	mu     sync.Mutex
	tasks  map[string]*AgentTask
	steps  map[string][]*TaskStep
	pub    *fakePublisher
	claims []string // ClaimTask 成功的顺序记录（重复投递断言用）
}

func newFakeStore() *fakeStore {
	return &fakeStore{tasks: map[string]*AgentTask{}, steps: map[string][]*TaskStep{}}
}

func (f *fakeStore) Create(_ context.Context, t *AgentTask) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t.ID == "" {
		t.ID = idgen.NewID()
	}
	cp := *t
	f.tasks[t.ID] = &cp
	return nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*AgentTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.UserID != userID {
		return nil, nil
	}
	cp := *t
	return &cp, nil
}

func (f *fakeStore) List(_ context.Context, userID, status, conversationID string, offset, limit int) ([]AgentTask, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []AgentTask
	for _, t := range f.tasks {
		if t.UserID != userID {
			continue
		}
		if status != "" && t.Status != status {
			continue
		}
		if conversationID != "" && (t.ConversationID == nil || *t.ConversationID != conversationID) {
			continue
		}
		all = append(all, *t)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].CreatedAt.After(all[j].CreatedAt) })
	total := int64(len(all))
	if offset > len(all) {
		offset = len(all)
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], total, nil
}

func (f *fakeStore) Delete(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.tasks[id]; !ok {
		return false, nil
	}
	delete(f.tasks, id)
	return true, nil
}

func (f *fakeStore) CountActiveByUser(_ context.Context, userID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, t := range f.tasks {
		if t.UserID == userID && (t.Status == TaskStatusQueued || t.Status == TaskStatusRunning) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) CountCreatedSince(_ context.Context, userID string, since time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, t := range f.tasks {
		if t.UserID == userID && !t.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ListSteps(_ context.Context, taskID string, offset, limit int) ([]TaskStep, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := append([]*TaskStep(nil), f.steps[taskID]...)
	sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	total := int64(len(all))
	if offset > len(all) {
		offset = len(all)
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	out := make([]TaskStep, 0, end-offset)
	for _, s := range all[offset:end] {
		out = append(out, *s)
	}
	return out, total, nil
}

func (f *fakeStore) InsertStep(_ context.Context, s *TaskStep) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ex := range f.steps[s.TaskID] {
		if ex.Seq == s.Seq {
			return false, nil
		}
	}
	cp := *s
	f.steps[s.TaskID] = append(f.steps[s.TaskID], &cp)
	return true, nil
}

func (f *fakeStore) ClaimTask(_ context.Context, id, userID string, startedAt time.Time, maxRunning int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.UserID != userID || t.Status != TaskStatusQueued {
		return false, nil
	}
	var running int
	for _, o := range f.tasks {
		if o.UserID == userID && o.Status == TaskStatusRunning {
			running++
		}
	}
	if running >= maxRunning {
		return false, nil
	}
	t.Status = TaskStatusRunning
	t.StartedAt = &startedAt
	f.claims = append(f.claims, id)
	return true, nil
}

func (f *fakeStore) FinishTask(_ context.Context, id string, t *AgentTask) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	stored, ok := f.tasks[id]
	if !ok || stored.Status != TaskStatusRunning {
		return false, nil
	}
	stored.Status = t.Status
	stored.Result = t.Result
	stored.ErrorMessage = t.ErrorMessage
	if len(t.Usage) > 0 {
		stored.Usage = t.Usage
	}
	if t.CostAmount != nil {
		if stored.CostAmount == nil {
			c := *t.CostAmount
			stored.CostAmount = &c
		} else {
			c := *stored.CostAmount + *t.CostAmount
			stored.CostAmount = &c
		}
	}
	stored.ReportStatus = t.ReportStatus
	stored.FinishedAt = t.FinishedAt
	stored.RoundsUsed += t.RoundsUsed
	stored.RuntimeMs += t.RuntimeMs
	return true, nil
}

func (f *fakeStore) PauseQueuedTask(_ context.Context, userID, id, reason string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.UserID != userID || t.Status != TaskStatusQueued {
		return false, nil
	}
	r := reason
	t.PauseReason = &r
	t.Status = TaskStatusPaused
	return true, nil
}

func (f *fakeStore) MarkEnqueued(_ context.Context, id string, enqueuedAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return nil
	}
	t.LastEnqueuedAt = &enqueuedAt
	return nil
}

func (f *fakeStore) RequeueInterrupted(_ context.Context, id, failMessage string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.Status != TaskStatusRunning {
		return false, nil
	}
	t.InterruptedCount++
	if t.InterruptedCount >= interruptFailAfter {
		t.Status = TaskStatusFailed
		msg := failMessage
		t.ErrorMessage = &msg
		t.FinishedAt = &now
		return false, nil
	}
	t.Status = TaskStatusQueued
	t.StartedAt = nil
	return true, nil
}

func (f *fakeStore) AppendGuidance(_ context.Context, userID, id, line string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.UserID != userID {
		return nil
	}
	if t.UserGuidance == nil || *t.UserGuidance == "" {
		t.UserGuidance = &line
		return nil
	}
	merged := *t.UserGuidance + guidanceSep + line
	t.UserGuidance = &merged
	return nil
}

func (f *fakeStore) ResumeTask(_ context.Context, userID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.UserID != userID || t.Status != TaskStatusPaused {
		return false, nil
	}
	t.Status = TaskStatusQueued
	t.PauseReason = nil
	return true, nil
}

func (f *fakeStore) CancelTask(_ context.Context, userID, id, message string, finishedAt time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.UserID != userID {
		return false, nil
	}
	if t.Status != TaskStatusQueued && t.Status != TaskStatusRunning && t.Status != TaskStatusPaused {
		return false, nil
	}
	t.Status = TaskStatusCancelled
	t.ErrorMessage = &message
	t.FinishedAt = &finishedAt
	return true, nil
}

func (f *fakeStore) ListRequeueCandidates(_ context.Context, olderThan time.Time, limit int) ([]AgentTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []AgentTask
	for _, t := range f.tasks {
		last := t.CreatedAt
		if t.LastEnqueuedAt != nil {
			last = *t.LastEnqueuedAt
		}
		if t.Status == TaskStatusQueued && last.Before(olderThan) {
			out = append(out, *t)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeStore) ListRunningOlderThan(_ context.Context, olderThan time.Time, limit int) ([]AgentTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []AgentTask
	for _, t := range f.tasks {
		if t.Status == TaskStatusRunning && t.StartedAt != nil && t.StartedAt.Before(olderThan) {
			out = append(out, *t)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeStore) ReapTask(_ context.Context, id, message string, finishedAt time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.Status != TaskStatusRunning {
		return false, nil
	}
	t.Status = TaskStatusFailed
	t.ErrorMessage = &message
	t.FinishedAt = &finishedAt
	return true, nil
}

// ---- 假协作依赖 ----

// fakePublisher 记录发布（与 automation 的同名假件同构）。
type fakePublisher struct {
	mu     sync.Mutex
	queues []string
	bodies [][]byte
	fail   bool
}

func (p *fakePublisher) Publish(_ context.Context, queue string, body []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return errors.New("队列不可用")
	}
	p.queues = append(p.queues, queue)
	cp := make([]byte, len(body))
	copy(cp, body)
	p.bodies = append(p.bodies, cp)
	return nil
}

func (p *fakePublisher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.bodies)
}

// fakeValidator 可配置资格结论的派发资格校验。
type fakeValidator struct{ err error }

func (v fakeValidator) ValidateSubagent(_ context.Context, _, _ string) error { return v.err }

// fakeConversations 可配置会话存在性的查询。
type fakeConversations struct{ missing map[string]bool }

func (c fakeConversations) ConversationExists(_ context.Context, _, conversationID string) (bool, error) {
	return !c.missing[conversationID], nil
}

// fakeRunner 记录入参、返回可配置结果的运行器。
type fakeRunner struct {
	mu   sync.Mutex
	outs []RunOutput
	err  error
	ins  []RunInput
}

func (r *fakeRunner) RunHeadless(_ context.Context, _ string, in RunInput) (RunOutput, error) {
	r.mu.Lock()
	r.ins = append(r.ins, in)
	out := RunOutput{Content: "输出"}
	if len(r.outs) > 0 {
		out = r.outs[0]
	}
	r.mu.Unlock()
	return out, r.err
}

func (r *fakeRunner) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ins)
}

// ---- 构造辅助 ----

// svcFixture 组装一套带假件的服务（时钟可注入）。
func svcFixture(st *fakeStore, limits Limits) (*Service, *fakePublisher, *fakeRunner) {
	pub := &fakePublisher{}
	svc := NewService(st, pub, limits, zerolog.Nop())
	runner := &fakeRunner{}
	svc.SetRunner(runner)
	return svc, pub, runner
}

func unitLimits() Limits {
	return Limits{DefaultMaxRounds: 20, DefaultTimeLimitMinutes: 30,
		UserActiveLimit: 3, WorkerRunningLimit: 2, DailyCreateLimit: 100}
}

func strP(s string) *string { return &s }

func intP(i int) *int { return &i }

func createReq(agentID string) CreateRequest {
	return CreateRequest{AgentID: agentID, Goal: "帮我整理周报"}
}

// ---- 服务逻辑用例 ----

// TestCreateValidation 创建路径的校验与业务码：goal 长度、资格、限额、
// 入队失败回滚、汇报状态定稿。
func TestCreateValidation(t *testing.T) {
	agentID := idgen.NewID()

	t.Run("goal 超长 422/14100", func(t *testing.T) {
		st := newFakeStore()
		svc, _, _ := svcFixture(st, unitLimits())
		req := createReq(agentID)
		req.Goal = strings.Repeat("标", goalMaxRunes+1)
		_, err := svc.Create(context.Background(), "u1", req)
		if errs.HTTPStatus(err) != 422 || CodeOf(err) != 14100 {
			t.Fatalf("应 422/14100: %v", err)
		}
	})

	t.Run("资格不足 422/14101", func(t *testing.T) {
		st := newFakeStore()
		svc, _, _ := svcFixture(st, unitLimits())
		svc.SetSubagentValidator(fakeValidator{err: errs.ErrNotFound.WithDetail("智能体不存在")})
		_, err := svc.Create(context.Background(), "u1", createReq(agentID))
		if errs.HTTPStatus(err) != 422 || CodeOf(err) != 14101 {
			t.Fatalf("应 422/14101: %v", err)
		}
	})

	t.Run("并发上限 429/14102", func(t *testing.T) {
		st := newFakeStore()
		lim := unitLimits()
		lim.UserActiveLimit = 1
		svc, _, _ := svcFixture(st, lim)
		if _, err := svc.Create(context.Background(), "u1", createReq(agentID)); err != nil {
			t.Fatalf("首个任务应成功: %v", err)
		}
		_, err := svc.Create(context.Background(), "u1", createReq(agentID))
		if errs.HTTPStatus(err) != 429 || CodeOf(err) != 14102 {
			t.Fatalf("应 429/14102: %v", err)
		}
	})

	t.Run("每日上限 429/14105", func(t *testing.T) {
		st := newFakeStore()
		lim := unitLimits()
		lim.DailyCreateLimit = 2
		svc, _, _ := svcFixture(st, lim)
		for i := 0; i < 2; i++ {
			// 先建再终态化，避免并发上限先挡（每日上限只看创建数）
			dto, err := svc.Create(context.Background(), "u1", createReq(agentID))
			if err != nil {
				t.Fatalf("第 %d 个任务应成功: %v", i+1, err)
			}
			if _, err := st.CancelTask(context.Background(), "u1", dto.ID, "", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}
		_, err := svc.Create(context.Background(), "u1", createReq(agentID))
		if errs.HTTPStatus(err) != 429 || CodeOf(err) != 14105 {
			t.Fatalf("应 429/14105: %v", err)
		}
	})

	t.Run("入队失败回滚", func(t *testing.T) {
		st := newFakeStore()
		pub := &fakePublisher{fail: true}
		svc := NewService(st, pub, unitLimits(), zerolog.Nop())
		_, err := svc.Create(context.Background(), "u1", createReq(agentID))
		if errs.HTTPStatus(err) != 503 {
			t.Fatalf("应 503: %v", err)
		}
		if n, _ := st.CountActiveByUser(context.Background(), "u1"); n != 0 {
			t.Fatalf("入队失败应回滚任务，剩余 %d", n)
		}
	})

	t.Run("无会话 skipped 有会话 pending", func(t *testing.T) {
		st := newFakeStore()
		svc, _, _ := svcFixture(st, unitLimits())
		dto, err := svc.Create(context.Background(), "u1", createReq(agentID))
		if err != nil {
			t.Fatal(err)
		}
		if dto.ReportStatus != ReportStatusSkipped {
			t.Fatalf("无会话应 skipped: %s", dto.ReportStatus)
		}
		req := createReq(agentID)
		req.ConversationID = idgen.NewID()
		svc.SetConversationLookup(fakeConversations{})
		dto, err = svc.Create(context.Background(), "u1", req)
		if err != nil {
			t.Fatal(err)
		}
		if dto.ReportStatus != ReportStatusPending {
			t.Fatalf("有会话应 pending: %s", dto.ReportStatus)
		}
	})
}

// TestPauseResumeCancel 状态机：排队任务暂停直接置 paused、运行中暂停
// 409、恢复放回排队并补投、取消终态与 409。
func TestPauseResumeCancel(t *testing.T) {
	ctx := context.Background()
	agentID := idgen.NewID()

	t.Run("暂停排队任务直接置 paused", func(t *testing.T) {
		st := newFakeStore()
		svc, _, _ := svcFixture(st, unitLimits())
		dto, _ := svc.Create(ctx, "u1", createReq(agentID))
		got, err := svc.Pause(ctx, "u1", dto.ID, ActionRequest{Guidance: "先别跑了"})
		if err != nil {
			t.Fatalf("暂停应成功: %v", err)
		}
		if got.Status != TaskStatusPaused || got.PauseReason == nil || *got.PauseReason != PauseReasonUser {
			t.Fatalf("应置为 paused 并带 user 标记: %+v", got)
		}
		if got.Guidance == nil || *got.Guidance != "先别跑了" {
			t.Fatalf("guidance 应已追加: %+v", got.Guidance)
		}
	})

	t.Run("终态任务暂停 409/14104", func(t *testing.T) {
		st := newFakeStore()
		svc, _, _ := svcFixture(st, unitLimits())
		dto, _ := svc.Create(ctx, "u1", createReq(agentID))
		if _, err := svc.Cancel(ctx, "u1", dto.ID); err != nil {
			t.Fatal(err)
		}
		_, err := svc.Pause(ctx, "u1", dto.ID, ActionRequest{})
		if errs.HTTPStatus(err) != 409 || CodeOf(err) != 14104 {
			t.Fatalf("应 409/14104: %v", err)
		}
	})

	t.Run("恢复放回 queued 并补投消息", func(t *testing.T) {
		st := newFakeStore()
		svc, pub, _ := svcFixture(st, unitLimits())
		dto, _ := svc.Create(ctx, "u1", createReq(agentID))
		if _, err := svc.Pause(ctx, "u1", dto.ID, ActionRequest{}); err != nil {
			t.Fatal(err)
		}
		got, err := svc.Resume(ctx, "u1", dto.ID, ActionRequest{Guidance: "换个思路"})
		if err != nil {
			t.Fatalf("恢复应成功: %v", err)
		}
		if got.Status != TaskStatusQueued || got.PauseReason != nil {
			t.Fatalf("恢复后应 queued 且无标记: %+v", got)
		}
		if pub.count() != 2 { // 创建一条 + 恢复补投一条
			t.Fatalf("应补投一条消息，实发 %d", pub.count())
		}
		if got.Guidance == nil || !strings.Contains(*got.Guidance, "换个思路") {
			t.Fatalf("恢复的 guidance 应追加: %+v", got.Guidance)
		}
	})

	t.Run("恢复非 paused 409", func(t *testing.T) {
		st := newFakeStore()
		svc, _, _ := svcFixture(st, unitLimits())
		dto, _ := svc.Create(ctx, "u1", createReq(agentID))
		if _, err := svc.Resume(ctx, "u1", dto.ID, ActionRequest{}); CodeOf(err) != 14104 {
			t.Fatalf("排队任务恢复应 409/14104: %v", err)
		}
	})

	t.Run("取消运行中任务为终态", func(t *testing.T) {
		st := newFakeStore()
		svc, _, _ := svcFixture(st, unitLimits())
		dto, _ := svc.Create(ctx, "u1", createReq(agentID))
		now := time.Now().UTC()
		if _, err := st.ClaimTask(ctx, dto.ID, "u1", now, 2); err != nil {
			t.Fatal(err)
		}
		got, err := svc.Cancel(ctx, "u1", dto.ID)
		if err != nil {
			t.Fatalf("取消应成功: %v", err)
		}
		if got.Status != TaskStatusCancelled || got.FinishedAt == nil {
			t.Fatalf("应 cancelled 且带结束时间: %+v", got)
		}
		// 再取消 409
		if _, err := svc.Cancel(ctx, "u1", dto.ID); CodeOf(err) != 14104 {
			t.Fatalf("重复取消应 409/14104: %v", err)
		}
	})

	t.Run("别人的任务查不到", func(t *testing.T) {
		st := newFakeStore()
		svc, _, _ := svcFixture(st, unitLimits())
		dto, _ := svc.Create(ctx, "u1", createReq(agentID))
		if _, err := svc.Get(ctx, "u2", dto.ID); errs.HTTPStatus(err) != 404 {
			t.Fatalf("别人的任务应 404: %v", err)
		}
	})
}

// ---- 纯函数用例 ----

func TestCostToCents(t *testing.T) {
	cases := []struct {
		in    string
		want  int64
		valid bool
	}{
		{"0", 0, true},
		{"1", 100, true},
		{"0.1", 10, true},
		{"0.12", 12, true},
		{"0.125", 13, true}, // 第三位四舍五入
		{"0.124", 12, true}, // 第三位舍去
		{"12.345", 1235, true},
		{"0.001", 0, true},
		{" 2.50 ", 250, true},
		{"abc", 0, false},
		{"", 0, false},
		{"1.2.3", 0, false},
		{".5", 0, false},
	}
	for _, c := range cases {
		got, ok := CostToCents(c.in)
		if ok != c.valid || (ok && got != c.want) {
			t.Fatalf("CostToCents(%q) = (%d,%v), want (%d,%v)", c.in, got, ok, c.want, c.valid)
		}
	}
}

func TestHeadlessTitle(t *testing.T) {
	if got := headlessTitle("整理周报并归档"); got != "子任务 · 整理周报并归档" {
		t.Fatalf("短目标标题不对: %s", got)
	}
	long := strings.Repeat("长", titleGoalPrefixRunes+5)
	got := headlessTitle(long)
	if !strings.HasPrefix(got, "子任务 · ") || len([]rune(got)) != len([]rune("子任务 · "))+titleGoalPrefixRunes {
		t.Fatalf("长目标应截到 %d 字: %s (len=%d)", titleGoalPrefixRunes, got, len([]rune(got)))
	}
}

func TestBuildRunPrompt(t *testing.T) {
	got := buildRunPrompt("整理周报", strP("上周的会议纪要"), strP("只看周一的\n语气正式一点"), false)
	for _, want := range []string{"整理周报", "【背景】", "上周的会议纪要", "【用户指示】", "只看周一的", "语气正式一点"} {
		if !strings.Contains(got, want) {
			t.Fatalf("提示词缺 %q: %s", want, got)
		}
	}
	only := buildRunPrompt("只有目标", nil, nil, false)
	if strings.Contains(only, "【背景】") || strings.Contains(only, "【用户指示】") {
		t.Fatalf("无背景与指示不应出现分段: %s", only)
	}
}

func TestClassifyOutcome(t *testing.T) {
	if s, _, msg := classifyOutcome(RunOutput{Status: runOutcomeCompleted, Content: "done"}); s != TaskStatusCompleted || msg != "" {
		t.Fatalf("completed 映射不对: %s %s", s, msg)
	}
	if s, _, _ := classifyOutcome(RunOutput{Status: runOutcomeStopped}); s != TaskStatusCompleted {
		t.Fatalf("stopped 应按 completed 收口: %s", s)
	}
	s, _, msg := classifyOutcome(RunOutput{Status: runOutcomeTimeout})
	if s != TaskStatusTimeout || msg != timeoutMessage {
		t.Fatalf("timeout 映射不对: %s %s", s, msg)
	}
	s, _, msg = classifyOutcome(RunOutput{Status: "failed"})
	if s != TaskStatusFailed || msg == "" {
		t.Fatalf("failed 映射不对: %s %q", s, msg)
	}
}

func TestUsageAndCost(t *testing.T) {
	raw := json.RawMessage(`{"input_tokens":3,"output_tokens":5,"cost":"0.125"}`)
	usage, cost := usageAndCost(raw)
	if usage == nil || cost == nil || *cost != 13 {
		t.Fatalf("用量与费用应折算: %s %v", usage, cost)
	}
	if u, c := usageAndCost(nil); u != nil || c != nil {
		t.Fatalf("空用量应全空: %v %v", u, c)
	}
	raw2 := json.RawMessage(`{"input_tokens":1,"output_tokens":2,"cost":null}`)
	if _, c := usageAndCost(raw2); c != nil {
		t.Fatalf("cost null 应留空: %v", c)
	}
}

func TestValidStatus(t *testing.T) {
	for _, s := range []string{TaskStatusQueued, TaskStatusRunning, TaskStatusPaused, TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, TaskStatusTimeout} {
		if !validStatus(s) {
			t.Fatalf("%s 应合法", s)
		}
	}
	if validStatus("pending") {
		t.Fatal("pending 不在状态机里")
	}
}

func TestTruncateUTF8(t *testing.T) {
	s := strings.Repeat("字", 100)
	if got := truncateUTF8(s, 8); len(got) > 8 {
		t.Fatalf("应截到 8 字节内: %d", len(got))
	}
	if got := truncateUTF8(s, 1000); got != s {
		t.Fatal("不超限不应截断")
	}
}

// CodeOf 取业务码（测试断言用）。
func CodeOf(err error) int { return errs.From(err).Code }

// ---- 第二棒新增的 store 方法（假实现按 Repo 的条件更新语义折叠） ----

func (f *fakeStore) UpsertStep(_ context.Context, s *TaskStep) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ex := range f.steps[s.TaskID] {
		if ex.Seq == s.Seq {
			ex.Title, ex.InputSummary, ex.OutputSummary = s.Title, s.InputSummary, s.OutputSummary
			ex.Status, ex.DurationMs = s.Status, s.DurationMs
			return false, nil
		}
	}
	cp := *s
	f.steps[s.TaskID] = append(f.steps[s.TaskID], &cp)
	return true, nil
}

func (f *fakeStore) CountSteps(_ context.Context, taskID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return int64(len(f.steps[taskID])), nil
}

func (f *fakeStore) SetResumeConversation(_ context.Context, id, conversationID string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tasks[id]; ok {
		cid := conversationID
		t.ResumeConversationID = &cid
	}
	return nil
}

func (f *fakeStore) RequestPause(_ context.Context, userID, id, reason string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.UserID != userID || t.Status != TaskStatusRunning {
		return false, nil
	}
	t.PauseRequested = true
	t.PauseReason = &reason
	return true, nil
}

func (f *fakeStore) PauseRunningTask(_ context.Context, id, reason string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.Status != TaskStatusRunning {
		return false, nil
	}
	t.Status = TaskStatusPaused
	t.PauseReason = &reason
	t.PauseRequested = false
	return true, nil
}

func (f *fakeStore) StorePendingConfirm(_ context.Context, id string, pc PendingConfirm, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return nil
	}
	b, _ := json.Marshal(pc)
	t.PendingConfirm = JSONRaw(b)
	return nil
}

func (f *fakeStore) ClearPendingConfirm(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tasks[id]; ok {
		t.PendingConfirm = nil
	}
	return nil
}

func (f *fakeStore) FindByPendingConfirm(_ context.Context, conversationID, callID string) (*AgentTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.tasks {
		if t.Status != TaskStatusPaused || t.PauseReason == nil || *t.PauseReason != PauseReasonConfirm || len(t.PendingConfirm) == 0 {
			continue
		}
		var pc PendingConfirm
		_ = json.Unmarshal(t.PendingConfirm, &pc)
		if pc.ConversationID == conversationID && pc.CallID == callID {
			cp := *t
			return &cp, nil
		}
	}
	return nil, nil
}

func (f *fakeStore) ListConfirmExpired(_ context.Context, olderThan time.Time, limit int) ([]AgentTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]AgentTask, 0, 4)
	for _, t := range f.tasks {
		if t.Status != TaskStatusPaused || t.PauseReason == nil || *t.PauseReason != PauseReasonConfirm || len(t.PendingConfirm) == 0 {
			continue
		}
		var pc PendingConfirm
		_ = json.Unmarshal(t.PendingConfirm, &pc)
		if pc.RequestedAt.Before(olderThan) {
			out = append(out, *t)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeStore) RelaxConstraints(_ context.Context, id string, maxRounds *int, costLimit *int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return nil
	}
	if maxRounds != nil {
		t.Constraints.MaxRounds = maxRounds
	}
	if costLimit != nil {
		t.Constraints.CostLimit = costLimit
	}
	return nil
}

func (f *fakeStore) SettleRunStats(_ context.Context, id string, usage json.RawMessage, rounds int, cost *int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return nil
	}
	if len(usage) > 0 {
		t.Usage = JSONRaw(usage)
	}
	if cost != nil {
		t.CostAmount = cost
	}
	t.RoundsUsed += rounds
	return nil
}

func (f *fakeStore) PauseFinishRunning(_ context.Context, id, reason, message string, usage json.RawMessage, rounds int, cost *int64, runtimeMs int64, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.Status != TaskStatusRunning {
		return false, nil
	}
	t.Status = TaskStatusPaused
	t.PauseReason = &reason
	t.PauseRequested = false
	t.ErrorMessage = &message
	if len(usage) > 0 {
		t.Usage = JSONRaw(usage)
	}
	if cost != nil && *cost != 0 {
		if t.CostAmount == nil {
			total := *cost
			t.CostAmount = &total
		} else {
			total := *t.CostAmount + *cost
			t.CostAmount = &total
		}
	}
	if runtimeMs > 0 {
		t.RuntimeMs += runtimeMs
	}
	t.RoundsUsed += rounds
	return true, nil
}

func (f *fakeStore) MarkReported(_ context.Context, id, messageID string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tasks[id]; ok && t.ReportStatus == ReportStatusPending {
		t.ReportStatus = ReportStatusReported
		mid := messageID
		t.ReportMessageID = &mid
	}
	return nil
}

// ---- 第二轮审查修复新增的 store 方法（假实现按 Repo 的条件更新语义折叠） ----

func (f *fakeStore) ClaimConfirmDecision(_ context.Context, id, callID string, approve bool) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.Status != TaskStatusPaused || t.PauseReason == nil || *t.PauseReason != PauseReasonConfirm || len(t.PendingConfirm) == 0 {
		return false, nil
	}
	var pc PendingConfirm
	_ = json.Unmarshal(t.PendingConfirm, &pc)
	if pc.CallID != callID || pc.Approved {
		return false, nil
	}
	if approve {
		pc.Approved = true
		b, _ := json.Marshal(pc)
		t.PendingConfirm = JSONRaw(b)
	} else {
		t.PendingConfirm = nil
	}
	return true, nil
}

func (f *fakeStore) MaxStepSeq(_ context.Context, taskID string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	max := 0
	for _, s := range f.steps[taskID] {
		if s.Seq > max {
			max = s.Seq
		}
	}
	return max, nil
}

func (f *fakeStore) ListReportPending(_ context.Context, olderThan time.Time, limit int) ([]AgentTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]AgentTask, 0, 4)
	for _, t := range f.tasks {
		if t.ReportStatus != ReportStatusPending || t.ConversationID == nil || t.FinishedAt == nil {
			continue
		}
		switch t.Status {
		case TaskStatusCompleted, TaskStatusFailed, TaskStatusTimeout:
		default:
			continue
		}
		if t.FinishedAt.Before(olderThan) {
			out = append(out, *t)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeStore) AddRuntime(_ context.Context, id string, ms int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tasks[id]; ok && ms > 0 {
		t.RuntimeMs += ms
	}
	return nil
}

func (f *fakeStore) SavePartialResult(_ context.Context, id, result string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tasks[id]; ok {
		t.Result = &result
	}
	return nil
}

// UpdateStored 把整行任务写回（测试拨动时间戳等字段用；生产路径都是条
// 件更新，不走这里）。
func (f *fakeStore) UpdateStored(_ context.Context, t *AgentTask) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.tasks[t.ID]; !ok {
		return nil
	}
	cp := *t
	f.tasks[t.ID] = &cp
	return nil
}

// ConsumeApprovedCall 假实现按 Repo 语义折叠：条件 UPDATE（approved=true）
// + RETURNING 同语句完成，重复恢复只有一方拿到凭证。
func (f *fakeStore) ConsumeApprovedCall(_ context.Context, id string) (*PendingConfirm, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || len(t.PendingConfirm) == 0 {
		return nil, false, nil
	}
	var pc PendingConfirm
	if err := json.Unmarshal(t.PendingConfirm, &pc); err != nil {
		return nil, false, err
	}
	if !pc.Approved {
		return nil, false, nil
	}
	t.PendingConfirm = nil
	return &pc, true, nil
}

func (f *fakeStore) BumpReportAttempts(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tasks[id]; ok {
		t.ReportAttempts++
	}
	return nil
}

func (f *fakeStore) MarkReportFailed(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tasks[id]; ok && t.ReportStatus == ReportStatusPending {
		t.ReportStatus = ReportStatusFailed
	}
	return nil
}

// DeleteTaskWithSteps 假实现按 Repo 语义折叠：只删终态行并连带清步骤。
func (f *fakeStore) DeleteTaskWithSteps(_ context.Context, userID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.UserID != userID {
		return false, nil
	}
	switch t.Status {
	case TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, TaskStatusTimeout:
	default:
		return false, nil
	}
	delete(f.tasks, id)
	delete(f.steps, id)
	return true, nil
}
