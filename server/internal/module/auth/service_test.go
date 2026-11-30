package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/passwordx"
)

// 测试一律用明显的假密钥（仓库规约），与生产无关；长度必须满足 jwtx 的
// 最小长度断言（32 字节），不是真实密钥。
const unitTestSecret = "unit-test-secret-not-a-real-key-with-extra-padding"

// testLogger 静默日志器，单测不输出。
func testLogger() zerolog.Logger { return zerolog.Nop() }

// fakeRepo 是内存版 repo，用与 SQL 等价的语义支撑 service 单测。
type fakeRepo struct {
	byEmail map[string]*User
	byID    map[string]*User
	devices map[string]*Device
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		byEmail: map[string]*User{},
		byID:    map[string]*User{},
		devices: map[string]*Device{},
	}
}

func (f *fakeRepo) FindUserByEmail(_ context.Context, email string) (*User, error) {
	if u, ok := f.byEmail[email]; ok {
		return u, nil
	}
	return nil, nil
}

func (f *fakeRepo) FindUserByID(_ context.Context, id string) (*User, error) {
	if u, ok := f.byID[id]; ok {
		return u, nil
	}
	return nil, nil
}

// FindEmailsByIDs 与批量 SQL 同语义：按 ID 取存在的邮箱。
func (f *fakeRepo) FindEmailsByIDs(_ context.Context, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		if u, ok := f.byID[id]; ok {
			out[id] = u.Email
		}
	}
	return out, nil
}

// MergePreferences 与 SQL 的 jsonb 合并同语义：只覆盖给定键，其余键保留。
func (f *fakeRepo) MergePreferences(_ context.Context, userID string, patch map[string]any) error {
	u, ok := f.byID[userID]
	if !ok {
		return nil
	}
	if u.Preferences == nil {
		u.Preferences = map[string]any{}
	}
	for k, v := range patch {
		u.Preferences[k] = v
	}
	return nil
}

// FindPreferences 与窄查询同语义：只投影 preferences 列；不存在或已注销
// 返回 found=false。
func (f *fakeRepo) FindPreferences(_ context.Context, userID string) (map[string]any, bool, error) {
	u, ok := f.byID[userID]
	if !ok || u.DeletedAt != nil {
		return nil, false, nil
	}
	if u.Preferences == nil {
		return map[string]any{}, true, nil
	}
	return u.Preferences, true, nil
}

func (f *fakeRepo) CreateUser(_ context.Context, u *User) error {
	if _, ok := f.byEmail[u.Email]; ok {
		return errDuplicateEmail
	}
	f.byEmail[u.Email] = u
	f.byID[u.ID] = u
	return nil
}

func (f *fakeRepo) UpdateProfile(_ context.Context, userID string, up ProfileUpdate) error {
	u, ok := f.byID[userID]
	if !ok {
		return nil
	}
	if up.Nickname != nil {
		u.Nickname = *up.Nickname
	}
	if up.AvatarSet {
		u.AvatarFileID = up.Avatar
	}
	return nil
}

// ReferencedAvatarFileIDs 与 SQL 同语义：未注销且头像非空的用户的头像文件 ID 全集。
func (f *fakeRepo) ReferencedAvatarFileIDs(_ context.Context) (map[string]struct{}, error) {
	out := map[string]struct{}{}
	for _, u := range f.byID {
		if u.DeletedAt == nil && u.AvatarFileID != nil && *u.AvatarFileID != "" {
			out[*u.AvatarFileID] = struct{}{}
		}
	}
	return out, nil
}

func (f *fakeRepo) UpdatePasswordHash(_ context.Context, userID, hash string) error {
	if u, ok := f.byID[userID]; ok {
		u.PasswordHash = hash
	}
	return nil
}

// SetPasswordAndRevokeDevices 内存版：写新哈希、清强制改密标记并吊销设备
// （与 SQL 事务版同语义，内存实现天然原子）。
func (f *fakeRepo) SetPasswordAndRevokeDevices(_ context.Context, userID, hash, exceptID string) ([]string, error) {
	if u, ok := f.byID[userID]; ok {
		u.PasswordHash = hash
		u.MustChangePassword = false
	}
	return f.RevokeUserDevices(context.Background(), userID, exceptID)
}

// ResetPasswordAndRevokeDevices 内存版：写重置哈希、强制改密标记置真并吊销全部设备。
func (f *fakeRepo) ResetPasswordAndRevokeDevices(_ context.Context, userID, hash string) ([]string, error) {
	if u, ok := f.byID[userID]; ok {
		u.PasswordHash = hash
		u.MustChangePassword = true
	}
	return f.RevokeUserDevices(context.Background(), userID, "")
}

// UpdateAdminFieldsAndRevokeDevices 内存版：按字段更新并吊销全部设备。
func (f *fakeRepo) UpdateAdminFieldsAndRevokeDevices(ctx context.Context, userID string, fields map[string]any) ([]string, error) {
	if err := f.UpdateAdminFields(ctx, userID, fields); err != nil {
		return nil, err
	}
	return f.RevokeUserDevices(ctx, userID, "")
}

func (f *fakeRepo) TouchLastLogin(_ context.Context, userID string, at time.Time) error {
	if u, ok := f.byID[userID]; ok {
		u.LastLoginAt = &at
	}
	return nil
}

func (f *fakeRepo) UpdateAdminFields(_ context.Context, userID string, fields map[string]any) error {
	u, ok := f.byID[userID]
	if !ok {
		return nil
	}
	if v, ok := fields["nickname"].(string); ok {
		u.Nickname = v
	}
	if v, ok := fields["role"].(string); ok {
		u.Role = v
	}
	if v, ok := fields["status"].(string); ok {
		u.Status = v
	}
	// 重置密码路径写这两列：与 SQL 版同语义
	if v, ok := fields["password_hash"].(string); ok {
		u.PasswordHash = v
	}
	if v, ok := fields["must_change_password"].(bool); ok {
		u.MustChangePassword = v
	}
	return nil
}

