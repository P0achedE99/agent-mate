package finance

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 单元测试用的假实现：内存存储、脚本化模型、记录调用的通知器。
// 不连任何真实外部服务。

// fakeStore 是内存版 store：行为与 Repo 对齐（同样的过滤与排序语义），
// 并记录 MergeBudgetAlert 的调用供告警用例断言。
type fakeStore struct {
	expenses map[string]*Expense
	budgets  map[string]*Budget

	// mergeCalls 记录每次 MergeBudgetAlert 的入参（按调用顺序）。
	mergeCalls []mergeCall
	// mergeFails 非空时 MergeBudgetAlert 返回该错误（模拟数据库故障）。
	mergeFails error
	// sumFails 非空时 SumExpenseInRange 返回该错误。
	sumFails error
	// insertBudgetErr 非空时 InsertBudget 返回该错误（模拟唯一约束冲突）。
	insertBudgetErr error
}

type mergeCall struct {
	UserID    string
	BudgetID  string
	Period    string
	Threshold float64
}

func newFakeStore() *fakeStore {
	return &fakeStore{expenses: map[string]*Expense{}, budgets: map[string]*Budget{}}
}

func (f *fakeStore) InsertExpense(_ context.Context, e *Expense) error {
	cp := *e
	f.expenses[e.ID] = &cp
	return nil
}

