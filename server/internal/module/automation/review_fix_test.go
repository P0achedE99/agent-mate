package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// review_fix_test.go：代码审查修复（P2-1 认领后收口、P2-2 payload 补投、
// P2-3 Save 列级、P2-4 推进比较并交换、P2-5 三条上限与原子限流、P3-8..10
// 细节）的单元用例。仓储与依赖全部走假实现，webhook 上游用 httptest。
// 每条用例在修复前都会失败（说明见各用例注释）。

// ---- 新增假依赖 ----

// fakePayloadCache 是 PayloadCache 的内存实现（记录写入与删除）。
type fakePayloadCache struct {
	store   map[string][]byte
	saved   []string
	deleted []string
}

func newFakePayloadCache() *fakePayloadCache {
	return &fakePayloadCache{store: map[string][]byte{}}
}

func (c *fakePayloadCache) Save(_ context.Context, key string, value []byte, _ time.Duration) error {
	cp := make([]byte, len(value))
	copy(cp, value)
	c.store[key] = cp
	c.saved = append(c.saved, key)
	return nil
}

func (c *fakePayloadCache) Load(_ context.Context, key string) ([]byte, error) {
	b, ok := c.store[key]
	if !ok {
		return nil, nil
	}
	return b, nil
}

func (c *fakePayloadCache) Delete(_ context.Context, key string) error {
	delete(c.store, key)
	c.deleted = append(c.deleted, key)
	return nil
}

// fakeHitCounter 是 HitCounter 的内存实现（fail 模拟 Redis 不可用）。
type fakeHitCounter struct {
	counts map[string]int64
	fail   bool
}

func newFakeHitCounter() *fakeHitCounter { return &fakeHitCounter{counts: map[string]int64{}} }

func (c *fakeHitCounter) Increment(_ context.Context, key string, _ time.Duration) (int64, error) {
	if c.fail {
		return 0, errors.New("Redis 不可用")
	}
	c.counts[key]++
	return c.counts[key], nil
}

// fakeCleaner 是 ConversationCleaner 的内存实现。
type fakeCleaner struct {
	deleted []string
}

func (c *fakeCleaner) DeleteArchived(_ context.Context, _ string, conversationID string) error {
	c.deleted = append(c.deleted, conversationID)
	return nil
}

// ---- P2-1：认领成功后的读取故障按失败收口 ----

// TestConsumerReadFailureAfterClaimFailsClosed 认领成功后查询自动化出错：
// 不再向上返回错误（修复前返回错误，框架重投时认领必然失败并确认消息，
// 记录卡在 running 十分钟），而是按失败收口并发结束事件。修复前该用例
// 在 err != nil 处失败。
func TestConsumerReadFailureAfterClaimFailsClosed(t *testing.T) {
	svc, st, _, _, _, _, events := workerFixture()
	a := putActionsAutomation(t, st, testUserA, "http://127.0.0.1:1/x", "unit-test-secret")
	run := putRunRecord(st, a, RunStatusQueued, RunTriggerSchedule, testNow.Add(-time.Minute))
	st.getAutoErr = errors.New("数据库闪断")

	err := svc.HandleRunDelivery(context.Background(), runMessageOf(run, a, nil))
	if err != nil {
		t.Fatalf("认领成功后的读取故障应本地收口，不得返回错误: %v", err)
	}
	got := st.runs[run.ID]
	if got.Status != RunStatusFailed || got.ErrorMessage == nil || *got.ErrorMessage == "" {
		t.Fatalf("应按失败收口，得到 %s %v", got.Status, got.ErrorMessage)
	}
	if len(events.events) != 1 || events.events[0].Done {
		t.Fatalf("应发一条失败事件: %+v", events.events)
	}
}

// TestConsumerGetRunFailureAfterClaimFailsClosed 认领成功后查询运行记录
// 出错：同样按失败收口（写回按 run ID 条件更新，不依赖那次读取）。
func TestConsumerGetRunFailureAfterClaimFailsClosed(t *testing.T) {
	svc, st, _, _, _, _, events := workerFixture()
	a := putActionsAutomation(t, st, testUserA, "http://127.0.0.1:1/x", "unit-test-secret")
	run := putRunRecord(st, a, RunStatusQueued, RunTriggerSchedule, testNow.Add(-time.Minute))
	st.getRunErr = errors.New("数据库闪断")

	if err := svc.HandleRunDelivery(context.Background(), runMessageOf(run, a, nil)); err != nil {
		t.Fatalf("认领成功后的读取故障应本地收口，不得返回错误: %v", err)
	}
	if st.runs[run.ID].Status != RunStatusFailed {
		t.Fatalf("应按失败收口，得到 %s", st.runs[run.ID].Status)
	}
	if len(events.events) != 1 || events.events[0].Done {
		t.Fatalf("应发一条失败事件: %+v", events.events)
	}
}

