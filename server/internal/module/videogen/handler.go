package videogen

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// Handler 是生视频的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "videogen").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/videos/generations", h.create)
	g.GET("/videos/generations", h.list)
	g.GET("/videos/generations/:jobId", h.get)
	g.DELETE("/videos/generations/:jobId", h.remove)
	g.POST("/videos/generations/:jobId/cancel", h.cancel)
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

// create POST /videos/generations → 201。异步执行：入队成功即返回（状态
// queued），结果经查询接口轮询获取；60 秒内同一提示词的重复提交命中去重时
// 返回已有的在途任务（200）。
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req VideoGenerateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidRequest.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidRequest.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	res, err := h.svc.Submit(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	code := http.StatusCreated
	if !res.Created {
		code = http.StatusOK
	}
	c.JSON(code, resp.EnvelopeOf(errs.CodeOK, "ok", res.Job))
}

// get GET /videos/generations/:jobId
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Get(c.Request.Context(), userID, c.Param("jobId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// list GET /videos/generations?page&page_size&status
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
	list, total, err := h.svc.List(c.Request.Context(), userID, c.Query("status"), pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// remove DELETE /videos/generations/:jobId → 204
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, c.Param("jobId")); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// cancel POST /videos/generations/:jobId/cancel → 200（返回取消后的任务）
func (h *Handler) cancel(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Cancel(c.Request.Context(), userID, c.Param("jobId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}
