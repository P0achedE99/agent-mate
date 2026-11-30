package automation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// redisHitCounter 把 redisx.Client 适配成 HitCounter（与 registry 的适配器
// 同一套 INCR + 过期语义；本包测试不能引用 registry，这里内联一份）。
type redisHitCounter struct{ inner *redisx.Client }

func (c redisHitCounter) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	k := c.inner.Key(key)
	n, err := c.inner.Raw().Incr(ctx, k).Result()
	if err != nil {
		return 0, err
	}
	if n == 1 {
		if err := c.inner.Raw().Expire(ctx, k, ttl).Err(); err != nil {
			return n, err
		}
	}
	return n, nil
}

// integration_ratelimit_test.go：入站触发的原子限流在真实 Redis + 真实
// PostgreSQL 上的并发用例——并发请求同时打到计数器上也不超额（修复前
// 「先计数后插入」在并发下会被绕过）。环境变量：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55432/<专用测试库>?sslmode=disable'
//	AGENTMATE_TEST_REDIS_ADDR='127.0.0.1:56380'   （用独立的库号 15，键带随机前缀）
//	  go test ./internal/module/automation -run TestRealInboundRateLimit
func setupRateLimitEnv(t *testing.T) (*gorm.DB, *redisx.Client) {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过并发入站限流集成测试")
	}
	addr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过需要 Redis 的并发入站限流测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	prefix := "t" + idgen.NewID() + ":"
	rdb, err := redisx.New(config.RedisConfig{
		Host:     strings.Split(addr, ":")[0],
		Port:     portOf(addr),
		Password: os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"),
		DB:       15, KeyPrefix: prefix, // 独立库号 + 随机前缀，不污染别人的数据
	})
	if err != nil {
		t.Fatalf("连接测试 Redis 失败: %v", err)
	}
	t.Cleanup(func() {
		// 只清本用例前缀的键
		raw := rdb.Raw()
		ctx := context.Background()
		iter := raw.Scan(ctx, 0, rdb.Key("*"), 1000).Iterator()
		for iter.Next(ctx) {
			_ = raw.Del(ctx, iter.Val()).Err()
		}
		_ = rdb.Close()
	})
	return db, rdb
}

// portOf 拆出地址里的端口（缺省 6379）。
func portOf(addr string) int {
	p := strings.Split(addr, ":")
	if len(p) < 2 {
		return 6379
	}
	n, err := strconv.Atoi(p[1])
	if err != nil {
		return 6379
	}
	return n
}

// TestRealInboundRateLimitConcurrent 并发入站触发不超额：同一自动化在
// 一小时窗口内的原子计数上限（30）在 60 个并发请求下不被突破。
func TestRealInboundRateLimitConcurrent(t *testing.T) {
	db, rdb := setupRateLimitEnv(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	a := intAutomation(userID, "limit-"+idgen.NewID())
	a.Trigger = TriggerColumn{Type: TriggerWebhook}
	a.NextRunAt = nil
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("写入自动化失败: %v", err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, userID, a.ID) })

	svc := NewService(repo, testCodec, &fakePublisher{}, zerolog.Nop())
	svc.SetHitCounter(redisHitCounter{inner: rdb})
	svc.setNow(func() time.Time { return time.Now() })

	// 创建即返回令牌；直接从库里取哈希对应的明文拿不到——重新走 Create
	// 的产物不可复现，这里经 RotateToken 拿一枚新令牌
	rot, err := svc.RotateToken(ctx, userID, a.ID)
	if err != nil {
		t.Fatalf("轮换令牌失败: %v", err)
	}
	token := rot.WebhookToken

	const total = webhookHourlyLimit * 2 // 60 个并发请求
	var wg sync.WaitGroup
	accepted := make([]string, total) // 接受的记运行 ID
	var mu sync.Mutex
	start := make(chan struct{})
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			<-start
			run, err := svc.TriggerWebhook(ctx, token, json.RawMessage(`{"n":1}`))
			if err != nil {
				return // 被限流的请求（429）
			}
			mu.Lock()
			accepted[slot] = run.ID
			mu.Unlock()
		}(i)
	}
	close(start)
	wg.Wait()

	passed := 0
	for _, id := range accepted {
		if id != "" {
			passed++
		}
	}
	if passed > webhookHourlyLimit {
		t.Fatalf("并发下不得突破每小时 %d 次的上限，实际放行 %d 次", webhookHourlyLimit, passed)
	}
	if passed == 0 {
		t.Fatal("前 webhookHourlyLimit 次应放行（用例自身的正确性）")
	}
	// 数据库里真正落库的运行记录与放行数一致
	var created int64
	if err := db.Model(&AutomationRun{}).
		Where("automation_id = ? AND trigger_type = ?", a.ID, RunTriggerWebhook).
		Count(&created).Error; err != nil {
		t.Fatalf("统计运行记录失败: %v", err)
	}
	if created != int64(passed) {
		t.Fatalf("落库运行数应与放行数一致: %d != %d", created, passed)
	}
}

