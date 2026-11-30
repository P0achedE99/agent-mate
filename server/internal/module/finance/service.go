package finance

import (
	"context"
	"fmt"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 收支方向、币种、来源与周期的取值，与迁移 000030 的 CHECK 约束、契约一致。
const (
	DirectionExpense = "expense"
	DirectionIncome  = "income"

	// CurrencyCNY 是首期唯一支持的币种。
	CurrencyCNY = "CNY"

	SourceManual     = "manual"
	SourceAgent      = "agent"
	SourceVoice      = "voice"
	SourceAutomation = "automation"

	PeriodMonth = "month"

	directionExpenseLabel = "支出"
	directionIncomeLabel  = "收入"
)

// tzCN 是 UTC+8 固定偏移：记账的月份归属与默认时区。用固定偏移不用
// Asia/Shanghai：两者当前实际都无夏令时，固定偏移不依赖 IANA 数据且
// 与「月份按 UTC+8」的口径一字不差。
var tzCN = time.FixedZone("UTC+8", 8*60*60)

// monthKeyPattern 校验月份键的格式（YYYY-MM，真实月份）。
var monthKeyPattern = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)

// monthKey 返回 t 在 UTC+8 下的月份键 "YYYY-MM"。
func monthKey(t time.Time) string {
	return t.In(tzCN).Format("2006-01")
}

// monthRange 返回月份键对应自然月的起止时间（UTC+8），左闭右开。
// 格式不对返回错误（参数校验先用 parseMonthKey，这里兜底）。
func monthRange(key string) (time.Time, time.Time, error) {
	t, err := time.ParseInLocation("2006-01", key, tzCN)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("月份键不合法: %s", key)
	}
	return t, t.AddDate(0, 1, 0), nil
}

// parseMonthKey 校验月份键格式，只接受 "YYYY-MM"。
func parseMonthKey(s string) bool { return monthKeyPattern.MatchString(s) }

// dayNumToDate 把按天统计的「UTC+8 日序号」换回日期串：序号是
// (epoch + 8 小时) 整除 86400 的商，乘回 86400 就是该 UTC+8 日在
// UTC 时间轴上的起点，转 UTC 格式化即得当地日期。
func dayNumToDate(dayNum int64) string {
	return time.Unix(dayNum*86400, 0).UTC().Format("2006-01-02")
}

// ListFilter 是流水的筛选条件。from/to 都是带时区的时刻，口径为
// from ≤ occurred_at ≤ to；direction/category 为空表示不筛。
type ListFilter struct {
	From      *time.Time
	To        *time.Time
	Direction string
	Category  string
	Q         string
}

// SumResult 是筛选条件下、不分页的收支合计。
type SumResult struct {
	ExpenseMinor int64
	IncomeMinor  int64
}

// store 是本模块的数据访问接口，实现见 repo.go（GORM）。声明成接口
// 是为了让预算告警与统计逻辑可以脱离数据库单测。
type store interface {
	InsertExpense(ctx context.Context, e *Expense) error
	GetExpense(ctx context.Context, userID, id string) (*Expense, error)
	UpdateExpense(ctx context.Context, e *Expense) (bool, error)
	DeleteExpense(ctx context.Context, userID, id string) (bool, error)
	ListExpenses(ctx context.Context, userID string, f ListFilter, offset, limit int) ([]Expense, int64, error)
	SumExpenses(ctx context.Context, userID string, f ListFilter) (SumResult, error)
	StatsByCategory(ctx context.Context, userID string, from, to time.Time) ([]CategoryStatRow, error)
	StatsByDay(ctx context.Context, userID string, from, to time.Time) ([]DayStatRow, error)
	InsertBudget(ctx context.Context, b *Budget) error
	ListBudgets(ctx context.Context, userID string) ([]Budget, error)
	GetBudget(ctx context.Context, userID, id string) (*Budget, error)
	UpdateBudget(ctx context.Context, b *Budget) (bool, error)
	DeleteBudget(ctx context.Context, userID, id string) (bool, error)
	ListEnabledBudgets(ctx context.Context) ([]Budget, error)
	SumExpenseInRange(ctx context.Context, userID string, from, to time.Time, category *string) (int64, error)
	MergeBudgetAlert(ctx context.Context, userID, budgetID, period string, threshold float64) (bool, error)
}

