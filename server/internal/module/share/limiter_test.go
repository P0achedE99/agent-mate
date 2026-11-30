// 限流器单元测试：进程内降级器的窗口与上限（Redis 侧脚本与登录接口
// 同款，联调环境验证，不在这里连 Redis）。
package share

import (
	"fmt"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// TestMemoryIPLimiterLimitAndIsolation 同一 IP 第 61 次被拒；不同 IP 互不影响。
func TestMemoryIPLimiterLimitAndIsolation(t *testing.T) {
	m := newMemoryIPLimiter()
	ipA, ipB := "203.0.113.9", "198.51.100.7"
	for i := 0; i < ipRateLimit; i++ {
		if err := m.allow(ipA); err != nil {
			t.Fatalf("第 %d 次不应被拒: %v", i+1, err)
		}
	}
	if err := m.allow(ipA); err != errs.ErrRateLimited {
		t.Fatalf("同一 IP 第 %d 次应被拒（429），实际 %v", ipRateLimit+1, err)
	}
	if err := m.allow(ipB); err != nil {
		t.Fatalf("另一 IP 不应受影响: %v", err)
	}
}

// TestMemoryIPLimiterWindowReset 窗口过后整桶重置：手动把桶过期时间拨到
// 过去，等价于窗口自然耗尽（不睡眠等待真实一分钟）。
func TestMemoryIPLimiterWindowReset(t *testing.T) {
	m := newMemoryIPLimiter()
	for i := 0; i < ipRateLimit; i++ {
		_ = m.allow("203.0.113.9")
	}
	if err := m.allow("203.0.113.9"); err != errs.ErrRateLimited {
		t.Fatalf("窗口内第 61 次应被拒")
	}
	m.mu.Lock()
	for _, b := range m.buckets {
		b.expiresAt = b.expiresAt.Add(-2 * ipRateWindow) // 拨到已过期
	}
	m.mu.Unlock()
	if err := m.allow("203.0.113.9"); err != nil {
		t.Fatalf("窗口重置后应重新放行: %v", err)
	}
}

// TestMemoryIPLimiterSweep 桶数超阈值时机会式清理过期桶，内存不无限增长。
func TestMemoryIPLimiterSweep(t *testing.T) {
	m := newMemoryIPLimiter()
	// 灌满一窗桶（窗口内都有效），再把它们整体拨为已过期
	for i := 0; i < memorySweepThreshold; i++ {
		_ = m.allow(fmt.Sprintf("ip-%d", i))
	}
	m.mu.Lock()
	for _, b := range m.buckets {
		b.expiresAt = time.Now().Add(-time.Hour)
	}
	m.mu.Unlock()
	// 超阈值后的首次计数触发机会式清理：过期桶全部移除，只留新桶
	for i := 0; i < 10; i++ {
		_ = m.allow(fmt.Sprintf("new-%d", i))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.buckets) != 10 {
		t.Fatalf("过期桶应被清理只留新桶，实际 %d", len(m.buckets))
	}
}
