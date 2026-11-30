package share

import (
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// Handler 是分享的 HTTP 层：只做路由与协议转换，业务在 Service。
// 三条会话分享路由要求登录；公开读取路由不需要登录（token 即凭证），
// 防护（按 IP 限流、no-store、形状不对不查库）分别在 service 与本层完成。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "share").Logger()}
}

// Mount 把路由挂到 /api/v1 组下。路径参数沿用对话模块的 :conversationId，
// 避免与同一前缀的既有路由发生 gin 通配符冲突。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/conversations/:conversationId/share", h.createShare)
	g.GET("/conversations/:conversationId/share", h.getShare)
	g.DELETE("/conversations/:conversationId/share", h.revokeShare)

	// 公开路由：尚未持有令牌，任何拿到链接的人都能访问
	r.GET("/shares/:token", h.getSharedConversation)
	return nil
}

// userIDOf 取登录身份的用户 ID；中间件保证存在，取不到按未登录处理。
func (h *Handler) userIDOf(c *gin.Context) (string, bool) {
	idy, ok := authmw.IdentityOf(c)
	if !ok || idy.UserID == "" {
		resp.AbortErr(c, errs.ErrUnauthorized)
		return "", false
	}
	return idy.UserID, true
}

// shareCreateIn 对应契约 ShareCreateRequest：可整体省略（缺省 7 天有效）。
// 指针承载 0：0 是合法取值（永久），不能与「未传」混淆。
type shareCreateIn struct {
	ExpiresInDays *int `json:"expires_in_days" binding:"omitempty,oneof=0 1 7 30"`
}

// createShare POST /conversations/:conversationId/share → 201。
// token 只在本响应里明文出现一次。
func (h *Handler) createShare(c *gin.Context) {
	userID, ok := h.userIDOf(c)
	if !ok {
		return
	}
	var req shareCreateIn
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		// 请求体整体可省略；有 body 但不合法按 14301（422）处理，
		// 对外说明指明字段，Gin 英文原文只进日志
		resp.AbortErr(c, errInvalidExpiry.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	days := defaultExpiryDays
	if req.ExpiresInDays != nil {
		days = *req.ExpiresInDays
	}
	dto, err := h.svc.Create(c.Request.Context(), userID, c.Param("conversationId"), days)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	// 契约规定创建成功为 201 Created
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// getShare GET /conversations/:conversationId/share → 200。
// 从未创建过或都已失效时 404；响应不含 token。
func (h *Handler) getShare(c *gin.Context) {
	userID, ok := h.userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Status(c.Request.Context(), userID, c.Param("conversationId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// revokeShare DELETE /conversations/:conversationId/share → 204（幂等）。
func (h *Handler) revokeShare(c *gin.Context) {
	userID, ok := h.userIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Revoke(c.Request.Context(), userID, c.Param("conversationId")); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// getSharedConversation GET /shares/:token → 200。公开接口，不需要登录。
// 响应头带 no-store：内容虽在创建时固化，但撤销、重新生成与存量补快照都会
// 即时改变同一链接的可见内容，不能让中间层缓存替我们决定可见性。
func (h *Handler) getSharedConversation(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	snap, err := h.svc.PublicRead(c.Request.Context(), c.ClientIP(), c.Param("token"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, snap)
}
