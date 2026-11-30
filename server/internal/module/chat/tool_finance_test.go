package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/module/finance"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// tool_finance_test.go：对话里的记账工具（P5）的装配与执行用例，全部走假
// 网关（不连数据库、不连模型）。金额「元→分」换算、月份换算与参数校验在
// 工具层验证；跨用户的 userID 传递在工具层断言，服务层的隔离由 registry
// 包的集成用例对真库证明。

// fakeFinanceOps 是记账网关的内存实现：记录每次调用的入参（含 userID）。
type fakeFinanceOps struct {
	mu          sync.Mutex
	addUsers    []string
	adds        []FinanceAddInput
	listUsers   []string
	lists       []FinanceListFilter
	listOut     FinancePageView
	statsUsers  []string
	statsMonths []string
	statsOut    FinanceStatsView
	addErr      error
	listErr     error
	statsErr    error
}

func (f *fakeFinanceOps) Add(_ context.Context, userID string, in FinanceAddInput) (FinanceExpenseView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.addErr != nil {
		return FinanceExpenseView{}, f.addErr
	}
	f.addUsers = append(f.addUsers, userID)
	f.adds = append(f.adds, in)
	return FinanceExpenseView{
		ID:            testID(7501),
		AmountMinor:   in.AmountMinor,
		Direction:     in.Direction,
		Category:      in.Category,
		CategoryLabel: "餐饮",
		OccurredAt:    time.Date(2026, 11, 28, 12, 0, 0, 0, toolTZCN),
		Note:          in.Note,
	}, nil
}

func (f *fakeFinanceOps) List(_ context.Context, userID string, filter FinanceListFilter) (FinancePageView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return FinancePageView{}, f.listErr
	}
	f.listUsers = append(f.listUsers, userID)
	f.lists = append(f.lists, filter)
	return f.listOut, nil
}

func (f *fakeFinanceOps) Stats(_ context.Context, userID, month string) (FinanceStatsView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statsErr != nil {
		return FinanceStatsView{}, f.statsErr
	}
	f.statsUsers = append(f.statsUsers, userID)
	f.statsMonths = append(f.statsMonths, month)
	return f.statsOut, nil
}

// financeToolHarness 构造带假记账网关的服务与本轮参数。
func financeToolHarness(t *testing.T) (*Service, *fakeFinanceOps, *genParams) {
	t.Helper()
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeFinanceOps{}
	svc.financeOps = gw
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	return svc, gw, p
}

