package automation

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// once_test.go：一次性触发（迁移 000054）的业务层与调度层用例（假仓储）。
// 状态流转口径：创建时 next_run_at = run_at（必须晚于现在、不超过 365 天）；
// 到点触发后自动停用（enabled=false、next_run_at 清空），queue 里那次执行
// 就是唯一一次；停机错过的按 skipped 记录并同样停用；重新启用已过点的
// 一次性自动化不复活过去的时刻。真库上的往返与消费链路在
// integration_worker_test.go。

func onceCreate(runAt time.Time) AutomationCreateRequest {
	req := sampleCreate()
	req.Name = "取快递-" + idgen.NewID()
	req.Trigger = TriggerInput{Type: TriggerOnce, RunAt: &runAt}
	return req
}

// TestServiceCreateOnce 创建：next_run_at 就是 run_at，触发器回显 run_at，
// 库里 run_at 列有值。
func TestServiceCreateOnce(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	runAt := testNow.Add(2 * time.Hour)

	dto, err := svc.Create(context.Background(), testUserA, onceCreate(runAt))
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if dto.NextRunAt == nil || !dto.NextRunAt.Equal(runAt) {
		t.Fatalf("next_run_at 应等于 run_at %v，得到 %v", runAt, dto.NextRunAt)
	}
	if dto.Trigger.Type != TriggerOnce || dto.Trigger.RunAt == nil || !dto.Trigger.RunAt.Equal(runAt) {
		t.Fatalf("触发器应回显 once 与 run_at: %+v", dto.Trigger)
	}
	if dto.Trigger.Cron != nil {
		t.Fatalf("once 触发器不应带 cron: %+v", dto.Trigger)
	}
	stored := st.autos[dto.ID]
	if stored == nil || stored.RunAt == nil || !stored.RunAt.Equal(runAt) {
		t.Fatalf("run_at 列应落库: %+v", stored)
	}
}

// TestServiceCreateOnceValidation run_at 校验：缺失、过去、超 365 天、
// 带 cron、schedule/webhook 带 run_at 都是 13800。
func TestServiceCreateOnceValidation(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	// 缺 run_at
	missing := onceCreate(testNow.Add(time.Hour))
	missing.Trigger.RunAt = nil
	_, err := svc.Create(ctx, testUserA, missing)
	mustBeCode(t, err, 13800)

	// 过去的时刻
	past := onceCreate(testNow.Add(-time.Minute))
	_, err = svc.Create(ctx, testUserA, past)
	mustBeCode(t, err, 13800)

	// 恰好等于现在不算「晚于现在」
	eq := onceCreate(testNow)
	_, err = svc.Create(ctx, testUserA, eq)
	mustBeCode(t, err, 13800)

	// 超过 365 天
	far := onceCreate(testNow.AddDate(0, 0, 366))
	_, err = svc.Create(ctx, testUserA, far)
	mustBeCode(t, err, 13800)

	// once 带 cron
	withCron := onceCreate(testNow.Add(time.Hour))
	withCron.Trigger.Cron = "0 9 * * *"
	_, err = svc.Create(ctx, testUserA, withCron)
	mustBeCode(t, err, 13800)

	// schedule 带 run_at
	sched := sampleCreate()
	sched.Trigger.RunAt = ptrTime(testNow.Add(time.Hour))
	_, err = svc.Create(ctx, testUserA, sched)
	mustBeCode(t, err, 13800)

	// webhook 带 run_at
	wh := sampleCreate()
	wh.Trigger = TriggerInput{Type: TriggerWebhook, RunAt: ptrTime(testNow.Add(time.Hour))}
	_, err = svc.Create(ctx, testUserA, wh)
	mustBeCode(t, err, 13800)

	// 未知类型保持 13804
	unk := sampleCreate()
	unk.Trigger.Type = "hourly"
	_, err = svc.Create(ctx, testUserA, unk)
	mustBeCode(t, err, 13804)
}

