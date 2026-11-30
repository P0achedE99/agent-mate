package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/workerbeat"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// workerHealthPort 是 Worker 的健康检查与指标端口，规划书 2.4 固定为 18091。
// 只绑回环：健康与指标仅供本机运维探查，不该暴露给其他网段。
const workerHealthPort = "127.0.0.1:18091"

// ConsumerFunc 是一个队列消息的处理器。返回 nil 表示处理成功（ACK），
// 返回错误表示失败（NACK 重回队列）。
type ConsumerFunc func(ctx context.Context, d amqp.Delivery) error

// Worker 是异步任务消费进程的装配结果：连同样的依赖，
// 跑消费框架骨架，在 18091 提供 /healthz。
type Worker struct {
	*deps
	Cfg *config.Config

	mu        sync.Mutex
	consumers map[string]ConsumerFunc // queue -> handler
	jobs      []Job                   // 周期任务，按注册表顺序收集

	// failures 是 Worker 运行时失败的落表（周期任务失败 / 队列消费重试耗尽），
	// 供管理员运行监控「最近失败」取数；字段可能为 nil（测试直构的 Worker），
	// FailureLog 的方法对 nil 接收者是空操作。
	failures *FailureLog

	// jobBusy 记录本实例仍在运行（含退出等待中）的任务名：上一轮没跑完时
	// 不叠加新一轮，避免同一任务在实例内自我重叠。
	jobBusy sync.Map

	// jobWG 统计在途的周期任务运行：优雅退出时最多等 10 秒
	jobWG sync.WaitGroup

	healthSrv *http.Server
	cancel    context.CancelFunc
}

// NewWorker 完成 Worker 的装配：依赖连接 + 队列拓扑声明。
func NewWorker(cfg *config.Config) (*Worker, error) {
	logger, err := buildLogger(cfg)
	if err != nil {
		return nil, err
	}
	d, err := buildDeps(cfg, logger)
	if err != nil {
		return nil, err
	}
	// 启动即声明队列拓扑；重连后 mqx.Conn 也会自动重声明
	if err := d.MQ.DeclareTopology(); err != nil {
		d.close()
		return nil, fmt.Errorf("声明队列拓扑失败: %w", err)
	}
	w := &Worker{
		deps:      d,
		Cfg:       cfg,
		consumers: make(map[string]ConsumerFunc),
		failures:  NewFailureLog(d.DB),
	}
	w.failures.log = d.Logger.With().Str("component", "workerfail").Logger()
	// 失败落表的保留期清理：每天一次删除超期行（app 级任务，与模块任务同一
	// 张周期任务表登记）。长间隔任务用补跑，否则每次重启都把触发推后一天；
	// 超时显式给 10 分钟（同 memory.tidy / notify.cleanup），不设的话默认取
	// 间隔一半（12 小时），任务锁 TTL 也会跟着虚高
	if err := w.RegisterJob(Job{
		Name:    "workerfail.prune",
		Every:   24 * time.Hour,
		Timeout: 10 * time.Minute,
		CatchUp: true,
		Run: func(ctx context.Context) error {
			return w.failures.Prune(ctx, failureKeepDays)
		},
	}); err != nil {
		d.close()
		return nil, fmt.Errorf("登记失败清理任务失败: %w", err)
	}
	return w, nil
}

// RegisterConsumer 注册队列消费函数（订阅入口）。
// 业务切片在这里登记自己的队列；未注册队列的 Worker 只连依赖不开消费。
func (w *Worker) RegisterConsumer(queue string, fn ConsumerFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.consumers[queue] = fn
}