// TestExpenseManageAddExec 记账：金额按元入参换算成整数分（不经浮点），
// 结果同时给元的两位小数与原始分值。
func TestExpenseManageAddExec(t *testing.T) {
	svc, gw, p := financeToolHarness(t)
	tool := svc.expenseManageTool(p)

	out, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"add","amount":35.5,"category":"food","note":"午饭"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.addUsers[0] != testUserID {
		t.Fatalf("记账应带会话的 userID: %q", gw.addUsers[0])
	}
	in := gw.adds[0]
	if in.AmountMinor != 3550 {
		t.Fatalf("35.5 元应换算成 3550 分: %d", in.AmountMinor)
	}
	if in.Direction != "expense" || in.Category != "food" || in.Note != "午饭" || in.OccurredAt != nil {
		t.Fatalf("入参不对: %+v", in)
	}
	// 元与分都给，避免模型换算出错
	for _, want := range []string{"已记一笔支出 35.50 元（3550 分）", "分类：餐饮", "可以在记账页面修改或删除", "流水 ID："} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("结果缺 %q: %q", want, out.Content)
		}
	}

	// 字符串金额与收入方向：逐次断言本次结果（不能沿用上一次的 out）
	out2, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"add","amount":"12","direction":"income","category":"salary","occurred_at":"2026-11-01T10:00:00+08:00"}`))
	if err != nil {
		t.Fatal(err)
	}
	in2 := gw.adds[1]
	if in2.AmountMinor != 1200 || in2.Direction != "income" || in2.Category != "salary" {
		t.Fatalf("入参不对: %+v", in2)
	}
	if in2.OccurredAt == nil || in2.OccurredAt.In(toolTZCN).Format("2006-01-02T15:04") != "2026-11-01T10:00" {
		t.Fatalf("发生时间应解析为带时区时刻: %+v", in2.OccurredAt)
	}
	if !strings.Contains(out2.Content, "已记一笔收入 12.00 元（1200 分）") ||
		!strings.Contains(out2.Content, "可以在记账页面修改或删除") {
		t.Fatalf("结果应说明记了什么与怎么撤销: %q", out2.Content)
	}
}

// TestExpenseManageAddValidation 金额与参数校验：给出模型能纠正的中文说明。
func TestExpenseManageAddValidation(t *testing.T) {
	svc, gw, p := financeToolHarness(t)
	tool := svc.expenseManageTool(p)

	cases := []struct {
		args string
		want string
	}{
		{`{"action":"add"}`, "amount"},
		{`{"action":"add","amount":0}`, "amount"},
		{`{"action":"add","amount":-5}`, "amount"},
		{`{"action":"add","amount":"abc"}`, "amount"},
		{`{"action":"add","amount":35.555}`, "两位小数"},
		{`{"action":"add","amount":100000001}`, "超出范围"},
		{`{"action":"add","amount":35,"direction":"transfer"}`, "direction"},
		{`{"action":"add","amount":35,"note":"` + strings.Repeat("长", 501) + `"}`, "500"},
	}
	for _, c := range cases {
		if _, err := tool.Execute(context.Background(), json.RawMessage(c.args)); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Fatalf("args=%s 应报含 %q 的错误: %v", c.args, c.want, err)
		}
	}
	if len(gw.adds) != 0 {
		t.Fatalf("参数不合法不应触达网关: %d", len(gw.adds))
	}

	// 业务错误透出记账模块的中文说明（模型据此纠正分类）；未知错误收敛
	gw.addErr = errs.New(13501, 422, "category 字段与 direction 不匹配：支出没有分类 salary")
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"add","amount":35,"category":"salary"}`))
	if err == nil || !strings.Contains(err.Error(), "不匹配") {
		t.Fatalf("业务错误应透出中文说明: %v", err)
	}
	gw.addErr = context.DeadlineExceeded
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"add","amount":35}`))
	if err == nil || strings.Contains(err.Error(), "deadline") {
		t.Fatalf("未知错误应收敛成通用文案: %v", err)
	}
}

// TestExpenseManageListExec 查流水：月份按 UTC+8 换算成自然月起止、limit
// 上限、超长说明总数。
func TestExpenseManageListExec(t *testing.T) {
	svc, gw, p := financeToolHarness(t)
	tool := svc.expenseManageTool(p)

	at := time.Date(2026, 11, 20, 12, 30, 0, 0, toolTZCN)
	gw.listOut = FinancePageView{
		List: []FinanceExpenseView{
			{ID: testID(7601), AmountMinor: 3550, Direction: "expense", CategoryLabel: "餐饮", OccurredAt: at, Note: "午饭"},
			{ID: testID(7602), AmountMinor: 120000, Direction: "income", CategoryLabel: "工资", OccurredAt: at},
		},
		Total:           5,
		SumExpenseMinor: 3550,
		SumIncomeMinor:  120000,
	}

	out, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"list","month":"2026-11","category":"food","limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.listUsers[0] != testUserID {
		t.Fatalf("查询应带会话的 userID: %q", gw.listUsers[0])
	}
	f := gw.lists[0]
	if f.From == nil || f.To == nil {
		t.Fatalf("月份应换算成自然月起止: %+v", f)
	}
	// 2026-11 的自然月（UTC+8）：11-01T00:00+08:00 起到 12-01T00:00-1μs 止
	//（列表过滤上界是闭区间，收在当月最后一个微秒，见 monthRangeUTC8）
	wantFrom := time.Date(2026, 11, 1, 0, 0, 0, 0, toolTZCN)
	wantTo := time.Date(2026, 12, 1, 0, 0, 0, 0, toolTZCN).Add(-time.Microsecond)
	if !f.From.Equal(wantFrom) || !f.To.Equal(wantTo) {
		t.Fatalf("月份范围不对: %v ~ %v", f.From, f.To)
	}
	if f.Category != "food" || f.Limit != 2 {
		t.Fatalf("分类与条数应透传: %+v", f)
	}
	for _, want := range []string{"共 5 笔", "仅显示前 2 笔", "35.50", "1200.00", "午饭", "流水 ID："} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("流水结果缺 %q: %q", want, out.Content)
		}
	}

	// 无月份时不过滤；空列表说明
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`)); err != nil {
		t.Fatal(err)
	}
	if gw.lists[1].From != nil || gw.lists[1].To != nil || gw.lists[1].Limit != 20 {
		t.Fatalf("省略月份/limit 应按默认: %+v", gw.lists[1])
	}
	gw.listOut = FinancePageView{}
	out, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`))
	if err != nil || !strings.Contains(out.Content, "没有符合条件的流水") {
		t.Fatalf("空流水应有说明: %v %q", err, out.Content)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list","month":"2026-13"}`)); err == nil {
		t.Fatal("非法月份应失败")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list","month":"2026-1"}`)); err == nil {
		t.Fatal("缺前导零的月份应失败")
	}
}