// TestServiceUpdateTriggerOnce 修改触发器：schedule→once 写 run_at 并把
// next_run_at 对齐；once→schedule / once→webhook 清掉 run_at。
func TestServiceUpdateTriggerOnce(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserA, sampleCreate())
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	runAt := testNow.Add(3 * time.Hour)
	newTrigger := TriggerInput{Type: TriggerOnce, RunAt: &runAt}
	updated, err := svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{Trigger: &newTrigger})
	if err != nil {
		t.Fatalf("改成 once 失败: %v", err)
	}
	if updated.Trigger.Type != TriggerOnce || updated.Trigger.RunAt == nil || !updated.Trigger.RunAt.Equal(runAt) {
		t.Fatalf("触发器应为 once 且带 run_at: %+v", updated.Trigger)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(runAt) {
		t.Fatalf("next_run_at 应对齐 run_at: %v", updated.NextRunAt)
	}
	if st.autos[dto.ID].RunAt == nil {
		t.Fatal("run_at 列应更新")
	}

	// once → schedule：run_at 清空、next_run_at 按 cron 重算
	back := TriggerInput{Type: TriggerSchedule, Cron: "30 8 * * *"}
	updated, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{Trigger: &back})
	if err != nil {
		t.Fatalf("改回 schedule 失败: %v", err)
	}
	if updated.Trigger.RunAt != nil || st.autos[dto.ID].RunAt != nil {
		t.Fatalf("改回 schedule 应清掉 run_at: %+v", updated.Trigger)
	}
	want, _ := NextRunAfter("30 8 * * *", testNow)
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(want) {
		t.Fatalf("next_run_at 应按 cron 重算: %v vs %v", updated.NextRunAt, want)
	}
}

// TestServiceUpdateDeliverToConversation PATCH 允许改 deliver_to_conversation。
func TestServiceUpdateDeliverToConversation(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserA, sampleCreate())
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if dto.DeliverToConversation {
		t.Fatal("默认不应回对话")
	}
	on := true
	updated, err := svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{DeliverToConversation: &on})
	if err != nil {
		t.Fatalf("打开回对话失败: %v", err)
	}
	if !updated.DeliverToConversation || st.autos[dto.ID].DeliverToConversation != true {
		t.Fatalf("deliver_to_conversation 应落库: %+v", updated)
	}
	off := false
	updated, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{DeliverToConversation: &off})
	if err != nil {
		t.Fatalf("关闭回对话失败: %v", err)
	}
	if updated.DeliverToConversation {
		t.Fatal("应能改回 false")
	}
}

// TestServiceToggleOnceDormant 重新启用已过点的一次性自动化：enabled 回 true
// 但 next_run_at 保持空（不复活过去的时刻，调度器扫不到）。
func TestServiceToggleOnceDormant(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	runAt := testNow.Add(time.Hour)
	dto, err := svc.Create(ctx, testUserA, onceCreate(runAt))
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	// 用户在到点前手动停用，随后 run_at 过去，再重新启用
	if _, err := svc.Toggle(ctx, testUserA, dto.ID, false); err != nil {
		t.Fatalf("停用失败: %v", err)
	}
	// 时间推进过 run_at：重新启用
	svc.setNow(func() time.Time { return testNow.Add(2 * time.Hour) })
	enabled, err := svc.Toggle(ctx, testUserA, dto.ID, true)
	if err != nil {
		t.Fatalf("重新启用失败: %v", err)
	}
	if !enabled.Enabled {
		t.Fatal("应已启用")
	}
	if enabled.NextRunAt != nil || st.autos[dto.ID].NextRunAt != nil {
		t.Fatalf("已过点的一次性自动化重新启用后 next_run_at 应保持空（不复活）: %v", enabled.NextRunAt)
	}
}

// ---- 调度器：一次性触发的状态流转（假仓储） ----

func onceAutomation(userID string, runAt time.Time) *Automation {
	return &Automation{
		ID:        idgen.NewID(),
		UserID:    userID,
		Name:      "once-" + idgen.NewID(),
		Enabled:   true,
		AgentID:   testAgent,
		Prompt:    "提醒我去取快递",
		Trigger:   TriggerColumn{Type: TriggerOnce},
		RunAt:     ptrTime(runAt),
		NextRunAt: ptrTime(runAt),
	}
}

