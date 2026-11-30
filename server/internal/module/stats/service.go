package stats

import (
	"context"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// cst 是统计用的固定时区（UTC+8）。用户在中国，契约又没写分桶时区，
// 就按 UTC+8 解释「本月 1 日」「今天」与日期边界；中国无夏令时，
// 固定偏移比加载 IANA 时区库更省事（Windows 上还不用内嵌 tzdata）。
var cst = time.FixedZone("UTC+8", 8*3600)

// ProviderLister 渠道清单的窄接口：只拿 ID 与名称做映射。
// providers.Service 满足它，由注册文件的适配器注入，stats 包因此不必
// 导入 providers 包（模块间只依赖接口的约定）。
type ProviderLister interface {
	List(ctx context.Context, userID string, page, pageSize int) ([]ProviderRef, int64, error)
}

// ProviderRef 渠道 ID 与名称的映射单元。
type ProviderRef struct {
	ID   string
	Name string
}

// 拉渠道清单翻页参数：单页 100、最多 100 页。渠道是用户手配的，
// 正常个位数；页数上限只是防呆，避免分页语义异常时转出死循环。
const (
	namePageSize  = 100
	maxNamePages  = 100
	nameUnknown   = "未知渠道"
	nameNoChannel = "无渠道"
)

// Service 用量统计的业务逻辑：参数校验、时间边界换算、分组组装。
type Service struct {
	st        store
	providers ProviderLister // 可为 nil：名称一律回退占位文案（部分单测）
	// chat / agents 是使用画像的跨模块网关（profile.go），经 SetChat /
	// SetAgentNames 注入；未接线时画像接口报内部错误 / 名称回退占位文案。
	chat   ChatUsageStats
	agents AgentNamer
	now    func() time.Time
	logger zerolog.Logger
}

// NewService 构造服务。providers 可为 nil。
func NewService(st store, providers ProviderLister, logger zerolog.Logger) *Service {
	return &Service{
		st:        st,
		providers: providers,
		now:       time.Now,
		logger:    logger.With().Str("module", "stats").Logger(),
	}
}

// Summary 汇总当前用户在 [start_date, end_date]（含两端，UTC+8 日历日）的
// 用量。两个日期可分别缺省：start_date 缺省为本月 1 日，end_date 缺省为
// 今天（契约约定）。所有查询都带 user_id 条件，用户 ID 只取自令牌身份。
func (s *Service) Summary(ctx context.Context, userID, startRaw, endRaw string) (*UsageSummaryData, error) {
	start, end, err := resolveRange(startRaw, endRaw, s.now())
	if err != nil {
		return nil, err
	}
	rng := usagex.UsageRange{UserID: userID, Start: start, End: end}

	totals, err := s.st.Totals(ctx, rng)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("汇总 token 与费用失败: " + err.Error())
	}
	bizRows, err := s.st.ByBusinessType(ctx, rng)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("按业务类型聚合失败: " + err.Error())
	}
	provRows, err := s.st.ByProvider(ctx, rng)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("按服务渠道聚合失败: " + err.Error())
	}
	dayRows, err := s.st.ByDay(ctx, rng)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("按日聚合失败: " + err.Error())
	}
	modelRows, err := s.st.ByModel(ctx, rng)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("按模型聚合失败: " + err.Error())
	}

	names, err := s.providerNames(ctx, userID)
	if err != nil {
		return nil, err
	}

	data := &UsageSummaryData{
		StartDate:         start.Format("2006-01-02"),
		EndDate:           end.AddDate(0, 0, -1).Format("2006-01-02"),
		TotalInputTokens:  totals.InputTokens,
		TotalOutputTokens: totals.OutputTokens,
		TotalCost:         normalizeCost(totals.Cost),
		BilledCalls:       totals.BilledCalls,
		UnbilledCalls:     totals.UnbilledCalls,
		ByBusinessType:    make([]UsageByBusinessType, 0, len(bizRows)),
		ByProvider:        make([]UsageByProvider, 0, len(provRows)),
		ByDay:             fillDays(start, end, dayRows),
		ByModel:           make([]UsageByModel, 0, len(modelRows)),
	}
	for _, r := range bizRows {
		data.ByBusinessType = append(data.ByBusinessType, UsageByBusinessType{
			BusinessType: r.BusinessType,
			Calls:        r.Calls,
			Tokens:       r.Tokens,
			Cost:         normalizeCost(r.Cost),
		})
	}
	for _, r := range provRows {
		data.ByProvider = append(data.ByProvider, UsageByProvider{
			ProviderID:   r.ProviderID,
			ProviderName: providerName(r.ProviderID, names),
			Calls:        r.Calls,
			Tokens:       r.Tokens,
			Cost:         normalizeCost(r.Cost),
		})
	}
	for _, r := range modelRows {
		data.ByModel = append(data.ByModel, UsageByModel{
			Model:        r.Model,
			BusinessType: r.BusinessType,
			Calls:        r.Calls,
			Tokens:       r.Tokens,
			Cost:         normalizeCost(r.Cost),
		})
	}
	return data, nil
}

