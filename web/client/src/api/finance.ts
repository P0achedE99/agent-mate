/**
 * 记账接口（finance 组，P1–P4 / F7 / P5）。
 *
 * 金额一律整数「分」（amount_minor），换算成元的显示与输入逻辑在
 * components/finance/expenseForm.ts（十进制文本，不经浮点）。时间一律带时区
 * 的 ISO-8601；月份归属按 UTC+8 由后端口径决定，客户端不换算时区。
 * 分类是方向各自的固定清单（支出九类、收入四类），与后端
 * internal/module/finance/categories.go 一一对应。
 */
import { apiDelete, apiGet, apiPatch, apiPost } from './client'
import type { components } from './schema'

type ExpenseDto = components['schemas']['Expense']
type BudgetDto = components['schemas']['Budget']
type FinanceStatsDto = components['schemas']['FinanceStats']

export type ExpenseDirection = components['schemas']['Expense']['direction']

/** 支出分类固定清单（顺序与后端一致，也是下拉的展示顺序） */
export const EXPENSE_CATEGORIES = [
  'food',
  'transport',
  'shopping',
  'housing',
  'entertainment',
  'medical',
  'education',
  'social',
  'other',
] as const

/** 收入分类固定清单 */
export const INCOME_CATEGORIES = ['salary', 'bonus', 'investment', 'other'] as const

export type ExpenseCategoryKey = (typeof EXPENSE_CATEGORIES)[number]
export type IncomeCategoryKey = (typeof INCOME_CATEGORIES)[number]
export type CategoryKey = ExpenseCategoryKey | IncomeCategoryKey

/** 方向对应的分类清单；未选方向时前端用并集做「全部」筛选 */
export function categoriesOf(direction: ExpenseDirection): readonly CategoryKey[] {
  return direction === 'income' ? INCOME_CATEGORIES : EXPENSE_CATEGORIES
}

export interface ExpenseItem {
  id: string
  /** 金额，整数「分」，>0 */
  amountMinor: number
  currency: string
  direction: ExpenseDirection
  category: string
  /** 发生时间（带时区 ISO-8601） */
  occurredAt: string
  note: string
  source: components['schemas']['Expense']['source']
  createdAt: string
  updatedAt: string
}

/** 筛选条件下、不分页的收支合计 */
export interface ExpenseSum {
  expenseMinor: number
  incomeMinor: number
}

export interface ExpenseListQuery {
  /** 发生时间下界（含，带时区 ISO-8601） */
  from?: string
  /** 发生时间上界（含，带时区 ISO-8601） */
  to?: string
  direction?: ExpenseDirection
  /** 分类键，见固定清单 */
  category?: string
  /** 备注关键词（大小写不敏感包含） */
  q?: string
  page?: number
  pageSize?: number
}

export interface ExpensePage {
  list: ExpenseItem[]
  total: number
  page: number
  pageSize: number
  sum: ExpenseSum
}

/** 创建入参；也是一句话解析（/expenses/parse）的响应形状。省略的字段后端给默认值 */
export interface ExpenseCreateInput {
  amountMinor: number
  direction?: ExpenseDirection
  category?: string
  /** 发生时间（带时区 ISO-8601）；省略按现在 */
  occurredAt?: string
  note?: string
}

/** 修改入参：全部字段可选，至少提供一个（由调用方保证，空 patch 后端会 422） */
export interface ExpenseUpdateInput {
  amountMinor?: number
  direction?: ExpenseDirection
  category?: string
  occurredAt?: string
  note?: string
}

export interface BudgetItem {
  id: string
  /** 周期，当前只有 month */
  period: 'month'
  /** null 表示月度总预算 */
  category: string | null
  /** 额度（分） */
  limitMinor: number
  /** 提醒档位（已用比例，0.5–1 升序）；创建省略时后端给 [0.8] */
  alertThresholds: number[]
  enabled: boolean
  /** 当前周期该范围的支出合计（实时值） */
  spentMinor: number
  /** spentMinor / limitMinor */
  usage: number
  /** 本周期已告警过的档位 */
  alertedThresholds: number[]
  createdAt: string
  updatedAt: string
}

export interface CategoryStat {
  category: string
  direction: ExpenseDirection
  /** 该分类该方向当月合计（分） */
  totalMinor: number
  count: number
}

export interface DayStat {
  /** UTC+8 日期 YYYY-MM-DD */
  date: string
  expenseMinor: number
  incomeMinor: number
}

export interface FinanceStats {
  /** 月份键 YYYY-MM */
  month: string
  expenseTotalMinor: number
  incomeTotalMinor: number
  /** 按金额降序 */
  byCategory: CategoryStat[]
  /** 整月每天一条，没有数据的日子补零 */
  byDay: DayStat[]
  /** 该月生效（启用中）的预算，带实时字段 */
  budgets: BudgetItem[]
}