// TestSchedulePassOnceTriggersAndDisables 到点触发：建 queued 记录、
// next_run_at 清空、自动化同时停用；第二次调度不再触发。
func TestSchedulePassOnceTriggersAndDisables(t *testing.T) {
	svc, st, pub, _, _, _, _ := workerFixture()
	runAt := testNow.Add(-30 * time.Second)
	a := onceAutomation(testUserA, runAt)
	if err := st.Create(context.Background(), a); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	if err := svc.RunSchedulePass(context.Background()); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	if len(pub.bodies) != 1 {
		t.Fatalf("应发布一条运行消息，得到 %d", len(pub.bodies))
	}
	stored := st.autos[a.ID]
	if stored.Enabled {
		t.Fatal("一次性自动化到点后应自动停用")
	}
	if stored.NextRunAt != nil {
		t.Fatalf("next_run_at 应清空: %v", stored.NextRunAt)
	}
	for _, r := range st.runs {
		if r.AutomationID == a.ID && r.Status != RunStatusQueued {
			t.Fatalf("到点应建 queued 记录: %+v", r)
		}
	}

	// 第二轮：已停用，不再触发
	if err := svc.RunSchedulePass(context.Background()); err != nil {
		t.Fatalf("第二轮调度失败: %v", err)
	}
	if len(pub.bodies) != 1 {
		t.Fatalf("停用后不应再触发，消息数 %d", len(pub.bodies))
	}
}

// TestSchedulePassOnceMissedDisables 停机错过的（超 10 分钟）：建 skipped
// 记录并同样停用，不入队。
func TestSchedulePassOnceMissedDisables(t *testing.T) {
	svc, st, pub, _, _, _, _ := workerFixture()
	runAt := testNow.Add(-30 * time.Minute) // 超过 missedWindow
	a := onceAutomation(testUserA, runAt)
	if err := st.Create(context.Background(), a); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	if err := svc.RunSchedulePass(context.Background()); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	if len(pub.bodies) != 0 {
		t.Fatalf("错过的不应入队，消息数 %d", len(pub.bodies))
	}
	stored := st.autos[a.ID]
	if stored.Enabled {
		t.Fatal("错过的一次性自动化也应停用")
	}
	var skipped *AutomationRun
	for _, r := range st.runs {
		if r.AutomationID == a.ID {
			skipped = r
		}
	}
	if skipped == nil || skipped.Status != RunStatusSkipped {
		t.Fatalf("应有一条 skipped 记录: %+v", skipped)
	}
}

// TestConsumerOnceDisabledByScheduler 不影响消费者：到点停用后的那次
// queue 记录照常消费成功（运行记录保留），终态后投递回调拿到结果。
func TestConsumerOnceDisabledByScheduler(t *testing.T) {
	svc, st, pub, runner, _, _, _ := workerFixture()
	runner.out = RunOutput{ConversationID: "c1", Content: "取到了", Status: RunOutcomeCompleted}
	deliver := &fakeDeliverer{}
	svc.SetConversationDeliverer(deliver)

	runAt := testNow.Add(-30 * time.Second)
	a := onceAutomation(testUserA, runAt)
	a.ConversationID = ptrString("conv-1")
	a.DeliverToConversation = true
	if err := st.Create(context.Background(), a); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if err := svc.RunSchedulePass(context.Background()); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	if len(pub.bodies) != 1 {
		t.Fatalf("应发布一条运行消息: %d", len(pub.bodies))
	}
	if err := svc.HandleRunDelivery(context.Background(), pub.bodies[0]); err != nil {
		t.Fatalf("消费失败: %v", err)
	}
	if len(runner.in) != 1 {
		t.Fatalf("无头运行应执行一次: %d", len(runner.in))
	}
	var run *AutomationRun
	for _, r := range st.runs {
		run = r
	}
	if run == nil || run.Status != RunStatusSuccess {
		t.Fatalf("运行应成功: %+v", run)
	}
	// 结果回对话：来源会话 ID 原样交给投递
	if len(deliver.in) != 1 {
		t.Fatalf("应投递一次回对话: %+v", deliver.in)
	}
	d := deliver.in[0]
	if d.ConversationID != "conv-1" || d.Status != RunStatusSuccess || d.Content != "取到了" {
		t.Fatalf("投递内容不对: %+v", d)
	}
	if d.AutomationID != a.ID || d.AutomationName != a.Name || d.RunID == "" {
		t.Fatalf("投递应带自动化与运行标识: %+v", d)
	}
}

// fakeDeliverer 是 ConversationDeliverer 的假实现：记录每次投递。
type fakeDeliverer struct {
	in []RunDelivery
}

func (f *fakeDeliverer) DeliverRun(_ context.Context, _ string, in RunDelivery) error {
	f.in = append(f.in, in)
	return nil
}

func ptrString(s string) *string { return &s }

// ---- 自然语言解析出一次性触发 ----

