package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 周期任务调度器的单测与集成测试。

// TestMain 把 jobShutdownWait 在进程启动时一次性调小：「任务不响应取消就
// 放弃等待」的分支等不起 10 秒。必须在任何测试协程启动前写定、之后只读——
// 周期任务的调度协程会活过所在用例（如 GracefulExit 泄漏的循环），测试
// 中途改这个全局变量会与它们构成数据竞争（-race 稳定复现）。
func TestMain(m *testing.M) {
	jobShutdownWait = 150 * time.Millisecond
	os.Exit(m.Run())
}

// newJobTestWorker 构造只带日志的 Worker（Redis 为 nil：无锁照常运行）。
// 参数用 io.Writer：日志由任务协程写入、断言侧并发读取，测试里传 syncBuf
// 才能过 -race；传 *bytes.Buffer 的既有调用方不受影响。
func newJobTestWorker(buf io.Writer) *Worker {
	var log zerolog.Logger
	if buf != nil {
		log = zerolog.New(buf).With().Timestamp().Logger()
	} else {
		log = zerolog.Nop()
	}
	return &Worker{deps: &deps{Logger: log}}
}

// syncBuf 是并发安全的日志缓冲：周期任务的日志在独立协程里写，而断言
// （waitUntil 轮询、Contains）与写入并发——裸 bytes.Buffer 在 -race 下报
// 写读竞争。这是测试采集端的竞争，与被测的调度逻辑无关，断言内容不变。
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// waitUntil 轮询条件直到成立或超时（周期任务的时序断言用）。
func waitUntil(t *testing.T, max time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("条件在 %s 内未成立", max)
}

// RegisterJob：空名、零间隔、重名都要报错。
func TestRegisterJobValidation(t *testing.T) {
	w := newJobTestWorker(nil)
	if err := w.RegisterJob(Job{Name: "  ", Every: time.Minute}); err == nil {
		t.Fatal("空任务名应报错")
	}
	if err := w.RegisterJob(Job{Name: "a.tick", Every: 0}); err == nil {
		t.Fatal("零间隔应报错")
	}
	if err := w.RegisterJob(Job{Name: "a.tick", Every: time.Minute}); err != nil {
		t.Fatalf("合法任务应登记成功: %v", err)
	}
	if err := w.RegisterJob(Job{Name: "a.tick", Every: time.Minute}); err == nil {
		t.Fatal("重名应报错")
	} else if !strings.Contains(err.Error(), "重名") {
		t.Fatalf("重名错误应说明原因: %v", err)
	}
	if len(w.jobs) != 1 {
		t.Fatalf("重名任务不应被登记，实际 %d 个", len(w.jobs))
	}
}

// BuildWorker 按注册表顺序收集各模块任务；重名任务让构建失败。
func TestBuildWorkerCollectsJobsAndRejectsDuplicate(t *testing.T) {
	reset := func() {
		defMu.Lock()
		definitions = nil
		defMu.Unlock()
		t.Cleanup(func() {
			defMu.Lock()
			definitions = nil
			defMu.Unlock()
		})
	}

	// 收集：两个模块各一个任务，按 Definitions() 顺序
	reset()
	RegisterDefinition(Definition{Name: "mod-b", Order: 2, Jobs: func(*Worker) []Job {
		return []Job{{Name: "b.tick", Every: time.Minute}}
	}})
	RegisterDefinition(Definition{Name: "mod-a", Order: 1, Jobs: func(*Worker) []Job {
		return []Job{{Name: "a.tick", Every: time.Minute}}
	}})
	w := newJobTestWorker(nil)
	if err := BuildWorker(w); err != nil {
		t.Fatalf("收集任务失败: %v", err)
	}
	if len(w.jobs) != 2 || w.jobs[0].Name != "a.tick" || w.jobs[1].Name != "b.tick" {
		t.Fatalf("应按注册表顺序收集任务: %+v", w.jobs)
	}

	// 重名：第二个模块登记同名任务 → BuildWorker 报错
	reset()
	RegisterDefinition(Definition{Name: "mod-x", Order: 1, Jobs: func(*Worker) []Job {
		return []Job{{Name: "same.tick", Every: time.Minute}}
	}})
	RegisterDefinition(Definition{Name: "mod-y", Order: 2, Jobs: func(*Worker) []Job {
		return []Job{{Name: "same.tick", Every: time.Minute}}
	}})
	w2 := newJobTestWorker(nil)
	err := BuildWorker(w2)
	if err == nil || !strings.Contains(err.Error(), "重名") {
		t.Fatalf("重名任务应让构建失败: %v", err)
	}
}