// RegisterJob 登记一个周期任务。任务名必须全局唯一（重名返回错误，
// 与模块重名同口径：装配错误在启动期暴露而不是静默覆盖），间隔必须大于 0。
func (w *Worker) RegisterJob(j Job) error {
	if strings.TrimSpace(j.Name) == "" {
		return errors.New("周期任务名不能为空")
	}
	if j.Every <= 0 {
		return fmt.Errorf("周期任务 %s 的间隔必须大于 0", j.Name)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, existing := range w.jobs {
		if existing.Name == j.Name {
			return fmt.Errorf("周期任务重名: %s", j.Name)
		}
	}
	w.jobs = append(w.jobs, j)
	return nil
}

// Run 启动健康检查端口与消费循环并阻塞，直到 SIGINT/SIGTERM 优雅退出。
func (w *Worker) Run() error {
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	defer cancel()

	// ── 18091 /healthz：与接口服务同一契约形状 ──
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(rw http.ResponseWriter, r *http.Request) {
		env, ok := healthPayload(r.Context(), w.deps)
		rw.Header().Set("Content-Type", "application/json; charset=utf-8")
		if !ok {
			rw.WriteHeader(http.StatusInternalServerError)
		} else {
			rw.WriteHeader(http.StatusOK)
		}
		body, _ := json.Marshal(env)
		_, _ = rw.Write(body)
	})
	w.healthSrv = &http.Server{Addr: workerHealthPort, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	healthErr := make(chan error, 1)
	go func() {
		if err := w.healthSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			healthErr <- err
		}
	}()
	w.Logger.Info().Msgf("Worker 已启动，健康检查端口 %s", workerHealthPort)

	// ── 消费框架：按配置并发数为每个注册的队列起带重连的消费循环 ──
	w.mu.Lock()
	for queue, fn := range w.consumers {
		for i := 0; i < w.concurrency(queue); i++ {
			go w.consumeLoop(ctx, queue, fn)
		}
	}
	w.mu.Unlock()

	// ── 周期任务：每个任务一个协程，与队列消费互不影响 ──
	w.startJobs(ctx)

	// ── Worker 心跳：写 Redis 存活标记，运行监控据此列出在位实例。
	// Redis 客户端缺失（测试桩）时是空操作。心跳绑定 Run 的 ctx：优雅退出
	// 在「停止取新消息」cancel() 那一步就停止并删键，之后最长 10 秒的排空
	// 窗口内实例已不在监控里——排空中的实例不再取新消息，这个监控口径是
	// 可接受的；健康端口失败路径在 Run 收尾时经 defer 停止并删键 ──
	hostname, _ := os.Hostname()
	stopBeat := workerbeat.Start(ctx, w.Redis, workerbeat.Info{
		InstanceID: idgen.NewID(),
		Hostname:   hostname,
		PID:        os.Getpid(),
		StartedAt:  time.Now(),
		Version:    healthVersion, // 与 /healthz 的版本同源
		Role:       workerbeat.RoleWorker,
	}, w.Logger.With().Str("infra", "workerbeat").Logger())
	defer stopBeat()

	// ── 等待退出信号 ──
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-healthErr:
		// 先停心跳并删自己的键，再关依赖：反过来删键会撞上已关闭的 Redis
		// 客户端而失败，键最长要等 45 秒 TTL 才消失，监控上出现幽灵实例
		// （如同机第二个 Worker 因 18091 端口冲突立刻退出时）。stopBeat 幂等
		stopBeat()
		w.Close()
		return err
	case <-sigCtx.Done():
		w.Logger.Info().Msg("收到退出信号，开始优雅退出：停止取新消息，等待在途消息处理完")
		// 1. 停止取新消息（cancel 使消费循环退出）
		cancel()
		// 2. 等待在途的周期任务运行收尾（最多 10 秒）
		w.waitJobs(10 * time.Second)
		// 3. 健康检查端口收尾
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		_ = w.healthSrv.Shutdown(shutdownCtx)
	}
	w.Logger.Info().Msg("Worker 已退出")
	return nil
}

// Close 释放依赖连接。失败落表的写入协程先收尾（尽力刷完队列，有上限），
// 之后才关数据库——反过来会让刷队列撞上已关闭的连接。
func (w *Worker) Close() {
	w.failures.Close()
	w.deps.close()
}

// concurrency 取某队列的配置消费并发数，未配置时默认 1。
func (w *Worker) concurrency(queue string) int {
	if n, ok := w.Cfg.Worker.QueueConcurrency[queue]; ok && n > 0 {
		return n
	}
	return 1
}

// ---- 周期任务 ----

