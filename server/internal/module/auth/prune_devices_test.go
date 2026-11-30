// 单元测试：设备行清理任务的服务层语义。repo 用内存假实现（不连数据库），
// 钉住保留期边界（30 天内外）与分批累计；真实 SQL 的条件与分批由集成测试
// （integration_prune_devices_test.go，真实 PostgreSQL）覆盖。
package auth

import (
	"context"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

func TestRunDevicePrune(t *testing.T) {
	f := newFakeRepo()
	s := NewService(f, nil, nil, testLogger())
	ctx := context.Background()
	now := time.Now()

	mk := func(revokedAt *time.Time, expiresAt time.Time) string {
		d := &Device{
			ID:             idgen.NewID(),
			UserID:         "user-1",
			DeviceName:     "测试设备",
			Platform:       "web",
			RefreshJTIHash: "hash-not-a-real-jti",
			ExpiresAt:      expiresAt,
			CreatedAt:      now,
		}
		if revokedAt != nil {
			d.RevokedAt = revokedAt
		}
		f.devices[d.ID] = d
		return d.ID
	}

	old := now.Add(-31 * 24 * time.Hour)   // 超过保留期：应删
	fresh := now.Add(-29 * 24 * time.Hour) // 保留期内：应留
	valid := now.Add(24 * time.Hour)       // 未过期：应留
	idRevokedOld := mk(&old, valid)
	idExpiredOld := mk(nil, old)
	idRevokedFresh := mk(&fresh, valid)
	idValid := mk(nil, valid)
	// 再插 5 行超期行：服务内分批上限 1000 用不到，这里直接以 limit=2 调
	// 仓储验证「分批循环到删干净」的累计语义
	var extra []string
	for i := 0; i < 5; i++ {
		extra = append(extra, mk(nil, old))
	}

	if err := s.RunDevicePrune(ctx); err != nil {
		t.Fatalf("RunDevicePrune 失败: %v", err)
	}
	for id, want := range map[string]bool{
		idRevokedOld:   false,
		idExpiredOld:   false,
		idRevokedFresh: true,
		idValid:        true,
		extra[0]:       false,
		extra[4]:       false,
	} {
		if _, ok := f.devices[id]; ok != want {
			t.Fatalf("设备 %s 存在性应为 %v", id, want)
		}
	}
	// 幂等：第二轮没有可删的行（直接调仓储拿数量断言）
	n, err := f.PruneStaleDevices(ctx, now.Add(-deviceRetention), pruneDevicesBatchSize)
	if err != nil || n != 0 {
		t.Fatalf("第二轮应为空操作: n=%d err=%v", n, err)
	}
	// 分批：limit=2 也要把 7 行超期行删干净并返回真实总数
	for i := 0; i < 7; i++ {
		mk(nil, old)
	}
	n, err = f.PruneStaleDevices(ctx, now.Add(-deviceRetention), 2)
	if err != nil || n != 7 {
		t.Fatalf("分批删除应累计总数 7: n=%d err=%v", n, err)
	}
	if len(f.devices) != 2 {
		t.Fatalf("只剩未超期的 2 行，实际 %d", len(f.devices))
	}
}
