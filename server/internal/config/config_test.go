package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 测试一律用假密码假密钥。
const devConfig = `
server:
  host: "127.0.0.1"
  port: 18090
  base_url: "http://127.0.0.1:18090"
  trusted_proxies: []
deployment:
  production: false
jwt:
  secret_key: "unit-test-jwt-secret-for-dev-config-only-0123"
  access_token_ttl: "2h"
  refresh_token_ttl: "336h"
security:
  encrypt_key: "CHANGE_ME_base64_encoded_32_byte_encrypt_master_key"
cors:
  allowed_origins:
    - "http://127.0.0.1:5173"
  allow_credentials: true
database:
  host: "127.0.0.1"
  port: 5433
  user: "agentmate"
  password: "fake_db_password"
  name: "agentmate"
  sslmode: "disable"
  max_open_conns: 20
  max_idle_conns: 5
  conn_max_lifetime: "30m"
redis:
  host: "127.0.0.1"
  port: 6380
  password: "fake_redis_password"
  db: 3
  key_prefix: "am:"
  pool_size: 20
rabbitmq:
  host: "127.0.0.1"
  port: 5674
  user: "agentmate"
  password: "fake_mq_password"
  vhost: "agentmate"
oss:
  endpoint: "127.0.0.1:9100"
  access_key: "agentmate"
  secret_key: "fake_oss_secret"
  bucket: "agentmate"
  external_endpoint: "http://127.0.0.1:9100"
  use_ssl: false
worker:
  queue_concurrency: {}
agent:
  max_tool_rounds: 20
  subagent_concurrency: 2
  subagent_max_rounds: 20
log:
  level: "debug"
  format: "text"
bootstrap:
  admin_email: "admin@example.com"
  admin_password: "fake_admin_password"
  default_providers: []
`

func writeFile(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeDevFile 在隔离环境变量的前提下写入开发配置：供断言"只有配置文件"行为的
// 测试使用；要测环境变量覆盖的测试先 clearAllEnv 再 t.Setenv，不要用本函数。
func writeDevFile(t *testing.T) string {
	t.Helper()
	clearAllEnv(t)
	return writeFile(t, devConfig)
}

func TestLoadDevConfig(t *testing.T) {
	cfg, err := Load(writeDevFile(t))
	if err != nil {
		t.Fatalf("开发配置应通过: %v", err)
	}
	if cfg.Server.Port != 18090 || cfg.Redis.DB != 3 || cfg.Redis.KeyPrefix != "am:" {
		t.Fatalf("字段读取不对: %+v", cfg)
	}
	if cfg.JWT.AccessTokenTTL.D() != 2*3600*time.Second {
		t.Fatalf("时间段解析不对: %v", cfg.JWT.AccessTokenTTL.D())
	}
	if cfg.JWT.RefreshTokenTTL.D() != 14*24*time.Hour {
		t.Fatalf("刷新令牌有效期不对: %v", cfg.JWT.RefreshTokenTTL.D())
	}
}

func TestLoadMissingFile(t *testing.T) {
	// 新口径：文件缺失允许纯环境变量兜底；两者都没有时才报错，
	// 且错误信息要列出缺失字段名（环境变量补全场景见 env_test.go）
	_, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("缺文件且无环境变量应报错: %v", err)
	}
	if !strings.Contains(err.Error(), "jwt.secret_key") {
		t.Fatalf("错误信息应列出缺失字段名: %v", err)
	}
}

func TestUnknownFieldRejected(t *testing.T) {
	bad := devConfig + "\nserver_extra:\n  oops: 1\n"
	_, err := Load(writeFile(t, bad))
	if err == nil || !strings.Contains(err.Error(), "解析失败") {
		t.Fatalf("未知字段应报错: %v", err)
	}
}

func TestRequiredEmptyFails(t *testing.T) {
	bad := strings.Replace(devConfig, `  key_prefix: "am:"`, `  key_prefix: ""`, 1)
	_, err := Load(writeFile(t, bad))
	if err == nil || !strings.Contains(err.Error(), "redis.key_prefix") {
		t.Fatalf("必填项为空应指名道姓: %v", err)
	}
}