// Job 是一个周期任务：由业务模块经 Definition.Jobs 返回，Worker 启动后
// 按间隔周期性触发。多实例部署时经 Redis 锁互斥（拿不到锁就跳过本轮）。
type Job struct {
	// Name 全局唯一，建议写成「模块.任务名」。
	Name string
	// Every 运行间隔，必须大于 0；测试里会配得很短。
	Every time.Duration
	// Timeout 单次运行的超时；不大于 0 时用默认值（间隔的一半，最少 5 秒）。
	Timeout time.Duration
	// Run 是任务体。返回错误记日志并落表（worker_failures，管理员运行监控
	// 可见）；ctx 在单次超时或进程退出时取消。
	Run func(ctx context.Context) error
	// CatchUp 为真时（长间隔任务，如每日整理）：启动时读 Redis 里的上次
	// 运行时间，读不到或已超过间隔就立即补跑（P2-2——否则 Worker 每次重启
	// 都把下一次触发推到整整一个间隔之后，间隔长的任务实际上永远轮不到）；
	// 未到期时等到期再进入固定周期。为假时保持原有的随机抖动加固定周期。
	CatchUp bool
}

// 周期任务的相关常量。
const (
	// jobInitialJitterCap 是随机初始延迟的上限：延迟在 [0, min(间隔, 1 分钟))
	// 之间随机，错开多个实例的启动时间。
	jobInitialJitterCap = time.Minute
	// jobLockTTLExtra 是互斥锁在单次超时之外追加的存活时间。
	jobLockTTLExtra = 30 * time.Second
	// jobDefaultMinTimeout 是默认超时的下限（间隔的一半不足 5 秒时取 5 秒）。
	jobDefaultMinTimeout = 5 * time.Second
	// jobLastRunTTLExtra 是上次运行时间在间隔之外的追加存活时间：停机超过
	// 这个时长后记录过期，重启后当作「该跑」。
	jobLastRunTTLExtra = jobLockTTLExtra
)

// jobShutdownWait 是优雅退出时等待在途任务运行的上限。用变量不用常量：
// 「任务不响应取消」的分支单测等不起 10 秒，测试进程在 TestMain 里
// 一次性调小（先于任何测试协程写定、之后只读，避免与活过用例的调度
// 协程构成数据竞争）。
var jobShutdownWait = 10 * time.Second

// jobUnlockScript 先比较锁值再删除：只释放自己那把锁，避免误删别人
// （自己超时后锁过期被别实例拿走时）的锁。
var jobUnlockScript = redis.NewScript(`
if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`)

// jobTimeout 换算单次运行的超时：未配置时取间隔的一半，最少 5 秒。
func jobTimeout(j Job) time.Duration {
	if j.Timeout > 0 {
		return j.Timeout
	}
	t := j.Every / 2
	if t < jobDefaultMinTimeout {
		t = jobDefaultMinTimeout
	}
	return t
}

// RegisterJob 的存储见上（w.jobs）；startJobs 在 Run 里启动全部任务协程。
// 拆成独立函数是为了让测试可以直接驱动调度（Run 还会占健康检查端口、
// 监听退出信号，单测里不可用）。
func (w *Worker) startJobs(ctx context.Context) {
	w.mu.Lock()
	jobs := append([]Job(nil), w.jobs...)
	w.mu.Unlock()
	for _, j := range jobs {
		go w.runJobLoop(ctx, j)
	}
}

// waitJobs 等待在途的周期任务运行收尾，最多等 max 时间（优雅退出用）。
func (w *Worker) waitJobs(max time.Duration) {
	done := make(chan struct{})
	go func() {
		w.jobWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(max):
		w.Logger.Warn().Dur("max", max).Msg("等待在途周期任务超时，放弃等待")
	}
}

// jobRunStatus 是一轮周期任务的结果分类，供调度循环决定日志策略。
type jobRunStatus int

const (
	jobRan        jobRunStatus = iota // 本轮运行了（成功或失败）
	jobSkipSelf                       // 本实例上一轮还没跑完，跳过
	jobSkipLocked                     // 其他实例持有任务锁，跳过
)

// jobSkipLogInterval 是「其他实例持有任务锁」跳过日志的限频间隔：锁被长占
// （如实例崩溃后等 TTL 过期）时每个 tick 都会跳过，Info 至多每分钟一条。
const jobSkipLogInterval = time.Minute

