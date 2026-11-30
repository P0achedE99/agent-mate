// Package workerbeat 维护 Worker 实例在 Redis 里的心跳（存活标记）：
// 每个 Worker 实例周期性把身份信息写进带 TTL 的键，实例崩溃后键随 TTL
// 自然消失，不需要显式下线流程；运行监控经 List 列出当前在位的实例。
// 心跳是尽力而为的旁路数据：任何失败都不影响消费主流程，也不刷屏。
package workerbeat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 心跳节奏与键的存活时间。两者是对外契约的一部分（监控接口把它们展示给
// 管理员）；TTL 必须明显大于周期——连续错过几次心跳才判死，单次写入失败
// 不会误杀实例。判断实例是否过期的阈值由调用方从 TTL 取，不另设常量。
const (
	// Interval 是两次心跳写入的间隔。
	Interval = 15 * time.Second
	// TTL 是心跳键的存活时间；实例停止心跳后最多 TTL 即从监控里消失。
	TTL = 45 * time.Second
)

// RoleWorker 是 Worker 实例在心跳里的角色标识（多进程部署时区分角色用）。
const RoleWorker = "worker"

// heartbeatKeyPrefix 是心跳键的业务前缀；实际 Redis 键还要经
// redisx.Client.Key 拼上部署级统一前缀。
const heartbeatKeyPrefix = "worker:heartbeat:"

const (
	// writeTimeout 是单次心跳写入的超时：远小于 Interval，慢 Redis 不会把
	// 心跳循环拖成背靠背连写。
	writeTimeout = 5 * time.Second
	// cleanupTimeout 是退出时删除自己心跳键的超时：清理失败有 TTL 兜底，
	// 不值得久等（与周期任务锁释放的 3 秒同一口径）。
	cleanupTimeout = 3 * time.Second
	// scanBatchSize 是 SCAN 的每批提示值：实例数很少，一批通常就能扫完。
	scanBatchSize = 100
)

// Client 是心跳所需的最小 Redis 能力，*redisx.Client 天然满足。
// 收窄成接口只为测试打桩（本仓库没有 miniredis），业务侧仍直接传
// *redisx.Client。key 一律经 Key() 加统一前缀，操作走 Raw() 原生客户端。
type Client interface {
	Key(k string) string
	Raw() *redis.Client
}

// Info 是一个 Worker 实例的静态身份，随每次心跳原样写入。
type Info struct {
	InstanceID string    // 实例 ID（UUID v7，进程每次启动新生成；为空时 Start 自动生成）
	Hostname   string    // 主机名
	PID        int       // 进程号
	StartedAt  time.Time // 进程启动时刻（写入时转 UTC 的 RFC3339）
	Version    string    // 构建版本（与 /healthz 的 version 同源）
	Role       string    // 角色标识，固定 worker（为空时 Start 填 RoleWorker）
}

// beat 是写入 Redis 的心跳载荷（JSON）。started_at 用 RFC3339 字符串，
// 与 /healthz 的时间口径一致。
type beat struct {
	InstanceID string `json:"instance_id"`
	Hostname   string `json:"hostname"`
	PID        int    `json:"pid"`
	StartedAt  string `json:"started_at"` // RFC3339
	Version    string `json:"version"`
	Role       string `json:"role"`
}

// Instance 是监控视角下的一个在位实例：静态身份加推算出的最近心跳时刻。
type Instance struct {
	Info
	// LastHeartbeatAt 是本次心跳的推算写入时刻：now - (TTL - 剩余TTL)。
	// 心跳载荷本身不带写入时间，用剩余 TTL 反推可以免掉写读两端的时钟差。
	LastHeartbeatAt time.Time
}

// errNotHeartbeat 标记键不是有效的心跳记录（值不是心跳 JSON、缺实例 ID、
// 或读取途中过期/未设过期）：跳过即可，不算故障。真实错误（Redis 访问
// 失败等）会由 List 原样上抛，让监控显示「读不到心跳」而不是误报掉线。
var errNotHeartbeat = errors.New("不是有效的心跳键")