// ListUsersForAdmin 内存版：搜索按邮箱/昵称子串，role/status 精确，创建时间倒序。
func (f *fakeRepo) ListUsersForAdmin(_ context.Context, q AdminUserQuery, offset, limit int) ([]*User, int64, error) {
	var mine []*User
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	for _, u := range f.byID {
		if q.Role != "" && u.Role != q.Role {
			continue
		}
		if q.Status != "" && u.Status != q.Status {
			continue
		}
		if needle != "" &&
			!strings.Contains(strings.ToLower(u.Email), needle) &&
			!strings.Contains(strings.ToLower(u.Nickname), needle) {
			continue
		}
		mine = append(mine, u)
	}
	sort.Slice(mine, func(i, j int) bool {
		if !mine[i].CreatedAt.Equal(mine[j].CreatedAt) {
			return mine[i].CreatedAt.After(mine[j].CreatedAt)
		}
		return mine[i].ID > mine[j].ID
	})
	total := int64(len(mine))
	if offset >= len(mine) {
		return nil, total, nil
	}
	end := offset + limit
	if end > len(mine) {
		end = len(mine)
	}
	return mine[offset:end], total, nil
}

func (f *fakeRepo) AvatarFileInUse(_ context.Context, userID, fileID string) (bool, error) {
	u, ok := f.byID[userID]
	if !ok || u.AvatarFileID == nil {
		return false, nil
	}
	return *u.AvatarFileID == fileID, nil
}

func (f *fakeRepo) CreateDevice(_ context.Context, d *Device) error {
	f.devices[d.ID] = d
	return nil
}

func (f *fakeRepo) FindDevice(_ context.Context, id string) (*Device, error) {
	if d, ok := f.devices[id]; ok {
		return d, nil
	}
	return nil, nil
}

func (f *fakeRepo) ListDevicesByUser(_ context.Context, userID string, offset, limit int) ([]*Device, int64, error) {
	// 与 SQL 口径一致：只列仍有效的会话（未吊销且未过期）
	var all []*Device
	for _, d := range f.devices {
		if d.UserID == userID && d.RevokedAt == nil && d.ExpiresAt.After(time.Now()) {
			all = append(all, d)
		}
	}
	// 与 SQL 口径一致：最近活跃倒序，缺失排最后，再按登录时间倒序
	sort.Slice(all, func(i, j int) bool {
		ti, tj := time.Time{}, time.Time{}
		if all[i].LastActiveAt != nil {
			ti = *all[i].LastActiveAt
		}
		if all[j].LastActiveAt != nil {
			tj = *all[j].LastActiveAt
		}
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return all[i].CreatedAt.After(all[j].CreatedAt)
	})
	total := int64(len(all))
	if offset >= len(all) {
		return nil, total, nil
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], total, nil
}

// RotateDeviceSession 原子轮换：仅当表里的当前哈希仍等于 expectHash 时更新
// （与 SQL 条件更新语义一致），返回是否轮换成功。
func (f *fakeRepo) RotateDeviceSession(_ context.Context, deviceID, expectHash, newHash string, expiresAt, lastActive time.Time) (bool, error) {
	d, ok := f.devices[deviceID]
	if !ok || d.RefreshJTIHash != expectHash {
		return false, nil
	}
	d.RefreshJTIHash = newHash
	d.ExpiresAt = expiresAt
	d.LastActiveAt = &lastActive
	return true, nil
}

// RevokeDevice 内存版与 SQL 同语义：UPDATE 的 WHERE 同时匹配 id 与 user_id，
// 返回是否吊销到行（0 行表示设备不存在或不属于该用户）。
func (f *fakeRepo) RevokeDevice(_ context.Context, userID, deviceID string) (bool, error) {
	d, ok := f.devices[deviceID]
	if !ok || d.UserID != userID {
		return false, nil
	}
	now := time.Now()
	d.RevokedAt = &now
	return true, nil
}

func (f *fakeRepo) RevokeUserDevices(_ context.Context, userID, exceptID string) ([]string, error) {
	var ids []string
	now := time.Now()
	for _, d := range f.devices {
		if d.UserID != userID || d.RevokedAt != nil {
			continue
		}
		if exceptID != "" && d.ID == exceptID {
			continue
		}
		d.RevokedAt = &now
		ids = append(ids, d.ID)
	}
	return ids, nil
}

// PruneStaleDevices 内存版语义与真实 SQL 一致：删「已吊销超过 before」「已过期
// 超过 before」的设备行（expires_at 列非空，无 NULL 分支），按 limit 分批
// 累计返回总数（钉住分批语义）。
func (f *fakeRepo) PruneStaleDevices(_ context.Context, before time.Time, limit int) (int64, error) {
	var doomed []string
	for _, d := range f.devices {
		if (d.RevokedAt != nil && d.RevokedAt.Before(before)) ||
			d.ExpiresAt.Before(before) {
			doomed = append(doomed, d.ID)
		}
	}
	var total int64
	for len(doomed) > 0 {
		batch := doomed
		if len(batch) > limit {
			batch = batch[:limit]
		}
		for _, id := range batch {
			delete(f.devices, id)
		}
		total += int64(len(batch))
		doomed = doomed[len(batch):]
	}
	return total, nil
}

// fakeLimiter 是内存版限流器，阈值口径与 Redis 实现一致；带锁（并发刷新
// 的用例会同时打同一只桶）。
type fakeLimiter struct {
	mu     sync.Mutex
	counts map[string]int
}

func newFakeLimiter() *fakeLimiter { return &fakeLimiter{counts: map[string]int{}} }

func (f *fakeLimiter) Attempt(_ context.Context, bucket string, limit int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[bucket]++
	return f.counts[bucket] <= limit, nil
}

func (f *fakeLimiter) Peek(_ context.Context, bucket string, limit int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[bucket] < limit, nil
}

func (f *fakeLimiter) Record(_ context.Context, bucket string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[bucket]++
	return nil
}

// Release 实现 AttemptLimiter（回退一次计数，钳到 0）。
func (f *fakeLimiter) Release(_ context.Context, bucket string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts[bucket] > 0 {
		f.counts[bucket]--
	}
	return nil
}

// failLimiter 是Always 故障的限流器：用于验证 service 层的进程内降级。
type failLimiter struct{}

func (failLimiter) Attempt(_ context.Context, _ string, _ int) (bool, error) {
	return false, errors.New("redis down")
}