// TestConsumerFinishRaceSkipsActions 写回 0 行（僵尸清理抢先收口）时不得
// 再执行动作与发事件。修复前迟到写回照样执行动作，与清理器已发的失败
// 事件矛盾。
func TestConsumerFinishRaceSkipsActions(t *testing.T) {
	svc, st, _, runner, notifier, todos, events := workerFixture()
	var upstreamCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		readAllBody(t, r)
		upstreamCalls++
		rw.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)
	svc.setWebhookHooks(allowLoopback())

	a := putActionsAutomation(t, st, testUserA, upstream.URL, "unit-test-secret")
	run := putRunRecord(st, a, RunStatusQueued, RunTriggerSchedule, testNow.Add(-time.Minute))
	run.StartedAt = ptrTime(testNow.Add(-time.Second))
	runner.out = RunOutput{Status: RunOutcomeCompleted, Content: "迟到的输出", ConversationID: idgen.NewID()}
	// 模拟僵尸清理在无头运行期间抢先收口：记录被标 failed（执行中断）
	runner.onRun = func() {
		_, _ = st.ReapRun(context.Background(), run.ID, reapedMessage, testNow)
	}

	if err := svc.HandleRunDelivery(context.Background(), runMessageOf(run, a, nil)); err != nil {
		t.Fatalf("消费失败: %v", err)
	}
	got := st.runs[run.ID]
	if got.Status != RunStatusFailed || got.ErrorMessage == nil || *got.ErrorMessage != reapedMessage {
		t.Fatalf("清理的终态不得被迟到写回覆盖: %+v", got)
	}
	if len(todos.titles) != 0 || len(notifier.sent) != 0 || upstreamCalls != 0 {
		t.Fatalf("写回 0 行后不得再执行动作: %d %d %d", len(todos.titles), len(notifier.sent), upstreamCalls)
	}
	if len(events.events) != 0 {
		t.Fatalf("清理收口后不得再发结束事件: %+v", events.events)
	}
}

// ---- P2-2：补投路径的 payload 从缓存取回 / 丢失按失败收口 ----

// TestConsumerWebhookPayloadRestoredFromCache 补投消息不带 payload 时，
// 消费者应从补投缓存（键为 run ID）取回；修复前以裸 prompt 执行。
func TestConsumerWebhookPayloadRestoredFromCache(t *testing.T) {
	svc, st, _, runner, _, _, _ := workerFixture()
	cache := newFakePayloadCache()
	svc.SetPayloadCache(cache)
	a := putActionsAutomation(t, st, testUserA, "http://127.0.0.1:1/x", "unit-test-secret")
	run := putRunRecord(st, a, RunStatusQueued, RunTriggerWebhook, testNow.Add(-time.Minute))
	payload := json.RawMessage(`{"alert":"磁盘满了"}`)
	if err := cache.Save(context.Background(), payloadKey(run.ID), payload, time.Hour); err != nil {
		t.Fatalf("写入补投缓存失败: %v", err)
	}

	if err := svc.HandleRunDelivery(context.Background(), runMessageOf(run, a, nil)); err != nil {
		t.Fatalf("消费失败: %v", err)
	}
	if len(runner.in) != 1 {
		t.Fatalf("应执行一次无头运行，得到 %d", len(runner.in))
	}
	if !strings.Contains(runner.in[0].Prompt, "磁盘满了") {
		t.Fatal("补投的 webhook 运行应从缓存取回 payload，不得以裸 prompt 执行")
	}
	if !runner.in[0].UntrustedInput {
		t.Fatal("webhook 触发的运行应标记 UntrustedInput")
	}
	if len(cache.deleted) != 1 || cache.deleted[0] != payloadKey(run.ID) {
		t.Fatalf("取回后应顺手清理缓存: %v", cache.deleted)
	}
}

