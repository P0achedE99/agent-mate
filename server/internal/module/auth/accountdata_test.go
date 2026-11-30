package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/passwordx"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// TestLoginRejectedAfterDelete 注销后的账号不能再登录（403/15201），
// 与登录同一套哈希校验的 VerifyPassword 也统一返回 false。
func TestLoginRejectedAfterDelete(t *testing.T) {
	repo := newFakeRepo()
	hash, err := passwordHashForTest("right-password")
	if err != nil {
		t.Fatal(err)
	}
	u := &User{ID: "01962000-0000-7000-8000-00000000dead", Email: "gone@example.com",
		PasswordHash: hash, Role: roleUser, Status: statusActive}
	if err := repo.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	s := NewService(repo, nil, nil, testLogger())

	// 注销：标记 + 吊销全部登录态
	if err := s.MarkDeleted(context.Background(), u.ID); err != nil {
		t.Fatalf("MarkDeleted 不应失败: %v", err)
	}
	// 密码正确且已注销 → 403/15201（先验密码：避免凭邮箱探测注销状态）
	_, err = s.Login(context.Background(), LoginInput{Email: "gone@example.com", Password: "right-password"})
	be := errs.From(err)
	if be.Code != errAccountDeleted.Code || be.HTTP != 403 {
		t.Fatalf("注销后正确密码登录应 403/15201，got %v", err)
	}
	// 密码错误且已注销 → 统一凭据错误（不区分账号状态）
	_, err = s.Login(context.Background(), LoginInput{Email: "gone@example.com", Password: "wrong-password"})
	be = errs.From(err)
	if be.Code != errBadCredentials.Code || be.HTTP != 401 {
		t.Fatalf("注销后错误密码应统一凭据错误 401，got %v", err)
	}
	// 未注销账号密码错误 → 同一凭据错误
	_, err = s.Login(context.Background(), LoginInput{Email: "alive@example.com", Password: "wrong-password"})
	be = errs.From(err)
	if be.Code != errBadCredentials.Code {
		t.Fatalf("未注销错误密码应凭据错误，got %v", err)
	}
	// VerifyPassword 统一 false（不区分账号状态）
	if ok, err := s.VerifyPassword(context.Background(), u.ID, "right-password"); err != nil || ok {
		t.Fatalf("注销后 VerifyPassword 应 false，got ok=%v err=%v", ok, err)
	}
	// IsDeleted 为真
	deleted, err := s.IsDeleted(context.Background(), u.ID)
	if err != nil || !deleted {
		t.Fatalf("IsDeleted 应为真，got %v %v", deleted, err)
	}
	// 密码错误的口径统一（未注销账号输错密码）
	repo2 := newFakeRepo()
	u2 := &User{ID: "01962000-0000-7000-8000-00000000beef", Email: "alive@example.com",
		PasswordHash: hash, Role: roleUser, Status: statusActive}
	_ = repo2.CreateUser(context.Background(), u2)
	s2 := NewService(repo2, nil, nil, testLogger())
	if ok, err := s2.VerifyPassword(context.Background(), u2.ID, "wrong-password"); err != nil || ok {
		t.Fatalf("密码错应 false，got ok=%v err=%v", ok, err)
	}
}

// passwordHashForTest 计算测试密码哈希。
func passwordHashForTest(p string) (string, error) { return passwordx.Hash(p) }

