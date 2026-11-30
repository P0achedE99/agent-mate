package monitor

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
)

// 分区采集的时间上限（契约：整个接口的耗时有上限，各分区单独预算）。
// 用变量不用常量：与 chat 模块 genTimeout 同一做法，测试缩短预算后才能
// 快速验证「超时分区报 error 且不拖垮整体」。**禁止并行用例修改**：本包
// 的用例是串行跑的，缩短预算的用例一律用 defer 恢复原值。
var (
	probeTimeout   = 3 * time.Second  // 服务探测的单项预算
	workerTimeout  = 3 * time.Second  // Worker 心跳读取
	queueTimeout   = 10 * time.Second // 与 mq.QueueStats 自己的整体预算对齐
	failureTimeout = 5 * time.Second  // 单个失败来源的查询
)

// 失败记录分区的契约口径：窗口 24 小时、每来源最多 50 条、合并后也截 50 条。
const (
	failureWindow = 24 * time.Hour
	windowHours   = 24
	failureLimit  = 50
)

// scopeInstance 是在途生成统计的口径标识：只统计处理本次请求的接口进程。
const scopeInstance = "instance"

// FailureSource 把一个失败上报器与它的中文类别名配对。类别名用于分区级
// error 里点名哪些来源没取到（Reporter 接口本身不带类别信息）。
type FailureSource struct {
	Label    string // 管理员可读的类别名，与各模块上报的 Kind 同文案
	Reporter opsmon.FailureReporter
}

// UserLabelLookup 是按 ID 批量取用户展示标签（邮箱）的只读窄接口
// （auth.Provider 的 LookupEmailsByIDs 同形）。未接线时 user_label 输出 null，
// 查询失败也不影响分区状态（只记日志）。
type UserLabelLookup interface {
	LookupEmailsByIDs(ctx context.Context, userIDs []string) (map[string]string, error)
}

// Deps 是服务依赖集合，经 NewService 显式注入；单测可以用假实现替换任何
// 一项。探测入口 / 队列 / 心跳未注入时按「未接线」呈现（分区 error），
// 不 panic。
type Deps struct {
	DBProber    HealthProber // 数据库健康探测
	RedisProber HealthProber // Redis 健康探测
	MQProber    HealthProber // 消息队列健康探测
	OSSProber   HealthProber // 对象存储健康探测
	Queues      QueueStatSource
	Workers     WorkerListSource
	Failures    []FailureSource
	Generations opsmon.GenerationStatser
	UserLabels  UserLabelLookup
	Version     string // 接口进程构建版本，与 /healthz 同源
	Logger      zerolog.Logger
}

// Service 是运行监控的采集与聚合服务（无状态，快照按请求现采）。
type Service struct {
	deps Deps
	log  zerolog.Logger
	// now 可在单测里替换的时钟（失败窗口的计算基准）。
	now func() time.Time
}

// NewService 构造服务。日志器统一带模块标签，与其他模块的日志口径一致。
func NewService(deps Deps) *Service {
	return &Service{
		deps: deps,
		log:  deps.Logger.With().Str("module", "monitor").Logger(),
		now:  time.Now,
	}
}

