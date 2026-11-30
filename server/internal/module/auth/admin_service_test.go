package auth

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/passwordx"
)

// 管理员账号管理与随机初始密码的单测（假仓储，不连数据库）。

// 初始密码：16 位；字符集不含 0/O/1/l/I；至少一个字母一个数字；两次生成不同。
func TestRandomInitialPassword(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		pw, err := randomInitialPassword()
		if err != nil {
			t.Fatalf("生成失败: %v", err)
		}
		if runes := []rune(pw); len(runes) != initialPasswordLen {
			t.Fatalf("长度应为 %d，得到 %d", initialPasswordLen, len(runes))
		}
		for _, r := range pw {
			if strings.ContainsRune("0O1lI", r) {
				t.Fatalf("密码 %q 含易混淆字符 %q", pw, r)
			}
		}
		hasLetter, hasDigit := false, false
		for _, r := range pw {
			switch {
			case strings.ContainsRune(initialPasswordLetters, r):
				hasLetter = true
			case strings.ContainsRune(initialPasswordDigits, r):
				hasDigit = true
			default:
				t.Fatalf("密码 %q 含字符集外的字符 %q", pw, r)
			}
		}
		if !hasLetter || !hasDigit {
			t.Fatalf("密码 %q 应至少含一个字母和一个数字", pw)
		}
		seen[pw] = true
	}
	if len(seen) < 50 {
		t.Fatalf("50 次生成应互不相同，实际 %d 种", len(seen))
	}
}

func TestAdminCreateUser(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)

	// 成功：默认 role=user、标记为真、昵称缺省取邮箱前缀
	res, err := s.AdminCreateUser(context.Background(), AdminCreateRequest{
		Email: "New.User@Example.COM",
	})
	if err != nil {
		t.Fatalf("创建应成功: %v", err)
	}
	if res.User.Role != roleUser || !res.User.MustChangePassword {
		t.Fatalf("新账号应默认 user 且标记为真: %+v", res.User)
	}
	if res.User.Nickname != "new.user" {
		t.Fatalf("昵称缺省取邮箱前缀: %+v", res.User)
	}
	if len(res.InitialPassword) != initialPasswordLen {
		t.Fatalf("初始密码长度应为 16: %q", res.InitialPassword)
	}
	// 用初始密码可验证（哈希入库，明文只出现在响应里）
	if ok, err := passwordx.Verify(res.InitialPassword, f.byID[res.User.ID].PasswordHash); !ok || err != nil {
		t.Fatalf("初始密码应与库里的哈希匹配: %v", err)
	}

	// 邮箱已存在 → 409/11102
	_, err = s.AdminCreateUser(context.Background(), AdminCreateRequest{Email: "new.user@example.com"})
	if errs.From(err).Code != errEmailTaken.Code || errs.From(err).HTTP != 409 {
		t.Fatalf("重复邮箱应 409/11102: %v", err)
	}

	// 邮箱格式不合法 → 422
	if _, err := s.AdminCreateUser(context.Background(), AdminCreateRequest{Email: "not-an-email"}); errs.From(err).Code != errValidation.Code {
		t.Fatalf("非法邮箱应 422: %v", err)
	}

	// role 取值不合法 → 422
	if _, err := s.AdminCreateUser(context.Background(), AdminCreateRequest{
		Email: "role-bad@example.com", Role: "root",
	}); errs.From(err).Code != errValidation.Code {
		t.Fatalf("非法 role 应 422: %v", err)
	}

	// 显式 role=admin 且昵称合法 → 生效
	res2, err := s.AdminCreateUser(context.Background(), AdminCreateRequest{
		Email: "boss@example.com", Nickname: "管理员二号", Role: roleAdmin,
	})
	if err != nil {
		t.Fatalf("创建管理员应成功: %v", err)
	}
	if res2.User.Role != roleAdmin || res2.User.Nickname != "管理员二号" {
		t.Fatalf("显式字段应生效: %+v", res2.User)
	}
}