func (failLimiter) Peek(_ context.Context, _ string, _ int) (bool, error) {
	return false, errors.New("redis down")
}

func (failLimiter) Record(_ context.Context, _ string) error {
	return errors.New("redis down")
}

func (failLimiter) Release(_ context.Context, _ string) error {
	return errors.New("redis down")
}

// newTestService 组装被测 service：真 jwtx（真实签发/解析）+ 假 repo/限流器。
// l 为 nil 时须显式归一成空接口 nil，否则 (*fakeLimiter)(nil) 会包成非 nil 接口。
func newTestService(r *fakeRepo, l *fakeLimiter) *service {
	mgr := jwtx.NewManager(unitTestSecret, 15*time.Minute, 30*24*time.Hour)
	var lim AttemptLimiter
	if l != nil {
		lim = l
	}
	return NewService(r, lim, NewJWTIssuer(mgr), testLogger())
}

// assertCode 断言错误是预期的业务码与 HTTP 状态。
func assertCode(t *testing.T, err error, want *errs.Error) {
	t.Helper()
	if err == nil {
		t.Fatal("应返回错误")
	}
	be := errs.From(err)
	if be.Code != want.Code || be.HTTP != want.HTTP {
		t.Fatalf("应为业务码 %d(HTTP %d)，得到 %d(HTTP %d): %v",
			want.Code, want.HTTP, be.Code, be.HTTP, err)
	}
}

// 注册与邀请码体系的用例已随功能移除：账号一律由管理员创建
// （管理员开户路径的用例见 admin_service_test.go）。

// seedUser 写入一个用户（Argon2id 真实哈希）。
func seedUser(t *testing.T, f *fakeRepo, email, password, status string) *User {
	t.Helper()
	hash, err := passwordx.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	u := &User{
		ID:           fmt.Sprintf("01960000-0000-7000-8000-%012d", len(f.byID)+1),
		Email:        email,
		PasswordHash: hash,
		Nickname:     "种子用户",
		Role:         roleUser,
		Status:       status,
		CreatedAt:    time.Now(),
	}
	f.byEmail[email] = u
	f.byID[u.ID] = u
	return u
}

// ── 登录 ──

// 登录成功：创建设备会话，令牌可解析且 jti 哈希与设备一致。
func TestLoginSuccess(t *testing.T) {
	f := newFakeRepo()
	l := newFakeLimiter()
	s := newTestService(f, l)
	u := seedUser(t, f, "login@example.com", "password-123", statusActive)

	session, err := s.Login(context.Background(), LoginInput{
		Email: "Login@Example.com", Password: "password-123",
		DeviceName: "Chrome 130 / Windows", Platform: "web", IP: "203.0.113.9",
	})
	if err != nil {
		t.Fatalf("登录应成功: %v", err)
	}
	if session.User.ID != u.ID {
		t.Fatalf("应返回登录用户: %+v", session.User)
	}
	if session.Token.TokenType != tokenTypeBearer {
		t.Fatalf("token_type 应为 Bearer: %+v", session.Token)
	}
	if session.Token.AccessTokenExpiresIn <= 0 || session.Token.RefreshTokenExpiresIn <= 0 {
		t.Fatalf("有效期秒数应为正: %+v", session.Token)
	}
	// 恰好创建一台设备，且刷新令牌 jti 哈希与表一致
	if len(f.devices) != 1 {
		t.Fatalf("应创建一台设备，实际 %d 台", len(f.devices))
	}
	var dev *Device
	for _, d := range f.devices {
		dev = d
	}
	_, devID, jti, err := NewJWTIssuer(jwtx.NewManager(unitTestSecret, time.Minute, time.Hour)).
		ParseRefresh(*session.Token.RefreshToken)
	if err != nil {
		t.Fatalf("刷新令牌应可解析: %v", err)
	}
	if devID != dev.ID || dev.RefreshJTIHash != sha256Hex(jti) {
		t.Fatalf("设备记录应与刷新令牌绑定: dev=%s jti匹配=%v", dev.ID, dev.RefreshJTIHash == sha256Hex(jti))
	}
	if dev.UserID != u.ID || dev.Platform != "web" || dev.RevokedAt != nil {
		t.Fatalf("设备记录字段不对: %+v", dev)
	}
	if l.counts[limiterBucket("login", "203.0.113.9", "login@example.com")] != 0 {
		t.Fatal("登录成功不应计入失败次数")
	}
}

// 密码错误按 401 且计入失败次数。
func TestLoginWrongPassword(t *testing.T) {
	f := newFakeRepo()
	l := newFakeLimiter()
	s := newTestService(f, l)
	seedUser(t, f, "wrongpw@example.com", "password-123", statusActive)

	_, err := s.Login(context.Background(), LoginInput{
		Email: "wrongpw@example.com", Password: "not-the-password",
		DeviceName: "d", Platform: "web", IP: "203.0.113.10",
	})
	assertCode(t, err, errBadCredentials)
	if l.counts[limiterBucket("login", "203.0.113.10", "wrongpw@example.com")] != 1 {
		t.Fatal("登录失败应计入限流计数")
	}
}

// 用户不存在同样按 401（不暴露邮箱是否存在）。
func TestLoginUnknownEmail(t *testing.T) {
	s := newTestService(newFakeRepo(), newFakeLimiter())
	_, err := s.Login(context.Background(), LoginInput{
		Email: "ghost@example.com", Password: "whatever-psw", DeviceName: "d", Platform: "web",
	})
	assertCode(t, err, errBadCredentials)
}

// 禁用账号按 403，即使密码正确。
func TestLoginDisabled(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	seedUser(t, f, "captive@example.com", "password-123", statusDisabled)

	_, err := s.Login(context.Background(), LoginInput{
		Email: "captive@example.com", Password: "password-123", DeviceName: "d", Platform: "web",
	})
	assertCode(t, err, errAccountDisabled)
	if len(f.devices) != 0 {
		t.Fatal("禁用账号不应创建设备会话")
	}
}