// 短间隔任务按预期次数触发；取消后不再触发；无 Redis 客户端照常运行。
func TestJobRunsPeriodicallyWithoutRedis(t *testing.T) {
	buf := &syncBuf{}
	w := newJobTestWorker(buf)

	var runs atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w.RegisterJob(Job{
		Name:  "t1.tick",
		Every: 30 * time.Millisecond,
		Run: func(ctx context.Context) error {
			runs.Add(1)
			return nil
		},
	})
	w.startJobs(ctx)

	waitUntil(t, 2*time.Second, func() bool { return runs.Load() >= 3 })
	if runs.Load() > 30 {
		t.Fatalf("触发次数异常偏多: %d", runs.Load())
	}
	// 日志：结构化任务名、开始与结束都在
	out := buf.String()
	if !strings.Contains(out, `"job":"t1.tick"`) || !strings.Contains(out, "周期任务开始") || !strings.Contains(out, "周期任务结束") {
		t.Fatalf("日志缺少结构化的任务维度: %s", out)
	}

	// 取消后不再触发
	cancel()
	after := runs.Load()
	time.Sleep(120 * time.Millisecond)
	if runs.Load() != after {
		t.Fatalf("取消后不应再触发: 取消前 %d，取消后 %d", after, runs.Load())
	}
}

// 超时：卡住的任务被超时终止并记日志，后续轮次照常触发。
func TestJobRunTimeout(t *testing.T) {
	buf := &syncBuf{}
	w := newJobTestWorker(buf)

	var starts atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w.RegisterJob(Job{
		Name:    "slow.tick",
		Every:   60 * time.Millisecond,
		Timeout: 40 * time.Millisecond,
		Run: func(ctx context.Context) error {
			starts.Add(1)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
				return nil
			}
		},
	})
	w.startJobs(ctx)

	waitUntil(t, 2*time.Second, func() bool { return starts.Load() >= 2 })
	if !strings.Contains(buf.String(), "周期任务运行超时") {
		t.Fatalf("超时应有 WARN 日志: %s", buf.String())
	}
	cancel()
}

// panic：任务体 panic 只记日志，进程不退出，后续轮次照常。
func TestJobPanicRecovered(t *testing.T) {
	buf := &syncBuf{}
	w := newJobTestWorker(buf)

	var starts atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w.RegisterJob(Job{
		Name:  "panic.tick",
		Every: 40 * time.Millisecond,
		Run: func(ctx context.Context) error {
			starts.Add(1)
			panic("任务体炸了")
		},
	})
	w.startJobs(ctx)

	waitUntil(t, 2*time.Second, func() bool { return starts.Load() >= 3 })
	if !strings.Contains(buf.String(), "周期任务 panic") {
		t.Fatalf("panic 应有日志: %s", buf.String())
	}
	cancel()
}

