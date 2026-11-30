package monitor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/workerbeat"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
)

// service_test.go：运行监控采集服务的单测（全部依赖用假实现替换）。
// 覆盖：全绿快照、单项依赖不健康的降级、MQ / 心跳读不到的 error、失败
// 分区的 partial 与 error、合并排序与 50 条上限、超时分区不拖垮整体、
// 在途生成与用户标签的空值口径。

// ---- 假实现 ----

// fakeProber 是健康探测入口的假实现。
type fakeProber struct {
	err   error
	delay time.Duration
	panic bool
}

func (f *fakeProber) HealthCheck(ctx context.Context) error {
	if f.panic {
		panic("探测假实现出现异常")
	}
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(f.delay):
		}
	}
	return f.err
}

// fakeQueueSource 是队列统计的假实现。
type fakeQueueSource struct {
	stats []mqx.QueueStat
}

func (f *fakeQueueSource) QueueStats(ctx context.Context) []mqx.QueueStat { return f.stats }

// fakeWorkerSource 是 Worker 心跳读取的假实现。
type fakeWorkerSource struct {
	list  []workerbeat.Instance
	err   error
	delay time.Duration
	panic bool
}

func (f *fakeWorkerSource) List(ctx context.Context) ([]workerbeat.Instance, error) {
	if f.panic {
		panic("心跳假实现出现异常")
	}
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(f.delay):
		}
	}
	return f.list, f.err
}

// fakeReporter 是失败上报器的假实现（可指定延迟与 panic，记录最近一次
// 收到的 since / limit 供窗口口径断言）。
type fakeReporter struct {
	rows  []opsmon.Failure
	err   error
	delay time.Duration
	panic bool

	lastSince time.Time
	lastLimit int
}

func (f *fakeReporter) RecentFailures(ctx context.Context, since time.Time, limit int) ([]opsmon.Failure, error) {
	f.lastSince, f.lastLimit = since, limit
	if f.panic {
		panic("上报器假实现出现异常")
	}
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(f.delay):
		}
	}
	return f.rows, f.err
}

// fakeUserLabels 是用户标签查询的假实现。
type fakeUserLabels struct {
	emails map[string]string
	err    error
}

func (f *fakeUserLabels) LookupEmailsByIDs(ctx context.Context, userIDs []string) (map[string]string, error) {
	return f.emails, f.err
}

// fakeStatser 是在途生成统计的假实现。
type fakeStatser struct {
	stats opsmon.GenerationStats
	panic bool
}

func (f *fakeStatser) GenerationStats() opsmon.GenerationStats {
	if f.panic {
		panic("在途统计假实现出现异常")
	}
	return f.stats
}

// ---- 构造辅助 ----

// okProber 返回恒健康的探测假实现。
func okProber() HealthProber { return &fakeProber{} }

// newTestService 按用例需要拼装服务；时钟固定，失败窗口可精确断言。
// Logger 留零值即可：zerolog 零值的写入被安全丢弃，等价于 Nop。
func newTestService(t *testing.T, d Deps) *Service {
	t.Helper()
	if d.Version == "" {
		d.Version = "unit-test"
	}
	svc := NewService(d)
	base := time.Now().UTC().Truncate(time.Second)
	svc.now = func() time.Time { return base }
	return svc
}

// failureAt 构造一条归属 user-1 的失败记录。
func failureAt(id string, at time.Time) opsmon.Failure {
	return opsmon.Failure{
		Source: "unit", ID: id, Kind: "单测", UserID: "user-1",
		ErrorMessage: "炸了", FailedAt: at,
	}
}

// ---- 用例 ----