// Snapshot 并发采集五个分区并聚合成一次快照。分区互相独立：每个分区带
// 自己的超时预算与 panic 兜底，任何分区失败都不影响其它分区（契约：只有
// 鉴权失败才不是 200）。
func (s *Service) Snapshot(ctx context.Context) *Snapshot {
	out := &Snapshot{
		CollectedAt: s.now().UTC(),
		Version:     s.deps.Version,
	}
	var wg sync.WaitGroup
	wg.Add(5)
	go s.runPartition(&wg, ctx, "services", out.setServicesError,
		func(c context.Context) { s.collectServices(c, &out.Services) })
	go s.runPartition(&wg, ctx, "worker", out.setWorkerError,
		func(c context.Context) { s.collectWorker(c, &out.Worker) })
	go s.runPartition(&wg, ctx, "queues", out.setQueuesError,
		func(c context.Context) { s.collectQueues(c, &out.Queues) })
	go s.runPartition(&wg, ctx, "generations", out.setGenerationsError,
		func(c context.Context) { s.collectGenerations(c, &out.Generations) })
	go s.runPartition(&wg, ctx, "recent_failures", out.setFailuresError,
		func(c context.Context) { s.collectFailures(c, &out.RecentFailures) })
	wg.Wait()
	// generations 分区在契约里没有 error 字段：分区级失败的原因在这里补记
	if out.generationsErr != "" {
		s.log.Warn().Str("partition", "generations").Msg("在途生成分区采集失败: " + out.generationsErr)
	}
	return out
}

// runPartition 是分区采集的统一外壳：panic 兜底成该分区的 error 状态
// （中文说明，不含内部细节），其它分区不受影响。分区共享请求 ctx，各自
// 内部再按预算派生带超时的子 ctx。
func (s *Service) runPartition(wg *sync.WaitGroup, ctx context.Context, name string, setErr func(string), fn func(context.Context)) {
	defer wg.Done()
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Error().Str("partition", name).Msgf("运行监控分区采集出现异常: %v", rec)
			setErr("该分区采集出现异常，请稍后重试")
		}
	}()
	fn(ctx)
}

// strPtr 把非空串包成指针（空串保持 nil，JSON 输出 null）。
func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ---- 分区一：服务探测 ----

// serviceProbe 是服务探测分区里的一项探测（名称 + 探测入口）。
type serviceProbe struct {
	name string
	p    HealthProber
}

// collectServices 并发探测四个依赖，各带 3 秒预算并逐项计时。依赖不健康
// 只是 degraded（探测跑完且拿到结论）；error 只留给「探测本身没跑完」
// （分区级 panic，由 runPartition 兜底）。
func (s *Service) collectServices(ctx context.Context, out *ServicesDTO) {
	probes := []serviceProbe{
		{"database", s.deps.DBProber},
		{"redis", s.deps.RedisProber},
		{"rabbitmq", s.deps.MQProber},
		{"minio", s.deps.OSSProber},
	}
	items := make([]ServiceItem, len(probes))
	var wg sync.WaitGroup
	wg.Add(len(probes))
	for i, pr := range probes {
		go func(i int, pr serviceProbe) {
			defer wg.Done()
			item := ServiceItem{Name: pr.name}
			start := s.now()
			if pr.p == nil {
				// 未注入探测入口（如部分单测环境）：按不健康呈现，不给
				// 假的「健康」结论
				item.LatencyMS = s.elapsedMS(start)
				item.Message = "该依赖未接入健康探测"
				items[i] = item
				return
			}
			pctx, cancel := context.WithTimeout(ctx, probeTimeout)
			err := func() (err error) {
				defer func() {
					if rec := recover(); rec != nil {
						err = fmt.Errorf("探测出现异常: %v", rec)
					}
				}()
				return pr.p.HealthCheck(pctx)
			}()
			cancel()
			item.LatencyMS = s.elapsedMS(start)
			if err != nil {
				// 探测函数的原始错误可能带连接地址，只进日志；给管理员的
				// message 用笼统的中文说明（契约：不含连接地址与口令）
				s.log.Warn().Err(err).Str("service", pr.name).Msg("依赖健康探测未通过")
				item.Message = probeMessage(pr.name, err)
			} else {
				item.Healthy = true
			}
			items[i] = item
		}(i, pr)
	}
	wg.Wait()
	out.Items = items
	degraded := false
	for _, it := range items {
		if !it.Healthy {
			degraded = true
			break
		}
	}
	if degraded {
		out.Status = StatusServicesDegraded
	} else {
		out.Status = StatusServicesOK
	}
}

