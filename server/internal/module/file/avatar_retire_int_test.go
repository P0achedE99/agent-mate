package file

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"github.com/rs/zerolog"
)

// 头像保留期安排与孤儿清理的集成测试：真实 PostgreSQL（files / users / agents
// 表）与 MinIO。引用全集来源用 users + agents 两张表的一条 UNION 查询（与
// registry 里 auth / agents 两个适配器提供的同一形状），「安排过期 → 引用核对
// → 到期清理 → 额度释放」全链路走真实依赖。

// intAvatarRefs 是注册文件 avatarRefSources 的测试内等价物：引用全集直接查
// users.avatar_file_id 与 agents.avatar_file_id 两列（全部头像引用点）。
type intAvatarRefs struct{ env *testEnv }

func (s intAvatarRefs) ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error) {
	var ids []string
	if err := s.env.db.WithContext(ctx).Raw(
		`SELECT avatar_file_id FROM users WHERE avatar_file_id IS NOT NULL
		 UNION ALL
		 SELECT avatar_file_id FROM agents WHERE avatar_file_id IS NOT NULL`).
		Scan(&ids).Error; err != nil {
		return nil, err
	}
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out, nil
}

// newAvatarRetireService 用真实库与桶构造带头像引用来源的服务（生产由
// registry 的 NewServiceWithAvatarRefs 装配）。
func (e *testEnv) newAvatarRetireService() Service {
	ep := os.Getenv(envMinIO)
	cfg := &config.Config{OSS: config.OSSConfig{
		Endpoint:         ep,
		AccessKey:        testMinIOAK,
		SecretKey:        testMinIOSK,
		Bucket:           testBucket,
		ExternalEndpoint: "http://" + ep,
	}}
	c := &app.Container{Logger: zerolog.Nop(), DB: e.db, OSS: e.oss, Bucket: testBucket, Cfg: cfg}
	return NewServiceWithAvatarRefs(c, []AvatarRefSource{intAvatarRefs{env: e}})
}

// intSeedUserAvatar 幂等准备用户行并指向头像文件。
func (e *testEnv) intSeedUserAvatar(t *testing.T, userID, fileID string) {
	t.Helper()
	if err := e.db.Exec(
		`INSERT INTO users (id, email, password_hash, nickname, avatar_file_id, created_at, updated_at)
		 VALUES (?, ?, 'hash-not-a-real-password', '头像集成测试', ?, now(), now())
		 ON CONFLICT (id) DO UPDATE SET avatar_file_id = EXCLUDED.avatar_file_id`,
		userID, "avatar-int-"+userID[:8]+"@itest.example.com", fileID).Error; err != nil {
		t.Fatalf("准备用户行失败: %v", err)
	}
}

// intSeedAgentAvatar 幂等准备一个带头像的自建智能体行。
func (e *testEnv) intSeedAgentAvatar(t *testing.T, userID, agentID, fileID string) {
	t.Helper()
	if err := e.db.Exec(
		`INSERT INTO agents (id, user_id, name, avatar_file_id, created_at, updated_at)
		 VALUES (?, ?, '头像集成测试智能体', ?, now(), now())
		 ON CONFLICT (id) DO UPDATE SET avatar_file_id = EXCLUDED.avatar_file_id`,
		agentID, userID, fileID).Error; err != nil {
		t.Fatalf("准备智能体行失败: %v", err)
	}
}

// intFileRow 读取文件行的保留期与清理标记（expires_at / expired_at）。
func (e *testEnv) intFileRow(t *testing.T, fileID string) (expiresAt, expiredAt *time.Time, created time.Time, objectKey string) {
	t.Helper()
	var row struct {
		ExpiresAt *time.Time
		ExpiredAt *time.Time
		CreatedAt time.Time
		ObjectKey string
	}
	if err := e.db.Raw(
		`SELECT expires_at, expired_at, created_at, object_key FROM files WHERE id = ?`, fileID).
		Scan(&row).Error; err != nil {
		t.Fatalf("查询文件行失败: %v", err)
	}
	if row.ObjectKey == "" {
		t.Fatalf("文件行 %s 不存在", fileID)
	}
	return row.ExpiresAt, row.ExpiredAt, row.CreatedAt, row.ObjectKey
}

// intObjectExists 判断 MinIO 对象是否还在。
func (e *testEnv) intObjectExists(t *testing.T, key string) bool {
	t.Helper()
	if _, err := e.oss.StatObject(context.Background(), testBucket, key, minio.StatObjectOptions{}); err != nil {
		if isNoSuchKey(err) {
			return false
		}
		t.Fatalf("对象状态查询失败: %v", err)
	}
	return true
}