// TestConsumerWebhookPayloadLostFailsWithoutActions 消息与缓存都没有
// payload（补投缓存过期）时：记失败「触发数据已丢失」、不执行任何动作。
// 修复前会以裸 prompt 执行并记 success。
func TestConsumerWebhookPayloadLostFailsWithoutActions(t *testing.T) {
	svc, st, _, runner, notifier, todos, events := workerFixture()
	var upstreamCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		readAllBody(t, r)
		upstreamCalls++
		rw.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)
	svc.setWebhookHooks(allowLoopback())

	a := putActionsAutomation(t, st, testUserA, upstream.URL, "unit-test-secret")
	run := putRunRecord(st, a, RunStatusQueued, RunTriggerWebhook, testNow.Add(-time.Minute))

	if err := svc.HandleRunDelivery(context.Background(), runMessageOf(run, a, nil)); err != nil {
		t.Fatalf("消费失败: %v", err)
	}
	got := st.runs[run.ID]
	if got.Status != RunStatusFailed || got.ErrorMessage == nil || *got.ErrorMessage != payloadLostMessage {
		t.Fatalf("payload 丢失应记失败「触发数据已丢失」，得到 %s %v", got.Status, got.ErrorMessage)
	}
	if len(runner.in) != 0 {
		t.Fatal("payload 丢失不得以裸 prompt 执行无头运行")
	}
	// 动作（待办 / webhook）不得执行；终态通知照发——失败原因要进收件箱
	if len(todos.titles) != 0 || upstreamCalls != 0 {
		t.Fatalf("payload 丢失不得执行动作: %d %d", len(todos.titles), upstreamCalls)
	}
	if len(notifier.sent) != 1 || notifier.sent[0].Body != payloadLostMessage {
		t.Fatalf("payload 丢失应发一条失败通知: %+v", notifier.sent)
	}
	if len(events.events) != 1 || events.events[0].Done {
		t.Fatalf("应发一条失败事件: %+v", events.events)
	}
}

// TestEnqueueWebhookSavesPayloadToCache 入队路径把 webhook payload 存进
// 补投缓存（键为 run ID）。
func TestEnqueueWebhookSavesPayloadToCache(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	cache := newFakePayloadCache()
	svc.SetPayloadCache(cache)
	ctx := context.Background()

	req := sampleCreate()
	req.Trigger = TriggerInput{Type: TriggerWebhook}
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	token := mustToken(t, dto.WebhookToken)
	if _, err := svc.TriggerWebhook(ctx, token, json.RawMessage(`{"event":"deploy"}`)); err != nil {
		t.Fatalf("入站触发失败: %v", err)
	}
	if len(cache.saved) != 1 {
		t.Fatalf("应往补投缓存写一次，得到 %d", len(cache.saved))
	}
	runID := strings.TrimPrefix(cache.saved[0], payloadKeyPrefix)
	if _, ok := st.runs[runID]; !ok {
		t.Fatalf("缓存键应是 run ID: %s", cache.saved[0])
	}
	raw, err := cache.Load(ctx, payloadKey(runID))
	if err != nil || string(raw) != `{"event":"deploy"}` {
		t.Fatalf("缓存应存原始 payload: %s %v", raw, err)
	}
}

// ---- P2-4：调度推进的比较并交换 ----

// TestTriggerDueSkipsWhenAutomationChanged ListDue 之后自动化被停用/删除/
// 改期时，本轮不触发、不建孤儿 queued 记录。修复前无条件推进+建记录：
// 停用/删除后照常入队，旧 cron 的下一次时刻覆盖用户新改的值。
func TestTriggerDueSkipsWhenAutomationChanged(t *testing.T) {
	t.Run("停用", func(t *testing.T) {
		svc, st, pub, _, _, _, _ := workerFixture()
		a := putScheduleAutomation(t, st, testUserA)
		st.onAdvance = func() { st.autos[a.ID].Enabled = false }

		if err := svc.RunSchedulePass(context.Background()); err != nil {
			t.Fatalf("调度一轮失败: %v", err)
		}
		if len(pub.bodies) != 0 || len(st.runs) != 0 {
			t.Fatalf("停用后本轮不得触发: msgs=%d runs=%d", len(pub.bodies), len(st.runs))
		}
		if st.autos[a.ID].NextRunAt != nil && st.autos[a.ID].NextRunAt.After(testNow) {
			t.Fatal("比较并交换不命中时不得推进 next_run_at")
		}
	})
	t.Run("删除", func(t *testing.T) {
		svc, st, pub, _, _, _, _ := workerFixture()
		a := putScheduleAutomation(t, st, testUserA)
		st.onAdvance = func() { delete(st.autos, a.ID) }

		if err := svc.RunSchedulePass(context.Background()); err != nil {
			t.Fatalf("调度一轮失败: %v", err)
		}
		if len(pub.bodies) != 0 || len(st.runs) != 0 {
			t.Fatalf("删除后本轮不得触发: msgs=%d runs=%d", len(pub.bodies), len(st.runs))
		}
	})
	t.Run("改期", func(t *testing.T) {
		svc, st, pub, _, _, _, _ := workerFixture()
		a := putScheduleAutomation(t, st, testUserA)
		// 用户改了 cron：服务层立即写入新的 next_run_at（调度器读到的旧值
		// 不再匹配）
		st.onAdvance = func() {
			future := testNow.Add(48 * time.Hour)
			st.autos[a.ID].NextRunAt = &future
		}

		if err := svc.RunSchedulePass(context.Background()); err != nil {
			t.Fatalf("调度一轮失败: %v", err)
		}
		if len(pub.bodies) != 0 || len(st.runs) != 0 {
			t.Fatalf("改期后本轮不得触发: msgs=%d runs=%d", len(pub.bodies), len(st.runs))
		}
		if got := st.autos[a.ID].NextRunAt; got == nil || !got.Equal(testNow.Add(48*time.Hour)) {
			t.Fatalf("用户新改的 next_run_at 不得被旧 cron 的推进覆盖: %v", got)
		}
	})
}

