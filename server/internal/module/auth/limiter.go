package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
)

// 限流口径（简报指定）：
//   - 登录失败：同一「IP+邮箱」15 分钟窗口内失败超过 limiterMaxAttempts 次
//     返回 429。
//   - 刷新：续期是正常高频操作（页面每次打开/刷新都会续期一次），按设备计、
//     额度放宽到 limiterRefreshDeviceMax 次/15 分钟；同一出口 IP 下的多台
//     设备互不影响。
//   - 刷新的非法令牌：解析失败的请求按 IP 另设宽额度 limiterRefreshIPMax
//     次/15 分钟，防暴力撞令牌，且不与正常设备的桶共用。
const (
	limiterMaxAttempts      = 10  // 登录失败 / 改密尝试
	limiterRefreshDeviceMax = 30  // 刷新按设备
	limiterRefreshIPMax     = 100 // 刷新的非法令牌按 IP
	limiterWindow           = 15 * time.Minute
)

// 限流桶的类别标识。
const (
	kindLogin  = "login"
	kindRefrIP = "refresh_ip" // 刷新的非法令牌（解析失败），按 IP
)

// AttemptLimiter 是登录/注册/刷新的尝试限流抽象。Redis 实现（见下）用 Lua
// 脚本原子完成「计数、首次设置过期、返回计数」：查询与计数合并为一步，
// 并发提交无法突破额度，也不再有「计数成功但设置过期失败导致桶永不过期」
// 的路径。bucket 由调用方按桶类型组装；limit 是同一窗口内该桶的额度。
type AttemptLimiter interface {
	// Attempt 原子地「计数并判定」：返回本次尝试是否在限额内。
	Attempt(ctx context.Context, bucket string, limit int) (bool, error)
	// Peek 只查不计数（登录入口的预检：登录按失败次数计，预检不能算尝试）。
	Peek(ctx context.Context, bucket string, limit int) (bool, error)
	// Record 只计数一次（登录失败后的计数口）。
	Record(ctx context.Context, bucket string) error
	// Release 回退一次计数（成功登录/改密后归还预占的尝试名额）：
	// 计数减一但不低于 0，保留剩余 TTL；键不存在时是空操作。
	Release(ctx context.Context, bucket string) error
}

// limiterScript 原子完成 INCR + 首次 EXPIRE，返回计数。
var limiterScript = goredis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], tonumber(ARGV[1]))
end
return n
`)

// releaseScript 原子回退一次计数：键不存在直接返回（不得凭空造出不过期的
// 计数桶）；减到负数说明计数与回退错位（如多次回退），钳到 0 并保留剩余 TTL。
var releaseScript = goredis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 0 then
  return 0
end
local n = redis.call('DECR', KEYS[1])
if n < 0 then
  redis.call('SET', KEYS[1], 0, 'KEEPTTL')
  n = 0
end
return n
`)

// redisLimiter 是 AttemptLimiter 的 Redis 实现。
type redisLimiter struct {
	rdb *redisx.Client
}

// newLimiter 构造限流器；redis 客户端由装配层注入（nil 表示不限流，仅测试）。
func newLimiter(rdb *redisx.Client) AttemptLimiter {
	if rdb == nil {
		return nil
	}
	return &redisLimiter{rdb: rdb}
}

// limiterBucket 组装登录的限流桶标识：类别 + IP + 邮箱哈希。
// 邮箱先哈希再进 key，避免明文邮箱（含敏感字符）直接出现在 Redis 键里。
func limiterBucket(kind, ip, email string) string {
	return fmt.Sprintf("authrl:%s:%s:%s", kind, ip, sha256Hex(email))
}

// refreshDeviceBucket 刷新令牌按设备计的桶标识（令牌声明里的 did）。
func refreshDeviceBucket(deviceID string) string {
	return fmt.Sprintf("authrl:refresh:device:%s", deviceID)
}

// refreshIPBucket 刷新令牌解析失败时按 IP 计的桶标识。
func refreshIPBucket(ip string) string {
	return fmt.Sprintf("authrl:refresh:ip:%s", ip)
}

// passwordChangeBucket 改密尝试限流的桶标识：按用户 ID（改密接口要求已登录），
// 与登录/注册的「IP+邮箱」桶分开，额度不互相挤占。
func passwordChangeBucket(userID string) string {
	return fmt.Sprintf("authrl:pwd:%s", userID)
}

// preferencesBucket 偏好修改尝试限流的桶标识：按用户 ID（接口要求已登录），
// 与改密桶分开，额度不互相挤占。
func preferencesBucket(userID string) string {
	return fmt.Sprintf("authrl:pref:%s", userID)
}

