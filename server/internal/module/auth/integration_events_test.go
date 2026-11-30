package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 集成测试：刷新链路加固与设备下线事件，走真实 PostgreSQL 与 Redis
//（AGENTMATE_TEST_PG_DSN + AGENTMATE_TEST_REDIS_ADDR，未设置则跳过）。
// 覆盖：并发双重提交只有一方成功；停用账号的续期与受保护接口返回 403/11110；
// 宽限窗口内的重试成功且设备不吊销；三种情形的 device.revoked 事件只发给本人。

// itEventPublisher 是注册文件 authEventPublisher 的测试内复制品：
// 经独立的事件中枢实例发布 device.revoked（数据形状与契约一致）。
type itEventPublisher struct{ inner chat.Events }

func (p itEventPublisher) PublishDeviceRevoked(ctx context.Context, userID, deviceID, reason string) error {
	return p.inner.Publish(ctx, userID, "device.revoked", map[string]any{
		"device_id":  deviceID,
		"revoked_at": time.Now().UTC().Format(time.RFC3339Nano),
		"reason":     reason,
	})
}

// revokedPayload 是 device.revoked 事件 data 的测试视图。
type revokedPayload struct {
	DeviceID string `json:"device_id"`
	Reason   string `json:"reason"`
}

// subscribeHub 建一个独立的事件中枢订阅某用户（发布端在模块里用另一个
// 中枢实例，跨实例经 Redis Pub/Sub 转发，正好覆盖真实链路）。
func subscribeHub(t *testing.T, e *itestEnv, userID string) *chat.EventSubscription {
	t.Helper()
	if e.rdb == nil {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过事件集成测试")
	}
	hub := chat.NewEventHub(e.rdb, zerolog.Nop())
	t.Cleanup(hub.Close)
	sub, err := hub.Subscribe(context.Background(), userID, "")
	if err != nil {
		t.Fatalf("订阅同步通道失败: %v", err)
	}
	return sub
}

// waitRevoked 从订阅通道里收集 device.revoked 事件，直到出现目标设备或超时。
func waitRevoked(t *testing.T, sub *chat.EventSubscription, deviceID string) revokedPayload {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case f := <-sub.C:
			if f.Type != "device.revoked" {
				continue
			}
			// Data 的底层类型随 JSON 库版本不同，先归一再解析
			raw, merr := json.Marshal(f.Data)
			if merr != nil {
				t.Fatalf("事件归一失败: %v", merr)
			}
			var p revokedPayload
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatalf("device.revoked 解析失败: %v", err)
			}
			if p.DeviceID == deviceID {
				return p
			}
		case <-deadline:
			t.Fatalf("5 秒内未收到设备 %s 的 device.revoked", deviceID)
		}
	}
}

// assertNoRevoked 断言 1.5 秒内不会收到任何 device.revoked（只发给本人）。
func assertNoRevoked(t *testing.T, sub *chat.EventSubscription) {
	t.Helper()
	select {
	case f := <-sub.C:
		raw, _ := json.Marshal(f.Data)
		t.Fatalf("不应收到 device.revoked，得到: %s", raw)
	case <-time.After(1500 * time.Millisecond):
	}
}

// itestRegisterAndLogin 管理员开户并登录一台设备，返回会话与邮箱
// （注册接口已移除，账号一律由管理员创建）。
func itestRegisterAndLogin(t *testing.T, e *itestEnv, prefix string) (iSession, string) {
	t.Helper()
	e.bootstrapAdmin()
	email := e.itestEmail(prefix)
	e.createUser(email)
	// 平台 android：后续用例经请求体续期并验证事件（web 设备的刷新令牌在
	// HttpOnly Cookie 里，走 integration_cookie_test.go 的链路）
	return e.login(email, prefix+"-设备", "android"), email
}

// itNewestDeviceID 取该用户最新的未吊销设备（e.login 刚登录的那台）。
func itNewestDeviceID(t *testing.T, e *itestEnv, userID string) string {
	t.Helper()
	var id string
	if err := e.db.Raw(`SELECT id FROM devices WHERE user_id = ? AND revoked_at IS NULL
	    ORDER BY created_at DESC, id DESC LIMIT 1`, userID).Scan(&id).Error; err != nil || id == "" {
		t.Fatalf("查询最新设备失败: %v %q", err, id)
	}
	return id
}

