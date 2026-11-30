package skill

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

// Handler 是技能包模块的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "skill").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。挂载接口挂在
// /agents/{agentId}/skills 下（参数名与智能体模块一致，避免同组路由冲突）。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/skills", h.create)
	g.GET("/skills", h.list)
	g.GET("/skills/:skillId", h.get)
	g.PUT("/skills/:skillId", h.update)
	g.DELETE("/skills/:skillId", h.remove)
	g.GET("/agents/:agentId/skills", h.listMounts)
	g.PUT("/agents/:agentId/skills", h.putMounts)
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

// skillIDOf 取路径参数里的技能包 ID：不合法直接 404（别人的、不存在的
// 与语法错误的 ID 同一响应，不泄露存在性）。
func skillIDOf(c *gin.Context) (string, bool) {
	id := c.Param("skillId")
	if !isUUID(id) {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return id, true
}

// bindJSON 解析 JSON 请求体，失败时按 422/15100 响应并返回 false。
func bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		resp.AbortErr(c, ErrInvalidSkill.WithUserMsg(validatex.BindMessage(dst, err)).WithDetail("请求体解析失败"))
		return false
	}
	return true
}

// create POST /skills → 201。
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req CreateRequest
	if !bindJSON(c, &req) {
		return
	}
	dto, err := h.svc.Create(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// list GET /skills?q&page&page_size → 200 分页列表。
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
	list, total, err := h.svc.List(c.Request.Context(), userID, ListFilter{Q: c.Query("q")}, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// get GET /skills/{skillId} → 200。
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	id, ok := skillIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Get(c.Request.Context(), userID, id)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// update PUT /skills/{skillId} → 200（整份更新）。
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	id, ok := skillIDOf(c)
	if !ok {
		return
	}
	var req UpdateRequest
	if !bindJSON(c, &req) {
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, id, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /skills/{skillId} → 204。
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	id, ok := skillIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, id); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// listMounts GET /agents/{agentId}/skills → 200（挂载的技能包 ID 清单）。
func (h *Handler) listMounts(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	ids, err := h.svc.MountIDs(c.Request.Context(), userID, c.Param("agentId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	if ids == nil {
		ids = []string{}
	}
	resp.OK(c, MountRequest{SkillIDs: ids})
}

// putMounts PUT /agents/{agentId}/skills → 200（整体替换，返回替换后的清单）。
func (h *Handler) putMounts(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req MountRequest
	if !bindJSON(c, &req) {
		return
	}
	ids, err := h.svc.PutMounts(c.Request.Context(), userID, c.Param("agentId"), req.SkillIDs)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	if ids == nil {
		ids = []string{}
	}
	resp.OK(c, MountRequest{SkillIDs: ids})
}
