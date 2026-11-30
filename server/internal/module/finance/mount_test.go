package finance

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
)

// TestMountRoutes 挂载 11 条路由且 gin 路由树不冲突
// （静态 /expenses/parse 与参数 /expenses/:expenseId 同层共存）。
func TestMountRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewHandler(nil, nil, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatalf("挂载失败: %v", err)
	}
	got := map[string]bool{}
	for _, ri := range r.Routes() {
		got[ri.Method+" "+ri.Path] = true
	}
	want := []string{
		"POST /api/v1/expenses",
		"POST /api/v1/expenses/parse",
		"GET /api/v1/expenses",
		"GET /api/v1/expenses/:expenseId",
		"PATCH /api/v1/expenses/:expenseId",
		"DELETE /api/v1/expenses/:expenseId",
		"GET /api/v1/finance/stats",
		"GET /api/v1/budgets",
		"POST /api/v1/budgets",
		"PATCH /api/v1/budgets/:budgetId",
		"DELETE /api/v1/budgets/:budgetId",
	}
	for _, route := range want {
		if !got[route] {
			t.Fatalf("路由缺失: %s", route)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("应恰好 11 条路由，实际 %d", len(got))
	}
}
