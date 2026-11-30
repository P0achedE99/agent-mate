package notify

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// Handler 是站内通知的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "notify").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/notifications", h.list)
	g.PATCH("/notifications/:notificationId/read", h.markRead)
	g.POST("/notifications/read-all", h.readAll)
	g.DELETE("/notifications/:notificationId", h.remove)
	g.POST("/notifications/clear", h.clear)
	// 收件箱（inbox.go）：建在通知上的统一处理入口，路径参数沿用
	// :notificationId（UUID 预检同一套）。
	g.GET("/inbox", h.inboxList)
	g.GET("/inbox/summary", h.inboxSummary)
	g.POST("/inbox/read-all", h.inboxReadAll)
	g.POST("/inbox/archive-all", h.inboxArchiveAll)
	g.POST("/inbox/:notificationId/read", h.inboxRead)
	g.POST("/inbox/:notificationId/archive", h.inboxArchive)
	g.POST("/inbox/:notificationId/restore", h.inboxRestore)
	g.POST("/inbox/:notificationId/act", h.inboxAct)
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

// notificationIDOf 取路径参数并做 UUID 预检：不合法直接 404，不打到
// 数据库（uuid 列收到坏值会变 500）。
func notificationIDOf(c *gin.Context) (string, bool) {
	id := c.Param("notificationId")
	if _, err := uuid.Parse(id); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return id, true
}

// list GET /notifications?unread_only=true|false&page=&page_size=
func (h *Handler) list(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	pp, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	// unread_only 严格解析：只认 true/false 与缺省，写错值按参数错误处理
	var unreadOnly bool
	switch raw := c.Query("unread_only"); raw {
	case "", "false":
	case "true":
		unreadOnly = true
	default:
		resp.AbortErr(c, errInvalidNotification.WithUserMsg("unread_only 只接受 true 或 false"))
		return
	}
	result, err := h.svc.List(c.Request.Context(), userID, unreadOnly, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, result)
}

// markRead PATCH /notifications/:notificationId/read → 200 Notification。
// 重复标记幂等：已读的原样返回。
func (h *Handler) markRead(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	id, ok := notificationIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.MarkRead(c.Request.Context(), userID, id)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// readAll POST /notifications/read-all → 204。
func (h *Handler) readAll(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.MarkAllRead(c.Request.Context(), userID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// remove DELETE /notifications/:notificationId → 204。
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	id, ok := notificationIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, id); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// clear POST /notifications/clear → 204。请求体可为空（全部按默认：
// 只清已读、不限时间）。
func (h *Handler) clear(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req ClearRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			resp.AbortErr(c, errInvalidNotification.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
			return
		}
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidNotification.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	if err := h.svc.Clear(c.Request.Context(), userID, req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