// runJobLoop 是单个周期任务的调度循环：先随机初始延迟错开多实例（补跑
// 任务按上次运行时间决定首个等待），之后按间隔周期性触发；单次运行的
// 超时、错误、panic 都只记日志，不影响后续轮次，也不影响其他任务。
func (w *Worker) runJobLoop(ctx context.Context, job Job) {
	log := w.Logger.With().Str("job", job.Name).Logger()

	jitterCap := minDuration(job.Every, jobInitialJitterCap)
	jitter := time.Duration(rand.Int64N(int64(jitterCap)))
	var firstWait time.Duration
	if job.CatchUp {
		// 补跑任务（P2-2）：读不到上次运行时间或已超过间隔 → 立即补跑；
		// 未到期 → 等到到期时刻再进入固定周期。多实例同时补跑由 Redis
		// 锁互斥，输家直接进入周期循环。
		last, known := w.jobLastRun(ctx, job)
		switch {
		case !known:
			firstWait = 0
			log.Info().Dur("every", job.Every).Msg("周期任务已启动，上次运行时间未知，立即补跑")
		case time.Since(last) >= job.Every:
			firstWait = 0
			log.Info().Dur("every", job.Every).Dur("since_last", time.Since(last)).Msg("周期任务已启动，已超过间隔，立即补跑")
		default:
			firstWait = job.Every - time.Since(last)
			log.Info().Dur("initial_delay", firstWait).Dur("every", job.Every).Msg("周期任务已启动")
		}
	} else {
		firstWait = jitter
		log.Info().Dur("initial_delay", jitter).Dur("every", job.Every).Msg("周期任务已启动")
	}

	// runOnce 执行一轮并统一处理跳过分类：到期首跑与周期 tick 共用同一个
	// 限频窗口（lastSkipLog），两轮紧挨着也不会重复刷「占锁跳过」的 Info。
	var lastSkipLog time.Time
	runOnce := func() {
		switch w.runJobOnce(ctx, job, log) {
		case jobSkipLocked:
			// 跳过日志限频：持续被别的实例占锁时避免每轮刷一条 Info
			if time.Since(lastSkipLog) >= jobSkipLogInterval {
				lastSkipLog = time.Now()
				log.Info().Msg("其他实例持有任务锁，跳过本轮")
			}
		case jobSkipSelf:
			log.Debug().Msg("本实例上一轮仍在运行，跳过本轮")
		}
	}

	if firstWait > 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(firstWait):
		}
		// 到期与取消同时就绪时可能先醒在这里：进程已决定退出，不再开新一轮
		if ctx.Err() != nil {
			return
		}
		if job.CatchUp {
			// 补跑任务等到期时刻：这一轮到期触发本身就是一次运行，先跑掉
			// 再进固定周期——此前版本等到期后直接开 ticker，首跑被推到再
			// 一个完整间隔之后（长间隔任务重启后要白等一倍间隔）
			runOnce()
		}
		// 非补跑任务的首次等待只是错峰抖动，抖动结束不对应任何到期时刻，
		// 不运行：保持既有行为，由固定周期开出第一轮
	} else {
		runOnce()
	}

	ticker := time.NewTicker(job.Every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		// tick 与取消同时就绪时可能先进到这里：进程已决定退出，不再开新一轮
		if ctx.Err() != nil {
			return
		}
		runOnce()
	}
}

// jobLastRunKey 是任务上次运行时间的 Redis 键。
func jobLastRunKey(job Job) string { return "job:lastrun:" + job.Name }

// jobLastRun 读任务的上次运行时间（补跑判定用）。Redis 客户端缺失、键
// 不存在或读取失败都返回 known=false——按「该跑」处理（P2-2）。
func (w *Worker) jobLastRun(ctx context.Context, job Job) (time.Time, bool) {
	if w.Redis == nil {
		return time.Time{}, false
	}
	val, err := w.Redis.Raw().Get(ctx, w.Redis.Key(jobLastRunKey(job))).Result()
	if err != nil {
		return time.Time{}, false
	}
	ms, err := strconv.ParseInt(val, 10, 64)
	if err != nil || ms <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(ms), true
}

