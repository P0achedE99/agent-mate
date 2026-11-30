// 公开接口的 IP 限流：沿用登录接口那套「Redis Lua 原子计数 + 进程内降级」
// 的做法，桶独立（sharerl: 前缀），不与登录限流互相挤占额度。
package share

import (
	"context"
	"fmt"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 限流口径：按客户端 IP，每分钟 60 次（简报指定）。
const (
	ipRateLimit   = 60
	ipRateWindow  = time.Minute
	bucketKindKey = "sharerl:public" // 桶前缀：share 公开读取专用
)

// IPLimiter 是公开读取的尝试型限流抽象：Allow 返回 nil 表示放行，
// 超限返回可被 errs.ErrRateLimited 识别的业务错误。
type IPLimiter interface {
	Allow(ctx context.Context, ip string) error
}

// ipLimiterScript 与登录限流同款：原子完成 INCR + 首次 EXPIRE，返回计数。
// 查询与计数合并为一步，并发请求无法突破额度。
var ipLimiterScript = goredis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], tonumber(ARGV[1]))
end
return n
`)

// NewIPLimiter 构造公开接口的 IP 限流器：Redis 计数，Redis 故障时降级为
// 进程内保守限流（与登录接口的降级口径一致），恢复后自动切回。
// redis 客户端由装配层注入；nil 表示不限流（仅测试）。
func NewIPLimiter(rdb *redisx.Client) IPLimiter {
	if rdb == nil {
		return nil
	}
	return &ipLimiter{rdb: rdb, fallback: newMemoryIPLimiter()}
}

// ipLimiter 是 IPLimiter 的 Redis 实现，内含进程内降级器。
type ipLimiter struct {
	rdb      *redisx.Client
	fallback *memoryIPLimiter
}

// ipBucket 组装桶标识：类别 + IP。IP 里可能含敏感字符（IPv6 冒号等），
// 直接拼 key 无泄露风险，但统一格式便于排查。
func ipBucket(ip string) string {
	return fmt.Sprintf("%s:%s", bucketKindKey, ip)
}

// Allow 实现 IPLimiter：超限返回 errs.ErrRateLimited（429，由 service 层
// 原样上抛）。Redis 故障时降级到进程内桶；降级器也失败才放行，不因限流
// 组件故障拖垮公开读取。
func (l *ipLimiter) Allow(ctx context.Context, ip string) error {
	n, err := ipLimiterScript.Run(ctx, l.rdb.Raw(), []string{l.rdb.Key(ipBucket(ip))},
		ipRateWindow.Milliseconds()).Int64()
	if err != nil {
		return l.fallback.allow(ip)
	}
	if n > int64(ipRateLimit) {
		return errs.ErrRateLimited
	}
	return nil
}

// memoryBucket 是进程内降级限流的桶：窗口起点即首次计数时间。
type memoryBucket struct {
	count     int
	expiresAt time.Time
}

// memoryIPLimiter 是进程内降级限流器：只保本进程视角的保守限制（多实例
// 部署时上限按实例数摊），窗口与 Redis 版一致。
type memoryIPLimiter struct {
	mu      sync.Mutex
	buckets map[string]*memoryBucket
}

func newMemoryIPLimiter() *memoryIPLimiter {
	return &memoryIPLimiter{buckets: map[string]*memoryBucket{}}
}

// memorySweepThreshold 触发过期桶清理的条数：降级可能持续很久，桶只增不清
// 会把进程内存慢慢吃掉；超过阈值时顺手清掉已过期的桶（机会式清理，不用
// 后台协程，也避免了锁的复杂度）。
const memorySweepThreshold = 4096

// allow 计数并判定：首次计数设置窗口过期，过期后整桶重置。
func (m *memoryIPLimiter) allow(ip string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if len(m.buckets) >= memorySweepThreshold {
		for k, b := range m.buckets {
			if !now.Before(b.expiresAt) {
				delete(m.buckets, k)
			}
		}
	}
	b, ok := m.buckets[ip]
	if !ok || !now.Before(b.expiresAt) {
		b = &memoryBucket{count: 0, expiresAt: now.Add(ipRateWindow)}
		m.buckets[ip] = b
	}
	b.count++
	if b.count > ipRateLimit {
		return errs.ErrRateLimited
	}
	return nil
}