// 创建账号的响应与日志里不得出现初始密码明文（哈希入库）。
func TestAdminCreatePasswordNeverLogged(t *testing.T) {
	f := newFakeRepo()
	buf := &bytes.Buffer{}
	mgr := jwtx.NewManager(unitTestSecret, time.Minute, time.Hour)
	s := NewService(f, nil, NewJWTIssuer(mgr), zerolog.New(buf))

	res, err := s.AdminCreateUser(context.Background(), AdminCreateRequest{Email: "quiet@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if buf.Len() > 0 && strings.Contains(buf.String(), res.InitialPassword) {
		t.Fatal("初始密码明文不得进日志")
	}
	if strings.Contains(f.byID[res.User.ID].PasswordHash, res.InitialPassword) {
		t.Fatal("库里只应存哈希")
	}
}

func TestAdminResetPassword(t *testing.T) {
	f := newFakeRepo()
	clk := &refreshClock{t: time.Now()}
	grace := newFakeGrace()
	s, ev := newHardenedService(f, newFakeLimiter(), grace, clk)
	seedUser(t, f, "reset@example.com", "old-password-1", statusActive)
	oldRefresh, dev := loginFor(t, s, f, "reset@example.com", "old-password-1")
	_ = oldRefresh
	_ = dev

	// 操作人是另一个管理员（用自己的真实 ID 会命中「不能重置自己」的拦截）
	res, err := s.AdminResetPassword(context.Background(),
		"01960000-0000-7000-8000-000000000099", f.byEmail["reset@example.com"].ID)
	if err != nil {
		t.Fatalf("重置应成功: %v", err)
	}
	u := f.byEmail["reset@example.com"]
	if !u.MustChangePassword {
		t.Fatal("重置后标记应置真")
	}
	// 旧密码立即失效
	if ok, _ := passwordx.Verify("old-password-1", u.PasswordHash); ok {
		t.Fatal("旧密码应立即失效")
	}
	// 重置后旧设备的全部令牌立即吊销，并收到 admin_reset 通知
	for _, d := range f.devices {
		if d.UserID == u.ID && d.RevokedAt == nil {
			t.Fatalf("重置后设备 %s 应已吊销", d.ID)
		}
	}
	for _, e := range ev.all() {
		if e.Reason != RevokeReasonAdminReset || e.UserID != u.ID {
			t.Fatalf("事件应为 admin_reset: %+v", e)
		}
	}
	if len(ev.all()) == 0 {
		t.Fatal("应有设备下线通知")
	}

	// 新初始密码可登录且标记为真（这次登录产生的新设备不受影响）
	session, err := s.Login(context.Background(), LoginInput{
		Email: "reset@example.com", Password: res.InitialPassword, DeviceName: "重置后", Platform: "web",
	})
	if err != nil {
		t.Fatalf("新初始密码应可登录: %v", err)
	}
	if !session.User.MustChangePassword {
		t.Fatal("登录响应应带标记为真")
	}

	// 用户不存在 → 404
	if _, err := s.AdminResetPassword(context.Background(),
		"01960000-0000-7000-8000-000000000099", "01960000-0000-7000-8000-00000000fff0"); errs.From(err).HTTP != 404 {
		t.Fatalf("用户不存在应 404: %v", err)
	}

	// 不能重置自己的密码（422/11114）
	const selfID = "01960000-0000-7000-8000-0000000000ab"
	_, selfErr := s.AdminResetPassword(context.Background(), selfID, selfID)
	be := errs.From(selfErr)
	if selfErr == nil || be.Code != errSelfPasswordReset.Code || be.HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("重置自己应 422/11114: %v", selfErr)
	}

	// 大小写不同的同一 UUID 也算「自己」：按解析后的值比较
	_, err2 := s.AdminResetPassword(context.Background(), selfID,
		"01960000-0000-7000-8000-0000000000AB")
	if errs.From(err2).Code != errSelfPasswordReset.Code {
		t.Fatalf("同 UUID 不同大小写也应被拦: %v", err2)
	}
}

