import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import FinanceView from '@/views/FinanceView.vue'
import { Select } from '@/components/ui'

/**
 * 记账页（P1–P4 / F7 预算）：一句话解析填表、金额换算提交、流水筛选与
 * 分页、行内编辑与删除、月度统计与预算的增改删与超支提示。
 * 全部走 fetch 桩，不连真实后端。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub
let wrapper: VueWrapper | null = null

const NOW = new Date('2026-11-28T10:00:00Z').getTime()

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

/** 流水桩：第一页两条（支出 + 收入），total=3 留一条给「加载更多」 */
function stubExpensesDefault() {
  stub.on('GET', '/expenses', (call) => {
    const page = Number(new URL(call.url, 'http://localhost').searchParams.get('page') ?? '1')
    if (page >= 2) {
      return envelope({
        list: [
          expenseDto({ id: 'e-3', category: 'transport', amount_minor: 2350, note: '打车', occurred_at: '2026-11-20T09:00:00Z' }),
        ],
        total: 3,
        page: 2,
        page_size: 20,
        sum: { expense_minor: 5900, income_minor: 500000 },
      })
    }
    return envelope({
      list: [
        expenseDto(),
        expenseDto({ id: 'e-2', direction: 'income', category: 'salary', amount_minor: 500000, note: '', occurred_at: '2026-11-25T08:00:00Z' }),
      ],
      total: 3,
      page: 1,
      page_size: 20,
      sum: { expense_minor: 3550, income_minor: 500000 },
    })
  })
}

function stubStatsDefault() {
  stub.on('GET', '/finance/stats', () =>
    envelope({
      month: '2026-11',
      expense_total_minor: 3550,
      income_total_minor: 500000,
      by_category: [
        { category: 'salary', direction: 'income', total_minor: 500000, count: 1 },
        { category: 'food', direction: 'expense', total_minor: 3550, count: 1 },
      ],
      by_day: [{ date: '2026-11-27', expense_minor: 3550, income_minor: 0 }],
      budgets: [],
    }),
  )
  stub.on('GET', '/budgets', () =>
    envelope({
      list: [
        // 已超支的总预算（usage > 1）+ 接近上限的分类预算（usage 达到 0.8 档）
        budgetDto({ id: 'b-over', spent_minor: 360000, usage: 1.2 }),
        budgetDto({ id: 'b-food', category: 'food', limit_minor: 4000, spent_minor: 3550, usage: 0.8875, alerted_thresholds: [0.8] }),
      ],
    }),
  )
}

