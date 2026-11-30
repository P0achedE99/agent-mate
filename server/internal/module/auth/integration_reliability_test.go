package auth

// 可靠性相关的集成测试：登录限流在 Redis 故障时的进程内降级（B4）与
// 待改密码用户登录后的最近登录时间记录（B2）。依赖开发依赖栈，环境变量
// 开关与 integration_test.go 相同（AGENTMATE_TEST_PG_DSN / AGENTMATE_TEST_REDIS_*）。
// 测试一律用明显假密钥（integrationSecret），数据库用独立邮箱段，结束清理。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
)

// redisConfigFor 以测试环境变量为基础构造指定地址的 Redis 配置
// （口令与库号沿用 AGENTMATE_TEST_REDIS_*，前缀与生产一致）。
func redisConfigFor(t *testing.T, host string, port int) config.RedisConfig {
	t.Helper()
	dbNum, _ := strconv.Atoi(os.Getenv("AGENTMATE_TEST_REDIS_DB"))
	return config.RedisConfig{
		Host:      host,
		Port:      port,
		Password:  os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"),
		DB:        dbNum,
		KeyPrefix: "am:",
	}
}

// doJSONOn 是 doJSON 的多引擎版本：B4 用例要挂第二个引擎（限流器故障的
// 模块实例），其余约定与 doJSON 一致（固定测试 IP、JSON 壳）。
func doJSONOn(e *itestEnv, engine *gin.Engine, method, path string, body any, token string) (int, iEnv) {
	e.t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("编码请求体失败: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = itestIP + ":5555"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	var env iEnv
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		e.t.Fatalf("响应不是统一壳(%d): %s", w.Code, w.Body.String())
	}
	return w.Code, env
}

// outageProxy 是开关型 TCP 代理：closed 时接入即断（连接被拒的等价物，
// 不占真实 Redis）并切断全部已建立的转发连接（等价于 Redis 掉线把存量
// 连接全部断掉）；open 后把流量原样转发到真实 Redis。用同一只限流器
// 客户端经历「故障 → 恢复」，验证 service 层的降级与自动切回。
type outageProxy struct {
	t        *testing.T
	ln       net.Listener
	realAddr string

	mu   sync.Mutex
	open bool
	live map[net.Conn]net.Conn // client -> upstream，close 时全部切断
	wg   sync.WaitGroup
}

// newOutageProxy 在本机随机端口起代理；初始为 open（放行转发，供客户端
// 构造时的探活通过），用例里再 setOpen(false) 制造故障。
func newOutageProxy(t *testing.T, realAddr string) *outageProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起测试代理失败: %v", err)
	}
	p := &outageProxy{t: t, ln: ln, realAddr: realAddr, open: true, live: map[net.Conn]net.Conn{}}
	go p.serve()
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// Addr 返回代理监听地址。
func (p *outageProxy) Addr() string { return p.ln.Addr().String() }

// setOpen 切换代理状态：false 时接入连接立刻断开、存量转发连接全部切断；
// true 时恢复转发。
func (p *outageProxy) setOpen(open bool) {
	p.mu.Lock()
	p.open = open
	if !open {
		for c, up := range p.live {
			_ = c.Close()
			_ = up.Close()
		}
		p.live = map[net.Conn]net.Conn{}
	}
	p.mu.Unlock()
}

func (p *outageProxy) serve() {
	for {
		conn, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		open := p.open
		p.mu.Unlock()
		if !open {
			_ = conn.Close() // 模拟端口无人服务：连接被拒/立即断开
			continue
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			p.pipe(conn)
		}()
	}
}

// pipe 双向转发一条已建立的连接；连接登记进 live 集合，close 时被切断。
func (p *outageProxy) pipe(conn net.Conn) {
	up, err := net.Dial("tcp", p.realAddr)
	if err != nil {
		_ = conn.Close()
		return
	}
	p.mu.Lock()
	p.live[conn] = up
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.live, conn)
		p.mu.Unlock()
	}()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, conn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, up); done <- struct{}{} }()
	<-done
	_ = up.Close()
	_ = conn.Close()
}

