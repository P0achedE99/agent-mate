package usagex

// 只读聚合查询。usage_logs 的列含义与写入模型都在本包，聚合 SQL 也放在
// 这里：表结构变化（加列、改类型）时只需改一个包，统计模块经 Reader 读，
// 不自己拼这张表的 SQL。只提供查询，不改任何写入路径。

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// ErrNoDB Reader 未绑定数据库（构造时传了 nil）。
var ErrNoDB = errors.New("用量查询未绑定数据库连接")

// UsageRange 一次聚合查询的用户与时间范围。Start 含、End 不含
// （半开区间让相邻统计区间不重不漏）；两个时刻都是绝对时刻，
// 「某天零点」的时区换算由调用方决定（站点约定 UTC+8）。
type UsageRange struct {
	UserID string    // 用户 ID（uuid 字符串），聚合永远限定单人
	Start  time.Time // 含：start_date 当天零点对应的时刻
	End    time.Time // 不含：end_date 次日零点对应的时刻
}

// BizUsage 按业务类型聚合的一行。Cost 是数据库 SUM 出来的定点数字字符串
// （元），不经 float64 中转，避免二进制浮点误差；Tokens 为 nil 表示该分组
// 没有任何按 token 计量的记录（如语音、搜索类业务），区别于「有 token 业务
// 但全是失败调用，合计为 0」。
type BizUsage struct {
	BusinessType string `gorm:"column:business_type"`
	Calls        int64  `gorm:"column:calls"`
	Tokens       *int64 `gorm:"column:tokens"`
	Cost         string `gorm:"column:cost"`
}

// ProviderUsage 按服务渠道聚合的一行。ProviderID 为空串表示该组记录
// 没有关联渠道（provider_id IS NULL）；Tokens 的可空语义与 BizUsage 相同。
type ProviderUsage struct {
	ProviderID string `gorm:"column:provider_id"`
	Calls      int64  `gorm:"column:calls"`
	Tokens     *int64 `gorm:"column:tokens"`
	Cost       string `gorm:"column:cost"`
}

// DayUsage 按日聚合的一行。Date 是 UTC+8 日历日（YYYY-MM-DD）；
// 区间内没有用量的日子不出现在结果里，补零由调用方（统计模块）做。
type DayUsage struct {
	Date   string `gorm:"column:day"`
	Calls  int64  `gorm:"column:calls"`
	Tokens *int64 `gorm:"column:tokens"`
	Cost   string `gorm:"column:cost"`
}

// ModelUsage 按模型聚合的一行。Model 为空串表示该组记录来自没有模型的
// 调用（语音识别、搜索等）；一个模型可以对应多个业务类型（如同一个模型
// 既跑对话又跑向量），所以按 (model, business_type) 二元组分组。
type ModelUsage struct {
	Model        string `gorm:"column:model"`
	BusinessType string `gorm:"column:business_type"`
	Calls        int64  `gorm:"column:calls"`
	Tokens       *int64 `gorm:"column:tokens"`
	Cost         string `gorm:"column:cost"`
}

// TokenTotals 区间内的 token 与费用合计。BilledCalls/UnbilledCalls 按费用
// 来源拆分的调用次数（对账展示「还有多少次费用待回填」用）。
type TokenTotals struct {
	InputTokens   int64  `gorm:"column:input_tokens"`
	OutputTokens  int64  `gorm:"column:output_tokens"`
	Cost          string `gorm:"column:cost"`
	BilledCalls   int64  `gorm:"column:billed_calls"`
	UnbilledCalls int64  `gorm:"column:unbilled_calls"`
}

// Reader 是 usage_logs 的只读查询器，构造后可并发使用。
type Reader struct{ db *gorm.DB }

// dayBucketSQL 把 timestamptz 换算成 UTC+8 日历日的 SQL 片段，与统计服务
// 的 FixedZone(+08:00) 语义一致。必须用 interval 而不是字符串时区：PG 对
// `AT TIME ZONE '+08:00'` 按 POSIX 语义解释（西正东负，实际是 UTC-8），
// interval 才是「东八区」的直观含义；固定偏移也保证无夏令时问题。
const dayBucketSQL = `to_char(created_at AT TIME ZONE INTERVAL '+08:00', 'YYYY-MM-DD')`

// NewReader 构造只读查询器。db 为 nil 时查询返回 ErrNoDB。
func NewReader(db *gorm.DB) *Reader { return &Reader{db: db} }

// whereRange 绑定表名并追加用户与时间条件。user_id 相等 + created_at
// 范围正好命中迁移 000002 建的复合索引 idx_usage_logs_user_created
// (user_id, created_at)。
func whereRange(db *gorm.DB, rng UsageRange) *gorm.DB {
	return db.Table("usage_logs").
		Where("user_id = ? AND created_at >= ? AND created_at < ?", rng.UserID, rng.Start, rng.End)
}