// 优雅退出：取消后不再触发新的运行；进行中的运行被等待收尾。
func TestJobGracefulExit(t *testing.T) {
	w := newJobTestWorker(nil)

	var runs, finished atomic.Int64
	workStarted := make(chan struct{}, 8)
	ctx, cancel := context.WithCancel(context.Background())

	w.RegisterJob(Job{
		Name:  "exit.tick",
		Every: 40 * time.Millisecond,
		Run: func(ctx context.Context) error {
			runs.Add(1)
			select {
			case workStarted <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
				finished.Add(1)
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
				finished.Add(1)
				return nil
			}
		},
	})
	w.startJobs(ctx)

	// 等到有一次运行正在进行中
	<-workStarted
	cancel()
	w.waitJobs(2 * time.Second)

	after := runs.Load()
	if finished.Load() == 0 {
		t.Fatal("进行中的运行应已被等待收尾")
	}
	time.Sleep(120 * time.Millisecond)
	if runs.Load() != after {
		t.Fatalf("退出后不应再触发新运行: %d -> %d", after, runs.Load())
	}
}

// 真实 Redis：同一轮里只有一个实例真正运行（互斥锁），锁释放后下一轮任一
// 实例都可能抢到。直接对两个实例各执行一轮 runJobOnce，总执行数恰为轮数。
func TestJobLockExcludesAcrossInstances(t *testing.T) {
	addr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过双实例互斥集成测试")
	}
	host, port, _ := strings.Cut(addr, ":")
	portNum := 0
	for _, ch := range port {
		if ch >= '0' && ch <= '9' {
			portNum = portNum*10 + int(ch-'0')
		}
	}
	rdb, err := redisx.New(config.RedisConfig{
		Host: host, Port: portNum,
		Password:  os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"),
		DB:        3,
		KeyPrefix: "jobtest:" + idgen.NewID()[:8] + ":",
	})
	if err != nil {
		t.Fatalf("连接 Redis 失败: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })

	buf := &syncBuf{}
	// 并发执行检测：锁被持有时 loser 的 SetNX 必失败，因此两个实例的
	// 运行绝不重叠（先后串行各跑一次是合法的：输家协程可能被调度延迟到
	// 赢家释放锁之后）。
	var mu sync.Mutex
	inRun, violations := false, 0
	mk := func(counter *atomic.Int64) *Worker {
		w := newJobTestWorker(buf)
		w.deps.Redis = rdb
		w.RegisterJob(Job{
			Name:  "dual.tick",
			Every: time.Hour,
			Run: func(ctx context.Context) error {
				mu.Lock()
				if inRun {
					violations++
				}
				inRun = true
				mu.Unlock()
				time.Sleep(5 * time.Millisecond)
				counter.Add(1)
				mu.Lock()
				inRun = false
				mu.Unlock()
				return nil
			},
		})
		return w
	}
	var c1, c2 atomic.Int64
	w1 := mk(&c1)
	w2 := mk(&c2)
	// 名字必须一致才构成互斥（同一任务名）
	if w1.jobs[0].Name != w2.jobs[0].Name {
		t.Fatal("两实例应登记同一任务名")
	}
	log1 := w1.Logger.With().Str("job", "dual.tick").Logger()
	log2 := w2.Logger.With().Str("job", "dual.tick").Logger()

	const rounds = 6
	for i := 0; i < rounds; i++ {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); w1.runJobOnce(context.Background(), w1.jobs[0], log1) }()
		go func() { defer wg.Done(); w2.runJobOnce(context.Background(), w2.jobs[0], log2) }()
		wg.Wait()
	}
	total := c1.Load() + c2.Load()
	// 每轮至少一个实例运行（锁被释放后下一轮必有人抢到）；
	// 每轮至多两个（输家被调度延迟到赢家结束之后时，串行地再跑一次，
	// 锁已按契约释放，属合法）；绝不并发执行。
	if violations != 0 {
		t.Fatalf("发现 %d 次并发执行，互斥锁失效", violations)
	}
	if total < rounds || total > 2*rounds {
		t.Fatalf("执行次数不合理：轮数 %d，执行 %d（w1=%d w2=%d）日志: %s", rounds, total, c1.Load(), c2.Load(), buf.String())
	}
	if c1.Load() == 0 {
		t.Fatalf("两个实例都应有机会运行（锁释放正常）: w1=%d w2=%d", c1.Load(), c2.Load())
	}
	// 全部轮次结束后，任务锁不应残留
	if n, _ := rdb.Raw().Exists(context.Background(), rdb.Key("job:lock:dual.tick")).Result(); n != 0 {
		t.Fatal("任务锁应在释放后删除")
	}
}

