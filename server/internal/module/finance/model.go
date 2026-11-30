// Package finance 实现轻量记账（规划书 M3 P1–P4）：流水、一句话解析、
// 月度统计与预算告警。约定：金额全程整数「分」，不经浮点；月份按 UTC+8
// 归属；分类是固定清单；不做多账户与账单导入。
package finance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"database/sql/driver"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误，号段 13501–13599（编排者分配）。不存在与越权一律 404
// （复用通用 CodeNotFound），不泄露资源的存在性。
var (
	// errInvalidExpense 通用记账参数错误，具体字段经 WithUserMsg 指出。
	errInvalidExpense = errs.New(13501, http.StatusUnprocessableEntity, "记账请求参数不合法")
	// errInvalidBudget 预算参数错误，具体字段经 WithUserMsg 指出。
	errInvalidBudget = errs.New(13502, http.StatusUnprocessableEntity, "预算请求参数不合法")
	// errBudgetConflict 同一周期同一范围重复创建预算（409）。
	errBudgetConflict = errs.New(13503, http.StatusConflict, "该周期下这个范围已经有预算，请直接修改原有预算")
	// errParseNoAmount 一句话里没有识别出金额（缺失、为负或不是数字）。
	errParseNoAmount = errs.New(13504, http.StatusUnprocessableEntity, "没有识别到金额，请换种说法再试")
	// errParseUnavailable 模型调用失败或输出不合法（503）。
	errParseUnavailable = errs.New(13505, http.StatusServiceUnavailable, "记账解析暂时不可用，请稍后再试")
	// errExpenseNotFound / errBudgetNotFound 流水与预算不存在或不是本人的。
	errExpenseNotFound = errs.ErrNotFound.WithDetail("流水不存在")
	errBudgetNotFound  = errs.ErrNotFound.WithDetail("预算不存在")
)

// maxAmountMinor 是单笔金额上限：100 亿分（一亿元），契约口径。
const maxAmountMinor = 10_000_000_000