// Service 是记账的业务逻辑。
type Service struct {
	st store
	// models 是解析一句话用的模型网关；nil 表示未接线，解析返回 503。
	models ModelResolver
	// notifier 是预算告警的通知窄接口；nil 表示通知模块未接线，
	// 告警任务跳过发送且不记档位（下次再试）。
	notifier Notifier
	// now 可替换：单测与集成用例用固定时钟验证周期边界与补跑。
	now func() time.Time
	log zerolog.Logger
}

// NewService 构造服务。models 与 notifier 都可为 nil（对应能力未接线）。
func NewService(st store, models ModelResolver, notifier Notifier, logger zerolog.Logger) *Service {
	return &Service{
		st:       st,
		models:   models,
		notifier: notifier,
		now:      time.Now,
		log:      logger.With().Str("module", "finance").Logger(),
	}
}

// Create 创建一笔流水（POST /expenses → 201）。省略的字段落默认值。
func (s *Service) Create(ctx context.Context, userID string, req ExpenseCreateRequest) (ExpenseDTO, error) {
	now := s.now().UTC()
	e, err := normalizeExpense(userID, req, now)
	if err != nil {
		return ExpenseDTO{}, err
	}
	if err := s.st.InsertExpense(ctx, &e); err != nil {
		return ExpenseDTO{}, errs.ErrInternal.WithDetail("写入流水失败: " + err.Error())
	}
	return toExpenseDTO(e), nil
}