func TestProductionChecks(t *testing.T) {
	// 违反多条生产校验，错误信息必须逐条点名
	prod := strings.Replace(devConfig, "production: false", "production: true", 1)
	prod = strings.Replace(prod, `"http://127.0.0.1:18090"`, `"https://ai.agent-mate.top"`, 1)
	prod = strings.Replace(prod, `secret_key: "unit-test-jwt-secret-for-dev-config-only-0123"`, `secret_key: "short"`, 1)
	prod = strings.Replace(prod, `sslmode: "disable"`, `sslmode: "require"`, 1)
	prod = strings.Replace(prod, "trusted_proxies: []", "trusted_proxies:\n    - \"127.0.0.1/32\"", 1)

	_, err := Load(writeFile(t, prod))
	if err == nil {
		t.Fatal("生产校验应失败")
	}
	msg := err.Error()
	for _, want := range []string{"jwt.secret_key", "security.encrypt_key"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误信息应指出 %s: %s", want, msg)
		}
	}

	// 修好 jwt 与 encrypt_key 后应通过
	prod = strings.Replace(prod, `secret_key: "short"`, `secret_key: "prod-jwt-secret-key-at-least-32-chars!!"`, 1)
	prod = strings.Replace(prod,
		`encrypt_key: "CHANGE_ME_base64_encoded_32_byte_encrypt_master_key"`,
		`encrypt_key: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="`, 1)
	if _, err := Load(writeFile(t, prod)); err != nil {
		t.Fatalf("修好后的生产配置应通过: %v", err)
	}

	// sslmode=disable 在生产必须失败
	prodDisable := strings.Replace(prod, `sslmode: "require"`, `sslmode: "disable"`, 1)
	_, err = Load(writeFile(t, prodDisable))
	if err == nil || !strings.Contains(err.Error(), "database.sslmode") {
		t.Fatalf("生产 sslmode=disable 应失败: %v", err)
	}

	// trusted_proxies 为空在生产必须失败
	prodNoProxy := strings.Replace(prod, "trusted_proxies:\n    - \"127.0.0.1/32\"", "trusted_proxies: []", 1)
	_, err = Load(writeFile(t, prodNoProxy))
	if err == nil || !strings.Contains(err.Error(), "server.trusted_proxies") {
		t.Fatalf("生产 trusted_proxies 为空应失败: %v", err)
	}

	// base_url 非 https 在生产必须失败
	prodHTTP := strings.Replace(prod, `"https://ai.agent-mate.top"`, `"http://ai.agent-mate.top"`, 1)
	_, err = Load(writeFile(t, prodHTTP))
	if err == nil || !strings.Contains(err.Error(), "server.base_url") {
		t.Fatalf("生产 base_url 非 https 应失败: %v", err)
	}
}

func TestErrorMessageNoSecrets(t *testing.T) {
	bad := strings.Replace(devConfig, `password: "fake_db_password"`, `password: ""`, 1)
	_, err := Load(writeFile(t, bad))
	if err == nil {
		t.Fatal("密码为空应报错")
	}
	if strings.Contains(err.Error(), "fake_") || strings.Contains(err.Error(), "password: ") {
		t.Fatalf("错误信息不得包含任何密码值: %s", err.Error())
	}
}

func TestServerAddrAndDSN(t *testing.T) {
	cfg, _ := Load(writeDevFile(t))
	if cfg.ServerAddr() != "127.0.0.1:18090" {
		t.Fatalf("ServerAddr=%s", cfg.ServerAddr())
	}
	dsn := cfg.Database.DSN()
	for _, part := range []string{"host='127.0.0.1'", "port=5433", "user='agentmate'", "dbname='agentmate'", "sslmode='disable'"} {
		if !strings.Contains(dsn, part) {
			t.Fatalf("DSN 缺 %s: %s", part, dsn)
		}
	}
}

// 密码等字段含空格或特殊字符时必须被单引号包住并转义，否则连接串会被
// 截断甚至被拼进额外参数。
func TestDSNQuotesSpecialChars(t *testing.T) {
	cfg, _ := Load(writeDevFile(t))
	cfg.Database.Password = `pass word's \db`
	dsn := cfg.Database.DSN()
	if !strings.Contains(dsn, `password='pass word\'s \\db'`) {
		t.Fatalf("特殊字符密码应被转义包裹: %s", dsn)
	}
}

