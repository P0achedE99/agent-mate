package stats

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fixedNow 固定的「现在」：2026-03-15 10:30 +08:00，避免真实时钟造成
// 缺省区间断言在月初月末翻车。
var fixedNow = time.Date(2026, 3, 15, 10, 30, 0, 0, cst)

// tok 是构造 token 指针的小工具。
func tok(v int64) *int64 { return &v }

// nopLogger 返回测试用的静默 logger。
func nopLogger() zerolog.Logger { return zerolog.Nop() }

// fakeStore 记录取数参数，返回预置的聚合结果。
type fakeStore struct {
	rng    usagex.UsageRange
	totals usagex.TokenTotals
	biz    []usagex.BizUsage
	prov   []usagex.ProviderUsage
	day    []usagex.DayUsage
	model  []usagex.ModelUsage
	err    error
}

func (f *fakeStore) Totals(_ context.Context, rng usagex.UsageRange) (usagex.TokenTotals, error) {
	f.rng = rng
	if f.err != nil {
		return usagex.TokenTotals{}, f.err
	}
	return f.totals, nil
}

func (f *fakeStore) ByBusinessType(_ context.Context, rng usagex.UsageRange) ([]usagex.BizUsage, error) {
	f.rng = rng
	if f.err != nil {
		return nil, f.err
	}
	return f.biz, nil
}

func (f *fakeStore) ByProvider(_ context.Context, rng usagex.UsageRange) ([]usagex.ProviderUsage, error) {
	f.rng = rng
	if f.err != nil {
		return nil, f.err
	}
	return f.prov, nil
}

func (f *fakeStore) ByDay(_ context.Context, rng usagex.UsageRange) ([]usagex.DayUsage, error) {
	f.rng = rng
	if f.err != nil {
		return nil, f.err
	}
	return f.day, nil
}

func (f *fakeStore) ByModel(_ context.Context, rng usagex.UsageRange) ([]usagex.ModelUsage, error) {
	f.rng = rng
	if f.err != nil {
		return nil, f.err
	}
	return f.model, nil
}

// fakeLister 按页号返回预置渠道，记录每次翻页的页号。
type fakeLister struct {
	pages      map[int][]ProviderRef
	total      int64
	pagesAsked []int
	err        error
}

func (f *fakeLister) List(_ context.Context, _ string, page, _ int) ([]ProviderRef, int64, error) {
	if f.err != nil {
		return nil, 0, f.err
	}
	f.pagesAsked = append(f.pagesAsked, page)
	return f.pages[page], f.total, nil
}

func newTestService(st *fakeStore, pl ProviderLister) *Service {
	svc := NewService(st, pl, nopLogger())
	svc.now = func() time.Time { return fixedNow }
	return svc
}

// ---- resolveRange：缺省值、格式、顺序、跨度 ----

func TestResolveRangeDefaults(t *testing.T) {
	start, end, err := resolveRange("", "", fixedNow)
	if err != nil {
		t.Fatalf("缺省区间不应报错: %v", err)
	}
	// 本月 1 日零点（UTC+8）
	wantStart := time.Date(2026, 3, 1, 0, 0, 0, 0, cst)
	if !start.Equal(wantStart) {
		t.Fatalf("start 缺省应为本月 1 日零点，得到 %v", start.UTC())
	}
	// end 缺省今天，区间右端开（今天次日零点）
	wantEnd := time.Date(2026, 3, 16, 0, 0, 0, 0, cst)
	if !end.Equal(wantEnd) {
		t.Fatalf("end 缺省应为今天次日零点（不含），得到 %v", end.UTC())
	}
}

func TestResolveRangeExplicitCSTBoundary(t *testing.T) {
	start, end, err := resolveRange("2026-01-01", "2026-01-31", fixedNow)
	if err != nil {
		t.Fatalf("合法区间不应报错: %v", err)
	}
	// UTC+8 的 2026-01-01 00:00 = 2025-12-31 16:00 UTC
	if got := start.UTC(); got != time.Date(2025, 12, 31, 16, 0, 0, 0, time.UTC) {
		t.Fatalf("start 应为 UTC+8 零点，得到 %v", got)
	}
	// 含端语义：end_date 次日零点（不含），2026-01-31 全天都算
	if got := end.UTC(); got != time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC) {
		t.Fatalf("end 应为 end_date 次日零点（不含），得到 %v", got)
	}
}