func TestIntegrationAvatarScheduleAndSweep(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()
	svc := e.newAvatarRetireService()

	// 三张头像：fa 刚上传还没设置（无引用）、fb 是用户头像、fc 是某智能体头像
	fa := e.mustUploadOK(t, e.tokA, "avatar", "pending.png", pngBytes(t, 8, 8))
	fb := e.mustUploadOK(t, e.tokA, "avatar", "user_current.png", pngBytes(t, 8, 8))
	fc := e.mustUploadOK(t, e.tokA, "avatar", "agent.png", pngBytes(t, 8, 8))
	agentID := "01990000-0000-7000-8000-0000000009a1"
	e.intSeedUserAvatar(t, testUserA, fb.ID)
	e.intSeedAgentAvatar(t, testUserA, agentID, fc.ID)
	t.Cleanup(func() {
		_ = e.db.Exec(`UPDATE users SET avatar_file_id = NULL WHERE id = ?`, testUserA).Error
		_ = e.db.Exec(`DELETE FROM agents WHERE id = ?`, agentID).Error
	})

	// 无引用 → 安排过期，过期时刻 = created_at + 7 天
	if err := svc.ScheduleAvatarExpiry(ctx, testUserA, fa.ID); err != nil {
		t.Fatalf("无引用的旧头像应能安排过期: %v", err)
	}
	faExp, faMarked, faCreated, _ := e.intFileRow(t, fa.ID)
	if faExp == nil || faMarked != nil {
		t.Fatalf("安排后 expires_at 应有值且未清理: %v / %v", faExp, faMarked)
	}
	if !faExp.Equal(faCreated.Add(MediaRetention)) {
		t.Fatalf("过期时刻应为 created_at + 7 天，得到 %v（created %v）", *faExp, faCreated)
	}

	// 重复安排是幂等空操作（时刻不变）
	if err := svc.ScheduleAvatarExpiry(ctx, testUserA, fa.ID); err != nil {
		t.Fatalf("重复安排不应报错: %v", err)
	}
	faExp2, _, _, _ := e.intFileRow(t, fa.ID)
	if faExp2 == nil || !faExp2.Equal(*faExp) {
		t.Fatalf("重复安排不应改写过期时刻: %v vs %v", faExp2, faExp)
	}

	// 用户头像引用 → 空操作（expires_at 保持 NULL）
	if err := svc.ScheduleAvatarExpiry(ctx, testUserA, fb.ID); err != nil {
		t.Fatalf("被引用头像的安排应为幂等空操作而非报错: %v", err)
	}
	fbExp, _, _, _ := e.intFileRow(t, fb.ID)
	if fbExp != nil {
		t.Fatalf("用户头像在用，不应被安排过期: %v", fbExp)
	}

	// 智能体头像引用 → 空操作（同一文件被用户头像与智能体头像共用的场景
	// 同理，引用全集两个来源都查）
	if err := svc.ScheduleAvatarExpiry(ctx, testUserA, fc.ID); err != nil {
		t.Fatalf("被智能体引用头像的安排应为幂等空操作而非报错: %v", err)
	}
	fcExp, _, _, _ := e.intFileRow(t, fc.ID)
	if fcExp != nil {
		t.Fatalf("智能体头像在用，不应被安排过期: %v", fcExp)
	}

	// 非头像用途 → 404（与 MarkPersistent 同口径）
	img := e.mustUploadOK(t, e.tokA, "image", "plain.png", pngBytes(t, 8, 8))
	if err := svc.ScheduleAvatarExpiry(ctx, testUserA, img.ID); errsHTTP(err) != http.StatusNotFound {
		t.Fatalf("非头像用途应 404，实际 %v", err)
	}

	// 别人的头像 → 404（归属校验）
	other := e.mustUploadOK(t, e.tokB, "avatar", "other.png", pngBytes(t, 8, 8))
	if err := svc.ScheduleAvatarExpiry(ctx, testUserA, other.ID); errsHTTP(err) != http.StatusNotFound {
		t.Fatalf("别人的文件应 404，实际 %v", err)
	}

	// 孤儿清理：
	//   fa 已安排（跳过）；fb 被「重新设为头像」却带着保留期（手工置上模拟）
	//   → 恢复 NULL；fc 在引用集合里且无保留期（不动）；再上传一张无引用且
	//   已过宽限窗口的 fo → 安排过期
	fo := e.mustUploadOK(t, e.tokA, "avatar", "orphan.png", pngBytes(t, 8, 8))
	if err := e.db.Exec(`UPDATE files SET created_at = now() - interval '8 days' WHERE id = ?`, fo.ID).Error; err != nil {
		t.Fatalf("回拨创建时刻失败: %v", err)
	}
	if err := e.db.Exec(`UPDATE files SET expires_at = now() + interval '1 day' WHERE id = ?`, fb.ID).Error; err != nil {
		t.Fatalf("模拟被引用头像带着保留期失败: %v", err)
	}
	if err := svc.RunAvatarOrphanSweep(ctx); err != nil {
		t.Fatalf("孤儿清理不应报错: %v", err)
	}
	fbExp2, _, _, _ := e.intFileRow(t, fb.ID)
	if fbExp2 != nil {
		t.Fatalf("被引用的头像应被恢复长期保留（expires_at 置空），实际 %v", fbExp2)
	}
	foExp, _, foCreated, _ := e.intFileRow(t, fo.ID)
	if foExp == nil || !foExp.Equal(foCreated.Add(MediaRetention)) {
		t.Fatalf("无引用且过宽限窗口的孤儿应被安排过期（created + 7 天）: %v / %v", foExp, foCreated)
	}
	faExp3, _, _, _ := e.intFileRow(t, fa.ID)
	if faExp3 == nil || !faExp3.Equal(*faExp) {
		t.Fatalf("已安排的头像不应被清理任务改写: %v vs %v", faExp3, faExp)
	}

	// 幂等：再跑一轮无任何变化
	if err := svc.RunAvatarOrphanSweep(ctx); err != nil {
		t.Fatalf("重复孤儿清理不应报错: %v", err)
	}
	fbExp3, _, _, _ := e.intFileRow(t, fb.ID)
	foExp3, _, _, _ := e.intFileRow(t, fo.ID)
	if fbExp3 != nil || foExp3 == nil || !foExp3.Equal(*foExp) {
		t.Fatalf("重复清理应幂等: fb=%v fo=%v/%v", fbExp3, foExp3, foExp)
	}
}

