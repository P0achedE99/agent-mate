// 集成测试：设备行清理任务（真实 PostgreSQL，跑全量迁移，见包级 TestMain）。
// 设置 AGENTMATE_TEST_PG_DSN 才会执行，否则跳过；数据库用专用临时库，
// 例如 agentmate_efix_auth（不连开发库）。用独立 user_id 造四类设备行，
// 验证 30 天边界的删除口径、真实 SQL 的分批循环与幂等。
package auth

import (
	"context"
	"os"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

func TestIntPruneDevices(t *testing.T) {
	if os.Getenv("AGENTMATE_TEST_PG_DSN") == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过设备清理集成测试")
	}
	if itestDB == nil {
		t.Fatalf("测试库不可用: %v", itestErr)
	}
	db := itestDB
	repo := newRepo(db)
	svc := NewService(repo, nil, nil, testLogger())
	ctx := context.Background()
	now := time.Now().UTC()

	// devices 表没有外键（迁移规约），独立 user_id 便于收尾按人清场
	uid := idgen.NewID()
	t.Cleanup(func() {
		db.WithContext(ctx).Where("user_id = ?", uid).Delete(&Device{})
	})

	mk := func(revokedAt *time.Time, expiresAt time.Time) string {
		d := &Device{
			ID:             idgen.NewID(),
			UserID:         uid,
			DeviceName:     "集成测试设备",
			Platform:       "web",
			RefreshJTIHash: "int-hash-not-a-real-jti",
			ExpiresAt:      expiresAt,
			CreatedAt:      now,
		}
		if revokedAt != nil {
			d.RevokedAt = revokedAt
		}
		if err := db.Create(d).Error; err != nil {
			t.Fatalf("插入设备行失败: %v", err)
		}
		return d.ID
	}

	old := now.Add(-31 * 24 * time.Hour)   // 超过保留期：应删
	fresh := now.Add(-29 * 24 * time.Hour) // 保留期内：应留
	valid := now.Add(24 * time.Hour)       // 未过期：应留
	idRevokedOld := mk(&old, valid)
	idExpiredOld := mk(nil, old)
	idRevokedFresh := mk(&fresh, valid)
	idValid := mk(nil, valid)

	// 任务体：只有「已吊销 31 天前」「已过期 31 天前」两类被删
	if err := svc.RunDevicePrune(ctx); err != nil {
		t.Fatalf("RunDevicePrune 失败: %v", err)
	}
	for _, tc := range []struct {
		id   string
		want bool // true = 应保留
	}{
		{idRevokedOld, false},
		{idExpiredOld, false},
		{idRevokedFresh, true},
		{idValid, true},
	} {
		var c int64
		if err := db.WithContext(ctx).Model(&Device{}).Where("id = ?", tc.id).Count(&c).Error; err != nil {
			t.Fatal(err)
		}
		if (c == 1) != tc.want {
			t.Fatalf("设备 %s 存在性应为 %v，实际 %d", tc.id, tc.want, c)
		}
	}

	// 幂等：重复执行不影响保留行，也不再删出数量
	if err := svc.RunDevicePrune(ctx); err != nil {
		t.Fatalf("第二轮 RunDevicePrune 失败: %v", err)
	}
	if n, err := repo.PruneStaleDevices(ctx, now.Add(-deviceRetention), pruneDevicesBatchSize); err != nil || n != 0 {
		t.Fatalf("第二轮应为空操作: n=%d err=%v", n, err)
	}
	var kept int64
	if err := db.WithContext(ctx).Model(&Device{}).Where("user_id = ?", uid).Count(&kept).Error; err != nil {
		t.Fatal(err)
	}
	if kept != 2 {
		t.Fatalf("应只剩保留期内的 2 行，实际 %d", kept)
	}

	// 分批钉子：临时库 devices 表只有本用例的行，再插 5 行超期行，
	// limit=2 也要分批循环删干净并返回真实总数
	batch := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		batch = append(batch, mk(nil, old))
	}
	n, err := repo.PruneStaleDevices(ctx, now.Add(-deviceRetention), 2)
	if err != nil || n != 5 {
		t.Fatalf("分批删除应删 5 行: n=%d err=%v", n, err)
	}
	for _, id := range batch {
		var c int64
		if err := db.WithContext(ctx).Model(&Device{}).Where("id = ?", id).Count(&c).Error; err != nil {
			t.Fatal(err)
		}
		if c != 0 {
			t.Fatalf("超期设备 %s 应已删除", id)
		}
	}
}
