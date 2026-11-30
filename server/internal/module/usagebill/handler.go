package usagebill

// HTTP 层：只做路由与协议转换，业务在 Service。

import (
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// Handler 对账模块的处理器。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器（verifier 由装配层组装）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "usagebill").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/usage/billing/status", h.billingStatus)
	g.GET("/usage/conversations/:conversationId/summary", h.conversationSummary)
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

// billingStatus GET /usage/billing/status
func (h *Handler) billingStatus(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	data, err := h.svc.BillingStatus(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, data)
}

// conversationSummary GET /usage/conversations/:conversationId/summary
func (h *Handler) conversationSummary(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	data, err := h.svc.ConversationSummary(c.Request.Context(), userID, c.Param("conversationId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, data)
}