// TestSchedulePassSkippedRunsNotCountedInDailyLimit skipped 记录不消耗
// 每日上限：当天的 skipped 记再多也照常入队。修复前每日上限把 skipped
// 一并计入，达到上限后永远是「每日上限」跳过。
func TestSchedulePassSkippedRunsNotCountedInDailyLimit(t *testing.T) {
	svc, st, pub, _, _, _, _ := workerFixture()
	a := putScheduleAutomation(t, st, testUserA)
	for i := 0; i < dailyScheduledLimit; i++ {
		putRunRecord(st, a, RunStatusSkipped, RunTriggerSchedule, testNow.Add(-time.Duration(i+1)*time.Minute))
	}

	if err := svc.RunSchedulePass(context.Background()); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	if len(pub.bodies) != 1 {
		t.Fatalf("skipped 不计入每日上限，应照常入队，得到 %d 条消息", len(pub.bodies))
	}
}

// TestSchedulePassTrimsHistory 调度器建 skipped 记录的那一轮也修剪历史
// （skipped 不经过消费者，没有执行路径的修剪）。
func TestSchedulePassTrimsHistory(t *testing.T) {
	svc, st, _, _, _, _, _ := workerFixture()
	a := putScheduleAutomation(t, st, testUserA)
	a.NextRunAt = ptrTime(testNow.Add(-11 * time.Minute)) // 停机错过 → skipped
	for i := 0; i < runHistoryKeep+3; i++ {
		putRunRecord(st, a, RunStatusSuccess, RunTriggerSchedule, testNow.Add(-time.Duration(i+1)*time.Minute))
	}

	if err := svc.RunSchedulePass(context.Background()); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	count := 0
	for i := range st.runs {
		if st.runs[i].AutomationID == a.ID {
			count++
		}
	}
	if count != runHistoryKeep {
		t.Fatalf("调度轮应修剪到 %d 条，得到 %d", runHistoryKeep, count)
	}
}

// TestSkippedDoesNotTouchLastRunAt skipped 记录不刷新 last_run_at（契约
// 口径是「最近一次运行开始时间」）。
func TestSkippedDoesNotTouchLastRunAt(t *testing.T) {
	svc, st, _, _, _, _, _ := workerFixture()
	a := putScheduleAutomation(t, st, testUserA)
	st.onAdvance = nil
	a.NextRunAt = ptrTime(testNow.Add(-11 * time.Minute)) // 停机错过 → skipped

	if err := svc.RunSchedulePass(context.Background()); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	if st.autos[a.ID].LastRunAt != nil {
		t.Fatalf("skipped 不得刷新 last_run_at，得到 %v", st.autos[a.ID].LastRunAt)
	}
}

// ---- P3-10：僵尸清理补 notify 与 action_results ----

