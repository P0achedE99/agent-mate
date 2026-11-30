package finance

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// CategoryStatRow 是按分类统计的一行结果。
type CategoryStatRow struct {
	Category   string
	Direction  string
	TotalMinor int64
	Count      int64
}

// DayStatRow 是按天统计的一行结果。DayNum 是「UTC+8 日序号」：
// (epoch + 8 小时) 整除 86400 的商，换回日期串见 dayNumToDate。
type DayStatRow struct {
	DayNum     int64
	Direction  string
	TotalMinor int64
}

// Repo 是记账模块的 GORM 数据访问，实现 store 接口。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造数据访问。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// ensure store 接口的实现（编译期检查）。
var _ store = (*Repo)(nil)

// isUniqueViolation 判断数据库错误是否为唯一约束冲突（SQLSTATE 23505）。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// InsertExpense 写入一笔流水。
func (r *Repo) InsertExpense(ctx context.Context, e *Expense) error {
	return r.db.WithContext(ctx).Create(e).Error
}

// GetExpense 按 ID 取流水（带归属校验）；不存在或不是本人返回 nil。
func (r *Repo) GetExpense(ctx context.Context, userID, id string) (*Expense, error) {
	var e Expense
	err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).First(&e).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// UpdateExpense 按 ID 与归属更新流水的可修改字段；0 行视为记录已消失。
func (r *Repo) UpdateExpense(ctx context.Context, e *Expense) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Expense{}).
		Where("id = ? AND user_id = ?", e.ID, e.UserID).
		Updates(map[string]any{
			"amount_minor": e.AmountMinor,
			"direction":    e.Direction,
			"category":     e.Category,
			"occurred_at":  e.OccurredAt,
			"note":         e.Note,
			"updated_at":   e.UpdatedAt,
		})
	return res.RowsAffected > 0, res.Error
}

// DeleteExpense 按 ID 与归属删除流水；false 表示不存在。
func (r *Repo) DeleteExpense(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).Delete(&Expense{})
	return res.RowsAffected > 0, res.Error
}

// expenseFilter 组装流水的筛选条件（列表、合计共用同一份 WHERE）。
func (r *Repo) expenseFilter(ctx context.Context, userID string, f ListFilter) *gorm.DB {
	q := r.db.WithContext(ctx).Model(&Expense{}).Where("user_id = ?", userID)
	if f.From != nil {
		q = q.Where("occurred_at >= ?", *f.From)
	}
	if f.To != nil {
		q = q.Where("occurred_at <= ?", *f.To)
	}
	if f.Direction != "" {
		q = q.Where("direction = ?", f.Direction)
	}
	if f.Category != "" {
		q = q.Where("category = ?", f.Category)
	}
	if f.Q != "" {
		q = q.Where("note ILIKE ?", "%"+escapeLike(f.Q)+"%")
	}
	return q
}

// ListExpenses 返回流水分页（按发生时间倒序，同刻按 ID 倒序稳定输出）。
func (r *Repo) ListExpenses(ctx context.Context, userID string, f ListFilter, offset, limit int) ([]Expense, int64, error) {
	var total int64
	if err := r.expenseFilter(ctx, userID, f).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []Expense
	err := r.expenseFilter(ctx, userID, f).
		Order("occurred_at DESC").Order("id DESC").
		Offset(offset).Limit(limit).
		Find(&rows).Error
	return rows, total, err
}

// SumExpenses 筛选条件下、不分页的收支合计。
func (r *Repo) SumExpenses(ctx context.Context, userID string, f ListFilter) (SumResult, error) {
	var row struct {
		ExpenseMinor int64
		IncomeMinor  int64
	}
	err := r.expenseFilter(ctx, userID, f).Select(
		"COALESCE(SUM(amount_minor) FILTER (WHERE direction = 'expense'), 0)::bigint AS expense_minor, " +
			"COALESCE(SUM(amount_minor) FILTER (WHERE direction = 'income'), 0)::bigint AS income_minor",
	).Scan(&row).Error
	return SumResult{ExpenseMinor: row.ExpenseMinor, IncomeMinor: row.IncomeMinor}, err
}

// StatsByCategory 按分类与方向的月度小计，金额降序。
func (r *Repo) StatsByCategory(ctx context.Context, userID string, from, to time.Time) ([]CategoryStatRow, error) {
	var rows []CategoryStatRow
	err := r.db.WithContext(ctx).Raw(`
SELECT category, direction,
       SUM(amount_minor)::bigint AS total_minor,
       COUNT(*)::bigint          AS count
FROM expenses
WHERE user_id = ? AND occurred_at >= ? AND occurred_at < ?
GROUP BY category, direction
ORDER BY total_minor DESC`, userID, from, to).Scan(&rows).Error
	return rows, err
}

