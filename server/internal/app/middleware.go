package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// recoveryMiddleware 把 panic 转成统一错误响应，细节只进日志。
func recoveryMiddleware(logger zerolog.Logger) gin.HandlerFunc {
	return gin.CustomRecovery(func(c *gin.Context, recovered any) {
		logger.Error().
			Str("request_id", c.GetString("request_id")).
			Str("path", accessLogPath(c)).
			Str("panic", fmt.Sprint(recovered)).
			Str("stack", string(debug.Stack())).
			Msg("发生 panic，已恢复")
		resp.Fail(c, errs.ErrInternal.WithDetail(fmt.Sprint(recovered)))
	})
}

// corsMiddleware 按配置放开跨域。未配置来源时不放行任何跨域请求。
func corsMiddleware(cfg *config.Config) gin.HandlerFunc {
	allowed := map[string]bool{}
	for _, o := range cfg.CORS.AllowedOrigins {
		allowed[o] = true
	}
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" && (allowed[origin] || containsWildcard(cfg.CORS.AllowedOrigins)) {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
			if cfg.CORS.AllowCredentials {
				c.Header("Access-Control-Allow-Credentials", "true")
			}
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Request-Id")
			c.Header("Access-Control-Max-Age", "600")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// containsWildcard 判断配置里是否有能覆盖 origin 的 * 条目。
func containsWildcard(origins []string) bool {
	for _, o := range origins {
		if o == "*" {
			return true
		}
	}
	return false
}

// ---- 请求体大小上限 ----

// maxJSONBodyBytes 是 JSON 请求体的大小上限。
// 登录与刷新接口未登录可达，必须有上限兜底防滥用。
const maxJSONBodyBytes = 1 << 20 // 1 MB

// multipartExemptRoutes 是契约里 requestBody 为 multipart/form-data 的路由
// （对 server/api/openapi.yaml 全文检索 multipart/form-data，只有这两条），
// 键是「方法 + 空格 + 路由模板」。这些路由跳过 1 MB 上限，体积由各自
// handler 的文件大小校验兜底（文件模块按 purpose 限制类型与大小，语音
// 转写限 8 MiB）。豁免必须按路由判断而不是按 Content-Type：Content-Type
// 是客户端自报的——Gin 的 ShouldBindJSON 不看它，json.Decoder 会先把整个
// JSON 值缓冲进内存；按头部豁免时，未登录者给 /auth/login 发 multipart
// 头加数百 MB 的 JSON 串就能绕过上限打内存。未命中路由（FullPath 为空）
// 一律不豁免。
var multipartExemptRoutes = map[string]struct{}{
	http.MethodPost + " /api/v1/files":                {},
	http.MethodPost + " /api/v1/voice/transcriptions": {},
}

// errRequestBodyTooLarge 请求体超过上限（413）。业务码 10008 落在通用段
// 10000-10007 之后的空位。
var errRequestBodyTooLarge = errs.New(10008, http.StatusRequestEntityTooLarge,
	"请求体过大（超过 1 MB），无法处理")

// bodyLimitMiddleware 限制请求体大小：Content-Length 超限直接 413；
// 长度未声明（分块传输）时用 MaxBytesReader 兜底，读超限时处理器拿到
// 读取错误并按业务错误返回。契约的 multipart 上传路由整体跳过（它们
// 不能先套 1 MB 再由 handler 套大上限——嵌套后仍受外层限制）。
func bodyLimitMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body == nil || c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead {
			c.Next()
			return
		}
		// gin 先按请求命中路由组装处理器链再执行中间件，FullPath 在这里
		// 已是路由模板；未命中路由（404）时为空串，按不豁免处理
		if _, exempt := multipartExemptRoutes[c.Request.Method+" "+c.FullPath()]; exempt {
			c.Next()
			return
		}
		if c.Request.ContentLength > maxJSONBodyBytes {
			resp.Fail(c, errRequestBodyTooLarge)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxJSONBodyBytes+1)
		c.Next()
	}
}

// ---- 全局限流 ----

// 全局限流的令牌桶默认参数（按 IP）：配置未设置（security 节两个端口字段
// 为 0）时生效。桶容量是突发上限，回填速率是稳态吞吐；默认值取共用出口
// IP（公司网络、移动网络 NAT）下不误伤的水平。
const (
	defaultGlobalRateCapacity  = 240 // 桶容量（突发上限）
	defaultGlobalRatePerSecond = 8   // 每秒回填的令牌数
	globalRateKeyTTL           = 90 * time.Second
	globalRateDenyStatus       = http.StatusTooManyRequests
)

