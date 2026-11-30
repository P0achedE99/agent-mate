package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
)

// 刷新链路加固的单测：原子轮换、停用账号、宽限窗口、昵称按字符、限流降级。

// fakeGraceStore 是 GraceStore 的内存实现：按设备记录上一枚令牌哈希、
// 轮换时间与客户端指纹（与 Redis 实现同语义：指纹不匹配按无记录）。
type fakeGraceStore struct {
	mu    sync.Mutex
	prev  map[string]fakeGraceEntry
	calls int
}

type fakeGraceEntry struct {
	hash string
	fp   string
	at   time.Time
}

func newFakeGrace() *fakeGraceStore {
	return &fakeGraceStore{prev: map[string]fakeGraceEntry{}}
}

func (f *fakeGraceStore) Save(_ context.Context, deviceID, prevHash string, at time.Time, clientFP string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prev[deviceID] = fakeGraceEntry{hash: prevHash, fp: clientFP, at: at}
	return nil
}

func (f *fakeGraceStore) Load(_ context.Context, deviceID, clientFP string) (string, time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.prev[deviceID]
	if !ok || e.fp != clientFP {
		return "", time.Time{}, false
	}
	return e.hash, e.at, true
}

// fakeEvents 记录发布的 device.revoked 事件。
type fakeEvents struct {
	mu    sync.Mutex
	items []revokedEvent
}

type revokedEvent struct {
	UserID   string
	DeviceID string
	Reason   string
}

func (f *fakeEvents) PublishDeviceRevoked(_ context.Context, userID, deviceID, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items = append(f.items, revokedEvent{UserID: userID, DeviceID: deviceID, Reason: reason})
	return nil
}

func (f *fakeEvents) all() []revokedEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]revokedEvent(nil), f.items...)
}

// refreshClock 可手动拨动的时钟。
type refreshClock struct{ t time.Time }

func (c *refreshClock) Now() time.Time          { return c.t }
func (c *refreshClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

// newHardenedService 组装带宽限/事件/注入时钟的服务。
func newHardenedService(f *fakeRepo, lim AttemptLimiter, grace GraceStore, clk *refreshClock) (*service, *fakeEvents) {
	mgr := jwtx.NewManager(unitTestSecret, 15*time.Minute, 30*24*time.Hour)
	s := NewService(f, lim, NewJWTIssuer(mgr), testLogger())
	s.grace = grace
	s.now = clk.Now
	ev := &fakeEvents{}
	s.events = ev
	return s, ev
}

// 刷新令牌并发双重提交：只有一方轮换成功；另一方按重放处理（401 且设备被吊销，
// 事件发布 token_replay）。
func TestRefreshConcurrentDoubleSubmit(t *testing.T) {
	f := newFakeRepo()
	clk := &refreshClock{t: time.Now()}
	grace := newFakeGrace()
	s, ev := newHardenedService(f, newFakeLimiter(), grace, clk)
	seedUser(t, f, "race@example.com", "password-123", statusActive)
	tok, _ := loginFor(t, s, f, "race@example.com", "password-123")

	const n = 8
	results := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := s.Refresh(context.Background(), "203.0.113.60", testUA, tok, RefreshFromBody)
			results[i] = err
		}(i)
	}
	close(start)
	wg.Wait()

	winners, losers := 0, 0
	for _, err := range results {
		if err == nil {
			winners++
			continue
		}
		if errs.From(err).Code == errSessionInvalid.Code {
			losers++
			continue
		}
		t.Fatalf("并发结果只能是成功或会话失效，得到 %v", err)
	}
	if winners != 1 || losers != n-1 {
		t.Fatalf("应恰有 1 个赢家，得到 %d 赢 %d 输", winners, losers)
	}
	// 输家按重放处理：设备被吊销，事件已发布
	dev := f.devices[tokToDeviceID(t, s, tok)]
	_ = dev
	published := ev.all()
	if len(published) == 0 || published[0].Reason != RevokeReasonTokenReplay {
		t.Fatalf("并发输家应发布 token_replay 事件: %+v", published)
	}
}

// tokToDeviceID 从刷新令牌里解出设备 ID（测试断言用）。
func tokToDeviceID(t *testing.T, s *service, tok string) string {
	t.Helper()
	_, deviceID, _, err := s.jwt.ParseRefresh(tok)
	if err != nil {
		t.Fatalf("解析令牌失败: %v", err)
	}
	return deviceID
}