// TestReapZombiesRunsNotifyAndWritesResults 僵尸清理补上 notify（若有该
// 动作）与 action_results：修复后中断记录的动作口径与正常失败一致。
func TestReapZombiesRunsNotifyAndWritesResults(t *testing.T) {
	svc, st, _, _, notifier, todos, events := workerFixture()
	a := putActionsAutomation(t, st, testUserA, "http://127.0.0.1:1/x", "unit-test-secret")
	started := testNow.Add(-11 * time.Minute)
	z := putRunRecord(st, a, RunStatusRunning, RunTriggerSchedule, started)
	z.StartedAt = &started

	if err := svc.RunSchedulePass(context.Background()); err != nil {
		t.Fatalf("调度一轮失败: %v", err)
	}
	got := st.runs[z.ID]
	if got.Status != RunStatusFailed || got.ErrorMessage == nil || *got.ErrorMessage != reapedMessage {
		t.Fatalf("僵尸应标为 failed「执行中断」: %+v", got)
	}
	if len(notifier.sent) != 1 || !strings.HasSuffix(notifier.sent[0].Title, "运行失败") ||
		notifier.sent[0].Body != reapedMessage {
		t.Fatalf("僵尸清理应发「运行失败」通知: %+v", notifier.sent)
	}
	if len(todos.titles) != 0 {
		t.Fatalf("中断的运行不得建待办: %+v", todos.titles)
	}
	var rs []ActionResult
	if err := json.Unmarshal(got.ActionResults, &rs); err != nil {
		t.Fatalf("action_results 应写回: %v", err)
	}
	if len(rs) != 3 {
		t.Fatalf("应按动作配置记 3 条结果，得到 %d", len(rs))
	}
	if !rs[0].OK || rs[0].Type != ActionNotify {
		t.Fatalf("notify 动作应已发送且成功: %+v", rs[0])
	}
	for _, act := range rs[1:] {
		if act.OK || act.Error == "" {
			t.Fatalf("未执行的动作应记失败原因: %+v", act)
		}
	}
	if len(events.events) != 1 || events.events[0].Done {
		t.Fatalf("僵尸清理应发一条失败事件: %+v", events.events)
	}
}

// ---- P3-9：修剪运行记录时连带删归档会话 ----

// TestTrimRunHistoryDeletesTrimmedConversations 修剪掉的运行记录的会话
// 经窄接口一并删掉；保留的记录的会话不动。
func TestTrimRunHistoryDeletesTrimmedConversations(t *testing.T) {
	svc, st, _, _, _, _, _ := workerFixture()
	cleaner := &fakeCleaner{}
	svc.SetConversationCleaner(cleaner)
	a := putScheduleAutomation(t, st, testUserA)

	// 保留集之外的运行带会话 ID：修剪时应连带删掉它的会话
	convTrim := idgen.NewID()
	for i := 0; i <= runHistoryKeep; i++ {
		r := putRunRecord(st, a, RunStatusSuccess, RunTriggerSchedule,
			testNow.Add(-time.Duration(i+1)*time.Minute))
		if i == runHistoryKeep { // 最老的一条：保留集之外
			r.ConversationID = strPtr(convTrim)
		}
	}

	svc.trimRunHistory(context.Background(), a.ID, testUserA)
	if len(cleaner.deleted) != 1 || cleaner.deleted[0] != convTrim {
		t.Fatalf("被修剪运行的会话应被删掉: %v", cleaner.deleted)
	}
}

// ---- P2-5：三条上限与原子限流 ----

// TestServiceCreateAutomationLimit 每个用户最多 50 个自动化：第 51 个
// 422/13809。修复前没有数量上限。
func TestServiceCreateAutomationLimit(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()
	for i := 0; i < maxAutomationsPerUser; i++ {
		req := sampleCreate()
		req.Name = fmt.Sprintf("自动化-%d", i)
		if _, err := svc.Create(ctx, testUserA, req); err != nil {
			t.Fatalf("第 %d 个创建失败: %v", i+1, err)
		}
	}
	_, err := svc.Create(ctx, testUserA, sampleCreate())
	mustBeCode(t, err, 13809)
	if errs.From(err).HTTP != 422 {
		t.Fatalf("数量上限应 422: %d", errs.From(err).HTTP)
	}
	// 别的用户不受影响
	if _, err := svc.Create(ctx, "01960000-0000-7000-8000-00000000000b", sampleCreate()); err != nil {
		t.Fatalf("其他用户不受影响: %v", err)
	}
}

