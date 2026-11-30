package finance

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

// Handler 是记账模块的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "finance").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。11 条路由：
// 流水 6 条、统计 1 条、预算 4 条。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/expenses", h.create)
	g.POST("/expenses/parse", h.parse)
	g.GET("/expenses", h.list)
	g.GET("/expenses/:expenseId", h.get)
	g.PATCH("/expenses/:expenseId", h.update)
	g.DELETE("/expenses/:expenseId", h.remove)
	g.GET("/finance/stats", h.stats)
	g.GET("/budgets", h.listBudgets)
	g.POST("/budgets", h.createBudget)
	g.PATCH("/budgets/:budgetId", h.updateBudget)
	g.DELETE("/budgets/:budgetId", h.removeBudget)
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

// expenseIDOf 取路径参数并校验 UUID：不合法直接 404，不打到数据库。
func expenseIDOf(c *gin.Context) (string, bool) {
	if _, err := uuid.Parse(c.Param("expenseId")); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return c.Param("expenseId"), true
}

// budgetIDOf 取路径参数并校验 UUID。
func budgetIDOf(c *gin.Context) (string, bool) {
	if _, err := uuid.Parse(c.Param("budgetId")); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return c.Param("budgetId"), true
}

// create POST /expenses → 201 Expense。
func (h *Handler) create(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	req, ok := bindExpenseCreate(c)
	if !ok {
		return
	}
	dto, err := h.svc.Create(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// bindExpenseCreate 绑定与校验创建请求。
func bindExpenseCreate(c *gin.Context) (ExpenseCreateRequest, bool) {
	var req ExpenseCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidExpense.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return ExpenseCreateRequest{}, false
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidExpense.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return ExpenseCreateRequest{}, false
	}
	return req, true
}

// parse POST /expenses/parse → 200 ExpenseCreateRequest（不落库）。
func (h *Handler) parse(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req struct {
		Text string `json:"text" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidExpense.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	dto, err := h.svc.Parse(c.Request.Context(), userID, req.Text)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// list GET /expenses?from&to&direction&category&q&page&page_size。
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
		Direction: c.Query("direction"),
		Category:  c.Query("category"),
		Q:         c.Query("q"),
	}
	if f.Direction != "" && f.Direction != DirectionExpense && f.Direction != DirectionIncome {
		resp.AbortErr(c, errInvalidExpense.WithUserMsg("direction 字段只允许 expense 或 income"))
		return
	}
	if !validQ(f.Q) {
		resp.AbortErr(c, errInvalidExpense.WithUserMsg("q 不能超过 100 个字符"))
		return
	}
	if raw := c.Query("from"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			resp.AbortErr(c, errInvalidExpense.WithUserMsg("from 字段必须是带时区的 ISO-8601 时间"))
			return
		}
		f.From = &t
	}
	if raw := c.Query("to"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			resp.AbortErr(c, errInvalidExpense.WithUserMsg("to 字段必须是带时区的 ISO-8601 时间"))
			return
		}
		f.To = &t
	}
	page, err := h.svc.List(c.Request.Context(), userID, f, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, page)
}

// get GET /expenses/:expenseId。
func (h *Handler) get(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	expenseID, ok := expenseIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Get(c.Request.Context(), userID, expenseID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// update PATCH /expenses/:expenseId → 200 Expense。
func (h *Handler) update(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	expenseID, ok := expenseIDOf(c)
	if !ok {
		return
	}
	var req UpdateExpenseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidExpense.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidExpense.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	if req.AmountMinor == nil && req.Direction == nil && req.Category == nil && req.OccurredAt == nil && req.Note == nil {
		resp.AbortErr(c, errInvalidExpense.WithUserMsg("至少需要提供一个要修改的字段"))
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, expenseID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// remove DELETE /expenses/:expenseId → 204。
func (h *Handler) remove(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	expenseID, ok := expenseIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, expenseID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// stats GET /finance/stats?month=YYYY-MM（缺省当月，按 UTC+8）。
func (h *Handler) stats(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Stats(c.Request.Context(), userID, c.Query("month"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// listBudgets GET /budgets → { list: Budget[] }。
func (h *Handler) listBudgets(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	list, err := h.svc.ListBudgets(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, gin.H{"list": list})
}

// createBudget POST /budgets → 201 Budget。
func (h *Handler) createBudget(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req BudgetCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidBudget.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidBudget.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	dto, err := h.svc.CreateBudget(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// updateBudget PATCH /budgets/:budgetId → 200 Budget。
func (h *Handler) updateBudget(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	budgetID, ok := budgetIDOf(c)
	if !ok {
		return
	}
	var req UpdateBudgetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidBudget.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidBudget.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	dto, err := h.svc.UpdateBudget(c.Request.Context(), userID, budgetID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// removeBudget DELETE /budgets/:budgetId → 204。
func (h *Handler) removeBudget(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	budgetID, ok := budgetIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.DeleteBudget(c.Request.Context(), userID, budgetID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
