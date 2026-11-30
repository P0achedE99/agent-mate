package app

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 长间隔任务在重启后的补跑（P2-2）：上次运行时间存 Redis；启动时读不到
// 或已超过间隔 → 立即补跑；未到期 → 等到期再进入固定周期。

// newCatchupRedis 连真实 Redis（隔离用独立的 DB 3 与随机前缀），未设置
// 环境变量时返回 nil（调用方跳过）。
func newCatchupRedis(t *testing.T) *redisx.Client {
	t.Helper()
	addr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过补跑集成测试")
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
		Password: os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"),
		DB:       3,
		// uuid v7 的前 8 个字符是毫秒时间戳的高位（约 65 秒内不变），
		// 同一轮测试里的用例会拿到相同前缀、读到彼此的「上次运行时间」；
		// 整段 UUID 去掉连字符才真正唯一
		KeyPrefix: "jobcatchup:" + strings.ReplaceAll(idgen.NewID(), "-", "") + ":",
	})
	if err != nil {
		t.Fatalf("连接 Redis 失败: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

// TestJobCatchUpRunsAfterRestartLongDowntime 重启后已超过间隔：立即补跑
// （模拟 Worker 停机超过一个间隔后启动，整理不再等满一整个间隔）。
func TestJobCatchUpRunsAfterRestartLongDowntime(t *testing.T) {
	rdb := newCatchupRedis(t)
	w := newJobTestWorker(nil)
	w.deps.Redis = rdb
	w.Cfg = &config.Config{}

	var runs atomic.Int64
	w.RegisterJob(Job{
		Name:    "tidy.daily",
		Every:   300 * time.Millisecond,
		CatchUp: true,
		Run: func(ctx context.Context) error {
			runs.Add(1)
			return nil
		},
	})

	// 预写上次运行时间 = 2 个间隔之前（模拟长时间停机）
	ctx := context.Background()
	old := time.Now().Add(-2 * w.jobs[0].Every)
	if err := rdb.Raw().Set(ctx, rdb.Key(jobLastRunKey(w.jobs[0])),
		strconv.FormatInt(old.UnixMilli(), 10), time.Hour).Err(); err != nil {
		t.Fatal(err)
	}

	w.startJobs(ctx)
	waitUntil(t, 2*time.Second, func() bool { return runs.Load() >= 1 })
	// 补跑后上次运行时间应被刷新
	got, err := rdb.Raw().Get(ctx, rdb.Key(jobLastRunKey(w.jobs[0]))).Result()
	if err != nil {
		t.Fatalf("补跑后应记录上次运行时间: %v", err)
	}
	ms, _ := strconv.ParseInt(got, 10, 64)
	if time.Since(time.UnixMilli(ms)) > time.Minute {
		t.Fatalf("上次运行时间应为刚才: %s", got)
	}
}

// TestJobCatchUpWaitsWhenFresh 重启发生在间隔之内：不立即跑，等到期才
// 进入固定周期。
func TestJobCatchUpWaitsWhenFresh(t *testing.T) {
	rdb := newCatchupRedis(t)
	w := newJobTestWorker(nil)
	w.deps.Redis = rdb
	w.Cfg = &config.Config{}

	var runs atomic.Int64
	const every = 400 * time.Millisecond
	w.RegisterJob(Job{
		Name:    "tidy.daily",
		Every:   every,
		CatchUp: true,
		Run: func(ctx context.Context) error {
			runs.Add(1)
			return nil
		},
	})

	// 上次运行就在刚才（间隔的 1/10 之前）：应等 remaining 再跑
	ctx := context.Background()
	recent := time.Now().Add(-every / 10)
	if err := rdb.Raw().Set(ctx, rdb.Key(jobLastRunKey(w.jobs[0])),
		strconv.FormatInt(recent.UnixMilli(), 10), time.Hour).Err(); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	w.startJobs(ctx)
	time.Sleep(every / 3)
	if runs.Load() != 0 {
		t.Fatalf("未到期不应立即补跑，已跑 %d 次", runs.Load())
	}
	waitUntil(t, 2*time.Second, func() bool { return runs.Load() >= 1 })
	if elapsed := time.Since(start); elapsed < every/2 {
		t.Fatalf("应等到期后才跑（间隔 %s），实际 %s", every, elapsed)
	}
}

// TestJobCatchUpWhenNoLastRun 读不到上次运行时间（键不存在，或 Redis 客户端
// 缺失）就当作「该跑」：立即补跑。
func TestJobCatchUpWhenNoLastRun(t *testing.T) {
	// 键不存在（真实 Redis）
	if rdb := newCatchupRedis(t); rdb != nil {
		w := newJobTestWorker(nil)
		w.deps.Redis = rdb
		var runs atomic.Int64
		w.RegisterJob(Job{
			Name:    "tidy.daily",
			Every:   time.Hour,
			CatchUp: true,
			Run: func(ctx context.Context) error {
				runs.Add(1)
				return nil
			},
		})
		w.startJobs(context.Background())
		waitUntil(t, 2*time.Second, func() bool { return runs.Load() >= 1 })
	}

	// Redis 客户端缺失：同样立即补跑（无锁运行）
	w := newJobTestWorker(&bytes.Buffer{})
	var runs atomic.Int64
	w.RegisterJob(Job{
		Name:    "tidy.daily",
		Every:   time.Hour,
		CatchUp: true,
		Run: func(ctx context.Context) error {
			runs.Add(1)
			return nil
		},
	})
	w.startJobs(context.Background())
	waitUntil(t, 2*time.Second, func() bool { return runs.Load() >= 1 })
}
