// task_confirm_redis_test.go 是第三轮审查 P1-C 的带 Redis 用例：跨进程确认
// 的回答只认「证据」——待确认凭据在 → 可回答；应答标记在 → 重复回答
// （11520）；超时墓碑在 → 明确的「已超时」（11524）；三者皆无 → 保持
// 交互式的 11521 口径不变。修复前 answerTaskConfirm 对一切缺失凭据的
// call_id 都返回 11522（交互式路径被任务路径污染），本用例修复前必败。
// 集成用例：依赖真实 Redis，地址与密码经环境变量注入（AGENTMATE_TEST_REDIS_ADDR /
// AGENTMATE_TEST_REDIS_PASSWORD），不设置即跳过——与其余带 Redis 的集成用例同一口径，
// 默认的单测运行不碰开发依赖。
package chat

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
)

func newConfirmRedisService(t *testing.T) *Service {
	t.Helper()
	addr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过跨进程确认用例")
	}
	host, port := splitHostPort(addr)
	rdb, err := redisx.New(config.RedisConfig{
		Host:     host,
		Port:     port,
		Password: os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"),
		DB:       4, // 库号 0–15：任务确认用例固定 4 号，不与其它测试混用
	})
	if err != nil {
		t.Skipf("Redis 不可达，跳过跨进程确认用例: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rdb.HealthCheck(ctx); err != nil {
		_ = rdb.Close()
		t.Skipf("Redis 不可达，跳过跨进程确认用例: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	return NewService(nil, nil, nil, nil, nil, rdb, nil, nil, nil, zerolog.Nop(), nil)
}

// TestAnswerTaskConfirmEvidenceOnly 跨进程确认只认证据（P1-C）。
func TestAnswerTaskConfirmEvidenceOnly(t *testing.T) {
	svc := newConfirmRedisService(t)
	if svc.redis == nil {
		t.Skip("Redis 未接线")
	}
	ctx := context.Background()
	// call_id 每次运行唯一：Redis 键带 TTL，跨运行的残留不应影响断言
	suffix := time.Now().Format("150405.000000000")
	conv := "01990000-0000-7000-8000-00000000abcd"
	call := "call_evidence_1_" + suffix

	// 1) 无凭据、无墓碑、无应答标记：不是任务确认路径 → handled=false
	//（确认接口保持 11521 口径；修复前这里返回 11522，交互式被污染）
	handled, err := svc.answerTaskConfirm(ctx, conv, call, true)
	if handled || err != nil {
		t.Fatalf("无证据的 call_id 不应走任务确认路径: handled=%v err=%v", handled, err)
	}

	// 2) 待确认凭据在：可回答（批准）
	svc.storeTaskConfirm(ctx, HeadlessConfirm{ConversationID: conv, CallID: call, ToolName: "custom_http", RequestedAt: time.Now().UTC()})
	handled, err = svc.answerTaskConfirm(ctx, conv, call, true)
	if !handled || err != nil {
		t.Fatalf("凭据在应可回答: handled=%v err=%v", handled, err)
	}
	// 重复回答 → 11520
	if _, err := svc.answerTaskConfirm(ctx, conv, call, true); err != errConfirmRepeated {
		t.Fatalf("重复回答应 11520: %v", err)
	}

	// 3) 兜底超时（写墓碑、删凭据）后晚到的回答 → 明确的「已超时」（11524）
	call2 := "call_evidence_2_" + suffix
	svc.storeTaskConfirm(ctx, HeadlessConfirm{ConversationID: conv, CallID: call2, ToolName: "mcp_write", RequestedAt: time.Now().UTC()})
	if err := svc.MarkTaskConfirmExpired(ctx, "u1", conv, call2); err != nil {
		t.Fatal(err)
	}
	svc.redis.Raw().Del(ctx, svc.redis.Key(taskConfirmKey(conv)+":"+call2))
	handled, err = svc.answerTaskConfirm(ctx, conv, call2, true)
	if !handled || err != errConfirmTaskExpired {
		t.Fatalf("墓碑证实已超时应返回 11524: handled=%v err=%v", handled, err)
	}
	// 无墓碑的同形场景仍是 11521 口径（handled=false）
	call3 := "call_evidence_3_" + suffix
	svc.storeTaskConfirm(ctx, HeadlessConfirm{ConversationID: conv, CallID: call3, ToolName: "mcp_write", RequestedAt: time.Now().UTC()})
	svc.redis.Raw().Del(ctx, svc.redis.Key(taskConfirmKey(conv)+":"+call3)) // 凭据过期且无墓碑
	if handled, err := svc.answerTaskConfirm(ctx, conv, call3, true); handled || err != nil {
		t.Fatalf("无墓碑的过期凭据应保持 11521 口径: handled=%v err=%v", handled, err)
	}
}

func splitHostPort(addr string) (string, int) {
	host, p := addr, 0
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			host, p = addr[:i], atoi(addr[i+1:])
			break
		}
	}
	return host, p
}