// TestTriggerWebhookUserHourlyLimit 每用户每小时最多 120 次入站触发
// （数据库兜底路径）：修复前没有每用户维度的上限。
func TestTriggerWebhookUserHourlyLimit(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	req.Trigger = TriggerInput{Type: TriggerWebhook}
	dto, _ := svc.Create(ctx, testUserA, req)
	token := mustToken(t, dto.WebhookToken)
	// 同一用户另一个 webhook 自动化
	other := sampleCreate()
	other.Name = "另一个"
	other.Trigger = TriggerInput{Type: TriggerWebhook}
	dto2, _ := svc.Create(ctx, testUserA, other)

	// 该用户已入队 120 次 webhook 触发（分摊到两个自动化）
	for i := 0; i < inboundUserHourlyLimit; i++ {
		auto := dto.ID
		if i%2 == 1 {
			auto = dto2.ID
		}
		st.runs[testID(i)] = &AutomationRun{
			ID: testID(i), AutomationID: auto, UserID: testUserA,
			Status: RunStatusSuccess, TriggerType: RunTriggerWebhook,
			CreatedAt: testNow.Add(-time.Minute),
		}
	}
	_, err := svc.TriggerWebhook(ctx, token, nil)
	mustBeCode(t, err, 13803)
}

// TestTriggerWebhookAtomicCounter 原子计数路径：计数器读到超过上限即拒绝，
// 且并发语义下第 limit+1 次自增被拒（假计数器串行自增模拟）。
func TestTriggerWebhookAtomicCounter(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	req.Trigger = TriggerInput{Type: TriggerWebhook}
	dto, _ := svc.Create(ctx, testUserA, req)
	token := mustToken(t, dto.WebhookToken)
	hits := newFakeHitCounter()
	svc.SetHitCounter(hits)

	// 前 30 次放行（计数 1..30 ≤ 上限）
	for i := 0; i < webhookHourlyLimit; i++ {
		if _, err := svc.TriggerWebhook(ctx, token, nil); err != nil {
			t.Fatalf("第 %d 次不应限流: %v", i+1, err)
		}
	}
	_, err := svc.TriggerWebhook(ctx, token, nil)
	mustBeCode(t, err, 13803)
}

// TestTriggerWebhookRedisFailureFallsBackToDB Redis 故障时退回数据库计数
// 并保持口径（只数已入队的 webhook 运行）。
func TestTriggerWebhookRedisFailureFallsBackToDB(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	req.Trigger = TriggerInput{Type: TriggerWebhook}
	dto, _ := svc.Create(ctx, testUserA, req)
	token := mustToken(t, dto.WebhookToken)
	hits := newFakeHitCounter()
	hits.fail = true
	svc.SetHitCounter(hits)

	// 数据库计数兜底：窗口内 30 条 → 拒绝
	for i := 0; i < webhookHourlyLimit; i++ {
		st.runs[testID(i)] = &AutomationRun{
			ID: testID(i), AutomationID: dto.ID, UserID: testUserA,
			Status: RunStatusSuccess, TriggerType: RunTriggerWebhook,
			CreatedAt: testNow.Add(-time.Minute),
		}
	}
	if _, err := svc.TriggerWebhook(ctx, token, nil); err == nil {
		t.Fatal("Redis 故障退回数据库计数后仍应限流")
	}
	// 数据库没有窗口内记录时不误伤（计数器故障只降级不放大）
	st2 := newFakeStore()
	svc2 := newTestService(st2, &fakePublisher{})
	hits2 := newFakeHitCounter()
	hits2.fail = true
	svc2.SetHitCounter(hits2)
	req2 := sampleCreate()
	req2.Trigger = TriggerInput{Type: TriggerWebhook}
	dto2, _ := svc2.Create(ctx, testUserA, req2)
	token2 := mustToken(t, dto2.WebhookToken)
	if _, err := svc2.TriggerWebhook(ctx, token2, nil); err != nil {
		t.Fatalf("兜底计数为 0 时不应限流: %v", err)
	}
}

// TestRunNowManualHourlyLimit 同一自动化手动运行每小时最多 30 次：修复前
// 没有手动限流。
func TestRunNowManualHourlyLimit(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()
	dto, err := svc.Create(ctx, testUserA, sampleCreate())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < manualHourlyLimit; i++ {
		st.runs[testID(i)] = &AutomationRun{
			ID: testID(i), AutomationID: dto.ID, UserID: testUserA,
			Status: RunStatusSuccess, TriggerType: RunTriggerManual,
			CreatedAt: testNow.Add(-time.Minute),
		}
	}
	_, err = svc.RunNow(ctx, testUserA, dto.ID)
	mustBeCode(t, err, 13803)

	// 一小时前的不计入
	delete(st.runs, testID(0))
	st.runs[testID(0)] = &AutomationRun{
		ID: testID(0), AutomationID: dto.ID, UserID: testUserA,
		Status: RunStatusSuccess, TriggerType: RunTriggerManual,
		CreatedAt: testNow.Add(-2 * manualLimitWindow),
	}
	if _, err := svc.RunNow(ctx, testUserA, dto.ID); err != nil {
		t.Fatalf("窗口外不应限流: %v", err)
	}
}