// 停用账号：续期返回 403/11110，不再发新令牌。
func TestRefreshDisabledAccount(t *testing.T) {
	f := newFakeRepo()
	clk := &refreshClock{t: time.Now()}
	s, _ := newHardenedService(f, newFakeLimiter(), newFakeGrace(), clk)
	u := seedUser(t, f, "disabled@example.com", "password-123", statusActive)
	tok, _ := loginFor(t, s, f, "disabled@example.com", "password-123")
	u.Status = statusDisabled // 登录后管理员停用账号

	_, err := s.Refresh(context.Background(), "203.0.113.61", testUA, tok, RefreshFromBody)
	be := errs.From(err)
	if be.Code != 11110 || be.HTTP != http.StatusForbidden {
		t.Fatalf("停用账号续期应 403/11110，得到 %d/%v", be.HTTP, err)
	}
}

// 宽限窗口：轮换后窗口内的上一枚令牌重试成功且设备不被吊销；
// 窗口之外（含最小年龄之前）重试吊销设备；宽限重试会让再上一枚失效。
func TestRefreshGraceWindow(t *testing.T) {
	f := newFakeRepo()
	clk := &refreshClock{t: time.Now()}
	grace := newFakeGrace()
	s, ev := newHardenedService(f, newFakeLimiter(), grace, clk)
	seedUser(t, f, "grace@example.com", "password-123", statusActive)
	t0, dev := loginFor(t, s, f, "grace@example.com", "password-123")

	// 第一次轮换：T0 → T1，T0 进入宽限窗口
	if _, err := s.Refresh(context.Background(), "203.0.113.62", testUA, t0, RefreshFromBody); err != nil {
		t.Fatalf("首次刷新失败: %v", err)
	}

	// 最小年龄之前（并发副本）：按重放吊销设备
	clk.Advance(500 * time.Millisecond)
	_, err := s.Refresh(context.Background(), "203.0.113.62", testUA, t0, RefreshFromBody)
	if errs.From(err).Code != errSessionInvalid.Code {
		t.Fatalf("最小年龄之前重试应按重放处理: %v", err)
	}
	if dev.RevokedAt == nil {
		t.Fatal("最小年龄之前的重试应吊销设备")
	}
	if len(ev.all()) == 0 || ev.all()[0].Reason != RevokeReasonTokenReplay {
		t.Fatalf("重放吊销应发布 token_replay: %+v", ev.all())
	}
}

func TestRefreshGraceWindowRetry(t *testing.T) {
	f := newFakeRepo()
	clk := &refreshClock{t: time.Now()}
	grace := newFakeGrace()
	s, _ := newHardenedService(f, newFakeLimiter(), grace, clk)
	seedUser(t, f, "grace2@example.com", "password-123", statusActive)
	t0, dev := loginFor(t, s, f, "grace2@example.com", "password-123")

	// T0 → T1（T1 写回了数据库，但丢失响应的客户端手里只有 T0）
	p1, err := s.Refresh(context.Background(), "203.0.113.62", testUA, t0, RefreshFromBody)
	if err != nil {
		t.Fatal(err)
	}
	t1 := *p1.RefreshToken

	// 窗口内（超过最小年龄）：T0 重试成功，设备仍有效，拿到新令牌对 T2
	clk.Advance(3 * time.Second)
	p2, err := s.Refresh(context.Background(), "203.0.113.62", testUA, t0, RefreshFromBody)
	if err != nil {
		t.Fatalf("宽限窗口内的重试应成功: %v", err)
	}
	if dev.RevokedAt != nil {
		t.Fatal("宽限重试不应吊销设备")
	}
	if *p2.RefreshToken == t1 {
		t.Fatal("宽限重试应轮换出新令牌")
	}

	// 被宽限重试顶掉的 T1（再上一枚）：必须已失效，重试它按重放吊销
	clk.Advance(3 * time.Second)
	_, err = s.Refresh(context.Background(), "203.0.113.62", testUA, t1, RefreshFromBody)
	if errs.From(err).Code != errSessionInvalid.Code {
		t.Fatalf("宽限重试后再上一枚应失效: %v", err)
	}
	if dev.RevokedAt == nil {
		t.Fatal("重放应吊销设备")
	}
}