// TestSnapshotAllGreen 全部健康时的完整快照：五个分区全 ok、心跳阈值与
// 失败窗口口径正确、实例按 started_at 升序、队列逐字段映射、标签补齐。
func TestSnapshotAllGreen(t *testing.T) {
	startedOld := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	startedNew := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	failAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	rep := &fakeReporter{rows: []opsmon.Failure{failureAt("a-1", failAt)}}
	svc := newTestService(t, Deps{
		DBProber:    okProber(),
		RedisProber: okProber(),
		MQProber:    okProber(),
		OSSProber:   okProber(),
		Queues: &fakeQueueSource{stats: []mqx.QueueStat{
			{Name: "agentmate.title", MessagesReady: 2, Consumers: 1, Retry: 1, Dead: 3},
		}},
		Workers: &fakeWorkerSource{list: []workerbeat.Instance{
			{Info: workerbeat.Info{InstanceID: "new", Hostname: "h2", PID: 2,
				StartedAt: startedNew, Version: "0.1.0"},
				LastHeartbeatAt: startedNew.Add(time.Minute)},
			{Info: workerbeat.Info{InstanceID: "old", Hostname: "h1", PID: 1,
				StartedAt: startedOld, Version: "0.1.0"},
				LastHeartbeatAt: startedOld.Add(time.Minute)},
		}},
		Generations: &fakeStatser{stats: opsmon.GenerationStats{InFlight: 2}},
		Failures:    []FailureSource{{Label: "单测来源", Reporter: rep}},
		UserLabels:  &fakeUserLabels{emails: map[string]string{"user-1": "u@example.com"}},
	})
	snap := svc.Snapshot(context.Background())

	if snap.Services.Status != StatusServicesOK || snap.Services.Error != nil {
		t.Fatalf("服务分区应为 ok 且 error 为 null: %+v", snap.Services)
	}
	for _, it := range snap.Services.Items {
		if !it.Healthy || it.Message != "" || it.LatencyMS < 0 {
			t.Fatalf("依赖 %s 应健康且 message 为空串: %+v", it.Name, it)
		}
	}
	if snap.Worker.Status != StatusWorkerOK {
		t.Fatalf("Worker 分区应为 ok: %+v", snap.Worker)
	}
	if snap.Worker.StaleAfterS != int(workerbeat.TTL/time.Second) {
		t.Fatalf("stale_after_s 应取 workerbeat.TTL 换算（45）: %d", snap.Worker.StaleAfterS)
	}
	if len(snap.Worker.Instances) != 2 ||
		snap.Worker.Instances[0].InstanceID != "old" || snap.Worker.Instances[1].InstanceID != "new" {
		t.Fatalf("实例应按 started_at 升序: %+v", snap.Worker.Instances)
	}
	if snap.Queues.Status != StatusQueuesOK || snap.Queues.Error != nil {
		t.Fatalf("队列分区应为 ok 且 error 为 null: %+v", snap.Queues)
	}
	q := snap.Queues.Items[0]
	if q.Name != "agentmate.title" || q.MessagesReady != 2 || q.Consumers != 1 ||
		q.Retry != 1 || q.Dead != 3 || q.Missing || q.Error != nil {
		t.Fatalf("队列字段映射不对: %+v", q)
	}
	if snap.Generations.Status != StatusGenerationsOK || snap.Generations.InFlight != 2 ||
		snap.Generations.Scope != scopeInstance {
		t.Fatalf("在途生成分区不对: %+v", snap.Generations)
	}
	if snap.RecentFailures.Status != StatusFailuresOK || snap.RecentFailures.Error != nil ||
		snap.RecentFailures.WindowHours != 24 || len(snap.RecentFailures.Items) != 1 {
		t.Fatalf("失败分区应为 ok: %+v", snap.RecentFailures)
	}
	item := snap.RecentFailures.Items[0]
	if item.UserLabel == nil || *item.UserLabel != "u@example.com" {
		t.Fatalf("已接线的用户标签应补齐: %+v", item)
	}
	// 窗口口径：since = 固定时钟 - 24h，limit = 50
	base := svc.now()
	if !rep.lastSince.Equal(base.Add(-24*time.Hour)) || rep.lastLimit != 50 {
		t.Fatalf("窗口口径不对: since=%v limit=%d", rep.lastSince, rep.lastLimit)
	}
	if !snap.CollectedAt.Equal(base) || snap.Version != "unit-test" {
		t.Fatalf("采集时刻 / 版本不对: %v %q", snap.CollectedAt, snap.Version)
	}
}

