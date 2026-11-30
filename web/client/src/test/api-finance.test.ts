import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import {
  apiCreateBudget,
  apiCreateExpense,
  apiDeleteBudget,
  apiDeleteExpense,
  apiGetFinanceStats,
  apiListBudgets,
  apiListExpenses,
  apiParseExpenseText,
  apiUpdateBudget,
  apiUpdateExpense,
} from '@/api/finance'

/** 记账接口封装（P1–P4 / F7）：路径、查询串、请求体与驼峰映射 */

let stub: FetchStub

function expenseDto(over: Record<string, unknown> = {}) {
  return {
    id: 'e-1',
    amount_minor: 3550,
    currency: 'CNY',
    direction: 'expense',
    category: 'food',
    occurred_at: '2026-11-27T12:30:00Z',
    note: '午饭',
    source: 'manual',
    created_at: '2026-11-27T12:31:00Z',
    updated_at: '2026-11-27T12:31:00Z',
    ...over,
  }
}

function budgetDto(over: Record<string, unknown> = {}) {
  return {
    id: 'b-1',
    period: 'month',
    category: null,
    limit_minor: 300000,
    alert_thresholds: [0.8],
    enabled: true,
    spent_minor: 120000,
    usage: 0.4,
    alerted_thresholds: [],
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-01T00:00:00Z',
    ...over,
  }
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('流水接口封装', () => {
  it('列表：映射驼峰字段、分页与筛选合计', async () => {
    stub.on('GET', '/expenses', () =>
      envelope({
        list: [
          expenseDto(),
          expenseDto({ id: 'e-2', direction: 'income', category: 'salary', amount_minor: 500000, note: '' }),
        ],
        total: 2,
        page: 1,
        page_size: 20,
        sum: { expense_minor: 3550, income_minor: 500000 },
      }),
    )
    const result = await apiListExpenses()
    expect(result.total).toBe(2)
    expect(result.pageSize).toBe(20)
    expect(result.sum).toEqual({ expenseMinor: 3550, incomeMinor: 500000 })
    expect(result.list[0]).toMatchObject({
      id: 'e-1',
      amountMinor: 3550,
      direction: 'expense',
      category: 'food',
      occurredAt: '2026-11-27T12:30:00Z',
    })
    expect(result.list[1].direction).toBe('income')
  })

  it('列表：from/to/direction/category/分页进查询串', async () => {
    stub.on('GET', '/expenses', () =>
      envelope({ list: [], total: 0, page: 2, page_size: 20, sum: { expense_minor: 0, income_minor: 0 } }),
    )
    await apiListExpenses({
      from: '2026-11-01T00:00:00.000Z',
      to: '2026-11-30T23:59:59.999Z',
      direction: 'expense',
      category: 'food',
      q: '午饭',
      page: 2,
      pageSize: 20,
    })
    const url = stub.calls[0].url
    expect(url).toContain('/expenses?')
    expect(url).toContain('from=2026-11-01T00%3A00%3A00.000Z')
    expect(url).toContain('to=2026-11-30T23%3A59%3A59.999Z')
    expect(url).toContain('direction=expense')
    expect(url).toContain('category=food')
    expect(url).toContain(encodeURIComponent('午饭'))
    expect(url).toContain('page=2')
    expect(url).toContain('page_size=20')
  })

  it('创建：驼峰入参转 snake_case，可选字段省略时不出现', async () => {
    stub.on('POST', '/expenses', (call) => envelope(expenseDto(call.body as Record<string, unknown>)))
    await apiCreateExpense({ amountMinor: 3550, direction: 'expense', category: 'food' })
    const body = stub.calls[0].body as Record<string, unknown>
    expect(body).toEqual({ amount_minor: 3550, direction: 'expense', category: 'food' })
  })

  it('创建：带时间与备注时一并提交', async () => {
    stub.on('POST', '/expenses', () => envelope(expenseDto()))
    await apiCreateExpense({
      amountMinor: 100,
      direction: 'income',
      category: 'bonus',
      occurredAt: '2026-11-27T12:30:00Z',
      note: '奖金',
    })
    const body = stub.calls[0].body as Record<string, unknown>
    expect(body.occurred_at).toBe('2026-11-27T12:30:00Z')
    expect(body.note).toBe('奖金')
    expect(body.direction).toBe('income')
  })

  it('修改：只提交提供的字段（显式空串备注表示清除）', async () => {
    // 桩回显请求体，验证响应映射走的是服务端返回的完整流水
    stub.on('PATCH', '/expenses/e-1', (call) =>
      envelope(expenseDto(call.body as Record<string, unknown>)),
    )
    const updated = await apiUpdateExpense('e-1', { note: '', amountMinor: 4200 })
    expect(updated.note).toBe('')
    expect(updated.amountMinor).toBe(4200)
    const body = stub.calls[0].body as Record<string, unknown>
    expect(JSON.stringify(body)).toBe(JSON.stringify({ amount_minor: 4200, note: '' }))
  })

  it('删除：DELETE 请求到流水路径，204 无响应体', async () => {
    stub.on('DELETE', '/expenses/e-1', () => new Response(null, { status: 204 }))
    await apiDeleteExpense('e-1')
    expect(stub.calls[0].method).toBe('DELETE')
    expect(stub.calls[0].url.endsWith('/expenses/e-1')).toBe(true)
  })

  it('一句话解析：请求体带 text，响应映射成创建入参（驼峰，缺字段不出现）', async () => {
    stub.on('POST', '/expenses/parse', () =>
      envelope({
        amount_minor: 2350,
        direction: 'expense',
        category: 'transport',
        occurred_at: '2026-11-28T10:00:00Z',
        note: '打车',
      }),
    )
    const parsed = await apiParseExpenseText('打车 23.5 微信')
    expect(stub.calls[0].body).toEqual({ text: '打车 23.5 微信' })
    expect(parsed).toEqual({
      amountMinor: 2350,
      direction: 'expense',
      category: 'transport',
      occurredAt: '2026-11-28T10:00:00Z',
      note: '打车',
    })
  })
})

describe('月度统计接口封装', () => {
  it('映射月份、合计、分类与按天数据；缺省不发 month 参数', async () => {
    stub.on('GET', '/finance/stats', () =>
      envelope({
        month: '2026-11',
        expense_total_minor: 3550,
        income_total_minor: 500000,
        by_category: [
          { category: 'food', direction: 'expense', total_minor: 3550, count: 2 },
          { category: 'salary', direction: 'income', total_minor: 500000, count: 1 },
        ],
        by_day: [{ date: '2026-11-27', expense_minor: 3550, income_minor: 0 }],
        budgets: [],
      }),
    )
    const stats = await apiGetFinanceStats()
    expect(stub.calls[0].url).toBe('/api/v1/finance/stats')
    expect(stats.month).toBe('2026-11')
    expect(stats.expenseTotalMinor).toBe(3550)
    expect(stats.incomeTotalMinor).toBe(500000)
    expect(stats.byCategory[0]).toEqual({
      category: 'food',
      direction: 'expense',
      totalMinor: 3550,
      count: 2,
    })
    expect(stats.byDay[0]).toEqual({ date: '2026-11-27', expenseMinor: 3550, incomeMinor: 0 })
    expect(stats.budgets).toEqual([])
  })

  it('指定月份时 month 进查询串；预算带实时字段映射', async () => {
    stub.on('GET', '/finance/stats', () =>
      envelope({
        month: '2026-10',
        expense_total_minor: 0,
        income_total_minor: 0,
        by_category: [],
        by_day: [],
        budgets: [budgetDto({ category: 'food', usage: 0.8, alerted_thresholds: [0.8] })],
      }),
    )
    const stats = await apiGetFinanceStats('2026-10')
    expect(stub.calls[0].url).toContain('month=2026-10')
    const budget = stats.budgets[0]
    expect(budget).toMatchObject({
      id: 'b-1',
      period: 'month',
      category: 'food',
      limitMinor: 300000,
      alertThresholds: [0.8],
      spentMinor: 120000,
      usage: 0.8,
      alertedThresholds: [0.8],
    })
  })
})

describe('预算接口封装', () => {
  it('列表：映射驼峰字段；category 为 null 表示总预算', async () => {
    stub.on('GET', '/budgets', () =>
      envelope({
        list: [budgetDto(), budgetDto({ id: 'b-2', category: 'food' })],
      }),
    )
    const budgets = await apiListBudgets()
    expect(budgets[0].category).toBeNull()
    expect(budgets[1].category).toBe('food')
    expect(budgets[1].limitMinor).toBe(300000)
  })

  it('创建：总预算 category 显式 null；分类预算带 category', async () => {
    stub.on('POST', '/budgets', () => envelope(budgetDto()))
    await apiCreateBudget({ period: 'month', category: null, limitMinor: 300000 })
    expect(stub.calls[0].body).toEqual({ period: 'month', category: null, limit_minor: 300000 })

    stub.on('POST', '/budgets', () => envelope(budgetDto({ category: 'food' })))
    await apiCreateBudget({ period: 'month', category: 'food', limitMinor: 150000 })
    expect(stub.calls[1].body).toEqual({ period: 'month', category: 'food', limit_minor: 150000 })
  })

  it('修改：只提交提供的字段', async () => {
    stub.on('PATCH', '/budgets/b-1', () => envelope(budgetDto({ limit_minor: 400000 })))
    const updated = await apiUpdateBudget('b-1', { limitMinor: 400000 })
    expect(updated.limitMinor).toBe(400000)
    const body = stub.calls[0].body as Record<string, unknown>
    expect(JSON.stringify(body)).toBe(JSON.stringify({ limit_minor: 400000 }))
  })

  it('删除：DELETE 请求到预算路径', async () => {
    stub.on('DELETE', '/budgets/b-1', () => new Response(null, { status: 204 }))
    await apiDeleteBudget('b-1')
    expect(stub.calls[0].method).toBe('DELETE')
    expect(stub.calls[0].url.endsWith('/budgets/b-1')).toBe(true)
  })
})