// B1：周期任务失败时日志必须带上底层原因（业务错误里的 Detail，如包着的
// SQL 错误），排障不再需要靠猜或跑集成测试；detail 不含请求参数与密钥值。
func TestJobFailureLogCarriesDetail(t *testing.T) {
	buf := &syncBuf{}
	w := newJobTestWorker(buf)

	var starts atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w.RegisterJob(Job{
		Name:  "fail.tick",
		Every: 40 * time.Millisecond,
		Run: func(ctx context.Context) error {
			starts.Add(1)
			// 模拟业务层返回的「业务错误包着底层原因」：对外只有中文说明，
			// 根因在 Detail 里
			return errs.ErrInternal.WithDetail("底层 SQL 语法错误 near memory_claim")
		},
	})
	w.startJobs(ctx)

	waitUntil(t, 2*time.Second, func() bool { return starts.Load() >= 2 })
	out := buf.String()
	if !strings.Contains(out, "周期任务运行失败") {
		t.Fatalf("失败应有日志: %s", out)
	}
	if !strings.Contains(out, "底层 SQL 语法错误") {
		t.Fatalf("失败日志应带底层原因（detail 字段）: %s", out)
	}
	cancel()
}

// failureDetail 的取值口径：业务错误取 Detail()；未知错误的文本经 errs.From
// 归一后也在 detail 里；nil 为空串。
func TestFailureDetail(t *testing.T) {
	if d := failureDetail(nil); d != "" {
		t.Fatalf("nil 应为空串: %q", d)
	}
	be := errs.New(42424, 400, "业务错误").WithDetail("root cause")
	if d := failureDetail(be); d != "root cause" {
		t.Fatalf("业务错误应取 Detail(): %q", d)
	}
	plain := errors.New("plain failure")
	if d := failureDetail(plain); d != "plain failure" {
		t.Fatalf("未知错误的文本应在 detail 里: %q", d)
	}
}

// 同实例去重：上一轮还没跑完时，同一实例不开新一轮（runJobOnce 直接返回跳过）。
func TestJobSameInstanceSkipsWhileBusy(t *testing.T) {
	w := newJobTestWorker(nil)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	w.RegisterJob(Job{
		Name:  "busy.tick",
		Every: time.Hour,
		Run: func(ctx context.Context) error {
			started <- struct{}{}
			<-release
			return nil
		},
	})
	ctx := context.Background()
	log := w.Logger.With().Str("job", "busy.tick").Logger()
	done := make(chan struct{})
	go func() { defer close(done); w.runJobOnce(ctx, w.jobs[0], log) }()
	<-started

	st := w.runJobOnce(ctx, w.jobs[0], log)
	if st != jobSkipSelf {
		t.Fatalf("上一轮未结束应返回 jobSkipSelf，得到 %d", st)
	}
	close(release)
	<-done
	// 跑完后 busy 标志应清掉，可以再开新一轮
	if st := w.runJobOnce(ctx, w.jobs[0], log); st != jobRan {
		t.Fatalf("上一轮结束后应能再次运行，得到 %d", st)
	}
}

