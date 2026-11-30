package auth

// 接口级集成测试：httptest 在进程内挂载路由，连真实 PostgreSQL 与 Redis。
// 依赖本机开发依赖栈（迁移 000002/000003 的表 + Redis），用环境变量开关：
//
//	AGENTMATE_TEST_PG_DSN='postgres://<用户>:<密码>@127.0.0.1:5433/agentmate_test_auth?sslmode=disable'
//	AGENTMATE_TEST_REDIS_ADDR='127.0.0.1:6380'
//	AGENTMATE_TEST_REDIS_PASSWORD='<redis 密码>'
//	AGENTMATE_TEST_REDIS_DB='3'
//
// 未设置 PG DSN 时全部跳过（单元测试不受影响）。测试数据用独立邮箱段，
// 结束时清理，不污染开发库 agentmate。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	migrations "gitee.com/poached-egg666/agentmate/server/migrations"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
)

// 测试专用假密钥（仓库规约：测试用明显假密钥）。
const integrationSecret = "integration-test-secret-not-a-real-key"

// 测试数据邮箱段与 IP，保证限流桶互相隔离、清理有明确边界。
const (
	itestDomain    = "itest-auth.example.com"
	itestIP        = "203.0.113.77"
	itestPassword  = "itest-password-123"
	itestAdminPass = "itest-admin-pass-456"
)

var (
	itestDB   *gorm.DB
	itestOnce sync.Once
	itestErr  error
)

// TestMain 迁移一次测试库（幂等），其余用例共用连接。
func TestMain(m *testing.M) {
	code := 1
	func() {
		dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
		if dsn == "" {
			itestErr = fmt.Errorf("未设置 AGENTMATE_TEST_PG_DSN")
			code = m.Run()
			return
		}
		itestOnce.Do(func() {
			db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
			if err != nil {
				itestErr = fmt.Errorf("连接测试库失败: %w", err)
				return
			}
			sqlDB, err := db.DB()
			if err != nil {
				itestErr = err
				return
			}
			// 幂等迁移到最新版本（含其他模块的迁移，测试库结构与开发库一致）
			if err := migrations.Up(sqlDB); err != nil {
				itestErr = fmt.Errorf("迁移测试库失败: %w", err)
				return
			}
			itestDB = db
		})
		code = m.Run()
	}()
	os.Exit(code)
}

// itestEnv 是单个用例的进程内服务环境。
type itestEnv struct {
	t      *testing.T
	db     *gorm.DB
	rdb    *redisx.Client
	engine *gin.Engine
	mod    *Module
	svc    *service
	admin  string // 本用例的管理员邮箱
	suffix string // 本用例的唯一后缀
}