// TestSnapshotRedisDown Redis 不健康：services degraded（redis 项不健康）、
// worker error（心跳读不到），其余分区不受影响。
func TestSnapshotRedisDown(t *testing.T) {
	svc := newTestService(t, Deps{
		DBProber:    okProber(),
		RedisProber: &fakeProber{err: errors.New("Redis ping 失败: dial tcp 127.0.0.1:1")},
		MQProber:    okProber(),
		OSSProber:   okProber(),
		Workers:     &fakeWorkerSource{err: errors.New("Redis ping 失败")},
		Queues: &fakeQueueSource{stats: []mqx.QueueStat{
			{Name: "agentmate.title", MessagesReady: 0, Consumers: 1},
		}},
		Generations: &fakeStatser{},
		Failures: []FailureSource{
			{Label: "单测来源", Reporter: &fakeReporter{rows: []opsmon.Failure{failureAt("a-1", time.Now())}}},
		},
	})
	snap := svc.Snapshot(context.Background())

	if snap.Services.Status != StatusServicesDegraded {
		t.Fatalf("服务分区应为 degraded: %+v", snap.Services)
	}
	var redisItem *ServiceItem
	for i := range snap.Services.Items {
		if snap.Services.Items[i].Name == "redis" {
			redisItem = &snap.Services.Items[i]
		}
	}
	if redisItem == nil || redisItem.Healthy || redisItem.Message == "" {
		t.Fatalf("redis 项应不健康且带中文说明: %+v", redisItem)
	}
	if strings.Contains(redisItem.Message, "127.0.0.1") {
		t.Fatalf("说明不得包含连接地址: %q", redisItem.Message)
	}
	if snap.Worker.Status != StatusWorkerErr || snap.Worker.Error == nil {
		t.Fatalf("Worker 分区应为 error: %+v", snap.Worker)
	}
	if snap.Queues.Status != StatusQueuesOK || snap.Generations.Status != StatusGenerationsOK ||
		snap.RecentFailures.Status != StatusFailuresOK {
		t.Fatalf("其余分区不应受影响: queues=%s generations=%s failures=%s",
			snap.Queues.Status, snap.Generations.Status, snap.RecentFailures.Status)
	}
}

// TestSnapshotQueuesAllFailed MQ 整体取不到：全部队列带 error 且分区为
// error。
func TestSnapshotQueuesAllFailed(t *testing.T) {
	svc := newTestService(t, Deps{
		DBProber:    okProber(),
		RedisProber: okProber(),
		MQProber:    okProber(),
		OSSProber:   okProber(),
		Queues: &fakeQueueSource{stats: []mqx.QueueStat{
			{Name: "agentmate.title", Err: "RabbitMQ 通道不可用"},
			{Name: "agentmate.summary", Err: "RabbitMQ 通道不可用"},
		}},
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
	})
	snap := svc.Snapshot(context.Background())
	if snap.Queues.Status != StatusQueuesError || snap.Queues.Error == nil {
		t.Fatalf("全部队列失败时分区应为 error: %+v", snap.Queues)
	}
	for _, it := range snap.Queues.Items {
		if it.Error == nil || *it.Error != "RabbitMQ 通道不可用" {
			t.Fatalf("每项都应透传 Err: %+v", it)
		}
	}
	if snap.Worker.Status != StatusWorkerOK || snap.Services.Status != StatusServicesOK {
		t.Fatalf("其它分区不应受影响: services=%s worker=%s", snap.Services.Status, snap.Worker.Status)
	}
}

// TestSnapshotQueuesPartial 个别队列缺失或失败：partial 且 error 点名数量，
// 取到的队列照常返回，missing 透传。缺失队列用真实形状——mq 对主队列 404
// 同时置 Missing 与 Err。
func TestSnapshotQueuesPartial(t *testing.T) {
	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Queues: &fakeQueueSource{stats: []mqx.QueueStat{
			{Name: "agentmate.title", MessagesReady: 1, Consumers: 1},
			{Name: "agentmate.summary", Missing: true, Err: "主队列尚未声明（本环境 Worker 还没运行过）"},
			{Name: "agentmate.agenttask", Err: "该队列被动声明失败"},
		}},
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
	})
	snap := svc.Snapshot(context.Background())
	if snap.Queues.Status != StatusQueuesPartial || snap.Queues.Error == nil {
		t.Fatalf("个别队列失败应为 partial: %+v", snap.Queues)
	}
	// 缺失队列同时带 Err，但「取数失败」的计数不把它算进去（只算真失败）
	if !strings.Contains(*snap.Queues.Error, "1 个队列取数失败") ||
		!strings.Contains(*snap.Queues.Error, "1 个队列尚未声明") {
		t.Fatalf("partial 说明应点名两类问题: %q", *snap.Queues.Error)
	}
	if snap.Queues.Items[0].Error != nil {
		t.Fatalf("成功队列的 error 应为 null: %+v", snap.Queues.Items[0])
	}
	if !snap.Queues.Items[1].Missing {
		t.Fatalf("missing 应透传: %+v", snap.Queues.Items[1])
	}
}