// TestRefreshRejectedAfterDelete（P2-K）：注销后旧刷新令牌不能再换新
// （403/15201）。刷新令牌是持卡凭据，直接按注销状态拒绝（与登录不同，
// 这里没有可校验的密码）。
func TestRefreshRejectedAfterDelete(t *testing.T) {
	repo := newFakeRepo()
	hash, err := passwordHashForTest("right-password")
	if err != nil {
		t.Fatal(err)
	}
	uid := "01962000-0000-7000-8000-00000000cafe"
	u := &User{ID: uid, Email: "gone2@example.com", PasswordHash: hash, Role: roleUser, Status: statusActive}
	if err := repo.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	mgr := jwtx.NewManager(unitTestSecret, time.Minute, time.Hour)
	s := NewService(repo, nil, NewJWTIssuer(mgr), testLogger())

	// 签发一枚刷新令牌并把设备会话落到 fakeRepo（登录路径的等价前置）
	issuer := NewJWTIssuer(mgr)
	token, jti, _, err := issuer.IssueRefresh(uid, "device-1")
	if err != nil {
		t.Fatal(err)
	}
	sha := sha256Hex(jti)
	if err := repo.CreateDevice(context.Background(), &Device{
		ID: "device-1", UserID: uid, DeviceName: "test", Platform: "android",
		RefreshJTIHash: sha, ExpiresAt: time.Now().Add(time.Hour),
		CreatedAt: time.Now(), LastActiveAt: nil,
	}); err != nil {
		t.Fatal(err)
	}
	// 注销前可以正常续期
	if _, err := s.Refresh(context.Background(), "127.0.0.1:1", "ua", token, RefreshFromBody); err != nil {
		t.Fatalf("注销前续期应成功: %v", err)
	}
	// 注销：标记 + 吊销全部设备
	if err := s.MarkDeleted(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	// 注销后续期被拒（403/15201）
	_, err = s.Refresh(context.Background(), "127.0.0.1:1", "ua", token, RefreshFromBody)
	be := errs.From(err)
	if be.Code != errAccountDeleted.Code || be.HTTP != 403 {
		t.Fatalf("注销后续期应 403/15201，got %v", err)
	}
}

// TestExportAccountStripsSecrets（P2-K）：账号资料导出里不得出现密码哈希
// 与刷新令牌哈希（键名两种命名风格都查），夹具带真实的哈希形状。
func TestExportAccountStripsSecrets(t *testing.T) {
	repo := newFakeRepo()
	hash, err := passwordHashForTest("right-password")
	if err != nil {
		t.Fatal(err)
	}
	uid := "01962000-0000-7000-8000-00000000a11c"
	u := &User{ID: uid, Email: "secret@example.com", PasswordHash: hash, Role: roleUser, Status: statusActive}
	if err := repo.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateDevice(context.Background(), &Device{
		ID: "dev-1", UserID: uid, DeviceName: "web", Platform: "web",
		RefreshJTIHash: "abcdef0123456789-refresh-jti-hash", ExpiresAt: time.Now().Add(time.Hour),
		CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	s := NewService(repo, nil, nil, testLogger())
	out, err := s.ExportUserData(context.Background(), uid)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	norm := strings.ReplaceAll(strings.ToLower(string(raw)), "_", "")
	for _, banned := range []string{"passwordhash", "refreshjtihash", string(hash), "refresh-jti-hash"} {
		if strings.Contains(norm, banned) {
			t.Fatalf("账号导出不应包含 %s：%s", banned, raw)
		}
	}
}

// TestMarkDeletedLastAdminRace（P2-6）：最后管理员保护在条件更新内生效——
// 两个管理员并发注销时输家拿到 ErrLastAdmin；仅一名管理员时无法注销。
func TestMarkDeletedLastAdminRace(t *testing.T) {
	repo := newFakeRepo()
	hash, err := passwordHashForTest("right-password")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(id, email string) *User {
		return &User{ID: id, Email: email, PasswordHash: hash, Role: roleAdmin, Status: statusActive}
	}
	a := mk("01962000-0000-7000-8000-00000000a001", "admin1@example.com")
	b := mk("01962000-0000-7000-8000-00000000a002", "admin2@example.com")
	_ = repo.CreateUser(context.Background(), a)
	_ = repo.CreateUser(context.Background(), b)
	s := NewService(repo, nil, nil, testLogger())

	// 两个管理员都在：第一个注销成功，第二个（变成最后一人）被拒
	if err := s.MarkDeleted(context.Background(), a.ID); err != nil {
		t.Fatalf("双管理员时第一个注销应成功: %v", err)
	}
	err = s.MarkDeleted(context.Background(), b.ID)
	if !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("最后一个管理员注销应返回 ErrLastAdmin，got %v", err)
	}
	if errs.From(err).HTTP != 422 {
		t.Fatalf("应为 422/15205，got %v", err)
	}
}

// TestHardDeleteUserGuard（P0-1b，真实 SQL）：未注销的账号绝不能被硬删；
// 已注销的账号删除生效。需要真实 PostgreSQL（跑全量迁移）。
func TestHardDeleteUserGuard(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过硬删守卫集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := migrations.Up(mustSQLDB(t, db)); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	ctx := context.Background()
	r := newRepo(db)
	now := time.Now().UTC()

	mk := func(id, email string, deleted bool) {
		u := &User{ID: id, Email: email, PasswordHash: "x", Nickname: "n", Role: roleUser, Status: statusActive, Preferences: map[string]any{}}
		if deleted {
			u.DeletedAt = &now
		}
		if err := r.CreateUser(ctx, u); err != nil {
			// 共享库重跑：同邮箱已存在则忽略
			if !strings.Contains(err.Error(), "duplicate") && !errors.Is(err, errDuplicateEmail) {
				t.Fatalf("建用户失败: %v", err)
			}
			fresh, _ := r.FindUserByEmail(ctx, email)
			if fresh != nil && deleted {
				_, _ = r.MarkDeletedAndRevoke(ctx, fresh.ID, now)
			}
		}
	}
	alive := "01962000-0000-7000-8000-00000000b001"
	gone := "01962000-0000-7000-8000-00000000b002"
	mk(alive, "guard-alive@example.com", false)
	mk(gone, "guard-deleted@example.com", true)

	// 未注销：硬删必须被拒绝（0 行受影响返回错误）
	if err := r.HardDeleteUser(ctx, alive); err == nil {
		t.Fatal("未注销账号的硬删应返回错误")
	}
	if u, _ := r.FindUserByID(ctx, alive); u == nil {
		t.Fatal("未注销账号不应被硬删")
	}
	// 已注销：硬删生效
	if err := r.HardDeleteUser(ctx, gone); err != nil {
		t.Fatalf("已注销账号的硬删应成功: %v", err)
	}
	if u, _ := r.FindUserByID(ctx, gone); u != nil {
		t.Fatal("已注销账号应被硬删")
	}
}

// mustSQLDB 从 gorm.DB 取底层 sql.DB。
func mustSQLDB(t *testing.T, db *gorm.DB) *sql.DB {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	return sqlDB
}

// TestMarkDeletedAndRevokeConcurrentRealDB（P2-3，真实库并发）：两个事务
// 并发注销两名启用中的管理员——FOR UPDATE 串行化后只能有一个成功，
// 输家拿到 ErrLastAdmin。需要真实 PostgreSQL（跑全量迁移）。
func TestMarkDeletedAndRevokeConcurrentRealDB(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过并发注销集成测试")
	}
	db1, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	db2, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(mustSQLDB(t, db1)); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	ctx := context.Background()
	runTag := time.Now().Format("150405.000000000")

	// 两名启用中的管理员：邮箱与 ID 都每轮生成；用完即删（本用例的行参与
	// 「最后一个管理员」计数，残留在共享库里会毒化下一轮的胜负担负）
	r1 := newRepo(db1)
	id1, id2 := idgen.NewID(), idgen.NewID()
	for i, id := range []string{id1, id2} {
		u := &User{ID: id, Email: "race-admin-" + runTag + "-" + string(rune('a'+i)) + "@example.com",
			PasswordHash: "x", Nickname: "n", Role: roleAdmin, Status: statusActive, Preferences: map[string]any{}}
		if err := db1.Create(u).Error; err != nil {
			t.Fatalf("建管理员失败: %v", err)
		}
	}
	_ = r1
	t.Cleanup(func() {
		db1.Exec(`DELETE FROM devices WHERE user_id IN (?)`,
			db1.Raw(`SELECT id FROM users WHERE email LIKE 'race-admin-`+runTag+`%'`))
		db1.Exec(`DELETE FROM users WHERE email LIKE 'race-admin-` + runTag + `%'`)
	})

	// 栅栏：两个事务同时起跑
	barrier := make(chan struct{})
	var err1, err2 error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-barrier
		s1 := NewService(newRepo(db1), nil, nil, testLogger())
		err1 = s1.MarkDeleted(ctx, id1)
	}()
	go func() {
		defer wg.Done()
		<-barrier
		s2 := NewService(newRepo(db2), nil, nil, testLogger())
		err2 = s2.MarkDeleted(ctx, id2)
	}()
	close(barrier)
	wg.Wait()

	successes, lastAdmins := 0, 0
	for _, e := range []error{err1, err2} {
		switch {
		case e == nil:
			successes++
		case errors.Is(e, ErrLastAdmin):
			lastAdmins++
		default:
			t.Fatalf("并发注销出现意外错误: %v", e)
		}
	}
	if successes != 1 || lastAdmins != 1 {
		t.Fatalf("并发注销应恰好一胜一负（15205），got success=%d lastAdmin=%d", successes, lastAdmins)
	}
	// 数据库终态：恰好一名已注销、另一名仍在
	var deletedCount int64
	if err := db2.Raw(`SELECT count(*) FROM users WHERE role = 'admin' AND status = 'active' AND deleted_at IS NOT NULL
		AND email LIKE 'race-admin-` + runTag + `%'`).Scan(&deletedCount).Error; err != nil {
		t.Fatal(err)
	}
	if deletedCount != 1 {
		t.Fatalf("应恰好一名管理员被标记注销，got %d", deletedCount)
	}
}