// 生产守卫必须拦下模板占位值：JWT 占位恰好超过 32 字符，单看长度拦不住；
// 管理员密码占位与加密主密钥占位同理。
func TestProductionRejectsTemplatePlaceholders(t *testing.T) {
	mkProd := func(replacements ...[2]string) string {
		prod := strings.Replace(devConfig, "production: false", "production: true", 1)
		prod = strings.Replace(prod, `"http://127.0.0.1:18090"`, `"https://ai.agent-mate.top"`, 1)
		prod = strings.Replace(prod, `secret_key: "unit-test-jwt-secret-for-dev-config-only-0123"`, `secret_key: "prod-jwt-secret-key-at-least-32-chars!!"`, 1)
		prod = strings.Replace(prod, `sslmode: "disable"`, `sslmode: "require"`, 1)
		prod = strings.Replace(prod, "trusted_proxies: []", "trusted_proxies:\n    - \"127.0.0.1/32\"", 1)
		prod = strings.Replace(prod,
			`encrypt_key: "CHANGE_ME_base64_encoded_32_byte_encrypt_master_key"`,
			`encrypt_key: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="`, 1)
		for _, r := range replacements {
			prod = strings.Replace(prod, r[0], r[1], 1)
		}
		return prod
	}
	cases := []struct {
		name     string
		old      string
		template string
		wantErr  string
	}{
		{"jwt 占位", `secret_key: "prod-jwt-secret-key-at-least-32-chars!!"`,
			`secret_key: "CHANGE_ME_jwt_secret_key_at_least_32_chars"`, "jwt.secret_key"},
		{"admin 密码占位", `admin_password: "fake_admin_password"`,
			`admin_password: "CHANGE_ME_admin_password"`, "bootstrap.admin_password"},
		{"encrypt 占位", `encrypt_key: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="`,
			`encrypt_key: "CHANGE_ME_base64_encoded_32_byte_encrypt_master_key"`, "security.encrypt_key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Load(writeFile(t, mkProd([2]string{c.old, c.template})))
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("占位值应被拦下并点名 %s: %v", c.wantErr, err)
			}
		})
	}
	// 全部占位值修好后应通过
	if _, err := Load(writeFile(t, mkProd([2]string{`admin_password: "fake_admin_password"`, `admin_password: "real-but-fake-admin-pw"`}))); err != nil {
		t.Fatalf("占位值修好后生产配置应通过: %v", err)
	}
}

