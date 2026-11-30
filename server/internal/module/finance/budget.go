package finance

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 预算与告警的参数。
const (
	// defaultAlertThreshold 是创建预算时省略档位的默认值。
	defaultAlertThreshold = 0.8
	// maxAlertThresholds 是档位个数上限（契约口径）。
	maxAlertThresholds = 3
	// minAlertThreshold / maxAlertThreshold 是单个档位的取值范围（含端点）。
	minAlertThreshold = 0.5
	maxAlertThreshold = 1.0
	// usagePrecision 是 usage 展示的小数位数（契约：保留 4 位）。
	usagePrecision = 4
)

// Notifier 是本模块向通知模块声明的窄接口：预算告警只依赖这一个方法。
// 实现由装配层（registry）适配；通知模块未接线时保持 nil，
// 告警任务跳过发送且不记档位（下次任务再试）。
type Notifier interface {
	Notify(ctx context.Context, userID string, in NotificationIn) error
}

// NotificationIn 是发往通知模块的一条通知。
type NotificationIn struct {
	Type  string
	Title string
	Body  string
	Data  map[string]any
}

// budgetAlertType 是预算告警的通知类型。
const budgetAlertType = "budget_alert"

// normalizeCreateThresholds 校验创建预算的档位：省略或空时用默认 [0.8]。
func normalizeCreateThresholds(in []float64) (ThresholdList, error) {
	if len(in) == 0 {
		return ThresholdList{defaultAlertThreshold}, nil
	}
	return normalizeThresholds(in)
}

// normalizeThresholds 校验档位数组：至少一档、0.5–1（含端点）、最多 3 个、
// 升序、不重复。空数组按参数错误处理（创建侧的省略默认值由
// normalizeCreateThresholds 在进入这里之前落成 [0.8]）。
func normalizeThresholds(in []float64) (ThresholdList, error) {
	if len(in) == 0 {
		return nil, errInvalidBudget.WithUserMsg("alert_thresholds 至少需要一档")
	}
	if len(in) > maxAlertThresholds {
		return nil, errInvalidBudget.WithUserMsg("alert_thresholds 最多 3 个档位")
	}
	for _, t := range in {
		if t < minAlertThreshold || t > maxAlertThreshold {
			return nil, errInvalidBudget.WithUserMsg("alert_thresholds 的每个档位必须在 0.5 到 1 之间")
		}
	}
	for i := 1; i < len(in); i++ {
		if in[i] <= in[i-1] {
			return nil, errInvalidBudget.WithUserMsg("alert_thresholds 必须升序且不重复")
		}
	}
	return ThresholdList(in), nil
}

// ListBudgets 返回用户全部预算，带当前周期的实时字段（spent/usage/alerted）。
func (s *Service) ListBudgets(ctx context.Context, userID string) ([]BudgetDTO, error) {
	rows, err := s.st.ListBudgets(ctx, userID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询预算失败: " + err.Error())
	}
	return s.budgetsRealtime(ctx, rows)
}

// budgetsRealtime 为一批预算补当前周期的实时字段。
func (s *Service) budgetsRealtime(ctx context.Context, rows []Budget) ([]BudgetDTO, error) {
	now := s.now()
	period := monthKey(now)
	from, to, err := monthRange(period)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("月份键换算失败: " + err.Error())
	}
	out := make([]BudgetDTO, 0, len(rows))
	for _, b := range rows {
		dto, err := s.budgetWithRealtime(ctx, b, from, to, period)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, nil
}

// budgetWithRealtime 给单个预算补实时字段：当前周期支出合计、使用比例与
// 本周期已告警档位。
func (s *Service) budgetWithRealtime(ctx context.Context, b Budget, from, to time.Time, period string) (BudgetDTO, error) {
	spent, err := s.st.SumExpenseInRange(ctx, b.UserID, from, to, b.Category)
	if err != nil {
		return BudgetDTO{}, errs.ErrInternal.WithDetail("统计预算已用金额失败: " + err.Error())
	}
	return toBudgetDTO(b, spent, usageOf(spent, b.LimitMinor), currentAlerted(b.Alerted, period)), nil
}