// TestSnapshotQueuesAllMissing 全部队列缺失（Worker 从未运行过、MQ 数据被
// 重置）：每项都拿到明确的 404 应答，分区是 partial 而不是 error——error
// 只留给「整体取不到」，否则管理员会把拓扑未建误判成 MQ 故障。
func TestSnapshotQueuesAllMissing(t *testing.T) {
	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Queues: &fakeQueueSource{stats: []mqx.QueueStat{
			{Name: "agentmate.title", Missing: true, Err: "主队列尚未声明（本环境 Worker 还没运行过）"},
			{Name: "agentmate.summary", Missing: true, Err: "主队列尚未声明（本环境 Worker 还没运行过）"},
		}},
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
	})
	snap := svc.Snapshot(context.Background())
	q := snap.Queues
	if q.Status != StatusQueuesPartial || q.Error == nil {
		t.Fatalf("全部缺失应为 partial: %+v", q)
	}
	if !strings.Contains(*q.Error, "2 个队列尚未声明") || strings.Contains(*q.Error, "取数失败") {
		t.Fatalf("partial 说明应只点名缺失: %q", *q.Error)
	}
	for _, it := range q.Items {
		if !it.Missing || it.Error == nil {
			t.Fatalf("缺失项应透传 missing 与 error: %+v", it)
		}
	}
	if snap.Services.Status != StatusServicesOK || snap.Generations.Status != StatusGenerationsOK {
		t.Fatalf("其它分区不应受影响: services=%s generations=%s",
			snap.Services.Status, snap.Generations.Status)
	}
}

// TestSnapshotWorkerListPanic 心跳读取 panic：外层分区兜底把该分区置为
// error，其余分区照常（内层 recover 吃不到跨入口的 panic，这是
// runPartition 唯一的防线）。
func TestSnapshotWorkerListPanic(t *testing.T) {
	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{panic: true},
		Queues:      &fakeQueueSource{stats: []mqx.QueueStat{{Name: "agentmate.title", Consumers: 1}}},
		Generations: &fakeStatser{},
	})
	snap := svc.Snapshot(context.Background())
	if snap.Worker.Status != StatusWorkerErr || snap.Worker.Error == nil {
		t.Fatalf("心跳读取 panic 应让分区落 error: %+v", snap.Worker)
	}
	if !strings.Contains(*snap.Worker.Error, "该分区采集出现异常") {
		t.Fatalf("error 应是分区兜底的中文说明: %q", *snap.Worker.Error)
	}
	if snap.Worker.Instances == nil {
		t.Fatal("兜底后 instances 应是空数组而不是 null")
	}
	if snap.Services.Status != StatusServicesOK || snap.Queues.Status != StatusQueuesOK ||
		snap.Generations.Status != StatusGenerationsOK {
		t.Fatalf("其它分区不应受影响: services=%s queues=%s generations=%s",
			snap.Services.Status, snap.Queues.Status, snap.Generations.Status)
	}
}

// TestSnapshotGenerationStatsPanic 在途统计入口 panic：该分区 error，其余
// 分区照常。
func TestSnapshotGenerationStatsPanic(t *testing.T) {
	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{panic: true},
	})
	snap := svc.Snapshot(context.Background())
	if snap.Generations.Status != StatusGenerationsError {
		t.Fatalf("在途统计 panic 应让分区落 error: %+v", snap.Generations)
	}
	if snap.Worker.Status != StatusWorkerOK || snap.Services.Status != StatusServicesOK {
		t.Fatalf("其它分区不应受影响: services=%s worker=%s", snap.Services.Status, snap.Worker.Status)
	}
}

