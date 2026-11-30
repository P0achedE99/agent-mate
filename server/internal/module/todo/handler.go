package todo

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// Handler 是待办与提醒的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "todo").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/tasks", h.list)
	g.POST("/tasks", h.create)
	g.POST("/tasks/parse", h.parse)
	g.GET("/tasks/:taskId", h.get)
	g.PATCH("/tasks/:taskId", h.update)
	g.POST("/tasks/:taskId/complete", h.complete)
	g.POST("/tasks/:taskId/reopen", h.reopen)
	g.POST("/tasks/:taskId/snooze", h.snooze)
	g.DELETE("/tasks/:taskId", h.remove)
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

// taskIDOf 取并校验路径里的任务 ID：不是 UUID 直接 404（访问别人的任务
// 与不存在的任务同口径），不打到数据库。
func taskIDOf(c *gin.Context) (string, bool) {
	if _, err := uuid.Parse(c.Param("taskId")); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return c.Param("taskId"), true
}

// bind 校验请求体并翻译绑定错误，失败时已写响应。
func bind(c *gin.Context, req any) bool {
	if err := c.ShouldBindJSON(req); err != nil {
		resp.AbortErr(c, errInvalidTask.WithUserMsg(validatex.BindMessage(req, err)).WithDetail("请求体解析失败"))
		return false
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidTask.WithUserMsg(validatex.BindMessage(req, err)).WithDetail(err.Error()))
		return false
	}
	return true
}

// list GET /tasks?status=&q=&from=&to=&page=&page_size=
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
	f := ListTasksFilter{Status: c.Query("status"), Q: c.Query("q")}
	if raw := c.Query("from"); raw != "" {
		v, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			resp.AbortErr(c, errInvalidTask.WithUserMsg("from 需要是带时区的 ISO-8601 时间").WithDetail("from 解析失败"))
			return
		}
		f.From = &v
	}
	if raw := c.Query("to"); raw != "" {
		v, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			resp.AbortErr(c, errInvalidTask.WithUserMsg("to 需要是带时区的 ISO-8601 时间").WithDetail("to 解析失败"))
			return
		}
		f.To = &v
	}
	list, total, err := h.svc.List(c.Request.Context(), userID, f, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// create POST /tasks → 201。HTTP 手动创建的来源固定 manual。
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req TaskCreateRequest
	if !bind(c, &req) {
		return
	}
	dto, err := h.svc.Create(c.Request.Context(), userID, req, SourceManual)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// parse POST /tasks/parse：一句话解析，不落库。
func (h *Handler) parse(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req TaskParseRequest
	if !bind(c, &req) {
		return
	}
	dto, err := h.svc.ParseNatural(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// get GET /tasks/:taskId
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	taskID, ok := taskIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Get(c.Request.Context(), userID, taskID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// update PATCH /tasks/:taskId
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	taskID, ok := taskIDOf(c)
	if !ok {
		return
	}
	var req TaskUpdateRequest
	if !bind(c, &req) {
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, taskID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// complete POST /tasks/:taskId/complete（幂等）
func (h *Handler) complete(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	taskID, ok := taskIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Complete(c.Request.Context(), userID, taskID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// reopen POST /tasks/:taskId/reopen
func (h *Handler) reopen(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	taskID, ok := taskIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Reopen(c.Request.Context(), userID, taskID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// snooze POST /tasks/:taskId/snooze
func (h *Handler) snooze(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	taskID, ok := taskIDOf(c)
	if !ok {
		return
	}
	var req TaskSnoozeRequest
	if !bind(c, &req) {
		return
	}
	dto, err := h.svc.Snooze(c.Request.Context(), userID, taskID, req.Minutes)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /tasks/:taskId → 204
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	taskID, ok := taskIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, taskID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