// 配置文件解析失败只报行号与固定话术，不透传 yaml 原始报错（原始报错
// 会把出错位置的值回显出来）；空文件给一句明确的话。
func TestParseErrorNoValueEcho(t *testing.T) {
	// 时间段字段写成不合法的值（值本身无敏感内容，只验证不回显）
	bad := strings.Replace(devConfig, `access_token_ttl: "2h"`, `access_token_ttl: "forty"`, 1)
	_, err := Load(writeFile(t, bad))
	if err == nil {
		t.Fatal("时间段不合法应报错")
	}
	msg := err.Error()
	for _, want := range []string{"解析失败", "格式不合法"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("解析错误应含 %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "forty") {
		t.Fatalf("解析错误不得回显原值: %s", msg)
	}

	// 类型不匹配走 yaml 的 TypeError（带行号）：应报行号且不回显原值
	bad2 := strings.Replace(devConfig, "port: 18090", `port: "eighteen"`, 1)
	_, err = Load(writeFile(t, bad2))
	if err == nil {
		t.Fatal("端口类型不匹配应报错")
	}
	msg = err.Error()
	if !strings.Contains(msg, "解析失败") || !strings.Contains(msg, "第") {
		t.Fatalf("TypeError 应报行号: %s", msg)
	}
	if strings.Contains(msg, "eighteen") {
		t.Fatalf("解析错误不得回显原值: %s", msg)
	}

	// 空文件
	empty := writeFile(t, "   \n  \n")
	_, err = Load(empty)
	if err == nil || !strings.Contains(err.Error(), "是空的") {
		t.Fatalf("空文件应给明确报错: %v", err)
	}
}

// 全局限流配置字段（security 节）的校验：负数与超上限必须点名报错且不含取值；
// 0 表示未设置、用中间件内置默认值，合法不报错。
func TestGlobalRateConfigValidation(t *testing.T) {
	cfg, err := Load(writeDevFile(t))
	if err != nil {
		t.Fatalf("未写限流字段的开发配置应通过（0=默认值）: %v", err)
	}
	if cfg.Security.GlobalRateCapacity != 0 || cfg.Security.GlobalRatePerSecond != 0 {
		t.Fatalf("未写的字段应为 0: %+v", cfg.Security)
	}

	mk := func(capacity, perSecond int) *Config {
		c, _ := Load(writeDevFile(t))
		c.Security.GlobalRateCapacity = capacity
		c.Security.GlobalRatePerSecond = perSecond
		return c
	}
	for _, c := range []struct {
		name string
		cfg  *Config
	}{
		{"容量为负", mk(-1, 8)},
		{"容量超上限", mk(1_000_001, 8)},
		{"回填为负", mk(240, -2)},
		{"回填超上限", mk(240, 100_001)},
	} {
		err := c.cfg.Validate()
		if err == nil {
			t.Fatalf("%s 应报错", c.name)
		}
		if !strings.Contains(err.Error(), "security.global_rate") {
			t.Fatalf("%s 的报错应点名限流字段: %v", c.name, err)
		}
	}
	if err := mk(240, 8).Validate(); err != nil {
		t.Fatalf("合法限流配置不应报错: %v", err)
	}
}

// prodBase 构造一份能通过全部生产校验的配置字符串（用明显的假密钥）。
func prodBase(t *testing.T) string {
	t.Helper()
	clearAllEnv(t)
	prod := strings.Replace(devConfig, "production: false", "production: true", 1)
	prod = strings.Replace(prod, `"http://127.0.0.1:18090"`, `"https://ai.agent-mate.top"`, 1)
	prod = strings.Replace(prod, `secret_key: "unit-test-jwt-secret-for-dev-config-only-0123"`, `secret_key: "prod-jwt-secret-key-at-least-32-chars!!"`, 1)
	prod = strings.Replace(prod, `sslmode: "disable"`, `sslmode: "require"`, 1)
	prod = strings.Replace(prod, "trusted_proxies: []", "trusted_proxies:\n    - \"127.0.0.1/32\"", 1)
	prod = strings.Replace(prod,
		`encrypt_key: "CHANGE_ME_base64_encoded_32_byte_encrypt_master_key"`,
		`encrypt_key: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="`, 1)
	if _, err := Load(writeFile(t, prod)); err != nil {
		t.Fatalf("生产基线配置应可通过: %v", err)
	}
	return prod
}

// 生产模式 sslmode 只拒绝 disable（allow/prefer/require/verify-ca/verify-full
// 都放行）：自带的两套生产部署数据库与应用同在受信内网、Postgres 没有 TLS
// 配置，取值是 prefer——强制 ≥ require 会让官方部署照文档配出来起不来。
func TestProductionSSLModeRejectsDisableOnly(t *testing.T) {
	prod := prodBase(t)
	bad := strings.Replace(prod, `sslmode: "require"`, `sslmode: "disable"`, 1)
	_, err := Load(writeFile(t, bad))
	if err == nil || !strings.Contains(err.Error(), "database.sslmode") {
		t.Fatalf("生产 sslmode=disable 应失败并点名 database.sslmode: %v", err)
	}
	for _, mode := range []string{"allow", "prefer", "require", "verify-ca", "verify-full"} {
		ok := strings.Replace(prod, `sslmode: "require"`, `sslmode: "`+mode+`"`, 1)
		if _, err := Load(writeFile(t, ok)); err != nil {
			t.Fatalf("生产 sslmode=%s 应通过: %v", mode, err)
		}
	}
}

// deployValues 按仓库自带生产部署文件里的真实取值核对：compose 与 env 模板
// 都用 sslmode=prefer（compose 的可信代理是 172.28.0.0/16）。这些取值一旦
// 改动，这里的测试失败就是在提醒「校验口径与部署样例脱节」。
func TestProductionAcceptsBundledDeployValues(t *testing.T) {
	prod := prodBase(t)

	compose, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "compose", "docker-compose.yml"))
	if err != nil {
		t.Fatalf("读 deploy/compose/docker-compose.yml 失败: %v", err)
	}
	envFile, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "agentmate.env.example"))
	if err != nil {
		t.Fatalf("读 deploy/agentmate.env.example 失败: %v", err)
	}

	sslModeFrom := func(text, pattern string) string {
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, pattern) {
				continue
			}
			v := strings.TrimSpace(strings.TrimPrefix(line, pattern))
			v = strings.Trim(v, `"'`)
			return v
		}
		return ""
	}
	composeMode := sslModeFrom(string(compose), "AGENTMATE_DATABASE_SSLMODE:")
	envMode := sslModeFrom(string(envFile), "AGENTMATE_DATABASE_SSLMODE=")
	if composeMode == "" || envMode == "" {
		t.Fatalf("部署文件里找不到 sslmode 取值: compose=%q env=%q", composeMode, envMode)
	}

	// compose 的可信代理是 172.28.0.0/16（与文件里 AGENTMATE_SERVER_TRUSTED_PROXIES_JSON 一致）
	if !strings.Contains(string(compose), `"172.28.0.0/16"`) {
		t.Fatalf("compose 的可信代理不再是 172.28.0.0/16，请同步本测试")
	}

	for _, mode := range []string{composeMode, envMode} {
		ok := strings.Replace(prod, `sslmode: "require"`, `sslmode: "`+mode+`"`, 1)
		ok = strings.Replace(ok, `"127.0.0.1/32"`, `"172.28.0.0/16"`, 1)
		if _, err := Load(writeFile(t, ok)); err != nil {
			t.Fatalf("自带部署的取值（sslmode=%s、trusted_proxies=172.28.0.0/16）在生产模式应通过校验: %v", mode, err)
		}
	}
}