func TestResolveRangeInvalid(t *testing.T) {
	cases := []struct {
		name      string
		start     string
		end       string
		wantCode  int
		wantField string
	}{
		{"起始日期格式错", "2026-13-01", "", 11900, "start_date"},
		{"结束日期格式错", "", "2026-1-1", 11900, "end_date"},
		{"起始晚于结束", "2026-02-10", "2026-02-01", 11901, "start_date"},
		{"跨度超上限", "2026-01-01", "2027-01-02", 11902, "start_date"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := resolveRange(c.start, c.end, fixedNow)
			if err == nil {
				t.Fatal("应返回 422 错误")
			}
			be := errs.From(err)
			if be.HTTP != 422 || be.Code != c.wantCode {
				t.Fatalf("应 422/业务码 %d，得到 %d/%d", c.wantCode, be.HTTP, be.Code)
			}
			if !strings.Contains(be.UserMsg, c.wantField) {
				t.Fatalf("错误信息应指出参数名 %s，得到 %q", c.wantField, be.UserMsg)
			}
		})
	}
}

func TestResolveRangeFullLeapYearAllowed(t *testing.T) {
	// 2024 是闰年：整年 366 天（含两端）应可选
	if _, _, err := resolveRange("2024-01-01", "2024-12-31", fixedNow); err != nil {
		t.Fatalf("闰年整年应可选: %v", err)
	}
}

// ---- Summary：聚合结果的组装 ----

func TestSummaryComposesGroups(t *testing.T) {
	st := &fakeStore{
		totals: usagex.TokenTotals{InputTokens: 1200, OutputTokens: 300, Cost: "1.230000"},
		biz: []usagex.BizUsage{
			{BusinessType: "asr", Calls: 2, Tokens: nil, Cost: "0.060000"},
			{BusinessType: "chat", Calls: 3, Tokens: tok(1500), Cost: "1.170000"},
		},
		prov: []usagex.ProviderUsage{
			{ProviderID: "p1", Calls: 4, Tokens: tok(1500), Cost: "1.170000"},
			{ProviderID: "", Calls: 2, Cost: "0.060000"},
		},
	}
	pl := &fakeLister{pages: map[int][]ProviderRef{1: {{ID: "p1", Name: "硅基流动"}}}, total: 1}
	svc := newTestService(st, pl)

	data, err := svc.Summary(context.Background(), "u1", "2026-03-01", "2026-03-10")
	if err != nil {
		t.Fatalf("Summary 不应报错: %v", err)
	}
	// 查询区间含端：2026-03-10 全天都要算进去
	if st.rng.End != time.Date(2026, 3, 11, 0, 0, 0, 0, cst) {
		t.Fatalf("查询右端应为 end_date 次日零点，得到 %v", st.rng.End.UTC())
	}
	if st.rng.UserID != "u1" {
		t.Fatalf("查询必须带用户条件，得到 %q", st.rng.UserID)
	}
	if data.TotalInputTokens != 1200 || data.TotalOutputTokens != 300 {
		t.Fatalf("token 合计不对: %+v", data)
	}
	if data.TotalCost != "1.23" {
		t.Fatalf("费用应去尾零，得到 %q", data.TotalCost)
	}
	if data.StartDate != "2026-03-01" || data.EndDate != "2026-03-10" {
		t.Fatalf("回显日期不对: %s ~ %s", data.StartDate, data.EndDate)
	}
	// 不计 token 的业务类型 tokens 为 null；渠道名称已映射
	if data.ByBusinessType[0].Tokens != nil ||
		data.ByBusinessType[1].Tokens == nil || *data.ByBusinessType[1].Tokens != 1500 {
		t.Fatalf("业务分组 token 可空语义不对: %+v", data.ByBusinessType)
	}
	if data.ByProvider[0].ProviderName != "硅基流动" || data.ByProvider[1].ProviderName != nameNoChannel {
		t.Fatalf("渠道名称映射不对: %+v", data.ByProvider)
	}
	// 渠道 tokens 透传：只承载 token 业务非空、无 token 业务为 null
	if data.ByProvider[0].Tokens == nil || *data.ByProvider[0].Tokens != 1500 ||
		data.ByProvider[1].Tokens != nil {
		t.Fatalf("渠道分组 token 可空语义不对: %+v", data.ByProvider)
	}
}