// elapsedMS 计算自 start 以来的毫秒数（下限 0，时钟回拨不出负数）。
func (s *Service) elapsedMS(start time.Time) int64 {
	ms := s.now().Sub(start).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

// probeMessage 给探测失败项的笼统中文说明：超时与其它失败分开表述，
// 不含探测函数返回的原始错误文本（可能带地址）。超时判定看错误链而不是
// 本层的 ctx：infra 各探测自带 2 秒内层超时，先于 3 秒预算触发，cancel
// 之后读 pctx.Err() 只能看到 Canceled，真正的超时会漏判成「探测失败」。
func probeMessage(name string, err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "探测超时"
	}
	switch name {
	case "database":
		return "数据库探测失败"
	case "redis":
		return "Redis 探测失败"
	case "rabbitmq":
		return "RabbitMQ 探测失败"
	case "minio":
		return "MinIO 探测失败"
	}
	return "依赖探测失败"
}

// setServicesError 是服务探测分区的分区级错误落点（panic 兜底用）。
func (s *Snapshot) setServicesError(msg string) {
	s.Services.Status = StatusServicesError
	s.Services.Error = strPtr(msg)
	s.Services.Items = []ServiceItem{}
}

// ---- 分区二：Worker 心跳 ----

// collectWorker 读仍在心跳期内的 Worker 实例。没有任何存活实例是 down
// （不算错误）；读不到心跳（Redis 不可用、未接线）才是 error。
func (s *Service) collectWorker(ctx context.Context, out *WorkerDTO) {
	out.StaleAfterS = workerbeatStaleAfterS()
	out.Instances = []WorkerInstance{}
	if s.deps.Workers == nil {
		out.Status = StatusWorkerErr
		out.Error = strPtr("Worker 心跳读取未接线")
		return
	}
	pctx, cancel := context.WithTimeout(ctx, workerTimeout)
	list, err := s.deps.Workers.List(pctx)
	cancel()
	if err != nil {
		// 心跳读自 Redis，错误文本可能带连接地址：只记日志
		s.log.Warn().Err(err).Msg("读取 Worker 心跳失败")
		out.Status = StatusWorkerErr
		out.Error = strPtr("Worker 心跳读取失败")
		return
	}
	if len(list) == 0 {
		out.Status = StatusWorkerDown
		return
	}
	out.Status = StatusWorkerOK
	instances := make([]WorkerInstance, 0, len(list))
	for _, in := range list {
		instances = append(instances, WorkerInstance{
			InstanceID:      in.Info.InstanceID,
			Hostname:        in.Info.Hostname,
			PID:             in.Info.PID,
			StartedAt:       in.Info.StartedAt,
			LastHeartbeatAt: in.LastHeartbeatAt,
			Version:         in.Info.Version,
		})
	}
	// 按 started_at 升序：最早启动的实例排最前，管理员先看到老实例
	sort.Slice(instances, func(a, b int) bool {
		if !instances[a].StartedAt.Equal(instances[b].StartedAt) {
			return instances[a].StartedAt.Before(instances[b].StartedAt)
		}
		return instances[a].InstanceID < instances[b].InstanceID
	})
	out.Instances = instances
}

// setWorkerError 是 Worker 心跳分区的分区级错误落点（panic 兜底用）。
func (s *Snapshot) setWorkerError(msg string) {
	s.Worker.Status = StatusWorkerErr
	s.Worker.Error = strPtr(msg)
	s.Worker.Instances = []WorkerInstance{}
}

// ---- 分区三：队列积压 ----

