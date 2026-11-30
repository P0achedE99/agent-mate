package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// clearAllEnv 清掉真实环境里可能存在的 AGENTMATE_ 变量并在测试结束后恢复，
// 保证"只有配置文件"的行为断言不被外部环境污染，测试之间互不带走变量。
func clearAllEnv(t *testing.T) {
	t.Helper()
	for _, name := range allEnvNames() {
		old, ok := os.LookupEnv(name)
		if !ok {
			continue
		}
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("清理环境变量 %s 失败: %v", name, err)
		}
		t.Cleanup(func() { _ = os.Setenv(name, old) })
	}
}

// setEnvMap 批量注册测试环境变量（t.Setenv 自动在测试结束后恢复）。
func setEnvMap(t *testing.T, m map[string]string) {
	t.Helper()
	for k, v := range m {
		t.Setenv(k, v)
	}
}

// envOnlyRequiredVars 纯环境变量启动所需的最小集合（与 Validate 的必填项一一对应）。
// 取值全是明显的假值。
func envOnlyRequiredVars() map[string]string {
	return map[string]string{
		"AGENTMATE_SERVER_PORT":                "18090",
		"AGENTMATE_SERVER_BASE_URL":            "http://127.0.0.1:18090",
		"AGENTMATE_JWT_SECRET_KEY":             "unit-test-jwt-secret-key-at-least-32-chars",
		"AGENTMATE_JWT_ACCESS_TOKEN_TTL":       "2h",
		"AGENTMATE_JWT_REFRESH_TOKEN_TTL":      "336h",
		"AGENTMATE_DATABASE_HOST":              "127.0.0.1",
		"AGENTMATE_DATABASE_PORT":              "5433",
		"AGENTMATE_DATABASE_USER":              "agentmate",
		"AGENTMATE_DATABASE_PASSWORD":          "fake_db_password",
		"AGENTMATE_DATABASE_NAME":              "agentmate",
		"AGENTMATE_DATABASE_SSLMODE":           "disable",
		"AGENTMATE_REDIS_HOST":                 "127.0.0.1",
		"AGENTMATE_REDIS_PORT":                 "6380",
		"AGENTMATE_REDIS_DB":                   "3",
		"AGENTMATE_REDIS_KEY_PREFIX":           "am:",
		"AGENTMATE_RABBITMQ_HOST":              "127.0.0.1",
		"AGENTMATE_RABBITMQ_PORT":              "5674",
		"AGENTMATE_RABBITMQ_USER":              "agentmate",
		"AGENTMATE_RABBITMQ_PASSWORD":          "fake_mq_password",
		"AGENTMATE_RABBITMQ_VHOST":             "agentmate",
		"AGENTMATE_OSS_ENDPOINT":               "127.0.0.1:9100",
		"AGENTMATE_OSS_ACCESS_KEY":             "agentmate",
		"AGENTMATE_OSS_SECRET_KEY":             "fake_oss_secret",
		"AGENTMATE_OSS_BUCKET":                 "agentmate",
		"AGENTMATE_AGENT_MAX_TOOL_ROUNDS":      "20",
		"AGENTMATE_AGENT_SUBAGENT_CONCURRENCY": "2",
		"AGENTMATE_AGENT_SUBAGENT_MAX_ROUNDS":  "20",
		"AGENTMATE_LOG_LEVEL":                  "debug",
		"AGENTMATE_BOOTSTRAP_ADMIN_EMAIL":      "admin@example.com",
		"AGENTMATE_BOOTSTRAP_ADMIN_PASSWORD":   "fake_admin_password",
	}
}

// devConfig 的叶子字段数（空集合计 0），用于校验来源摘要的文件项数。
const devConfigFileItems = 43