// Expense 是 expenses 表的行模型（迁移 000030）。主键由应用层生成 uuid v7。
type Expense struct {
	ID          string    `gorm:"column:id;type:uuid"`
	UserID      string    `gorm:"column:user_id;type:uuid"`
	AmountMinor int64     `gorm:"column:amount_minor"`
	Currency    string    `gorm:"column:currency"`
	Direction   string    `gorm:"column:direction"`
	Category    string    `gorm:"column:category"`
	OccurredAt  time.Time `gorm:"column:occurred_at"`
	Note        string    `gorm:"column:note"`
	Source      string    `gorm:"column:source"`
	CreatedAt   time.Time `gorm:"column:created_at"`
	UpdatedAt   time.Time `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (Expense) TableName() string { return "expenses" }

// Budget 是 budgets 表的行模型（迁移 000030）。Category 为 nil 表示总预算。
type Budget struct {
	ID              string         `gorm:"column:id;type:uuid"`
	UserID          string         `gorm:"column:user_id;type:uuid"`
	Period          string         `gorm:"column:period"`
	Category        *string        `gorm:"column:category"`
	LimitMinor      int64          `gorm:"column:limit_minor"`
	AlertThresholds ThresholdList  `gorm:"column:alert_thresholds;type:jsonb"`
	Enabled         bool           `gorm:"column:enabled"`
	Alerted         AlertedEntries `gorm:"column:alerted;type:jsonb"`
	CreatedAt       time.Time      `gorm:"column:created_at"`
	UpdatedAt       time.Time      `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (Budget) TableName() string { return "budgets" }

// ThresholdList 是 budgets.alert_thresholds jsonb 列的值类型：档位比例数组。
type ThresholdList []float64

// Value 实现 driver.Valuer：序列化成 JSON 字符串，nil 写成 []。
func (t ThresholdList) Value() (driver.Value, error) {
	if t == nil {
		return "[]", nil
	}
	b, err := json.Marshal(t)
	if err != nil {
		return nil, fmt.Errorf("预算档位序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (t *ThresholdList) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*t = nil
		return nil
	}
	var out []float64
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("预算档位反序列化失败: %w", err)
	}
	*t = out
	return nil
}

// AlertedEntry 是预算的一条已告警记录：周期键与档位。按周期键判断新周期，
// 计算与展示时只看当前周期的记录，新周期档位自动视为清零。
type AlertedEntry struct {
	Period    string  `json:"period"`
	Threshold float64 `json:"threshold"`
}

// AlertedEntries 是 budgets.alerted jsonb 列的值类型。
type AlertedEntries []AlertedEntry

// Value 实现 driver.Valuer：序列化成 JSON 字符串，nil 写成 []。
func (a AlertedEntries) Value() (driver.Value, error) {
	if a == nil {
		return "[]", nil
	}
	b, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("已告警档位序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (a *AlertedEntries) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	out := AlertedEntries{}
	if raw != nil {
		if err := json.Unmarshal(raw, &out); err != nil {
			return fmt.Errorf("已告警档位反序列化失败: %w", err)
		}
	}
	if out == nil {
		out = AlertedEntries{}
	}
	*a = out
	return nil
}

// jsonbBytes 把数据库返回的 jsonb 原始值统一成字节：pgx 常给 []byte，
// 兼容 string 与 nil。
func jsonbBytes(v any) ([]byte, error) {
	switch raw := v.(type) {
	case nil:
		return nil, nil
	case []byte:
		return raw, nil
	case string:
		return []byte(raw), nil
	default:
		return nil, fmt.Errorf("jsonb 列返回了不支持的类型 %T", v)
	}
}

// ExpenseCreateRequest 对应契约 ExpenseCreate：创建流水，也是一句话解析的
// 响应形状（客户端确认后再提交创建）。
type ExpenseCreateRequest struct {
	// AmountMinor 金额，整数分，>0 且不超过上限。
	AmountMinor int64 `json:"amount_minor" binding:"required,gt=0,lte=10000000000"`
	// Currency 币种，固定 CNY；省略按 CNY 处理。
	Currency string `json:"currency" binding:"omitempty,eq=CNY"`
	// Direction 收支方向，省略按 expense 处理。
	Direction string `json:"direction" binding:"omitempty,oneof=expense income"`
	// Category 分类键，省略按 other 处理；方向与分类必须匹配。
	Category string `json:"category" binding:"omitempty,max=32"`
	// OccurredAt 发生时间（带时区），省略按现在处理。
	OccurredAt *time.Time `json:"occurred_at"`
	// Note 备注，最长 500 字。
	Note string `json:"note" binding:"omitempty,max=500"`
	// Source 来源，省略按 manual 处理。
	Source string `json:"source" binding:"omitempty,oneof=manual agent voice automation"`
}

// UpdateExpenseRequest 对应契约 ExpenseUpdate：全部字段可选，至少出现一项；
// 方向与分类的匹配按修改后的组合校验。
type UpdateExpenseRequest struct {
	AmountMinor *int64     `json:"amount_minor" binding:"omitempty,gt=0,lte=10000000000"`
	Direction   *string    `json:"direction" binding:"omitempty,oneof=expense income"`
	Category    *string    `json:"category" binding:"omitempty,max=32"`
	OccurredAt  *time.Time `json:"occurred_at"`
	Note        *string    `json:"note" binding:"omitempty,max=500"`
}

// BudgetCreateRequest 对应契约 BudgetCreate：period 固定 month；category 为
// 空表示总预算，给了必须是支出分类；档位默认 [0.8]。
type BudgetCreateRequest struct {
	Period          string    `json:"period" binding:"required,oneof=month"`
	Category        *string   `json:"category" binding:"omitempty,max=32"`
	LimitMinor      int64     `json:"limit_minor" binding:"required,gt=0"`
	AlertThresholds []float64 `json:"alert_thresholds"`
}

// UpdateBudgetRequest 对应契约 BudgetUpdate：全部字段可选，至少出现一项；
// 档位给空数组按参数错误处理（预算至少要有一档）。
type UpdateBudgetRequest struct {
	LimitMinor      *int64    `json:"limit_minor" binding:"omitempty,gt=0"`
	AlertThresholds []float64 `json:"alert_thresholds"`
	Enabled         *bool     `json:"enabled"`
}

// ExpenseDTO 对应契约 Expense。
type ExpenseDTO struct {
	ID          string    `json:"id"`
	AmountMinor int64     `json:"amount_minor"`
	Currency    string    `json:"currency"`
	Direction   string    `json:"direction"`
	Category    string    `json:"category"`
	OccurredAt  time.Time `json:"occurred_at"`
	Note        string    `json:"note"`
	Source      string    `json:"source"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// SumDTO 是筛选条件下、不分页的收支合计。
type SumDTO struct {
	ExpenseMinor int64 `json:"expense_minor"`
	IncomeMinor  int64 `json:"income_minor"`
}

// ExpensePageDTO 对应契约 ExpensePage：流水分页与筛选合计。
type ExpensePageDTO struct {
	List     []ExpenseDTO `json:"list"`
	Total    int64        `json:"total"`
	Page     int          `json:"page"`
	PageSize int          `json:"page_size"`
	Sum      SumDTO       `json:"sum"`
}

// CategoryStatDTO 对应契约 CategoryStat：按分类的月度小计，按金额降序。
type CategoryStatDTO struct {
	Category   string `json:"category"`
	Direction  string `json:"direction"`
	TotalMinor int64  `json:"total_minor"`
	Count      int64  `json:"count"`
}

// DayStatDTO 对应契约 DayStat：按天的收支小计，整月每天一条（没有的补零）。
type DayStatDTO struct {
	Date         string `json:"date"`
	ExpenseMinor int64  `json:"expense_minor"`
	IncomeMinor  int64  `json:"income_minor"`
}

// BudgetDTO 对应契约 Budget：spent/usage/alerted_thresholds 是当前周期的
// 实时值，每次请求现算；alerted_thresholds 只含当前周期的档位。
type BudgetDTO struct {
	ID                string    `json:"id"`
	Period            string    `json:"period"`
	Category          *string   `json:"category"`
	LimitMinor        int64     `json:"limit_minor"`
	AlertThresholds   []float64 `json:"alert_thresholds"`
	Enabled           bool      `json:"enabled"`
	SpentMinor        int64     `json:"spent_minor"`
	Usage             float64   `json:"usage"`
	AlertedThresholds []float64 `json:"alerted_thresholds"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// FinanceStatsDTO 对应契约 FinanceStats：月度统计，月份按 UTC+8 归属。
type FinanceStatsDTO struct {
	Month             string            `json:"month"`
	ExpenseTotalMinor int64             `json:"expense_total_minor"`
	IncomeTotalMinor  int64             `json:"income_total_minor"`
	ByCategory        []CategoryStatDTO `json:"by_category"`
	ByDay             []DayStatDTO      `json:"by_day"`
	Budgets           []BudgetDTO       `json:"budgets"`
}

// toExpenseDTO 换算成对外输出形状。
func toExpenseDTO(e Expense) ExpenseDTO {
	return ExpenseDTO{
		ID:          e.ID,
		AmountMinor: e.AmountMinor,
		Currency:    e.Currency,
		Direction:   e.Direction,
		Category:    e.Category,
		OccurredAt:  e.OccurredAt,
		Note:        e.Note,
		Source:      e.Source,
		CreatedAt:   e.CreatedAt,
		UpdatedAt:   e.UpdatedAt,
	}
}

// toBudgetDTO 换算成对外输出形状；spent、usage 与 alerted_thresholds 由
// 调用方按当前周期现算后填入。
func toBudgetDTO(b Budget, spent int64, usage float64, alerted []float64) BudgetDTO {
	return BudgetDTO{
		ID:                b.ID,
		Period:            b.Period,
		Category:          b.Category,
		LimitMinor:        b.LimitMinor,
		AlertThresholds:   []float64(b.AlertThresholds),
		Enabled:           b.Enabled,
		SpentMinor:        spent,
		Usage:             usage,
		AlertedThresholds: alerted,
		CreatedAt:         b.CreatedAt,
		UpdatedAt:         b.UpdatedAt,
	}
}