function mapExpense(dto: ExpenseDto): ExpenseItem {
  return {
    id: dto.id,
    amountMinor: dto.amount_minor,
    currency: dto.currency,
    direction: dto.direction,
    category: dto.category,
    occurredAt: dto.occurred_at,
    note: dto.note,
    source: dto.source,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

function mapBudget(dto: BudgetDto): BudgetItem {
  return {
    id: dto.id,
    period: dto.period,
    category: dto.category ?? null,
    limitMinor: dto.limit_minor,
    alertThresholds: dto.alert_thresholds,
    enabled: dto.enabled,
    spentMinor: dto.spent_minor,
    usage: dto.usage,
    alertedThresholds: dto.alerted_thresholds,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

export async function apiListExpenses(query: ExpenseListQuery = {}): Promise<ExpensePage> {
  const params = new URLSearchParams()
  if (query.from) params.set('from', query.from)
  if (query.to) params.set('to', query.to)
  if (query.direction) params.set('direction', query.direction)
  if (query.category) params.set('category', query.category)
  if (query.q) params.set('q', query.q)
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{
    list: ExpenseDto[]
    total: number
    page: number
    page_size: number
    sum: { expense_minor: number; income_minor: number }
  }>(`/expenses${qs ? `?${qs}` : ''}`)
  return {
    list: data.list.map(mapExpense),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
    sum: { expenseMinor: data.sum.expense_minor, incomeMinor: data.sum.income_minor },
  }
}

export async function apiCreateExpense(input: ExpenseCreateInput): Promise<ExpenseItem> {
  return mapExpense(
    await apiPost<ExpenseDto>('/expenses', {
      amount_minor: input.amountMinor,
      ...(input.direction !== undefined ? { direction: input.direction } : {}),
      ...(input.category !== undefined ? { category: input.category } : {}),
      ...(input.occurredAt !== undefined ? { occurred_at: input.occurredAt } : {}),
      ...(input.note !== undefined ? { note: input.note } : {}),
    }),
  )
}

export async function apiGetExpense(expenseId: string): Promise<ExpenseItem> {
  return mapExpense(await apiGet<ExpenseDto>(`/expenses/${expenseId}`))
}

/** 至少提供一个字段由调用方保证（空 patch 后端会 422） */
export async function apiUpdateExpense(
  expenseId: string,
  patch: ExpenseUpdateInput,
): Promise<ExpenseItem> {
  const body: Record<string, unknown> = {}
  if (patch.amountMinor !== undefined) body.amount_minor = patch.amountMinor
  if (patch.direction !== undefined) body.direction = patch.direction
  if (patch.category !== undefined) body.category = patch.category
  if (patch.occurredAt !== undefined) body.occurred_at = patch.occurredAt
  if (patch.note !== undefined) body.note = patch.note
  return mapExpense(await apiPatch<ExpenseDto>(`/expenses/${expenseId}`, body))
}

export async function apiDeleteExpense(expenseId: string): Promise<void> {
  await apiDelete(`/expenses/${expenseId}`)
}

/** 一句话解析（不落库）；解析结果就是一份合法的创建入参 */
export async function apiParseExpenseText(text: string): Promise<ExpenseCreateInput> {
  const dto = await apiPost<components['schemas']['ExpenseCreate']>('/expenses/parse', { text })
  return {
    amountMinor: dto.amount_minor,
    ...(dto.direction !== undefined ? { direction: dto.direction } : {}),
    ...(dto.category !== undefined ? { category: dto.category } : {}),
    ...(dto.occurred_at !== undefined ? { occurredAt: dto.occurred_at } : {}),
    ...(dto.note !== undefined ? { note: dto.note } : {}),
  }
}

export async function apiGetFinanceStats(month?: string): Promise<FinanceStats> {
  const data = await apiGet<FinanceStatsDto>(`/finance/stats${month ? `?month=${month}` : ''}`)
  return {
    month: data.month,
    expenseTotalMinor: data.expense_total_minor,
    incomeTotalMinor: data.income_total_minor,
    byCategory: data.by_category.map((entry) => ({
      category: entry.category,
      direction: entry.direction,
      totalMinor: entry.total_minor,
      count: entry.count,
    })),
    byDay: data.by_day.map((entry) => ({
      date: entry.date,
      expenseMinor: entry.expense_minor,
      incomeMinor: entry.income_minor,
    })),
    budgets: data.budgets.map(mapBudget),
  }
}

export async function apiListBudgets(): Promise<BudgetItem[]> {
  const data = await apiGet<{ list: BudgetDto[] }>('/budgets')
  return data.list.map(mapBudget)
}

export interface BudgetCreateInput {
  /** 当前只有 month */
  period: 'month'
  /** 省略或 null 表示月度总预算；给了必须是支出分类 */
  category?: string | null
  limitMinor: number
  /** 提醒档位；省略时后端取 [0.8]，页面用后端默认值不给编辑入口 */
  alertThresholds?: number[]
}

export async function apiCreateBudget(input: BudgetCreateInput): Promise<BudgetItem> {
  return mapBudget(
    await apiPost<BudgetDto>('/budgets', {
      period: input.period,
      ...(input.category !== undefined ? { category: input.category } : {}),
      limit_minor: input.limitMinor,
      ...(input.alertThresholds !== undefined
        ? { alert_thresholds: input.alertThresholds }
        : {}),
    }),
  )
}

export interface BudgetUpdateInput {
  limitMinor?: number
  alertThresholds?: number[]
  enabled?: boolean
}

/** 至少提供一个字段由调用方保证（空 patch 后端会 422） */
export async function apiUpdateBudget(
  budgetId: string,
  patch: BudgetUpdateInput,
): Promise<BudgetItem> {
  const body: Record<string, unknown> = {}
  if (patch.limitMinor !== undefined) body.limit_minor = patch.limitMinor
  if (patch.alertThresholds !== undefined) body.alert_thresholds = patch.alertThresholds
  if (patch.enabled !== undefined) body.enabled = patch.enabled
  return mapBudget(await apiPatch<BudgetDto>(`/budgets/${budgetId}`, body))
}

export async function apiDeleteBudget(budgetId: string): Promise<void> {
  await apiDelete(`/budgets/${budgetId}`)
}