// StatsByDay 按天分桶的月度小计。日期桶用「epoch + 8 小时后整除 86400」
// 的整数序号计算：epoch 是绝对时间，加固定 8 小时再按整天数下取整，
// 结果与会话时区无关，等价于按 UTC+8 的自然日归属。epoch 先显式 floor 再
// 转 bigint：numeric/double→bigint 的直转是四舍五入，秒的小数部分 ≥ 0.5
// 的流水（如 23:59:59.5）会被归到次日，月末就从相邻两个月的统计里同时消失。
func (r *Repo) StatsByDay(ctx context.Context, userID string, from, to time.Time) ([]DayStatRow, error) {
	var rows []DayStatRow
	err := r.db.WithContext(ctx).Raw(`
SELECT ((floor(extract(epoch FROM occurred_at))::bigint + 28800) / 86400) AS day_num,
       direction,
       SUM(amount_minor)::bigint AS total_minor
FROM expenses
WHERE user_id = ? AND occurred_at >= ? AND occurred_at < ?
GROUP BY day_num, direction`, userID, from, to).Scan(&rows).Error
	return rows, err
}

// InsertBudget 写入一条预算。唯一约束 (user_id, period, category)
// NULLS NOT DISTINCT 在数据库兜底，冲突映射成业务 409。
func (r *Repo) InsertBudget(ctx context.Context, b *Budget) error {
	return r.db.WithContext(ctx).Create(b).Error
}

// ListBudgets 返回用户全部预算（含停用），创建时间升序。
func (r *Repo) ListBudgets(ctx context.Context, userID string) ([]Budget, error) {
	var rows []Budget
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).Order("created_at").Find(&rows).Error
	return rows, err
}

// GetBudget 按 ID 取预算（带归属校验）；不存在或不是本人返回 nil。
func (r *Repo) GetBudget(ctx context.Context, userID, id string) (*Budget, error) {
	var b Budget
	err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).First(&b).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// UpdateBudget 更新预算的额度、档位与启停。alerted 不在这里动：
// 修改额度或档位后当前周期已告警的档位保留（避免重复告警）。
func (r *Repo) UpdateBudget(ctx context.Context, b *Budget) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Budget{}).
		Where("id = ? AND user_id = ?", b.ID, b.UserID).
		Updates(map[string]any{
			"limit_minor":      b.LimitMinor,
			"alert_thresholds": b.AlertThresholds,
			"enabled":          b.Enabled,
			"updated_at":       b.UpdatedAt,
		})
	return res.RowsAffected > 0, res.Error
}

// DeleteBudget 按 ID 与归属删除预算；false 表示不存在。
func (r *Repo) DeleteBudget(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).Delete(&Budget{})
	return res.RowsAffected > 0, res.Error
}

// ListEnabledBudgets 枚举全部启用的预算（预算检查周期任务用）。
func (r *Repo) ListEnabledBudgets(ctx context.Context) ([]Budget, error) {
	var rows []Budget
	err := r.db.WithContext(ctx).Where("enabled = ?", true).Order("created_at").Find(&rows).Error
	return rows, err
}

// SumExpenseInRange 某时间范围内、某范围（总预算为全部分类）的支出合计。
func (r *Repo) SumExpenseInRange(ctx context.Context, userID string, from, to time.Time, category *string) (int64, error) {
	q := r.db.WithContext(ctx).Model(&Expense{}).
		Where("user_id = ? AND direction = ? AND occurred_at >= ? AND occurred_at < ?",
			userID, DirectionExpense, from, to)
	if category != nil {
		q = q.Where("category = ?", *category)
	}
	var total int64
	err := q.Select("COALESCE(SUM(amount_minor), 0)::bigint").Scan(&total).Error
	return total, err
}

// MergeBudgetAlert 把档位并入预算的已告警数组（原子条件更新）：同周期
// 同档位已存在时不更新（返回 false）。整条 UPDATE 一个语句完成「查重 +
// 并入」，并发运行也不会重复记录；比较档位用 double precision 精确相等
// （两端都是同一 float64 值的比特表示）。
func (r *Repo) MergeBudgetAlert(ctx context.Context, userID, budgetID, period string, threshold float64) (bool, error) {
	entry := AlertedEntry{Period: period, Threshold: threshold}
	val := AlertedEntries([]AlertedEntry{entry})
	raw, err := val.Value()
	if err != nil {
		return false, err
	}
	res := r.db.WithContext(ctx).Exec(`
UPDATE budgets
SET alerted = alerted || ?::jsonb,
    updated_at = now()
WHERE id = ? AND user_id = ?
  AND NOT EXISTS (
      SELECT 1 FROM jsonb_array_elements(alerted) el
      WHERE el->>'period' = ?
        AND (el->>'threshold')::double precision = ?
  )`, raw, budgetID, userID, period, threshold)
	return res.RowsAffected > 0, res.Error
}

// escapeLike 转义 ILIKE 模式里的通配符与转义符，用户输入按字面匹配。
func escapeLike(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; ch {
		case '\\', '%', '_':
			out = append(out, '\\', ch)
		default:
			out = append(out, ch)
		}
	}
	return string(out)
}