func TestFileOnlyUnchanged(t *testing.T) {
	clearAllEnv(t)
	cfg, err := Load(writeFile(t, devConfig))
	if err != nil {
		t.Fatalf("只有配置文件时应与原行为一致: %v", err)
	}
	if cfg.Server.Port != 18090 || cfg.Database.Password != "fake_db_password" {
		t.Fatalf("字段值不应被改动: %+v", cfg.Server)
	}
	if got := cfg.EnvSourcedFields(); len(got) != 0 {
		t.Fatalf("无环境变量时不应有环境变量来源字段: %v", got)
	}
	want := fmt.Sprintf("配置来源：环境变量 0 项、配置文件 %d 项", devConfigFileItems)
	if cfg.SourceSummary() != want {
		t.Fatalf("来源摘要不对: got %q want %q", cfg.SourceSummary(), want)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	clearAllEnv(t)
	t.Setenv("AGENTMATE_SERVER_PORT", "18091")
	t.Setenv("AGENTMATE_DATABASE_PASSWORD", "fake_env_db_password")
	t.Setenv("AGENTMATE_JWT_ACCESS_TOKEN_TTL", "30s")

	cfg, err := Load(writeFile(t, devConfig))
	if err != nil {
		t.Fatalf("环境变量覆盖应通过: %v", err)
	}
	if cfg.Server.Port != 18091 {
		t.Fatalf("环境变量应覆盖文件端口: %d", cfg.Server.Port)
	}
	if cfg.Database.Password != "fake_env_db_password" {
		t.Fatalf("环境变量应覆盖文件密码")
	}
	if cfg.JWT.AccessTokenTTL.D() != 30*time.Second {
		t.Fatalf("环境变量应覆盖时间段: %v", cfg.JWT.AccessTokenTTL.D())
	}
	// 未覆盖的字段仍取文件值
	if cfg.Redis.KeyPrefix != "am:" {
		t.Fatalf("未覆盖字段应保留文件值: %s", cfg.Redis.KeyPrefix)
	}
	if cfg.SourceSummary() != fmt.Sprintf("配置来源：环境变量 3 项、配置文件 %d 项", devConfigFileItems) {
		t.Fatalf("来源摘要不对: %s", cfg.SourceSummary())
	}
	got := cfg.EnvSourcedFields()
	want := []string{"database.password", "jwt.access_token_ttl", "server.port"}
	if len(got) != len(want) {
		t.Fatalf("环境变量来源字段不对: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("环境变量来源字段不对: got %v want %v", got, want)
		}
	}
}

func TestEnvOnlyComplete(t *testing.T) {
	clearAllEnv(t)
	setEnvMap(t, envOnlyRequiredVars())

	cfg, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatalf("环境变量补全必填项后，文件缺失也应能启动: %v", err)
	}
	if cfg.Server.Port != 18090 || cfg.Database.Port != 5433 {
		t.Fatalf("环境变量值未生效: %d/%d", cfg.Server.Port, cfg.Database.Port)
	}
	if cfg.JWT.AccessTokenTTL.D() != 2*time.Hour {
		t.Fatalf("时间段解析不对: %v", cfg.JWT.AccessTokenTTL.D())
	}
	if cfg.SourceSummary() != "配置来源：环境变量 30 项、配置文件 0 项" {
		t.Fatalf("来源摘要不对: %s", cfg.SourceSummary())
	}
}

func TestEnvOnlyIncomplete(t *testing.T) {
	clearAllEnv(t)
	// 只给一部分，其余必填项缺失
	t.Setenv("AGENTMATE_SERVER_PORT", "18090")
	t.Setenv("AGENTMATE_DATABASE_HOST", "127.0.0.1")

	_, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err == nil {
		t.Fatal("文件缺失且环境变量不全应报错")
	}
	msg := err.Error()
	for _, want := range []string{"不存在", "jwt.secret_key", "database.password", "bootstrap.admin_email"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误信息应包含 %q: %s", want, msg)
		}
	}
}

