// Package config 负责配置加载与校验。
// 配置来源：环境变量优先（AGENTMATE_ 前缀，逐字段合并），当前工作目录下的
// config/config.yaml 兜底；文件不存在时允许仅凭环境变量启动。
package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// 模板里的占位值，生产模式校验要求必须改掉。
const (
	TemplateJWTSecretKey  = "CHANGE_ME_jwt_secret_key_at_least_32_chars"
	TemplateEncryptKey    = "CHANGE_ME_base64_encoded_32_byte_encrypt_master_key"
	TemplateAdminPassword = "CHANGE_ME_admin_password"
)

// Duration 是 yaml 里 "2h"、"30m" 形式的时间段。
type Duration time.Duration

// UnmarshalYAML 实现 yaml.v3 的自定义解析。报错只给固定话术不回显原值：
// 解析失败的信息会一路透传给运维终端，时间段字段附近可能混着敏感配置。
func (d *Duration) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return errors.New("时间段字段格式不合法，应为带单位的字符串")
	}
	v, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return errors.New("时间段格式不合法，应为 30m / 2h 这样的形式")
	}
	*d = Duration(v)
	return nil
}

// yamlErrText 把 yaml 错误压成「行号 + 固定话术」：不回显出错的原始值。
// yaml.v3 的错误文本形如 "yaml: line 3: ..." 或多行 TypeError，行号从
// 文本里提取；取不到行号就只给固定话术。
func yamlErrText(err error) string {
	line := -1
	for _, seg := range strings.Fields(err.Error()) {
		seg = strings.TrimPrefix(seg, "line")
		seg = strings.TrimSuffix(seg, ":")
		if n, e := strconv.Atoi(seg); e == nil && n > 0 {
			line = n
			break
		}
	}
	if line > 0 {
		return fmt.Sprintf("第 %d 行附近的字段名或取值格式不合法", line)
	}
	return "存在字段名或取值格式不合法的行"
}

// MarshalYAML 反向输出，便于调试打印。
func (d Duration) MarshalYAML() (any, error) {
	return time.Duration(d).String(), nil
}

// D 便于读取时转回 time.Duration。
func (d Duration) D() time.Duration { return time.Duration(d) }

type (
	ServerConfig struct {
		Host           string   `yaml:"host"`
		Port           int      `yaml:"port"`
		BaseURL        string   `yaml:"base_url"`
		TrustedProxies []string `yaml:"trusted_proxies"`
	}

	DeploymentConfig struct {
		Production bool `yaml:"production"`
	}

	JWTConfig struct {
		SecretKey       string   `yaml:"secret_key"`
		AccessTokenTTL  Duration `yaml:"access_token_ttl"`
		RefreshTokenTTL Duration `yaml:"refresh_token_ttl"`
	}

	SecurityConfig struct {
		EncryptKey string `yaml:"encrypt_key"`
		// 网关全局限流（令牌桶，按 IP）的桶容量与每秒回填数。
		// 0 表示用内置默认值（见 app/middleware.go），负数与超上限按非法配置报错。
		GlobalRateCapacity  int `yaml:"global_rate_capacity"`
		GlobalRatePerSecond int `yaml:"global_rate_per_second"`
	}

	CORSConfig struct {
		AllowedOrigins   []string `yaml:"allowed_origins"`
		AllowCredentials bool     `yaml:"allow_credentials"`
	}

	DatabaseConfig struct {
		Host            string   `yaml:"host"`
		Port            int      `yaml:"port"`
		User            string   `yaml:"user"`
		Password        string   `yaml:"password"`
		Name            string   `yaml:"name"`
		SSLMode         string   `yaml:"sslmode"`
		MaxOpenConns    int      `yaml:"max_open_conns"`
		MaxIdleConns    int      `yaml:"max_idle_conns"`
		ConnMaxLifetime Duration `yaml:"conn_max_lifetime"`
	}

	RedisConfig struct {
		Host      string `yaml:"host"`
		Port      int    `yaml:"port"`
		Password  string `yaml:"password"`
		DB        int    `yaml:"db"`
		KeyPrefix string `yaml:"key_prefix"`
		PoolSize  int    `yaml:"pool_size"`
	}

	RabbitMQConfig struct {
		Host     string `yaml:"host"`
		Port     int    `yaml:"port"`
		User     string `yaml:"user"`
		Password string `yaml:"password"`
		VHost    string `yaml:"vhost"`
	}

	OSSConfig struct {
		Endpoint         string `yaml:"endpoint"`
		AccessKey        string `yaml:"access_key"`
		SecretKey        string `yaml:"secret_key"`
		Bucket           string `yaml:"bucket"`
		ExternalEndpoint string `yaml:"external_endpoint"`
		UseSSL           bool   `yaml:"use_ssl"`
	}

	WorkerConfig struct {
		QueueConcurrency map[string]int `yaml:"queue_concurrency"`
	}

	AgentConfig struct {
		MaxToolRounds       int `yaml:"max_tool_rounds"`
		SubagentConcurrency int `yaml:"subagent_concurrency"`
		SubagentMaxRounds   int `yaml:"subagent_max_rounds"`
	}

	LogConfig struct {
		Level  string `yaml:"level"`
		Format string `yaml:"format"`
	}

	// ProviderTemplate 是 bootstrap.default_providers 的项：预置渠道模板。
	ProviderTemplate struct {
		Name         string   `yaml:"name"`
		Type         string   `yaml:"type"`
		Capabilities []string `yaml:"capabilities"`
		BaseURL      string   `yaml:"base_url"`
		APIKey       string   `yaml:"api_key"`
		Models       []string `yaml:"models"`
		// SpeechVoice 是渠道级默认音色（可选）：仅在该渠道具备语音合成（tts）
		// 能力时有意义，合成请求未指定音色时用它；空串表示未配置。
		SpeechVoice string `yaml:"speech_voice"`
	}

	BootstrapConfig struct {
		AdminEmail       string             `yaml:"admin_email"`
		AdminPassword    string             `yaml:"admin_password"`
		DefaultProviders []ProviderTemplate `yaml:"default_providers"`
	}
)

