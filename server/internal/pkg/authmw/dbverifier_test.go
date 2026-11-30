package authmw

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 测试一律用明显的假密钥，与生产无关；长度必须满足 jwtx 的最小长度断言
// （32 字节）。
const verifierTestSecret = "unit-test-secret-not-a-real-key-with-extra-padding"

const (
	testUserID   = "01960000-0000-7000-8000-000000000001"
	testDeviceID = "01960000-0000-7000-8000-000000000002"
)

// fakeDeviceChecker 替代数据库：记录收到的设备 ID，按预设返回状态。
type fakeDeviceChecker struct {
	alive     bool
	disabled  bool
	role      string
	uid       string // 设备归属用户；空串时按 testUserID（多数用例的主体）
	err       error
	calls     int
	gotDevice string
}

func (f *fakeDeviceChecker) deviceState(_ context.Context, deviceID string) (deviceStateResult, error) {
	f.calls++
	f.gotDevice = deviceID
	uid := f.uid
	if uid == "" {
		uid = testUserID
	}
	return deviceStateResult{Alive: f.alive, Disabled: f.disabled, Role: f.role, DeviceUserID: uid}, f.err
}

func newTestVerifier(checker deviceChecker) *DBVerifier {
	return &DBVerifier{
		mgr:    jwtx.NewManager(verifierTestSecret, 15*time.Minute, 30*24*time.Hour),
		device: checker,
	}
}

func assertUnauthorized(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("应返回错误")
	}
	be := errs.From(err)
	if be.HTTP != http.StatusUnauthorized {
		t.Fatalf("应是 401 业务错误，得到 HTTP %d: %v", be.HTTP, err)
	}
}

// 有效令牌 + 设备在线：返回完整身份，且查询用的是令牌里的设备 ID。
func TestDBVerifierValid(t *testing.T) {
	fc := &fakeDeviceChecker{alive: true}
	v := newTestVerifier(fc)

	tok, _, err := v.mgr.IssueAccess(testUserID, testDeviceID)
	if err != nil {
		t.Fatal(err)
	}
	idy, err := v.VerifyAccess(context.Background(), tok)
	if err != nil {
		t.Fatalf("有效令牌应通过: %v", err)
	}
	if idy.UserID != testUserID || idy.DeviceID != testDeviceID {
		t.Fatalf("身份不对: %+v", idy)
	}
	if fc.gotDevice != testDeviceID {
		t.Fatalf("应按令牌里的设备 ID 查询，得到 %q", fc.gotDevice)
	}
}

// 设备已吊销：设备行存在但 revoked_at 非空 → 查询判死 → 401。
func TestDBVerifierRevokedDevice(t *testing.T) {
	fc := &fakeDeviceChecker{alive: false} // revoked_at 非空时 SQL 返回 false
	v := newTestVerifier(fc)

	tok, _, _ := v.mgr.IssueAccess(testUserID, testDeviceID)
	_, err := v.VerifyAccess(context.Background(), tok)
	assertUnauthorized(t, err)
}

// 刷新令牌已过期：设备行存在但 expires_at 已过 → 查询判死 → 401。
func TestDBVerifierExpiredDevice(t *testing.T) {
	fc := &fakeDeviceChecker{alive: false} // expires_at < now() 时 SQL 返回 false
	v := newTestVerifier(fc)

	tok, _, _ := v.mgr.IssueAccess(testUserID, testDeviceID)
	_, err := v.VerifyAccess(context.Background(), tok)
	assertUnauthorized(t, err)
}

// 坏令牌：签名/格式校验直接失败，不应触达设备查询。
func TestDBVerifierBadToken(t *testing.T) {
	fc := &fakeDeviceChecker{alive: true}
	v := newTestVerifier(fc)

	if _, err := v.VerifyAccess(context.Background(), "not-a-token"); err == nil {
		t.Fatal("坏令牌应被拒绝")
	}
	if fc.calls != 0 {
		t.Fatalf("坏令牌不应查询设备表，实际查询 %d 次", fc.calls)
	}
}

// 刷新令牌不能当访问令牌用。
func TestDBVerifierRejectsRefreshToken(t *testing.T) {
	fc := &fakeDeviceChecker{alive: true}
	v := newTestVerifier(fc)

	rt, err := v.mgr.IssueRefresh(testUserID, testDeviceID)
	if err != nil {
		t.Fatal(err)
	}
	_, everr := v.VerifyAccess(context.Background(), rt.Token)
	assertUnauthorized(t, everr)
	if fc.calls != 0 {
		t.Fatal("类型不符在签名校验阶段就应失败")
	}
}

// 换密钥签发的令牌应被拒绝。
func TestDBVerifierWrongSecret(t *testing.T) {
	v := newTestVerifier(&fakeDeviceChecker{alive: true})
	other := jwtx.NewManager("another-fake-secret-but-long-enough-for-hmac", time.Minute, time.Hour)
	tok, _, _ := other.IssueAccess(testUserID, testDeviceID)
	if _, err := v.VerifyAccess(context.Background(), tok); err == nil {
		t.Fatal("换密钥令牌应被拒绝")
	}
}