// CreateBudget 创建预算（POST /budgets → 201）。同一用户同一周期同一范围
// 只能有一个预算，重复返回 409（唯一约束在数据库，应用层映射冲突错误）。
func (s *Service) CreateBudget(ctx context.Context, userID string, req BudgetCreateRequest) (BudgetDTO, error) {
	if req.Period != PeriodMonth {
		return BudgetDTO{}, errInvalidBudget.WithUserMsg("period 字段目前只支持 month")
	}
	if req.LimitMinor <= 0 {
		return BudgetDTO{}, errInvalidBudget.WithUserMsg("limit_minor 必须是大于 0 的整数")
	}
	var category *string
	if req.Category != nil && *req.Category != "" {
		c := *req.Category
		// 预算范围只允许支出分类：给收入分类比照「方向与分类不匹配」提示
		if !isValidCategory(DirectionExpense, c) {
			return BudgetDTO{}, errInvalidBudget.WithUserMsg(
				"category 字段必须是支出分类（总预算请省略该字段）")
		}
		category = &c
	}
	thresholds, err := normalizeCreateThresholds(req.AlertThresholds)
	if err != nil {
		return BudgetDTO{}, err
	}
	now := s.now().UTC()
	b := Budget{
		ID:              idgen.NewID(),
		UserID:          userID,
		Period:          PeriodMonth,
		Category:        category,
		LimitMinor:      req.LimitMinor,
		AlertThresholds: thresholds,
		Enabled:         true,
		Alerted:         AlertedEntries{},
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.st.InsertBudget(ctx, &b); err != nil {
		if isUniqueViolation(err) {
			return BudgetDTO{}, errBudgetConflict
		}
		return BudgetDTO{}, errs.ErrInternal.WithDetail("写入预算失败: " + err.Error())
	}
	return toBudgetDTO(b, 0, 0, []float64{}), nil
}

// UpdateBudget 修改预算（PATCH，至少一项）。取舍：修改额度或档位后，
// 当前周期已告警的档位保留不清零——改额度不改变「这一档已经提醒过」的
// 事实，清零会导致同一档位在同一个月里重复打扰。
func (s *Service) UpdateBudget(ctx context.Context, userID, budgetID string, req UpdateBudgetRequest) (BudgetDTO, error) {
	b, err := s.st.GetBudget(ctx, userID, budgetID)
	if err != nil {
		return BudgetDTO{}, errs.ErrInternal.WithDetail("查询预算失败: " + err.Error())
	}
	if b == nil {
		return BudgetDTO{}, errBudgetNotFound
	}
	if req.LimitMinor == nil && req.AlertThresholds == nil && req.Enabled == nil {
		return BudgetDTO{}, errInvalidBudget.WithUserMsg("至少需要提供一个要修改的字段")
	}
	if req.LimitMinor != nil {
		if *req.LimitMinor <= 0 {
			return BudgetDTO{}, errInvalidBudget.WithUserMsg("limit_minor 必须是大于 0 的整数")
		}
		b.LimitMinor = *req.LimitMinor
	}
	if req.AlertThresholds != nil {
		thresholds, err := normalizeThresholds(req.AlertThresholds)
		if err != nil {
			return BudgetDTO{}, err
		}
		b.AlertThresholds = thresholds
	}
	if req.Enabled != nil {
		b.Enabled = *req.Enabled
	}
	b.UpdatedAt = s.now().UTC()
	changed, err := s.st.UpdateBudget(ctx, b)
	if err != nil {
		return BudgetDTO{}, errs.ErrInternal.WithDetail("更新预算失败: " + err.Error())
	}
	if !changed {
		return BudgetDTO{}, errBudgetNotFound
	}
	// 返回带实时字段（与 GET /budgets 同口径）
	dtos, err := s.budgetsRealtime(ctx, []Budget{*b})
	if err != nil {
		return BudgetDTO{}, err
	}
	return dtos[0], nil
}

// DeleteBudget 删除预算。
func (s *Service) DeleteBudget(ctx context.Context, userID, budgetID string) error {
	ok, err := s.st.DeleteBudget(ctx, userID, budgetID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除预算失败: " + err.Error())
	}
	if !ok {
		return errBudgetNotFound
	}
	return nil
}

// ---- 预算告警（规划书 P4，每小时周期任务，带补跑） ----

// RunBudgetCheck 预算检查周期任务：对每个启用的预算算当前周期（UTC+8 当月）
// 的已用比例，选一个「尚未告警且 usage ≥ 档位」的最高档位发一条通知
// （同一次运行只发最高的那一档，避免低档位刷屏），然后把档位并入已告警
// 数组（原子条件更新，重复运行不会重复发）。发送失败或通知未接线时
// 不记档位，留给下一次任务重试。
func (s *Service) RunBudgetCheck(ctx context.Context) error {
	budgets, err := s.st.ListEnabledBudgets(ctx)
	if err != nil {
		return errs.ErrInternal.WithDetail("预算检查枚举预算失败: " + err.Error())
	}
	now := s.now()
	period := monthKey(now)
	from, to, err := monthRange(period)
	if err != nil {
		return errs.ErrInternal.WithDetail("预算检查月份键换算失败: " + err.Error())
	}
	for _, b := range budgets {
		s.checkBudget(ctx, b, period, from, to)
	}
	return nil
}

// checkBudget 检查单个预算并发送告警。单预算失败只记日志，不阻塞其余预算。
func (s *Service) checkBudget(ctx context.Context, b Budget, period string, from, to time.Time) {
	spent, err := s.st.SumExpenseInRange(ctx, b.UserID, from, to, b.Category)
	if err != nil {
		s.log.Warn().Msg("预算检查：统计已用金额失败")
		return
	}
	usage := float64(spent) / float64(b.LimitMinor)
	alerted := currentAlerted(b.Alerted, period)
	// 选满足条件里最高且未告警的档位：告警的语义是「达到新高度才提醒」
	best := math.Inf(-1)
	found := false
	for _, t := range b.AlertThresholds {
		if usage >= t && !containsThreshold(alerted, t) && t > best {
			best = t
			found = true
		}
	}
	if !found {
		return
	}
	threshold := best
	if s.notifier == nil {
		// 通知模块未接线：跳过发送且不记档位，下次任务再试
		s.log.Info().Str("budget_id", b.ID).Msg("预算检查：通知模块未接线，跳过本次告警")
		return
	}
	in := budgetNotification(b, period, spent, usage, threshold)
	if err := s.notifier.Notify(ctx, b.UserID, in); err != nil {
		s.log.Warn().Msg("预算检查：发送告警通知失败，本档位不记录，下次任务重试")
		return
	}
	// 原子并入档位：同周期同档位已被其他实例记录时返回 false（重复运行
	// 不会重复记录；通知只在条件成立的那次发送）
	ok, err := s.st.MergeBudgetAlert(ctx, b.UserID, b.ID, period, threshold)
	if err != nil {
		s.log.Warn().Msg("预算检查：记录已告警档位失败，下轮可能重复发送一次")
		return
	}
	if !ok {
		s.log.Info().Str("budget_id", b.ID).Msg("预算检查：档位已被并发运行记录，跳过重复记录")
	}
}

// currentAlerted 取预算在指定周期已经告警过的档位（升序）。老周期的记录
// 留在数组里不删，只按周期键过滤——新周期档位自动视为清零。
func currentAlerted(entries AlertedEntries, period string) []float64 {
	var out []float64
	for _, e := range entries {
		if e.Period == period {
			out = append(out, e.Threshold)
		}
	}
	sort.Float64s(out)
	return out
}

// containsThreshold 判断档位是否已在列表里（告警档位是有限小数，浮点
// 精确比较即可：两边都是同一来源的 float64 值）。
func containsThreshold(list []float64, t float64) bool {
	for _, v := range list {
		if v == t {
			return true
		}
	}
	return false
}

// usageOf 计算预算使用比例：spent/limit，保留 4 位小数。limit 恒为正
// （数据库 CHECK 保证），所以 usage 总有定义。
func usageOf(spent, limit int64) float64 {
	usage := float64(spent) / float64(limit)
	return math.Round(usage*math.Pow(10, usagePrecision)) / math.Pow(10, usagePrecision)
}

// budgetNotification 组装一条预算告警通知。标题如「本月餐饮预算已用 82%」，
// 超出时「本月总预算已超支 12%」；正文写明已用、额度、剩余（超出时写超出
// 多少），金额以元显示两位小数（整数分换算，不经浮点）。
func budgetNotification(b Budget, period string, spent int64, usage float64, threshold float64) NotificationIn {
	scope := "总预算"
	if b.Category != nil {
		scope = categoryLabel(*b.Category) + "预算"
	}
	percent := percentOf(spent, b.LimitMinor)
	title := fmt.Sprintf("本月%s已用 %d%%", scope, percent)
	body := fmt.Sprintf("已用 %s 元，额度 %s 元，剩余 %s 元", yuanStr(spent), yuanStr(b.LimitMinor), yuanStr(b.LimitMinor-spent))
	if spent > b.LimitMinor {
		title = fmt.Sprintf("本月%s已超支 %d%%", scope, percentOf(spent-b.LimitMinor, b.LimitMinor))
		body = fmt.Sprintf("已用 %s 元，额度 %s 元，已超出 %s 元", yuanStr(spent), yuanStr(b.LimitMinor), yuanStr(spent-b.LimitMinor))
	}
	var category any
	if b.Category != nil {
		category = *b.Category
	}
	return NotificationIn{
		Type:  budgetAlertType,
		Title: title,
		Body:  body,
		Data: map[string]any{
			"budget_id": b.ID,
			"period":    period,
			"category":  category,
			"usage":     usage,
		},
	}
}

// percentOf 取整百分比：a/b*100 四舍五入，纯整数运算不经浮点。
func percentOf(a, b int64) int64 {
	return (a*100 + b/2) / b
}

// yuanStr 把整数分显示成元的字符串（两位小数）：整数部分与小数部分分开
// 算，不经浮点。负数用于「剩余额度为负」场景，带负号输出。
func yuanStr(minor int64) string {
	sign := ""
	if minor < 0 {
		sign = "-"
		minor = -minor
	}
	return fmt.Sprintf("%s%d.%02d", sign, minor/100, minor%100)
}