// 登录失败 15 分钟窗口内超过 10 次 → 429。
func TestLoginRateLimited(t *testing.T) {
	f := newFakeRepo()
	l := newFakeLimiter()
	s := newTestService(f, l)
	seedUser(t, f, "hammer@example.com", "password-123", statusActive)

	in := LoginInput{Email: "hammer@example.com", Password: "bad-psw-00001", DeviceName: "d", Platform: "web", IP: "203.0.113.11"}
	for i := 0; i < limiterMaxAttempts; i++ {
		if _, err := s.Login(context.Background(), in); err == nil {
			t.Fatalf("第 %d 次失败登录应返回错误", i+1)
		}
	}
	_, err := s.Login(context.Background(), in)
	assertCode(t, err, errs.ErrRateLimited)
	// 换一个邮箱（同 IP）不受影响：限流按 IP+邮箱 分桶
	in2 := in
	in2.Email = "other@example.com"
	if _, err := s.Login(context.Background(), in2); err == nil {
		t.Fatal("其他桶第一次失败仍应报凭据错误而非 429")
	} else if errs.From(err).Code == errs.CodeRateLimited {
		t.Fatal("不同邮箱不应共享限流桶")
	}
}

// ── 刷新 ──

// loginFor 在指定用户名下创建一个会话，返回刷新令牌与设备。
// 平台固定 android：刷新类用例都经请求体送令牌（web 设备只认 Cookie，
// 令牌在 HttpOnly Cookie 里，service 层拿不到）。
func loginFor(t *testing.T, s *service, f *fakeRepo, email, password string) (string, *Device) {
	t.Helper()
	session, err := s.Login(context.Background(), LoginInput{
		Email: email, Password: password, DeviceName: "d", Platform: "android",
	})
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}
	var dev *Device
	for _, d := range f.devices {
		if d.UserID == session.User.ID {
			dev = d
		}
	}
	return *session.Token.RefreshToken, dev
}

// loginDevice 在指定用户名下再登录一台设备，返回刷新令牌（多设备场景用）。
func loginDevice(t *testing.T, s *service, f *fakeRepo, email, password, deviceName, platform string) string {
	t.Helper()
	session, err := s.Login(context.Background(), LoginInput{
		Email: email, Password: password, DeviceName: deviceName, Platform: platform,
	})
	if err != nil {
		t.Fatalf("登录 %s 失败: %v", deviceName, err)
	}
	return *session.Token.RefreshToken
}

// 刷新限流按设备计：同一 IP 下另一台设备互不影响；单台设备超过额度返回 429。
func TestRefreshRateLimitPerDevice(t *testing.T) {
	f := newFakeRepo()
	lim := newFakeLimiter()
	s := newTestService(f, lim)
	seedUser(t, f, "refrlimit@example.com", "password-123", statusActive)
	tokA, _ := loginFor(t, s, f, "refrlimit@example.com", "password-123")
	tokB := loginDevice(t, s, f, "refrlimit@example.com", "password-123", "手机", "android")
	sharedIP := "203.0.113.50"

	// 设备 A 连续刷新：额度内全部成功（每次轮换，始终用最新令牌）
	for i := 0; i < limiterRefreshDeviceMax; i++ {
		pair, err := s.Refresh(context.Background(), sharedIP, testUA, tokA, RefreshFromBody)
		if err != nil {
			t.Fatalf("设备 A 第 %d 次刷新（额度内）不应被限流: %v", i+1, err)
		}
		tokA = *pair.RefreshToken
	}
	// 超过设备额度 → 429
	_, err := s.Refresh(context.Background(), sharedIP, testUA, tokA, RefreshFromBody)
	assertCode(t, err, errs.ErrRateLimited)
	// 同一 IP 的设备 B 不受影响
	if _, err := s.Refresh(context.Background(), sharedIP, testUA, tokB, RefreshFromBody); err != nil {
		t.Fatalf("同一 IP 下另一台设备不应被限流: %v", err)
	}
	// 桶按设备分：至少两个设备桶，且不出现按 IP 计的刷新桶。登录尝试的桶
	// （authrl:login:）在两次成功登录后已回退计数，键残留属正常
	deviceBuckets := 0
	for bucket := range lim.counts {
		switch {
		case strings.HasPrefix(bucket, "authrl:refresh:device:"):
			deviceBuckets++
		case strings.HasPrefix(bucket, "authrl:login:"), strings.HasPrefix(bucket, "authrl:pwd:"):
		default:
			t.Fatalf("不应出现其他桶: %s", bucket)
		}
	}
	if deviceBuckets < 2 {
		t.Fatalf("应存在两个设备桶，实际 %v", lim.counts)
	}
}

// 非法令牌按 IP 限流且不影响正常设备：额度内 401，超限 429，正常设备照常续期。
func TestRefreshBadTokenRateLimitedByIP(t *testing.T) {
	f := newFakeRepo()
	lim := newFakeLimiter()
	s := newTestService(f, lim)
	seedUser(t, f, "refrbad@example.com", "password-123", statusActive)
	valid, _ := loginFor(t, s, f, "refrbad@example.com", "password-123")
	ip := "203.0.113.51"

	// 非法令牌额度内返回 401
	for i := 0; i < limiterRefreshIPMax; i++ {
		if _, err := s.Refresh(context.Background(), ip, testUA, "garbage-token", RefreshFromBody); err == nil {
			t.Fatalf("非法令牌第 %d 次应被拒绝", i+1)
		} else if be := errs.From(err); be.HTTP != http.StatusUnauthorized {
			t.Fatalf("非法令牌额度内应 401，得到 %d", be.HTTP)
		}
	}
	// 超过 IP 额度 → 429
	_, err := s.Refresh(context.Background(), ip, testUA, "garbage-token", RefreshFromBody)
	assertCode(t, err, errs.ErrRateLimited)
	// 同 IP 的正常设备照常刷新（不与非法桶共用）
	if _, err := s.Refresh(context.Background(), ip, testUA, valid, RefreshFromBody); err != nil {
		t.Fatalf("正常设备不应被非法令牌的限流误伤: %v", err)
	}
	// 桶隔离：IP 桶与设备桶是不同的键
	var hasIPBucket, hasDeviceBucket bool
	for bucket := range lim.counts {
		switch {
		case strings.HasPrefix(bucket, "authrl:refresh:ip:"):
			hasIPBucket = true
		case strings.HasPrefix(bucket, "authrl:refresh:device:"):
			hasDeviceBucket = true
		}
	}
	if !hasIPBucket || !hasDeviceBucket {
		t.Fatalf("应同时存在 IP 桶与设备桶，实际 %v", lim.counts)
	}
}

