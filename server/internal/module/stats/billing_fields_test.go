package stats

// 统计汇总新增的计费拆分字段（billed_calls / unbilled_calls）的服务层用例。
// 数据面（usagex.Reader.Totals 的 FILTER 统计）在 usagex 的集成用例覆盖，
// 这里验证字段一路透传到响应 DTO。

import (
	"context"
	"testing"
	"time"

	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
)

// TestSummaryCarriesBillingSplit Totals 的计费拆分要进响应的
// billed_calls / unbilled_calls 字段。
func TestSummaryCarriesBillingSplit(t *testing.T) {
	st := &fakeStore{}
	st.totals = usagex.TokenTotals{
		InputTokens:   100,
		OutputTokens:  20,
		Cost:          "0.215000",
		BilledCalls:   3,
		UnbilledCalls: 4,
	}
	svc := NewService(st, nil, nopLogger())
	svc.now = func() time.Time { return time.Date(2026, 11, 28, 9, 0, 0, 0, cst) }
	data, err := svc.Summary(context.Background(), "01950000-0000-7000-8000-000000000001", "2026-11-01", "2026-11-28")
	if err != nil {
		t.Fatalf("Summary 失败: %v", err)
	}
	if data.BilledCalls != 3 || data.UnbilledCalls != 4 {
		t.Fatalf("计费拆分字段不对：%+v", data)
	}
	if data.TotalCost != "0.215" {
		t.Fatalf("费用合计不对：%q", data.TotalCost)
	}
}
