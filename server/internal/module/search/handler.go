package search

import (
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// Handler 是全局搜索模块的 HTTP 层：只做路由、查询参数解析与协议转换，
// 业务规则（校验、并发聚合、排序）在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "search").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，需要登录。限流沿用全局中间件，这里不加。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.GET("/search", h.search)
	return nil
}

// search GET /api/v1/search?q&type&limit → 200 混合扁平列表。
func (h *Handler) search(c *gin.Context) {
	idy, ok := authmw.IdentityOf(c)
	if !ok || idy.UserID == "" {
		resp.AbortErr(c, errs.ErrUnauthorized)
		return
	}
	types, ok := parseTypes(c)
	if !ok {
		return
	}
	limit, ok := parseLimit(c)
	if !ok {
		return
	}
	result, err := h.svc.Search(c.Request.Context(), idy.UserID, c.Query("q"), types, limit)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, result)
}

// parseTypes 解析逗号分隔的 types 参数；省略返回 nil（搜全部）。段与段之间
// 不允许空值（如 "agent,"），非法值交给 Service 统一报 422/14201。
func parseTypes(c *gin.Context) ([]string, bool) {
	raw := strings.TrimSpace(c.Query("types"))
	if raw == "" {
		return nil, true
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			resp.AbortErr(c, ErrInvalidParams.WithUserMsg("types 不能包含空的类型值"))
			return nil, false
		}
		// 重复值去重：语义与写一次相同，不必让用户为重复付出代价
		dup := false
		for _, got := range out {
			if got == p {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, p)
		}
	}
	return out, true
}

// parseLimit 解析 limit 参数；省略取默认 20。不是整数或越界按 422/14201。
func parseLimit(c *gin.Context) (int, bool) {
	raw := strings.TrimSpace(c.Query("limit"))
	if raw == "" {
		return defaultLimit, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 || n > maxLimit {
		resp.AbortErr(c, ErrInvalidParams.WithUserMsg("limit 必须是 1 到 50 之间的整数"))
		return 0, false
	}
	return n, true
}
