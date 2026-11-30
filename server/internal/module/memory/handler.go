package memory

import (
	"errors"
	"io"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// Handler 是长期记忆的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "memory").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/memories", h.list)
	g.POST("/memories", h.create)
	g.PATCH("/memories/:memoryId", h.update)
	g.DELETE("/memories/:memoryId", h.remove)
	g.POST("/memories/clear", h.clear)
	g.GET("/memories/export", h.export)
	g.GET("/memories/:memoryId/source", h.source)
	g.GET("/memory/settings", h.getSettings)
	g.PUT("/memory/settings", h.updateSettings)
	g.POST("/memory/remember", h.remember)
	g.POST("/memory/forget", h.forget)
	g.GET("/memory/profile", h.getProfile)
	g.PUT("/memory/profile", h.updateProfile)
	g.POST("/memory/profile/regenerate", h.regenerateProfile)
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

// list GET /memories?type=&status=&q=&pinned=&page=&page_size=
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
	f := ListFilter{
		Type:       c.Query("type"),
		Status:     c.Query("status"),
		Q:          c.Query("q"),
		PinnedOnly: c.Query("pinned") == "true",
	}
	if aid := c.Query("agent_id"); aid != "" {
		f.AgentID = &aid
	}
	if utf8.RuneCountInString(f.Q) > 100 {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg("q 不能超过 100 个字符").WithDetail("q 超长"))
		return
	}
	list, total, err := h.svc.List(c.Request.Context(), userID, f, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// create POST /memories → 201。手动新增视为明确要求保存。
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req CreateMemoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	dto, err := h.svc.Create(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// update PATCH /memories/:memoryId
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	// 路径参数必须是 UUID：不合法直接 404，不打到数据库
	if _, err := uuid.Parse(c.Param("memoryId")); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return
	}
	var req UpdateMemoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	memoryID := c.Param("memoryId")
	if !validUUID(memoryID) {
		resp.AbortErr(c, errMemoryNotFound)
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, memoryID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /memories/:memoryId
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if _, err := uuid.Parse(c.Param("memoryId")); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return
	}
	memoryID := c.Param("memoryId")
	if !validUUID(memoryID) {
		resp.AbortErr(c, errMemoryNotFound)
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, memoryID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, nil)
}

// clear POST /memories/clear → data 为 {deleted: n}
func (h *Handler) clear(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	n, err := h.svc.Clear(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, ClearResultDTO{Deleted: n})
}

// export GET /memories/export：导出生效中的记忆，JSON 文件下载。
// 文件不是统一响应包，内容为 {exported_at, memories: [...]}。
func (h *Handler) export(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	list, err := h.svc.Export(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Header("Content-Disposition", `attachment; filename="memories.json"`)
	c.JSON(http.StatusOK, ExportFileDTO{ExportedAt: time.Now().UTC(), Memories: list})
}

// source GET /memories/:memoryId/source
func (h *Handler) source(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if _, err := uuid.Parse(c.Param("memoryId")); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return
	}
	memoryID := c.Param("memoryId")
	if !validUUID(memoryID) {
		resp.AbortErr(c, errMemoryNotFound)
		return
	}
	dto, err := h.svc.Source(c.Request.Context(), userID, memoryID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// getSettings GET /memory/settings
func (h *Handler) getSettings(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.GetSettings(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// updateSettings PUT /memory/settings
func (h *Handler) updateSettings(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req UpdateSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	dto, err := h.svc.UpdateSettings(c.Request.Context(), userID, *req.Enabled)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remember POST /memory/remember → 201。显式记住一条记忆。
func (h *Handler) remember(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req RememberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	agentID := ""
	if req.AgentID != nil {
		agentID = *req.AgentID
	}
	dto, err := h.svc.RememberExplicit(c.Request.Context(), userID, agentID, req.Content)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// forget POST /memory/forget → 200。按描述尝试忘掉记忆或返回候选列表。
func (h *Handler) forget(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req ForgetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	agentID := ""
	if req.AgentID != nil {
		agentID = *req.AgentID
	}
	res, err := h.svc.ForgetByQuery(c.Request.Context(), userID, agentID, req.Query)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, res)
}

// getProfile GET /memory/profile → 200。尚无画像返回空内容而非 404。
func (h *Handler) getProfile(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.GetProfile(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// updateProfile PUT /memory/profile → 200。用户手动修正画像。
func (h *Handler) updateProfile(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req UpdateProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if req.Content == nil {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg("content 必填").WithDetail("缺少 content 字段"))
		return
	}
	dto, err := h.svc.UpdateProfile(c.Request.Context(), userID, *req.Content)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// regenerateProfile POST /memory/profile/regenerate → 200。请求体可省略，
// 省略时 force 为 false（不覆盖手动改过的画像）。
func (h *Handler) regenerateProfile(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req RegenerateProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		resp.AbortErr(c, errInvalidMemory.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	dto, err := h.svc.RegenerateProfile(c.Request.Context(), userID, req.Force)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}
