package stats

// 使用画像的单测：纯函数表驱动（补零、时段 / 星期、连续活跃、最活跃一天、
// days 校验）、服务层组装（跨模块网关的换算与用户隔离）、HTTP 层参数校验。
// 会话画像网关与取名网关都用假实现，不连库。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeChatGW 记录取数参数（用户隔离断言用），返回预置的聚合结果。
type fakeChatGW struct {
	userID     string
	start, end time.Time
	usage      ChatProfileUsage
	err        error
	calls      int
}

func (f *fakeChatGW) ProfileUsage(_ context.Context, userID string, start, end time.Time) (ChatProfileUsage, error) {
	f.calls++
	f.userID = userID
	f.start, f.end = start, end
	if f.err != nil {
		return ChatProfileUsage{}, f.err
	}
	return f.usage, nil
}

// fakeAgentNamer 记录入参，返回预置的名称映射。
type fakeAgentNamer struct {
	askedIDs []string
	askedBy  string
	refs     []AgentNameRef
	err      error
}

func (f *fakeAgentNamer) Names(_ context.Context, userID string, agentIDs []string) ([]AgentNameRef, error) {
	f.askedBy = userID
	f.askedIDs = agentIDs
	if f.err != nil {
		return nil, f.err
	}
	return f.refs, nil
}

// newProfileService 组装带假网关与固定时钟的画像服务。
func newProfileService(chat ChatUsageStats, namer AgentNamer) *Service {
	svc := NewService(&fakeStore{}, nil, nopLogger())
	svc.SetChat(chat)
	svc.SetAgentNames(namer)
	svc.now = func() time.Time { return fixedNow }
	return svc
}

// ---- parseProfileDays ----

func TestParseProfileDays(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    int
		wantErr bool
	}{
		{"空串缺省 30", "", 30, false},
		{"7 天", "7", 7, false},
		{"30 天", "30", 30, false},
		{"90 天", "90", 90, false},
		{"非法取值", "15", 0, true},
		{"非数字", "abc", 0, true},
		{"负数（带符号）", "-7", 0, true},
		{"空格混入", " 7", 0, true},
		{"超长数字串", "123456", 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseProfileDays(c.raw)
			if c.wantErr {
				if err == nil {
					t.Fatalf("应返回 422 错误，得到 %d", got)
				}
				if be := errs.From(err); be.HTTP != http.StatusUnprocessableEntity || be.Code != 11903 {
					t.Fatalf("应 422/11903，得到 %d/%d", be.HTTP, be.Code)
				}
				return
			}
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			if got != c.want {
				t.Fatalf("want %d，得到 %d", c.want, got)
			}
		})
	}
}

// ---- profileRange：区间含头含尾、UTC+8 日界 ----

func TestProfileRange(t *testing.T) {
	start, end := profileRange(30, fixedNow)
	// 2026-03-15 为界：30 天窗口起点 2026-02-14（含 3 月 15 日共 30 天）
	if got := start.Format("2006-01-02"); got != "2026-02-14" {
		t.Fatalf("start 应为 2026-02-14，得到 %s", got)
	}
	if got := end.Format("2006-01-02"); got != "2026-03-16" {
		t.Fatalf("end 应为 2026-03-16（今天次日零点，不含），得到 %s", got)
	}
	// UTC+8 零点 = 前一日 16:00 UTC
	if start.UTC() != time.Date(2026, 2, 13, 16, 0, 0, 0, time.UTC) {
		t.Fatalf("start 应为 UTC+8 零点，得到 %v", start.UTC())
	}
}

// ---- fillProfileDays：补零、跨月 / 跨年 ----

func TestFillProfileDaysZeroFill(t *testing.T) {
	start := time.Date(2026, 1, 30, 0, 0, 0, 0, cst)
	end := time.Date(2026, 2, 3, 0, 0, 0, 0, cst)
	got := fillProfileDays(start, end, []ChatProfileDayCount{
		{Day: "2026-01-31", Count: 3},
		{Day: "2026-02-01", Count: 5},
	})
	wantDates := []string{"2026-01-30", "2026-01-31", "2026-02-01", "2026-02-02"}
	if len(got) != len(wantDates) {
		t.Fatalf("跨月窗口应有 %d 天，得到 %d：%+v", len(wantDates), len(got), got)
	}
	for i, date := range wantDates {
		if got[i].Date != date {
			t.Fatalf("第 %d 天应为 %s，得到 %s", i, date, got[i].Date)
		}
	}
	if got[0].Count != 0 || got[1].Count != 3 || got[2].Count != 5 || got[3].Count != 0 {
		t.Fatalf("补零序列不对：%+v", got)
	}
}

