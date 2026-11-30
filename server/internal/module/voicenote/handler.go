package voicenote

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

// Handler 是速记模块的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "voicenote").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/voice-notes", h.create)
	// 文字速记：静态段路由放在参数路由之前登记（gin 静态优先于参数，
	// /voice-notes/from-text 不会被 /voice-notes/:noteId 吞掉）
	g.POST("/voice-notes/from-text", h.createFromText)
	g.GET("/voice-notes", h.list)
	g.GET("/voice-notes/:noteId", h.get)
	g.PATCH("/voice-notes/:noteId", h.update)
	g.DELETE("/voice-notes/:noteId", h.remove)
	g.POST("/voice-notes/:noteId/retry", h.retry)
	g.POST("/voice-notes/:noteId/refine", h.refine)
	g.POST("/voice-notes/:noteId/minutes/generate", h.minutesGenerate)
	g.GET("/voice-notes/:noteId/minutes", h.minutesGet)
	g.PUT("/voice-notes/:noteId/minutes", h.minutesUpdate)
	g.POST("/voice-notes/:noteId/minutes/todos", h.minutesTodos)
	g.DELETE("/voice-notes/:noteId/minutes", h.minutesDelete)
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

// noteIDOf 取路径参数里的速记 ID：不合法直接 404（别人的、不存在的与
// 语法错误的 ID 同一响应，不泄露存在性）。
func noteIDOf(c *gin.Context) (string, bool) {
	id := c.Param("noteId")
	if !validUUID(id) {
		resp.AbortErr(c, ErrNoteNotFound)
		return "", false
	}
	return id, true
}

// create POST /voice-notes → 202：速记已受理，转写异步进行。
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req CreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, ErrInvalidNote.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	dto, err := h.svc.Create(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusAccepted, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// createFromText POST /voice-notes/from-text → 201：一段文字直接存成速记
// （无录音段，创建即就绪，无需等后台处理）。
func (h *Handler) createFromText(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req TextNoteCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, ErrInvalidNote.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	in := TextNoteInput{Text: req.Text, Tags: req.Tags}
	if req.Title != nil {
		in.Title = *req.Title
	}
	dto, err := h.svc.CreateFromText(c.Request.Context(), userID, in)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// list GET /voice-notes?q&tag&status&page&page_size → 200 分页列表。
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
	list, total, err := h.svc.List(c.Request.Context(), userID,
		c.Query("q"), c.Query("tag"), c.Query("status"), pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// get GET /voice-notes/{noteId} → 200。
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Get(c.Request.Context(), userID, noteID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// update PATCH /voice-notes/{noteId} → 200。
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	var req UpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, ErrInvalidNote.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, noteID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /voice-notes/{noteId} → 204（连同音频文件一起删）。
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, noteID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// retry POST /voice-notes/{noteId}/retry → 202：转写或润色失败后重试。
func (h *Handler) retry(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Retry(c.Request.Context(), userID, noteID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusAccepted, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// refine POST /voice-notes/{noteId}/refine → 202：交给助手处理。
func (h *Handler) refine(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	var req RefineRequest
	// 请求体可省略（全部字段可选）：没有体或空体都按默认处理要求执行
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			resp.AbortErr(c, ErrInvalidNote.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
			return
		}
	}
	dto, err := h.svc.Refine(c.Request.Context(), userID, noteID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusAccepted, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// minutesGenerate POST /voice-notes/{noteId}/minutes/generate → 200：同步等
// 模型整理并保存（覆盖已有的纪要）。
func (h *Handler) minutesGenerate(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	data, err := h.svc.GenerateMinutes(c.Request.Context(), userID, noteID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, data)
}

// minutesGet GET /voice-notes/{noteId}/minutes → 200；没有纪要 404。
func (h *Handler) minutesGet(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.GetMinutes(c.Request.Context(), userID, noteID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// minutesUpdate PUT /voice-notes/{noteId}/minutes → 200：用户修改后的整份
// 保存（source=manual）。
func (h *Handler) minutesUpdate(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	var req MinutesUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, ErrInvalidNote.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	dto, err := h.svc.SaveMinutes(c.Request.Context(), userID, noteID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// minutesTodos POST /voice-notes/{noteId}/minutes/todos → 200：把勾选的
// 待办事项建成待办；部分失败也是 200，明细在响应里（契约口径，不是业务
// 错误）。请求体可省略（= 全部未建的事项）。
func (h *Handler) minutesTodos(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	var req MinutesTodosRequest
	// 请求体可省略：没有体或空体都按「全部没有 todo_id 的事项」处理
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			resp.AbortErr(c, ErrInvalidNote.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
			return
		}
	}
	data, err := h.svc.CreateMinutesTodos(c.Request.Context(), userID, noteID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, data)
}

// minutesDelete DELETE /voice-notes/{noteId}/minutes → 204：删除纪要
// （已建成的待办不受影响）。
func (h *Handler) minutesDelete(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	noteID, ok := noteIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.DeleteMinutes(c.Request.Context(), userID, noteID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