func TestSummaryEmptyGroupsAreEmptyArrays(t *testing.T) {
	svc := newTestService(&fakeStore{}, nil)
	data, err := svc.Summary(context.Background(), "u1", "", "")
	if err != nil {
		t.Fatalf("Summary 不应报错: %v", err)
	}
	if data.ByBusinessType == nil || data.ByProvider == nil || data.ByModel == nil {
		t.Fatal("空结果应是空数组而不是 null")
	}
	if len(data.ByBusinessType) != 0 || len(data.ByProvider) != 0 || len(data.ByModel) != 0 {
		t.Fatalf("无记录时分组应为空数组: %+v", data)
	}
	if data.TotalCost != "0" {
		t.Fatalf("无记录时费用应为 0，得到 %q", data.TotalCost)
	}
}

func TestSummaryByDayFillsEmptyDays(t *testing.T) {
	// 区间 2026-03-01 ~ 2026-03-10 共 10 天，只有 3 月 3 日有用量
	// （整日只有搜索，tokens 应为 null），其余 9 天补零。
	st := &fakeStore{day: []usagex.DayUsage{
		{Date: "2026-03-03", Calls: 2, Tokens: nil, Cost: "0.040000"},
	}}
	svc := newTestService(st, nil)
	data, err := svc.Summary(context.Background(), "u1", "2026-03-01", "2026-03-10")
	if err != nil {
		t.Fatalf("Summary 不应报错: %v", err)
	}
	if len(data.ByDay) != 10 {
		t.Fatalf("by_day 应覆盖整个区间 10 天，得到 %d：%+v", len(data.ByDay), data.ByDay)
	}
	if data.ByDay[0].Date != "2026-03-01" || data.ByDay[9].Date != "2026-03-10" {
		t.Fatalf("by_day 首尾日期不对：%+v %+v", data.ByDay[0], data.ByDay[9])
	}
	for i, d := range data.ByDay {
		if d.Date == "2026-03-03" {
			if d.Calls != 2 || d.Tokens != nil || d.Cost != "0.04" {
				t.Fatalf("3 月 3 日分组不对：%+v", d)
			}
			continue
		}
		if d.Calls != 0 || d.Tokens != nil || d.Cost != "0" {
			t.Fatalf("第 %d 天（%s）应补零，得到 %+v", i, d.Date, d)
		}
	}
}

func TestSummaryByDayDropsOutOfRangeRows(t *testing.T) {
	// 读查询按区间过滤，理论上不会给出区间外的日子；这里用假 store 直接
	// 塞一条区间外的行，验证补零循环不会把它收进来（防御性）。
	st := &fakeStore{day: []usagex.DayUsage{
		{Date: "2026-03-02", Calls: 1, Tokens: tok(370), Cost: "0.012000"},
	}}
	svc := newTestService(st, nil)
	data, err := svc.Summary(context.Background(), "u1", "2026-03-01", "2026-03-01")
	if err != nil {
		t.Fatalf("Summary 不应报错: %v", err)
	}
	if len(data.ByDay) != 1 || data.ByDay[0].Date != "2026-03-01" || data.ByDay[0].Calls != 0 {
		t.Fatalf("单日区间应只有 3 月 1 日且补零，得到 %+v", data.ByDay)
	}
}

func TestSummaryByDayFullLeapYear(t *testing.T) {
	// 上限 366 天：by_day 补零序列与区间等长，不越界
	svc := newTestService(&fakeStore{}, nil)
	data, err := svc.Summary(context.Background(), "u1", "2024-01-01", "2024-12-31")
	if err != nil {
		t.Fatalf("Summary 不应报错: %v", err)
	}
	if len(data.ByDay) != 366 {
		t.Fatalf("闰年整年 by_day 应有 366 个元素，得到 %d", len(data.ByDay))
	}
}