func TestFillProfileDaysCrossYear(t *testing.T) {
	start := time.Date(2025, 12, 30, 0, 0, 0, 0, cst)
	end := time.Date(2026, 1, 2, 0, 0, 0, 0, cst)
	got := fillProfileDays(start, end, []ChatProfileDayCount{{Day: "2026-01-01", Count: 9}})
	// 2025-12-30、12-31、2026-01-01 共 3 天：元旦有 9 条，其余补零
	if len(got) != 3 || got[2].Date != "2026-01-01" || got[2].Count != 9 {
		t.Fatalf("跨年窗口补零不对：%+v", got)
	}
	if got[0].Count != 0 || got[1].Count != 0 {
		t.Fatalf("无消息的日子应补零：%+v", got)
	}
}

func TestFillProfileDaysIgnoresOutOfRangeRows(t *testing.T) {
	// 读查询按区间过滤，理论上不会给出区间外的日子；防御性忽略
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, cst)
	got := fillProfileDays(start, start.AddDate(0, 0, 1), []ChatProfileDayCount{
		{Day: "2026-02-28", Count: 99},
	})
	if len(got) != 1 || got[0].Count != 0 {
		t.Fatalf("区间外的行应被忽略：%+v", got)
	}
}

// ---- fillProfileHours：恒 24 桶、越界忽略 ----

func TestFillProfileHours(t *testing.T) {
	got := fillProfileHours([]ChatProfileHourCount{
		{Hour: 0, Count: 1},
		{Hour: 8, Count: 7},
		{Hour: 23, Count: 2},
	})
	if len(got) != 24 {
		t.Fatalf("应恒 24 个元素，得到 %d", len(got))
	}
	if got[0].Count != 1 || got[8].Count != 7 || got[23].Count != 2 {
		t.Fatalf("时段分桶不对：%+v", got)
	}
	for hour, bucket := range got {
		if bucket.Hour != hour {
			t.Fatalf("第 %d 个元素的 Hour 应为 %d：%+v", hour, hour, bucket)
		}
		if hour != 0 && hour != 8 && hour != 23 && bucket.Count != 0 {
			t.Fatalf("%d 点应补零：%+v", hour, bucket)
		}
	}
	if got := fillProfileHours([]ChatProfileHourCount{{Hour: 24, Count: 5}, {Hour: -1, Count: 5}}); got[0].Count != 0 || got[23].Count != 0 {
		t.Fatalf("越界小时桶应被忽略：%+v", got)
	}
}

// ---- profileWeekdays：ISO 星期序、跨年边界 ----

func day(date string, count int64) ProfileDayCount {
	return ProfileDayCount{Date: date, Count: count}
}

func TestProfileWeekdays(t *testing.T) {
	// 2026-03-09 是周一 … 2026-03-15 是周日
	got := profileWeekdays([]ProfileDayCount{
		day("2026-03-09", 1), // 周一
		day("2026-03-13", 2), // 周五
		day("2026-03-14", 3), // 周六
		day("2026-03-15", 4), // 周日
	})
	if len(got) != 7 {
		t.Fatalf("应恒 7 个元素，得到 %d", len(got))
	}
	for i, w := range got {
		if w.Weekday != i+1 {
			t.Fatalf("第 %d 个元素的 weekday 应为 %d：%+v", i, i+1, w)
		}
	}
	if got[0].Count != 1 || got[4].Count != 2 || got[5].Count != 3 || got[6].Count != 4 {
		t.Fatalf("星期分布不对：%+v", got)
	}
	if got[1].Count != 0 || got[2].Count != 0 || got[3].Count != 0 {
		t.Fatalf("无消息的星期应补零：%+v", got)
	}
}

