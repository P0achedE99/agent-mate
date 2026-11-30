package accountdata

import (
	"context"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
)

// 高危操作的限速口径（简报指定：参照登录接口的做法，每用户每小时若干次）。
// 三个操作各有独立桶，互不挤占额度；窗口固定 1 小时。导出要全库扫描且
// 生成大文件，额度最小；清空对话与注销不可逆，额度同样收紧。
const (
	limiterWindow = time.Hour
	exportLimit   = 4 // 导出：次/小时/用户
	clearLimit    = 6 // 清空对话：次/小时/用户
	deleteLimit   = 4 // 注销：次/小时/用户
	// maxPurgeAttempts 是注销清理的重投上限：队列框架对单条消息最多重试
	// 3 次，之后由兜底扫描重投（每轮扫描推进若干次 attempts），扫描按
	// attempts 指数退避（120s × 2^min(attempts,3)，经 LEAST 封顶 10 分钟）。
	// 60 次 ≈ 十几轮扫描 ≈ 一到两个小时的下游故障窗口；超限进死信队列并
	// 打终局 Error 日志，留给人工排查。
	maxPurgeAttempts = 60
)

// RateLimiter 是高危操作的尝试限流抽象。Redis 实现用 Lua 脚本原子完成
// 「计数、首次设置过期、判定」，与认证模块登录限流同一套做法。
type RateLimiter interface {
	// Attempt 原子地计数并判定，返回本次尝试是否在限额内。
	Attempt(ctx context.Context, bucket string, limit int) (bool, error)
}

// limiterScript 原子完成 INCR + 首次 PEXPIRE（窗口从第一次尝试起算）。
var limiterScript = goredis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], tonumber(ARGV[1]))
end
return n
`)

// redisLimiter 是 RateLimiter 的 Redis 实现。
type redisLimiter struct{ rdb *redisx.Client }

// NewRateLimiter 构造限流器；rdb 为 nil 时返回 nil（仅测试：不限流）。
func NewRateLimiter(rdb *redisx.Client) RateLimiter {
	if rdb == nil {
		return nil
	}
	return &redisLimiter{rdb: rdb}
}

// Attempt 实现 RateLimiter。
func (l *redisLimiter) Attempt(ctx context.Context, bucket string, limit int) (bool, error) {
	n, err := limiterScript.Run(ctx, l.rdb.Raw(), []string{l.rdb.Key(bucket)},
		limiterWindow.Milliseconds()).Int64()
	if err != nil {
		return false, err
	}
	return n <= int64(limit), nil
}

// ---- 进程内降级限流：限流器故障时保住暴力尝试防护 ----

// memoryLimiter 是进程内的保守降级实现（多实例部署时上限按实例数摊），
// 窗口与 Redis 版一致；结构与认证模块的降级器同一做法。
type memoryLimiter struct {
	mu      sync.Mutex
	buckets map[string]*memoryBucket
}

type memoryBucket struct {
	count     int
	expiresAt time.Time
}

func newMemoryLimiter() *memoryLimiter {
	return &memoryLimiter{buckets: map[string]*memoryBucket{}}
}

// Attempt 实现 RateLimiter。桶过期整桶重置；桶数只增不减在这里可接受：
// 降级是暂态，桶规模以「每用户每小时 3 类操作」为上界。
func (m *memoryLimiter) Attempt(_ context.Context, bucket string, limit int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	b, ok := m.buckets[bucket]
	if !ok || !now.Before(b.expiresAt) {
		b = &memoryBucket{expiresAt: now.Add(limiterWindow)}
		m.buckets[bucket] = b
	}
	b.count++
	return b.count <= limit, nil
}