// TestSnapshotFailuresPartial 单个来源失败：partial 且 error 点名来源，
// 取到的记录照常返回；来源 panic 同样按该来源失败处理，不拖垮请求。
func TestSnapshotFailuresPartial(t *testing.T) {
	failAt := time.Now().UTC().Add(-time.Minute)
	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
		Failures: []FailureSource{
			{Label: "生图任务", Reporter: &fakeReporter{err: errors.New("db down")}},
			{Label: "自主任务", Reporter: &fakeReporter{panic: true}},
			{Label: "对话生成", Reporter: &fakeReporter{rows: []opsmon.Failure{failureAt("c-1", failAt)}}},
		},
	})
	snap := svc.Snapshot(context.Background())
	f := snap.RecentFailures
	if f.Status != StatusFailuresPartial || f.Error == nil {
		t.Fatalf("单个来源失败应为 partial: %+v", f)
	}
	if !strings.Contains(*f.Error, "生图任务") || !strings.Contains(*f.Error, "自主任务") ||
		strings.Contains(*f.Error, "对话生成") {
		t.Fatalf("error 应只点名失败的来源: %q", *f.Error)
	}
	if len(f.Items) != 1 || f.Items[0].ID != "c-1" {
		t.Fatalf("取到的记录应照常返回: %+v", f.Items)
	}
}

// TestSnapshotFailuresAllFail 全部来源失败（含未接线）：分区 error。
func TestSnapshotFailuresAllFail(t *testing.T) {
	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
		Failures: []FailureSource{
			{Label: "生图任务", Reporter: &fakeReporter{err: errors.New("db down")}},
			{Label: "生视频任务", Reporter: &fakeReporter{err: errors.New("db down")}},
		},
	})
	snap := svc.Snapshot(context.Background())
	if snap.RecentFailures.Status != StatusFailuresError || snap.RecentFailures.Error == nil {
		t.Fatalf("全部来源失败应为 error: %+v", snap.RecentFailures)
	}

	// 未接线任何来源同样是 error
	empty := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
	})
	snap = empty.Snapshot(context.Background())
	if snap.RecentFailures.Status != StatusFailuresError || snap.RecentFailures.Error == nil {
		t.Fatalf("未接线任何来源应为 error: %+v", snap.RecentFailures)
	}
}

// TestSnapshotFailuresMergeOrderAndCap 合并排序（倒序）与 50 条上限：两个
// 来源各 40 条，合并后截到最新的 50 条。
func TestSnapshotFailuresMergeOrderAndCap(t *testing.T) {
	base := time.Now().UTC()
	repA := &fakeReporter{rows: make([]opsmon.Failure, 0, 40)}
	repB := &fakeReporter{rows: make([]opsmon.Failure, 0, 40)}
	for i := 0; i < 40; i++ {
		at := base.Add(-time.Duration(i) * time.Minute)
		repA.rows = append(repA.rows, failureAt(fmt.Sprintf("a-%02d", i), at))
		repB.rows = append(repB.rows, failureAt(fmt.Sprintf("b-%02d", i), at.Add(-30*time.Second)))
	}
	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
		Failures: []FailureSource{
			{Label: "生图任务", Reporter: repA},
			{Label: "生视频任务", Reporter: repB},
		},
	})
	snap := svc.Snapshot(context.Background())
	items := snap.RecentFailures.Items
	if len(items) != 50 {
		t.Fatalf("合并后应截到 50 条，得到 %d", len(items))
	}
	for i := 1; i < len(items); i++ {
		if items[i-1].FailedAt.Before(items[i].FailedAt) {
			t.Fatalf("应按失败时间倒序: 第 %d 项晚于第 %d 项", i-1, i)
		}
	}
	// 最新的一条应是 a-00（base 时刻，晚于 b-00 的 -30s）
	if items[0].ID != "a-00" {
		t.Fatalf("最新一条应是 a-00，得到 %s", items[0].ID)
	}
}

// TestSnapshotFailuresTruncate 超长错误信息按字符截到 300。
func TestSnapshotFailuresTruncate(t *testing.T) {
	long := strings.Repeat("错", 500)
	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
		Failures: []FailureSource{{
			Label:    "单测来源",
			Reporter: &fakeReporter{rows: []opsmon.Failure{opsmon.Failure{Source: "unit", ID: "x", Kind: "单测", UserID: "", ErrorMessage: long, FailedAt: time.Now().UTC()}}},
		}},
	})
	snap := svc.Snapshot(context.Background())
	item := snap.RecentFailures.Items[0]
	if utf8.RuneCountInString(item.ErrorMessage) != 300 {
		t.Fatalf("错误信息应截到 300 字符，得到 %d", utf8.RuneCountInString(item.ErrorMessage))
	}
	// 归属为空的记录：user_id 与 user_label 都应为 null
	if item.UserID != nil || item.UserLabel != nil {
		t.Fatalf("空归属的 user_id / user_label 应为 null: %+v", item)
	}
}