// effectiveGlobalRate 换算生效的令牌桶参数：未配置（<=0，配置文件缺字段或
// 显式写 0）时用默认值，已在 config.Validate 限定非负与上限。
func effectiveGlobalRate(cfg *config.Config) (capacity, perSecond int) {
	capacity = cfg.Security.GlobalRateCapacity
	if capacity <= 0 {
		capacity = defaultGlobalRateCapacity
	}
	perSecond = cfg.Security.GlobalRatePerSecond
	if perSecond <= 0 {
		perSecond = defaultGlobalRatePerSecond
	}
	return capacity, perSecond
}

// errGlobalRateLimited 全局限流命中（429，通用段空位业务码 10009）。
var errGlobalRateLimited = errs.New(10009, globalRateDenyStatus,
	"请求太频繁了，请稍后再试")

// globalRateScript 是 Redis 令牌桶：以 Redis TIME 为时钟（多实例一致），
// 原子完成「按流逝时间回填令牌 → 判断并扣减 → 写回状态与过期」。
var globalRateScript = redis.NewScript(`
local key = KEYS[1]
local capacity = tonumber(ARGV[1])
local per_sec = tonumber(ARGV[2])
local t = redis.call('TIME')
local now = tonumber(t[1]) + tonumber(t[2]) / 1000000
local tokens = tonumber(redis.call('HGET', key, 'tokens'))
local ts = tonumber(redis.call('HGET', key, 'ts'))
if tokens == nil then
  tokens = capacity
  ts = now
end
tokens = math.min(capacity, tokens + (now - ts) * per_sec)
local allowed = 0
if tokens >= 1 then
  tokens = tokens - 1
  allowed = 1
end
redis.call('HSET', key, 'tokens', tokens, 'ts', now)
redis.call('PEXPIRE', key, tonumber(ARGV[3]))
return allowed
`)

// rateLimiterMiddleware 是网关级的全局限流：令牌桶，Redis 实现，按「IP」
// 分桶（全局中间件位置早于各模块的鉴权，拿不到用户身份；若要按用户分桶，
// 需把限流下沉到鉴权之后，见审查报告）。桶参数来自 security 配置节。
// Redis 故障时放行并限频告警：网关限流是防滥用措施，不能因 Redis 抖动而
// 拒绝正常请求。
func rateLimiterMiddleware(cfg *config.Config, logger zerolog.Logger, rdb *redisx.Client) gin.HandlerFunc {
	capacity, perSecond := effectiveGlobalRate(cfg)
	var (
		mu         sync.Mutex
		lastWarnAt time.Time // 降级告警限频：故障期间每分钟最多一条
	)
	return func(c *gin.Context) {
		if rdb == nil {
			c.Next()
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), time.Second)
		defer cancel()
		allowed, err := globalRateScript.Run(ctx, rdb.Raw(),
			[]string{rdb.Key("gwrl:" + clientKey(c))},
			capacity, perSecond,
			globalRateKeyTTL.Milliseconds()).Int()
		if err != nil {
			mu.Lock()
			if time.Since(lastWarnAt) >= time.Minute {
				lastWarnAt = time.Now()
				logger.Warn().Err(err).Msg("全局限流器故障，本次放行（降级运行）")
			}
			mu.Unlock()
			c.Next()
			return
		}
		if allowed != 1 {
			resp.Fail(c, errGlobalRateLimited)
			return
		}
		c.Next()
	}
}

// clientKey 取全局限流的桶标识：客户端 IP（经 gin 的可信代理解析），
// IPv6 原样作为键的一部分。
func clientKey(c *gin.Context) string {
	ip := c.ClientIP()
	if ip == "" {
		ip = "unknown"
	}
	if isIPv6Literal(ip) {
		return "ip6:" + ip
	}
	return "ip:" + ip
}

// isIPv6Literal 判断是否 IPv6 字面量（含冒号即视为 IPv6，键里加前缀区分）。
func isIPv6Literal(ip string) bool {
	return net.ParseIP(ip) != nil && strings.Contains(ip, ":")
}

// ---- 请求 ID ----

// requestIDPattern 合法请求 ID：字母、数字、连字符，最长 64。
var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// requestIDMiddleware 为每个请求确定请求 ID：客户端带来的 X-Request-Id
// 只允许字母、数字与连字符且不超过 64 字符（防止反射进日志与响应头的
// 注入与超长垃圾）；不合法或缺失时换新生成的 UUID v7。
func requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		rid := c.GetHeader("X-Request-Id")
		if !requestIDPattern.MatchString(rid) {
			rid = idgen.NewID()
		}
		c.Header("X-Request-Id", rid)
		c.Set("request_id", rid)
		c.Request = c.Request.WithContext(ctxx.WithRequestID(c.Request.Context(), rid))
		c.Next()
	}
}