func TestProfileWeekdaysWeekendBoundary(t *testing.T) {
	// 2025-12-28 是周日、2026-01-01 是周四：跨年的星期归属不能错位
	got := profileWeekdays([]ProfileDayCount{
		day("2025-12-28", 7), // 周日 → weekday 7
		day("2026-01-01", 4), // 周四 → weekday 4
	})
	if got[6].Weekday != 7 || got[6].Count != 7 {
		t.Fatalf("周日应落在 weekday=7：%+v", got[6])
	}
	if got[3].Weekday != 4 || got[3].Count != 4 {
		t.Fatalf("周四应落在 weekday=4：%+v", got[3])
	}
}

// ---- profileStreak：当前与最长连续活跃 ----

func TestProfileStreak(t *testing.T) {
	cases := []struct {
		name        string
		days        []ProfileDayCount
		wantCurrent int
		wantLongest int
	}{
		{"全空", []ProfileDayCount{day("2026-03-14", 0), day("2026-03-15", 0)}, 0, 0},
		{"全部活跃", []ProfileDayCount{day("2026-03-13", 1), day("2026-03-14", 1), day("2026-03-15", 1)}, 3, 3},
		{"今天没发消息回看昨天", []ProfileDayCount{
			day("2026-03-11", 1), day("2026-03-12", 1), day("2026-03-13", 1), day("2026-03-14", 1), day("2026-03-15", 0),
		}, 4, 4},
		{"中间断签取最长", []ProfileDayCount{
			day("2026-03-10", 2), day("2026-03-11", 0), day("2026-03-12", 5), day("2026-03-13", 5), day("2026-03-14", 5), day("2026-03-15", 0),
		}, 3, 3},
		{"今天活跃昨天断签", []ProfileDayCount{
			day("2026-03-13", 0), day("2026-03-14", 0), day("2026-03-15", 9),
		}, 1, 1},
		{"最长在前当前在后", []ProfileDayCount{
			day("2026-03-08", 1), day("2026-03-09", 1), day("2026-03-10", 1), day("2026-03-11", 0),
			day("2026-03-14", 1), day("2026-03-15", 1),
		}, 2, 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := profileStreak(c.days)
			if got.Current != c.wantCurrent || got.Longest != c.wantLongest {
				t.Fatalf("want current=%d longest=%d，得到 %d/%d", c.wantCurrent, c.wantLongest, got.Current, got.Longest)
			}
		})
	}
}

// ---- profileBusiest ----

func TestProfileBusiest(t *testing.T) {
	if got := profileBusiest([]ProfileDayCount{day("2026-03-14", 0), day("2026-03-15", 0)}); got != nil {
		t.Fatalf("全零区间应返回 nil，得到 %+v", got)
	}
	got := profileBusiest([]ProfileDayCount{
		day("2026-03-13", 2), day("2026-03-14", 9), day("2026-03-15", 9),
	})
	// 并列取最早的一天
	if got == nil || got.Date != "2026-03-14" || got.Count != 9 {
		t.Fatalf("并列应取最早一天：%+v", got)
	}
}

// ---- Profile 服务层组装 ----

func profileUsageFixture() ChatProfileUsage {
	return ChatProfileUsage{
		Totals: ChatProfileTotals{
			UserMessages:      12,
			AssistantMessages: 20,
			Conversations:     5,
			ProactiveMessages: 3,
			ToolCalls:         8,
		},
		ByDay: []ChatProfileDayCount{
			{Day: "2026-03-15", Count: 6},
		},
		ByHour: []ChatProfileHourCount{{Hour: 9, Count: 6}},
		ByAgent: []ChatProfileAgentCount{
			{AgentID: "agent-1", Messages: 10, Conversations: 2},
			{AgentID: "agent-2", Messages: 6, Conversations: 1},
			{AgentID: "gone-agent", Messages: 4, Conversations: 1},
		},
	}
}