// TestSnapshotSlowPartitionsBounded 超时的分区报 error / 降级，不拖垮整体：
// 心跳与失败来源各阻塞超出预算，快照仍能在预算级时间内返回。
func TestSnapshotSlowPartitionsBounded(t *testing.T) {
	oldWorker, oldFailure := workerTimeout, failureTimeout
	workerTimeout, failureTimeout = 60*time.Millisecond, 60*time.Millisecond
	defer func() { workerTimeout, failureTimeout = oldWorker, oldFailure }()

	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{delay: 2 * time.Second, list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Queues:      &fakeQueueSource{stats: []mqx.QueueStat{{Name: "agentmate.title", Consumers: 1}}},
		Generations: &fakeStatser{},
		Failures: []FailureSource{
			{Label: "单测来源", Reporter: &fakeReporter{delay: 2 * time.Second, rows: []opsmon.Failure{failureAt("a-1", time.Now())}}},
		},
	})
	start := time.Now()
	snap := svc.Snapshot(context.Background())
	elapsed := time.Since(start)
	if elapsed > time.Second {
		t.Fatalf("快照应不受慢分区拖累（耗时 %v）", elapsed)
	}
	if snap.Worker.Status != StatusWorkerErr || snap.Worker.Error == nil {
		t.Fatalf("心跳超时的分区应为 error: %+v", snap.Worker)
	}
	// 唯一的失败来源超时即「全部出错」：分区 error，且整体没有等待 2 秒的阻塞
	if snap.RecentFailures.Status != StatusFailuresError || snap.RecentFailures.Error == nil {
		t.Fatalf("唯一来源超时应是 error: %+v", snap.RecentFailures)
	}
	if snap.Queues.Status != StatusQueuesOK || snap.Services.Status != StatusServicesOK ||
		snap.Generations.Status != StatusGenerationsOK {
		t.Fatalf("其余分区不应受影响: services=%s queues=%s generations=%s",
			snap.Services.Status, snap.Queues.Status, snap.Generations.Status)
	}
}

// TestSnapshotProbeTimeout 服务探测超时：该项不健康（degraded），说明是
// 笼统的中文且不含地址。
func TestSnapshotProbeTimeout(t *testing.T) {
	oldProbe := probeTimeout
	probeTimeout = 60 * time.Millisecond
	defer func() { probeTimeout = oldProbe }()

	svc := newTestService(t, Deps{
		DBProber:    &fakeProber{delay: 2 * time.Second},
		RedisProber: okProber(),
		MQProber:    okProber(),
		OSSProber:   okProber(),
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
	})
	snap := svc.Snapshot(context.Background())
	if snap.Services.Status != StatusServicesDegraded {
		t.Fatalf("探测超时的一轮应 degraded: %+v", snap.Services)
	}
	dbItem := snap.Services.Items[0]
	if dbItem.Name != "database" || dbItem.Healthy || dbItem.Message != "探测超时" {
		t.Fatalf("超时的依赖项说明不对: %+v", dbItem)
	}
}

// TestSnapshotProbePanic 探测入口 panic：该项不健康（分区不 error），其它
// 分区不受影响。
func TestSnapshotProbePanic(t *testing.T) {
	svc := newTestService(t, Deps{
		DBProber:    &fakeProber{panic: true},
		RedisProber: okProber(),
		MQProber:    okProber(),
		OSSProber:   okProber(),
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
	})
	snap := svc.Snapshot(context.Background())
	if snap.Services.Status != StatusServicesDegraded {
		t.Fatalf("单项探测 panic 应只是该项不健康: %+v", snap.Services)
	}
	if snap.Services.Items[0].Healthy || snap.Services.Items[0].Message == "" {
		t.Fatalf("panic 的探测项应不健康并带说明: %+v", snap.Services.Items[0])
	}
}