func TestIntegrationAvatarExpiredQuotaAndCleanup(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()
	svc := e.newAvatarRetireService()

	// 一张被换下的旧头像：安排过期后回拨过线 → 额度即刻不再计入；
	// 既有清理任务（RunExpireMedia）随后删对象、写清理标记
	f := e.mustUploadOK(t, e.tokA, "avatar", "replaced.png", pngBytes(t, 8, 8))
	if err := svc.ScheduleAvatarExpiry(ctx, testUserA, f.ID); err != nil {
		t.Fatalf("安排过期失败: %v", err)
	}
	_, _, _, key := e.intFileRow(t, f.ID)
	if !e.intObjectExists(t, key) {
		t.Fatal("安排过期的头像对象此刻应还在（未到线）")
	}

	// 未过线时仍计入额度（7 天内是合理口径：随时可能被重新设为头像）
	before, err := e.svc.StorageOverview(ctx, testUserA)
	if err != nil {
		t.Fatalf("存储概览查询失败: %v", err)
	}
	if before.Categories[StorageCategoryAvatar].Bytes < f.SizeBytes {
		t.Fatalf("未过线的头像应计入额度小计: %+v", before.Categories[StorageCategoryAvatar])
	}

	// 回拨过线：额度即刻释放（expired_at 仍为空，对象还没删）
	if err := e.db.Exec(`UPDATE files SET expires_at = now() - interval '1 hour' WHERE id = ?`, f.ID).Error; err != nil {
		t.Fatalf("回拨过期时刻失败: %v", err)
	}
	mid, err := e.svc.StorageOverview(ctx, testUserA)
	if err != nil {
		t.Fatalf("存储概览查询失败: %v", err)
	}
	if mid.UsedBytes > before.UsedBytes-f.SizeBytes {
		t.Fatalf("已过线的头像应立即退出额度（used %d → %d，头像 %d 字节）",
			before.UsedBytes, mid.UsedBytes, f.SizeBytes)
	}

	// 清理任务删对象并写标记（删除幂等）
	if err := e.svc.RunExpireMedia(ctx); err != nil {
		t.Fatalf("清理任务不应报错: %v", err)
	}
	if e.intObjectExists(t, key) {
		t.Fatal("清理任务后对象应已删除")
	}
	_, marked, _, _ := e.intFileRow(t, f.ID)
	if marked == nil {
		t.Fatal("清理任务后应写 expired_at 标记")
	}
}
