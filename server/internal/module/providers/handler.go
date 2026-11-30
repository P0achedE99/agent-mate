package providers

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

// Handler 是服务渠道的 HTTP 层：只做路由与协议转换，业务在 Service。
// 全部接口面向登录用户自己的渠道（全局渠道与管理员渠道接口已移除）。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier // 登录校验器，装配层注入；测试可换成假实现
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)），本层不关心实现细节。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "providers").Logger()}
}

// Mount 把路由挂到 /api/v1 组下：全部接口需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/providers", h.list)
	g.POST("/providers", h.create)
	g.PATCH("/providers/:providerId", h.update)
	g.DELETE("/providers/:providerId", h.remove)
	g.POST("/providers/:providerId/test", h.test)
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

// list GET /providers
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
	list, total, err := h.svc.List(c.Request.Context(), userID, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// create POST /providers → 201
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req CreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidProvider.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidProvider.WithDetail(detailOf(err)))
		return
	}
	dto, err := h.svc.Create(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// update PATCH /providers/:providerId
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req UpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidProvider.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidProvider.WithDetail(detailOf(err)))
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, c.Param("providerId"), req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /providers/:providerId。被智能体引用时 409 的 data
// （agent_count）由统一错误包按 errs 携带的数据输出。
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, c.Param("providerId")); err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, nil)
}

// test POST /providers/:providerId/test
func (h *Handler) test(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req TestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidProvider.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidProvider.WithDetail(detailOf(err)))
		return
	}
	result, err := h.svc.Test(c.Request.Context(), userID, c.Param("providerId"), req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, result)
}

// detailOf 把校验错误转成可记日志的细节文本（只含字段名与规则，无敏感值）。
func detailOf(err error) string {
	return err.Error()
}
