package automation

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// hookTokenHeader 是入站触发令牌的请求头。令牌不放进路径：访问日志会
// 记录路径，令牌不能出现在日志里。
const hookTokenHeader = "X-Agentmate-Hook-Token"

// maxHookBodyBytes 是入站触发请求体的上限：64 KiB（契约）。超过 1 MiB 的
// 请求在全局中间件就被 413 拦下，这里兜住 64 KiB 到 1 MiB 之间的部分。
const maxHookBodyBytes = 64 << 10

// errHookBodyTooLarge 是入站触发请求体超限的错误：状态 413、业务码 13800
// （放在本模块号段内），说明只报上限不报实际大小。
var errHookBodyTooLarge = errs.New(13800, http.StatusRequestEntityTooLarge, "请求体过大（超过 64 KiB）")

// Handler 是自动化的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier // 登录校验器，装配层注入；测试可换成假实现
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)），本层不关心实现细节。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "automation").Logger()}
}

// Mount 把路由挂到 /api/v1 组下。除入站触发（/hooks/automations）外全部
// 需要登录；入站触发靠请求头里的触发令牌鉴权。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/automations", h.create)
	g.GET("/automations", h.list)
	// 自然语言起草：静态段路由放在参数路由之前登记（gin 静态优先于参数，
	// /automations/parse 不会被 /automations/:automationId 吞掉）
	g.POST("/automations/parse", h.parse)
	g.GET("/automations/:automationId", h.get)
	g.PATCH("/automations/:automationId", h.update)
	g.DELETE("/automations/:automationId", h.remove)
	g.POST("/automations/:automationId/toggle", h.toggle)
	g.POST("/automations/:automationId/run", h.run)
	g.GET("/automations/:automationId/runs", h.runs)
	g.POST("/automations/:automationId/webhook-token/rotate", h.rotateToken)
	// 入站触发：不需要登录，令牌在请求头
	r.POST("/hooks/automations", h.hook)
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

// bindJSON 绑定请求体。绑定期的校验类失败（字段缺失、类型不对）按契约用
// 本模块的 13800/422；只有 JSON 语法错误（请求体不是合法 JSON / 缺请求体）
// 保留通用的 400/10001——那是传输层的问题，不是字段校验问题。
func bindJSON(c *gin.Context, dst any) error {
	if err := c.ShouldBindJSON(dst); err != nil {
		msg := validatex.BindMessage(dst, err)
		if isJSONSyntaxError(err) {
			return errs.ErrInvalidParams.WithUserMsg(msg).
				WithDetail("请求体不是合法 JSON: " + err.Error())
		}
		return errInvalidAutomation.WithUserMsg(msg).
			WithDetail("请求体校验失败: " + err.Error())
	}
	if err := validatex.Struct(dst); err != nil {
		be := errs.From(err)
		return errInvalidAutomation.WithUserMsg(be.UserMsg).WithDetail(be.Detail())
	}
	return nil
}

// isJSONSyntaxError 判断绑定错误是否属于「请求体本身不是合法 JSON」：
// 语法错误或缺请求体（EOF）。这类错误保留通用 400；字段级校验失败归 13800。
func isJSONSyntaxError(err error) bool {
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return true
	}
	return errors.Is(err, io.EOF)
}

// list GET /automations?page&page_size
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

// create POST /automations → 201。webhook 触发器时响应里带一次令牌明文。
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req AutomationCreateRequest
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

// get GET /automations/:automationId
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Get(c.Request.Context(), userID, c.Param("automationId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// update PATCH /automations/:automationId。改成 webhook 触发器时响应里带
// 一次新令牌明文。
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req AutomationUpdateRequest
	if err := bindJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, c.Param("automationId"), req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /automations/:automationId → 204（运行记录级联删除）。
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, c.Param("automationId")); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// toggle POST /automations/:automationId/toggle，请求体 {enabled}。
func (h *Handler) toggle(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req AutomationToggleRequest
	if err := bindJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Toggle(c.Request.Context(), userID, c.Param("automationId"), *req.Enabled)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// run POST /automations/:automationId/run → 202 + 运行记录（queued）。
// 在途互斥 409/13805。
func (h *Handler) run(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.RunNow(c.Request.Context(), userID, c.Param("automationId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusAccepted, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// runs GET /automations/:automationId/runs?page&page_size，入队时间倒序。
func (h *Handler) runs(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	pp, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	list, total, err := h.svc.ListRuns(c.Request.Context(), userID, c.Param("automationId"), pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// rotateToken POST /automations/:automationId/webhook-token/rotate →
// 新令牌明文（只出现一次）。
func (h *Handler) rotateToken(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.RotateToken(c.Request.Context(), userID, c.Param("automationId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// parse POST /automations/parse：自然语言起草。用对话模型把一句话解析成
// 创建表单的预填草稿，不落库；模型调用失败或未配置渠道 503/13808。
func (h *Handler) parse(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req AutomationParseRequest
	if err := bindJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	draft, err := h.svc.ParseDraft(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, draft)
}

// hook POST /hooks/automations：入站触发，不需要登录。令牌在
// X-Agentmate-Hook-Token 头；请求体是任意 JSON（≤ 64 KiB），原样透传给
// 执行方。先按客户端 IP 限流（每分钟 60 次，超出 429/13803——无效令牌
// 的枚举探测也被限速）。无效令牌 / 停用的自动化 / 非 webhook 触发器一律
// 404（不区分原因，避免拿令牌枚举）；成功 202 + 运行记录（queued）。
func (h *Handler) hook(c *gin.Context) {
	if !h.svc.AllowHookIP(c.Request.Context(), c.ClientIP()) {
		resp.AbortErr(c, errTriggerLimited)
		return
	}
	body, err := readHookBody(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	token := c.GetHeader(hookTokenHeader)
	if token == "" {
		// 缺令牌与错令牌同一处置：404，不给枚举探测的反馈
		resp.AbortErr(c, errs.ErrNotFound)
		return
	}
	dto, err := h.svc.TriggerWebhook(c.Request.Context(), token, json.RawMessage(body))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusAccepted, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// readHookBody 读取并校验入站触发请求体：必须是合法 JSON 且 ≤ 64 KiB。
// 用 LimitReader 硬截：不读超限字节进内存。
func readHookBody(c *gin.Context) ([]byte, error) {
	if c.Request.Body == nil {
		return nil, errInvalidAutomation.WithUserMsg("请求体不是合法 JSON")
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxHookBodyBytes+1))
	if err != nil {
		return nil, errs.ErrInvalidParams.WithDetail("读取请求体失败: " + err.Error())
	}
	if len(raw) > maxHookBodyBytes {
		return nil, errHookBodyTooLarge
	}
	if !json.Valid(raw) {
		return nil, errInvalidAutomation.WithUserMsg("请求体不是合法 JSON")
	}
	return raw, nil
}