// 刷新轮换：旧刷新令牌立即作废；用旧令牌重放会吊销整台设备。
func TestRefreshRotationAndReplay(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	seedUser(t, f, "refresh@example.com", "password-123", statusActive)
	oldRefresh, dev := loginFor(t, s, f, "refresh@example.com", "password-123")
	oldHash := dev.RefreshJTIHash

	pair, err := s.Refresh(context.Background(), "203.0.113.12", testUA, oldRefresh, RefreshFromBody)
	if err != nil {
		t.Fatalf("刷新应成功: %v", err)
	}
	if *pair.RefreshToken == oldRefresh {
		t.Fatal("刷新应轮换出新的刷新令牌")
	}
	if dev.RefreshJTIHash == oldHash {
		t.Fatal("轮换后设备应记录新的 jti 哈希")
	}

	// 重放旧刷新令牌：jti 哈希对不上 → 吊销设备 + 401
	_, err = s.Refresh(context.Background(), "203.0.113.12", testUA, oldRefresh, RefreshFromBody)
	assertCode(t, err, errSessionInvalid)
	if dev.RevokedAt == nil {
		t.Fatal("重放命中后应吊销该设备")
	}
	// 重放后连最新令牌也失效（设备已吊销）
	if _, err := s.Refresh(context.Background(), "203.0.113.12", testUA, *pair.RefreshToken, RefreshFromBody); err == nil {
		t.Fatal("设备被吊销后新刷新令牌也应被拒")
	}
}

// 设备被远程下线后，刷新令牌随之失效。
func TestRefreshRevokedDevice(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	seedUser(t, f, "revoked@example.com", "password-123", statusActive)
	refresh, dev := loginFor(t, s, f, "revoked@example.com", "password-123")

	if err := s.RevokeDevice(context.Background(), dev.UserID, "other-device", dev.ID); err != nil {
		t.Fatalf("下线设备失败: %v", err)
	}
	_, err := s.Refresh(context.Background(), "", testUA, refresh, RefreshFromBody)
	assertCode(t, err, errSessionInvalid)
}

// 刷新令牌被篡改或格式非法 → 401。
func TestRefreshBadToken(t *testing.T) {
	s := newTestService(newFakeRepo(), nil)
	for _, tok := range []string{"", "not-a-token"} {
		if tok == "" {
			continue // 空令牌在 handler 层被必填校验拦下
		}
		if _, err := s.Refresh(context.Background(), "", testUA, tok, RefreshFromBody); err == nil {
			t.Fatal("非法刷新令牌应被拒绝")
		} else if be := errs.From(err); be.HTTP != http.StatusUnauthorized {
			t.Fatalf("应为 401，得到 %d", be.HTTP)
		}
	}
}

// ── 登出 ──

// 缺省登出只吊销当前设备。
func TestLogoutCurrentDeviceOnly(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	seedUser(t, f, "logout1@example.com", "password-123", statusActive)
	cur, devCur := loginFor(t, s, f, "logout1@example.com", "password-123")

	// 同用户再登一台设备
	otherSession, err := s.Login(context.Background(), LoginInput{
		Email: "logout1@example.com", Password: "password-123", DeviceName: "手机", Platform: "android",
	})
	if err != nil {
		t.Fatal(err)
	}
	var devOther *Device
	for _, d := range f.devices {
		if d.ID != devCur.ID {
			devOther = d
		}
	}

	// 从当前设备登出
	_, curDeviceID, _, err := NewJWTIssuer(jwtx.NewManager(unitTestSecret, time.Minute, time.Hour)).
		ParseRefresh(cur)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Logout(context.Background(), devCur.UserID, curDeviceID, false); err != nil {
		t.Fatalf("登出失败: %v", err)
	}
	if devCur.RevokedAt == nil {
		t.Fatal("当前设备应被吊销")
	}
	if devOther.RevokedAt != nil {
		t.Fatal("其他设备不应被吊销")
	}
	// 其他设备的刷新令牌仍可用
	if _, err := s.Refresh(context.Background(), "", testUA, *otherSession.Token.RefreshToken, RefreshFromBody); err != nil {
		t.Fatalf("未登出设备的刷新应仍可用: %v", err)
	}

	// 登出幂等：重复登出自己的设备（可能已被并发吊销，UPDATE 0 行）仍按
	// 成功返回，不变 404；不存在或他人的设备仍按 404（归属守卫，见
	// security_guards_test.go）
	if err := s.Logout(context.Background(), devCur.UserID, curDeviceID, false); err != nil {
		t.Fatalf("重复登出应幂等成功: %v", err)
	}
	if err := s.Logout(context.Background(), devCur.UserID, "01960000-0000-7000-8000-00000000ffff", false); err == nil {
		t.Fatal("对不存在的设备登出应按 404 处理")
	}
}

