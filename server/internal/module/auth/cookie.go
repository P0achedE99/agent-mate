package auth

// 网页端刷新令牌的 HttpOnly Cookie：web 设备的刷新令牌不再进响应体（安卓
// 逐字节不变），由服务端经 Set-Cookie 下发与轮换。Cookie 限定在 auth 路径
// 前缀上（登录/刷新/登出三处都在这个前缀下），并对走 Cookie 的请求做 Origin
// 校验，堵住跨站携带 Cookie 发起的登录/刷新（CSRF 面收紧到同站）。

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

const (
	// refreshCookieName 与 refreshCookiePath 是契约承诺的 Cookie 名与路径。
	// Path 收窄到 auth 前缀：浏览器只在登录/刷新/登出三个请求上携带它，
	// 其余接口与静态资源都看不到。
	refreshCookieName = "am_refresh"
	refreshCookiePath = "/api/v1/auth"
)

// errOriginNotAllowed Origin 校验不通过（403）。号段 11100-11199 内下一个
// 空闲号（11101 曾是邀请码、11104 曾是旧停用码、11207-11210 为他人预留，
// 均不复用）。固定中文文案，不回显请求里的任何头。
var errOriginNotAllowed = errs.New(11115, http.StatusForbidden, "请求来源不被允许")

// cookieSettings 是 Cookie 与 Origin 校验需要的少量配置投影（New 时从
// config 算好，运行期只读）。不新增配置项：全部取自既有配置节。
type cookieSettings struct {
	secure  bool            // 生产模式加 Secure 属性
	maxAge  int             // 刷新令牌有效期秒数（Max-Age 属性）
	allowed map[string]bool // cors.allowed_origins 的规范 origin 集合
	base    string          // server.base_url 的规范 origin；未配置为空串
}

// newCookieSettings 从配置投影 Cookie 属性与 Origin 白名单；cfg 为 nil
// （部分测试装配）时给非生产默认值，保证行为可预期。
func newCookieSettings(cfg *config.Config) cookieSettings {
	cs := cookieSettings{secure: false, maxAge: int((30 * 24 * time.Hour).Seconds())}
	if cfg == nil {
		return cs
	}
	cs.secure = cfg.Deployment.Production
	if ttl := cfg.JWT.RefreshTokenTTL.D(); ttl > 0 {
		cs.maxAge = int(ttl.Seconds())
	}
	cs.allowed = map[string]bool{}
	for _, o := range cfg.CORS.AllowedOrigins {
		// 通配符不进白名单：带凭据的 Cookie 请求不能被 "*" 放行
		if o == "*" {
			continue
		}
		if c := parseOrigin(o); c != "" {
			cs.allowed[c] = true
		}
	}
	cs.base = parseOrigin(cfg.Server.BaseURL)
	return cs
}

// setRefreshCookie 下发刷新 Cookie（登录成功、web 设备刷新轮换后）。
func setRefreshCookie(c *gin.Context, token string, cs cookieSettings) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     refreshCookieName,
		Value:    token,
		Path:     refreshCookiePath,
		MaxAge:   cs.maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   cs.secure,
	})
}

// clearRefreshCookie 清除刷新 Cookie（登出、刷新确定性失败）。MaxAge 取
// 负值让 Go 输出 Max-Age=0；Path/SameSite/Secure 与设置时一致，属性不一致
// 的清除头会被浏览器当成另一枚 Cookie 而删不掉。
func clearRefreshCookie(c *gin.Context, cs cookieSettings) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     refreshCookieName,
		Value:    "",
		Path:     refreshCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   cs.secure,
	})
}

// hasRefreshCookie 判断请求是否携带刷新 Cookie（即来自 web 设备的会话）。
func hasRefreshCookie(c *gin.Context) bool {
	v, err := c.Cookie(refreshCookieName)
	return err == nil && v != ""
}

// originAllowed 对走 Cookie 的请求做 Origin 校验：
//   - 没有 Origin 头 → 放行（同源导航类请求、非浏览器客户端不发 Origin）；
//   - Origin 在 cors.allowed_origins 白名单里 → 放行；
//   - Origin 等于 server.base_url 的 origin（配置了的话）→ 放行；
//   - Origin 等于本请求的外部 origin（经可信代理取转发协议，否则按连接
//     是否 TLS 与 Host 头推算）→ 放行；
//   - 其余 → 拒绝（403/11115）。
//
// 比较用规范形式（小写、默认端口省略），浏览器与配置省略默认端口时不误判。
func originAllowed(cs cookieSettings, c *gin.Context) bool {
	raw := c.GetHeader("Origin")
	if raw == "" {
		return true
	}
	got := parseOrigin(raw)
	if got == "" {
		return false
	}
	if cs.allowed[got] {
		return true
	}
	if cs.base != "" && got == cs.base {
		return true
	}
	if ext := externalOrigin(c); ext != "" && got == ext {
		return true
	}
	return false
}

// externalOrigin 推算请求的外部 origin（浏览器地址栏视角的 scheme://host）。
// 可信代理的判定复用 gin 自己的口径：ClientIP 在对端属可信网段时会改用
// 转发头里的地址，与 TCP 对端不一致即说明请求经过了可信代理，外部协议以
// X-Forwarded-Proto 为准（网关模板保证设置）；直连时协议按连接是否 TLS
// 判定，主机名一律取 Host 头。
func externalOrigin(c *gin.Context) string {
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	if remote := c.RemoteIP(); remote != "" && c.ClientIP() != remote {
		if p := c.GetHeader("X-Forwarded-Proto"); p != "" {
			scheme = strings.TrimSpace(strings.Split(p, ",")[0])
		}
	}
	if c.Request.Host == "" {
		return ""
	}
	return canonicalOrigin(scheme, c.Request.Host)
}

// parseOrigin 解析一个 origin 形式的字符串并规范成可比较形式；
// 通配符、"null"、非法值与非 http(s) 协议一律返回空串（不进白名单）。
func parseOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return normalizeURLOrigin(u)
}

// canonicalOrigin 把 scheme+host（Host 头形态，可带端口）规范成可比较形式。
func canonicalOrigin(scheme, host string) string {
	u, err := url.Parse(scheme + "://" + host)
	if err != nil {
		return ""
	}
	return normalizeURLOrigin(u)
}

// normalizeURLOrigin 输出小写 scheme://host[:port]，默认端口省略：
// Origin 头与 Host 头/配置值在省略或显式携带默认端口时都能等价比较。
func normalizeURLOrigin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return ""
	}
	var defaultPort string
	switch scheme {
	case "https":
		defaultPort = "443"
	case "http":
		defaultPort = "80"
	default:
		return ""
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	if port == defaultPort {
		return scheme + "://" + hostname
	}
	return scheme + "://" + hostname + ":" + port
}