// TestParseDraftOnce 「明晚 8 点跑一次」类说法解析成 once + run_at；
// 解析不出的时刻置 null。
func TestParseDraftOnce(t *testing.T) {
	svc, _, _, _, _, _, _ := workerFixture()
	gw := &fakeModelGateway{model: &fakeParseModel{reply: `{"name":"取快递提醒","trigger_type":"once",` +
		`"cron":"","run_at":"2026-11-29T20:00:00+08:00","prompt":"提醒用户去取快递","actions":[{"type":"notify"}]}`}}
	svc.SetModelGateway(gw)

	draft, err := svc.ParseDraft(context.Background(), testUserA, AutomationParseRequest{Text: "明晚 8 点提醒我去取快递，跑一次"})
	if err != nil {
		t.Fatalf("起草失败: %v", err)
	}
	if draft.Trigger.Type != TriggerOnce {
		t.Fatalf("触发器类型应为 once: %+v", draft.Trigger)
	}
	if draft.Trigger.RunAt == nil || draft.Trigger.RunAt.Format(time.RFC3339) != "2026-11-29T20:00:00+08:00" {
		t.Fatalf("run_at 应保留时区与时刻: %+v", draft.Trigger.RunAt)
	}
	if draft.Trigger.Cron != nil {
		t.Fatalf("once 草稿的 cron 应为 null: %+v", draft.Trigger.Cron)
	}

	// 解析不出时刻：run_at 置 null（表单补填），不硬造
	gw.model.reply = `{"name":"x","trigger_type":"once","run_at":"","prompt":"p","actions":[]}`
	draft, err = svc.ParseDraft(context.Background(), testUserA, AutomationParseRequest{Text: "下周某天跑一次"})
	if err != nil {
		t.Fatalf("起草失败: %v", err)
	}
	if draft.Trigger.Type != TriggerOnce || draft.Trigger.RunAt != nil {
		t.Fatalf("解析不出 run_at 应置 null: %+v", draft.Trigger)
	}

	// 非 ISO 格式（北京时间不带时区）按 +08:00 兜底解析
	gw.model.reply = `{"name":"x","trigger_type":"once","run_at":"2026-12-01 09:30","prompt":"p","actions":[]}`
	draft, err = svc.ParseDraft(context.Background(), testUserA, AutomationParseRequest{Text: "12 月 1 日上午 9 点半跑一次"})
	if err != nil {
		t.Fatalf("起草失败: %v", err)
	}
	if draft.Trigger.RunAt == nil || draft.Trigger.RunAt.UTC().Format(time.RFC3339) != "2026-12-01T01:30:00Z" {
		t.Fatalf("不带时区的时刻应按北京时间解析: %+v", draft.Trigger.RunAt)
	}
}

// ---- 对话创建（CreateFromConversation） ----

// TestCreateFromConversationOnce 明确时刻 + 自然语言两条路径都建出
// 「结果回到发起会话、动作固定 notify」的自动化。
func TestCreateFromConversationOnce(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	// 路径一：run_at 明确给时刻（模型已把「明晚 8 点」换算好）
	runAt := testNow.Add(2 * time.Hour)
	dto, err := svc.CreateFromConversation(ctx, testUserA, ChatCreateInput{
		Name:           "取快递",
		Prompt:         "提醒用户去取快递",
		RunAt:          &runAt,
		AgentID:        testAgent,
		ConversationID: "01970000-0000-7000-8000-00000000c001",
	})
	if err != nil {
		t.Fatalf("对话创建失败: %v", err)
	}
	if dto.Trigger.Type != TriggerOnce || !dto.DeliverToConversation || dto.ConversationID == nil {
		t.Fatalf("应是一次性且结果回对话: %+v", dto)
	}
	stored := st.autos[dto.ID]
	if !stored.DeliverToConversation || stored.ConversationID == nil || *stored.ConversationID != "01970000-0000-7000-8000-00000000c001" {
		t.Fatalf("落点应落库: %+v", stored)
	}
	if len(stored.Actions) != 1 || stored.Actions[0].Type != ActionNotify {
		t.Fatalf("动作应固定为 notify: %+v", stored.Actions)
	}

	// 路径二：schedule_text 经既有解析（假模型给出 cron）变成 schedule
	gw := &fakeModelGateway{model: &fakeParseModel{reply: `{"name":"晨报","trigger_type":"schedule",` +
		`"cron":"0 8 * * *","prompt":"写晨报","actions":[]}`}}
	svc.SetModelGateway(gw)
	dto, err = svc.CreateFromConversation(ctx, testUserA, ChatCreateInput{
		Name:           "每日晨报",
		Prompt:         "写一份晨报",
		ScheduleText:   "每天早上 8 点",
		AgentID:        testAgent,
		ConversationID: "01970000-0000-7000-8000-00000000c001",
	})
	if err != nil {
		t.Fatalf("对话创建（解析路径）失败: %v", err)
	}
	if dto.Trigger.Type != TriggerSchedule || dto.Trigger.Cron == nil || *dto.Trigger.Cron != "0 8 * * *" {
		t.Fatalf("解析出的触发器不对: %+v", dto.Trigger)
	}
	if !dto.DeliverToConversation {
		t.Fatal("schedule 路径同样应回对话")
	}
}