// all_devices 登出吊销全部设备。
func TestLogoutAllDevices(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	seedUser(t, f, "logout2@example.com", "password-123", statusActive)
	_, devCur := loginFor(t, s, f, "logout2@example.com", "password-123")
	if _, err := s.Login(context.Background(), LoginInput{
		Email: "logout2@example.com", Password: "password-123", DeviceName: "手机", Platform: "android",
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.Logout(context.Background(), devCur.UserID, devCur.ID, true); err != nil {
		t.Fatalf("全设备登出失败: %v", err)
	}
	for _, d := range f.devices {
		if d.RevokedAt == nil {
			t.Fatalf("设备 %s 应被吊销", d.ID)
		}
	}
}

// ── 设备管理 ──

// is_current 只标当前设备；下线当前设备返回 400；下线他人设备返回 404。
func TestRevokeDeviceRules(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	seedUser(t, f, "devmgr@example.com", "password-123", statusActive)
	_, devCur := loginFor(t, s, f, "devmgr@example.com", "password-123")

	list, total, err := s.ListDevices(context.Background(), devCur.UserID, devCur.ID, 1, 20)
	if err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("设备列表不对: total=%d list=%d err=%v", total, len(list), err)
	}
	if !list[0].IsCurrent {
		t.Fatal("当前设备应标记 is_current")
	}

	if err := s.RevokeDevice(context.Background(), devCur.UserID, devCur.ID, devCur.ID); err == nil {
		t.Fatal("对当前设备下线应报错")
	} else if be := errs.From(err); be.Code != errRevokeCurrent.Code || be.HTTP != http.StatusBadRequest {
		t.Fatalf("应为 400 业务码 %d，得到 %+v", errRevokeCurrent.Code, be)
	}

	if err := s.RevokeDevice(context.Background(), devCur.UserID, devCur.ID, "01960000-0000-7000-8000-00000000ffff"); err == nil {
		t.Fatal("下线不存在的设备应报错")
	} else if errs.From(err).HTTP != http.StatusNotFound {
		t.Fatal("不存在的设备应返回 404")
	}
}

// 设备列表只列仍有效的会话：已登出（吊销）、被远程下线与已过期的设备
// 不再出现，total 与列表同口径；当前设备判定不受影响。
func TestListDevicesOnlyValidSessions(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	u := seedUser(t, f, "devvalid@example.com", "password-123", statusActive)
	curTok, _ := loginFor(t, s, f, "devvalid@example.com", "password-123")
	loginFor(t, s, f, "devvalid@example.com", "password-123")
	loginFor(t, s, f, "devvalid@example.com", "password-123")
	// fakeRepo.devices 是 map（迭代序随机）：当前设备从令牌里解出，
	// 其余两台一台登出、一台置为过期
	_, devCurID, _, err := NewJWTIssuer(jwtx.NewManager(unitTestSecret, time.Minute, time.Hour)).
		ParseRefresh(curTok)
	if err != nil {
		t.Fatalf("解析刷新令牌失败: %v", err)
	}
	var logoutID, expiredID string
	for _, d := range f.devices {
		if d.UserID != u.ID || d.ID == devCurID {
			continue
		}
		if logoutID == "" {
			logoutID = d.ID
		} else {
			expiredID = d.ID
		}
	}
	f.devices[expiredID].ExpiresAt = time.Now().Add(-time.Hour)

	if err := s.Logout(context.Background(), u.ID, logoutID, false); err != nil {
		t.Fatalf("登出失败: %v", err)
	}

	list, total, err := s.ListDevices(context.Background(), u.ID, devCurID, 1, 20)
	if err != nil {
		t.Fatalf("设备列表失败: %v", err)
	}
	if total != 1 || len(list) != 1 {
		t.Fatalf("只应列出当前设备（登出/过期的不算）: total=%d list=%d", total, len(list))
	}
	if list[0].ID != devCurID || !list[0].IsCurrent {
		t.Fatalf("列出的应是当前设备: %+v", list[0])
	}
}

// ── 资料 ──

// 三态更新：改昵称不动头像；显式传空清除头像；两项都不传报 422。
func TestUpdateProfileTriState(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	u := seedUser(t, f, "profile@example.com", "password-123", statusActive)
	avatar := "01960000-0000-7000-8000-00000000a001"
	if err := f.UpdateProfile(context.Background(), u.ID, ProfileUpdate{Avatar: &avatar, AvatarSet: true}); err != nil {
		t.Fatal(err)
	}

	newName := "新昵称"
	if _, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{Nickname: &newName}); err != nil {
		t.Fatalf("改昵称失败: %v", err)
	}
	got := f.byID[u.ID]
	if got.Nickname != "新昵称" || got.AvatarFileID == nil || *got.AvatarFileID != avatar {
		t.Fatalf("改昵称不应动头像: %+v", got)
	}

	// 清除头像：avatarSet 且 avatar 为 nil
	if _, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{AvatarSet: true}); err != nil {
		t.Fatalf("清除头像失败: %v", err)
	}
	if f.byID[u.ID].AvatarFileID != nil {
		t.Fatal("头像应已被清除")
	}

	if _, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{}); err == nil {
		t.Fatal("两项都不提供应报 422")
	} else if errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatal("空更新应返回 422")
	}
}

// fakeAvatarChecker 是 AvatarFileChecker 的假实现：按预设返回。
type fakeAvatarChecker struct {
	ok  bool
	err error
}

func (f fakeAvatarChecker) CheckAvatarFile(_ context.Context, _, _ string) (bool, error) {
	return f.ok, f.err
}

// 头像文件校验：不是本人的、非 avatar 用途的文件 → 422/11108；
// 合法文件放行；传 null（Avatar 为 nil）清除头像不校验。
func TestUpdateProfileAvatarValidation(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	u := seedUser(t, f, "avatar@example.com", "password-123", statusActive)
	s.SetAvatarChecker(fakeAvatarChecker{ok: false})

	bad := "01960000-0000-7000-8000-00000000b001"
	_, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{Avatar: &bad, AvatarSet: true})
	be := errs.From(err)
	if be.Code != 11108 || be.HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("无效头像应 422/11108，得到 %d/%v", be.Code, err)
	}
	if f.byID[u.ID].AvatarFileID != nil {
		t.Fatal("校验失败时不应写入头像")
	}

	// 合法文件放行
	s.SetAvatarChecker(fakeAvatarChecker{ok: true})
	good := "01960000-0000-7000-8000-00000000b002"
	if _, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{Avatar: &good, AvatarSet: true}); err != nil {
		t.Fatalf("合法头像应放行: %v", err)
	}
	if f.byID[u.ID].AvatarFileID == nil || *f.byID[u.ID].AvatarFileID != good {
		t.Fatal("头像应已写入")
	}

	// 传 null 清除头像：不触发校验
	s.SetAvatarChecker(fakeAvatarChecker{ok: false})
	if _, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{AvatarSet: true}); err != nil {
		t.Fatalf("清除头像不应校验: %v", err)
	}
	if f.byID[u.ID].AvatarFileID != nil {
		t.Fatal("头像应已被清除")
	}

	// 校验器基础设施故障按内部错误处理，不误报 422
	s.SetAvatarChecker(fakeAvatarChecker{err: errors.New("db down")})
	_, err = s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{Avatar: &good, AvatarSet: true})
	if errs.From(err).Code != errs.CodeInternal {
		t.Fatalf("校验器故障应转内部错误，得到 %v", err)
	}
}