// TestRealRequeueWebhookPayloadRestored 补投路径端到端（真实 Redis 缓存）：
// webhook 运行入队时 payload 存进 Redis，补投消息不带 payload，消费者从
// 缓存取回后照常执行——修复前补投的 webhook 运行丢 payload，以裸 prompt
// 执行并记 success。
func TestRealRequeueWebhookPayloadRestored(t *testing.T) {
	db, rdb := setupRateLimitEnv(t)
	repo := NewRepo(db)
	ctx := context.Background()
	userID := idgen.NewID()
	a := intAutomation(userID, "requeue-"+idgen.NewID())
	a.Trigger = TriggerColumn{Type: TriggerWebhook}
	a.NextRunAt = nil
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("写入自动化失败: %v", err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteCascade(ctx, userID, a.ID) })

	svc := NewService(repo, testCodec, &fakePublisher{}, zerolog.Nop())
	svc.SetPayloadCache(automationPayloadCacheAdapter{inner: rdb})
	svc.SetHitCounter(redisHitCounter{inner: rdb})
	runner := &fakeRunner{out: RunOutput{Status: RunOutcomeCompleted, Content: "补投输出", ConversationID: idgen.NewID()}}
	svc.SetRunner(runner)

	// 入站触发：payload 随消息发布并存进补投缓存
	rot, err := svc.RotateToken(ctx, userID, a.ID)
	if err != nil {
		t.Fatalf("轮换令牌失败: %v", err)
	}
	run, err := svc.TriggerWebhook(ctx, rot.WebhookToken, json.RawMessage(`{"event":"requeue-me"}`))
	if err != nil {
		t.Fatalf("入站触发失败: %v", err)
	}

	// 消费补投消息（不带 payload，与 requeueStale 发布的形状一致）
	msg, _ := json.Marshal(RunMessage{
		RunID:        run.ID,
		AutomationID: a.ID,
		UserID:       userID,
		TriggerType:  RunTriggerWebhook,
	})
	if err := svc.HandleRunDelivery(ctx, msg); err != nil {
		t.Fatalf("消费补投消息失败: %v", err)
	}
	if len(runner.in) != 1 {
		t.Fatalf("应执行一次无头运行，得到 %d", len(runner.in))
	}
	if !strings.Contains(runner.in[0].Prompt, "requeue-me") {
		t.Fatal("补投的 webhook 运行应从 Redis 取回 payload")
	}
	// 取回后缓存已清理
	got, err := rdb.Raw().Get(ctx, rdb.Key(payloadKey(run.ID))).Bytes()
	if err == nil || len(got) != 0 {
		t.Fatalf("取回后缓存键应被删除: %s %v", got, err)
	}
	// 运行记录 success 且带输出
	stored, err := repo.GetRun(ctx, run.ID)
	if err != nil || stored == nil || stored.Status != RunStatusSuccess {
		t.Fatalf("补投运行应成功: %+v %v", stored, err)
	}
}

// automationPayloadCacheAdapter 把 redisx.Client 适配成 PayloadCache（与
// registry 的适配器同一套语义；本包测试不能引用 registry，内联一份）。
type automationPayloadCacheAdapter struct{ inner *redisx.Client }

func (c automationPayloadCacheAdapter) Save(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return c.inner.Raw().Set(ctx, c.inner.Key(key), value, ttl).Err()
}

func (c automationPayloadCacheAdapter) Load(ctx context.Context, key string) ([]byte, error) {
	raw, err := c.inner.Raw().Get(ctx, c.inner.Key(key)).Bytes()
	if err != nil {
		if errors.Is(err, goredis.Nil) {
			return nil, nil
		}
		return nil, err
	}
	return raw, nil
}

func (c automationPayloadCacheAdapter) Delete(ctx context.Context, key string) error {
	return c.inner.Raw().Del(ctx, c.inner.Key(key)).Err()
}