// Close 停代理并等在途转发收尾。
func (p *outageProxy) Close() error {
	_ = p.ln.Close()
	p.wg.Wait()
	return nil
}

// B2（集成）：管理员创建的账号（must_change_password=true）凭据正确即登录
// 成功，last_login_at 照常记录——强制改密的拦截发生在受保护路由的鉴权
// 中间件（403/11109），不能让登录路径提前返回丢掉登录痕迹。
func TestIntegrationLastLoginAtRecordedForMustChangePasswordUser(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()

	res, err := e.svc.AdminCreateUser(context.Background(), AdminCreateRequest{
		Email: fmt.Sprintf("mc-%s@%s", e.suffix, itestDomain),
		Role:  roleUser,
	})
	if err != nil {
		t.Fatalf("管理员创建账号失败: %v", err)
	}

	// 首次登录：成功，响应带待改密标记
	status, env := doJSONOn(e, e.engine, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email":       res.User.Email,
		"password":    res.InitialPassword,
		"device_name": "itest-网页",
		"platform":    "web",
	}, "")
	if status != http.StatusOK || env.Code != errs.CodeOK {
		t.Fatalf("待改密码用户首次登录应成功: HTTP %d code %d (%s)", status, env.Code, env.Message)
	}
	var session struct {
		Token iTokenPair `json:"token"`
		User  iUser      `json:"user"`
	}
	if err := json.Unmarshal(env.Data, &session); err != nil {
		t.Fatalf("登录响应不是 AuthSession: %v", err)
	}
	if !session.User.MustChangePassword {
		t.Fatal("登录响应应带待改密标记为真")
	}

	// last_login_at 必须已经落库
	var at *time.Time
	if err := e.db.Raw(`SELECT last_login_at FROM users WHERE id = ?`, res.User.ID).Row().Scan(&at); err != nil {
		t.Fatalf("查询 last_login_at 失败: %v", err)
	}
	if at == nil {
		t.Fatal("登录成功后 last_login_at 应已记录，实际仍为 NULL")
	}

	// 再次登录：最近登录时间被刷新（不早于第一次）
	time.Sleep(10 * time.Millisecond)
	if _, env := doJSONOn(e, e.engine, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email":       res.User.Email,
		"password":    res.InitialPassword,
		"device_name": "itest-网页2",
		"platform":    "web",
	}, ""); env.Code != errs.CodeOK {
		t.Fatalf("第二次登录应成功: %s", env.Message)
	}
	var at2 *time.Time
	if err := e.db.Raw(`SELECT last_login_at FROM users WHERE id = ?`, res.User.ID).Row().Scan(&at2); err != nil {
		t.Fatalf("查询 last_login_at 失败: %v", err)
	}
	if at2 == nil || at2.Before(*at) {
		t.Fatalf("last_login_at 应随再次登录刷新: %v -> %v", at, at2)
	}

	// 待改密标记仍然拦截非白名单接口（403/11109），证明拦截在中间件而不在登录
	status, env = doJSONOn(e, e.engine, http.MethodPatch, "/api/v1/users/me",
		map[string]any{"nickname": "改名"}, session.Token.AccessToken)
	if status != http.StatusForbidden || env.Code != 11109 {
		t.Fatalf("待改密用户访问非白名单接口应 403/11109: HTTP %d code %d", status, env.Code)
	}
}