// TestSnapshotGenerationsEmpty 没有在途生成：in_flight=0、oldest 为 null；
// 统计未接线时分区为 error 且其余分区不受影响。
func TestSnapshotGenerationsEmpty(t *testing.T) {
	healthyDeps := Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers: &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
	}
	oldest := time.Now().UTC().Add(-time.Minute)

	svc := newTestService(t, func() Deps {
		d := healthyDeps
		d.Generations = &fakeStatser{}
		return d
	}())
	snap := svc.Snapshot(context.Background())
	if snap.Generations.Status != StatusGenerationsOK || snap.Generations.InFlight != 0 ||
		snap.Generations.OldestStartedAt != nil {
		t.Fatalf("无在途生成时 oldest 应为 null: %+v", snap.Generations)
	}

	svc = newTestService(t, func() Deps {
		d := healthyDeps
		d.Generations = &fakeStatser{stats: opsmon.GenerationStats{InFlight: 1, OldestStartedAt: &oldest}}
		return d
	}())
	snap = svc.Snapshot(context.Background())
	if snap.Generations.OldestStartedAt == nil || !snap.Generations.OldestStartedAt.Equal(oldest) {
		t.Fatalf("在途生成的最早开始时刻应透传: %+v", snap.Generations)
	}

	// 未接线：分区 error，其余分区照常
	svc = newTestService(t, healthyDeps)
	snap = svc.Snapshot(context.Background())
	if snap.Generations.Status != StatusGenerationsError {
		t.Fatalf("统计未接线应为 error: %+v", snap.Generations)
	}
	if snap.Worker.Status != StatusWorkerOK {
		t.Fatalf("其它分区不应受影响: worker=%s", snap.Worker.Status)
	}
}

// TestSnapshotUserLabelFallback 标签查询未接线 / 查询失败 / 标签缺失时
// user_label 为 null，分区状态不受影响。
func TestSnapshotUserLabelFallback(t *testing.T) {
	failAt := time.Now().UTC().Add(-time.Minute)
	rows := []opsmon.Failure{failureAt("a-1", failAt)}
	healthyDeps := Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{list: []workerbeat.Instance{{Info: workerbeat.Info{InstanceID: "w", StartedAt: time.Now().UTC()}}}},
		Generations: &fakeStatser{},
		Failures:    []FailureSource{{Label: "单测来源", Reporter: &fakeReporter{rows: rows}}},
	}

	svc := newTestService(t, healthyDeps) // 未接线标签查询
	snap := svc.Snapshot(context.Background())
	if snap.RecentFailures.Status != StatusFailuresOK || snap.RecentFailures.Items[0].UserLabel != nil {
		t.Fatalf("未接线标签查询时 user_label 应为 null: %+v", snap.RecentFailures.Items[0])
	}

	svc = newTestService(t, func() Deps {
		d := healthyDeps
		d.UserLabels = &fakeUserLabels{err: errors.New("db down")}
		return d
	}())
	snap = svc.Snapshot(context.Background())
	if snap.RecentFailures.Status != StatusFailuresOK || snap.RecentFailures.Items[0].UserLabel != nil {
		t.Fatalf("标签查询失败不影响分区且 user_label 为 null: %+v", snap.RecentFailures.Items[0])
	}

	// 有归属但没有对应标签：同样是 null
	svc = newTestService(t, func() Deps {
		d := healthyDeps
		d.UserLabels = &fakeUserLabels{emails: map[string]string{"someone-else": "x@example.com"}}
		return d
	}())
	snap = svc.Snapshot(context.Background())
	if snap.RecentFailures.Items[0].UserLabel != nil {
		t.Fatalf("查不到标签的记录 user_label 应为 null: %+v", snap.RecentFailures.Items[0])
	}
}

// TestSnapshotWorkerDown 没有任何存活实例是 down（不是 error）。
func TestSnapshotWorkerDown(t *testing.T) {
	svc := newTestService(t, Deps{
		DBProber: okProber(), RedisProber: okProber(), MQProber: okProber(), OSSProber: okProber(),
		Workers:     &fakeWorkerSource{},
		Generations: &fakeStatser{},
	})
	snap := svc.Snapshot(context.Background())
	if snap.Worker.Status != StatusWorkerDown || snap.Worker.Error != nil {
		t.Fatalf("无存活实例应为 down 且 error 为 null: %+v", snap.Worker)
	}
	if snap.Worker.Instances == nil {
		t.Fatal("instances 应是空数组而不是 null")
	}
}
