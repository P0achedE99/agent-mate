package workerbeat

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 心跳包的单测（Redis 用打桩/不可达客户端，不连真实服务）与集成测试
// （AGENTMATE_TEST_REDIS_ADDR / _DB / _PASSWORD，未设置则跳过）。

// deadClient 是必然连不上的桩：原生客户端指向本机无监听的端口，
// 回环上连接被立即拒绝，所有操作快速失败。
type deadClient struct{ rdb *redis.Client }

func newDeadClient() *deadClient {
	return &deadClient{rdb: redis.NewClient(&redis.Options{
		Addr:        "127.0.0.1:1",
		DialTimeout: 500 * time.Millisecond,
		MaxRetries:  -1, // 不重试，让失败立刻暴露
	})}
}

func (d *deadClient) Key(k string) string { return "test:" + k }
func (d *deadClient) Raw() *redis.Client  { return d.rdb }

// waitUntil 轮询条件直到成立或超时（心跳写入是异步的，断言要等一等）。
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

// Redis 客户端为 nil：Start 是空操作，stop 随便调；List 返回中文错误。
func TestNilRedisIsNoop(t *testing.T) {
	stop := Start(context.Background(), nil, Info{StartedAt: time.Now()}, zerolog.Nop())
	if stop == nil {
		t.Fatal("Redis 为 nil 时 Start 也应返回可调用的 stop")
	}
	stop()
	stop() // 幂等

	if _, err := List(context.Background(), nil); err == nil {
		t.Fatal("Redis 为 nil 时 List 应返回错误")
	} else if !strings.Contains(err.Error(), "Redis") {
		t.Fatalf("错误信息应为中文并指明 Redis 不可用: %v", err)
	}
}

// 心跳载荷的 JSON 字段名与取值：键名是监控接口的解析契约，started_at
// 必须是可解析的 RFC3339。
func TestMarshalBeatFields(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	raw, err := marshalBeat(Info{
		InstanceID: "id-1",
		Hostname:   "host-a",
		PID:        4321,
		StartedAt:  started,
		Version:    "0.1.0",
		Role:       RoleWorker,
	})
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("载荷应是合法 JSON: %v", err)
	}
	if m["instance_id"] != "id-1" || m["hostname"] != "host-a" || m["pid"] != float64(4321) ||
		m["version"] != "0.1.0" || m["role"] != "worker" {
		t.Fatalf("字段取值不对: %v", m)
	}
	parsed, err := time.Parse(time.RFC3339, m["started_at"].(string))
	if err != nil {
		t.Fatalf("started_at 应为 RFC3339: %v (%v)", err, m["started_at"])
	}
	if !parsed.Equal(started) {
		t.Fatalf("started_at 应原样保留启动时刻: %v != %v", parsed, started)
	}
}

// 由剩余 TTL 反推心跳写入时刻：剩余满 TTL 时就是现在，剩余归零时是
// TTL 之前，线性内插。
func TestLastBeatAtMath(t *testing.T) {
	now := time.Now()
	if got := lastBeatAt(now, TTL); !got.Equal(now) {
		t.Fatalf("剩余满 TTL 应推回 now: %v != %v", got, now)
	}
	if got := lastBeatAt(now, 0); !got.Equal(now.Add(-TTL)) {
		t.Fatalf("剩余归零应推回 now-TTL: %v", got)
	}
	if got := lastBeatAt(now, TTL/2); !got.Equal(now.Add(-TTL / 2)) {
		t.Fatalf("剩余一半应推回 now-TTL/2: %v", got)
	}
}

// Redis 不可达：心跳循环只在启动时记一条 warn，之后静默重试不刷屏；
// stop 及时返回且可重复调用。
func TestHeartbeatOnDeadRedisWarnsOnce(t *testing.T) {
	stub := newDeadClient()
	t.Cleanup(func() { _ = stub.rdb.Close() })

	buf := &strings.Builder{}
	log := zerolog.New(buf)
	ctx, cancel := context.WithCancel(context.Background())
	stop := start(ctx, stub, Info{InstanceID: "dead-1", StartedAt: time.Now()}, log)

	waitUntil(t, 5*time.Second, func() bool {
		return strings.Contains(buf.String(), "心跳写入失败")
	})
	// 启动期首写失败记一条 warn；紧接着的写路径（这里靠 stop 触发清理）
	// 失败只记 debug，不再产生第二条 warn
	stop()
	stop()
	if n := strings.Count(buf.String(), `"level":"warn"`); n != 1 {
		t.Fatalf("Redis 不可达只应有一条 warn，实际 %d 条，日志: %s", n, buf.String())
	}
	// 循环已停：手动取消应立即可见（ctx 未被 stop 之外的东西占用）
	cancel()
}