// key 拼上统一的 Redis 前缀（配置 redis.key_prefix，如 am:）。
func (l *redisLimiter) key(bucket string) string { return l.rdb.Key(bucket) }

// Attempt 实现 AttemptLimiter（原子计数并判定）。
func (l *redisLimiter) Attempt(ctx context.Context, bucket string, limit int) (bool, error) {
	n, err := limiterScript.Run(ctx, l.rdb.Raw(), []string{l.key(bucket)},
		limiterWindow.Milliseconds()).Int64()
	if err != nil {
		return false, err
	}
	return n <= int64(limit), nil
}

// Peek 实现 AttemptLimiter（只查不计数）。键不存在（redis.Nil）视为放行；
// 其他错误原样上抛——由 service 层降级到进程内限流器，绝不静默放行
// （Redis 故障时登录预检若恒放行，撞库不受限）。
func (l *redisLimiter) Peek(ctx context.Context, bucket string, limit int) (bool, error) {
	n, err := l.rdb.Raw().Get(ctx, l.key(bucket)).Uint64()
	if err != nil {
		if errors.Is(err, goredis.Nil) {
			return true, nil
		}
		return false, err
	}
	return n < uint64(limit), nil
}

// Record 实现 AttemptLimiter（只计数一次）。
func (l *redisLimiter) Record(ctx context.Context, bucket string) error {
	_, err := limiterScript.Run(ctx, l.rdb.Raw(), []string{l.key(bucket)},
		limiterWindow.Milliseconds()).Int64()
	return err
}

// Release 实现 AttemptLimiter（回退一次计数，钳到 0，保留剩余 TTL）。
func (l *redisLimiter) Release(ctx context.Context, bucket string) error {
	_, err := releaseScript.Run(ctx, l.rdb.Raw(), []string{l.key(bucket)}).Int64()
	return err
}

// ---- 进程内降级限流：Redis 故障期间保住暴力破解防护 ----

// memoryBucket 是进程内降级限流的桶：窗口起点即首次计数时间。
type memoryBucket struct {
	count     int
	expiresAt time.Time
}

// memoryLimiter 是 AttemptLimiter 的进程内实现：限流器故障时由 service 层
// 降级使用。只保本进程视角的保守限制（多实例部署时上限按实例数摊），窗口
// 与 Redis 版一致；故障恢复后由 service 层自动切回 Redis。
type memoryLimiter struct {
	mu      sync.Mutex
	buckets map[string]*memoryBucket
}

func newMemoryLimiter() *memoryLimiter {
	return &memoryLimiter{buckets: map[string]*memoryBucket{}}
}

// memorySweepThreshold 触发过期桶清理的条数：降级可能持续很久，桶只增不清
// 会把进程内存慢慢吃掉；超过阈值时顺手把已过期的桶清掉（机会式清理，
// 不用后台协程，也避免了锁的复杂度）。
const memorySweepThreshold = 4096

// sweepLocked 清掉已过期的桶，返回清理条数。调用方须已持有 m.mu。
func (m *memoryLimiter) sweepLocked(now time.Time) int {
	removed := 0
	for k, b := range m.buckets {
		if !now.Before(b.expiresAt) {
			delete(m.buckets, k)
			removed++
		}
	}
	return removed
}

// next 返回计数后的桶：首次计数设置窗口过期，过期后整桶重置。
func (m *memoryLimiter) next(bucket string) *memoryBucket {
	now := time.Now()
	if len(m.buckets) >= memorySweepThreshold {
		m.sweepLocked(now)
	}
	b, ok := m.buckets[bucket]
	if !ok || !now.Before(b.expiresAt) {
		b = &memoryBucket{count: 0, expiresAt: now.Add(limiterWindow)}
		m.buckets[bucket] = b
	}
	b.count++
	return b
}

// Attempt 实现 AttemptLimiter。
func (m *memoryLimiter) Attempt(_ context.Context, bucket string, limit int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.next(bucket).count <= limit, nil
}

// Peek 实现 AttemptLimiter。
func (m *memoryLimiter) Peek(_ context.Context, bucket string, limit int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.buckets[bucket]
	if !ok || !time.Now().Before(b.expiresAt) {
		return true, nil
	}
	return b.count < limit, nil
}

// Record 实现 AttemptLimiter。
func (m *memoryLimiter) Record(_ context.Context, bucket string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next(bucket)
	return nil
}

// Release 实现 AttemptLimiter（回退一次计数，钳到 0；键不存在是空操作）。
func (m *memoryLimiter) Release(_ context.Context, bucket string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.buckets[bucket]
	if !ok {
		return nil
	}
	if b.count > 0 {
		b.count--
	}
	return nil
}