func TestProfileComposes(t *testing.T) {
	chat := &fakeChatGW{usage: profileUsageFixture()}
	namer := &fakeAgentNamer{refs: []AgentNameRef{
		{ID: "agent-1", Name: "通用助手", Builtin: true},
		{ID: "agent-2", Name: "翻译官", Builtin: false},
	}}
	svc := newProfileService(chat, namer)

	data, err := svc.Profile(context.Background(), "u1", "30")
	if err != nil {
		t.Fatalf("Profile 不应报错: %v", err)
	}
	// 网关收到的是令牌身份的用户与半开区间：30 天窗口 2026-02-14 ~ 2026-03-16
	if chat.userID != "u1" {
		t.Fatalf("查询必须带当前用户的 ID，得到 %q", chat.userID)
	}
	if chat.start.Format("2006-01-02") != "2026-02-14" || chat.end.Format("2006-01-02") != "2026-03-16" {
		t.Fatalf("查询区间不对：%s ~ %s", chat.start, chat.end)
	}
	if data.Range.StartDate != "2026-02-14" || data.Range.EndDate != "2026-03-15" {
		t.Fatalf("回显区间不对：%+v", data.Range)
	}
	if data.Totals.UserMessages != 12 || data.Totals.AssistantMessages != 20 ||
		data.Totals.Conversations != 5 || data.Totals.ProactiveMessages != 3 || data.Totals.ToolCalls != 8 {
		t.Fatalf("合计透传不对：%+v", data.Totals)
	}
	// 热力图 30 天全覆盖、末天有数、其余补零
	if len(data.Heatmap) != 30 || data.Heatmap[29].Date != "2026-03-15" || data.Heatmap[29].Count != 6 {
		t.Fatalf("热力图不对：len=%d last=%+v", len(data.Heatmap), data.Heatmap[len(data.Heatmap)-1])
	}
	if data.Heatmap[0].Count != 0 {
		t.Fatalf("无消息的日子应补零：%+v", data.Heatmap[0])
	}
	if len(data.ByHour) != 24 || data.ByHour[9].Count != 6 {
		t.Fatalf("时段分布不对：%+v", data.ByHour[9])
	}
	// 2026-03-15 是周日
	if data.ByWeekday[6].Weekday != 7 || data.ByWeekday[6].Count != 6 {
		t.Fatalf("一周分布不对：%+v", data.ByWeekday[6])
	}
	if data.Streak.Current != 1 || data.Streak.Longest != 1 {
		t.Fatalf("连续活跃不对：%+v", data.Streak)
	}
	if data.BusiestDay == nil || data.BusiestDay.Date != "2026-03-15" || data.BusiestDay.Count != 6 {
		t.Fatalf("最活跃一天不对：%+v", data.BusiestDay)
	}
	// 常用智能体：名称与内置标记已映射；查不到的回退占位文案
	if len(data.TopAgents) != 3 {
		t.Fatalf("常用智能体应有 3 行：%+v", data.TopAgents)
	}
	if a := data.TopAgents[0]; a.ID != "agent-1" || a.Name != "通用助手" || !a.IsBuiltin || a.Messages != 10 || a.Conversations != 2 {
		t.Fatalf("第 1 行不对：%+v", a)
	}
	if a := data.TopAgents[1]; a.Name != "翻译官" || a.IsBuiltin {
		t.Fatalf("第 2 行不对：%+v", a)
	}
	if a := data.TopAgents[2]; a.Name != profileUnknownAgent || a.IsBuiltin {
		t.Fatalf("查不到的智能体应回退占位文案：%+v", a)
	}
	// 取名网关只收到榜单里的 ID、带用户条件
	namerAsked := strings.Join(namer.askedIDs, ",")
	if !strings.Contains(namerAsked, "agent-1") || !strings.Contains(namerAsked, "gone-agent") {
		t.Fatalf("取名网关应收到榜单 ID：%v", namer.askedIDs)
	}
	if namer.askedBy != "u1" {
		t.Fatalf("取名必须带当前用户的 ID，得到 %q", namer.askedBy)
	}
}

func TestProfileEmptyRange(t *testing.T) {
	svc := newProfileService(&fakeChatGW{}, nil)
	data, err := svc.Profile(context.Background(), "u1", "7")
	if err != nil {
		t.Fatalf("Profile 不应报错: %v", err)
	}
	if len(data.Heatmap) != 7 || len(data.ByHour) != 24 || len(data.ByWeekday) != 7 {
		t.Fatalf("空数据也应返回完整序列：%+v", data)
	}
	if data.TopAgents == nil || len(data.TopAgents) != 0 {
		t.Fatalf("top_agents 应是空数组而不是 null：%+v", data.TopAgents)
	}
	if data.BusiestDay != nil {
		t.Fatalf("无消息时 busiest_day 应为 null：%+v", data.BusiestDay)
	}
	if data.Totals.UserMessages != 0 || data.Streak.Current != 0 || data.Streak.Longest != 0 {
		t.Fatalf("空数据的合计与连续活跃应为 0：%+v", data)
	}
}