// fillDays 把按日聚合并成覆盖整个查询区间的连续序列：没有用量的日子
// 补一条零值（calls=0、tokens=nil、cost="0"），前端画曲线不用自己找空洞。
// start 含、end 不含；日期与分桶都按 UTC+8，与读查询的 to_char 一致。
// 区间上限 366 天由入参校验保证，这里最多生成 366 个元素。
func fillDays(start, end time.Time, rows []usagex.DayUsage) []UsageByDay {
	byDay := make(map[string]usagex.DayUsage, len(rows))
	for _, r := range rows {
		byDay[r.Date] = r
	}
	out := make([]UsageByDay, 0, int(end.Sub(start).Hours()/24)+1)
	for day := start; day.Before(end); day = day.AddDate(0, 0, 1) {
		key := day.Format("2006-01-02")
		if r, ok := byDay[key]; ok {
			out = append(out, UsageByDay{Date: key, Calls: r.Calls, Tokens: r.Tokens, Cost: normalizeCost(r.Cost)})
			continue
		}
		out = append(out, UsageByDay{Date: key, Calls: 0, Tokens: nil, Cost: "0"})
	}
	return out
}

// providerNames 拉当前用户的渠道 ID→名称映射。渠道是用户自配资源，
// 清单很小，整表翻完即可；清单失败按内部错误处理（渠道数据是响应的
// 一部分，静默降级会让「渠道名全变未知」这种异常无声无息）。
func (s *Service) providerNames(ctx context.Context, userID string) (map[string]string, error) {
	names := make(map[string]string)
	if s.providers == nil {
		return names, nil
	}
	for page := 1; page <= maxNamePages; page++ {
		refs, total, err := s.providers.List(ctx, userID, page, namePageSize)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("查询渠道清单失败: " + err.Error())
		}
		for _, r := range refs {
			names[r.ID] = r.Name
		}
		if int64(page*namePageSize) >= total {
			break
		}
	}
	return names, nil
}

// providerName 补齐渠道名称。空渠道 ID（记录无渠道来源）与查不到的
// 渠道（已删除、或属于系统级来源）都回退占位文案，名称字段始终有值。
func providerName(providerID string, names map[string]string) string {
	if providerID == "" {
		return nameNoChannel
	}
	if name, ok := names[providerID]; ok && name != "" {
		return name
	}
	return nameUnknown
}

// resolveRange 校验并解析统计区间，返回两端在 UTC+8 下的当天零点：
// Start 含（start_date 当天零点），End 不含（end_date 次日零点）。
// 日期只认 YYYY-MM-DD；边界换算在 Go 里做而不是 SQL 里 date_trunc，
// 是为了让「含头含尾」的语义在单测里可验证，SQL 保持一个纯范围条件。
func resolveRange(startRaw, endRaw string, now time.Time) (time.Time, time.Time, error) {
	local := now.In(cst)
	end, err := parseDay(endRaw, "end_date", local)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	start, err := parseDay(startRaw, "start_date", local)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if start.After(end) {
		return time.Time{}, time.Time{}, errRangeReversed
	}
	// 含端天数上限 366：整年（含闰年）必可选，比整年更长的跨度没有业务场景，
	// 反而让单次聚合的扫描量无界。
	if end.After(start.AddDate(0, 0, maxRangeDays-1)) {
		return time.Time{}, time.Time{}, errRangeTooLong
	}
	return start, end.AddDate(0, 0, 1), nil
}

// parseDay 解析 YYYY-MM-DD 为该日 UTC+8 零点；空串按缺省值处理：
// end_date 缺省今天、start_date 缺省本月 1 日（契约约定）。
func parseDay(raw, field string, local time.Time) (time.Time, error) {
	if raw == "" {
		if field == "end_date" {
			return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, cst), nil
		}
		return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, cst), nil
	}
	day, err := time.ParseInLocation("2006-01-02", raw, cst)
	if err != nil {
		return time.Time{}, errInvalidDate.WithUserMsg(field + " 格式不正确，应为 YYYY-MM-DD")
	}
	return day, nil
}

// normalizeCost 规范费用十进制串：数据库 SUM(NUMERIC) 恒定 6 位小数
// （"3.500000"），展示层去掉尾零（"3.5"、"12"、"0"）更干净；
// 只动字符串表示，数值仍是定点语义，不经 float64。空串按 0 处理
// （聚合 SQL 已用 COALESCE 兜底，这里只再挡一层）。
func normalizeCost(s string) string {
	if s == "" {
		return "0"
	}
	if !strings.Contains(s, ".") {
		return s
	}
	s = strings.TrimRight(s, "0")
	s = strings.TrimSuffix(s, ".")
	if s == "" || s == "-" || s == "-0" {
		return "0"
	}
	return s
}