func TestAdminUpdateUser(t *testing.T) {
	f := newFakeRepo()
	clk := &refreshClock{t: time.Now()}
	s, ev := newHardenedService(f, newFakeLimiter(), newFakeGrace(), clk)
	target := seedUser(t, f, "target@example.com", "password-123", statusActive)
	admin := seedUser(t, f, "operator@example.com", "password-123", statusActive)
	loginFor(t, s, f, "target@example.com", "password-123") // 目标用户有一台设备

	// 空请求 → 422
	if _, err := s.AdminUpdateUser(context.Background(), admin.ID, target.ID, AdminUpdateRequest{}); errs.From(err).Code != errValidation.Code {
		t.Fatalf("空修改应 422: %v", err)
	}

	// 修改自己的角色或状态 → 422/11113
	if _, err := s.AdminUpdateUser(context.Background(), admin.ID, admin.ID,
		AdminUpdateRequest{Role: strPtrOf(roleUser)}); errs.From(err).Code != errSelfAdminChange.Code {
		t.Fatalf("改自己的角色应 422/11113: %v", err)
	}
	if _, err := s.AdminUpdateUser(context.Background(), admin.ID, admin.ID,
		AdminUpdateRequest{Status: strPtrOf(statusDisabled)}); errs.From(err).Code != errSelfAdminChange.Code {
		t.Fatalf("改自己的状态应 422/11113: %v", err)
	}

	// role/status 取值不合法 → 422
	if _, err := s.AdminUpdateUser(context.Background(), admin.ID, target.ID,
		AdminUpdateRequest{Role: strPtrOf("owner")}); errs.From(err).Code != errValidation.Code {
		t.Fatalf("非法 role 应 422: %v", err)
	}
	if _, err := s.AdminUpdateUser(context.Background(), admin.ID, target.ID,
		AdminUpdateRequest{Status: strPtrOf("gone")}); errs.From(err).Code != errValidation.Code {
		t.Fatalf("非法 status 应 422: %v", err)
	}

	// 停用：设备全部下线并发 admin_disabled；登录/续期被 11110 拒绝
	if _, err := s.AdminUpdateUser(context.Background(), admin.ID, target.ID,
		AdminUpdateRequest{Status: strPtrOf(statusDisabled)}); err != nil {
		t.Fatalf("停用应成功: %v", err)
	}
	for _, d := range f.devices {
		if d.UserID == target.ID && d.RevokedAt == nil {
			t.Fatalf("停用后设备 %s 应下线", d.ID)
		}
	}
	for _, e := range ev.all() {
		if e.Reason != RevokeReasonAdminDisabled {
			t.Fatalf("停用通知原因应为 admin_disabled: %+v", e)
		}
	}
	if len(ev.all()) == 0 {
		t.Fatal("停用应有设备下线通知")
	}
	if _, err := s.Login(context.Background(), LoginInput{
		Email: "target@example.com", Password: "password-123", DeviceName: "d", Platform: "web",
	}); errs.From(err).Code != 11110 {
		t.Fatalf("停用后登录应 403/11110: %v", err)
	}

	// 启用后恢复登录
	if _, err := s.AdminUpdateUser(context.Background(), admin.ID, target.ID,
		AdminUpdateRequest{Status: strPtrOf(statusActive)}); err != nil {
		t.Fatalf("启用应成功: %v", err)
	}
	if _, err := s.Login(context.Background(), LoginInput{
		Email: "target@example.com", Password: "password-123", DeviceName: "d2", Platform: "web",
	}); err != nil {
		t.Fatalf("启用后登录应恢复: %v", err)
	}

	// 昵称修改生效
	nn := "新昵称"
	got, err := s.AdminUpdateUser(context.Background(), admin.ID, target.ID, AdminUpdateRequest{Nickname: &nn})
	if err != nil || got.Nickname != "新昵称" {
		t.Fatalf("昵称修改应生效: %+v %v", got, err)
	}

	// 目标不存在 → 404
	if _, err := s.AdminUpdateUser(context.Background(), admin.ID, "01960000-0000-7000-8000-00000000fff1",
		AdminUpdateRequest{Nickname: &nn}); errs.From(err).HTTP != 404 {
		t.Fatalf("用户不存在应 404: %v", err)
	}
}

