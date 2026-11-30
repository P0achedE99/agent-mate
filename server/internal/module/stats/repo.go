package stats

import (
	"context"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
)

// store 是本模块的数据访问接口，service 只依赖它（单测用假实现替换）。
// 聚合 SQL 在 usagex.Reader：usage_logs 由 infra 的 usagex 包写，聚合查询
// 也归它读，本模块不直接持有这张表的行模型。
type store interface {
	Totals(ctx context.Context, rng usagex.UsageRange) (usagex.TokenTotals, error)
	ByBusinessType(ctx context.Context, rng usagex.UsageRange) ([]usagex.BizUsage, error)
	ByProvider(ctx context.Context, rng usagex.UsageRange) ([]usagex.ProviderUsage, error)
	ByDay(ctx context.Context, rng usagex.UsageRange) ([]usagex.DayUsage, error)
	ByModel(ctx context.Context, rng usagex.UsageRange) ([]usagex.ModelUsage, error)
}

// Repo 是用量统计的数据访问：五个聚合都转发给 usagex.Reader。
type Repo struct{ reader *usagex.Reader }

// NewRepo 构造数据访问。reader 由装配层注入（usagex.NewReader(c.DB)）。
func NewRepo(reader *usagex.Reader) *Repo { return &Repo{reader: reader} }

func (p *Repo) Totals(ctx context.Context, rng usagex.UsageRange) (usagex.TokenTotals, error) {
	return p.reader.Totals(ctx, rng)
}

func (p *Repo) ByBusinessType(ctx context.Context, rng usagex.UsageRange) ([]usagex.BizUsage, error) {
	return p.reader.ByBusinessType(ctx, rng)
}

func (p *Repo) ByProvider(ctx context.Context, rng usagex.UsageRange) ([]usagex.ProviderUsage, error) {
	return p.reader.ByProvider(ctx, rng)
}

func (p *Repo) ByDay(ctx context.Context, rng usagex.UsageRange) ([]usagex.DayUsage, error) {
	return p.reader.ByDay(ctx, rng)
}

func (p *Repo) ByModel(ctx context.Context, rng usagex.UsageRange) ([]usagex.ModelUsage, error) {
	return p.reader.ByModel(ctx, rng)
}