func (f *fakeStore) GetExpense(_ context.Context, userID, id string) (*Expense, error) {
	if e, ok := f.expenses[id]; ok && e.UserID == userID {
		cp := *e
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeStore) UpdateExpense(_ context.Context, e *Expense) (bool, error) {
	if old, ok := f.expenses[e.ID]; ok && old.UserID == e.UserID {
		cp := *e
		f.expenses[e.ID] = &cp
		return true, nil
	}
	return false, nil
}

func (f *fakeStore) DeleteExpense(_ context.Context, userID, id string) (bool, error) {
	if e, ok := f.expenses[id]; ok && e.UserID == userID {
		delete(f.expenses, id)
		return true, nil
	}
	return false, nil
}

// filterExpenses 与 Repo 的 expenseFilter 同语义的内存过滤。
func (f *fakeStore) filterExpenses(userID string, fl ListFilter) []Expense {
	var out []Expense
	for _, e := range f.expenses {
		if e.UserID != userID {
			continue
		}
		if fl.From != nil && e.OccurredAt.Before(*fl.From) {
			continue
		}
		if fl.To != nil && e.OccurredAt.After(*fl.To) {
			continue
		}
		if fl.Direction != "" && e.Direction != fl.Direction {
			continue
		}
		if fl.Category != "" && e.Category != fl.Category {
			continue
		}
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].OccurredAt.Equal(out[j].OccurredAt) {
			return out[i].OccurredAt.After(out[j].OccurredAt)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

func (f *fakeStore) ListExpenses(_ context.Context, userID string, fl ListFilter, offset, limit int) ([]Expense, int64, error) {
	all := f.filterExpenses(userID, fl)
	if offset >= len(all) {
		return []Expense{}, int64(len(all)), nil
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], int64(len(all)), nil
}

func (f *fakeStore) SumExpenses(_ context.Context, userID string, fl ListFilter) (SumResult, error) {
	var sum SumResult
	for _, e := range f.filterExpenses(userID, fl) {
		if e.Direction == DirectionIncome {
			sum.IncomeMinor += e.AmountMinor
		} else {
			sum.ExpenseMinor += e.AmountMinor
		}
	}
	return sum, nil
}

func (f *fakeStore) StatsByCategory(_ context.Context, userID string, from, to time.Time) ([]CategoryStatRow, error) {
	type key struct{ category, direction string }
	agg := map[key]*CategoryStatRow{}
	for _, e := range f.filterExpenses(userID, ListFilter{From: &from, To: &to}) {
		k := key{e.Category, e.Direction}
		r, ok := agg[k]
		if !ok {
			r = &CategoryStatRow{Category: e.Category, Direction: e.Direction}
			agg[k] = r
		}
		r.TotalMinor += e.AmountMinor
		r.Count++
	}
	var out []CategoryStatRow
	for _, r := range agg {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TotalMinor > out[j].TotalMinor })
	return out, nil
}

func (f *fakeStore) StatsByDay(_ context.Context, userID string, from, to time.Time) ([]DayStatRow, error) {
	type key struct {
		dayNum    int64
		direction string
	}
	agg := map[key]int64{}
	for _, e := range f.filterExpenses(userID, ListFilter{From: &from, To: &to}) {
		dayNum := (e.OccurredAt.Unix() + 28800) / 86400
		agg[key{dayNum, e.Direction}] += e.AmountMinor
	}
	var out []DayStatRow
	for k, total := range agg {
		out = append(out, DayStatRow{DayNum: k.dayNum, Direction: k.direction, TotalMinor: total})
	}
	return out, nil
}

func (f *fakeStore) InsertBudget(_ context.Context, b *Budget) error {
	if f.insertBudgetErr != nil {
		return f.insertBudgetErr
	}
	for _, other := range f.budgets {
		if other.UserID == b.UserID && other.Period == b.Period &&
			(other.Category == nil) == (b.Category == nil) &&
			(b.Category == nil || *other.Category == *b.Category) {
			return fmt.Errorf("模拟唯一约束冲突")
		}
	}
	cp := *b
	f.budgets[b.ID] = &cp
	return nil
}

func (f *fakeStore) ListBudgets(_ context.Context, userID string) ([]Budget, error) {
	var out []Budget
	for _, b := range f.budgets {
		if b.UserID == userID {
			out = append(out, *b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (f *fakeStore) GetBudget(_ context.Context, userID, id string) (*Budget, error) {
	if b, ok := f.budgets[id]; ok && b.UserID == userID {
		cp := *b
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeStore) UpdateBudget(_ context.Context, b *Budget) (bool, error) {
	if old, ok := f.budgets[b.ID]; ok && old.UserID == b.UserID {
		cp := *b
		f.budgets[b.ID] = &cp
		return true, nil
	}
	return false, nil
}

func (f *fakeStore) DeleteBudget(_ context.Context, userID, id string) (bool, error) {
	if b, ok := f.budgets[id]; ok && b.UserID == userID {
		delete(f.budgets, id)
		return true, nil
	}
	return false, nil
}

func (f *fakeStore) ListEnabledBudgets(_ context.Context) ([]Budget, error) {
	var out []Budget
	for _, b := range f.budgets {
		if b.Enabled {
			out = append(out, *b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (f *fakeStore) SumExpenseInRange(_ context.Context, userID string, from, to time.Time, category *string) (int64, error) {
	if f.sumFails != nil {
		return 0, f.sumFails
	}
	var total int64
	for _, e := range f.expenses {
		if e.UserID != userID || e.Direction != DirectionExpense {
			continue
		}
		if e.OccurredAt.Before(from) || !e.OccurredAt.Before(to) {
			continue
		}
		if category != nil && e.Category != *category {
			continue
		}
		total += e.AmountMinor
	}
	return total, nil
}

func (f *fakeStore) MergeBudgetAlert(_ context.Context, userID, budgetID, period string, threshold float64) (bool, error) {
	f.mergeCalls = append(f.mergeCalls, mergeCall{userID, budgetID, period, threshold})
	if f.mergeFails != nil {
		return false, f.mergeFails
	}
	b, ok := f.budgets[budgetID]
	if !ok || b.UserID != userID {
		return false, nil
	}
	for _, e := range b.Alerted {
		if e.Period == period && e.Threshold == threshold {
			return false, nil // 已记录过：不重复并入
		}
	}
	b.Alerted = append(b.Alerted, AlertedEntry{Period: period, Threshold: threshold})
	return true, nil
}

// fakeModel 是脚本化的一次对话模型：按顺序返回回复或错误。
type fakeModel struct {
	replies []string
	errs    []error
	calls   []fakeModelCall
}

type fakeModelCall struct {
	Messages []llmtypes.Message
	Opts     llmtypes.RequestOptions
}

func (m *fakeModel) Chat(_ context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error) {
	i := len(m.calls)
	m.calls = append(m.calls, fakeModelCall{Messages: msgs, Opts: opts})
	if i < len(m.errs) && m.errs[i] != nil {
		return nil, nil, m.errs[i]
	}
	if i >= len(m.replies) {
		return nil, nil, fmt.Errorf("fakeModel 没有更多脚本回复")
	}
	return &llmtypes.Message{Role: llmtypes.RoleAssistant, Content: m.replies[i]}, &llmtypes.Usage{}, nil
}

// fakeResolver 返回脚本化模型；err 非空时模拟渠道解析失败。
type fakeResolver struct {
	model *fakeModel
	err   error
}

func (r fakeResolver) ChatModelFor(_ context.Context, _ string) (ChatModel, string, error) {
	if r.err != nil {
		return nil, "", r.err
	}
	return r.model, "fake-chat-model", nil
}

// fakeNotifier 记录收到的通知；err 非空时 Notify 返回该错误。
type fakeNotifier struct {
	got []NotificationIn
	err error
}

func (n *fakeNotifier) Notify(_ context.Context, _ string, in NotificationIn) error {
	if n.err != nil {
		return n.err
	}
	n.got = append(n.got, in)
	return nil
}

// newTestService 组装带固定时钟的服务；now 用 UTC+8 的给定时刻。
func newTestService(st store, models ModelResolver, notifier Notifier, now time.Time) *Service {
	svc := NewService(st, models, notifier, zerolog.Nop())
	svc.now = func() time.Time { return now }
	return svc
}

// testClock 返回单测用的固定时钟时刻（UTC+8 墙上时间）。
func testClock(t *testing.T, y int, month time.Month, d, hh, mm int) time.Time {
	t.Helper()
	return time.Date(y, month, d, hh, mm, 0, 0, tzCN)
}

// errsFromTest 把任意 error 归一为业务错误（断言业务码与 HTTP 状态用）。
func errsFromTest(err error) *errs.Error { return errs.From(err) }