// Config 与 config/config.yaml 的节一一对应。
type Config struct {
	Server     ServerConfig     `yaml:"server"`
	Deployment DeploymentConfig `yaml:"deployment"`
	JWT        JWTConfig        `yaml:"jwt"`
	Security   SecurityConfig   `yaml:"security"`
	CORS       CORSConfig       `yaml:"cors"`
	Database   DatabaseConfig   `yaml:"database"`
	Redis      RedisConfig      `yaml:"redis"`
	RabbitMQ   RabbitMQConfig   `yaml:"rabbitmq"`
	OSS        OSSConfig        `yaml:"oss"`
	Worker     WorkerConfig     `yaml:"worker"`
	Agent      AgentConfig      `yaml:"agent"`
	Log        LogConfig        `yaml:"log"`
	Bootstrap  BootstrapConfig  `yaml:"bootstrap"`

	// 配置来源记录：只存字段路径与项数，绝存取值；yaml 与环境变量都不映射它们
	envFields []string
	fileItems int
}

// Load 按环境变量优先、配置文件兜底的规则加载并校验配置。
// 文件不存在时按零值配置起步、允许仅凭环境变量启动，缺必填项则报错并列出字段名；
// 文件存在但解析失败要报错，不会悄悄忽略；读文件的其他错误（如权限）仍视为致命。
func Load(path string) (*Config, error) {
	var cfg Config
	fileItems := 0
	fileFound := false
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		fileFound = true
		// 空文件（或只有注释）给一句明确的话，而不是含糊的解析错误
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil, fmt.Errorf("配置文件 %s 是空的：请填写配置，或改用环境变量补全必填项", path)
		}
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true) // 未知字段视为错误，及早暴露模板与代码不同步
		if err := dec.Decode(&cfg); err != nil {
			// yaml 的原始报错会回显出错位置的值（数字、布尔、时间段都可能
			// 被带着走，其中可能混着不该外泄的内容），这里只报行号与固定话术
			return nil, fmt.Errorf("配置文件解析失败：%s", yamlErrText(err))
		}
		fileItems = countFileItems(raw)
	case os.IsNotExist(err):
		// 文件缺失不算致命：与 Nucleus 部署方式对齐，允许纯环境变量运行
	default:
		return nil, fmt.Errorf("配置文件读取失败: %w（路径 %s）", err, path)
	}
	applied, err := applyEnv(&cfg, os.LookupEnv)
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		if !fileFound {
			return nil, fmt.Errorf("配置文件不存在（%s），环境变量也未补全全部必填项:\n%w", path, err)
		}
		return nil, err
	}
	cfg.envFields = applied
	cfg.fileItems = fileItems
	return &cfg, nil
}

// countFileItems 统计配置文件里显式写了多少个叶子字段：标量按 1 计，
// 序列与映射按元素展开（空集合计 0），供配置来源摘要使用。
func countFileItems(raw []byte) int {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil || len(root.Content) == 0 {
		return 0
	}
	return countNodeLeaves(root.Content[0])
}

