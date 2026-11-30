package tool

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

// Handler 是自定义工具的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier // 登录校验器，装配层注入；测试可换成假实现
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)），本层不关心实现细节。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "tool").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/tools", h.list)
	g.POST("/tools", h.create)
	g.POST("/tools/import-openapi", h.importOpenAPI)
	g.GET("/tools/:toolId", h.get)
	g.PATCH("/tools/:toolId", h.update)
	g.DELETE("/tools/:toolId", h.remove)
	g.POST("/tools/:toolId/test", h.test)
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

// bindJSON 绑定请求体，失败返回业务错误（通用码，说明指出字段名）。
func bindJSON(c *gin.Context, dst any) error {
	if err := c.ShouldBindJSON(dst); err != nil {
		return errs.ErrInvalidParams.WithUserMsg(validatex.BindMessage(dst, err)).
			WithDetail("请求体解析失败: " + err.Error())
	}
	return validatex.Struct(dst)
}

// list GET /tools?q&page&page_size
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
	list, total, err := h.svc.List(c.Request.Context(), userID, c.Query("q"), pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// create POST /tools → 201
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req ToolCreateRequest
	if err := bindJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Create(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// get GET /tools/:toolId
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Get(c.Request.Context(), userID, c.Param("toolId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// update PATCH /tools/:toolId
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req ToolUpdateRequest
	if err := bindJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, c.Param("toolId"), req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /tools/:toolId?cascade=true|false → 204。
// 被智能体启用且未带 cascade 时 409（data.agent_count 是数量）。
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	cascade := c.Query("cascade") == "true"
	if err := h.svc.Delete(c.Request.Context(), userID, c.Param("toolId"), cascade); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// test POST /tools/:toolId/test
func (h *Handler) test(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req ToolTestRequest
	if err := bindJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	result, err := h.svc.Test(c.Request.Context(), userID, c.Param("toolId"), req.Arguments)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, result)
}

// importOpenAPI POST /tools/import-openapi：只解析不落库。
func (h *Handler) importOpenAPI(c *gin.Context) {
	if _, ok := userIDOf(c); !ok {
		return
	}
	var req ToolImportOpenAPIRequest
	if err := bindJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	candidates, err := h.svc.ImportOpenAPI(c.Request.Context(), req.Document)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, gin.H{"candidates": candidates})
}