// B4（集成）：Redis 故障时登录限流降级为进程内限流——登录主流程不被限流器
// 故障拖垮、失败次数超过阈值仍被 429 拦截；Redis 恢复后判定自动切回 Redis。
// 故障注入：限流器经一个开关型 TCP 代理连真实 Redis，代理 closed 时接入
// 连接立刻断开（等价于 Redis 端口连接被拒），open 后恢复转发——同一只
// 客户端经历「故障 → 恢复」，走的是生产代码的自动切换路径。
func TestIntegrationLoginRateLimitFallbackOnRedisOutage(t *testing.T) {
	e := newItestEnv(t)
	if e.rdb == nil {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过 Redis 故障降级集成测试")
	}
	e.bootstrapAdmin()

	res, err := e.svc.AdminCreateUser(context.Background(), AdminCreateRequest{
		Email: fmt.Sprintf("outage-%s@%s", e.suffix, itestDomain),
		Role:  roleUser,
	})
	if err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}

	// 起代理（先放行，让 redisx.New 的探活通过），随后断开制造故障
	proxy := newOutageProxy(t, os.Getenv("AGENTMATE_TEST_REDIS_ADDR"))
	host, port := splitHostPort(t, proxy.Addr())
	limiterRDB, err := redisx.New(redisConfigFor(t, host, port))
	if err != nil {
		t.Fatalf("构造限流器客户端失败: %v", err)
	}
	t.Cleanup(func() { _ = limiterRDB.Close() })
	proxy.setOpen(false) // Redis「宕机」

	jwt := jwtx.NewManager(integrationSecret, 2*time.Hour, 30*24*time.Hour)
	outage := New(Deps{Logger: zerolog.Nop(), DB: e.db, Redis: limiterRDB, JWT: jwt})
	outageEngine := gin.New()
	if err := outage.Mount(outageEngine.Group("/api/v1")); err != nil {
		t.Fatalf("挂载故障模块失败: %v", err)
	}

	login := func(engine *gin.Engine, password string) (int, iEnv) {
		return doJSONOn(e, engine, http.MethodPost, "/api/v1/auth/login", map[string]any{
			"email":       res.User.Email,
			"password":    password,
			"device_name": "itest-降级",
			"platform":    "web",
		}, "")
	}

	// 1. 故障期间凭据正确的登录仍然成功（限流器故障不拖垮登录主流程）
	status, env := login(outageEngine, res.InitialPassword)
	if status != http.StatusOK || env.Code != errs.CodeOK {
		t.Fatalf("Redis 故障期间正常登录应成功: HTTP %d code %d (%s)", status, env.Code, env.Message)
	}

	// 2. 连续失败达到阈值：进程内降级限流生效，之后的尝试被 429 拦截
	for i := 0; i < limiterMaxAttempts; i++ {
		status, env = login(outageEngine, "wrong-down-"+string(rune('a'+i%26)))
		if env.Code != errBadCredentials.Code {
			t.Fatalf("阈值内失败应返回凭据错误: HTTP %d code %d (%s)", status, env.Code, env.Message)
		}
	}
	status, env = login(outageEngine, res.InitialPassword)
	if env.Code != errs.ErrRateLimited.Code {
		t.Fatalf("降级限流应在超过阈值后拦截登录: HTTP %d code %d (%s)", status, env.Code, env.Message)
	}

	// 3. Redis「恢复」：同一只客户端经代理重新可达，判定自动切回 Redis。
	// 降级桶里还留着超限计数；若判定仍在降级器，这里会直接 429
	proxy.setOpen(true)
	// 等连接池里的死连接被换掉（生产里 go-redis 会自动重拨，这里显式
	// 等探活通过再继续，避免首个请求撞上死连接误入降级分支）
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, pingErr := limiterRDB.Raw().Ping(context.Background()).Result()
		if pingErr == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("代理恢复后 Redis 探活仍未通过: %v", pingErr)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for i := 0; i < 3; i++ {
		status, env = login(outageEngine, "wrong-recovered-"+string(rune('a'+i)))
		if env.Code != errBadCredentials.Code {
			t.Fatalf("恢复后的失败应按 Redis 计数放行（不应被旧降级桶拦截）: HTTP %d code %d (%s)",
				status, env.Code, env.Message)
		}
	}

	// 4. 失败计数确实落回了 Redis（而不是降级桶）
	bucket := limiterBucket(kindLogin, itestIP, normalizeEmail(res.User.Email))
	n, err := limiterRDB.Raw().Get(context.Background(), limiterRDB.Key(bucket)).Int()
	if err != nil {
		t.Fatalf("恢复后 Redis 应存在登录失败计数: %v", err)
	}
	if n != 3 {
		t.Fatalf("Redis 计数应等于恢复后的失败次数 3，实际 %d", n)
	}
}
