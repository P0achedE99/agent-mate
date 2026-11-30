// profile.go 是使用画像（GET /usage/profile）：会话模块经窄接口提供 messages
// 的聚合（本模块不直接读 chat 的表），智能体名称经智能体模块的 service 批量
// 补齐。时间口径与用量统计一致：UTC+8 日历日，区间含头含尾（end 取次日
// 零点的半开区间去查）。热力图、时段、星期、连续活跃天数在 Go 里按已知
// 的补零序列推算，纯函数集中在文件尾部，边界都有表驱动用例。
package stats

import (
	"context"
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 使用画像的参数错误码（422）：11900-11902 已被用量统计的日期参数占用。
var errInvalidDays = errs.New(11903, http.StatusUnprocessableEntity, "days 只支持 7、30、90")

// ChatProfileUsage 是会话模块聚合结果在本模块视角的投影（注册文件的适配器
// 从 chat.ProfileUsage 换算而来，本包因此不导入 chat 包）。
type ChatProfileUsage struct {
	Totals  ChatProfileTotals
	ByDay   []ChatProfileDayCount
	ByHour  []ChatProfileHourCount
	ByAgent []ChatProfileAgentCount
}

// ChatProfileTotals 区间合计。
type ChatProfileTotals struct {
	UserMessages      int64
	AssistantMessages int64
	Conversations     int64
	ProactiveMessages int64
	ToolCalls         int64
}

// ChatProfileDayCount 按日（UTC+8 日历日）聚合的一行；没有消息的日子不出现在
// 结果里，补零在本模块做。
type ChatProfileDayCount struct {
	Day   string
	Count int64
}

// ChatProfileHourCount 按小时（UTC+8，0-23）聚合的一行。
type ChatProfileHourCount struct {
	Hour  int
	Count int64
}

// ChatProfileAgentCount 按智能体聚合的一行（按消息数降序，最多 10 条）。
type ChatProfileAgentCount struct {
	AgentID       string
	Messages      int64
	Conversations int64
}

// ChatUsageStats 会话模块提供的窄接口：按用户与半开时间区间聚合消息画像。
// chat.Service 实现它，由注册文件适配注入；未接线时 Profile 返回内部错误。
type ChatUsageStats interface {
	ProfileUsage(ctx context.Context, userID string, start, end time.Time) (ChatProfileUsage, error)
}

// AgentNameRef 智能体名称的映射单元（含内置标记，常用智能体列表要区分
// 内置口径）。
type AgentNameRef struct {
	ID      string
	Name    string
	Builtin bool
}

// AgentNamer 智能体模块的批量取名窄接口：只取当前用户自己的智能体（自建的
// 做归属校验），内置智能体的名称也要能显示。agents.Service 满足它，由注册
// 文件适配注入；未接线时名称回退占位文案。
type AgentNamer interface {
	Names(ctx context.Context, userID string, agentIDs []string) ([]AgentNameRef, error)
}

// profileUnknownAgent 查不到名称的智能体（已删除等）的占位文案。
const profileUnknownAgent = "未知智能体"

// 使用画像允许的时间跨度（天）；契约只开放三档，取值外的 days 一律 422。
var profileDaysAllowed = map[int]bool{7: true, 30: true, 90: true}

// SetChat 注入会话画像网关（注册文件装配时调用）。
func (s *Service) SetChat(g ChatUsageStats) { s.chat = g }

// SetAgentNames 注入智能体取名网关（注册文件装配时调用）。
func (s *Service) SetAgentNames(g AgentNamer) { s.agents = g }

// Profile 使用画像：当前用户在最近 days 天（含今天，UTC+8 日历日）的活跃
// 热力图、时段 / 星期分布、常用智能体与连续活跃天数。聚合全部带 user_id
// 条件，用户 ID 只取自令牌身份。
func (s *Service) Profile(ctx context.Context, userID, daysRaw string) (*UsageProfileData, error) {
	days, err := parseProfileDays(daysRaw)
	if err != nil {
		return nil, err
	}
	if s.chat == nil {
		return nil, errs.ErrInternal.WithDetail("会话画像网关未接线")
	}
	start, end := profileRange(days, s.now().In(cst))
	raw, err := s.chat.ProfileUsage(ctx, userID, start, end)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("聚合使用画像失败: " + err.Error())
	}

	heatmap := fillProfileDays(start, end, raw.ByDay)
	data := &UsageProfileData{
		Range: ProfileRange{
			StartDate: heatmap[0].Date,
			EndDate:   heatmap[len(heatmap)-1].Date,
		},
		Totals: ProfileTotals{
			UserMessages:      raw.Totals.UserMessages,
			AssistantMessages: raw.Totals.AssistantMessages,
			Conversations:     raw.Totals.Conversations,
			ProactiveMessages: raw.Totals.ProactiveMessages,
			ToolCalls:         raw.Totals.ToolCalls,
		},
		Heatmap:    heatmap,
		ByHour:     fillProfileHours(raw.ByHour),
		ByWeekday:  profileWeekdays(heatmap),
		Streak:     profileStreak(heatmap),
		BusiestDay: profileBusiest(heatmap),
	}
	data.TopAgents, err = s.profileAgents(ctx, userID, raw.ByAgent)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// profileAgents 给常用智能体补名称与内置标记。名称是响应的一部分，取名
// 失败按内部错误处理（静默降级会让「智能体全变未知」无声无息）。
func (s *Service) profileAgents(ctx context.Context, userID string, rows []ChatProfileAgentCount) ([]ProfileAgent, error) {
	out := make([]ProfileAgent, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	names := make(map[string]AgentNameRef, len(rows))
	if s.agents != nil {
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.AgentID)
		}
		refs, err := s.agents.Names(ctx, userID, ids)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("查询智能体名称失败: " + err.Error())
		}
		for _, r := range refs {
			names[r.ID] = r
		}
	}
	for _, r := range rows {
		agent := ProfileAgent{
			ID:            r.AgentID,
			Name:          profileUnknownAgent,
			IsBuiltin:     false,
			Messages:      r.Messages,
			Conversations: r.Conversations,
		}
		if ref, ok := names[r.AgentID]; ok {
			agent.Name = ref.Name
			agent.IsBuiltin = ref.Builtin
		}
		out = append(out, agent)
	}
	return out, nil
}