// 启动后立刻停止：首写因 ctx 已取消而失败不算心跳失联，不记「之后按周期
// 静默重试」的误导性 warn。
func TestHeartbeatStartStoppedImmediatelyNoWarn(t *testing.T) {
	stub := newDeadClient()
	t.Cleanup(func() { _ = stub.rdb.Close() })

	buf := &strings.Builder{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 先取消再启动：首写必然因退出而失败
	stop := start(ctx, stub, Info{InstanceID: "dead-2", StartedAt: time.Now()}, zerolog.New(buf))
	stop()
	if strings.Contains(buf.String(), "心跳写入失败") {
		t.Fatalf("退出造成的首写失败不应记心跳失联 warn，日志: %s", buf.String())
	}
}

// 心跳写入健康状态机：只在状态翻转时打日志——首写失败一条 warn，持续失败
// 静默，恢复一条 info，再失败又一条 warn。
func TestBeatHealthLogsOnFlips(t *testing.T) {
	buf := &strings.Builder{}
	log := zerolog.New(buf)
	h := &beatHealth{}
	fail := errors.New("dial refused")

	h.record(false, fail, log) // 首写失败 → warn
	h.record(false, fail, log) // 持续失败 → 静默
	h.record(true, nil, log)   // 恢复 → info
	h.record(true, nil, log)   // 持续成功 → 静默
	h.record(false, fail, log) // 再失败 → warn

	warns := strings.Count(buf.String(), `"level":"warn"`)
	infos := strings.Count(buf.String(), `"level":"info"`)
	if warns != 2 {
		t.Fatalf("两次失败各应记一条 warn，实际 %d 条，日志: %s", warns, buf.String())
	}
	if infos != 1 {
		t.Fatalf("恢复应恰好记一条 info，实际 %d 条，日志: %s", infos, buf.String())
	}
}

// Redis 不可达：List 返回中文错误而不是 panic 或空列表假成功。
func TestListOnDeadRedisReturnsChineseError(t *testing.T) {
	stub := newDeadClient()
	t.Cleanup(func() { _ = stub.rdb.Close() })
	if _, err := list(context.Background(), stub); err == nil {
		t.Fatal("Redis 不可达时 List 应返回错误")
	} else if !strings.Contains(err.Error(), "扫描") {
		t.Fatalf("错误信息应为中文: %v", err)
	}
}

// 真实 Redis：启动即写；两个实例都能列出（含 InstanceID/Role 缺省兜底）；
// 键 TTL 在 (0, TTL] 内；last_heartbeat_at 落在合理区间；stop 删除自己的键
// 且幂等。
func TestRealRedisHeartbeatLifecycle(t *testing.T) {
	addr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过心跳集成测试")
	}
	host, port, _ := strings.Cut(addr, ":")
	portNum := 0
	for _, ch := range port {
		if ch >= '0' && ch <= '9' {
			portNum = portNum*10 + int(ch-'0')
		}
	}
	dbNum, _ := strconv.Atoi(os.Getenv("AGENTMATE_TEST_REDIS_DB"))
	rdb, err := redisx.New(config.RedisConfig{
		Host: host, Port: portNum,
		Password:  os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"),
		DB:        dbNum,
		KeyPrefix: "wbeattest:" + idgen.NewID()[:8] + ":",
	})
	if err != nil {
		t.Fatalf("连接 Redis 失败: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })

	ctx := context.Background()
	started := time.Now()
	id1 := idgen.NewID()
	stop1 := Start(ctx, rdb, Info{
		InstanceID: id1,
		Hostname:   "beat-host-1",
		PID:        4321,
		StartedAt:  started,
		Version:    "test-0.0.0",
		Role:       RoleWorker,
	}, zerolog.Nop())
	stop2 := Start(ctx, rdb, Info{StartedAt: started}, zerolog.Nop()) // 身份字段由 Start 兜底

	// 启动即写第一次：很快列到两个实例
	var got []Instance
	waitUntil(t, 5*time.Second, func() bool {
		got, err = List(ctx, rdb)
		return err == nil && len(got) == 2
	})
	if err != nil {
		t.Fatalf("列出实例失败: %v", err)
	}
	byID := make(map[string]Instance, len(got))
	for _, inst := range got {
		byID[inst.InstanceID] = inst
	}
	full, ok := byID[id1]
	if !ok {
		t.Fatalf("应列到实例 %s: %+v", id1, got)
	}
	if full.Hostname != "beat-host-1" || full.PID != 4321 || full.Version != "test-0.0.0" || full.Role != RoleWorker {
		t.Fatalf("实例身份字段不对: %+v", full.Info)
	}
	// RFC3339 只到秒：启动时刻允许 2 秒误差
	if d := full.StartedAt.Sub(started); d > 2*time.Second || d < -2*time.Second {
		t.Fatalf("started_at 反解析偏差过大: %v vs %v", full.StartedAt, started)
	}
	now := time.Now()
	if !full.LastHeartbeatAt.Before(now.Add(2*time.Second)) || !full.LastHeartbeatAt.After(now.Add(-TTL)) {
		t.Fatalf("last_heartbeat_at 应落在 (now-TTL, now) 内: %v (now=%v)", full.LastHeartbeatAt, now)
	}
	for _, inst := range got {
		if inst.InstanceID == "" {
			t.Fatal("兜底生成的实例 ID 不应为空")
		}
		if inst.Role != RoleWorker {
			t.Fatalf("未填 Role 时应兜底为 worker: %+v", inst.Info)
		}
	}

	// 键的 TTL 在 (0, TTL] 内
	ttl, err := rdb.Raw().TTL(ctx, rdb.Key(heartbeatKeyPrefix+id1)).Result()
	if err != nil || ttl <= 0 || ttl > TTL {
		t.Fatalf("心跳键 TTL 应在 (0, %s] 内，实际 %v (err=%v)", TTL, ttl, err)
	}

	// stop 删除自己的键且幂等；另一实例不受影响
	stop1()
	stop1()
	if n, _ := rdb.Raw().Exists(ctx, rdb.Key(heartbeatKeyPrefix+id1)).Result(); n != 0 {
		t.Fatal("stop 后自己的心跳键应已删除")
	}
	waitUntil(t, 2*time.Second, func() bool {
		got, err = List(ctx, rdb)
		return err == nil && len(got) == 1
	})
	if err != nil {
		t.Fatalf("停掉一个实例后应只剩一个: %v (%+v)", err, got)
	}
	stop2()
	waitUntil(t, 2*time.Second, func() bool {
		got, err = List(ctx, rdb)
		return err == nil && len(got) == 0
	})
	if err != nil {
		t.Fatalf("全部停止后应列不到实例: %v (%+v)", err, got)
	}

	// 外来键应被跳过而不是拖垮整份列表：非心跳 JSON、缺实例 ID 的 JSON、
	// 未设过期的任意值（TTL=-1），都只是「不在位」而不是真实错误
	foreign := map[string][]byte{
		"stranger": []byte("not-json"),
		"halfbeat": []byte(`{"hostname":"x"}`),
	}
	t.Cleanup(func() {
		keys := make([]string, 0, len(foreign))
		for name := range foreign {
			keys = append(keys, rdb.Key(heartbeatKeyPrefix+name))
		}
		_ = rdb.Raw().Del(ctx, keys...).Err()
	})
	for name, val := range foreign {
		if err := rdb.Raw().Set(ctx, rdb.Key(heartbeatKeyPrefix+name), val, 0).Err(); err != nil {
			t.Fatalf("写入外来键 %s 失败: %v", name, err)
		}
	}
	got, err = List(ctx, rdb)
	if err != nil {
		t.Fatalf("外来键不应让 List 报错: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("外来键应被跳过，实际列出: %+v", got)
	}
}
