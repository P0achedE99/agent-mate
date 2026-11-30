package agents

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
)

// 头像保留期安排的集成测试（真实 PostgreSQL，AGENTMATE_TEST_PG_DSN_AGENTS，
// 未设置则跳过）：更换智能体头像后旧头像被安排进保留期、共用头像不受影响、
// 孤儿头像由清理任务安排过期。文件服务经真实 auth Provider 与本模块的
// AvatarFileIDsInUse 提供引用全集（与 registry 的 avatarRefSources 同一形状）；
// Presign 只做本地签名，不需要 MinIO 可达。

// intAuthRefSrc 把认证模块 Provider 适配成 file.AvatarRefSource（registry
// authAvatarRefSource 的测试内等价物）。
type intAuthRefSrc struct{ inner auth.Provider }

func (s intAuthRefSrc) ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error) {
	return s.inner.ReferencedAvatarFileIDs(ctx)
}

// intAgentsRefSrc 把本模块服务的引用全集查询适配成 file.AvatarRefSource
// （registry agentsAvatarRefSource 的测试内等价物）。
type intAgentsRefSrc struct{ inner *Service }

func (s intAgentsRefSrc) ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error) {
	return s.inner.AvatarFileIDsInUse(ctx)
}

// intAgentFileGateway 是注册文件 agentsFileGateway 的测试内等价物：
// Get / Presign（FileGateway）+ ScheduleAvatarExpiry（AvatarRetirement）。
type intAgentFileGateway struct{ inner file.Service }