// itestHTTPLogin 经 HTTP 再登录一台设备，返回会话。
func itestHTTPLogin(t *testing.T, e *itestEnv, email, deviceName string) iSession {
	t.Helper()
	status, env := e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": email, "password": itestPassword, "device_name": deviceName, "platform": "android",
	}, "")
	if status != http.StatusOK {
		t.Fatalf("登录 %s 失败: HTTP %d %s", deviceName, status, env.Message)
	}
	var s iSession
	e.decode(env, &s)
	return s
}

func TestIntegrationConcurrentDoubleRefresh(t *testing.T) {
	e := newItestEnv(t)
	session, _ := itestRegisterAndLogin(t, e, "race")
	sub := subscribeHub(t, e, session.User.ID)
	deviceID := itNewestDeviceID(t, e, session.User.ID)

	// 同一刷新令牌并发提交：只有一个赢家；输家按重放处理（设备被吊销）
	tok := session.Token.RefreshToken
	const n = 6
	type result struct {
		status int
		code   int
	}
	results := make([]result, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			st, env := e.itRefresh(tok)
			results[i] = result{st, env.Code}
		}(i)
	}
	close(start)
	wg.Wait()

	winners := 0
	for _, r := range results {
		switch {
		case r.status == http.StatusOK:
			winners++
		case r.status == http.StatusUnauthorized && r.code == errSessionInvalid.Code:
		default:
			t.Fatalf("并发结果只能是 200 或 401，得到 %d/%d", r.status, r.code)
		}
	}
	if winners != 1 {
		t.Fatalf("应恰有 1 个赢家，得到 %d", winners)
	}
	// 输家按重放处理：设备被吊销并发布事件
	p := waitRevoked(t, sub, deviceID)
	if p.Reason != RevokeReasonTokenReplay {
		t.Fatalf("并发输家的吊销原因应为 token_replay，得到 %q", p.Reason)
	}
}

func TestIntegrationDisabledAccount(t *testing.T) {
	e := newItestEnv(t)
	session, email := itestRegisterAndLogin(t, e, "disacct")

	// 登录成功后停用账号
	if err := e.db.Exec(`UPDATE users SET status = 'disabled' WHERE id = ?`, session.User.ID).Error; err != nil {
		t.Fatal(err)
	}

	// 受保护接口：403/11110
	status, env := e.doJSON(http.MethodGet, "/api/v1/users/me", nil, session.Token.AccessToken)
	if status != http.StatusForbidden || env.Code != 11110 {
		t.Fatalf("停用账号的受保护接口应 403/11110，得到 HTTP %d code %d", status, env.Code)
	}
	if env.Message != "账号已被停用，请联系管理员" {
		t.Fatalf("停用账号提示不对: %s", env.Message)
	}

	// 续期：403/11110
	status, env = e.itRefresh(session.Token.RefreshToken)
	if status != http.StatusForbidden || env.Code != 11110 {
		t.Fatalf("停用账号续期应 403/11110，得到 HTTP %d code %d", status, env.Code)
	}

	// 登录：403/11110
	status, env = e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": email, "password": itestPassword, "device_name": "再次登录", "platform": "web",
	}, "")
	if status != http.StatusForbidden || env.Code != 11110 {
		t.Fatalf("停用账号登录应 403/11110，得到 HTTP %d code %d", status, env.Code)
	}
}

func TestIntegrationGraceRetry(t *testing.T) {
	e := newItestEnv(t)
	// 宽限窗口依赖 Redis 记录最近一次刷新（auth/grace.go），没配 Redis 时
	// 退化为严格重放检测，本用例必然失败——与 subscribeHub 一样跳过
	if e.rdb == nil {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，宽限重试链路无法验证，跳过")
	}
	session, _ := itestRegisterAndLogin(t, e, "grace")

	// T0 → T1（响应假定丢失，客户端手里还是 T0）
	tok := session.Token.RefreshToken
	status, env := e.itRefresh(tok)
	if status != http.StatusOK {
		t.Fatalf("首次刷新应成功: HTTP %d %s", status, env.Message)
	}
	var p1 iTokenPair
	e.decode(env, &p1)

	// 宽限窗口内（超过最小重试间隔）拿 T0 重试：成功且设备不被吊销
	time.Sleep(graceMinAge + 300*time.Millisecond)
	status, env = e.itRefresh(tok)
	if status != http.StatusOK || env.Code != errs.CodeOK {
		t.Fatalf("宽限窗口内的重试应成功: HTTP %d code %d message %s", status, env.Code, env.Message)
	}
	var p2 iTokenPair
	e.decode(env, &p2)
	if p2.RefreshToken == p1.RefreshToken {
		t.Fatal("宽限重试应轮换出新令牌")
	}

	// 设备仍有效：新令牌可继续续期
	time.Sleep(graceMinAge + 300*time.Millisecond)
	status, _ = e.itRefresh(p2.RefreshToken)
	if status != http.StatusOK {
		t.Fatalf("宽限重试后设备应仍有效: HTTP %d", status)
	}
}

