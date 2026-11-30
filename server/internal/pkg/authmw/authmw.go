// Package authmw 提供 Bearer 访问令牌的 Gin 中间件。
// 只负责取令牌、调校验器、把身份放进 context 与统一 401；
// 令牌签名校验与设备吊销判断由 TokenVerifier 的实现（认证模块）承担，
// 本包不依赖任何存储，方便各模块复用与单测。
package authmw

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// identityGinKey 是身份在 gin.Context 里的键。
const identityGinKey = "auth.identity"

// Identity 是通过校验的调用方身份。UserID 与 DeviceID 都是字符串形式的 UUID；
// DeviceID 对应一次登录会话，认证模块用它判断设备是否已被吊销。
// Role 用于 RequireAdmin 的管理员判断；MustChangePassword 驱动强制改密
// 白名单（见 mustChangeWhitelist）。
type Identity struct {
	UserID             string
	DeviceID           string
	Role               string
	MustChangePassword bool
}

// mustChangeWhitelist 是强制改密期间放行的「方法 + 路径」白名单。
// 刷新接口本身是公开路由（不经过 Require），列在这里仅为完整表达契约的
// 四个例外；管理员接口不在例外之列（强制改密的登录页管不到后台）。
var mustChangeWhitelist = map[string]bool{
	http.MethodPost + " /api/v1/auth/token/refresh": true,
	http.MethodPost + " /api/v1/auth/logout":        true,
	http.MethodGet + " /api/v1/users/me":            true,
	http.MethodPut + " /api/v1/users/me/password":   true,
}

// ErrMustChangePassword 强制改密未完成（403，业务码 11109）。
// 定义在本包与 ErrAccountDisabled 同理：校验中间件直接返回它。
var ErrMustChangePassword = errs.New(11109, http.StatusForbidden, "请先设置新密码后再使用")

// ErrAdminRequired 非管理员访问管理员接口（403，业务码 11111）。
var ErrAdminRequired = errs.New(11111, http.StatusForbidden, "需要管理员权限")

// roleAdmin 是管理员角色取值（users.role 的检查约束）。
const roleAdmin = "admin"

// TokenVerifier 校验访问令牌。实现由认证模块提供，
// 因为"设备是否被吊销"要查它的设备表，本包不越权查库。
type TokenVerifier interface {
	VerifyAccess(ctx context.Context, token string) (Identity, error)
}

// Require 强制登录：从 Authorization: Bearer 取访问令牌并校验，
// 通过后把用户 ID 与设备 ID 放进 request context（ctxx）与 gin context；
// 缺令牌或校验失败时返回 401 统一错误响应并中止后续 handler。
// 账号被停用返回 403/11110；强制改密未完成时，仅白名单内的接口放行，
// 其余返回 403/11109（统一在这里拦截，不逐个 handler 修改）。
func Require(v TokenVerifier) gin.HandlerFunc {
	return func(c *gin.Context) {
		idy, ok := authenticate(c, v)
		if !ok {
			return // 响应已写，authenticate 已 Abort
		}
		if idy.MustChangePassword && !mustChangeWhitelist[c.Request.Method+" "+c.Request.URL.Path] {
			resp.Fail(c, ErrMustChangePassword)
			return
		}
		setIdentity(c, idy)
		c.Next()
	}
}

// RequireAdmin 在 Require 的基础上要求管理员角色：非管理员返回 403/11111。
// 做成独立中间件（与 Require 共用校验与强制改密逻辑），管理员路由
// 用它替换 Require 即可。
func RequireAdmin(v TokenVerifier) gin.HandlerFunc {
	return func(c *gin.Context) {
		idy, ok := authenticate(c, v)
		if !ok {
			return
		}
		if idy.MustChangePassword && !mustChangeWhitelist[c.Request.Method+" "+c.Request.URL.Path] {
			resp.Fail(c, ErrMustChangePassword)
			return
		}
		if idy.Role != roleAdmin {
			resp.Fail(c, ErrAdminRequired)
			return
		}
		setIdentity(c, idy)
		c.Next()
	}
}

// Optional 用于登录态可有可无的接口：无 Authorization 头或令牌无效时
// 都按匿名放行（不拒请求、不写 401），校验通过才注入身份。
func Optional(v TokenVerifier) gin.HandlerFunc {
	return func(c *gin.Context) {
		if token, has := bearerToken(c.GetHeader("Authorization")); has {
			if idy, err := v.VerifyAccess(c.Request.Context(), token); err == nil {
				setIdentity(c, idy)
			}
		}
		c.Next()
	}
}

// IdentityOf 从 gin context 取中间件注入的身份；匿名请求返回 false。
func IdentityOf(c *gin.Context) (Identity, bool) {
	idy, ok := c.Get(identityGinKey)
	if !ok {
		return Identity{}, false
	}
	ident, ok := idy.(Identity)
	return ident, ok
}

// IsAdminOf 判断当前请求身份是否管理员（匿名恒为 false）。供登录态接口
// 做「管理员豁免」类判断（如系统设置关闭用户自配渠道时管理员不受影响），
// 管理员接口本身的准入仍走 RequireAdmin。
func IsAdminOf(c *gin.Context) bool {
	idy, ok := IdentityOf(c)
	return ok && idy.Role == roleAdmin
}

// authenticate 取出并校验 Bearer 令牌。失败时已写好 401 响应，返回 false。
func authenticate(c *gin.Context, v TokenVerifier) (Identity, bool) {
	token, ok := bearerToken(c.GetHeader("Authorization"))
	if !ok {
		resp.AbortErr(c, errs.ErrUnauthorized)
		return Identity{}, false
	}
	idy, err := v.VerifyAccess(c.Request.Context(), token)
	if err != nil {
		// 校验器返回的业务错误按其自带的状态码与业务码透传（如停用账号的
		// 403/11110）；未知错误归一为通用未登录，避免内部细节外泄
		be := errs.From(err)
		if be.Code == errs.CodeInternal {
			be = errs.ErrUnauthorized.WithDetail(err.Error())
		}
		resp.AbortErr(c, be)
		return Identity{}, false
	}
	return idy, true
}

// setIdentity 把身份同时放进 request context（service 层用 ctxx 读）
// 与 gin context（handler 层用 IdentityOf 读）。
func setIdentity(c *gin.Context, idy Identity) {
	c.Set(identityGinKey, idy)
	ctx := ctxx.WithUserID(c.Request.Context(), idy.UserID)
	ctx = ctxx.WithDeviceID(ctx, idy.DeviceID)
	c.Request = c.Request.WithContext(ctx)
}

// bearerToken 解析 "Bearer <令牌>" 形式的 Authorization 头，方案名大小写不敏感。
func bearerToken(header string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(header), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	token := strings.TrimSpace(parts[1])
	if token == "" {
		return "", false
	}
	return token, true
}
