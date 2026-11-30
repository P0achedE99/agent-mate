package agents

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// Handler 是智能体的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier // 登录校验器，装配层注入；测试可换成假实现
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "agents").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录（契约九个操作）。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/agents", h.list)
	g.POST("/agents", h.create)
	g.GET("/agents/:agentId", h.get)
	g.PATCH("/agents/:agentId", h.update)
	g.DELETE("/agents/:agentId", h.remove)
	g.POST("/agents/:agentId/clone", h.clone)
	g.GET("/agents/:agentId/export", h.exportAgent)
	g.GET("/agents/:agentId/familiarity", h.familiarity)
	g.POST("/agents/:agentId/avatar/generate", h.generateAvatar)
	g.POST("/agents/import", h.importAgent)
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

// list GET /agents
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

// get GET /agents/:agentId（内置智能体任何登录用户可见）
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.GetDTO(c.Request.Context(), userID, c.Param("agentId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// create POST /agents → 201
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req CreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidAgent.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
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

// update PATCH /agents/:agentId
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req UpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidAgent.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, c.Param("agentId"), req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /agents/:agentId（?force=true 时连同会话一起删除）。
// 409 的 data（conversation_count）由统一错误包按 errs 携带的数据输出。
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	force := false
	if raw := c.Query("force"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			resp.AbortErr(c, errInvalidAgent.WithDetail("force 必须是布尔值"))
			return
		}
		force = v
	}
	if err := h.svc.Delete(c.Request.Context(), userID, c.Param("agentId"), force); err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, nil)
}

// clone POST /agents/:agentId/clone → 201；请求体可省略。
func (h *Handler) clone(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req CloneRequest
	// 契约规定 body 可选：空请求体不算错误
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		resp.AbortErr(c, errInvalidAgent.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Clone(c.Request.Context(), userID, c.Param("agentId"), req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// exportAgent GET /agents/:agentId/export → 200，响应体是导出文档本身
// （与记忆导出同一做法：文件下载不套统一响应包）。
func (h *Handler) exportAgent(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	doc, err := h.svc.Export(c.Request.Context(), userID, c.Param("agentId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Header("Content-Disposition", exportContentDisposition(doc.Agent.Name, c.Param("agentId")))
	c.JSON(http.StatusOK, doc)
}

// familiarity GET /agents/:agentId/familiarity（熟悉度：展示智能体有多了解
// 当前用户）。权限在 Service 内完成：只能查自己的自建智能体或内置智能体，
// 别人的与不存在的一律 404。
func (h *Handler) familiarity(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Familiarity(c.Request.Context(), userID, c.Param("agentId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// generateAvatar POST /agents/:agentId/avatar/generate → 200 或 202。
// 权限与口径在 Service（GenerateAvatar）：只能对自己的自建智能体调用，
// 内置与别人的智能体一律 404。同步等待窗口内确认换上返回 200 + 更新后的
// Agent；窗口内没等到（任务未完成，或任务完成但回调还没落库）返回
// 202 + {job_id, status:"pending"}，头像由 Worker 回调补上，客户端经
// agent.updated 事件或重新拉取拿到结果。任务失败返回上游原因的业务错误。
func (h *Handler) generateAvatar(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req AgentAvatarGenerateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidAgent.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	outcome, err := h.svc.GenerateAvatar(c.Request.Context(), userID, c.Param("agentId"),
		generateAvatarInput{prompt: req.Prompt})
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	if outcome.Applied {
		c.JSON(http.StatusOK, resp.EnvelopeOf(errs.CodeOK, "ok", outcome.Agent))
		return
	}
	// 图片已生成但后台换头像失败：明确的业务错误（502，原因来自任务行），
	// 不能让客户端按 202 继续等一个不会来的结果
	if outcome.ApplyFailed {
		resp.AbortErr(c, errAvatarApplyFailed(outcome.ApplyErrMsg))
		return
	}
	c.JSON(http.StatusAccepted, resp.EnvelopeOf(errs.CodeOK, "ok",
		AgentAvatarPendingData{JobID: outcome.JobID, Status: avatarPendingStatus}))
}

// importAgent POST /agents/import → 201。请求体是导出文档；
// 未知字段忽略、空请求体报缺少请求体，与创建接口的绑定做法一致。
func (h *Handler) importAgent(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req AgentExportDocument
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidAgent.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Import(c.Request.Context(), userID, &req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// exportContentDisposition 构造导出附件头：filename 兜底名去掉非法文件名
// 字符与非 ASCII（保证引号内永远安全），filename* 按 RFC 5987 编码保留
// 原名（非 ASCII 也能在支持该扩展的客户端还原）。名称清空后兜底为
// agent-<智能体 ID 前 8 位>而不是固定的 agent：纯中文等非 ASCII 名称会把
// 引号名清空，固定的兜底名会让导出的多个智能体落到同一个文件名上互相覆盖。
func exportContentDisposition(agentName, agentID string) string {
	clean := sanitizeFilename(agentName)
	ascii := strings.Map(func(r rune) rune {
		if r > 0x20 && r < 0x7f {
			return r
		}
		return -1
	}, clean)
	if ascii == "" {
		ascii = "agent-" + fallbackIDPart(agentID)
	} else {
		ascii = "agent-" + ascii
	}
	star := "agent-" + fallbackIDPart(agentID)
	if clean != "" {
		star = "agent-" + filenameStarValue(clean)
	}
	return `attachment; filename="` + ascii + `.json"; filename*=UTF-8''` + star + `.json`
}

// fallbackIDPart 取 ID 前 8 位做附件头兜底段。ID 是 UUID 形状（内置的也是
// 固定 UUID），只有十六进制字符与连字符，天然是安全的文件名字符；不足
// 8 位时取全串。
func fallbackIDPart(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// sanitizeFilename 去掉不适合做文件名的字符：路径分隔符、Windows 保留
// 字符与控制字符（含 DEL），其余原样保留。
func sanitizeFilename(name string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`\/:*?"<>|`, r) {
			return -1
		}
		return r
	}, name)
}

// filenameStarValue 按 RFC 5987 编码 ext-value 的 value 部分：只保留
// attr-char（字母数字与 !#$&+-.^_`|~），其余百分号编码。与文件模块
// （internal/module/file）的实现同一套规则。
func filenameStarValue(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteByte(c)
		case strings.IndexByte("!#$&+-.^_`|~", c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