// 任务不响应取消：进程退出时最多等 jobShutdownWait 就放弃等待并记日志，
// 不会永远卡在退出流程里。jobShutdownWait 已由 TestMain 调小，这里直接用。
func TestJobExitWaitAbandonsUnresponsiveJob(t *testing.T) {
	buf := &syncBuf{}
	w := newJobTestWorker(buf)
	block := make(chan struct{})
	w.RegisterJob(Job{
		Name:  "stuck.tick",
		Every: time.Hour,
		Run: func(ctx context.Context) error {
			<-block // 故意不响应 ctx 取消
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	log := w.Logger.With().Str("job", "stuck.tick").Logger()
	done := make(chan struct{})
	go func() { defer close(done); w.runJobOnce(ctx, w.jobs[0], log) }()

	waitUntil(t, time.Second, func() bool { return strings.Contains(buf.String(), "周期任务开始") })
	cancel()
	start := time.Now()
	<-done
	// 放弃发生在 jobShutdownWait 前后：time.After 恰在上限时触发，返回路径
	// 会让 elapsed 略超上限，而计时起点又可能晚于协程内计时器的启动（略低
	// 于上限）——给 1.5 倍余量，验证的是「按调小的上限放弃」而非卡到默认
	// 的 10 秒量级
	if elapsed := time.Since(start); elapsed > jobShutdownWait*3/2 {
		t.Fatalf("退出等待应在上限附近放弃: %s（上限 %s）", elapsed, jobShutdownWait)
	}
	if !strings.Contains(buf.String(), "放弃等待") {
		t.Fatalf("应记录放弃等待: %s", buf.String())
	}
	close(block)
}

// TestJobCatchUpFirstRunFiresAtDueTime 补跑任务重启后未到期：到期时刻
// （上次运行 + Every）应立即执行第一轮，再进入固定周期。回归此前缺陷：
// 等到期后不开运行、直接开 ticker，第一轮被推迟整整一个间隔（首跑落在
// 2×Every 附近，长间隔任务如 file.expire_media 实测晚一小时）。
func TestJobCatchUpFirstRunFiresAtDueTime(t *testing.T) {
	rdb := newCatchupRedis(t)
	w := newJobTestWorker(nil)
	w.deps.Redis = rdb
	w.Cfg = &config.Config{}

	const every = 200 * time.Millisecond
	var mu sync.Mutex
	var runs atomic.Int64
	var runTimes []time.Time
	w.RegisterJob(Job{
		Name:    "due.tick",
		Every:   every,
		CatchUp: true,
		Run: func(ctx context.Context) error {
			mu.Lock()
			runTimes = append(runTimes, time.Now())
			mu.Unlock()
			runs.Add(1)
			return nil
		},
	})

	// 上次运行在间隔的 1/10 之前：到期时刻 = last + every，即启动后约
	// 0.9×every；旧缺陷下首跑会落在约 1.9×every
	ctx := context.Background()
	last := time.Now().Add(-every / 10)
	if err := rdb.Raw().Set(ctx, rdb.Key(jobLastRunKey(w.jobs[0])),
		strconv.FormatInt(last.UnixMilli(), 10), time.Hour).Err(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w.startJobs(ctx)
	waitUntil(t, 3*time.Second, func() bool { return runs.Load() >= 1 })
	waitUntil(t, 3*time.Second, func() bool { return runs.Load() >= 2 })

	mu.Lock()
	defer mu.Unlock()
	if len(runTimes) < 2 {
		t.Fatalf("应至少运行两轮（首跑 + 固定周期），实际 %d", len(runTimes))
	}
	fromLast := runTimes[0].Sub(last)
	// 不早于到期（未到期不补跑），也不晚于 Every 的 1.5 倍（旧缺陷值是 2×Every）
	if fromLast < every-every/4 {
		t.Fatalf("未到期不应提前运行：距上次运行 %s（到期应在 %s）", fromLast, every)
	}
	if fromLast > every*3/2 {
		t.Fatalf("到期时刻应立即首跑：距上次运行 %s，超出 1.5×Every（旧缺陷约 %s）", fromLast, 2*every)
	}
	// 首跑之后进入固定周期：第二轮不早于半个间隔（排除紧贴的双触发）
	if gap := runTimes[1].Sub(runTimes[0]); gap < every/2 {
		t.Fatalf("首跑后应进入固定周期：两轮间隔 %s 过短", gap)
	}
}