// Start 启动心跳循环：立即写第一次，之后每 Interval 写一次（SET 带 EX，
// 键随 TTL 自动过期）。Redis 客户端为 nil 时（如无 Redis 的测试环境）是
// 空操作；Redis 不可用时只在启动时记一条 warn，之后静默按周期重试——键的
// TTL 保证短暂断连只让实例短暂「消失」，不值得反复告警。返回的 stop 停止
// 循环并尽力删除自己的心跳键（删除失败只记 debug，TTL 兜底）；父 ctx 取消
// 同样生效。重复调用 stop 是安全的。
func Start(ctx context.Context, r *redisx.Client, info Info, log zerolog.Logger) func() {
	if r == nil {
		// 接口桩判断不出的裸 nil 在这里挡掉（参数是具体指针类型，nil 判断是准确的）
		return func() {}
	}
	return start(ctx, r, info, log)
}

// start 是 Start 的实现体，参数收窄成接口便于测试打桩。
func start(ctx context.Context, r Client, info Info, log zerolog.Logger) func() {
	if info.InstanceID == "" {
		info.InstanceID = idgen.NewID()
	}
	if info.Role == "" {
		info.Role = RoleWorker
	}
	payload, err := marshalBeat(info)
	if err != nil {
		// 纯字符串与整数字段的 JSON 序列化不会失败；真失败属编程错误，
		// 心跳无法继续，放弃启动而不带崩调用方
		log.Error().Err(err).Msg("心跳载荷序列化失败，心跳未启动")
		return func() {}
	}
	key := r.Key(heartbeatKeyPrefix + info.InstanceID)

	runCtx, cancel := context.WithCancel(ctx)
	health := &beatHealth{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// 启动后立即写第一次，实例刚起来就出现在监控里
		writeBeat(runCtx, r, key, payload, log, health)
		ticker := time.NewTicker(Interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				cleanup(r, key, log)
				return
			case <-ticker.C:
				writeBeat(runCtx, r, key, payload, log, health)
			}
		}
	}()

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancel()
			// 等循环退出（含键清理）再返回：调用方紧接着关 Redis 连接时，
			// 清理不会撞上已关闭的客户端
			<-done
		})
	}
}

// marshalBeat 把实例身份编成心跳载荷。StartedAt 统一转 UTC，
// 解析端无需处理时区偏移差异。
func marshalBeat(info Info) ([]byte, error) {
	return json.Marshal(beat{
		InstanceID: info.InstanceID,
		Hostname:   info.Hostname,
		PID:        info.PID,
		StartedAt:  info.StartedAt.UTC().Format(time.RFC3339),
		Version:    info.Version,
		Role:       info.Role,
	})
}

// beatHealth 记录最近一次心跳写入结果：只在状态翻转时打日志——首写失败
// 或「成功转失败」记一条 warn（运维需要知道心跳没跑起来），恢复记一条
// info 留痕迹；Redis 持续故障时不刷屏，每轮失败文案毫无增量信息。
type beatHealth struct {
	mu     sync.Mutex
	seen   bool // 已记录过第一轮结果
	lastOK bool
}

func (h *beatHealth) record(ok bool, err error, log zerolog.Logger) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.seen {
		h.seen, h.lastOK = true, ok
		if !ok {
			log.Warn().Err(err).Msg("Worker 心跳写入失败，之后按周期静默重试")
		}
		return
	}
	switch {
	case ok && !h.lastOK:
		log.Info().Msg("Worker 心跳已恢复写入")
	case !ok && h.lastOK:
		log.Warn().Err(err).Msg("Worker 心跳写入失败，之后按周期静默重试")
	}
	h.lastOK = ok
}

// writeBeat 写一次心跳（SET 带 EX：TTL 一到键自动消失，崩溃实例无需下线
// 流程）。成败经 beatHealth 只在状态翻转时打日志；退出流程取消 ctx 造成
// 的失败不记录——循环马上就要退出，打「之后按周期静默重试」是误导，键有
// TTL 兜底。
func writeBeat(ctx context.Context, r Client, key string, payload []byte, log zerolog.Logger, h *beatHealth) {
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	err := r.Raw().Set(wctx, key, payload, TTL).Err()
	if err != nil && ctx.Err() != nil {
		return
	}
	h.record(err == nil, err, log)
}