func (g intAgentFileGateway) Get(ctx context.Context, userID, fileID string) (*FileMeta, error) {
	fi, err := g.inner.Get(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	return &FileMeta{Purpose: fi.Purpose}, nil
}

func (g intAgentFileGateway) Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (string, error) {
	info, err := g.inner.Presign(ctx, userID, fileID, expiresIn)
	if err != nil {
		return "", err
	}
	return info.URL, nil
}

func (g intAgentFileGateway) ScheduleAvatarExpiry(ctx context.Context, userID, fileID string) error {
	return g.inner.ScheduleAvatarExpiry(ctx, userID, fileID)
}

// intSeedAgentAvatarFile 幂等插入一条 avatar 用途的文件元数据（expires_at 为
// 空：在用头像长期保留，写入路径的口径）。
func intSeedAgentAvatarFile(t *testing.T, db *gorm.DB, userID, fileID string) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO files (id, user_id, object_key, file_name, mime_type, size_bytes, purpose, created_at)
		 VALUES (?, ?, ?, '智能体集成头像.png', 'image/png', 1024, 'avatar', now())
		 ON CONFLICT (id) DO NOTHING`,
		fileID, userID, userID+"/avatar/"+fileID+".png").Error; err != nil {
		t.Fatalf("插入测试头像文件失败: %v", err)
	}
}

// intExpiresAt 读文件行的 expires_at。
func intExpiresAt(t *testing.T, db *gorm.DB, fileID string) *time.Time {
	t.Helper()
	var row struct {
		ExpiresAt *time.Time
	}
	if err := db.Raw(`SELECT expires_at FROM files WHERE id = ?`, fileID).Scan(&row).Error; err != nil {
		t.Fatalf("查询文件保留期失败: %v", err)
	}
	return row.ExpiresAt
}

// newAvatarIntEnv 组装带真实文件网关（含引用全集与保留期安排）的智能体服务。
// 渠道用假实现（Create 不触渠道）；文件服务连真实库，Presign 用本地签名
// 客户端（不发起网络请求）。
func newAvatarIntEnv(t *testing.T) (*intEnv, file.Service) {
	t.Helper()
	db := setupIntDB(t)
	cleanIntData(t, db)
	insertUser(t, db, intUserIDA, intEmail)
	insertUser(t, db, intUserIDB, intEmail+"-b")

	// 文件服务：引用全集来源 = 真实 auth Provider + 本模块服务（与 registry
	// 的 avatarRefSources 同一装配形状）。离线签名客户端见 cfg 注释。
	cfg := &config.Config{OSS: config.OSSConfig{
		Endpoint:         "127.0.0.1:1",
		AccessKey:        "agentmate",
		SecretKey:        "agentmatedev",
		Bucket:           "agentmate",
		ExternalEndpoint: "http://127.0.0.1:1",
	}}
	container := &app.Container{Logger: zerolog.Nop(), DB: db, Cfg: cfg}
	repo := NewRepo(db)
	svc := NewService(repo, &fakeChannels{}, nil, zerolog.Nop())
	fsvc := file.NewServiceWithAvatarRefs(container, []file.AvatarRefSource{
		intAuthRefSrc{inner: auth.New(auth.Deps{Logger: zerolog.Nop(), DB: db}).Provider()},
		intAgentsRefSrc{inner: svc},
	})
	// 同包装配：换上带真实文件网关的完整服务（构造期互指，字段直赋）
	svc.files = intAgentFileGateway{inner: fsvc}
	return &intEnv{db: db, svc: svc}, fsvc
}

func TestIntegrationAgentAvatarRetire(t *testing.T) {
	env, fsvc := newAvatarIntEnv(t)
	ctx := context.Background()

	f1 := "01990000-0000-7000-8000-000000000b01"
	f2 := "01990000-0000-7000-8000-000000000b02"
	shared := "01990000-0000-7000-8000-000000000b03"
	f4 := "01990000-0000-7000-8000-000000000b04"
	orphan := "01990000-0000-7000-8000-000000000b05"
	for _, id := range []string{f1, f2, shared, f4, orphan} {
		intSeedAgentAvatarFile(t, env.db, intUserIDA, id)
	}
	t.Cleanup(func() {
		_ = env.db.Exec(`DELETE FROM files WHERE id IN (?, ?, ?, ?, ?)`, f1, f2, shared, f4, orphan).Error
		_ = env.db.Exec(`DELETE FROM agents WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB).Error
	})

	// 建两个智能体共用同一张头像 shared，再各建一张独立头像
	a1, err := env.svc.Create(ctx, intUserIDA, CreateRequest{Name: "独立头像", AvatarFileID: strPtrOf(f1)})
	if err != nil {
		t.Fatalf("创建智能体失败: %v", err)
	}
	aShared1, err := env.svc.Create(ctx, intUserIDA, CreateRequest{Name: "共用甲", AvatarFileID: strPtrOf(shared)})
	if err != nil {
		t.Fatalf("创建智能体失败: %v", err)
	}
	aShared2, err := env.svc.Create(ctx, intUserIDA, CreateRequest{Name: "共用乙", AvatarFileID: strPtrOf(shared)})
	if err != nil {
		t.Fatalf("创建智能体失败: %v", err)
	}

	// 更换 a1 的头像 f1 → f2：f1 被安排进保留期（created_at + 7 天），f2 不受影响
	if _, err := env.svc.Update(ctx, intUserIDA, a1.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: f2},
	}); err != nil {
		t.Fatalf("更换头像不应报错: %v", err)
	}
	f1Exp := intExpiresAt(t, env.db, f1)
	if f1Exp == nil {
		t.Fatal("被换下的旧头像应被安排进保留期（expires_at 非空）")
	}
	f2Exp := intExpiresAt(t, env.db, f2)
	if f2Exp != nil {
		t.Fatalf("新头像不应带保留期: %v", f2Exp)
	}

	// 更换共用甲的头像 shared → f4：shared 仍被共用乙引用，不得安排过期
	if _, err := env.svc.Update(ctx, intUserIDA, aShared1.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: f4},
	}); err != nil {
		t.Fatalf("更换共用头像不应报错: %v", err)
	}
	if exp := intExpiresAt(t, env.db, shared); exp != nil {
		t.Fatalf("仍被其他智能体引用的头像不应被安排过期: %v", exp)
	}

	// 孤儿清理：删除共用乙（shared 失去最后一个引用）与一张从未挂上的孤儿图，
	// 回拨过宽限窗口后跑清理 → 两者都被安排过期；共用甲现在的 f4（在引用集合）
	// 与 f2 不受影响
	if err := env.svc.Delete(ctx, intUserIDA, aShared2.ID, false); err != nil {
		t.Fatalf("删除智能体失败: %v", err)
	}
	if err := env.db.Exec(`UPDATE files SET created_at = now() - interval '8 days' WHERE id IN (?, ?)`,
		shared, orphan).Error; err != nil {
		t.Fatalf("回拨创建时刻失败: %v", err)
	}
	if err := fsvc.RunAvatarOrphanSweep(ctx); err != nil {
		t.Fatalf("孤儿清理不应报错: %v", err)
	}
	if exp := intExpiresAt(t, env.db, shared); exp == nil {
		t.Fatal("失去引用的共用头像应由孤儿清理安排过期")
	}
	if exp := intExpiresAt(t, env.db, orphan); exp == nil {
		t.Fatal("无引用的孤儿头像应由孤儿清理安排过期")
	}
	if exp := intExpiresAt(t, env.db, f2); exp != nil {
		t.Fatalf("在用的头像不应被孤儿清理安排过期: %v", exp)
	}
	if exp := intExpiresAt(t, env.db, f4); exp != nil {
		t.Fatalf("在用的头像（f4）不应被孤儿清理安排过期: %v", exp)
	}

	// 幂等：重复清理不改动已安排的行
	sharedExp := intExpiresAt(t, env.db, shared)
	if err := fsvc.RunAvatarOrphanSweep(ctx); err != nil {
		t.Fatalf("重复孤儿清理不应报错: %v", err)
	}
	if again := intExpiresAt(t, env.db, shared); again == nil || !again.Equal(*sharedExp) {
		t.Fatalf("重复清理不应改写过期时刻: %v vs %v", again, sharedExp)
	}
}