// countNodeLeaves 递归统计 yaml 节点里的叶子标量个数。
func countNodeLeaves(n *yaml.Node) int {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return 0
		}
		return countNodeLeaves(n.Content[0])
	case yaml.MappingNode:
		total := 0
		for i := 1; i < len(n.Content); i += 2 { // Content 交替存放 key 与 value，只数 value
			total += countNodeLeaves(n.Content[i])
		}
		return total
	case yaml.SequenceNode:
		total := 0
		for _, item := range n.Content {
			total += countNodeLeaves(item)
		}
		return total
	case yaml.ScalarNode:
		return 1
	}
	return 0
}

// SourceSummary 返回一行配置来源摘要，只含两个来源的项数，绝不含任何取值。
// 环境变量项数 = 实际生效的环境变量个数；配置文件项数 = 文件里显式写出的叶子字段数
// （被环境变量覆盖的字段仍计入文件项数，覆盖关系见 EnvSourcedFields）。
func (c *Config) SourceSummary() string {
	return fmt.Sprintf("配置来源：环境变量 %d 项、配置文件 %d 项", len(c.envFields), c.fileItems)
}

// EnvSourcedFields 返回取自环境变量的字段路径列表（yaml 风格小写，只含字段名）。
func (c *Config) EnvSourcedFields() []string {
	out := make([]string, len(c.envFields))
	copy(out, c.envFields)
	return out
}