// ── 改密 ──

// 改密成功后吊销除当前设备外的全部设备；新密码立即可用，旧密码失效。
func TestChangePasswordRevokesOthers(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	seedUser(t, f, "chgpw@example.com", "old-password-1", statusActive)
	curRefresh, devCur := loginFor(t, s, f, "chgpw@example.com", "old-password-1")
	otherSession, err := s.Login(context.Background(), LoginInput{
		Email: "chgpw@example.com", Password: "old-password-1", DeviceName: "手机", Platform: "android",
	})
	if err != nil {
		t.Fatal(err)
	}
	var devOther *Device
	for _, d := range f.devices {
		if d.ID != devCur.ID {
			devOther = d
		}
	}

	// 旧密码错误按 400
	if err := s.ChangePassword(context.Background(), devCur.UserID, devCur.ID, "wrong-old-psw", "new-password-1"); err == nil {
		t.Fatal("旧密码错误应报错")
	} else if be := errs.From(err); be.Code != errCurrentPasswordWrong.Code || be.HTTP != http.StatusBadRequest {
		t.Fatalf("应为 400 业务码 %d，得到 %+v", errCurrentPasswordWrong.Code, be)
	}

	if err := s.ChangePassword(context.Background(), devCur.UserID, devCur.ID, "old-password-1", "new-password-1"); err != nil {
		t.Fatalf("改密失败: %v", err)
	}
	if devOther.RevokedAt == nil {
		t.Fatal("其他设备应被吊销")
	}
	if devCur.RevokedAt != nil {
		t.Fatal("当前设备应保留登录态")
	}
	// 其他设备刷新被拒，当前设备仍可刷新
	if _, err := s.Refresh(context.Background(), "", testUA, *otherSession.Token.RefreshToken, RefreshFromBody); err == nil {
		t.Fatal("被吊销设备的刷新令牌应失效")
	}
	if _, err := s.Refresh(context.Background(), "", testUA, curRefresh, RefreshFromBody); err != nil {
		t.Fatalf("当前设备的刷新应仍可用: %v", err)
	}
	// 新密码可登录，旧密码不行
	if _, err := s.Login(context.Background(), LoginInput{
		Email: "chgpw@example.com", Password: "new-password-1", DeviceName: "d3", Platform: "web",
	}); err != nil {
		t.Fatalf("新密码应可登录: %v", err)
	}
	if _, err := s.Login(context.Background(), LoginInput{
		Email: "chgpw@example.com", Password: "old-password-1", DeviceName: "d4", Platform: "web",
	}); err == nil {
		t.Fatal("旧密码应已失效")
	}
}

// ── 引导 ──

// 创建管理员：首次创建 admin 角色用户，重复执行幂等；占位密码引导失败。
func TestCreateAdminIdempotent(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	ctx := context.Background()

	if err := s.CreateAdmin(ctx, "Admin@Example.com", "real-admin-pass-1"); err != nil {
		t.Fatalf("首次引导应成功: %v", err)
	}
	u := f.byEmail["admin@example.com"]
	if u == nil {
		t.Fatal("管理员应被创建且邮箱小写化")
	}
	if u.Role != roleAdmin {
		t.Fatal("引导创建的应是 admin 角色")
	}
	if ok, err := passwordx.Verify("real-admin-pass-1", u.PasswordHash); err != nil || !ok {
		t.Fatal("管理员密码应可校验")
	}

	// 第二次执行：不重复创建，也不改密码
	if err := s.CreateAdmin(ctx, "admin@example.com", "another-pass-2222"); err != nil {
		t.Fatalf("重复引导应幂等跳过: %v", err)
	}
	if len(f.byID) != 1 {
		t.Fatalf("不应重复创建管理员，实际 %d 个用户", len(f.byID))
	}
	if ok, _ := passwordx.Verify("real-admin-pass-1", f.byEmail["admin@example.com"].PasswordHash); !ok {
		t.Fatal("原密码应保持不变")
	}

	// 占位密码：明确报错且不含密码值
	err := s.CreateAdmin(ctx, "new@example.com", "CHANGE_ME_admin_password")
	if err == nil {
		t.Fatal("占位密码应导致引导失败")
	}
	if strings.Contains(err.Error(), "CHANGE_ME_admin_password") {
		t.Fatal("错误信息不得回显配置值")
	}
	if !strings.Contains(err.Error(), "bootstrap.admin_password") {
		t.Fatal("错误信息应指明字段名")
	}
	if len(f.byID) != 1 {
		t.Fatal("占位密码时不应创建用户")
	}
}

// ── 跨模块查询 ──

func TestProviderLookup(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	u := seedUser(t, f, "provider@example.com", "password-123", statusActive)
	var p Provider = s

	byEmail, err := p.LookupByEmail(context.Background(), "Provider@Example.com")
	if err != nil || byEmail == nil || byEmail.ID != u.ID {
		t.Fatalf("按邮箱查摘要失败: %+v %v", byEmail, err)
	}
	byID, err := p.LookupByID(context.Background(), u.ID)
	if err != nil || byID == nil || byID.Email != "provider@example.com" {
		t.Fatalf("按 ID 查摘要失败: %+v %v", byID, err)
	}
	if ghost, err := p.LookupByEmail(context.Background(), "nobody@example.com"); err != nil || ghost != nil {
		t.Fatalf("不存在的用户应返回 nil: %+v %v", ghost, err)
	}
}