// recordJobRun 记录任务本轮的运行时间（补跑判定用）。Redis 客户端缺失或
// 写失败只记日志：漏记的后果是重启后多跑一轮，不会漏跑。
func (w *Worker) recordJobRun(ctx context.Context, job Job, at time.Time, log zerolog.Logger) {
	if w.Redis == nil || !job.CatchUp {
		return
	}
	ttl := job.Every*2 + jobLastRunTTLExtra
	if err := w.Redis.Raw().Set(ctx, w.Redis.Key(jobLastRunKey(job)),
		strconv.FormatInt(at.UnixMilli(), 10), ttl).Err(); err != nil {
		log.Warn().Err(err).Msg("记录周期任务上次运行时间失败")
	}
}

// runJobOnce 执行一轮：同实例去重 → 抢 Redis 锁（拿不到跳过本轮）→
// 带超时运行 → 分类记录结果。运行在独立协程里执行，进程退出时最多等 10 秒；
// 互斥锁在「运行体真正返回（或放弃等待）之后」才释放——先前版本用 defer
// 在本函数返回时就放锁，退出等待分支下任务体还在跑，别的实例会在锁的
// 保护窗之外启动同一任务。
func (w *Worker) runJobOnce(ctx context.Context, job Job, log zerolog.Logger) jobRunStatus {
	// 同实例并发去重：上一轮还在运行（或退出等待中）时不开新一轮
	if _, busy := w.jobBusy.LoadOrStore(job.Name, struct{}{}); busy {
		return jobSkipSelf
	}
	defer w.jobBusy.Delete(job.Name)

	start := time.Now()
	log.Info().Msg("周期任务开始")

	release, locked, lockErr := w.acquireJobLock(ctx, job)
	if lockErr != nil {
		// Redis 不可用：照常运行并告警（单实例部署下没有影响）
		log.Warn().Err(lockErr).Msg("周期任务锁获取失败，本轮降级为无锁运行")
	} else if !locked {
		return jobSkipLocked
	}

	timeout := jobTimeout(job)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	done := make(chan error, 1)
	w.jobWG.Add(1)
	go func() {
		defer w.jobWG.Done()
		done <- w.safeJobRun(runCtx, job)
	}()

	select {
	case err := <-done:
		elapsed := time.Since(start)
		// 先记日志再触发落表：落表已改为异步有界队列，但仍应保证主诊断
		// 信息不被任何后续动作延迟
		switch {
		case err == nil:
			log.Info().Dur("elapsed", elapsed).Msg("周期任务结束")
		case errors.Is(err, context.DeadlineExceeded):
			log.Warn().Dur("timeout", timeout).Msg("周期任务运行超时，本轮终止")
		default:
			// 失败原因带底层 detail（如业务错误包着的 SQL 错误）：只含
			// 错误自身信息，不含请求参数或密钥值（见 failureDetail）
			log.Error().Err(err).Str("detail", failureDetail(err)).
				Dur("elapsed", elapsed).Msg("周期任务运行失败")
		}
		if err != nil {
			// 任务失败（含超时终止返回的 ctx 错误）落表供运行监控展示；
			// 异步有界队列，队列满即丢弃，绝不影响本轮结论与后续轮次
			w.failures.Record(ctx, failureKindJob, job.Name, err)
		}
	case <-ctx.Done():
		// 进程退出：进行中的运行最多等 10 秒（运行体自身的超时更短时以它为准）
		select {
		case err := <-done:
			log.Info().Err(err).Msg("周期任务在退出过程中收尾完成")
		case <-time.After(jobShutdownWait):
			log.Warn().Msg("等待周期任务收尾超时，放弃等待")
		}
	}
	if release != nil {
		release()
	}
	// 运行结束后记录时间（无论成败）：补跑任务以它判断重启后要不要立即
	// 补跑。失败的轮次也算「跑过」——周期循环本来就会按间隔再试。
	w.recordJobRun(ctx, job, time.Now(), log)
	return jobRan
}

// failureDetail 取出错误可进日志的底层原因：业务错误带 Detail()（如包在
// 里面的 SQL 错误），未知错误的文本经 errs.From 归一后也在 detail 里。
// 只含错误自身信息——周期任务与队列消息的失败日志都不带消息体或请求参数，
// 不含密码密钥值（仓库「日志只报字段名不报值」的既定做法）。
func failureDetail(err error) string {
	if err == nil {
		return ""
	}
	return errs.From(err).Detail()
}