async function mountFinance() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/finance', name: 'finance', component: FinanceView }],
  })
  // 等路由就绪：不等的话初始路径为空串，每例都会报一条
  // 「No match found for location with path ""」的噪音
  router.push('/finance')
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(FinanceView, {
    // 对话框经 Teleport 挂在 body 上，必须真实挂载才能查到
    attachTo: document.body,
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return wrapper
}

/** 组件树内/Teleport 后的输入框统一经 DOM 事件赋值 */
async function setInput(testid: string, value: string): Promise<void> {
  const input = document.querySelector<HTMLInputElement>(`[data-testid="${testid}"]`)
  if (!input) throw new Error(`找不到输入框 ${testid}`)
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
  await flushPromises()
}

async function clickBody(testid: string): Promise<void> {
  const button = document.querySelector<HTMLButtonElement>(`[data-testid="${testid}"]`)
  if (!button) throw new Error(`找不到按钮 ${testid}`)
  button.click()
  await flushPromises()
}

async function clickInTree(testid: string): Promise<void> {
  const view = wrapper!
  const el = view.find(`[data-testid="${testid}"]`)
  if (!el.exists()) throw new Error(`找不到元素 ${testid}`)
  await el.trigger('click')
  await flushPromises()
}

beforeEach(() => {
  // 只假 Date（固定「现在」，月份默认值可复现）；定时器保持真实
  vi.useFakeTimers({ now: NOW, toFake: ['Date'] })
  setActivePinia(createPinia())
  stub = installFetchStub()
  stubExpensesDefault()
  stubStatsDefault()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  document.body.innerHTML = ''
  vi.useRealTimers()
  stub.restore()
})

describe('记账页：记账分区', () => {
  it('默认在记账分区；标签页带 tabpanel 关联，方向键可切换', async () => {
    await mountFinance()
    const recordTab = wrapper!.find('[data-testid="finance-tab-record"]')
    expect(recordTab.attributes('aria-selected')).toBe('true')
    expect(recordTab.attributes('aria-controls')).toBe('finance-panel-record')
    expect(wrapper!.find('#finance-panel-record').attributes('role')).toBe('tabpanel')
    // 左方向键从 record 绕回到最后一个标签
    await recordTab.trigger('keydown', { key: 'ArrowRight' })
    await flushPromises()
    expect(wrapper!.find('[data-testid="finance-tab-list"]').attributes('aria-selected')).toBe('true')
    await wrapper!.find('[data-testid="finance-tab-list"]').trigger('keydown', { key: 'ArrowRight' })
    await wrapper!.find('[data-testid="finance-tab-stats"]').trigger('keydown', { key: 'ArrowRight' })
    await flushPromises()
    expect(wrapper!.find('[data-testid="finance-tab-record"]').attributes('aria-selected')).toBe('true')
  })

  it('一句话解析成功后按解析结果预填表单，并清掉上一次的提交错误', async () => {
    await mountFinance()
    // 先制造一条本地校验错误
    await clickInTree('finance-create-submit')
    expect(wrapper!.find('[data-testid="finance-create-error"]').exists()).toBe(true)

    stub.on('POST', '/expenses/parse', () =>
      envelope({
        amount_minor: 2350,
        direction: 'expense',
        category: 'transport',
        occurred_at: '2026-11-28T10:00:00Z',
        note: '打车',
      }),
    )
    await setInput('finance-quick-input', '打车 23.5 微信')
    await clickInTree('finance-quick-parse')

    // 旧红条已被清掉（修复前会一直挂着）
    expect(wrapper!.find('[data-testid="finance-create-error"]').exists()).toBe(false)

    // 预填：金额换算回元的文本（23.5 元 → "23.50"），分类与备注就位
    // （reka-ui 的 Select 不落 data-testid，用 ariaLabel 找组件断言值）
    const amount = document.querySelector<HTMLInputElement>('[data-testid="expense-create-amount"]')
    expect(amount?.value).toBe('23.50')
    const categorySelect = wrapper!.findAllComponents(Select).find((s) => s.props('ariaLabel') === '分类')
    expect(categorySelect?.props('modelValue')).toBe('transport')
    const note = document.querySelector<HTMLInputElement>('[data-testid="expense-create-note"]')
    expect(note?.value).toBe('打车')
  })

  it('提交创建：金额按元输入换算成分（35.5 → 3550），成功后清空金额与备注', async () => {
    await mountFinance()
    stub.on('POST', '/expenses', (call) => envelope(expenseDto(call.body as Record<string, unknown>)))

    await setInput('expense-create-amount', '35.5')
    await clickInTree('finance-create-submit')
    await flushPromises()

    const body = stub.calls.find((c) => c.method === 'POST' && c.url.endsWith('/expenses'))!.body as Record<string, unknown>
    expect(body.amount_minor).toBe(3550)
    expect(body.direction).toBe('expense')
    expect(body.category).toBe('other')
    // 提交成功：金额与备注清空，方向分类时间保留
    const amount = document.querySelector<HTMLInputElement>('[data-testid="expense-create-amount"]')
    expect(amount?.value).toBe('')
    const note = document.querySelector<HTMLInputElement>('[data-testid="expense-create-note"]')
    expect(note?.value).toBe('')
  })

  it('金额校验失败不发请求：空金额、算式文本都就地提示并标红金额框', async () => {
    await mountFinance()
    await clickInTree('finance-create-submit')
    expect(wrapper!.find('[data-testid="finance-create-error"]').text()).toContain('请输入金额')

    await setInput('expense-create-amount', '0.1 + 0.2')
    await clickInTree('finance-create-submit')
    expect(wrapper!.find('[data-testid="finance-create-error"]').text()).toContain('大于 0')
    expect(stub.calls.filter((c) => c.method === 'POST' && c.url.endsWith('/expenses'))).toHaveLength(0)
    // 只有金额类校验错误才标红金额框
    const amount = document.querySelector<HTMLInputElement>('[data-testid="expense-create-amount"]')
    expect(amount?.getAttribute('aria-invalid')).toBe('true')
  })

  it('新建 422 后端错误：展示后端说明，表单保留且金额不标红', async () => {
    await mountFinance()
    stub.on('POST', '/expenses', () => jsonResponse(errorEnvelope(42200, '金额超出单笔上限'), 422))
    await setInput('expense-create-amount', '35.5')
    await clickInTree('finance-create-submit')
    expect(wrapper!.find('[data-testid="finance-create-error"]').text()).toContain('金额超出单笔上限')
    // 表单保留可改后重提
    const amount = document.querySelector<HTMLInputElement>('[data-testid="expense-create-amount"]')
    expect(amount?.value).toBe('35.5')
    // 后端错误无法归到具体控件，不标红金额框
    expect(amount?.getAttribute('aria-invalid')).toBeNull()
  })

  it('解析失败：保留原文并给「重试 / 手动填写」；重试复用原文', async () => {
    await mountFinance()
    stub.on('POST', '/expenses/parse', () =>
      jsonResponse(errorEnvelope(13504, '没有识别到金额，请换种说法再试'), 422),
    )
    await setInput('finance-quick-input', '随便写点啥')
    await clickInTree('finance-quick-parse')

    const alert = wrapper!.find('[data-testid="finance-parse-failed"]')
    expect(alert.exists()).toBe(true)
    expect(alert.text()).toContain('没有识别到金额')
    expect((document.querySelector('[data-testid="finance-quick-input"]') as HTMLInputElement).value).toBe('随便写点啥')

    // 重试仍失败：输入原文不变
    await clickBody('finance-parse-retry')
    expect((document.querySelector('[data-testid="finance-quick-input"]') as HTMLInputElement).value).toBe('随便写点啥')

    // 手动填写：只收起提示，不影响表单
    await clickBody('finance-parse-manual')
    expect(wrapper!.find('[data-testid="finance-parse-failed"]').exists()).toBe(false)
  })
})

describe('记账页：流水分区', () => {
  it('挂载即按本月预取流水（from/to 覆盖本地时区整月）；切标签不重查；金额带符号', async () => {
    await mountFinance()
    // 流水在挂载时就预取好，切到分区只是把已加载的数据渲染出来
    const calls = stub.calls.filter((c) => c.method === 'GET' && c.url.includes('/expenses'))
    expect(calls).toHaveLength(1)
    await clickInTree('finance-tab-list')
    expect(stub.calls.filter((c) => c.method === 'GET' && c.url.includes('/expenses'))).toHaveLength(1)
    const params = new URL(calls[0].url, 'http://localhost').searchParams
    const fromTime = new Date(params.get('from')!).getTime()
    const toTime = new Date(params.get('to')!).getTime()
    // NOW 的本地月份（fake now = 2026-11-28T10:00Z，任何时区都在 11 月）
    expect(fromTime).toBeLessThanOrEqual(new Date(2026, 10, 15).getTime())
    expect(toTime).toBeGreaterThanOrEqual(new Date(2026, 10, 28, 23, 59, 59, 999).getTime())
    expect(toTime).toBeLessThan(new Date(2026, 11, 1).getTime())

    const list = wrapper!.find('[data-testid="finance-list"]')
    expect(list.text()).toContain('餐饮')
    expect(list.text()).toContain('午饭')
    expect(list.text()).toContain('-35.50 元')
    expect(list.text()).toContain('+5000.00 元')
    expect(wrapper!.find('[data-testid="finance-list-sum"]').text()).toContain('支出合计 35.50 元')
    expect(wrapper!.find('[data-testid="finance-list-sum"]').text()).toContain('收入合计 5000.00 元')
  })

  it('切换月份重新查询', async () => {
    await mountFinance()
    stub.calls.length = 0
    await clickInTree('finance-tab-list')
    stub.calls.length = 0
    await setInput('finance-list-month', '2026-10')
    const params = new URL(
      stub.calls.find((c) => c.url.includes('/expenses'))!.url,
      'http://localhost',
    ).searchParams
    expect(params.get('month')).toBeNull()
    // 10 月的范围：from 在 10 月、to 不越过 11 月 1 日（本地时区）
    expect(new Date(params.get('from')!).getTime()).toBeLessThanOrEqual(new Date(2026, 9, 15).getTime())
    expect(new Date(params.get('to')!).getTime()).toBeLessThan(new Date(2026, 10, 1).getTime())
  })

  it('方向与分类筛选进查询串；方向切换后原分类落回「全部」', async () => {
    await mountFinance()
    await clickInTree('finance-tab-list')
    stub.calls.length = 0

    // 先选分类「交通」（默认方向=全部，选项里含收入与支出的分类）
    let categorySelect = wrapper!.findAllComponents(Select).find((s) => s.props('ariaLabel') === '分类')
    await categorySelect!.vm.$emit('update:modelValue', 'transport')
    await flushPromises()
    expect(
      new URL(stub.calls.at(-1)!.url, 'http://localhost').searchParams.get('category'),
    ).toBe('transport')

    // 再把方向切成收入：交通不属于收入清单 → 分类筛选拉回「全部」，direction=income
    const directionSelect = wrapper!.findAllComponents(Select).find((s) => s.props('ariaLabel') === '收支方向')
    await directionSelect!.vm.$emit('update:modelValue', 'income')
    await flushPromises()
    const last = new URL(stub.calls.at(-1)!.url, 'http://localhost').searchParams
    expect(last.get('direction')).toBe('income')
    expect(last.get('category')).toBeNull()

    // 收入方向下选分类「工资」
    categorySelect = wrapper!.findAllComponents(Select).find((s) => s.props('ariaLabel') === '分类')
    await categorySelect!.vm.$emit('update:modelValue', 'salary')
    await flushPromises()
    const next = new URL(stub.calls.at(-1)!.url, 'http://localhost').searchParams
    expect(next.get('category')).toBe('salary')
  })

  it('加载更多：翻页追加且去重（桩里带与第一页重复的记录）', async () => {
    await mountFinance()
    await clickInTree('finance-tab-list')
    expect(wrapper!.findAll('[data-testid^="finance-item-"]')).toHaveLength(2)
    // 第二页里混进一条与第一页重复的记录：去重后只追加真正的新行
    stub.on('GET', '/expenses', (call) => {
      const page = Number(new URL(call.url, 'http://localhost').searchParams.get('page') ?? '1')
      if (page >= 2) {
        return envelope({
          list: [
            expenseDto({ id: 'e-3', category: 'transport', amount_minor: 2350, note: '打车', occurred_at: '2026-11-20T09:00:00Z' }),
            // 与第一页重复
            expenseDto(),
          ],
          total: 3,
          page: 2,
          page_size: 20,
          sum: { expense_minor: 5900, income_minor: 500000 },
        })
      }
      return envelope({
        list: [
          expenseDto(),
          expenseDto({ id: 'e-2', direction: 'income', category: 'salary', amount_minor: 500000, note: '', occurred_at: '2026-11-25T08:00:00Z' }),
        ],
        total: 3,
        page: 1,
        page_size: 20,
        sum: { expense_minor: 3550, income_minor: 500000 },
      })
    })
    await clickInTree('finance-load-more')
    expect(wrapper!.findAll('[data-testid^="finance-item-"]')).toHaveLength(3)
    expect(wrapper!.findAll('[data-testid="finance-item-e-1"]')).toHaveLength(1)
    const page2 = stub.calls.filter((c) => c.url.includes('/expenses') && c.url.includes('page=2'))
    expect(page2).toHaveLength(1)
  })

  it('加载更多竞态：翻页途中切月份，旧筛选的那一页被整体丢弃', async () => {
    await mountFinance()
    await clickInTree('finance-tab-list')
    // 第二页响应挂起，模拟慢网络；第一页按当前筛选月份返回
    let release!: (value: unknown) => void
    let month = '2026-11'
    stub.on('GET', '/expenses', (call) => {
      const page = Number(new URL(call.url, 'http://localhost').searchParams.get('page') ?? '1')
      if (page >= 2) {
        return new Promise((resolve) => {
          release = resolve
        })
      }
      return month === '2026-11'
        ? envelope({
            list: [
              expenseDto(),
              expenseDto({ id: 'e-2', direction: 'income', category: 'salary', amount_minor: 500000, note: '', occurred_at: '2026-11-25T08:00:00Z' }),
            ],
            total: 3,
            page: 1,
            page_size: 20,
            sum: { expense_minor: 3550, income_minor: 500000 },
          })
        : envelope({
            list: [expenseDto({ id: 'e-10', note: '十月流水', occurred_at: '2026-10-15T08:00:00Z', amount_minor: 100 })],
            total: 1,
            page: 1,
            page_size: 20,
            sum: { expense_minor: 100, income_minor: 0 },
          })
    })

    // 先发起翻页：第二页挂起在途
    await clickInTree('finance-load-more')
    // 翻页未返回时切到十月：触发 load()，序号推进
    month = '2026-10'
    await setInput('finance-list-month', '2026-10')
    expect(wrapper!.find('[data-testid="finance-item-e-10"]').exists()).toBe(true)

    // 放行迟到的第二页（属于十一月的旧筛选）
    release(
      envelope({
        list: [expenseDto({ id: 'e-99' })],
        total: 3,
        page: 2,
        page_size: 20,
        sum: { expense_minor: 5900, income_minor: 500000 },
      }),
    )
    await flushPromises()

    // 旧页被丢弃：十月列表没被追加，total 与合计也没被旧页覆盖
    expect(wrapper!.find('[data-testid="finance-item-e-99"]').exists()).toBe(false)
    expect(wrapper!.findAll('[data-testid^="finance-item-"]')).toHaveLength(1)
    expect(wrapper!.find('[data-testid="finance-list-sum"]').text()).toContain('支出合计 1.00 元')
  })

  it('月份输入清空：不发请求，输入框回落到当前筛选的月份', async () => {
    await mountFinance()
    await clickInTree('finance-tab-list')
    stub.calls.length = 0
    await setInput('finance-list-month', '')
    // 列表仍是原月份的数据，输入框也回到该月份，不发新请求
    expect(stub.calls.filter((c) => c.method === 'GET' && c.url.includes('/expenses'))).toHaveLength(0)
    expect(wrapper!.find('[data-testid="finance-item-e-1"]').exists()).toBe(true)
    const monthInput = document.querySelector<HTMLInputElement>('[data-testid="finance-list-month"]')
    expect(monthInput?.value).toBe('2026-11')
  })

  it('编辑/删除后的整页重查是静默的：不回骨架、已展开的页数保留（修复前会失败）', async () => {
    // 动态桩：共 45 条，每页 20（第 3 页 5 条）；同一页每次返回一致的 ID
    const idsOf = (page: number) =>
      Array.from({ length: page === 3 ? 5 : 20 }, (_, i) => `e-${(page - 1) * 20 + i + 1}`)
    const pageEnvelope = (page: number, total: number, expenseMinor: number) =>
      envelope({
        list: idsOf(page).map((id) => expenseDto({ id })),
        total,
        page,
        page_size: 20,
        sum: { expense_minor: expenseMinor, income_minor: 0 },
      })
    stub.on('GET', '/expenses', (call) => {
      const page = Number(new URL(call.url, 'http://localhost').searchParams.get('page') ?? '1')
      return pageEnvelope(page, 45, 3550)
    })
    await mountFinance()
    await clickInTree('finance-tab-list')
    await clickInTree('finance-load-more')
    expect(wrapper!.findAll('[data-testid^="finance-item-"]')).toHaveLength(40)

    // 编辑 e-1 的金额（空 patch 不发请求）：静默重查（多页并行）挂起期间列表不塌回骨架
    stub.on('PATCH', '/expenses/e-1', () => envelope(expenseDto({ amount_minor: 4200 })))
    await clickInTree('finance-edit-e-1')
    await flushPromises()
    await setInput('expense-edit-amount', '42')
    const releaseEdit: Array<() => void> = []
    stub.on('GET', '/expenses', (call) => {
      const page = Number(new URL(call.url, 'http://localhost').searchParams.get('page') ?? '1')
      return new Promise((resolve) => {
        releaseEdit.push(() =>
          resolve({
            list: idsOf(page).map((id) =>
              id === 'e-1' ? expenseDto({ id, amount_minor: 4200 }) : expenseDto({ id }),
            ),
            total: 45,
            page,
            page_size: 20,
            sum: { expense_minor: 4200, income_minor: 0 },
          }),
        )
      })
    })
    await clickBody('expense-edit-submit')
    // 重查在途：骨架不出现、40 行保留（修复前整页被骨架替换）
    expect(wrapper!.find('[data-testid="finance-list-loading"]').exists()).toBe(false)
    expect(wrapper!.findAll('[data-testid^="finance-item-"]')).toHaveLength(40)
    // 按已展开的条数取回相应的页数：page=1 与 page=2 各一份
    const editPages = stub.calls
      .filter((c) => c.method === 'GET' && c.url.includes('/expenses'))
      .slice(-2)
      .map((c) => new URL(c.url, 'http://localhost').searchParams.get('page'))
    expect(editPages).toEqual(['1', '2'])
    for (const release of releaseEdit) release()
    await flushPromises()
    expect(wrapper!.findAll('[data-testid^="finance-item-"]')).toHaveLength(40)
    expect(wrapper!.find('[data-testid="finance-list-sum"]').text()).toContain('支出合计 42.00 元')

    // 删除 e-2 成功：同样静默重查，行数与页数保留
    stub.on('DELETE', '/expenses/e-2', () => new Response(null, { status: 204 }))
    await clickInTree('finance-delete-e-2')
    await flushPromises()
    const releaseDelete: Array<() => void> = []
    stub.on('GET', '/expenses', (call) => {
      const page = Number(new URL(call.url, 'http://localhost').searchParams.get('page') ?? '1')
      return new Promise((resolve) => {
        releaseDelete.push(() =>
          resolve({
            list: idsOf(page)
              .filter((id) => id !== 'e-2')
              .map((id) => expenseDto({ id })),
            total: 44,
            page,
            page_size: 20,
            sum: { expense_minor: 4200, income_minor: 0 },
          }),
        )
      })
    })
    await clickBody('finance-delete-confirm-button')
    expect(wrapper!.find('[data-testid="finance-list-loading"]').exists()).toBe(false)
    expect(wrapper!.findAll('[data-testid^="finance-item-"]')).toHaveLength(40)
    for (const release of releaseDelete) release()
    await flushPromises()
    expect(wrapper!.find('[data-testid="finance-item-e-2"]').exists()).toBe(false)
    expect(wrapper!.findAll('[data-testid^="finance-item-"]')).toHaveLength(39)
  })

  it('行内编辑：只提交变化的字段（金额 35.50 → 42），合计行与列表来自重查', async () => {
    await mountFinance()
    await clickInTree('finance-tab-list')
    await clickInTree('finance-edit-e-1')
    await flushPromises()

    const dialog = document.querySelector('[data-testid="expense-edit-form"]')
    expect(dialog).not.toBeNull()
    stub.on('PATCH', '/expenses/e-1', (call) =>
      envelope(expenseDto(call.body as Record<string, unknown>)),
    )
    // PATCH 成功后整页重查：桩改成改后金额的列表与合计
    stub.on('GET', '/expenses', () =>
      envelope({
        list: [
          expenseDto({ amount_minor: 4200 }),
          expenseDto({ id: 'e-2', direction: 'income', category: 'salary', amount_minor: 500000, note: '', occurred_at: '2026-11-25T08:00:00Z' }),
        ],
        total: 3,
        page: 1,
        page_size: 20,
        sum: { expense_minor: 4200, income_minor: 500000 },
      }),
    )
    await setInput('expense-edit-amount', '42')
    await clickBody('expense-edit-submit')

    const patchCall = stub.calls.find((c) => c.method === 'PATCH')
    expect(patchCall).not.toBeUndefined()
    expect(patchCall!.url.endsWith('/expenses/e-1')).toBe(true)
    expect(patchCall!.body).toEqual({ amount_minor: 4200 })
    // 列表行与合计行都来自重查结果（修复前合计停留在 35.50）
    expect(wrapper!.find('[data-testid="finance-item-e-1"]').text()).toContain('-42.00 元')
    expect(wrapper!.find('[data-testid="finance-list-sum"]').text()).toContain('支出合计 42.00 元')
    // 对话框关闭
    expect(document.querySelector('[data-testid="expense-edit-form"]')).toBeNull()
  })

  it('行内编辑改成收入：支出筛选下该行消失，patch 带方向与重置后的分类', async () => {
    // 方向感知的桩：支出筛选只回支出行；编辑生效后 e-1 变成收入
    let edited = false
    stub.on('GET', '/expenses', (call) => {
      const params = new URL(call.url, 'http://localhost').searchParams
      const direction = params.get('direction')
      const rows = [
        expenseDto(edited ? { direction: 'income', category: 'other' } : {}),
        expenseDto({ id: 'e-2', direction: 'income', category: 'salary', amount_minor: 500000, note: '', occurred_at: '2026-11-25T08:00:00Z' }),
      ]
      const filtered =
        direction === 'expense'
          ? rows.filter((r) => r.direction === 'expense')
          : direction === 'income'
            ? rows.filter((r) => r.direction === 'income')
            : rows
      return envelope({
        list: filtered,
        total: filtered.length,
        page: 1,
        page_size: 20,
        sum: {
          expense_minor: filtered.some((r) => r.direction === 'expense') ? 3550 : 0,
          income_minor: filtered.some((r) => r.direction === 'income') ? 500000 : 0,
        },
      })
    })
    stub.on('PATCH', '/expenses/e-1', (call) => {
      edited = true
      return envelope({
        ...expenseDto(),
        ...(call.body as Record<string, unknown>),
        direction: 'income',
        category: 'other',
      })
    })

    await mountFinance()
    await clickInTree('finance-tab-list')
    // 切到「支出」方向筛选：只剩 e-1
    const directionSelect = wrapper!.findAllComponents(Select).find((s) => s.props('ariaLabel') === '收支方向')
    await directionSelect!.vm.$emit('update:modelValue', 'expense')
    await flushPromises()
    expect(wrapper!.findAll('[data-testid^="finance-item-"]')).toHaveLength(1)

    // 编辑：方向改成收入，分类随之重置为 other
    await clickInTree('finance-edit-e-1')
    await flushPromises()
    const editDirection = wrapper!
      .findAllComponents(Select)
      .filter((s) => s.props('ariaLabel') === '收支方向')
      .find((s) => (s.element as HTMLElement).closest('[data-testid="expense-edit-form"]'))
    await editDirection!.vm.$emit('update:modelValue', 'income')
    await flushPromises()
    await clickBody('expense-edit-submit')

    const patchCall = stub.calls.find((c) => c.method === 'PATCH')
    expect(patchCall!.body).toEqual({ direction: 'income', category: 'other' })
    await flushPromises()
    // 重查后的支出筛选：该行已不符合筛选 → 空态，合计归零（修复前该行会留在支出列表里）
    expect(wrapper!.find('[data-testid="finance-item-e-1"]').exists()).toBe(false)
    expect(wrapper!.find('[data-testid="finance-list-empty"]').exists()).toBe(true)
    expect(wrapper!.find('[data-testid="finance-list-sum"]').text()).toContain('支出合计 0.00 元')
  })

  it('编辑对话框空 patch：直接保存不发请求，对话框直接关闭', async () => {
    await mountFinance()
    await clickInTree('finance-tab-list')
    await clickInTree('finance-edit-e-1')
    await flushPromises()
    await clickBody('expense-edit-submit')
    expect(stub.calls.some((c) => c.method === 'PATCH')).toBe(false)
    expect(document.querySelector('[data-testid="expense-edit-form"]')).toBeNull()
  })

  it('带秒原值：未改动时间提交时不带 occurred_at（空 patch 直接关闭），只改金额不截秒', async () => {
    // 原值带微秒（智能体记的账省略时间时后端取 now()，正是这种形态）
    stub.on('GET', '/expenses', () =>
      envelope({
        list: [expenseDto({ id: 'e-s', occurred_at: '2026-11-27T12:30:45.123456Z', note: '秒级时间' })],
        total: 1,
        page: 1,
        page_size: 20,
        sum: { expense_minor: 3550, income_minor: 0 },
      }),
    )
    await mountFinance()
    await clickInTree('finance-tab-list')
    await clickInTree('finance-edit-e-s')
    await flushPromises()

    // 修复前：时刻比较把「秒被截掉」当成变化，发出 occurred_at 并截成 :00
    await clickBody('expense-edit-submit')
    expect(stub.calls.some((c) => c.method === 'PATCH')).toBe(false)
    expect(document.querySelector('[data-testid="expense-edit-form"]')).toBeNull()

    // 只改金额：patch 只有金额字段，occurred_at 不因秒被截而误发
    await clickInTree('finance-edit-e-s')
    await flushPromises()
    stub.on('PATCH', '/expenses/e-s', (call) => envelope(expenseDto(call.body as Record<string, unknown>)))
    await setInput('expense-edit-amount', '42')
    await clickBody('expense-edit-submit')
    expect(stub.calls.find((c) => c.method === 'PATCH')!.body).toEqual({ amount_minor: 4200 })
  })

  it('删除：二次确认后删除，列表与合计行来自重查；删到空列表合计归零', async () => {
    await mountFinance()
    await clickInTree('finance-tab-list')
    await clickInTree('finance-delete-e-2')
    // 确认框出现且描述里带条目摘要（分类 + 金额）
    expect(document.querySelector('[data-testid="finance-delete-confirm"]')).not.toBeNull()
    expect(document.body.textContent).toContain('工资')

    stub.on('DELETE', '/expenses/e-2', () => new Response(null, { status: 204 }))
    // 删除成功后整页重查：桩改成只剩支出一行
    stub.on('GET', '/expenses', () =>
      envelope({
        list: [expenseDto()],
        total: 1,
        page: 1,
        page_size: 20,
        sum: { expense_minor: 3550, income_minor: 0 },
      }),
    )
    await clickBody('finance-delete-confirm-button')
    const deleteCall = stub.calls.find((c) => c.method === 'DELETE')
    expect(deleteCall!.url.endsWith('/expenses/e-2')).toBe(true)
    expect(wrapper!.find('[data-testid="finance-item-e-2"]').exists()).toBe(false)
    // 修复前合计停留在删除前的值（收入合计 5000.00 元）
    expect(wrapper!.find('[data-testid="finance-list-sum"]').text()).toContain('收入合计 0.00 元')

    // 删掉最后一条：空态，合计也归零（修复前空列表还挂着「支出合计 35.50 元」）
    stub.on('DELETE', '/expenses/e-1', () => new Response(null, { status: 204 }))
    stub.on('GET', '/expenses', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 20, sum: { expense_minor: 0, income_minor: 0 } }),
    )
    await clickInTree('finance-delete-e-1')
    await clickBody('finance-delete-confirm-button')
    expect(wrapper!.find('[data-testid="finance-list-empty"]').exists()).toBe(true)
    expect(wrapper!.find('[data-testid="finance-list-sum"]').text()).toContain('支出合计 0.00 元')
  })
})