// normalizeExpense 校验创建请求并补默认值：direction 默认 expense、
// category 默认 other、occurred_at 默认现在、source 默认 manual。
func normalizeExpense(userID string, req ExpenseCreateRequest, now time.Time) (Expense, error) {
	if req.AmountMinor <= 0 || req.AmountMinor > maxAmountMinor {
		return Expense{}, errInvalidExpense.WithUserMsg("amount_minor 必须是大于 0 且不超过 100 亿分的整数")
	}
	if req.Currency != "" && req.Currency != CurrencyCNY {
		return Expense{}, errInvalidExpense.WithUserMsg("currency 字段目前只支持 CNY")
	}
	direction := req.Direction
	if direction == "" {
		direction = DirectionExpense
	}
	category := req.Category
	if category == "" {
		category = CategoryOther
	}
	if !isValidCategory(direction, category) {
		return Expense{}, errInvalidExpense.WithUserMsg(fmt.Sprintf(
			"category 字段与 direction 不匹配：%s 没有分类 %s", directionLabel(direction), category))
	}
	occurred := now
	if req.OccurredAt != nil {
		occurred = req.OccurredAt.UTC()
	}
	source := req.Source
	if source == "" {
		source = SourceManual
	}
	return Expense{
		ID:          idgen.NewID(),
		UserID:      userID,
		AmountMinor: req.AmountMinor,
		Currency:    CurrencyCNY,
		Direction:   direction,
		Category:    category,
		OccurredAt:  occurred,
		Note:        req.Note,
		Source:      source,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, nil
}

// directionLabel 返回方向的中文展示名。
func directionLabel(direction string) string {
	if direction == DirectionIncome {
		return directionIncomeLabel
	}
	return directionExpenseLabel
}

// List 返回流水分页（按发生时间倒序）与筛选合计（sum 不分页）。
func (s *Service) List(ctx context.Context, userID string, f ListFilter, page, pageSize int) (ExpensePageDTO, error) {
	rows, total, err := s.st.ListExpenses(ctx, userID, f, (page-1)*pageSize, pageSize)
	if err != nil {
		return ExpensePageDTO{}, errs.ErrInternal.WithDetail("查询流水失败: " + err.Error())
	}
	sum, err := s.st.SumExpenses(ctx, userID, f)
	if err != nil {
		return ExpensePageDTO{}, errs.ErrInternal.WithDetail("统计流水合计失败: " + err.Error())
	}
	list := make([]ExpenseDTO, 0, len(rows))
	for _, r := range rows {
		list = append(list, toExpenseDTO(r))
	}
	return ExpensePageDTO{
		List:     list,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
		Sum:      SumDTO{ExpenseMinor: sum.ExpenseMinor, IncomeMinor: sum.IncomeMinor},
	}, nil
}

// Get 取一条流水；不存在或不是本人的都按不存在处理（404）。
func (s *Service) Get(ctx context.Context, userID, expenseID string) (ExpenseDTO, error) {
	e, err := s.st.GetExpense(ctx, userID, expenseID)
	if err != nil {
		return ExpenseDTO{}, errs.ErrInternal.WithDetail("查询流水失败: " + err.Error())
	}
	if e == nil {
		return ExpenseDTO{}, errExpenseNotFound
	}
	return toExpenseDTO(*e), nil
}

// Update 修改一条流水（PATCH，至少一项）。返回修改后的完整流水。
func (s *Service) Update(ctx context.Context, userID, expenseID string, req UpdateExpenseRequest) (ExpenseDTO, error) {
	e, err := s.st.GetExpense(ctx, userID, expenseID)
	if err != nil {
		return ExpenseDTO{}, errs.ErrInternal.WithDetail("查询流水失败: " + err.Error())
	}
	if e == nil {
		return ExpenseDTO{}, errExpenseNotFound
	}
	// 方向与分类按修改后的组合校验（只改方向不动分类也可能变成不匹配）
	direction := e.Direction
	if req.Direction != nil {
		direction = *req.Direction
	}
	category := e.Category
	if req.Category != nil {
		category = *req.Category
	}
	if !isValidCategory(direction, category) {
		return ExpenseDTO{}, errInvalidExpense.WithUserMsg(fmt.Sprintf(
			"category 字段与 direction 不匹配：%s 没有分类 %s", directionLabel(direction), category))
	}
	if req.AmountMinor != nil {
		if *req.AmountMinor <= 0 || *req.AmountMinor > maxAmountMinor {
			return ExpenseDTO{}, errInvalidExpense.WithUserMsg("amount_minor 必须是大于 0 且不超过 100 亿分的整数")
		}
		e.AmountMinor = *req.AmountMinor
	}
	if req.Direction != nil {
		e.Direction = *req.Direction
	}
	if req.Category != nil {
		e.Category = *req.Category
	}
	if req.OccurredAt != nil {
		e.OccurredAt = req.OccurredAt.UTC()
	}
	if req.Note != nil {
		e.Note = *req.Note
	}
	e.UpdatedAt = s.now().UTC()
	changed, err := s.st.UpdateExpense(ctx, e)
	if err != nil {
		return ExpenseDTO{}, errs.ErrInternal.WithDetail("更新流水失败: " + err.Error())
	}
	if !changed {
		// 读取后被并发删除：按不存在处理
		return ExpenseDTO{}, errExpenseNotFound
	}
	return toExpenseDTO(*e), nil
}

// Delete 删除一条流水。
func (s *Service) Delete(ctx context.Context, userID, expenseID string) error {
	ok, err := s.st.DeleteExpense(ctx, userID, expenseID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除流水失败: " + err.Error())
	}
	if !ok {
		return errExpenseNotFound
	}
	return nil
}

// Stats 月度统计（GET /finance/stats?month=YYYY-MM）。month 缺省为
// 当前月份，按 UTC+8 归属；by_day 整月每天一条，没有的补零；budgets
// 是当月生效（启用中）的预算，带实时字段。
func (s *Service) Stats(ctx context.Context, userID, month string) (FinanceStatsDTO, error) {
	key := monthKey(s.now())
	if month != "" {
		if !parseMonthKey(month) {
			return FinanceStatsDTO{}, errInvalidExpense.WithUserMsg("month 字段必须是 YYYY-MM 格式的真实月份")
		}
		key = month
	}
	from, to, err := monthRange(key)
	if err != nil {
		return FinanceStatsDTO{}, errInvalidExpense.WithUserMsg("month 字段必须是 YYYY-MM 格式的真实月份")
	}
	catRows, err := s.st.StatsByCategory(ctx, userID, from, to)
	if err != nil {
		return FinanceStatsDTO{}, errs.ErrInternal.WithDetail("按分类统计失败: " + err.Error())
	}
	dayRows, err := s.st.StatsByDay(ctx, userID, from, to)
	if err != nil {
		return FinanceStatsDTO{}, errs.ErrInternal.WithDetail("按天统计失败: " + err.Error())
	}
	byDay := fillDays(key, dayRows)
	stats := FinanceStatsDTO{Month: key, ByDay: byDay}
	// 总收支从补齐后的按天数据汇总，与 by_day 恒一致
	for _, d := range byDay {
		stats.ExpenseTotalMinor += d.ExpenseMinor
		stats.IncomeTotalMinor += d.IncomeMinor
	}
	stats.ByCategory = make([]CategoryStatDTO, 0, len(catRows))
	for _, r := range catRows {
		stats.ByCategory = append(stats.ByCategory, CategoryStatDTO{
			Category: r.Category, Direction: r.Direction, TotalMinor: r.TotalMinor, Count: r.Count,
		})
	}
	// 当月生效的预算：停用的不进统计
	budgets, err := s.st.ListBudgets(ctx, userID)
	if err != nil {
		return FinanceStatsDTO{}, errs.ErrInternal.WithDetail("查询预算失败: " + err.Error())
	}
	stats.Budgets = []BudgetDTO{}
	for _, b := range budgets {
		if !b.Enabled {
			continue
		}
		dto, err := s.budgetWithRealtime(ctx, b, from, to, key)
		if err != nil {
			return FinanceStatsDTO{}, err
		}
		stats.Budgets = append(stats.Budgets, dto)
	}
	return stats, nil
}

// fillDays 把按天的 SQL 结果补成整月每天一条：没有数据的日子补零。
// rows 里可能有同一个日期的两个方向，先聚到 map 再输出。
func fillDays(month string, rows []DayStatRow) []DayStatDTO {
	from, to, err := monthRange(month)
	if err != nil {
		return []DayStatDTO{}
	}
	type dayPair struct{ expense, income int64 }
	days := make(map[string]*dayPair)
	for _, r := range rows {
		date := dayNumToDate(r.DayNum)
		p, ok := days[date]
		if !ok {
			p = &dayPair{}
			days[date] = p
		}
		if r.Direction == DirectionIncome {
			p.income = r.TotalMinor
		} else {
			p.expense = r.TotalMinor
		}
	}
	out := make([]DayStatDTO, 0, len(days))
	for d := from; d.Before(to); d = d.AddDate(0, 0, 1) {
		date := d.In(tzCN).Format("2006-01-02")
		entry := DayStatDTO{Date: date}
		if p, ok := days[date]; ok {
			entry.ExpenseMinor = p.expense
			entry.IncomeMinor = p.income
		}
		out = append(out, entry)
	}
	return out
}

// qRuneLimit 是流水搜索关键词的长度上限（与记忆模块的 q 同口径）。
const qRuneLimit = 100

// validQ 检查搜索关键词长度。
func validQ(q string) bool { return utf8.RuneCountInString(q) <= qRuneLimit }