// cleanup 删除自己的心跳键。此时循环 ctx 已取消，得用全新的短超时 ctx；
// 失败只记 debug：键的 TTL 最多 TTL 秒后兜底过期，不值得告警。
func cleanup(r Client, key string, log zerolog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	if err := r.Raw().Del(ctx, key).Err(); err != nil {
		log.Debug().Err(err).Msg("清理心跳键失败，等待 TTL 过期兜底")
	}
}

// List 用 SCAN（绝不用 KEYS，避免阻塞 Redis）按前缀列出仍在 TTL 窗口内的
// 实例，每项带由剩余 TTL 反推的最近心跳时刻。非心跳键（前缀撞上别的东西、
// 载荷不是我们的格式、读取途中恰好过期）跳过该项，不影响整份列表；Redis
// 访问失败是真实错误，返回错误让监控显示「读不到心跳」而不是误报成掉线。
func List(ctx context.Context, r *redisx.Client) ([]Instance, error) {
	if r == nil {
		return nil, errors.New("Redis 客户端不可用，无法列出 Worker 实例")
	}
	return list(ctx, r)
}

// list 是 List 的实现体，参数收窄成接口便于测试打桩。
func list(ctx context.Context, r Client) ([]Instance, error) {
	rdb := r.Raw()
	pattern := r.Key(heartbeatKeyPrefix + "*")
	var out []Instance
	seen := make(map[string]struct{}) // SCAN 在扩容迁移期间可能重复返回同一个键
	var cursor uint64
	for {
		keys, next, err := rdb.Scan(ctx, cursor, pattern, scanBatchSize).Result()
		if err != nil {
			return nil, fmt.Errorf("扫描 Worker 心跳键失败: %w", err)
		}
		for _, key := range keys {
			inst, err := loadInstance(ctx, rdb, key)
			if errors.Is(err, errNotHeartbeat) {
				continue // 不是有效心跳记录：跳过，不拖垮整份列表
			}
			if err != nil {
				return nil, fmt.Errorf("读取 Worker 心跳失败: %w", err)
			}
			if _, dup := seen[inst.InstanceID]; dup {
				continue
			}
			seen[inst.InstanceID] = struct{}{}
			out = append(out, inst)
		}
		if next == 0 {
			return out, nil
		}
		cursor = next
	}
}

// loadInstance 读取单个心跳键并还原实例信息。返回 errNotHeartbeat 表示
// 该键只是不在位（跳过）；其余错误表示 Redis 访问出了问题（上抛）。
// GET 与 TTL 是两次独立请求，之间键可能恰好过期（TTL 返回 -2）或意外
// 未设过期（-1），都按不在位处理。
func loadInstance(ctx context.Context, rdb *redis.Client, key string) (Instance, error) {
	val, err := rdb.Get(ctx, key).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			// SCAN 与 GET 之间键恰好过期：不在位，不是故障
			return Instance{}, errNotHeartbeat
		}
		return Instance{}, err // Redis 访问失败：真实错误
	}
	var b beat
	if err := json.Unmarshal([]byte(val), &b); err != nil || b.InstanceID == "" {
		// 前缀命中的外来键（或被篡改的内容）：不是心跳键
		return Instance{}, errNotHeartbeat
	}
	ttl, err := rdb.TTL(ctx, key).Result()
	if err != nil {
		return Instance{}, err // 访问失败：真实错误
	}
	if ttl <= 0 {
		return Instance{}, errNotHeartbeat // 已过期（-2）或意外未设过期（-1）
	}
	startedAt, err := time.Parse(time.RFC3339, b.StartedAt)
	if err != nil {
		// 载荷不是我们的心跳格式：当外来键处理
		return Instance{}, errNotHeartbeat
	}
	return Instance{
		Info: Info{
			InstanceID: b.InstanceID,
			Hostname:   b.Hostname,
			PID:        b.PID,
			StartedAt:  startedAt,
			Version:    b.Version,
			Role:       b.Role,
		},
		LastHeartbeatAt: lastBeatAt(time.Now(), ttl),
	}, nil
}

// lastBeatAt 由键的剩余 TTL 反推最近一次心跳的写入时刻：
// 剩余 = TTL - (now - 写入时刻) → 写入时刻 = now - (TTL - 剩余)。
func lastBeatAt(now time.Time, remaining time.Duration) time.Time {
	return now.Add(-TTL + remaining)
}
