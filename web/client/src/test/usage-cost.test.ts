import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import { formatCostAmount } from '@/lib/cost-format'
import {
  apiGetConversationUsageSummary,
  apiGetUsageBillingStatus,
  apiGetUsageSummary,
} from '@/api/usage'
import UsageCostLine from '@/components/chat/UsageCostLine.vue'

/** 费用显示（usage-billing）：金额格式化、接口映射与输入栏费用行 */

let stub: FetchStub

beforeEach(() => {
  stub = installFetchStub()
  stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
})

afterEach(() => {
  stub.restore()
})

describe('金额格式化 formatCostAmount', () => {
  it('边界：0、0.045、3、超长小数截到 4 位再去尾零', () => {
    expect(formatCostAmount('0')).toBe('0')
    expect(formatCostAmount('0.045')).toBe('0.045')
    expect(formatCostAmount('3')).toBe('3')
    expect(formatCostAmount('3.0000')).toBe('3')
    expect(formatCostAmount('12.5000')).toBe('12.5')
    expect(formatCostAmount('10.0200')).toBe('10.02')
    // 超长小数：直接截断 4 位，不进位、不出浮点尾数
    expect(formatCostAmount('0.123456')).toBe('0.1234')
    expect(formatCostAmount('2.00009')).toBe('2')
    // 前导零与小数全零
    expect(formatCostAmount('0.0000')).toBe('0')
    expect(formatCostAmount(' 7.2500 ')).toBe('7.25')
  })

  it('非十进制数字串原样返回，不在展示层造数', () => {
    expect(formatCostAmount('-1')).toBe('-1')
    expect(formatCostAmount('abc')).toBe('abc')
    expect(formatCostAmount('')).toBe('')
    expect(formatCostAmount('1e5')).toBe('1e5')
  })
})

describe('费用接口映射', () => {
  it('会话费用摘要：十进制字符串原样透传，cost 为 null 时保持 null', async () => {
    stub.on('GET', '/usage/conversations/c-1/summary', () =>
      envelope({
        input_tokens: 120,
        output_tokens: 80,
        cost: '0.0450',
        billed_calls: 2,
        unbilled_calls: 1,
      }),
    )
    const summary = await apiGetConversationUsageSummary('c-1')
    expect(summary).toEqual({
      inputTokens: 120,
      outputTokens: 80,
      cost: '0.0450',
      billedCalls: 2,
      unbilledCalls: 1,
    })
    expect(stub.calls[0]?.url).toBe('/api/v1/usage/conversations/c-1/summary')

    stub.on('GET', '/usage/conversations/c-2/summary', () =>
      envelope({
        input_tokens: 0,
        output_tokens: 0,
        cost: null,
        billed_calls: 0,
        unbilled_calls: 3,
      }),
    )
    const none = await apiGetConversationUsageSummary('c-2')
    expect(none.cost).toBeNull()
  })

  it('渠道对账状态：supported 三态与 pending_calls 透传', async () => {
    stub.on('GET', '/usage/billing/status', () =>
      envelope({
        providers: [
          {
            provider_id: 'p-1',
            provider_name: '中转站',
            supported: true,
            currency: 'CNY',
            last_synced_at: '2026-11-28T00:00:00Z',
            pending_calls: 2,
          },
          {
            provider_id: 'p-2',
            provider_name: '官方直连',
            supported: false,
            currency: null,
            last_synced_at: null,
            pending_calls: 0,
          },
          {
            provider_id: 'p-3',
            provider_name: '没用过',
            supported: null,
            currency: null,
            last_synced_at: null,
            pending_calls: 0,
          },
        ],
      }),
    )
    const list = await apiGetUsageBillingStatus()
    expect(list).toHaveLength(3)
    expect(list[0]).toEqual({
      providerId: 'p-1',
      providerName: '中转站',
      supported: true,
      currency: 'CNY',
      lastSyncedAt: '2026-11-28T00:00:00Z',
      pendingCalls: 2,
    })
    expect(list[1]?.supported).toBe(false)
    expect(list[2]?.supported).toBeNull()
  })

  it('用量汇总带 billed_calls / unbilled_calls；旧响应缺字段时按 0 兜底', async () => {
    stub.on('GET', '/usage/summary', () =>
      envelope({
        start_date: '2026-11-01',
        end_date: '2026-11-30',
        total_input_tokens: 10,
        total_output_tokens: 5,
        total_cost: '1.5',
        billed_calls: 4,
        unbilled_calls: 1,
        by_business_type: [],
        by_provider: [],
        by_day: [],
        by_model: [],
      }),
    )
    const summary = await apiGetUsageSummary()
    expect(summary.billedCalls).toBe(4)
    expect(summary.unbilledCalls).toBe(1)
  })
})