// TestCreateFromConversationParseFail 解析不出时间返回 13808（UserMsg 是
// 「换个说法」的中文说明）；webhook 形态同样按解析失败处理。
func TestCreateFromConversationParseFail(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	// 模型解析不出 cron
	gw := &fakeModelGateway{model: &fakeParseModel{reply: `{"name":"x","trigger_type":"schedule",` +
		`"cron":"","prompt":"p","actions":[]}`}}
	svc.SetModelGateway(gw)
	_, err := svc.CreateFromConversation(ctx, testUserA, ChatCreateInput{
		Name: "x", Prompt: "p", ScheduleText: "有空的时候",
	})
	if err == nil || errsFromCode(err) != 13808 {
		t.Fatalf("解析不出应返回 13808: %v", err)
	}

	// 模型解析成 webhook：对话里建不了，同样按解析失败处理
	gw.model.reply = `{"name":"x","trigger_type":"webhook","cron":"","prompt":"p","actions":[]}`
	_, err = svc.CreateFromConversation(ctx, testUserA, ChatCreateInput{
		Name: "x", Prompt: "p", ScheduleText: "外部系统调用时",
	})
	if err == nil || errsFromCode(err) != 13808 {
		t.Fatalf("webhook 形态应按解析失败处理: %v", err)
	}

	// 模型调用本身失败（渠道不可用）：503/13808 原样透传
	gw.err = context.DeadlineExceeded
	_, err = svc.CreateFromConversation(ctx, testUserA, ChatCreateInput{
		Name: "x", Prompt: "p", ScheduleText: "每天九点",
	})
	if err == nil || errsFromCode(err) != 13808 {
		t.Fatalf("模型调用失败应返回 13808: %v", err)
	}
	if n := len(st.autos); n != 0 {
		t.Fatalf("解析失败不应建自动化: %d", n)
	}
}

// errsFromCode 取业务码（测试辅助：统一走 errs.From）。
func errsFromCode(err error) int {
	return errs.From(err).Code
}

// ---- 触发器 CHECK 约束错误的归一 ----

// TestNormalizeTriggerConstraint 触发器相关的 CHECK 冲突（SQLSTATE 23514）
// 归一成 13800/422：服务端即便再产生「分两步写」之类的 bug，客户端拿到的
// 也是可理解的业务错误而不是裸的 10000；其它约束与普通错误原样透传。
func TestNormalizeTriggerConstraint(t *testing.T) {
	for _, name := range []string{
		"ck_automations_trigger_type",
		"ck_automations_trigger_once_run_at",
		"ck_automations_run_at_only_once",
	} {
		pgErr := &pgconn.PgError{Code: "23514", ConstraintName: name}
		be := errs.From(normalizeTriggerConstraint(pgErr))
		if be.Code != 13800 || be.HTTP != http.StatusUnprocessableEntity {
			t.Fatalf("%s 应归一成 13800/422，得到 %d/%d", name, be.Code, be.HTTP)
		}
		if be.Detail() == "" {
			t.Fatalf("%s 的归一错误应带约束名细节", name)
		}
	}

	// 非触发器约束（运行状态枚举）、唯一索引冲突、普通错误：原样透传
	passThrough := []error{
		&pgconn.PgError{Code: "23514", ConstraintName: "ck_automation_runs_status"},
		&pgconn.PgError{Code: "23505", ConstraintName: "uq_automations_user_name"},
		errors.New("连接中断"),
	}
	for _, err := range passThrough {
		if normalizeTriggerConstraint(err) != err {
			t.Fatalf("应原样透传: %v", err)
		}
	}
}