// ---- 契约形状 ----

// ProfileRange 统计区间的起止日期（UTC+8 日历日，含两端）。
type ProfileRange struct {
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
}

// ProfileTotals 区间合计：分角色的消息数、涉及会话数、主动消息数（系统
// 插入的提醒 / 自动化 / 任务汇报等）与工具调用次数。
type ProfileTotals struct {
	UserMessages      int64 `json:"user_messages"`
	AssistantMessages int64 `json:"assistant_messages"`
	Conversations     int64 `json:"conversations"`
	ProactiveMessages int64 `json:"proactive_messages"`
	ToolCalls         int64 `json:"tool_calls"`
}

// ProfileDayCount 热力图的一天：区间内没有消息的日子补零，序列连续。
type ProfileDayCount struct {
	Date  string `json:"date"`
	Count int64  `json:"count"`
}

// ProfileHourCount 一个小时桶（0-23 点，UTC+8）的消息数，恒 24 个元素。
type ProfileHourCount struct {
	Hour  int   `json:"hour"`
	Count int64 `json:"count"`
}

// ProfileWeekdayCount 一周分布的一天：1=周一 … 7=周日（ISO 星期序），
// 恒 7 个元素。
type ProfileWeekdayCount struct {
	Weekday int   `json:"weekday"`
	Count   int64 `json:"count"`
}

// ProfileAgent 常用智能体榜单的一行（按消息数降序，最多 10 个）。
type ProfileAgent struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	IsBuiltin     bool   `json:"is_builtin"`
	Messages      int64  `json:"messages"`
	Conversations int64  `json:"conversations"`
}

// ProfileStreak 连续活跃天数：Current 是截止今天或昨天的连续活跃天数
// （今天还没发消息不算断签，GitHub 贡献图同款口径），Longest 是区间内
// 最长的连续活跃天数。
type ProfileStreak struct {
	Current int `json:"current"`
	Longest int `json:"longest"`
}

// ProfileBusiestDay 区间内消息最多的一天；区间内没有任何消息时为 null。
type ProfileBusiestDay struct {
	Date  string `json:"date"`
	Count int64  `json:"count"`
}

// UsageProfileData 对应契约 UsageProfile：当前用户的使用画像。
type UsageProfileData struct {
	Range      ProfileRange          `json:"range"`
	Totals     ProfileTotals         `json:"totals"`
	Heatmap    []ProfileDayCount     `json:"heatmap"`
	ByHour     []ProfileHourCount    `json:"by_hour"`
	ByWeekday  []ProfileWeekdayCount `json:"by_weekday"`
	TopAgents  []ProfileAgent        `json:"top_agents"`
	Streak     ProfileStreak         `json:"streak"`
	BusiestDay *ProfileBusiestDay    `json:"busiest_day"`
}

// ---- 纯函数（表驱动用例覆盖） ----

