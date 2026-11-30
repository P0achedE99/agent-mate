package auth

import (
	"context"
	"net/http"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 集成测试：刷新令牌的限流口径，走真实 Redis（AGENTMATE_TEST_PG_DSN +
// AGENTMATE_TEST_REDIS_ADDR，未设置则跳过）。
// 覆盖三点：同一 IP 下两台设备互不影响；单台设备超过额度返回 429；
// 非法令牌按 IP 限流且不影响正常设备。限流键在用例开头已被统一清理，
// 连续多次运行互不影响。

// itRefresh 发一次刷新请求，返回 (HTTP 状态码, 响应壳)。
func (e *itestEnv) itRefresh(refreshToken string) (int, iEnv) {
	e.t.Helper()
	return e.doJSON(http.MethodPost, "/api/v1/auth/token/refresh",
		map[string]any{"refresh_token": refreshToken}, "")
}

func TestIntegrationRefreshRateLimit(t *testing.T) {
	e := newItestEnv(t)
	if e.rdb == nil {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过限流集成测试")
	}
	e.bootstrapAdmin()
	email := e.itestEmail("refrlimit")
	e.createUser(email)
	// 同一 IP（固定测试 IP）登录两台设备
	var status int
	var env iEnv
	// 两台都用 android：刷新经请求体送令牌（web 设备的令牌在 Cookie 里）
	deviceA := e.login(email, "刷新限流-设备一", "android")
	mobile := e.login(email, "刷新限流-设备二", "android")

	// 设备一连续刷新：额度内全部成功（每次轮换，始终用最新令牌）
	tok := deviceA.Token.RefreshToken
	for i := 0; i < limiterRefreshDeviceMax; i++ {
		status, env = e.itRefresh(tok)
		if status != http.StatusOK || env.Code != errs.CodeOK {
			t.Fatalf("设备一第 %d 次刷新（额度内）应成功，得到 HTTP %d code %d message %s",
				i+1, status, env.Code, env.Message)
		}
		var p iTokenPair
		e.decode(env, &p)
		tok = p.RefreshToken
	}
	// 超过设备额度 → 429
	status, env = e.itRefresh(tok)
	if status != http.StatusTooManyRequests || env.Code != errs.ErrRateLimited.Code {
		t.Fatalf("设备一超额度应 429/%d，得到 HTTP %d code %d",
			errs.ErrRateLimited.Code, status, env.Code)
	}
	// 同一 IP 的设备二不受影响
	status, env = e.itRefresh(mobile.Token.RefreshToken)
	if status != http.StatusOK {
		t.Fatalf("同一 IP 下另一台设备不应被限流: HTTP %d code %d message %s",
			status, env.Code, env.Message)
	}
	var p2 iTokenPair
	e.decode(env, &p2)

	// 非法令牌按 IP 限流：额度内 401
	for i := 0; i < limiterRefreshIPMax; i++ {
		status, _ = e.itRefresh("garbage-token")
		if status != http.StatusUnauthorized {
			t.Fatalf("非法令牌额度内应 401，第 %d 次得到 %d", i+1, status)
		}
	}
	// 超过 IP 额度 → 429
	status, env = e.itRefresh("garbage-token")
	if status != http.StatusTooManyRequests {
		t.Fatalf("非法令牌超 IP 额度应 429，得到 %d", status)
	}
	// 正常设备不与非法桶共用：设备二（用最新令牌）照常续期
	status, env = e.itRefresh(p2.RefreshToken)
	if status != http.StatusOK {
		t.Fatalf("正常设备不应被非法令牌的限流误伤: HTTP %d code %d message %s",
			status, env.Code, env.Message)
	}
}

// 真实 Redis 下 Peek 的分支语义：键不存在放行；计数达到阈值不放行；
// Attempt 原子计数（与登录降级链路共同覆盖「故障时不再静默放行」）。
func TestRealPeekBranchesWithRedis(t *testing.T) {
	e := newItestEnv(t)
	if e.rdb == nil {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过限流集成测试")
	}
	lim := newLimiter(e.rdb).(*redisLimiter)
	ctx := context.Background()
	bucket := "authrl:peek-probe:" + idgen.NewID()[:8]
	t.Cleanup(func() { _ = e.rdb.Raw().Del(ctx, lim.key(bucket)).Err() })

	// 键不存在：放行
	if ok, err := lim.Peek(ctx, bucket, 1); err != nil || !ok {
		t.Fatalf("键不存在应放行: ok=%v err=%v", ok, err)
	}
	// 记录一次（计数=1，达到 limit=1）：不放行
	if err := lim.Record(ctx, bucket); err != nil {
		t.Fatalf("记录失败: %v", err)
	}
	if ok, err := lim.Peek(ctx, bucket, 1); err != nil || ok {
		t.Fatalf("达到阈值应不放行: ok=%v err=%v", ok, err)
	}
	// 键应带 TTL（窗口不会永不过期）
	ttl, err := e.rdb.Raw().TTL(ctx, lim.key(bucket)).Result()
	if err != nil || ttl <= 0 {
		t.Fatalf("限流键应有过期时间: ttl=%v err=%v", ttl, err)
	}
}
