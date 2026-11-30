package chat

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
)

// newWatchRedisService 构造只接 Redis 的服务（停止标记观察用，不碰数据库）。
// Redis 不可达时返回 nil（调用方跳过）。
func newWatchRedisService(t *testing.T) *Service {
	t.Helper()
	addr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过停止标记观察用例")
	}
	var portNum int
	_, _ = fmtSscanfPort(addr, &portNum)
	host := addr[:strings.LastIndexByte(addr, ':')]
	rdb, err := redisx.New(config.RedisConfig{Host: host, Port: portNum})
	if err != nil {
		t.Skipf("Redis 不可达，跳过停止标记观察用例: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	svc := NewService(nil, nil, nil, nil, nil, rdb, nil, nil, nil, zerolog.Nop(), nil)
	if svc.redis == nil {
		t.Skip("Redis 未接线")
	}
	return svc
}

func fmtSscanfPort(addr string, out *int) (int, error) {
	return fmt.Sscanf(addr[strings.LastIndexByte(addr, ':')+1:], "%d", out)
}

// TestWatchStopMarkerExitOnRunCtxCancel（P1-2）：runCtx 取消（runGeneration
// 返回时 defer cancel）后轮询协程退出——不再有 Redis GET，无泄漏。
func TestWatchStopMarkerExitOnRunCtxCancel(t *testing.T) {
	svc := newWatchRedisService(t)
	if svc == nil {
		return
	}
	act := &activeGen{conversationID: "watch-cancel", stop: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := svc.watchStopMarker(ctx, act, "watch-cancel")
	cancel()
	select {
	case <-done:
		// 协程已退出
	case <-time.After(2 * time.Second):
		t.Fatal("runCtx 取消后 2 秒内轮询协程未退出（泄漏）")
	}
}

// TestWatchStopMarkerStopsViaMarker（P1-2 交互式覆盖）：交互式生成的
// runCtx 恒非 nil，跨实例写入的停止标记同样会被轮询到并触发停止。
func TestWatchStopMarkerStopsViaMarker(t *testing.T) {
	svc := newWatchRedisService(t)
	if svc == nil {
		return
	}
	convID := "watch-marker-conv"
	// 直接写标记（模拟另一实例的注销 / 清空流程）
	bctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	svc.redis.Raw().Set(bctx, svc.redis.Key(genStopKey(convID)), "1", stopMarkerTTL)
	cancel()
	if !svc.stopMarked(context.Background(), convID) {
		t.Fatal("写入后立即读取停止标记失败（写读不一致）")
	}
	t.Cleanup(func() {
		bctx, bcancel := context.WithTimeout(context.Background(), 3*time.Second)
		svc.redis.Raw().Del(bctx, svc.redis.Key(genStopKey(convID)))
		bcancel()
	})

	act := &activeGen{conversationID: convID, stop: make(chan struct{})}
	// 生产路径里 act 先经 actives.register 登记，stopByConversation 按
	// 会话 ID 找到它；测试照同一顺序登记
	if !svc.actives.register(act) {
		t.Fatal("登记在途生成失败")
	}
	done := svc.watchStopMarker(context.Background(), act, convID)
	deadline := time.Now().Add(12 * time.Second) // 轮询间隔 5 秒
	for time.Now().Before(deadline) {
		select {
		case <-act.stop:
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("触发停止后协程未退出")
			}
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatal("12 秒内停止标记未被轮询到")
}