// 令牌声明的 uid 与设备归属不一致：按未授权拒绝，不能照声明里的 uid 放行
// （纵深加固：正常路径令牌与设备同源，这里模拟错配的组合）。
func TestDBVerifierUserIDMismatch(t *testing.T) {
	otherUser := "01960000-0000-7000-8000-000000000099"
	fc := &fakeDeviceChecker{alive: true, uid: otherUser}
	v := newTestVerifier(fc)

	tok, _, err := v.mgr.IssueAccess(testUserID, testDeviceID)
	if err != nil {
		t.Fatal(err)
	}
	_, everr := v.VerifyAccess(context.Background(), tok)
	assertUnauthorized(t, everr)
}

// 设备状态查询报错：宁可拒绝也不能放行状态未知的设备；按 503/10007 拒绝
// （依赖暂不可用），客户端重新登录解决不了服务端存储故障，不能误报 401。
func TestDBVerifierCheckerError(t *testing.T) {
	fc := &fakeDeviceChecker{err: errors.New("db down")}
	v := newTestVerifier(fc)

	tok, _, _ := v.mgr.IssueAccess(testUserID, testDeviceID)
	_, err := v.VerifyAccess(context.Background(), tok)
	if err == nil {
		t.Fatal("设备状态查询失败应被拒绝")
	}
	be := errs.From(err)
	if be.Code != errs.CodeServiceDirty || be.HTTP != http.StatusServiceUnavailable {
		t.Fatalf("应 503/10007，得到 %d/%d", be.HTTP, be.Code)
	}
	if be.Detail() == "" {
		t.Fatal("内部细节应经 Detail() 只进日志")
	}
}

// 账号被停用：设备仍有效也返回 403/11110（停用账号的已登录设备立即失效）。
func TestDBVerifierDisabledAccount(t *testing.T) {
	fc := &fakeDeviceChecker{alive: true, disabled: true}
	v := newTestVerifier(fc)

	tok, _, _ := v.mgr.IssueAccess(testUserID, testDeviceID)
	_, err := v.VerifyAccess(context.Background(), tok)
	if err == nil {
		t.Fatal("停用账号的访问令牌应被拒绝")
	}
	be := errs.From(err)
	if be.Code != 11110 || be.HTTP != http.StatusForbidden {
		t.Fatalf("应 403/11110，得到 %d/%d", be.HTTP, be.Code)
	}
}

// 停用 + 设备已吊销的组合：仍必须是 403/11110（停用优先），不能因为设备
// 已吊销而先命中 401，把真实原因（账号被停用）报成「登录已过期」。
func TestDBVerifierDisabledAccountWithRevokedDevice(t *testing.T) {
	fc := &fakeDeviceChecker{alive: false, disabled: true}
	v := newTestVerifier(fc)

	tok, _, _ := v.mgr.IssueAccess(testUserID, testDeviceID)
	_, err := v.VerifyAccess(context.Background(), tok)
	if err == nil {
		t.Fatal("停用账号且设备已吊销的访问令牌应被拒绝")
	}
	be := errs.From(err)
	if be.Code != 11110 || be.HTTP != http.StatusForbidden {
		t.Fatalf("停用优先：应 403/11110，得到 %d/%d", be.HTTP, be.Code)
	}
}