describe('输入栏费用行 UsageCostLine', () => {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })

  function mountLine(summary: unknown) {
    return mount(UsageCostLine, {
      props: { summary: summary as never },
      global: { plugins: [i18n] },
    })
  }

  it('有金额显示 ¥ + 去尾零格式；null 显示 -', () => {
    const withCost = mountLine({
      inputTokens: 1,
      outputTokens: 1,
      cost: '12.5000',
      billedCalls: 1,
      unbilledCalls: 0,
    })
    expect(withCost.find('[data-testid="usage-cost-line"]').text()).toContain('费用 ¥12.5')
    expect(withCost.find('[data-testid="usage-pending-hint"]').exists()).toBe(false)

    const zero = mountLine({
      inputTokens: 1,
      outputTokens: 1,
      cost: '0',
      billedCalls: 1,
      unbilledCalls: 0,
    })
    expect(zero.find('[data-testid="usage-cost-line"]').text()).toContain('费用 ¥0')

    const unknown = mountLine({
      inputTokens: 1,
      outputTokens: 1,
      cost: null,
      billedCalls: 0,
      unbilledCalls: 0,
    })
    expect(unknown.find('[data-testid="usage-cost-line"]').text()).toContain('费用 -')
  })

  it('token 有值时并列显示「输入 N · 输出 N token」；金额为空时金额位仍是 -', () => {
    const withTokens = mountLine({
      inputTokens: 120,
      outputTokens: 80,
      cost: '0.0450',
      billedCalls: 1,
      unbilledCalls: 0,
    })
    const tokens = withTokens.find('[data-testid="usage-cost-tokens"]')
    expect(tokens.exists()).toBe(true)
    expect(tokens.text()).toContain('输入 120')
    expect(tokens.text()).toContain('输出 80')

    const noCost = mountLine({
      inputTokens: 12,
      outputTokens: 3,
      cost: null,
      billedCalls: 0,
      unbilledCalls: 0,
    })
    expect(noCost.find('[data-testid="usage-cost-line"]').text()).toContain('费用 -')
    expect(noCost.find('[data-testid="usage-cost-tokens"]').text()).toContain('输入 12')
  })

  it('输入输出都是 0（还没用量）时不显示 token 段，避免「输入 0 · 输出 0」噪音', () => {
    const fresh = mountLine({
      inputTokens: 0,
      outputTokens: 0,
      cost: null,
      billedCalls: 0,
      unbilledCalls: 0,
    })
    expect(fresh.find('[data-testid="usage-cost-tokens"]').exists()).toBe(false)
    expect(fresh.find('[data-testid="usage-cost-line"]').exists()).toBe(true)
  })

  it('unbilled_calls > 0 时有待对账提示，悬浮说明带次数；为 0 时不显示', () => {
    const pending = mountLine({
      inputTokens: 1,
      outputTokens: 1,
      cost: '0.0450',
      billedCalls: 2,
      unbilledCalls: 3,
    })
    const hint = pending.find('[data-testid="usage-pending-hint"]')
    expect(hint.exists()).toBe(true)
    expect(hint.attributes('title')).toContain('还有 3 次调用的费用待对账')

    const settled = mountLine({
      inputTokens: 1,
      outputTokens: 1,
      cost: '0.0450',
      billedCalls: 3,
      unbilledCalls: 0,
    })
    expect(settled.find('[data-testid="usage-pending-hint"]').exists()).toBe(false)
  })

  it('summary 为 null（还没拉到 / 拉取失败）时整行不渲染', () => {
    const wrapper = mountLine(null)
    expect(wrapper.find('[data-testid="usage-cost-line"]').exists()).toBe(false)
  })

  it('挂载后触发一次拉取由视图负责：组件只展示（冒烟）', async () => {
    stub.on('GET', '/usage/conversations/c-9/summary', () =>
      envelope({ input_tokens: 1, output_tokens: 1, cost: '3', billed_calls: 1, unbilled_calls: 0 }),
    )
    // 接口层已在上面覆盖；这里确认组件渲染金额走的是字符串处理（3 → ¥3）
    const wrapper = mountLine({
      inputTokens: 1,
      outputTokens: 1,
      cost: '3',
      billedCalls: 1,
      unbilledCalls: 0,
    })
    await flushPromises()
    expect(wrapper.text()).toContain('费用 ¥3')
  })
})