// TestExpenseManageStatsExec 月度统计：月份透传（省略为当月），结果含总
// 收支、分类合计与预算使用。
func TestExpenseManageStatsExec(t *testing.T) {
	svc, gw, p := financeToolHarness(t)
	tool := svc.expenseManageTool(p)

	cat := "food"
	gw.statsOut = FinanceStatsView{
		Month:             "2026-11",
		ExpenseTotalMinor: 123456,
		IncomeTotalMinor:  800000,
		ByCategory: []FinanceCategoryStat{
			{Category: "food", CategoryLabel: "餐饮", Direction: "expense", TotalMinor: 30000, Count: 8},
		},
		Budgets: []FinanceBudgetView{
			{Category: nil, LimitMinor: 200000, SpentMinor: 123456, Usage: 0.61728},
			{Category: &cat, CategoryLabel: "餐饮", LimitMinor: 50000, SpentMinor: 60000, Usage: 1.2},
		},
	}

	out, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"stats"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.statsMonths[0] != "" || gw.statsUsers[0] != testUserID {
		t.Fatalf("省略 month 应透传空串且带 userID: %q %q", gw.statsMonths[0], gw.statsUsers[0])
	}
	for _, want := range []string{
		"2026-11", "总支出 1234.56 元（123456 分）", "总收入 8000.00 元（800000 分）",
		"餐饮 300.00 元（30000 分，8 笔）", "总预算 2000.00 元", "已用 1234.56 元（61.7%）", "剩余 765.44 元",
		"已超出 100.00 元",
		// 预算行与分类合计行同一中文口径，不再裸出分类键
		"「餐饮」分类预算 500.00 元",
	} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("统计结果缺 %q: %q", want, out.Content)
		}
	}
	if strings.Contains(out.Content, "「food」") {
		t.Fatalf("预算行不应出现分类键: %q", out.Content)
	}

	// 指定月份与空统计
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"stats","month":"2026-10"}`)); err != nil {
		t.Fatal(err)
	}
	if gw.statsMonths[1] != "2026-10" {
		t.Fatalf("month 应透传: %q", gw.statsMonths[1])
	}
	gw.statsOut = FinanceStatsView{Month: "2026-10"}
	out, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"stats","month":"2026-10"}`))
	if err != nil || !strings.Contains(out.Content, "还没有记账") || !strings.Contains(out.Content, "没有生效中的预算") {
		t.Fatalf("空统计应有说明: %v %q", err, out.Content)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"stats","month":"abc"}`)); err == nil {
		t.Fatal("非法月份应失败")
	}
}

// TestYuanToMinor 金额换算的边界：两位小数、字符串形态、上限与非法输入。
func TestYuanToMinor(t *testing.T) {
	cases := []struct {
		raw   string
		want  int64
		errAt string // 非空表示应报错且错误文本含该片段
	}{
		{`35`, 3500, ""},
		{`35.5`, 3550, ""},
		{`"35.50"`, 3550, ""},
		{`0.1`, 10, ""},
		{`100000000`, 10000000000, ""}, // 上限：1 亿元
		{`0`, 0, "amount"},
		{`-3`, 0, "amount"},
		// 负小数此前被当成正数（-0 的整数部分解析成 0，小数部分按正数相加）
		{`-0.5`, 0, "负数"},
		{`"-0.99"`, 0, "负数"},
		{`-0.01`, 0, "负数"},
		{`"+3.5"`, 0, "负数"},
		{`"abc"`, 0, "amount"},
		{`35.555`, 0, "两位小数"},
		{`100000001`, 0, "超出范围"},
		{`null`, 0, "amount"},
	}
	for _, c := range cases {
		got, err := yuanToMinor(json.RawMessage(c.raw))
		if c.errAt != "" {
			if err == nil || !strings.Contains(err.Error(), c.errAt) {
				t.Fatalf("raw=%s 应报含 %q 的错误: %v", c.raw, c.errAt, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("raw=%s 应换算成 %d 分: %d %v", c.raw, c.want, got, err)
		}
	}
}

// TestExpenseManageJSONDecodeHint JSON 解码失败时提示要点名字段（不带值），
// 模型才能针对性纠正，而不是只拿到一句通用的 action/时间格式说明。
func TestExpenseManageJSONDecodeHint(t *testing.T) {
	svc, gw, p := financeToolHarness(t)
	tool := svc.expenseManageTool(p)

	cases := []struct {
		args    string
		want    string
		notWant string // 非空表示错误文本不得包含（不回显用户输入的值）
	}{
		{`{"action":"list","limit":"20"}`, "limit", `"20"`},
		{`{"action":"list","limit":20.5}`, "limit", ""},
		{`{"action":"add","amount":35,"note":123}`, "note", ""},
		{`{"action":"add","amount":35,"occurred_at":123}`, "occurred_at", ""},
	}
	for _, c := range cases {
		_, err := tool.Execute(context.Background(), json.RawMessage(c.args))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("args=%s 应提示字段 %q: %v", c.args, c.want, err)
		}
		if c.notWant != "" && strings.Contains(err.Error(), c.notWant) {
			t.Fatalf("args=%s 不应回显值 %q: %v", c.args, c.notWant, err)
		}
	}
	// 顶层非法 JSON 仍是通用说明；解码失败不触达网关
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{bad`)); err == nil {
		t.Fatal("非法 JSON 应失败")
	}
	if len(gw.adds) != 0 || len(gw.listUsers) != 0 {
		t.Fatal("解码失败不应触达网关")
	}
}