func TestAdminListUsers(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	// 数据：三个普通用户 + 一个管理员；昵称可搜索
	u1 := seedUser(t, f, "alpha@example.com", "password-123", statusActive)
	u1.CreatedAt = time.Now().Add(-3 * time.Hour)
	u2 := seedUser(t, f, "beta@example.com", "password-123", statusDisabled)
	u2.CreatedAt = time.Now().Add(-2 * time.Hour)
	u3 := seedUser(t, f, "gamma@example.com", "password-123", statusActive)
	u3.CreatedAt = time.Now().Add(-1 * time.Hour)
	u4 := seedUser(t, f, "root@example.com", "password-123", statusActive)
	u4.Role = roleAdmin
	u4.CreatedAt = time.Now()

	// 分页与排序：创建时间倒序
	list, total, err := s.AdminListUsers(context.Background(), AdminUserQuery{Page: 1, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("total 应为 4，得到 %d", total)
	}
	if list[0].Email != "root@example.com" || list[1].Email != "gamma@example.com" {
		t.Fatalf("应按创建时间倒序: %+v", list)
	}
	// 第二页
	list2, total2, _ := s.AdminListUsers(context.Background(), AdminUserQuery{Page: 2, PageSize: 2})
	if total2 != 4 || list2[0].Email != "beta@example.com" {
		t.Fatalf("第二页不对: %+v total=%d", list2, total2)
	}

	// 搜索（邮箱子串）
	list, _, _ = s.AdminListUsers(context.Background(), AdminUserQuery{Page: 1, PageSize: 10, Search: "gam"})
	if len(list) != 1 || list[0].Email != "gamma@example.com" {
		t.Fatalf("按邮箱搜索不对: %+v", list)
	}

	// 过滤：role + status
	list, total, _ = s.AdminListUsers(context.Background(), AdminUserQuery{
		Page: 1, PageSize: 10, Role: roleAdmin, Status: statusActive,
	})
	if total != 1 || list[0].Email != "root@example.com" {
		t.Fatalf("role+status 过滤不对: %+v %d", list, total)
	}

	// 取值不合法 → 422
	if _, _, err := s.AdminListUsers(context.Background(), AdminUserQuery{Page: 1, PageSize: 10, Role: "root"}); errs.From(err).Code != errValidation.Code {
		t.Fatalf("非法 role 应 422: %v", err)
	}
}

func strPtrOf(s string) *string { return &s }

// ---- 数据自主权新增方法（admin 测试的假实现不走到，返回零值） ----

func (f *fakeRepo) MarkDeletedAndRevoke(ctx context.Context, userID string, at time.Time) ([]string, error) {
	u := f.byID[userID]
	if u == nil || u.DeletedAt != nil {
		return nil, nil // 不存在或已注销过：幂等成功
	}
	// 最后一个启用中的管理员不允许注销（与真实实现的条件更新同一口径）
	if u.Role == roleAdmin && u.Status == statusActive {
		var n int64
		for _, o := range f.byID {
			if o.Role == roleAdmin && o.Status == statusActive && o.DeletedAt == nil {
				n++
			}
		}
		if n <= 1 {
			return nil, ErrLastAdmin
		}
	}
	u.DeletedAt = &at
	return nil, nil
}

func (f *fakeRepo) HardDeleteUser(ctx context.Context, userID string) error {
	u := f.byID[userID]
	if u == nil || u.DeletedAt == nil {
		return errors.New("hard delete refused: not deleted")
	}
	delete(f.byID, userID)
	delete(f.byEmail, u.Email)
	return nil
}

func (f *fakeRepo) CountActiveAdmins(ctx context.Context) (int64, error) {
	n := int64(0)
	for _, u := range f.byID {
		if u.Role == roleAdmin && u.Status == statusActive && u.DeletedAt == nil {
			n++
		}
	}
	return n, nil
}

func (f *fakeRepo) IsAdmin(ctx context.Context, userID string) (bool, error) {
	u := f.byID[userID]
	return u != nil && u.Role == roleAdmin && u.Status == statusActive, nil
}

func (f *fakeRepo) PurgeDevices(ctx context.Context, userID string) error {
	delete(f.devices, userID)
	return nil
}

func (f *fakeRepo) NullifyInviteReferences(ctx context.Context, userID string) error {
	// 邀请码体系已移除，内存假仓库不再保存 invites 行；接口方法保留
	// （生产实现对保留的 invites 表清 used_by）。
	_ = userID
	return nil
}