// Validate 校验配置。收集全部问题一次性报告，错误信息只含字段名与原因，绝不含密码密钥值。
func (c *Config) Validate() error {
	var problems []string
	addf := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	// ── server ──
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		addf("server.port 必须在 1-65535 之间")
	}
	if c.Server.BaseURL == "" {
		addf("server.base_url 不能为空")
	} else if u, err := url.Parse(c.Server.BaseURL); err != nil || u.Scheme == "" || u.Host == "" {
		addf("server.base_url 不是合法 URL")
	}
	for i, p := range c.Server.TrustedProxies {
		if !validIPOrCIDR(p) {
			addf("server.trusted_proxies[%d]（%s）不是合法 IP 或 CIDR 网段", i, p)
		}
	}

	// ── jwt ──
	// HS256 密钥过短会被离线暴力穷举，任何模式下都要求至少 32 字节：
	// 开发环境的短密钥此前只在这里拦非空，--check-config 能过、到启动
	// 构造 jwtx.Manager 时才 panic——校验必须进 Validate() 且点名字段
	if c.JWT.SecretKey == "" {
		addf("jwt.secret_key 不能为空")
	} else if len(c.JWT.SecretKey) < 32 {
		addf("jwt.secret_key 长度不足 32 字节，请换成足够长的强随机密钥")
	}
	if c.JWT.AccessTokenTTL.D() <= 0 {
		addf("jwt.access_token_ttl 必须大于 0")
	}
	if c.JWT.RefreshTokenTTL.D() <= 0 {
		addf("jwt.refresh_token_ttl 必须大于 0")
	}

	// ── security（网关全局限流）──
	// 0 表示未设置（用中间件的内置默认值），允许；负数与超出合理上限视为笔误
	if c.Security.GlobalRateCapacity < 0 || c.Security.GlobalRateCapacity > 1_000_000 {
		addf("security.global_rate_capacity 必须在 0-1000000 之间（0 表示用默认值）")
	}
	if c.Security.GlobalRatePerSecond < 0 || c.Security.GlobalRatePerSecond > 100_000 {
		addf("security.global_rate_per_second 必须在 0-100000 之间（0 表示用默认值）")
	}

	// ── database ──
	if c.Database.Host == "" {
		addf("database.host 不能为空")
	}
	if c.Database.Port < 1 || c.Database.Port > 65535 {
		addf("database.port 必须在 1-65535 之间")
	}
	if c.Database.User == "" {
		addf("database.user 不能为空")
	}
	if c.Database.Password == "" {
		addf("database.password 不能为空")
	}
	if c.Database.Name == "" {
		addf("database.name 不能为空")
	}
	if !validSSLMode(c.Database.SSLMode) {
		addf("database.sslmode（%s）不合法，可选 disable/allow/prefer/require/verify-ca/verify-full", c.Database.SSLMode)
	}

	// ── redis ──
	if c.Redis.Host == "" {
		addf("redis.host 不能为空")
	}
	if c.Redis.Port < 1 || c.Redis.Port > 65535 {
		addf("redis.port 必须在 1-65535 之间")
	}
	if c.Redis.DB < 0 || c.Redis.DB > 15 {
		addf("redis.db 必须在 0-15 之间")
	}
	if c.Redis.KeyPrefix == "" {
		addf("redis.key_prefix 不能为空")
	}

	// ── rabbitmq ──
	if c.RabbitMQ.Host == "" {
		addf("rabbitmq.host 不能为空")
	}
	if c.RabbitMQ.Port < 1 || c.RabbitMQ.Port > 65535 {
		addf("rabbitmq.port 必须在 1-65535 之间")
	}
	if c.RabbitMQ.User == "" {
		addf("rabbitmq.user 不能为空")
	}
	if c.RabbitMQ.Password == "" {
		addf("rabbitmq.password 不能为空")
	}
	if c.RabbitMQ.VHost == "" {
		addf("rabbitmq.vhost 不能为空")
	}

	// ── oss ──
	if c.OSS.Endpoint == "" {
		addf("oss.endpoint 不能为空")
	}
	if c.OSS.AccessKey == "" {
		addf("oss.access_key 不能为空")
	}
	if c.OSS.SecretKey == "" {
		addf("oss.secret_key 不能为空")
	}
	if c.OSS.Bucket == "" {
		addf("oss.bucket 不能为空")
	}

	// ── worker ──
	for queue, n := range c.Worker.QueueConcurrency {
		if n < 1 {
			addf("worker.queue_concurrency.%s 的并发数必须不小于 1", queue)
		}
	}

	// ── agent ──
	if c.Agent.MaxToolRounds < 1 {
		addf("agent.max_tool_rounds 必须不小于 1")
	}
	if c.Agent.SubagentConcurrency < 1 {
		addf("agent.subagent_concurrency 必须不小于 1")
	}
	if c.Agent.SubagentMaxRounds < 1 {
		addf("agent.subagent_max_rounds 必须不小于 1")
	}

	// ── log ──
	switch strings.ToLower(c.Log.Level) {
	case "trace", "debug", "info", "warn", "warning", "error":
	default:
		addf("log.level（%s）不合法，可选 trace/debug/info/warn/error", c.Log.Level)
	}
	switch strings.ToLower(c.Log.Format) {
	case "json", "text", "console", "":
	default:
		addf("log.format（%s）不合法，可选 json/text", c.Log.Format)
	}

	// ── cors ──
	// 通配来源 + 允许凭据是危险组合：浏览器禁止「Access-Control-Allow-Origin:
	// *（或回显任意 Origin）+ Allow-Credentials: true」的凭据跨域，而服务端
	// 回显任意 Origin 再发凭据头，等于向任意站点放行可带 cookie 的跨域读写。
	// 直接判为配置错误，不允许带病启动。
	if corsHasWildcard(c.CORS.AllowedOrigins) && c.CORS.AllowCredentials {
		addf("cors.allowed_origins 含 * 时不能开启 cors.allow_credentials（通配来源 + 凭据等于向任意站点放行带凭据跨域）")
	}
	for i, o := range c.CORS.AllowedOrigins {
		if o == "*" {
			continue
		}
		if u, err := url.Parse(o); err != nil || u.Scheme == "" || u.Host == "" {
			addf("cors.allowed_origins[%d]（%s）不是合法来源，应为 * 或 http(s)://host", i, o)
		}
	}

	// ── bootstrap ──
	if c.Bootstrap.AdminEmail == "" {
		addf("bootstrap.admin_email 不能为空")
	} else if !strings.Contains(c.Bootstrap.AdminEmail, "@") {
		addf("bootstrap.admin_email 不是合法邮箱")
	}
	if c.Bootstrap.AdminPassword == "" {
		addf("bootstrap.admin_password 不能为空")
	}
	for i, p := range c.Bootstrap.DefaultProviders {
		if p.Name == "" {
			addf("bootstrap.default_providers[%d].name 不能为空", i)
		}
		if p.Type == "" {
			addf("bootstrap.default_providers[%d].type 不能为空", i)
		}
		if p.BaseURL == "" {
			addf("bootstrap.default_providers[%d].base_url 不能为空", i)
		}
		switch p.SpeechVoice {
		case "", "stella", "tide":
		default:
			addf("bootstrap.default_providers[%d].speech_voice 只允许 stella 或 tide", i)
		}
	}

	// ── 生产模式额外校验（规划书 2.4）──
	if c.Deployment.Production {
		if len(c.JWT.SecretKey) < 32 {
			addf("生产模式下 jwt.secret_key 长度必须不少于 32 字符")
		}
		// 模板占位值恰好超过 32 字符，单看长度拦不住，要单独点名
		if c.JWT.SecretKey == TemplateJWTSecretKey {
			addf("生产模式下 jwt.secret_key 不能仍是模板占位值")
		}
		if c.Security.EncryptKey == TemplateEncryptKey {
			addf("生产模式下 security.encrypt_key 不能仍是模板占位值")
		} else if _, err := decodeBase64Key(c.Security.EncryptKey); err != nil {
			addf("生产模式下 security.encrypt_key 不是合法的 32 字节 base64: %v", err)
		}
		if c.Bootstrap.AdminPassword == TemplateAdminPassword {
			addf("生产模式下 bootstrap.admin_password 不能仍是模板占位值")
		}
		// 只拒绝 disable，allow/prefer/require/verify-ca/verify-full 都放行。
		// 为什么不强制 ≥ require：仓库自带的两套生产部署（deploy/compose 与
		// deploy/agentmate.env.example）的数据库与应用同在受信内网、Postgres
		// 没有任何 TLS 配置，取值是 prefer（先试 TLS 再回退明文）——强制
		// require 会让官方部署照着文档配出来起不来。跨主机部署应自行把
		// 数据库放到 TLS 之后并选 require 及以上（部署文档另有说明）。
		if c.Database.SSLMode == "disable" {
			addf("生产模式下 database.sslmode 不能是 disable")
		}
		if !strings.HasPrefix(c.Server.BaseURL, "https://") {
			addf("生产模式下 server.base_url 必须是 https")
		}
		if len(c.Server.TrustedProxies) == 0 {
			addf("生产模式下 server.trusted_proxies 不能为空")
		}
		// /0 全网段等于信任任何来源的 X-Forwarded-For：客户端可伪造头冒充
		// 任意 IP，按 IP 的全局限流、分享读取限流都会被绕过
		for i, p := range c.Server.TrustedProxies {
			if isZeroNetwork(p) {
				addf("生产模式下 server.trusted_proxies[%d]（%s）不能是 /0 全网段（等于信任任何来源，X-Forwarded-For 可伪造）", i, p)
			}
		}
	}

	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("配置校验失败，共 %d 处不合法:\n  - %s", len(problems), strings.Join(problems, "\n  - "))
}