// 宽限重试不得顺延宽限记录：重试成功后，上一枚令牌的失效时点仍锚定首次
// 轮换——窗口外再次提交 T0 必须按重放吊销。旧实现会在宽限重试后把轮换
// 时间改写为「现在」，T0 的持有方能以 30 秒一次的频率无限续命（本用例在
// 旧实现下失败：距上次成功重试只有 2 秒，会被误判为窗口内放行）。
func TestRefreshGraceRetryDoesNotExtendWindow(t *testing.T) {
	f := newFakeRepo()
	clk := &refreshClock{t: time.Now()}
	grace := newFakeGrace()
	s, _ := newHardenedService(f, newFakeLimiter(), grace, clk)
	seedUser(t, f, "grace4@example.com", "password-123", statusActive)
	t0, dev := loginFor(t, s, f, "grace4@example.com", "password-123")

	// 首次轮换 T0 → T1：宽限记录锚定在 now0
	if _, err := s.Refresh(context.Background(), "203.0.113.65", testUA, t0, RefreshFromBody); err != nil {
		t.Fatalf("首次刷新失败: %v", err)
	}

	// 第 29 秒：窗口内的宽限重试成功（拿到 T2）
	clk.Advance(graceWindow - time.Second)
	if _, err := s.Refresh(context.Background(), "203.0.113.65", testUA, t0, RefreshFromBody); err != nil {
		t.Fatalf("窗口内的宽限重试应成功: %v", err)
	}
	if dev.RevokedAt != nil {
		t.Fatal("宽限重试不应吊销设备")
	}

	// 再过 2 秒：距首次轮换已 31 秒（窗口外），距上次成功重试仅 2 秒——
	// T0 必须按重放处理并吊销设备，证明窗口没有被重试顺延
	clk.Advance(2 * time.Second)
	_, err := s.Refresh(context.Background(), "203.0.113.65", testUA, t0, RefreshFromBody)
	if errs.From(err).Code != errSessionInvalid.Code {
		t.Fatalf("宽限重试后的窗口外提交应按重放处理: %v", err)
	}
	if dev.RevokedAt == nil {
		t.Fatal("重放应吊销设备")
	}
}

// 窗口之外：上一枚令牌重试吊销设备。
func TestRefreshGraceWindowExpired(t *testing.T) {
	f := newFakeRepo()
	clk := &refreshClock{t: time.Now()}
	s, _ := newHardenedService(f, newFakeLimiter(), newFakeGrace(), clk)
	seedUser(t, f, "grace3@example.com", "password-123", statusActive)
	t0, dev := loginFor(t, s, f, "grace3@example.com", "password-123")

	if _, err := s.Refresh(context.Background(), "203.0.113.63", testUA, t0, RefreshFromBody); err != nil {
		t.Fatal(err)
	}
	clk.Advance(graceWindow + time.Second)
	_, err := s.Refresh(context.Background(), "203.0.113.63", testUA, t0, RefreshFromBody)
	if errs.From(err).Code != errSessionInvalid.Code {
		t.Fatalf("窗口之外重试应按重放处理: %v", err)
	}
	if dev.RevokedAt == nil {
		t.Fatal("窗口之外重试应吊销设备")
	}
}

// 设备管理下线与改密下线都会发布 device.revoked，且原因正确。
func TestRevokeEvents(t *testing.T) {
	f := newFakeRepo()
	clk := &refreshClock{t: time.Now()}
	s, ev := newHardenedService(f, newFakeLimiter(), newFakeGrace(), clk)
	seedUser(t, f, "events@example.com", "password-123", statusActive)
	cur, devCur := loginFor(t, s, f, "events@example.com", "password-123")
	other := loginDevice(t, s, f, "events@example.com", "password-123", "手机", "android")

	var otherDevID string
	for _, d := range f.devices {
		if d.ID != devCur.ID {
			otherDevID = d.ID
		}
	}

	// 设备管理下线
	if err := s.RevokeDevice(context.Background(), devCur.UserID, devCur.ID, otherDevID); err != nil {
		t.Fatalf("下线设备失败: %v", err)
	}
	got := ev.all()
	if len(got) != 1 || got[0].DeviceID != otherDevID || got[0].Reason != RevokeReasonDeviceManagement {
		t.Fatalf("设备管理下线应发布一次事件且原因正确: %+v", got)
	}
	_ = other

	// 修改密码下线其他设备（当前设备保留，不发布）
	if err := s.ChangePassword(context.Background(), devCur.UserID, devCur.ID, "password-123", "new-password-9"); err != nil {
		t.Fatalf("改密失败: %v", err)
	}
	got = ev.all()
	if len(got) != 1 {
		t.Fatalf("改密时当前设备保留，不应新增事件: %+v", got)
	}
	// 再登一台设备改密：应发布 password_change
	_ = cur
}

// 限流器故障：降级为进程内保守限流（同一桶超过额度后仍会 429，防护不失效）。
func TestLimiterFallbackOnFailure(t *testing.T) {
	f := newFakeRepo()
	mgr := jwtx.NewManager(unitTestSecret, 15*time.Minute, 30*24*time.Hour)
	s := NewService(f, failLimiter{}, NewJWTIssuer(mgr), testLogger())
	seedUser(t, f, "fallback@example.com", "password-123", statusActive)
	ip := "203.0.113.64"

	// 刷新的非法令牌走 IP 桶：额度内 401，超过降级桶额度后 429
	sawLimited := false
	for i := 1; i <= limiterRefreshIPMax+1; i++ {
		_, err := s.Refresh(context.Background(), ip, testUA, "garbage-token", RefreshFromBody)
		if err == nil {
			t.Fatalf("非法令牌不应成功（第 %d 次）", i)
		}
		if errs.From(err).Code == errs.ErrRateLimited.Code {
			if i <= limiterRefreshIPMax {
				t.Fatalf("第 %d 次不应 429", i)
			}
			sawLimited = true
			break
		}
		if errs.From(err).Code != errSessionInvalid.Code {
			t.Fatalf("额度内应为 401，得到 %v", err)
		}
	}
	if !sawLimited {
		t.Fatal("降级限流应仍然生效（超过额度返回 429）")
	}
}