// ByBusinessType 按业务类型聚合区间内的用量。calls 数的是记录条数
// （一条记录一次调用，含失败调用）；语音、搜索类业务不计 token，
// 对应分组的 Tokens 为 nil。
func (r *Reader) ByBusinessType(ctx context.Context, rng UsageRange) ([]BizUsage, error) {
	if r.db == nil {
		return nil, ErrNoDB
	}
	var rows []BizUsage
	err := whereRange(r.db.WithContext(ctx), rng).
		Select(`business_type,
		       COUNT(*) AS calls,
		       CASE WHEN COUNT(*) FILTER (WHERE unit = 'tokens') = 0 THEN NULL
		            ELSE SUM(input_tokens + output_tokens) END AS tokens,
		       SUM(cost)::text AS cost`).
		Group("business_type").
		Order("business_type").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ByProvider 按服务渠道聚合区间内的用量，按调用量降序、渠道 ID 升序排。
// 渠道名称不在本表，由调用方（统计模块）跨模块查渠道清单补齐。
func (r *Reader) ByProvider(ctx context.Context, rng UsageRange) ([]ProviderUsage, error) {
	if r.db == nil {
		return nil, ErrNoDB
	}
	var rows []ProviderUsage
	err := whereRange(r.db.WithContext(ctx), rng).
		Select(`COALESCE(provider_id::text, '') AS provider_id,
	       COUNT(*) AS calls,
	       CASE WHEN COUNT(*) FILTER (WHERE unit = 'tokens') = 0 THEN NULL
	            ELSE SUM(input_tokens + output_tokens) END AS tokens,
	       SUM(cost)::text AS cost`).
		Group("provider_id").
		Order("calls DESC, provider_id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ByDay 按日（UTC+8 日历日）聚合区间内的用量，按日期升序。只返回有用量
// 的日子；区间内无用量的日子由调用方补零，本查询不做序列生成（区间是
// 调用方给的连续日期，Go 里补零比 SQL generate_series 更可测）。
func (r *Reader) ByDay(ctx context.Context, rng UsageRange) ([]DayUsage, error) {
	if r.db == nil {
		return nil, ErrNoDB
	}
	var rows []DayUsage
	err := whereRange(r.db.WithContext(ctx), rng).
		Select(dayBucketSQL + ` AS day,
	       COUNT(*) AS calls,
	       CASE WHEN COUNT(*) FILTER (WHERE unit = 'tokens') = 0 THEN NULL
	            ELSE SUM(input_tokens + output_tokens) END AS tokens,
	       SUM(cost)::text AS cost`).
		Group(dayBucketSQL).
		Order("day").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ByModel 按模型与业务类型二元组聚合区间内的用量，费用降序、调用次数
// 降序，末尾再按模型与业务类型升序让并列时的顺序稳定（契约只约定前两级）。
func (r *Reader) ByModel(ctx context.Context, rng UsageRange) ([]ModelUsage, error) {
	if r.db == nil {
		return nil, ErrNoDB
	}
	var rows []ModelUsage
	err := whereRange(r.db.WithContext(ctx), rng).
		Select(`model,
	       business_type,
	       COUNT(*) AS calls,
	       CASE WHEN COUNT(*) FILTER (WHERE unit = 'tokens') = 0 THEN NULL
	            ELSE SUM(input_tokens + output_tokens) END AS tokens,
	       SUM(cost)::text AS cost`).
		Group("model, business_type").
		Order("SUM(cost) DESC, calls DESC, model, business_type").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// Totals 区间内的 token 与费用合计，覆盖全部业务类型。
func (r *Reader) Totals(ctx context.Context, rng UsageRange) (TokenTotals, error) {
	if r.db == nil {
		return TokenTotals{}, ErrNoDB
	}
	var row TokenTotals
	err := whereRange(r.db.WithContext(ctx), rng).
		Select(`COALESCE(SUM(input_tokens), 0)::text AS input_tokens,
		       COALESCE(SUM(output_tokens), 0)::text AS output_tokens,
		       COALESCE(SUM(cost), 0)::text AS cost,
		       COUNT(*) FILTER (WHERE cost_source <> 'unknown') AS billed_calls,
		       COUNT(*) FILTER (WHERE cost_source = 'unknown') AS unbilled_calls`).
		Scan(&row).Error
	if err != nil {
		return TokenTotals{}, err
	}
	return row, nil
}

// SessionCost 按会话聚合费用（元，定点数字字符串；该会话没有任何已对账的
// 用量记录时返回空串）。子 agent 任务按无头会话 ID 汇总它消耗的费用——
// 渠道金额事后对账才有，口径就是这里查到的已落库值。只读，不改写入路径。
func (r *Reader) SessionCost(ctx context.Context, userID, sessionID string) (string, error) {
	var out []struct {
		Cost *string `gorm:"column:cost"`
	}
	err := r.db.WithContext(ctx).
		Raw(`SELECT SUM(cost) AS cost FROM usage_logs
		     WHERE user_id = ? AND session_id = ?`, userID, sessionID).
		Scan(&out).Error
	if err != nil {
		return "", err
	}
	if len(out) == 0 || out[0].Cost == nil {
		return "", nil
	}
	return *out[0].Cost, nil
}
