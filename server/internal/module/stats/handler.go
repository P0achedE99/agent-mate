package stats

import (
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// Handler 是用量统计的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "stats").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/usage/summary", h.summary)
	g.GET("/usage/profile", h.profile)
	return nil
}

// userIDOf 取登录身份的用户 ID；中间件保证存在，取不到按未登录处理。
func userIDOf(c *gin.Context) (string, bool) {
	idy, ok := authmw.IdentityOf(c)
	if !ok || idy.UserID == "" {
		resp.AbortErr(c, errs.ErrUnauthorized)
		return "", false
	}
	return idy.UserID, true
}

// summary GET /usage/summary?start_date=&end_date=
// 用户 ID 只取令牌身份，请求参数里没有用户维度，越权无从谈起。
func (h *Handler) summary(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	data, err := h.svc.Summary(c.Request.Context(), userID,
		c.Query("start_date"), c.Query("end_date"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, data)
}

// profile GET /usage/profile?days=7|30|90（缺省 30）
// 同 summary：用户 ID 只取令牌身份。
func (h *Handler) profile(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	data, err := h.svc.Profile(c.Request.Context(), userID, c.Query("days"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, data)
}