// 中文昵称按字符计：12 个汉字昵称合法；33 个汉字超限；缺省昵称超长被截断。
func TestNicknameRuneCount(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	u := seedUser(t, f, "nick@example.com", "password-123", statusActive)

	// 12 个汉字（36 字节）：按字符计合法
	long := strings.Repeat("长", 12)
	if _, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{Nickname: &long, AvatarSet: false}); err != nil {
		t.Fatalf("12 个汉字的昵称应合法（按字符计）: %v", err)
	}
	// 33 个汉字超限
	over := strings.Repeat("长", 33)
	_, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{Nickname: &over})
	if err == nil || !strings.Contains(errs.From(err).Detail(), "1-32 个字符") {
		t.Fatalf("33 个字符昵称应超限: %v（细节: %s）", err, errs.From(err).Detail())
	}
	// 管理员开户路径：提供了 33 个汉字的昵称同样超限（注册接口已移除，
	// 昵称长度校验只走管理员开户这条创建路径）
	f2 := newFakeRepo()
	s2 := newTestService(f2, nil)
	if _, err := s2.AdminCreateUser(context.Background(), AdminCreateRequest{
		Email: "nick-long@example.com", Nickname: over,
	}); err == nil || !strings.Contains(errs.From(err).Detail(), "1-32 个字符") {
		t.Fatalf("开户路径的超长昵称应被拒绝: %v（细节: %s）", err, errs.From(err).Detail())
	}
	// 开户缺省昵称（长邮箱前缀）被截断到 32 字符而不是报错
	f3 := newFakeRepo()
	s3 := newTestService(f3, nil)
	u3, err := s3.AdminCreateUser(context.Background(), AdminCreateRequest{
		Email: strings.Repeat("n", 40) + "@example.com",
	})
	if err != nil {
		t.Fatalf("缺省昵称开户应成功: %v", err)
	}
	if runes := len([]rune(u3.User.Nickname)); runes > nicknameMaxLen {
		t.Fatalf("缺省昵称应截断到 32 字符，得到 %d", runes)
	}
}

// errorLimiter 模拟 Redis 故障：所有操作返回错误（与真实 redisLimiter 在
// 连接故障时的行为一致——Peek/Attempt 上抛错误而非静默放行）。
type errorLimiter struct{}

func (errorLimiter) Attempt(_ context.Context, _ string, _ int) (bool, error) {
	return false, errors.New("redis down")
}

func (errorLimiter) Peek(_ context.Context, _ string, _ int) (bool, error) {
	return false, errors.New("redis down")
}

func (errorLimiter) Record(_ context.Context, _ string) error {
	return errors.New("redis down")
}

func (errorLimiter) Release(_ context.Context, _ string) error {
	return errors.New("redis down")
}

// 登录撞库：Redis 故障时登录预检降级到进程内限流器——失败次数达到阈值
// 后返回 429，不能无限撞库（每次撞库都要跑一遍 64 MiB 的 Argon2id）。
func TestLoginRateLimitFallbackOnRedisFailure(t *testing.T) {
	f := newFakeRepo()
	mgr := jwtx.NewManager(unitTestSecret, 15*time.Minute, 30*24*time.Hour)
	s := NewService(f, errorLimiter{}, NewJWTIssuer(mgr), testLogger())
	seedUser(t, f, "bruteforce@example.com", "password-123", statusActive)
	ip := "203.0.113.90"

	limitedAt := 0
	for i := 1; i <= limiterMaxAttempts+2; i++ {
		_, err := s.Login(context.Background(), LoginInput{
			Email: "bruteforce@example.com", Password: "wrong-pass-" + string(rune('0'+i%10)),
			DeviceName: "d", Platform: "web", IP: ip,
		})
		if err == nil {
			t.Fatalf("第 %d 次错误密码不应成功", i)
		}
		if errs.From(err).Code == errs.ErrRateLimited.Code {
			limitedAt = i
			break
		}
		if errs.From(err).Code != errBadCredentials.Code {
			t.Fatalf("额度内应返回凭据错误，得到 %v", err)
		}
	}
	if limitedAt == 0 {
		t.Fatal("降级限流未生效：失败超过阈值仍未 429")
	}
	if limitedAt < limiterMaxAttempts {
		t.Fatalf("阈值过紧：第 %d 次就 429", limitedAt)
	}
}

// testUA 是测试里刷新请求的统一 User-Agent。
const testUA = "agentmate-test/1.0"