// TestRunNowAtomicIdleInsert 在途互斥改由原子插入完成：已有 queued 记录时
// RunNow 得 409/13805，且不建第二条记录。修复前检查与建记录是两条语句。
func TestRunNowAtomicIdleInsert(t *testing.T) {
	st := newFakeStore()
	pub := &fakePublisher{}
	svc := newTestService(st, pub)
	ctx := context.Background()
	dto, err := svc.Create(ctx, testUserA, sampleCreate())
	if err != nil {
		t.Fatal(err)
	}
	first, err := svc.RunNow(ctx, testUserA, dto.ID)
	if err != nil {
		t.Fatalf("首次手动运行应成功: %v", err)
	}
	_, err = svc.RunNow(ctx, testUserA, dto.ID)
	if errs.From(err).Code != 13805 {
		t.Fatalf("在途互斥应 409/13805: %v", err)
	}
	// 仍只有一条运行记录（原子插入没有建第二条）
	count := 0
	for i := range st.runs {
		if st.runs[i].AutomationID == dto.ID {
			count++
		}
	}
	if count != 1 || count < 1 {
		t.Fatalf("应只有一条运行记录: %d (%s)", count, first.ID)
	}
}

// TestAllowHookIPLimit hook 端点按客户端 IP 限流（每分钟 60 次）：修复前
// 无效令牌的请求完全不限速。
func TestAllowHookIPLimit(t *testing.T) {
	svc := newTestService(newFakeStore(), &fakePublisher{})
	hits := newFakeHitCounter()
	svc.SetHitCounter(hits)
	ctx := context.Background()
	for i := 0; i < hookIPLimit; i++ {
		if !svc.AllowHookIP(ctx, "203.0.113.9") {
			t.Fatalf("第 %d 次不应限流", i+1)
		}
	}
	if svc.AllowHookIP(ctx, "203.0.113.9") {
		t.Fatal("第 61 次应限流")
	}
	// 不同 IP 独立计数
	if !svc.AllowHookIP(ctx, "203.0.113.10") {
		t.Fatal("另一个 IP 不应被连带限流")
	}
	// 计数器未接线时放行（令牌校验仍是鉴权关口）
	if !newTestService(newFakeStore(), &fakePublisher{}).AllowHookIP(ctx, "203.0.113.9") {
		t.Fatal("计数器未接线应放行")
	}
}

// ---- P3-8：create_todo 标题取第一个非空行并剥 Markdown ----