// newItestEnv 构建环境：真实 PG/Redis + 进程内 Gin。未设环境变量则跳过。
func newItestEnv(t *testing.T) *itestEnv {
	t.Helper()
	if os.Getenv("AGENTMATE_TEST_PG_DSN") == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过集成测试")
	}
	if itestDB == nil {
		t.Fatalf("测试库不可用: %v", itestErr)
	}
	t.Setenv("GIN_MODE", "test")
	gin.SetMode(gin.TestMode)

	addr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	var rdb *redisx.Client
	if addr != "" {
		host, port := splitHostPort(t, addr)
		dbNum, _ := strconv.Atoi(os.Getenv("AGENTMATE_TEST_REDIS_DB"))
		var err error
		rdb, err = redisx.New(config.RedisConfig{
			Host: host, Port: port,
			Password:  os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"),
			DB:        dbNum,
			KeyPrefix: "am:",
		})
		if err != nil {
			t.Fatalf("连接 Redis 失败: %v", err)
		}
	}

	e := &itestEnv{t: t, db: itestDB, rdb: rdb}
	// 限流计数是跨用例的全局状态：上一轮运行残留的计数会把「刷新/登录应
	// 成功」的用例误伤成 429（键按设备与 IP 计，测试的固定 IP 每轮相同）。
	// 用例开头先清掉认证测试前缀下的限流键，结束再清一次，保证可重复运行。
	e.cleanLimiterKeys()
	e.suffix = fmt.Sprintf("%d", time.Now().UnixNano())
	e.admin = fmt.Sprintf("bootstrap-%s@%s", e.suffix, itestDomain)

	jwt := jwtx.NewManager(integrationSecret, 2*time.Hour, 30*24*time.Hour)
	e.mod = New(Deps{Logger: zerolog.Nop(), DB: e.db, Redis: rdb, JWT: jwt,
		// 头像文件校验与旧头像保留期安排走文件模块（Get / 安排都只查元数据表，
		// 不碰 MinIO 对象）；同一网关实例实现两个窄接口
		Files:        itFileGateway{inner: itFileService(e.db)},
		AvatarExpiry: itFileGateway{inner: itFileService(e.db)},
		// 设备下线事件经独立的事件中枢实例发布（跨实例经 Redis Pub/Sub
		// 转发，测试里用另一个中枢实例订阅即可收到）
		Events: itEventPublisher{inner: chat.NewEventHub(rdb, zerolog.Nop())}})
	e.svc = e.mod.svc
	e.engine = gin.New()
	api := e.engine.Group("/api/v1")
	if err := e.mod.Mount(api); err != nil {
		t.Fatalf("挂载路由失败: %v", err)
	}

	t.Cleanup(func() { e.cleanup() })
	return e
}

// cleanup 清掉本用例创建的用户、设备与邀请码（按测试专属邮箱段），
// 以及本前缀下的限流计数键。
func (e *itestEnv) cleanup() {
	if e.db == nil {
		return
	}
	e.cleanLimiterKeys()
	e.db.Exec(`DELETE FROM devices WHERE user_id IN (SELECT id FROM users WHERE email LIKE ?)`, "%@"+itestDomain)
	e.db.Exec(`DELETE FROM invites WHERE created_by IN (SELECT id FROM users WHERE email LIKE ?)`, "%@"+itestDomain)
	e.db.Exec(`DELETE FROM users WHERE email LIKE ?`, "%@"+itestDomain)
}

// cleanLimiterKeys 按前缀扫描删除认证限流键（authrl:*）。只清理认证模块
// 自己的前缀空间，不碰共享测试 Redis 上其他模块的键。
func (e *itestEnv) cleanLimiterKeys() {
	if e.rdb == nil {
		return
	}
	ctx := context.Background()
	pattern := e.rdb.Key("authrl:*")
	var cursor uint64
	for {
		keys, next, err := e.rdb.Raw().Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return
		}
		if len(keys) > 0 {
			_ = e.rdb.Raw().Del(ctx, keys...).Err()
		}
		cursor = next
		if cursor == 0 {
			return
		}
	}
}

// bootstrapAdmin 幂等创建本用例的管理员。
func (e *itestEnv) bootstrapAdmin() {
	e.t.Helper()
	if err := e.mod.CreateAdminOnce(context.Background(), e.admin, itestAdminPass); err != nil {
		e.t.Fatalf("引导管理员失败: %v", err)
	}
}

// createUser 管理员开一个测试账号并把密码改成 itestPassword。账号一律由
// 管理员创建（注册接口已移除）；must_change_password 随改密清除，后续
// 受保护接口与固定密码登录都可用。
func (e *itestEnv) createUser(email string) iUser {
	e.t.Helper()
	res, err := e.svc.AdminCreateUser(context.Background(), AdminCreateRequest{
		Email: email, Nickname: "测试用户", Role: roleUser,
	})
	if err != nil {
		e.t.Fatalf("管理员创建测试账号失败: %v", err)
	}
	sess := e.loginWithPassword(email, res.InitialPassword, "初始化", "web")
	status, env := e.doJSON(http.MethodPut, "/api/v1/users/me/password", map[string]any{
		"current_password": res.InitialPassword, "new_password": itestPassword,
	}, sess.Token.AccessToken)
	e.mustOK(status, env, "初始化测试密码")
	return iUser{ID: res.User.ID, Email: res.User.Email, Nickname: res.User.Nickname,
		Role: res.User.Role, Status: res.User.Status}
}