// TestExpenseToolInternalErrorWarnLogged 网关的内部错误要落一条 Warn（带
// 会话 ID 与动作、不含用户输入全文），模型侧只收到通用文案；业务校验类
// 错误不落日志、原样透出中文说明。数据库故障此前在服务端没有任何记录。
func TestExpenseToolInternalErrorWarnLogged(t *testing.T) {
	svc, gw, p := financeToolHarness(t)
	var buf bytes.Buffer
	svc.log = zerolog.New(&buf)
	tool := svc.expenseManageTool(p)

	// 业务校验错误：不落日志，透出中文说明
	gw.addErr = errs.New(13501, 422, "category 字段与 direction 不匹配：支出没有分类 salary")
	_, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"add","amount":35,"note":"机密备注内容ABC"}`))
	if err == nil || !strings.Contains(err.Error(), "不匹配") {
		t.Fatalf("业务错误应透出中文说明: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("业务校验错误不应落日志: %s", buf.String())
	}

	// 内部错误（未知错误经 errs.From 归一为内部错误）：落 Warn，带会话 ID
	// 与动作，不含用户输入全文；给模型的只有通用文案
	gw.addErr = errors.New("pq: could not connect to server: Connection refused")
	_, err = tool.Execute(context.Background(), json.RawMessage(
		`{"action":"add","amount":35,"note":"机密备注内容ABC"}`))
	if err == nil || err.Error() != "记账操作失败，请稍后重试" {
		t.Fatalf("内部错误应只回通用文案: %v", err)
	}
	line := buf.String()
	if !strings.Contains(line, `"level":"warn"`) ||
		!strings.Contains(line, `"action":"add"`) ||
		!strings.Contains(line, p.conversationID) {
		t.Fatalf("内部错误应落带会话 ID 与动作的 Warn: %s", line)
	}
	if strings.Contains(line, "机密备注内容ABC") {
		t.Fatalf("日志不得包含用户输入全文: %s", line)
	}
}

// financeAlignStore 是 finance.store 的探针实现：只记录统计范围与写入的
// 流水，其余方法在探针里不可达（被调到即 panic，测试当场失败）。finance
// 的时区与月份换算不导出，行为探针是核对口齐的唯一入口（NewService 的
// store 参数是未导出接口，传结构化实现的值即可）。
type financeAlignStore struct {
	statFrom, statTo time.Time
	inserted         *finance.Expense
}

func (s *financeAlignStore) InsertExpense(_ context.Context, e *finance.Expense) error {
	s.inserted = e
	return nil
}

func (s *financeAlignStore) StatsByCategory(_ context.Context, _ string, from, to time.Time) ([]finance.CategoryStatRow, error) {
	s.statFrom, s.statTo = from, to
	return nil, nil
}

func (s *financeAlignStore) GetExpense(context.Context, string, string) (*finance.Expense, error) {
	panic("探针不可达")
}

func (s *financeAlignStore) UpdateExpense(context.Context, *finance.Expense) (bool, error) {
	panic("探针不可达")
}

func (s *financeAlignStore) DeleteExpense(context.Context, string, string) (bool, error) {
	panic("探针不可达")
}

func (s *financeAlignStore) ListExpenses(context.Context, string, finance.ListFilter, int, int) ([]finance.Expense, int64, error) {
	panic("探针不可达")
}

func (s *financeAlignStore) SumExpenses(context.Context, string, finance.ListFilter) (finance.SumResult, error) {
	panic("探针不可达")
}

func (s *financeAlignStore) StatsByDay(context.Context, string, time.Time, time.Time) ([]finance.DayStatRow, error) {
	return nil, nil
}

func (s *financeAlignStore) InsertBudget(context.Context, *finance.Budget) error {
	panic("探针不可达")
}

func (s *financeAlignStore) ListBudgets(context.Context, string) ([]finance.Budget, error) {
	return nil, nil
}

func (s *financeAlignStore) GetBudget(context.Context, string, string) (*finance.Budget, error) {
	panic("探针不可达")
}

func (s *financeAlignStore) UpdateBudget(context.Context, *finance.Budget) (bool, error) {
	panic("探针不可达")
}

func (s *financeAlignStore) DeleteBudget(context.Context, string, string) (bool, error) {
	panic("探针不可达")
}

func (s *financeAlignStore) ListEnabledBudgets(context.Context) ([]finance.Budget, error) {
	return nil, nil
}

func (s *financeAlignStore) SumExpenseInRange(context.Context, string, time.Time, time.Time, *string) (int64, error) {
	panic("探针不可达")
}

func (s *financeAlignStore) MergeBudgetAlert(context.Context, string, string, string, float64) (bool, error) {
	panic("探针不可达")
}

// TestFinanceToolAlignedWithFinanceModule 记账工具与记账模块各自维护一份
// 口径：UTC+8 时区、月份换算、金额上限与备注上限。任何一侧漂移，工具层
// 放行的入参会在服务层被拒（或反向漏拒）、月份归属与统计错位。参照
// TestNotifyTitleLimitAligned 的做法，对 finance 的真实实现逐项钉死。
func TestFinanceToolAlignedWithFinanceModule(t *testing.T) {
	// 月份与 UTC+8：finance 对同一月份键算出的统计范围与工具侧换算同源
	store := &financeAlignStore{}
	svc := finance.NewService(store, nil, nil, zerolog.Nop())
	if _, err := svc.Stats(context.Background(), "probe-user", "2026-11"); err != nil {
		t.Fatal(err)
	}
	fFrom, fTo, err := monthRangeUTC8("2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if !store.statFrom.Equal(fFrom) {
		t.Fatalf("月初口径不一致: finance %v vs chat %v", store.statFrom, fFrom)
	}
	// 工具侧列表上界是闭区间（下月 1 日减 1 微秒），finance 统计是左闭右开：
	// 两端应指向同一时刻边界（当月最后一个微秒 vs 下月 1 日 0 点）
	if !fTo.Equal(store.statTo.Add(-time.Microsecond)) {
		t.Fatalf("月末上界口径不一致: finance %v vs chat %v", store.statTo, fTo)
	}
	// UTC+8：月初就是北京时间 11 月 1 日 0 点
	if !fFrom.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, toolTZCN)) {
		t.Fatalf("工具侧月份换算不是 UTC+8 自然月: %v", fFrom)
	}

	// 金额上限：工具侧上限的金额 service 能收，超过一分被 422 拒
	if _, err := svc.Create(context.Background(), "probe-user",
		finance.ExpenseCreateRequest{AmountMinor: expenseMaxMinor}); err != nil {
		t.Fatalf("工具侧上限内的金额应被记账模块接受: %v", err)
	}
	_, err = svc.Create(context.Background(), "probe-user",
		finance.ExpenseCreateRequest{AmountMinor: expenseMaxMinor + 1})
	if be := errs.From(err); be == nil || be.HTTP != 422 {
		t.Fatalf("超上限金额应被记账模块 422 拒绝: %v", err)
	}
	if store.inserted == nil || store.inserted.AmountMinor != expenseMaxMinor {
		t.Fatalf("探针应记录到上限金额的写入: %+v", store.inserted)
	}

	// 备注上限：该字段校验只在记账模块的 HTTP 绑定层（service 直调不执行），
	// 工具路径自校验——上限必须与绑定标签的 max 一致
	if got := bindingTagMax(t, reflect.TypeOf(finance.ExpenseCreateRequest{}), "Note"); got != expenseNoteMaxRunes {
		t.Fatalf("备注上限不一致: finance 绑定 max=%d vs chat %d", got, expenseNoteMaxRunes)
	}
}