// jwt 密钥长度不足 32 字节在所有模式下都拒绝（HS256 短密钥可被离线穷举）：
// 此前开发模式只拦空值，短密钥能过 --check-config、启动时才 panic。
func TestJWTSecretMinLengthAllModes(t *testing.T) {
	clearAllEnv(t)
	short := strings.Replace(devConfig, `secret_key: "unit-test-jwt-secret-for-dev-config-only-0123"`, `secret_key: "unit-test-short-secret"`, 1)
	_, err := Load(writeFile(t, short))
	if err == nil || !strings.Contains(err.Error(), "jwt.secret_key") || !strings.Contains(err.Error(), "32") {
		t.Fatalf("短密钥应被拒绝并点名 jwt.secret_key（只报长度不回显值）: %v", err)
	}
	if strings.Contains(err.Error(), "unit-test-short-secret") {
		t.Fatalf("错误信息不得回显密钥值: %v", err)
	}
	// 恰好 32 字节：通过（开发模式）
	exact := strings.Replace(devConfig,
		`secret_key: "unit-test-jwt-secret-for-dev-config-only-0123"`,
		`secret_key: "0123456789abcdef0123456789abcdef"`, 1)
	if _, err := Load(writeFile(t, exact)); err != nil {
		t.Fatalf("32 字节密钥应通过: %v", err)
	}
}

// 生产模式 trusted_proxies 含 /0 全网段必须报错：/0 等于信任任何来源的
// X-Forwarded-For，按 IP 的限流都会被伪造头绕过。IPv4 映射写法
// ::ffff:0:0/96 掩码是 96，但 Contains 下等于信任全部 IPv4，同样要拦。
func TestProductionRejectsZeroNetworkTrustedProxy(t *testing.T) {
	prod := prodBase(t)
	for _, cidr := range []string{"0.0.0.0/0", "::/0", "::ffff:0:0/96"} {
		bad := strings.Replace(prod, `"127.0.0.1/32"`, `"`+cidr+`"`, 1)
		_, err := Load(writeFile(t, bad))
		if err == nil || !strings.Contains(err.Error(), "server.trusted_proxies") {
			t.Fatalf("生产 trusted_proxies 含 %s 应失败: %v", cidr, err)
		}
	}
	// 具体网段不受影响（含 IPv4 映射的非全网段写法）
	for _, cidr := range []string{"10.0.0.0/24", "::ffff:10.0.0.0/104"} {
		ok := strings.Replace(prod, `"127.0.0.1/32"`, `"`+cidr+`"`, 1)
		if _, err := Load(writeFile(t, ok)); err != nil {
			t.Fatalf("具体可信网段 %s 应通过: %v", cidr, err)
		}
	}
}

// CORS 通配来源 + 允许凭据是危险组合，任何模式都判为配置错误：服务端回显
// 任意 Origin 并发 Allow-Credentials 时，等于向任意站点放行带凭据跨域。
func TestCORSWildcardWithCredentialsRejected(t *testing.T) {
	clearAllEnv(t)
	// 开发模式
	dev := strings.Replace(devConfig, `    - "http://127.0.0.1:5173"`, `    - "*"`, 1)
	_, err := Load(writeFile(t, dev))
	if err == nil || !strings.Contains(err.Error(), "cors.") {
		t.Fatalf("开发模式通配来源+凭据应报错: %v", err)
	}
	// 生产模式同样报错
	prod := strings.Replace(prodBase(t), `    - "http://127.0.0.1:5173"`, `    - "*"`, 1)
	_, err = Load(writeFile(t, prod))
	if err == nil || !strings.Contains(err.Error(), "cors.") {
		t.Fatalf("生产模式通配来源+凭据应报错: %v", err)
	}
	// 通配来源但关闭凭据：允许（只放行不带凭据的跨域）
	devNoCred := strings.Replace(dev, `allow_credentials: true`, `allow_credentials: false`, 1)
	if _, err := Load(writeFile(t, devNoCred)); err != nil {
		t.Fatalf("通配来源+关闭凭据应通过: %v", err)
	}
}