// 登录按尝试次数原子计数、成功回退：9 次失败后一次成功登录不受影响，
// 成功也不白白消耗额度（失败 10 次后第 11 次尝试才 429）。旧的两段式
// 「预检只查不计 + 失败再计数」在并发下有竞态，已被此口径取代。
func TestLoginAttemptCountingWithSuccessRollback(t *testing.T) {
	f := newFakeRepo()
	lim := newFakeLimiter()
	s := newTestService(f, lim)
	seedUser(t, f, "attempt@example.com", "password-123", statusActive)
	const ip = "203.0.113.60"

	// 前 limiterMaxAttempts-1 次失败：全部按凭据错误返回
	for i := 0; i < limiterMaxAttempts-1; i++ {
		_, err := s.Login(context.Background(), LoginInput{
			Email: "attempt@example.com", Password: "wrong-" + string(rune('a'+i)),
			DeviceName: "d", Platform: "web", IP: ip,
		})
		if errs.From(err).Code != errBadCredentials.Code {
			t.Fatalf("第 %d 次失败应是凭据错误: %v", i+1, err)
		}
	}

	// 凭据正确的登录应成功（预占的名额在成功后回退）
	session, err := s.Login(context.Background(), LoginInput{
		Email: "attempt@example.com", Password: "password-123",
		DeviceName: "d", Platform: "web", IP: ip,
	})
	if err != nil {
		t.Fatalf("额度内的成功登录不应被限流: %v", err)
	}
	if session.Token.AccessToken == "" {
		t.Fatal("成功登录应返回令牌")
	}

	// 第 limiterMaxAttempts 次尝试（失败）：仍在额度内
	_, err = s.Login(context.Background(), LoginInput{
		Email: "attempt@example.com", Password: "wrong-x", DeviceName: "d", Platform: "web", IP: ip,
	})
	if errs.From(err).Code != errBadCredentials.Code {
		t.Fatalf("第 %d 次尝试应在额度内: %v", limiterMaxAttempts, err)
	}

	// 超过额度 → 429
	_, err = s.Login(context.Background(), LoginInput{
		Email: "attempt@example.com", Password: "wrong-y", DeviceName: "d", Platform: "web", IP: ip,
	})
	assertCode(t, err, errs.ErrRateLimited)
}

// 并发登录的原子计数：同一时刻打满并发，越过额度的尝试必须当场 429，
// 不能像旧两段式那样「全部先过预检、再各自计数」把实际失败次数顶穿阈值。
func TestLoginConcurrentAttemptsRespectLimit(t *testing.T) {
	f := newFakeRepo()
	lim := newFakeLimiter()
	s := newTestService(f, lim)
	seedUser(t, f, "concurrency@example.com", "password-123", statusActive)
	const ip = "203.0.113.61"
	const total = limiterMaxAttempts * 2

	var wg sync.WaitGroup
	var badCred, limited atomic.Int64
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, err := s.Login(context.Background(), LoginInput{
				Email: "concurrency@example.com", Password: "wrong-" + string(rune('a'+n%26)),
				DeviceName: "d", Platform: "web", IP: ip,
			})
			switch errs.From(err).Code {
			case errBadCredentials.Code:
				badCred.Add(1)
			case errs.ErrRateLimited.Code:
				limited.Add(1)
			}
		}(i)
	}
	wg.Wait()

	if got := badCred.Load(); got > limiterMaxAttempts {
		t.Fatalf("越过额度的尝试应被 429 拦下：凭据错误 %d 次 > 阈值 %d", got, limiterMaxAttempts)
	}
	if limited.Load() == 0 {
		t.Fatalf("%d 个并发失败请求应至少触发一次 429", total)
	}
}

// B2 回归（单测层）：待改密码的用户凭据正确即登录成功，last_login_at
// 照常记录——强制改密的拦截在受保护路由的中间件，不在登录路径上。
func TestLoginTouchesLastLoginForMustChangePasswordUser(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	u := seedUser(t, f, "mustchange@example.com", "password-123", statusActive)
	u.MustChangePassword = true

	session, err := s.Login(context.Background(), LoginInput{
		Email: "mustchange@example.com", Password: "password-123",
		DeviceName: "d", Platform: "web", IP: "203.0.113.62",
	})
	if err != nil {
		t.Fatalf("待改密码的用户凭据正确应能登录: %v", err)
	}
	if !session.User.MustChangePassword {
		t.Fatal("登录响应应带待改密标记")
	}
	if f.byID[u.ID].LastLoginAt == nil {
		t.Fatal("登录成功应记录 last_login_at")
	}
}

// memoryLimiter：Release 回退计数且钳到 0；桶数超阈值时机会式清理过期桶，
// 故障降级长期运行不会把进程内存吃穿。
func TestMemoryLimiterReleaseAndSweep(t *testing.T) {
	m := newMemoryLimiter()
	ctx := context.Background()

	// Attempt → Release 回退一次；连 Release 到 0 以下不再下探
	for i := 0; i < 3; i++ {
		if _, err := m.Attempt(ctx, "rl:release", 2); err != nil {
			t.Fatalf("Attempt 不应报错: %v", err)
		}
	}
	for i := 0; i < 5; i++ {
		if err := m.Release(ctx, "rl:release"); err != nil {
			t.Fatalf("Release 不应报错: %v", err)
		}
	}
	m.mu.Lock()
	got := m.buckets["rl:release"].count
	m.mu.Unlock()
	if got != 0 {
		t.Fatalf("Release 应把计数钳到 0，得到 %d", got)
	}
	// 回退后额度恢复：limit=2 的桶可以再次通过两次
	for i := 0; i < 2; i++ {
		if allowed, _ := m.Attempt(ctx, "rl:release", 2); !allowed {
			t.Fatalf("回退后第 %d 次应在额度内", i+1)
		}
	}

	// 机会式清理：塞满过期桶后再计数，过期桶被整体清掉
	now := time.Now()
	for i := 0; i < memorySweepThreshold; i++ {
		m.buckets[fmt.Sprintf("stale%d", i)] = &memoryBucket{count: 1, expiresAt: now.Add(-time.Second)}
	}
	if _, err := m.Attempt(ctx, "fresh", 10); err != nil {
		t.Fatalf("Attempt 不应报错: %v", err)
	}
	m.mu.Lock()
	remaining := len(m.buckets)
	_, hasStale := m.buckets["stale0"]
	m.mu.Unlock()
	if hasStale {
		t.Fatalf("过期桶应被清理，仍残留 %d 个", remaining)
	}
	if remaining > 2 {
		t.Fatalf("清理后应只剩少量新桶，实际 %d", remaining)
	}
}