func TestProfileDaysInvalidIs422(t *testing.T) {
	svc := newProfileService(&fakeChatGW{}, nil)
	_, err := svc.Profile(context.Background(), "u1", "15")
	be := errs.From(err)
	if be.HTTP != http.StatusUnprocessableEntity || be.Code != 11903 {
		t.Fatalf("非法 days 应 422/11903，得到 %d/%d", be.HTTP, be.Code)
	}
}

func TestProfileGatewayNotWired(t *testing.T) {
	svc := newProfileService(nil, nil)
	_, err := svc.Profile(context.Background(), "u1", "")
	if be := errs.From(err); be.Code != errs.CodeInternal {
		t.Fatalf("画像网关未接线应报内部错误，得到 %d", be.Code)
	}
}

func TestProfileGatewayErrorIsInternal(t *testing.T) {
	svc := newProfileService(&fakeChatGW{err: errors.New("db down")}, nil)
	_, err := svc.Profile(context.Background(), "u1", "")
	if be := errs.From(err); be.Code != errs.CodeInternal {
		t.Fatalf("聚合失败应归一为内部错误，得到 %d", be.Code)
	}
}

func TestProfileNamerErrorIsInternal(t *testing.T) {
	svc := newProfileService(&fakeChatGW{usage: profileUsageFixture()}, &fakeAgentNamer{err: errors.New("list failed")})
	_, err := svc.Profile(context.Background(), "u1", "")
	if be := errs.From(err); be.Code != errs.CodeInternal {
		t.Fatalf("取名失败应归一为内部错误，得到 %d", be.Code)
	}
}

// ---- HTTP 层：days 参数校验与登录态 ----

func TestHandlerProfileOK(t *testing.T) {
	chat := &fakeChatGW{usage: profileUsageFixture()}
	gin.SetMode(gin.TestMode)
	svc := newProfileService(chat, &fakeAgentNamer{})
	h := NewHandler(svc, okVerifier{userID: "u1"}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}

	for _, days := range []string{"", "7", "30", "90"} {
		qs := ""
		if days != "" {
			qs = "?days=" + days
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/profile"+qs, nil)
		req.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("days=%q 应 200，得到 %d：%s", days, w.Code, w.Body.String())
		}
	}
	// 网关最后一轮收到的是 90 天窗口（循环最后一个取值）：核对窗口起止
	if chat.start.Format("2006-01-02") != "2025-12-16" || chat.end.Format("2006-01-02") != "2026-03-16" {
		t.Fatalf("90 天窗口应为 2025-12-16 ~ 2026-03-16（不含），得到 %s ~ %s", chat.start, chat.end)
	}
	// 再发一次缺省请求：网关应收到 30 天窗口
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/profile", nil)
	req.Header.Set("Authorization", "Bearer token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if chat.start.Format("2006-01-02") != "2026-02-14" {
		t.Fatalf("缺省应为 30 天窗口，得到起点 %s", chat.start)
	}
}

func TestHandlerProfileInvalidDays(t *testing.T) {
	cases := []struct {
		name string
		days string
	}{
		{"非法取值", "15"},
		{"非数字", "abc"},
		{"超长", "30000"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			svc := newProfileService(&fakeChatGW{}, nil)
			h := NewHandler(svc, okVerifier{userID: "u1"}, nopLogger())
			r := gin.New()
			if err := h.Mount(r.Group("/api/v1")); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/profile?days="+c.days, nil)
			req.Header.Set("Authorization", "Bearer token")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != http.StatusUnprocessableEntity {
				t.Fatalf("应 422，得到 %d：%s", w.Code, w.Body.String())
			}
			body := w.Body.String()
			if !strings.Contains(body, "11903") || !strings.Contains(body, "days") {
				t.Fatalf("错误应带 11903 与参数名 days：%s", body)
			}
		})
	}
}

func TestHandlerProfileUnauthorized(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newProfileService(&fakeChatGW{}, nil)
	h := NewHandler(svc, denyVerifier{}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/profile", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，得到 %d", w.Code)
	}
}