// safeJobRun 兜住任务体的 panic：转成错误记录（含堆栈），不让协程带崩进程。
func (w *Worker) safeJobRun(ctx context.Context, job Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			w.Logger.Error().
				Str("job", job.Name).
				Str("panic", fmt.Sprint(r)).
				Str("stack", string(debug.Stack())).
				Msg("周期任务 panic，已按本轮失败处理")
			err = fmt.Errorf("周期任务 panic: %v", r)
		}
	}()
	if job.Run == nil {
		return nil
	}
	return job.Run(ctx)
}

// acquireJobLock 抢周期任务的互斥锁：SET NX PX，值用随机串；
// 释放时比较后再删除。Redis 客户端缺失返回「无锁照常运行」；
// Redis 故障同样放行（由调用方告警），多实例互斥只是尽力而为的优化。
func (w *Worker) acquireJobLock(ctx context.Context, job Job) (release func(), locked bool, err error) {
	if w.Redis == nil {
		return func() {}, true, nil
	}
	val, err := idgen.NewID(), error(nil)
	key := w.Redis.Key("job:lock:" + job.Name)
	ttl := jobTimeout(job) + jobLockTTLExtra
	ok, err := w.Redis.Raw().SetNX(ctx, key, val, ttl).Result()
	if err != nil {
		return func() {}, true, err
	}
	if !ok {
		return nil, false, nil
	}
	return func() {
		bctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = jobUnlockScript.Run(bctx, w.Redis.Raw(), []string{key}, val).Err()
	}, true, nil
}

// minDuration 取两个时长里较小的。
func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// maxRetryDeaths 是消息失败重试的轮数上限：x-death 里本队列的计数达到该值
// 后不再重回队列，转投死信队列。即最多重试 3 次（第 4 次失败进死信）。
const maxRetryDeaths = 3