// doJSON 发一个 JSON 请求并解析统一响应壳。token 非空时带 Bearer 头。
func (e *itestEnv) doJSON(method, path string, body any, token string) (int, iEnv) {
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
	e.engine.ServeHTTP(w, req)

	var env iEnv
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		e.t.Fatalf("响应不是统一壳(%d): %s", w.Code, w.Body.String())
	}
	return w.Code, env
}

// iEnv 统一响应壳。
type iEnv struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// iUser / iTokenPair / iSession / iDevice / iPage 镜像契约响应结构。
type iUser struct {
	ID                 string  `json:"id"`
	Email              string  `json:"email"`
	Nickname           string  `json:"nickname"`
	AvatarFileID       *string `json:"avatar_file_id"`
	Role               string  `json:"role"`
	Status             string  `json:"status"`
	MustChangePassword bool    `json:"must_change_password"`
	LastLoginAt        *string `json:"last_login_at"`
	CreatedAt          string  `json:"created_at"`
}

type iTokenPair struct {
	AccessToken           string `json:"access_token"`
	RefreshToken          string `json:"refresh_token"`
	TokenType             string `json:"token_type"`
	AccessTokenExpiresIn  int64  `json:"access_token_expires_in"`
	RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
}

type iSession struct {
	Token iTokenPair `json:"token"`
	User  iUser      `json:"user"`
}

type iDevice struct {
	ID           string  `json:"id"`
	DeviceName   string  `json:"device_name"`
	Platform     string  `json:"platform"`
	IsCurrent    bool    `json:"is_current"`
	LastActiveAt *string `json:"last_active_at"`
	ExpiresAt    string  `json:"expires_at"`
	CreatedAt    string  `json:"created_at"`
}

type iPage struct {
	List     []iDevice `json:"list"`
	Total    int64     `json:"total"`
	Page     int       `json:"page"`
	PageSize int       `json:"page_size"`
}

// decode 把 data 解到目标结构。
func (e *itestEnv) decode(env iEnv, dst any) {
	e.t.Helper()
	if err := json.Unmarshal(env.Data, dst); err != nil {
		e.t.Fatalf("解析 data 失败: %v（原文 %s）", err, string(env.Data))
	}
}

func splitHostPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	i := strings.LastIndexByte(addr, ':')
	if i < 0 {
		t.Fatalf("Redis 地址缺端口: %s", addr)
	}
	port, err := strconv.Atoi(addr[i+1:])
	if err != nil {
		t.Fatalf("Redis 端口不合法: %v", err)
	}
	return addr[:i], port
}

// itestEmail 生成一个本用例专属邮箱。
func (e *itestEnv) itestEmail(name string) string {
	return fmt.Sprintf("%s-%s@%s", name, e.suffix, itestDomain)
}

// mustOK 断言响应是 200 且业务码 0。
func (e *itestEnv) mustOK(status int, env iEnv, what string) {
	e.t.Helper()
	if status != http.StatusOK || env.Code != errs.CodeOK {
		e.t.Fatalf("%s 应成功，得到 HTTP %d code %d message %s", what, status, env.Code, env.Message)
	}
}

// login 用接口登录并返回会话（固定测试密码）。
func (e *itestEnv) login(email, deviceName, platform string) iSession {
	e.t.Helper()
	return e.loginWithPassword(email, itestPassword, deviceName, platform)
}

// loginWithPassword 用给定密码登录并返回会话。
func (e *itestEnv) loginWithPassword(email, password, deviceName, platform string) iSession {
	e.t.Helper()
	status, env := e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"email": email, "password": password,
		"device_name": deviceName, "platform": platform,
	}, "")
	e.mustOK(status, env, "登录 "+email)
	var s iSession
	e.decode(env, &s)
	return s
}