// TestFirstContentLineStripsMarkdown 修复前取「第一行」：输出以空行开头时
// 首行为空，动作误记「运行没有输出」而失败；# / - / ** 等标记会原样进标题。
func TestFirstContentLineStripsMarkdown(t *testing.T) {
	cases := []struct{ in, want string }{
		{"\n\n# **今日待办**\n第一件事", "今日待办"}, // 空行开头 + 标题加粗
		{"- 购买牛奶", "购买牛奶"},               // 列表符号
		{"## `带代码的` 标题", "带代码的 标题"},      // 井号与行内代码
		{"**纯加粗**", "纯加粗"},               // 整行加粗
		{"   \n\t\n实际内容", "实际内容"},        // 空白行开头
		{"普通一行", "普通一行"},                 // 无标记
		{"", ""},                         // 全空
		{"\n\n   \n", ""},                // 全空行
	}
	for _, c := range cases {
		if got := firstContentLine(c.in); got != c.want {
			t.Fatalf("firstContentLine(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestCreateTodoTitleFromMarkdownOutput 端到端：运行输出以空行与 Markdown
// 标记开头时，create_todo 也能取到干净的标题（修复前动作失败「运行没有
// 输出，无法确定待办标题」）。
func TestCreateTodoTitleFromMarkdownOutput(t *testing.T) {
	svc, st, _, _, _, todos, _ := workerFixture()
	a := putActionsAutomation(t, st, testUserA, "http://127.0.0.1:1/x", "unit-test-secret")
	a.Actions[1].TitleTemplate = nil // 缺省标题：取输出的第一个非空行

	out := "\n\n# **采购清单**\n牛奶、鸡蛋"
	results := svc.runActions(context.Background(), a, &AutomationRun{ID: idgen.NewID(), Status: RunStatusSuccess}, out, "")
	if len(todos.titles) != 1 || todos.titles[0] != "采购清单" {
		t.Fatalf("应取到剥掉 Markdown 的第一个非空行: %+v", todos.titles)
	}
	if !results[1].OK {
		t.Fatalf("create_todo 应成功: %+v", results[1])
	}
}

// ---- P2-3：Save 只写用户可改列 ----// TestUpdateDoesNotClobberSchedulerColumns Update 的读改写窗口里调度器
// 刚推进了 next_run_at、轮换刚换了令牌哈希：两者都不得被旧值覆盖。修复前
// Save 整行回写（用例在断言处失败）。
func TestUpdateDoesNotClobberSchedulerColumns(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	stored := st.autos[dto.ID]
	stored.WebhookTokenHash = strPtr("unit-test-old-hash") // 模拟轮换刚写的新哈希

	// 调度器推进 next_run_at（发生在 Update 读取之后）
	advanced := testNow.Add(time.Hour).UTC()
	stored.NextRunAt = &advanced

	upd := AutomationUpdateRequest{Prompt: strPtr("更新后的提示词")}
	if _, err := svc.Update(ctx, testUserA, dto.ID, upd); err != nil {
		t.Fatalf("Update 失败: %v", err)
	}
	if got := st.autos[dto.ID].NextRunAt; got == nil || !got.Equal(advanced) {
		t.Fatalf("Save 不得覆盖调度器推进的 next_run_at: %v", got)
	}
	if got := st.autos[dto.ID].WebhookTokenHash; got == nil || *got != "unit-test-old-hash" {
		t.Fatalf("Save 不得覆盖轮换刚写的令牌哈希: %v", got)
	}
	if st.autos[dto.ID].Prompt != "更新后的提示词" {
		t.Fatalf("用户可改的列应正常写入: %q", st.autos[dto.ID].Prompt)
	}
}

// TestUpdateTriggerChangeWritesSchedulingColumns 触发器变化是 next_run_at
// 与令牌哈希的合法写入口：改回 schedule 重算推进，改回 webhook 清除哈希。
func TestUpdateTriggerChangeWritesSchedulingColumns(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	wh := sampleCreate()
	wh.Trigger = TriggerInput{Type: TriggerWebhook}
	dto, err := svc.Create(ctx, testUserA, wh)
	if err != nil {
		t.Fatal(err)
	}
	if st.autos[dto.ID].NextRunAt != nil {
		t.Fatal("webhook 触发器不应有 next_run_at")
	}
	// 改回 schedule：重算 next_run_at 并清除令牌哈希
	got, err := svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{
		Trigger: &TriggerInput{Type: TriggerSchedule, Cron: "0 9 * * *"},
	})
	if err != nil {
		t.Fatalf("改回 schedule 失败: %v", err)
	}
	if st.autos[dto.ID].NextRunAt == nil {
		t.Fatal("改回 schedule 应写入新算的 next_run_at")
	}
	if st.autos[dto.ID].WebhookTokenHash != nil {
		t.Fatal("改回 schedule 应清除令牌哈希")
	}
	if got.Trigger.Type != TriggerSchedule || got.Trigger.Cron == nil {
		t.Fatalf("响应应是 schedule 触发器: %+v", got.Trigger)
	}
}

// ---- P3-13：webhook 动作 url 必须 https ----

// TestWebhookActionURLMustBeHTTPS 修复前接受 http://（密钥头明文外发）；
// 修复后校验拒绝并在说明里指出 https。
func TestWebhookActionURLMustBeHTTPS(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	req.Actions = []ActionInput{{Type: ActionWebhook, URL: strPtr("http://hooks.example.com/x")}}
	_, err := svc.Create(ctx, testUserA, req)
	if err == nil {
		t.Fatal("http:// 的 webhook 动作应被拒绝")
	}
	if !strings.Contains(errs.From(err).UserMsg, "https") {
		t.Fatalf("说明应指出必须是 https 地址: %q", errs.From(err).UserMsg)
	}
	// https 正常创建
	req.Actions = []ActionInput{{Type: ActionWebhook, URL: strPtr("https://hooks.example.com/x")}}
	if _, err := svc.Create(ctx, testUserA, req); err != nil {
		t.Fatalf("https 的 webhook 动作应通过: %v", err)
	}
}

// ---- 测试小工具 ----