// parseProfileDays 校验 days 取值：空串按缺省 30，只认 7 / 30 / 90，
// 其余（含非数字与超长数字串）返回 422。
func parseProfileDays(raw string) (int, error) {
	if raw == "" {
		return 30, nil
	}
	if len(raw) > 3 {
		return 0, errInvalidDays
	}
	days := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0, errInvalidDays
		}
		days = days*10 + int(c-'0')
	}
	if !profileDaysAllowed[days] {
		return 0, errInvalidDays
	}
	return days, nil
}

// profileRange 返回最近 days 天（含今天）的半开查询区间 [start, end)：
// 两端都是该日 UTC+8 零点对应的绝对时刻，与用量统计的日界一致。
func profileRange(days int, now time.Time) (time.Time, time.Time) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, cst)
	end := today.AddDate(0, 0, 1)
	start := today.AddDate(0, 0, -(days - 1))
	return start, end
}

// fillProfileDays 把按日聚合并成覆盖整个区间的连续序列：没有消息的日子补
// 零，前端画热力图不用自己找空洞。start 含、end 不含，日期与分桶都按
// UTC+8。days 序列里的非法日期（区间外）原样忽略。
func fillProfileDays(start, end time.Time, days []ChatProfileDayCount) []ProfileDayCount {
	byDay := make(map[string]int64, len(days))
	for _, r := range days {
		byDay[r.Day] = r.Count
	}
	out := make([]ProfileDayCount, 0, int(end.Sub(start).Hours()/24)+1)
	for day := start; day.Before(end); day = day.AddDate(0, 0, 1) {
		key := day.Format("2006-01-02")
		if count, ok := byDay[key]; ok {
			out = append(out, ProfileDayCount{Date: key, Count: count})
			continue
		}
		out = append(out, ProfileDayCount{Date: key, Count: 0})
	}
	return out
}

// fillProfileHours 把按小时聚合并成恒 24 个元素的序列（0-23 点按序，没有
// 消息的小时补零）。区间外的小时与重复桶按防御性规则忽略。
func fillProfileHours(hours []ChatProfileHourCount) []ProfileHourCount {
	byHour := make(map[int]int64, len(hours))
	for _, r := range hours {
		if r.Hour < 0 || r.Hour > 23 {
			continue
		}
		byHour[r.Hour] = r.Count
	}
	out := make([]ProfileHourCount, 24)
	for hour := 0; hour < 24; hour++ {
		out[hour] = ProfileHourCount{Hour: hour, Count: byHour[hour]}
	}
	return out
}

// profileWeekdays 把补零后的按日序列折算成一周分布（ISO 星期序，1=周一 …
// 7=周日）：区间可能不足整周，按日累加而不是依赖 SQL 分组。
func profileWeekdays(days []ProfileDayCount) []ProfileWeekdayCount {
	counts := make([]int64, 7)
	for _, d := range days {
		day, err := time.ParseInLocation("2006-01-02", d.Date, cst)
		if err != nil {
			continue
		}
		iso := int(day.Weekday()+6)%7 + 1 // 周日=0 → 7，周一=1 → 1
		counts[iso-1] += d.Count
	}
	out := make([]ProfileWeekdayCount, 7)
	for i, count := range counts {
		out[i] = ProfileWeekdayCount{Weekday: i + 1, Count: count}
	}
	return out
}

// profileStreak 从补零后的按日序列算连续活跃天数：
//   - Longest：区间内最长的连续 count>0 天数；
//   - Current：截止区间末尾（今天）的连续活跃天数；今天还没发消息时回看
//     一天（昨天的连续活跃仍在计），昨天也没有则归零。一天都不活跃返回 0。
func profileStreak(days []ProfileDayCount) ProfileStreak {
	longest, run := 0, 0
	for _, d := range days {
		if d.Count > 0 {
			run++
			if run > longest {
				longest = run
			}
			continue
		}
		run = 0
	}
	current := 0
	i := len(days) - 1
	if i >= 0 && days[i].Count == 0 {
		i-- // 今天还没发消息：昨天的连续活跃仍然在计
	}
	for ; i >= 0 && days[i].Count > 0; i-- {
		current++
	}
	return ProfileStreak{Current: current, Longest: longest}
}

// profileBusiest 取区间内消息最多的一天；并列取最早的一天，整段区间没有
// 任何消息时返回 nil（契约约定 busiest_day 可空）。
func profileBusiest(days []ProfileDayCount) *ProfileBusiestDay {
	var best *ProfileBusiestDay
	for i := range days {
		d := days[i]
		if d.Count <= 0 {
			continue
		}
		if best == nil || d.Count > best.Count {
			best = &ProfileBusiestDay{Date: d.Date, Count: d.Count}
		}
	}
	return best
}
