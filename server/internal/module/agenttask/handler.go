// handler.go 是子 agent 任务的 HTTP 层：只做路由与协议转换，业务在
// Service。路由挂在 /api/v1/agent-tasks（/api/v1/tasks 已被待办占用）。
package agenttask

import (
	"encoding/json"
	"errors"
	"io"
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

// Handler 是子 agent 任务的处理器。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier // 登录校验器，装配层注入；测试可换成假实现
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)），本层不关心实现细节。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "agenttask").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/agent-tasks", h.create)
	g.GET("/agent-tasks", h.list)
	g.GET("/agent-tasks/:agentTaskId", h.get)
	// 暂停 / 恢复 / 取消：静态段路由在参数路由之后登记（gin 静态优先于
	// 参数，不会被 /agent-tasks/:agentTaskId 吞掉）
	g.POST("/agent-tasks/:agentTaskId/pause", h.pause)
	g.POST("/agent-tasks/:agentTaskId/resume", h.resume)
	g.POST("/agent-tasks/:agentTaskId/cancel", h.cancel)
	g.DELETE("/agent-tasks/:agentTaskId", h.deleteTask)
	g.GET("/agent-tasks/:agentTaskId/steps", h.steps)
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

// agentTaskIDOf 取并校验路径里的任务 ID：不是 UUID 直接 404（访问别人的
// 任务与不存在的任务同口径），不打到数据库——非法形状打到 uuid 列上会
// 让 PostgreSQL 报错变成 500（写法与 goal/handler.go 一致）。
func agentTaskIDOf(c *gin.Context) (string, bool) {
	if _, err := uuid.Parse(c.Param("agentTaskId")); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return c.Param("agentTaskId"), true
}

// conversationIDOf 校验查询参数里的会话 ID：给了但不是 UUID 直接 404
// （同任务 ID 的口径）。
func conversationIDOf(c *gin.Context) (string, bool) {
	v := c.Query("conversation_id")
	if v == "" {
		return "", true
	}
	if _, err := uuid.Parse(v); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return v, true
}

// maxBodyBytes 是请求体读取上限：1 MiB（全局中间件在 1 MiB 处拦截，这里
// 只兜住读取环节）。
const maxBodyBytes = 1 << 20

// bindJSON 绑定必填请求体。绑定期的校验类失败（字段缺失、类型不对）按契约
// 用本模块的 14100/422；只有 JSON 语法错误（请求体不是合法 JSON / 缺请求体）
// 保留通用的 400/10001——那是传输层的问题，不是字段校验问题。
func bindJSON(c *gin.Context, dst any) error {
	if err := c.ShouldBindJSON(dst); err != nil {
		msg := validatex.BindMessage(dst, err)
		if isJSONSyntaxError(err) {
			return errs.ErrInvalidParams.WithUserMsg(msg).
				WithDetail("请求体不是合法 JSON: " + err.Error())
		}
		return errInvalidRequest.WithUserMsg(msg).
			WithDetail("请求体校验失败: " + err.Error())
	}
	if err := validatex.Struct(dst); err != nil {
		be := errs.From(err)
		return errInvalidRequest.WithUserMsg(be.UserMsg).WithDetail(be.Detail())
	}
	return nil
}

// bindOptionalJSON 绑定可省略的请求体（pause / resume 可带 guidance）：
// 缺请求体或空体不算错误（dst 保持零值），其余与 bindJSON 同口径。
func bindOptionalJSON(c *gin.Context, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBodyBytes+1))
	if err != nil {
		return errs.ErrInvalidParams.WithDetail("读取请求体失败: " + err.Error())
	}
	if len(raw) > maxBodyBytes {
		return errs.ErrInvalidParams.WithUserMsg("请求体过大")
	}
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return errInvalidRequest.WithUserMsg("请求体不是合法 JSON").
			WithDetail("请求体校验失败: " + err.Error())
	}
	if err := validatex.Struct(dst); err != nil {
		be := errs.From(err)
		return errInvalidRequest.WithUserMsg(be.UserMsg).WithDetail(be.Detail())
	}
	return nil
}

// isJSONSyntaxError 判断绑定错误是否属于「请求体本身不是合法 JSON」：
// 语法错误或缺请求体（EOF）。这类错误保留通用 400；字段级校验失败归 14100。
func isJSONSyntaxError(err error) bool {
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return true
	}
	return errors.Is(err, io.EOF)
}

// create POST /agent-tasks → 201（queued）。并发上限 429/14102、每日上限
// 429/14105、智能体不允许派发 422/14101。
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req CreateRequest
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

// list GET /agent-tasks?page&page_size&status&conversation_id，创建时间倒序。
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
	cid, ok := conversationIDOf(c)
	if !ok {
		return
	}
	list, total, err := h.svc.List(c.Request.Context(), userID,
		c.Query("status"), cid, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// get GET /agent-tasks/:agentTaskId，详情内嵌全部步骤。
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	taskID, ok := agentTaskIDOf(c)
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

// pause POST /agent-tasks/:agentTaskId/pause，请求体可省略（可带 guidance）。
func (h *Handler) pause(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req ActionRequest
	if err := bindOptionalJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	taskID, ok := agentTaskIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Pause(c.Request.Context(), userID, taskID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// resume POST /agent-tasks/:agentTaskId/resume，请求体可省略（可带 guidance）。
func (h *Handler) resume(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req ActionRequest
	if err := bindOptionalJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	taskID, ok := agentTaskIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Resume(c.Request.Context(), userID, taskID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// cancel POST /agent-tasks/:agentTaskId/cancel，无请求体。
func (h *Handler) cancel(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	taskID, ok := agentTaskIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Cancel(c.Request.Context(), userID, taskID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// deleteTask DELETE /agent-tasks/:agentTaskId：删除一条终态任务及其步骤，
// 204 无响应体（非终态 409/14104，别人的 / 不存在 404）。
func (h *Handler) deleteTask(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	taskID, ok := agentTaskIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, taskID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// steps GET /agent-tasks/:agentTaskId/steps?page&page_size，序号升序。
func (h *Handler) steps(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	pp, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	taskID, ok := agentTaskIDOf(c)
	if !ok {
		return
	}
	list, total, err := h.svc.ListSteps(c.Request.Context(), userID, taskID, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}