func TestSummaryByModelMapping(t *testing.T) {
	// 顺序与分组由读查询给定（费用降序），服务层只做透传与费用规范化；
	// model 空串的组（语音/搜索类）原样保留
	st := &fakeStore{model: []usagex.ModelUsage{
		{Model: "deepseek-chat", BusinessType: "chat", Calls: 3, Tokens: tok(1500), Cost: "1.170000"},
		{Model: "text-embedding-v3", BusinessType: "embedding", Calls: 1, Tokens: tok(80), Cost: "0.001000"},
		{Model: "", BusinessType: "asr", Calls: 2, Tokens: nil, Cost: "0.060000"},
	}}
	svc := newTestService(st, nil)
	data, err := svc.Summary(context.Background(), "u1", "2026-03-01", "2026-03-10")
	if err != nil {
		t.Fatalf("Summary 不应报错: %v", err)
	}
	if len(data.ByModel) != 3 {
		t.Fatalf("by_model 应有 3 组：%+v", data.ByModel)
	}
	if data.ByModel[0].Model != "deepseek-chat" || data.ByModel[0].Cost != "1.17" ||
		data.ByModel[0].Tokens == nil || *data.ByModel[0].Tokens != 1500 {
		t.Fatalf("by_model 第 1 组不对：%+v", data.ByModel[0])
	}
	if data.ByModel[1].Model != "text-embedding-v3" || data.ByModel[1].BusinessType != "embedding" {
		t.Fatalf("by_model 第 2 组不对：%+v", data.ByModel[1])
	}
	if data.ByModel[2].Model != "" || data.ByModel[2].Tokens != nil || data.ByModel[2].Cost != "0.06" {
		t.Fatalf("model 为空的组应原样归为一组且 tokens 为 null：%+v", data.ByModel[2])
	}
}

func TestSummaryUnknownProviderFallsBack(t *testing.T) {
	st := &fakeStore{prov: []usagex.ProviderUsage{{ProviderID: "gone", Calls: 1, Cost: "0"}}}
	svc := newTestService(st, &fakeLister{pages: map[int][]ProviderRef{}, total: 0})
	data, err := svc.Summary(context.Background(), "u1", "", "")
	if err != nil {
		t.Fatalf("Summary 不应报错: %v", err)
	}
	if data.ByProvider[0].ProviderName != nameUnknown {
		t.Fatalf("查不到的渠道应回退 %q，得到 %q", nameUnknown, data.ByProvider[0].ProviderName)
	}
}

func TestSummaryProviderPagination(t *testing.T) {
	// 总数 250、每页 100：第 1 页后 100<250 还要翻，第 3 页后 300>=250 停
	pl := &fakeLister{
		pages: map[int][]ProviderRef{
			1: {{ID: "p1", Name: "渠道一"}},
			2: {{ID: "p2", Name: "渠道二"}},
			3: {{ID: "p3", Name: "渠道三"}},
		},
		total: 250,
	}
	svc := newTestService(&fakeStore{}, pl)
	if _, err := svc.Summary(context.Background(), "u1", "", ""); err != nil {
		t.Fatalf("Summary 不应报错: %v", err)
	}
	if len(pl.pagesAsked) != 3 {
		t.Fatalf("总数 250、每页 100 应翻 3 页，得到 %v", pl.pagesAsked)
	}
}

func TestSummaryStoreErrorIsInternal(t *testing.T) {
	svc := newTestService(&fakeStore{err: errors.New("db down")}, nil)
	_, err := svc.Summary(context.Background(), "u1", "", "")
	if be := errs.From(err); be.Code != errs.CodeInternal {
		t.Fatalf("存储错误应归一为内部错误，得到 %d", be.Code)
	}
}

func TestSummaryListerErrorIsInternal(t *testing.T) {
	svc := newTestService(&fakeStore{}, &fakeLister{err: errors.New("list failed")})
	_, err := svc.Summary(context.Background(), "u1", "", "")
	if be := errs.From(err); be.Code != errs.CodeInternal {
		t.Fatalf("渠道清单失败应归一为内部错误，得到 %d", be.Code)
	}
}

// ---- normalizeCost ----

func TestNormalizeCost(t *testing.T) {
	cases := []struct{ in, want string }{
		{"3.500000", "3.5"},
		{"12.000000", "12"},
		{"0.000000", "0"},
		{"0.123456", "0.123456"},
		{"7", "7"},
		{"", "0"},
	}
	for _, c := range cases {
		if got := normalizeCost(c.in); got != c.want {
			t.Fatalf("normalizeCost(%q)=%q，want %q", c.in, got, c.want)
		}
	}
}