func TestIntegrationDeviceRevokedEvents(t *testing.T) {
	e := newItestEnv(t)
	session, email := itestRegisterAndLogin(t, e, "events")

	// 对照用户：不应收到任何事件
	other, _ := itestRegisterAndLogin(t, e, "events-other")

	sub := subscribeHub(t, e, session.User.ID)
	subOther := subscribeHub(t, e, other.User.ID)

	// ① 设备管理下线：本人收到，原因是 device_management；他人收不到
	sessionDevID := itNewestDeviceID(t, e, session.User.ID) // 首个会话的设备
	second := itestHTTPLogin(t, e, email, "平板")
	secondDevID := itNewestDeviceID(t, e, second.User.ID)
	if secondDevID == sessionDevID {
		t.Fatal("两台设备不应是同一台")
	}
	status, _ := e.doJSON(http.MethodDelete, "/api/v1/auth/devices/"+secondDevID, nil, session.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("下线设备应 200，得到 %d", status)
	}
	got := waitRevoked(t, sub, secondDevID)
	if got.Reason != RevokeReasonDeviceManagement {
		t.Fatalf("设备管理下线的原因应为 device_management，得到 %q", got.Reason)
	}
	assertNoRevoked(t, sub)

	// ② 重放检测吊销：登录一台新设备，正常轮换后立刻用旧令牌
	//（间隔小于宽限最小年龄）→ 按重放吊销并发布 token_replay
	third := itestHTTPLogin(t, e, email, "电视")
	thirdDevID := itNewestDeviceID(t, e, third.User.ID)
	old := third.Token.RefreshToken
	st, env := e.itRefresh(old)
	if st != http.StatusOK {
		t.Fatalf("正常轮换应成功: %d %s", st, env.Message)
	}
	st, env2 := e.itRefresh(old)
	if st != http.StatusUnauthorized || env2.Code != errSessionInvalid.Code {
		t.Fatalf("宽限最小年龄内的旧令牌应按重放处理，得到 HTTP %d code %d", st, env2.Code)
	}
	got = waitRevoked(t, sub, thirdDevID)
	if got.Reason != RevokeReasonTokenReplay {
		t.Fatalf("重放吊销的原因应为 token_replay，得到 %q", got.Reason)
	}
	assertNoRevoked(t, sub)

	// ③ 修改密码下线其他设备：其余每台未吊销设备各收到一条 password_change，
	// 当前设备与对照用户不收
	fourth := itestHTTPLogin(t, e, email, "笔记本")
	_ = fourth
	var alive []string
	if err := e.db.Raw(`SELECT id FROM devices WHERE user_id = ? AND revoked_at IS NULL`, session.User.ID).
		Scan(&alive).Error; err != nil {
		t.Fatal(err)
	}
	// 当前设备是发起改密请求的那台，由访问令牌里的设备声明决定
	currentDev := sessionDevID
	expected := 0
	for _, id := range alive {
		if id != currentDev {
			expected++
		}
	}
	status, env = e.doJSON(http.MethodPut, "/api/v1/users/me/password", map[string]any{
		"current_password": itestPassword, "new_password": "new-password-99",
	}, session.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("改密应 200，得到 %d %s", status, env.Message)
	}
	seen := map[string]bool{}
	deadline := time.After(5 * time.Second)
	for len(seen) < expected {
		select {
		case f := <-sub.C:
			if f.Type != "device.revoked" {
				continue
			}
			raw, _ := json.Marshal(f.Data)
			var p revokedPayload
			_ = json.Unmarshal(raw, &p)
			if p.Reason != RevokeReasonPasswordChange {
				t.Fatalf("改密下线的原因应为 password_change，得到 %q", p.Reason)
			}
			if p.DeviceID == currentDev {
				t.Fatal("当前设备不应收到自己的下线事件")
			}
			seen[p.DeviceID] = true
		case <-deadline:
			t.Fatalf("改密后应收到 %d 条下线事件，实际 %v", expected, seen)
		}
	}
	assertNoRevoked(t, subOther)
}