func TestEnvTypeErrors(t *testing.T) {
	cases := []struct {
		name string
		env  string
		val  string
	}{
		{"整数不合法", "AGENTMATE_SERVER_PORT", "abc"},
		{"时间段不合法", "AGENTMATE_JWT_ACCESS_TOKEN_TTL", "forty"},
		{"布尔不合法", "AGENTMATE_DEPLOYMENT_PRODUCTION", "yes-please"},
		{"JSON 不是合法 JSON", "AGENTMATE_SERVER_TRUSTED_PROXIES_JSON", `["127.0.0.1/32"`},
		{"JSON 结构不匹配", "AGENTMATE_SERVER_TRUSTED_PROXIES_JSON", `{"oops": 1}`},
		{"JSON 未知子字段", "AGENTMATE_BOOTSTRAP_DEFAULT_PROVIDERS_JSON", `[{"name":"x","type":"openai","base_url":"http://x","nope":1}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearAllEnv(t)
			t.Setenv(tc.env, tc.val)
			_, err := Load(writeFile(t, devConfig))
			if err == nil {
				t.Fatalf("%s 应报错", tc.env)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.env) {
				t.Fatalf("错误信息应指出环境变量名 %s: %s", tc.env, msg)
			}
			if !strings.Contains(msg, ".") {
				t.Fatalf("错误信息应指出字段路径: %s", msg)
			}
			// 报错绝不能回显取值（哪怕值本身不是密钥）
			if strings.Contains(msg, tc.val) {
				t.Fatalf("错误信息不得包含环境变量的值: %s", msg)
			}
		})
	}
}

func TestEnvJSONComplexTypes(t *testing.T) {
	clearAllEnv(t)
	t.Setenv("AGENTMATE_SERVER_TRUSTED_PROXIES_JSON", `["10.0.0.0/8", "127.0.0.1/32"]`)
	t.Setenv("AGENTMATE_CORS_ALLOWED_ORIGINS_JSON", `["https://ai.agent-mate.top"]`)
	t.Setenv("AGENTMATE_WORKER_QUEUE_CONCURRENCY_JSON", `{"agentmate.demo": 2}`)
	t.Setenv("AGENTMATE_BOOTSTRAP_DEFAULT_PROVIDERS_JSON",
		`[{"name":"deepseek","type":"openai_compatible","capabilities":["chat","embedding"],"base_url":"https://api.example.com","api_key":"fake_provider_key","models":["deepseek-chat"]}]`)

	cfg, err := Load(writeFile(t, devConfig))
	if err != nil {
		t.Fatalf("JSON 环境变量应解析成功: %v", err)
	}
	if len(cfg.Server.TrustedProxies) != 2 || cfg.Server.TrustedProxies[1] != "127.0.0.1/32" {
		t.Fatalf("trusted_proxies 未生效: %v", cfg.Server.TrustedProxies)
	}
	if len(cfg.CORS.AllowedOrigins) != 1 || cfg.CORS.AllowedOrigins[0] != "https://ai.agent-mate.top" {
		t.Fatalf("allowed_origins 未生效: %v", cfg.CORS.AllowedOrigins)
	}
	if cfg.Worker.QueueConcurrency["agentmate.demo"] != 2 {
		t.Fatalf("queue_concurrency 未生效: %v", cfg.Worker.QueueConcurrency)
	}
	if len(cfg.Bootstrap.DefaultProviders) != 1 {
		t.Fatalf("default_providers 未生效")
	}
	p := cfg.Bootstrap.DefaultProviders[0]
	if p.Name != "deepseek" || p.BaseURL != "https://api.example.com" || p.APIKey != "fake_provider_key" {
		t.Fatalf("default_providers 字段解析不对（yaml tag 应同样用于 JSON）: %+v", p)
	}
	if len(p.Capabilities) != 2 || p.Capabilities[0] != "chat" {
		t.Fatalf("capabilities 未生效: %v", p.Capabilities)
	}
}

func TestProductionChecksApplyToEnvValues(t *testing.T) {
	clearAllEnv(t)
	// 仅把生产开关与一个短 jwt 密钥换成环境变量（开发夹具的密钥已是 32 字节
	// 以上，触发不了生产长度校验），文件其余保持开发值，应触发生产校验
	t.Setenv("AGENTMATE_DEPLOYMENT_PRODUCTION", "true")
	t.Setenv("AGENTMATE_JWT_SECRET_KEY", "unit-test-short-secret")
	_, err := Load(writeFile(t, devConfig))
	if err == nil {
		t.Fatal("环境变量来的 production=true 应触发生产校验")
	}
	msg := err.Error()
	for _, want := range []string{"jwt.secret_key", "database.sslmode", "server.base_url", "server.trusted_proxies"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("生产校验应指出 %s: %s", want, msg)
		}
	}

	// 全部生产要求都从环境变量给齐后应通过
	prod := envOnlyRequiredVars()
	prod["AGENTMATE_DEPLOYMENT_PRODUCTION"] = "true"
	prod["AGENTMATE_JWT_SECRET_KEY"] = "unit-test-jwt-secret-key-at-least-32-chars"
	prod["AGENTMATE_DATABASE_SSLMODE"] = "require"
	prod["AGENTMATE_SERVER_BASE_URL"] = "https://ai.example.com"
	prod["AGENTMATE_SERVER_TRUSTED_PROXIES_JSON"] = `["127.0.0.1/32"]`
	prod["AGENTMATE_SECURITY_ENCRYPT_KEY"] = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	setEnvMap(t, prod)
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yaml")); err != nil {
		t.Fatalf("环境变量给齐生产要求后应通过: %v", err)
	}
}

func TestEnvSecretsNeverLeak(t *testing.T) {
	clearAllEnv(t)
	t.Setenv("AGENTMATE_DATABASE_PASSWORD", "fake_env_db_password")
	t.Setenv("AGENTMATE_JWT_SECRET_KEY", "unit-test-jwt-secret")
	t.Setenv("AGENTMATE_SERVER_PORT", "not-an-int")
	_, err := Load(writeFile(t, devConfig))
	if err == nil {
		t.Fatal("类型错误应报错")
	}
	joined := err.Error()
	for _, secret := range []string{"fake_env_db_password", "unit-test-jwt-secret", "not-an-int"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("错误信息泄露了取值 %q: %s", secret, joined)
		}
	}

	// 校验失败路径同样不泄露：密码置空触发校验错误，错误信息不得含其余假密钥
	clearAllEnv(t)
	t.Setenv("AGENTMATE_JWT_SECRET_KEY", "unit-test-jwt-secret")
	t.Setenv("AGENTMATE_REDIS_KEY_PREFIX", "")
	_, err = Load(writeFile(t, devConfig))
	if err == nil {
		t.Fatal("key_prefix 覆盖为空应触发校验错误")
	}
	if strings.Contains(err.Error(), "unit-test-jwt-secret") {
		t.Fatalf("校验错误信息泄露了 jwt 密钥取值: %s", err.Error())
	}
}

func TestEnvEmptyStringCountsAsSet(t *testing.T) {
	// 空值环境变量视为显式设置：覆盖文件值为空串，再交给校验把关。
	// Windows 进程环境存不了空值变量，所以用注入 lookup 直测合并规则，
	// 不走真实进程环境（Linux 的 systemd EnvironmentFile 支持 KEY= 空值）。
	var cfg Config
	applied, err := applyEnv(&cfg, func(k string) (string, bool) {
		if k == "AGENTMATE_REDIS_KEY_PREFIX" {
			return "", true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("空值环境变量不应报错: %v", err)
	}
	if cfg.Redis.KeyPrefix != "" {
		t.Fatalf("空值应把字段覆盖为空串: %q", cfg.Redis.KeyPrefix)
	}
	if len(applied) != 1 || applied[0] != "redis.key_prefix" {
		t.Fatalf("来源记录不对: %v", applied)
	}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "redis.key_prefix") {
		t.Fatalf("覆盖为空后校验应点名 redis.key_prefix: %v", err)
	}
}

func TestUnknownEnvVarIgnored(t *testing.T) {
	clearAllEnv(t)
	// 拼错的环境变量名静默忽略：字段路径与既定命名不匹配的变量不属于任何字段。
	// 是否改成报错见任务报告里的风险提示。
	t.Setenv("AGENTMATE_SERVER_OOPS", "1")
	cfg, err := Load(writeFile(t, devConfig))
	if err != nil {
		t.Fatalf("未知环境变量不应致命: %v", err)
	}
	for _, f := range cfg.EnvSourcedFields() {
		if f == "server.oops" {
			t.Fatalf("未知环境变量不应计入来源: %v", cfg.EnvSourcedFields())
		}
	}
}

// TestTemplateDecodesIntoConfig 守卫 yaml 模板与 Config 结构体一一对应：
// 未知字段即报错，模板与代码不同步时测试立刻红。
func TestTemplateDecodesIntoConfig(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "config.example.yaml"))
	if err != nil {
		t.Fatalf("读配置模板失败: %v", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		t.Fatalf("模板必须能解码进 Config（KnownFields 严格模式）: %v", err)
	}
}

// TestTemplateEnvTableComplete 守卫模板对照表与结构体一一对应，防止新增字段漏文档。
func TestTemplateEnvTableComplete(t *testing.T) {
	yamlTemplate, err := os.ReadFile(filepath.Join("..", "..", "config", "config.example.yaml"))
	if err != nil {
		t.Fatalf("读配置模板失败: %v", err)
	}
	envTemplate, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "agentmate.env.example"))
	if err != nil {
		t.Fatalf("读环境变量文件模板失败: %v", err)
	}
	for _, name := range allEnvNames() {
		if !strings.Contains(string(yamlTemplate), name) {
			t.Errorf("config.example.yaml 缺环境变量 %s 的对照条目", name)
		}
		if !strings.Contains(string(envTemplate), name) {
			t.Errorf("deploy/agentmate.env.example 缺环境变量 %s 条目", name)
		}
	}
}

// TestTemplateVarsAllKnown 双向守卫的另一向：模板里出现的 AGENTMATE_ 变量
// 必须都能被结构体推导出来（KnownFields 只能查 yaml 字段，环境变量拼错
// 或改名后残留旧变量时，运行时静默忽略，靠这里抓）。
func TestTemplateVarsAllKnown(t *testing.T) {
	envTemplate, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "agentmate.env.example"))
	if err != nil {
		t.Fatalf("读环境变量文件模板失败: %v", err)
	}
	known := map[string]bool{}
	for _, name := range allEnvNames() {
		known[name] = true
	}
	for _, line := range strings.Split(string(envTemplate), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, _, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(key, EnvPrefix) {
			continue
		}
		if !known[key] {
			t.Errorf("模板里的环境变量 %s 不被 Config 结构体认识（拼错或字段已改名）", key)
		}
	}
}