// collectQueues 取全部业务队列的积压统计。个别队列缺失（拓扑尚未声明）
// 或取数失败是 partial（取到的照常返回）；所有队列都带错误才是 error。
func (s *Service) collectQueues(ctx context.Context, out *QueuesDTO) {
	out.Items = []QueueItem{}
	if s.deps.Queues == nil {
		out.Status = StatusQueuesError
		out.Error = strPtr("队列积压统计未接线")
		return
	}
	pctx, cancel := context.WithTimeout(ctx, queueTimeout)
	stats := s.deps.Queues.QueueStats(pctx)
	cancel()
	items := make([]QueueItem, 0, len(stats))
	failed, missing := 0, 0
	// error 只留给「真取不到」：主队列 404 时 mq 同时置 Missing 与 Err，但
	// 那是拿到明确应答的「尚未声明」，不是整体取不到——全部缺失归 partial
	//（例如 Worker 从未在本环境运行过），不把管理员误导成 MQ 故障。
	allFailed := len(stats) > 0
	for _, st := range stats {
		item := QueueItem{
			Name:          st.Name,
			MessagesReady: st.MessagesReady,
			Consumers:     st.Consumers,
			Retry:         st.Retry,
			Dead:          st.Dead,
			Missing:       st.Missing,
		}
		if st.Err != "" {
			// Err 已是 mq 包给出的中文说明（不含连接串），原样透传
			item.Error = strPtr(st.Err)
		}
		if st.Missing {
			// 缺失拿到的是明确的 404 应答，不算「整体取不到」
			missing++
			allFailed = false
		} else if st.Err != "" {
			failed++
		} else {
			allFailed = false
		}
		items = append(items, item)
	}
	out.Items = items
	switch {
	case allFailed:
		out.Status = StatusQueuesError
		out.Error = strPtr("全部队列的状态没取到")
	case failed > 0 || missing > 0:
		out.Status = StatusQueuesPartial
		out.Error = strPtr(queuesPartialMessage(failed, missing))
	default:
		out.Status = StatusQueuesOK
	}
}

// queuesPartialMessage 拼装 partial 的中文说明：点名有几类问题。
func queuesPartialMessage(failed, missing int) string {
	var parts []string
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d 个队列取数失败", failed))
	}
	if missing > 0 {
		parts = append(parts, fmt.Sprintf("%d 个队列尚未声明（拓扑未建）", missing))
	}
	return strings.Join(parts, "，")
}

// setQueuesError 是队列分区的分区级错误落点（panic 兜底用）。
func (s *Snapshot) setQueuesError(msg string) {
	s.Queues.Status = StatusQueuesError
	s.Queues.Error = strPtr(msg)
	s.Queues.Items = []QueueItem{}
}

// ---- 分区四：在途对话生成 ----

// collectGenerations 取本接口进程的在途对话生成快照。契约没有分区级
// error 字段：未接线 / 异常只体现在 status 上，原因记日志。
func (s *Service) collectGenerations(ctx context.Context, out *GenerationsDTO) {
	out.Scope = scopeInstance
	if s.deps.Generations == nil {
		out.Status = StatusGenerationsError
		s.log.Warn().Msg("在途生成统计未接线（chat 服务未注入）")
		return
	}
	stats := s.deps.Generations.GenerationStats()
	out.Status = StatusGenerationsOK
	out.InFlight = stats.InFlight
	out.OldestStartedAt = stats.OldestStartedAt
}

// setGenerationsError 是在途生成分区的分区级错误落点（panic 兜底用）。
// 契约无 error 字段：原因暂存到未导出字段（不序列化），由 Snapshot 采集
// 结束后补记日志。
func (s *Snapshot) setGenerationsError(msg string) {
	s.Generations.Status = StatusGenerationsError
	s.generationsErr = msg
}

// ---- 分区五：最近失败 ----