// validIPOrCIDR 判断字符串是否为合法 IP 或 CIDR。
func validIPOrCIDR(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	_, _, err := net.ParseCIDR(s)
	return err == nil
}

// corsHasWildcard 判断 CORS 允许来源里是否有能覆盖任意 origin 的 * 条目。
func corsHasWildcard(origins []string) bool {
	for _, o := range origins {
		if o == "*" {
			return true
		}
	}
	return false
}

// isZeroNetwork 判断 CIDR 是否 /0 全网段（0.0.0.0/0、::/0 等掩码为 0 的网段）。
// 非法写法不算 /0（合法性由 validIPOrCIDR 单独报）。
func isZeroNetwork(s string) bool {
	_, ipnet, err := net.ParseCIDR(s)
	if err != nil {
		return false
	}
	ones, _ := ipnet.Mask.Size()
	// IPv4 映射写法（::ffff:a.b.c.d/n）的掩码按 16 字节计，其中前 96 位是
	// 映射前缀：::ffff:0:0/96 的掩码是 96、直接数不为 0，但 Go 的
	// IPNet.Contains 会把 IPv4 地址映成 4-in-6 再按前 96 位比较——等于
	// 信任全部 IPv4。归约到 IPv4 前缀长度后再判断。
	if len(ipnet.IP) == 16 && ipnet.IP.To4() != nil {
		ones -= 96
	}
	return ones <= 0
}

// validSSLMode 判断 sslmode 是否在 PostgreSQL 支持的取值内。
func validSSLMode(s string) bool {
	switch s {
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
		return true
	}
	return false
}

// decodeBase64Key 解码并校验 32 字节的 base64 密钥。
func decodeBase64Key(s string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, errors.New("不是合法 base64")
	}
	if len(key) != 32 {
		return nil, errors.New("解码后不是 32 字节")
	}
	return key, nil
}

// DSN 返回 PostgreSQL 连接串（供 infra 使用）。密码只在此处拼入，不落日志。
// 值统一走 libpq 的单引号写法：host/user/password 等含空格或特殊字符时，
// 不加引号会被截断，甚至把值里拼进来的字符当成额外的连接参数。
func (d DatabaseConfig) DSN() string {
	return fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		dsnQuote(d.Host), d.Port, dsnQuote(d.User), dsnQuote(d.Password),
		dsnQuote(d.Name), dsnQuote(d.SSLMode))
}

// dsnQuote 按 libpq 键值对规则给值加单引号并转义值内的反斜杠与单引号。
func dsnQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return `'` + s + `'`
}

// Addr 返回 server 监听地址。
func (c *Config) ServerAddr() string {
	return fmt.Sprintf("%s:%d", c.Server.Host, c.Server.Port)
}
