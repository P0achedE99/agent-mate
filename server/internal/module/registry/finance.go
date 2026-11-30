// finance 模块的自我登记：挂 /api/v1/expenses*、/api/v1/finance/stats 与
// /api/v1/budgets*，登记每小时的预算检查周期任务（带补跑：Worker 重启或
// 停机后，下次启动若已超过间隔立即补跑一次）。解析用的对话模型与预算告警
// 的通知器在本文件适配成 finance 模块声明的窄接口：模型与标题生成同一口径
// （用户默认对话渠道、渠道下第一个对话模型）；通知器适配站内通知模块的
// service（两个包各自声明的 NotificationIn / In 在这一层换算）。
package registry

import (
	"context"
	"errors"
	"sync"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/finance"
	"gitee.com/poached-egg666/agentmate/server/internal/module/notify"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(Definition{
		Name:  "finance",
		Order: 100,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newFinanceService(c)
			h := finance.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 预算检查：每小时一轮，带补跑。任务级互斥由 app.Job 的 Redis 锁
		// 保证；单预算的档位记录另有条件更新兜底（多实例安全）。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newFinanceService(w.C())
			return []app.Job{
				{Name: "finance.budget_check", Every: time.Hour, Timeout: 5 * time.Minute, Run: svc.RunBudgetCheck, CatchUp: true},
			}
		},
	})
}

// newFinanceService 构造记账模块服务。第二、三个参数分别是解析模型网关
// 与预算告警通知器。
func newFinanceService(c *app.Container) *finance.Service {
	prov := newProvidersService(c)
	return finance.NewService(
		finance.NewRepo(c.DB),
		financeModelGateway{prov: prov},
		financeNotifyGateway{inner: newNotifyService(c)},
		c.Logger,
	)
}

// 编译期断言：适配器实现了 finance 声明的窄接口。
var _ finance.Notifier = financeNotifyGateway{}

// financeNotifyGateway 把站内通知模块的 service 适配成 finance.Notifier。
// finance 与 notify 各自定义了 NotificationIn / In，字段一一对应，在这里换算。
type financeNotifyGateway struct{ inner *notify.Service }

// Notify 转发一条预算告警。发送失败时告警任务跳过档位记录，下一轮重发。
func (g financeNotifyGateway) Notify(ctx context.Context, userID string, in finance.NotificationIn) error {
	_, err := g.inner.Notify(ctx, userID, notify.In{
		Type:  in.Type,
		Title: in.Title,
		Body:  in.Body,
		Data:  in.Data,
	})
	return err
}

// errFinanceNoChatModel 是渠道下没有对话模型时的装配层错误，
// 由 finance.Service 包装成 503 给用户。
var errFinanceNoChatModel = errors.New("渠道下没有具备对话能力的模型")

// financeModelGateway 把渠道模块的 service 适配成 finance.ModelResolver，
// 与 registry/memory.go 里标题生成的选模型口径保持一致：用户默认对话渠道、
// 渠道里第一个具备对话能力的模型。
type financeModelGateway struct{ prov *providers.Service }

// ChatModelFor 返回该用户对话模型的实现与模型 ID。
func (g financeModelGateway) ChatModelFor(ctx context.Context, userID string) (finance.ChatModel, string, error) {
	r, err := g.prov.ResolveDefault(ctx, userID, providers.CapChat)
	if err != nil {
		return nil, "", err
	}
	modelID := firstCapabilityModel(r, providers.CapChat)
	if modelID == "" {
		return nil, "", errFinanceNoChatModel
	}
	ad, err := llm.NewWithObserver(r.Endpoint(), g.prov.Observe(r.ID))
	if err != nil {
		return nil, "", err
	}
	return ad, modelID, nil
}

// 编译期断言：适配器实现了 chat 声明的记账窄接口（P5：记账工具进对话
// 运行时）。
var _ chat.FinanceGateway = (*financeChatGateway)(nil)

// financeChatGateway 把记账模块的 service 适配成 chat.FinanceGateway。
// 记账服务懒构造（进程内一次）：registry/finance.go 挂载的 Handler 与预算
// 检查周期任务各自现场构造实例，服务本身除可注入的时间源外无状态，一致性
// 由同一份数据库数据保证。全部调用按 userID 隔离。
type financeChatGateway struct {
	c    *app.Container
	once sync.Once
	svc  *finance.Service
}