describe('记账页：统计与预算分区', () => {
  it('切到统计分区：概览三卡、分类占比与月份推进', async () => {
    await mountFinance()
    await clickInTree('finance-tab-stats')
    await flushPromises()

    // 统计与预算并行加载
    expect(stub.calls.some((c) => c.url.includes('/finance/stats') && c.url.includes('month=2026-11'))).toBe(true)
    expect(stub.calls.some((c) => c.url.endsWith('/budgets'))).toBe(true)

    expect(wrapper!.find('[data-testid="finance-stat-expense"]').text()).toContain('35.50 元')
    expect(wrapper!.find('[data-testid="finance-stat-income"]').text()).toContain('5000.00 元')
    // 结余 = 5000.00 − 35.50 = 4964.50，为正带加号
    expect(wrapper!.find('[data-testid="finance-stat-balance"]').text()).toContain('+4964.50 元')

    const bars = wrapper!.find('[data-testid="finance-category-bars"]')
    expect(bars.text()).toContain('工资')
    expect(bars.text()).toContain('餐饮')

    // 月份推进：上个月带 month=2026-10 重新查询
    await clickInTree('finance-stats-prev-month')
    expect(stub.calls.some((c) => c.url.includes('/finance/stats') && c.url.includes('month=2026-10'))).toBe(true)
  })

  it('统计区加载失败后重试：按当前选中月份重新请求并恢复（修复前请求月份是事件对象）', async () => {
    await mountFinance()
    stub.on('GET', '/finance/stats', () => jsonResponse(errorEnvelope(50000, '服务暂时不可用'), 500))
    await clickInTree('finance-tab-stats')
    await flushPromises()
    expect(wrapper!.find('[data-testid="finance-stats-error"]').exists()).toBe(true)

    stub.on('GET', '/finance/stats', () =>
      envelope({
        month: '2026-11',
        expense_total_minor: 3550,
        income_total_minor: 500000,
        by_category: [],
        by_day: [],
        budgets: [],
      }),
    )
    stub.calls.length = 0
    await clickInTree('finance-stats-retry')
    const retryCall = stub.calls.find((c) => c.url.includes('/finance/stats'))
    // 修复前：@click 直接绑 loadStats，鼠标事件被当成月份发出 month=[object MouseEvent]
    expect(retryCall!.url).toContain('month=2026-11')
    expect(retryCall!.url).not.toContain('Object')
    expect(wrapper!.find('[data-testid="finance-stat-expense"]').exists()).toBe(true)
  })

  it('预算：超支/接近上限徽标、进度与剩余；新建预算换算成分提交', async () => {
    await mountFinance()
    await clickInTree('finance-tab-stats')
    await flushPromises()

    const budgets = wrapper!.find('[data-testid="finance-budgets"]')
    expect(budgets.text()).toContain('已超支')
    expect(budgets.text()).toContain('接近上限')
    // 超支额 = 3600.00 − 3000.00 = 600.00 元
    expect(budgets.text()).toContain('已超支 600.00 元')

    // 新建总预算：1500 元 → 150000 分，category 显式 null
    stub.on('POST', '/budgets', () => envelope(budgetDto({ id: 'b-new' })))
    await setInput('finance-budget-amount', '1500')
    await clickInTree('finance-budget-submit')
    const createCall = stub.calls.find((c) => c.method === 'POST' && c.url.endsWith('/budgets'))
    expect(createCall!.body).toEqual({ period: 'month', category: null, limit_minor: 150000 })
  })

  it('新建预算额度非法：不发请求，就地提示', async () => {
    await mountFinance()
    await clickInTree('finance-tab-stats')
    await flushPromises()
    await setInput('finance-budget-amount', 'abc')
    await clickInTree('finance-budget-submit')
    expect(wrapper!.find('[data-testid="finance-budget-form-error"]').exists()).toBe(true)
    expect(stub.calls.some((c) => c.method === 'POST')).toBe(false)
  })

  it('预算改额度与删除', async () => {
    await mountFinance()
    await clickInTree('finance-tab-stats')
    await flushPromises()

    stub.on('PATCH', '/budgets/b-food', () => envelope(budgetDto({ id: 'b-food', category: 'food', limit_minor: 500000 })))
    await clickInTree('finance-budget-edit-b-food')
    await setInput('finance-budget-edit-amount', '5000')
    await clickBody('finance-budget-edit-submit')
    const patchCall = stub.calls.find((c) => c.method === 'PATCH')
    expect(patchCall!.url.endsWith('/budgets/b-food')).toBe(true)
    expect(patchCall!.body).toEqual({ limit_minor: 500000 })

    await clickInTree('finance-budget-delete-b-food')
    await clickBody('finance-budget-delete-button')
    const deleteCall = stub.calls.find((c) => c.method === 'DELETE')
    expect(deleteCall!.url.endsWith('/budgets/b-food')).toBe(true)
  })

  it('记账页写操作后切到统计分区会刷新实时值', async () => {
    await mountFinance()
    // 记一笔
    stub.on('POST', '/expenses', () => envelope(expenseDto()))
    await setInput('expense-create-amount', '10')
    await clickInTree('finance-create-submit')
    await flushPromises()

    stub.calls.length = 0
    await clickInTree('finance-tab-stats')
    await flushPromises()
    expect(stub.calls.some((c) => c.url.includes('/finance/stats'))).toBe(true)
    expect(stub.calls.some((c) => c.url.endsWith('/budgets'))).toBe(true)
  })

  it('统计区月份选择在切分区后保留', async () => {
    await mountFinance()
    await clickInTree('finance-tab-stats')
    await flushPromises()
    await clickInTree('finance-stats-prev-month')
    expect(stub.calls.some((c) => c.url.includes('/finance/stats') && c.url.includes('month=2026-10'))).toBe(true)

    // 切走再切回来：重挂载仍用保留的月份（修复前重置回本月 2026-11）
    stub.calls.length = 0
    await clickInTree('finance-tab-list')
    await clickInTree('finance-tab-stats')
    await flushPromises()
    expect(stub.calls.some((c) => c.url.includes('/finance/stats') && c.url.includes('month=2026-10'))).toBe(true)
    expect(stub.calls.some((c) => c.url.includes('/finance/stats') && c.url.includes('month=2026-11'))).toBe(false)
  })

  it('统计区月份清空：不发请求，输入框回落到选中月份；翻月按选中月份计算', async () => {
    await mountFinance()
    await clickInTree('finance-tab-stats')
    await flushPromises()
    stub.calls.length = 0
    await setInput('finance-stats-month', '')
    expect(stub.calls.filter((c) => c.url.includes('/finance/stats'))).toHaveLength(0)
    // 清空后输入框立即回落到当前选中的月份，不再一直空着（修复前一直空着）
    const monthInput = document.querySelector<HTMLInputElement>('[data-testid="finance-stats-month"]')
    expect(monthInput?.value).toBe('2026-11')

    // 翻月按选中月份（2026-11）计算；修复前 addMonths('') 会产出 NaN-NaN 并发请求
    await clickInTree('finance-stats-prev-month')
    const monthCalls = stub.calls.filter((c) => c.url.includes('/finance/stats'))
    expect(monthCalls).toHaveLength(1)
    expect(monthCalls[0]!.url).toContain('month=2026-10')
    // 输入框显示回落后的月份
    expect(monthInput?.value).toBe('2026-10')
  })

  it('分类条形宽度与百分比同口径：各占方向合计的比例', async () => {
    await mountFinance()
    await clickInTree('finance-tab-stats')
    await flushPromises()

    // 桩里工资占收入 100%、餐饮占支出 100%：两条宽度都应是 100%
    // （修复前按两方向最大值统一缩放，餐饮只有 0.7%，与「100.0%」文案对不上）
    const bars = wrapper!.findAll('[data-testid="finance-category-bars"] li')
    expect(bars).toHaveLength(2)
    expect(bars[0]!.text()).toContain('100.0%')
    expect(bars[1]!.text()).toContain('100.0%')
    for (const bar of bars) {
      const fill = bar.find('.h-full')
      expect(fill.attributes('style')).toContain('width: 100%')
    }
  })

  it('预算改额度后只重查预算：统计接口不被再次调用', async () => {
    await mountFinance()
    await clickInTree('finance-tab-stats')
    await flushPromises()
    stub.calls.length = 0
    stub.on('PATCH', '/budgets/b-food', () =>
      envelope(budgetDto({ id: 'b-food', category: 'food', limit_minor: 500000 })),
    )
    await clickInTree('finance-budget-edit-b-food')
    await setInput('finance-budget-edit-amount', '5000')
    await clickBody('finance-budget-edit-submit')
    expect(stub.calls.some((c) => c.url.includes('/finance/stats'))).toBe(false)
    expect(stub.calls.some((c) => c.url.endsWith('/budgets'))).toBe(true)
  })

  it('新建预算 409 冲突：展示后端说明，金额保留', async () => {
    await mountFinance()
    await clickInTree('finance-tab-stats')
    await flushPromises()
    stub.on('POST', '/budgets', () => jsonResponse(errorEnvelope(13503, '该范围已存在预算，请直接修改额度'), 409))
    await setInput('finance-budget-amount', '1500')
    await clickInTree('finance-budget-submit')
    expect(wrapper!.find('[data-testid="finance-budget-form-error"]').text()).toContain('已存在预算')
    expect((document.querySelector('[data-testid="finance-budget-amount"]') as HTMLInputElement).value).toBe('1500')
  })
})