// consumeLoop 是消费框架骨架：取 channel → 订阅队列 → 逐条投递处理器，
// 失败按 x-death 计数决定延迟重试或进死信队列；连接断开时退避重连。
// 业务模块只提供 ConsumerFunc。
func (w *Worker) consumeLoop(ctx context.Context, queue string, fn ConsumerFunc) {
	backoff := 2 * time.Second
	const maxBackoff = 30 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		ch, err := w.MQ.Channel()
		if err != nil {
			w.Logger.Warn().Err(err).Str("queue", queue).Msgf("获取 channel 失败，%s 后重试", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		backoff = 2 * time.Second

		deliveries, err := ch.Consume(queue, "", false, false, false, false, nil)
		if err != nil {
			w.Logger.Error().Err(err).Str("queue", queue).Msg("订阅队列失败")
			_ = ch.Close()
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			continue
		}
		w.Logger.Info().Str("queue", queue).Msg("开始消费队列")

		consuming := true
		for consuming {
			select {
			case <-ctx.Done():
				_ = ch.Close()
				return
			case d, ok := <-deliveries:
				if !ok {
					// channel 被关闭（连接断开），退回外层重连
					w.Logger.Warn().Str("queue", queue).Msg("投递通道关闭，准备重连")
					consuming = false
					break
				}
				w.dispatch(ctx, ch, queue, d, fn)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

// dispatch 投递一条消息：成功 ACK；失败（含 panic）按 x-death 计数走
// 延迟重试或死信。消费函数 panic 不能带崩进程——未 ACK 的消息经既有
// 重试/死信流程流转，否则毒消息重启后再投递再 panic，形成崩溃循环。
func (w *Worker) dispatch(ctx context.Context, ch *amqp.Channel, queue string, d amqp.Delivery, fn ConsumerFunc) {
	err := w.safeConsume(ctx, d, fn)
	if err == nil {
		_ = d.Ack(false)
		return
	}
	// 进程退出导致的取消不计失败：消息原样重回队列，等重启后的消费者重新
	// 处理——退出途中的「失败」不是业务处理失败，计进 x-death 会把正常消息
	// 稀里糊涂送进死信队列
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		_ = d.Nack(false, true)
		return
	}
	w.handleFailed(ctx, ch, queue, d, err)
}

// safeConsume 调用消费函数并兜住 panic：panic 转成错误进入重试/死信流程，
// 堆栈只进日志（含队列与消息 ID 定位）。
func (w *Worker) safeConsume(ctx context.Context, d amqp.Delivery, fn ConsumerFunc) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log := w.loggerFor("")
			log.Error().
				Str("message_id", d.MessageId).
				Str("panic", fmt.Sprint(r)).
				Str("stack", string(debug.Stack())).
				Msg("消费函数 panic，已按失败处理")
			err = fmt.Errorf("消费函数 panic: %v", r)
		}
	}()
	return fn(ctx, d)
}

// handleFailed 处理消费失败。不做立即重入（requeue 会导致毒消息无休止空转）：
// 计数未超限时 Nack 进本队列的死信交换机，由重试队列带延迟回到主队列，
// 每经一轮死信路径 RabbitMQ 就在 x-death 头里把计数加一；超过 maxRetryDeaths
// 次后把消息转投死信队列，等人工排查。
func (w *Worker) handleFailed(ctx context.Context, ch *amqp.Channel, queue string, d amqp.Delivery, cause error) {
	deaths := deathCount(d.Headers, queue)
	log := w.loggerFor(queue)
	// 失败原因带底层 detail（业务错误包着的根因，如 SQL 错误），不带你消息体
	// 或请求参数——只排障要用的错误自身信息进日志
	detail := failureDetail(cause)
	if deaths >= maxRetryDeaths {
		// 先记日志再落表（异步有界队列）：主诊断信息不被延迟。重试耗尽、
		// 准备转投死信才落表（同因重复失败由 upsert 合并），未耗尽的普通
		// 重试不记——每次失败都落表会把监控页刷满同因记录
		log.Error().Err(cause).Str("detail", detail).
			Str("message_id", d.MessageId).
			Int("deaths", deaths).Msg("消息重试超限，转投死信队列")
		w.failures.Record(ctx, failureKindConsumer, queue, cause)
		if err := publishToDLQ(ctx, ch, queue, d); err != nil {
			// 死信队列也写不进去（极罕见）：宁可重回队列再试，不丢消息
			_ = d.Nack(false, true)
			return
		}
		_ = d.Ack(false)
		return
	}
	log.Warn().Err(cause).Str("detail", detail).
		Str("message_id", d.MessageId).
		Int("deaths", deaths).Msg("消息处理失败，经重试队列延迟后重回队列")
	// requeue=false 进死信交换机 → 重试队列（带 TTL）→ 回主队列
	_ = d.Nack(false, false)
}

// loggerFor 给日志补上队列维度（单条消息处理路径里都会用到）。
func (w *Worker) loggerFor(queue string) zerolog.Logger {
	return w.Logger.With().Str("queue", queue).Logger()
}

// deathCount 从消息头 x-death 里取该队列已进入死信路径的次数。
// x-death 是 amqp.Table 列表，每项含来源队列名与计数；只统计本队列的条目，
// 因为重试队列的轮转也会写自己的条目，混加会虚高。
func deathCount(headers amqp.Table, queue string) int {
	entries, ok := headers["x-death"].([]any)
	if !ok {
		return 0
	}
	total := 0
	for _, e := range entries {
		t, ok := e.(amqp.Table)
		if !ok {
			continue
		}
		if q, _ := t["queue"].(string); q == queue {
			switch n := t["count"].(type) {
			case int64:
				total += int(n)
			case int:
				total += n
			case int32:
				total += int(n)
			}
		}
	}
	return total
}

// publishToDLQ 把毒消息原样转投本队列的死信队列（保留 body 与全部消息头，
// 包括 x-death 历史），随后由调用方 ACK 原消息。
func publishToDLQ(ctx context.Context, ch *amqp.Channel, queue string, d amqp.Delivery) error {
	headers := amqp.Table{}
	for k, v := range d.Headers {
		headers[k] = v
	}
	return ch.PublishWithContext(ctx, "", mqx.DeadLetterQueueName(queue), false, false, amqp.Publishing{
		ContentType:  d.ContentType,
		Body:         d.Body,
		Headers:      headers,
		MessageId:    d.MessageId,
		Timestamp:    time.Now(),
		DeliveryMode: amqp.Persistent,
	})
}
