package mcp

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

// Handler 是 MCP 服务器的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier // 登录校验器，装配层注入；测试可换成假实现
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)），本层不关心实现细节。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "mcp").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/mcp-servers", h.list)
	g.POST("/mcp-servers", h.create)
	g.GET("/mcp-servers/:mcpServerId", h.get)
	g.PATCH("/mcp-servers/:mcpServerId", h.update)
	g.DELETE("/mcp-servers/:mcpServerId", h.remove)
	g.POST("/mcp-servers/:mcpServerId/discover", h.discover)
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
// 本模块的 13600/422；只有 JSON 语法错误（请求体不是合法 JSON / 缺请求体）
// 保留通用的 400/10001——那是传输层的问题，不是字段校验问题。
func bindJSON(c *gin.Context, dst any) error {
	if err := c.ShouldBindJSON(dst); err != nil {
		msg := validatex.BindMessage(dst, err)
		if isJSONSyntaxError(err) {
			return errs.ErrInvalidParams.WithUserMsg(msg).
				WithDetail("请求体不是合法 JSON: " + err.Error())
		}
		return errInvalidServer.WithUserMsg(msg).
			WithDetail("请求体校验失败: " + err.Error())
	}
	if err := validatex.Struct(dst); err != nil {
		be := errs.From(err)
		return errInvalidServer.WithUserMsg(be.UserMsg).WithDetail(be.Detail())
	}
	return nil
}

// isJSONSyntaxError 判断绑定错误是否属于「请求体本身不是合法 JSON」：
// 语法错误或缺请求体（EOF）。这类错误保留通用 400；字段级校验失败归 13600。
func isJSONSyntaxError(err error) bool {
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return true
	}
	return errors.Is(err, io.EOF)
}

// list GET /mcp-servers?q&page&page_size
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

// create POST /mcp-servers → 201
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req McpServerCreateRequest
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

// get GET /mcp-servers/:mcpServerId
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Get(c.Request.Context(), userID, c.Param("mcpServerId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// update PATCH /mcp-servers/:mcpServerId
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req McpServerUpdateRequest
	if err := bindJSON(c, &req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, c.Param("mcpServerId"), req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /mcp-servers/:mcpServerId?cascade=true|false → 204。
// 被智能体启用且未带 cascade 时 409（data.agent_count 是数量）。
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	cascade := c.Query("cascade") == "true"
	if err := h.svc.Delete(c.Request.Context(), userID, c.Param("mcpServerId"), cascade); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// discover POST /mcp-servers/:mcpServerId/discover。
// 连接失败不影响 HTTP 状态码（200 + status=error + last_error）；
// SSRF 拒绝 422/13602；并发超限 429/13603。
func (h *Handler) discover(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Discover(c.Request.Context(), userID, c.Param("mcpServerId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}