// service 懒构造记账服务（进程内一次）。
func (g *financeChatGateway) service() *finance.Service {
	g.once.Do(func() { g.svc = newFinanceService(g.c) })
	return g.svc
}

// Add 记一笔（来源记为 agent）：金额已是整数分（元→分的换算在对话工具
// 完成），方向与分类不合法时沿用记账模块的现有校验说明。
func (g *financeChatGateway) Add(ctx context.Context, userID string, in chat.FinanceAddInput) (chat.FinanceExpenseView, error) {
	dto, err := g.service().Create(ctx, userID, finance.ExpenseCreateRequest{
		AmountMinor: in.AmountMinor,
		Direction:   in.Direction,
		Category:    in.Category,
		OccurredAt:  in.OccurredAt,
		Note:        in.Note,
		Source:      finance.SourceAgent,
	})
	if err != nil {
		return chat.FinanceExpenseView{}, err
	}
	return financeExpenseView(dto), nil
}

// List 按月份与分类过滤返回分页流水与筛选合计。
func (g *financeChatGateway) List(ctx context.Context, userID string, f chat.FinanceListFilter) (chat.FinancePageView, error) {
	page, err := g.service().List(ctx, userID, finance.ListFilter{
		From:     f.From,
		To:       f.To,
		Category: f.Category,
	}, 1, f.Limit)
	if err != nil {
		return chat.FinancePageView{}, err
	}
	out := chat.FinancePageView{
		List:            make([]chat.FinanceExpenseView, 0, len(page.List)),
		Total:           page.Total,
		SumExpenseMinor: page.Sum.ExpenseMinor,
		SumIncomeMinor:  page.Sum.IncomeMinor,
	}
	for _, e := range page.List {
		out.List = append(out.List, financeExpenseView(e))
	}
	return out, nil
}

// Stats 返回月度统计（month 为空由记账模块落当月，UTC+8 归属）。
func (g *financeChatGateway) Stats(ctx context.Context, userID, month string) (chat.FinanceStatsView, error) {
	dto, err := g.service().Stats(ctx, userID, month)
	if err != nil {
		return chat.FinanceStatsView{}, err
	}
	out := chat.FinanceStatsView{
		Month:             dto.Month,
		ExpenseTotalMinor: dto.ExpenseTotalMinor,
		IncomeTotalMinor:  dto.IncomeTotalMinor,
		ByCategory:        make([]chat.FinanceCategoryStat, 0, len(dto.ByCategory)),
		Budgets:           make([]chat.FinanceBudgetView, 0, len(dto.Budgets)),
	}
	for _, c := range dto.ByCategory {
		out.ByCategory = append(out.ByCategory, chat.FinanceCategoryStat{
			Category:      c.Category,
			CategoryLabel: finance.CategoryLabel(c.Category),
			Direction:     c.Direction,
			TotalMinor:    c.TotalMinor,
			Count:         c.Count,
		})
	}
	for _, b := range dto.Budgets {
		bv := chat.FinanceBudgetView{
			Category:   b.Category,
			LimitMinor: b.LimitMinor,
			SpentMinor: b.SpentMinor,
			Usage:      b.Usage,
		}
		// 分类预算带上中文名，结果文本与分类合计行同一口径；总预算（nil）没有标签
		if b.Category != nil {
			bv.CategoryLabel = finance.CategoryLabel(*b.Category)
		}
		out.Budgets = append(out.Budgets, bv)
	}
	return out, nil
}

// financeExpenseView 换算成对话模块的视图形状；分类中文名取自记账模块
// （避免在对话侧再抄一份分类表）。
func financeExpenseView(dto finance.ExpenseDTO) chat.FinanceExpenseView {
	return chat.FinanceExpenseView{
		ID:            dto.ID,
		AmountMinor:   dto.AmountMinor,
		Direction:     dto.Direction,
		Category:      dto.Category,
		CategoryLabel: finance.CategoryLabel(dto.Category),
		OccurredAt:    dto.OccurredAt,
		Note:          dto.Note,
	}
}