// 集成测试：需要真实 PostgreSQL（devices 表由 000002_contracts 迁移创建）。
// 设置环境变量才执行，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://user:pass@127.0.0.1:5433/agentmate?sslmode=disable' go test ./internal/pkg/authmw -run TestDBVerifierRealDatabase
//
// 用真实 SQL 覆盖四种情况：有效、已吊销、已过期、坏令牌。
func TestDBVerifierRealDatabase(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过设备校验集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取底层数据库连接失败: %v", err)
	}
	defer sqlDB.Close()
	// 先把迁移跑到最新：测试不依赖数据库的既有状态，指向一个空库也能跑
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}

	const (
		validID    = "01960000-0000-7000-8000-00000000000a"
		revokedID  = "01960000-0000-7000-8000-00000000000b"
		expiredID  = "01960000-0000-7000-8000-00000000000c"
		disabledID = "01960000-0000-7000-8000-00000000000d"
		// 停用账号的固定 ID（devices 挂在它名下）
		disabledUserID = "01960000-0000-7000-8000-000000000010"
		// 停用账号名下「已吊销」的设备：验证停用优先于设备状态（403 不被 401 抢占）
		disabledRevokedID = "01960000-0000-7000-8000-00000000000e"
	)
	// 幂等准备：先清后插设备（有效 / 已吊销 / 刷新令牌已过期 / 账号已停用）
	cleanup := func() {
		db.Exec(`DELETE FROM devices WHERE user_id IN (?, ?)`, testUserID, disabledUserID)
		db.Exec(`DELETE FROM users WHERE id = ?`, disabledUserID)
	}
	cleanup()
	defer cleanup()

	mustExec := func(q string, args ...any) {
		t.Helper()
		if err := db.Exec(q, args...).Error; err != nil {
			t.Fatalf("准备数据失败: %v", err)
		}
	}
	mustExec(`INSERT INTO devices (id, user_id, device_name, platform, refresh_jti_hash, expires_at, created_at)
	          VALUES (?, ?, ?, ?, ?, ?, now())`,
		validID, testUserID, "集成测试-有效设备", "web", "hash-valid", time.Now().UTC().Add(24*time.Hour))
	mustExec(`INSERT INTO devices (id, user_id, device_name, platform, refresh_jti_hash, expires_at, created_at, revoked_at)
	          VALUES (?, ?, ?, ?, ?, ?, now(), now())`,
		revokedID, testUserID, "集成测试-已吊销设备", "web", "hash-revoked", time.Now().UTC().Add(24*time.Hour))
	mustExec(`INSERT INTO devices (id, user_id, device_name, platform, refresh_jti_hash, expires_at, created_at)
	          VALUES (?, ?, ?, ?, ?, ?, now())`,
		expiredID, testUserID, "集成测试-已过期设备", "web", "hash-expired", time.Now().UTC().Add(-time.Hour))
	// 停用账号：users 行 status='disabled' + 一台未吊销设备
	mustExec(`INSERT INTO users (id, email, password_hash, nickname, role, status, preferences, created_at, updated_at)
	          VALUES (?, 'disabled-verifier@example.com', 'hash-not-a-real-password', '停用账号', 'user', 'disabled', '{}', now(), now())
	          ON CONFLICT (id) DO NOTHING`, disabledUserID)
	mustExec(`INSERT INTO devices (id, user_id, device_name, platform, refresh_jti_hash, expires_at, created_at)
	          VALUES (?, ?, ?, ?, ?, ?, now())`,
		disabledID, disabledUserID, "集成测试-停用账号设备", "web", "hash-disabled", time.Now().UTC().Add(24*time.Hour))
	// 停用账号名下已吊销的设备：停用判定必须优先于设备吊销判定
	mustExec(`INSERT INTO devices (id, user_id, device_name, platform, refresh_jti_hash, expires_at, created_at, revoked_at)
	          VALUES (?, ?, ?, ?, ?, ?, now(), now())`,
		disabledRevokedID, disabledUserID, "集成测试-停用账号已吊销设备", "web", "hash-disabled-revoked", time.Now().UTC().Add(24*time.Hour))

	mgr := jwtx.NewManager(verifierTestSecret, 15*time.Minute, 30*24*time.Hour)
	v := NewDBVerifier(mgr, db)
	ctx := context.Background()

	// 有效：通过并返回身份
	tok, _, err := mgr.IssueAccess(testUserID, validID)
	if err != nil {
		t.Fatal(err)
	}
	idy, err := v.VerifyAccess(ctx, tok)
	if err != nil {
		t.Fatalf("有效设备应通过: %v", err)
	}
	if idy.UserID != testUserID || idy.DeviceID != validID {
		t.Fatalf("身份不对: %+v", idy)
	}

	// 已吊销：401
	tok, _, _ = mgr.IssueAccess(testUserID, revokedID)
	if _, err := v.VerifyAccess(ctx, tok); err == nil {
		t.Fatal("已吊销设备应被拒绝")
	} else {
		assertUnauthorized(t, err)
	}

	// 已过期：401
	tok, _, _ = mgr.IssueAccess(testUserID, expiredID)
	if _, err := v.VerifyAccess(ctx, tok); err == nil {
		t.Fatal("刷新令牌已过期的设备应被拒绝")
	} else {
		assertUnauthorized(t, err)
	}

	// 坏令牌：401，且不触库
	if _, err := v.VerifyAccess(ctx, "not-a-token"); err == nil {
		t.Fatal("坏令牌应被拒绝")
	} else {
		assertUnauthorized(t, err)
	}

	// 账号已停用：设备仍有效也返回 403/11110
	tok, _, _ = mgr.IssueAccess(disabledUserID, disabledID)
	_, err = v.VerifyAccess(ctx, tok)
	if err == nil {
		t.Fatal("停用账号的访问令牌应被拒绝")
	}
	be := errs.From(err)
	if be.Code != 11110 || be.HTTP != http.StatusForbidden {
		t.Fatalf("停用账号应 403/11110，得到 %d/%d", be.HTTP, be.Code)
	}

	// 停用 + 设备已吊销的组合：停用优先，仍是 403/11110（不是 401）
	tok, _, _ = mgr.IssueAccess(disabledUserID, disabledRevokedID)
	_, err = v.VerifyAccess(ctx, tok)
	if err == nil {
		t.Fatal("停用账号且设备已吊销的访问令牌应被拒绝")
	}
	be = errs.From(err)
	if be.Code != 11110 || be.HTTP != http.StatusForbidden {
		t.Fatalf("停用优先：应 403/11110，得到 %d/%d", be.HTTP, be.Code)
	}
}