// collectFailures 并发查询全部已接线的失败来源（各 5 秒预算），合并后按
// 失败时间倒序截 50 条。个别来源失败是 partial（取到的照常返回，error
// 点名来源）；全部失败或没有任何来源接线才是 error。
func (s *Service) collectFailures(ctx context.Context, out *FailuresDTO) {
	out.WindowHours = windowHours
	out.Items = []FailureItem{}
	if len(s.deps.Failures) == 0 {
		out.Status = StatusFailuresError
		out.Error = strPtr("没有接入任何失败记录来源")
		return
	}
	since := s.now().Add(-failureWindow)
	results := make([][]opsmon.Failure, len(s.deps.Failures))
	errs := make([]error, len(s.deps.Failures))
	var wg sync.WaitGroup
	wg.Add(len(s.deps.Failures))
	for i, src := range s.deps.Failures {
		go func(i int, src FailureSource) {
			defer wg.Done()
			defer func() {
				if rec := recover(); rec != nil {
					errs[i] = fmt.Errorf("来源 %s 取数出现异常: %v", src.Label, rec)
				}
			}()
			pctx, cancel := context.WithTimeout(ctx, failureTimeout)
			defer cancel()
			results[i], errs[i] = src.Reporter.RecentFailures(pctx, since, failureLimit)
		}(i, src)
	}
	wg.Wait()

	merged := make([]opsmon.Failure, 0, failureLimit)
	var failedLabels []string
	okSources := 0
	for i, src := range s.deps.Failures {
		if errs[i] != nil {
			failedLabels = append(failedLabels, src.Label)
			s.log.Warn().Err(errs[i]).Str("source", src.Label).Msg("失败记录来源取数失败")
			continue
		}
		okSources++
		merged = append(merged, results[i]...)
	}
	// 失败时间倒序；同刻按 ID 倒序保证输出稳定（跨来源并列时也能复现）
	sort.Slice(merged, func(a, b int) bool {
		if !merged[a].FailedAt.Equal(merged[b].FailedAt) {
			return merged[a].FailedAt.After(merged[b].FailedAt)
		}
		return merged[a].ID > merged[b].ID
	})
	if len(merged) > failureLimit {
		merged = merged[:failureLimit]
	}

	// 用户标签批量补齐：查不到 / 未接线 / 查询失败都只让标签为 null，
	// 不影响分区状态与已取到的记录
	labels := map[string]string{}
	if s.deps.UserLabels != nil && len(merged) > 0 {
		seen := make(map[string]struct{}, len(merged))
		ids := make([]string, 0, len(merged))
		for _, f := range merged {
			if f.UserID == "" {
				continue
			}
			if _, dup := seen[f.UserID]; dup {
				continue
			}
			seen[f.UserID] = struct{}{}
			ids = append(ids, f.UserID)
		}
		lctx, lcancel := context.WithTimeout(ctx, failureTimeout)
		if m, err := s.deps.UserLabels.LookupEmailsByIDs(lctx, ids); err == nil {
			labels = m
		} else {
			s.log.Warn().Err(err).Msg("失败记录的用户标签查询失败")
		}
		lcancel()
	}

	items := make([]FailureItem, 0, len(merged))
	for _, f := range merged {
		item := FailureItem{
			Source:       f.Source,
			ID:           f.ID,
			Kind:         f.Kind,
			UserID:       strPtr(f.UserID),
			UserLabel:    strPtr(labels[f.UserID]),
			ErrorMessage: opsmon.TruncateMessage(f.ErrorMessage, 300),
			FailedAt:     f.FailedAt,
		}
		items = append(items, item)
	}
	out.Items = items

	switch {
	case okSources == 0:
		out.Status = StatusFailuresError
		out.Error = strPtr("失败记录整体没取到：" + strings.Join(failedLabels, "、"))
	case len(failedLabels) > 0:
		out.Status = StatusFailuresPartial
		out.Error = strPtr(strings.Join(failedLabels, "、") + " 的失败记录没取到")
	default:
		out.Status = StatusFailuresOK
	}
}

// setFailuresError 是失败记录分区的分区级错误落点（panic 兜底用）。
func (s *Snapshot) setFailuresError(msg string) {
	s.RecentFailures.Status = StatusFailuresError
	s.RecentFailures.Error = strPtr(msg)
	s.RecentFailures.Items = []FailureItem{}
}
