import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import StatsView from '@/views/StatsView.vue'
import { chartBorderColor, sliceColor } from '@/components/stats/palette'
import { useThemeStore } from '@/stores/theme'

/**
 * 统计页（J1 + 增强）。echarts 需要 canvas，jsdom 没有：把 vue-echarts 换成
 * 透传 option 的空组件——容器、表格与状态切换照常验证，图表配置（取色、
 * tooltip 转义、指标切换）直接从 props('option') 断言。
 */
vi.mock('vue-echarts', () => ({
  default: { name: 'VChart', props: ['option'], template: '<div class="vchart-stub" />' },
}))

let stub: FetchStub

function summaryDto(over: Record<string, unknown> = {}) {
  return {
    start_date: '2026-11-01',
    end_date: '2026-11-30',
    total_input_tokens: 1200,
    total_output_tokens: 800,
    total_cost: '3.5',
    by_business_type: [
      { business_type: 'chat', calls: 100, tokens: 1800, cost: '3.0' },
      { business_type: 'embedding', calls: 40, tokens: null, cost: '0.5' },
    ],
    by_provider: [
      { provider_id: 'p1', provider_name: '智谱渠道', calls: 90, tokens: 1500, cost: '2.5' },
      { provider_id: 'p2', provider_name: 'DeepSeek', calls: 50, tokens: null, cost: '1.0' },
    ],
    by_day: [
      { date: '2026-11-01', calls: 3, tokens: 100, cost: '0.1' },
      { date: '2026-11-02', calls: 5, tokens: 200, cost: '0.2' },
    ],
    by_model: [
      { model: 'deepseek-chat', business_type: 'chat', calls: 60, tokens: 1500, cost: '2.0' },
      { model: '', business_type: 'search', calls: 10, tokens: null, cost: '0.2' },
    ],
    ...over,
  }
}

/** 接口默认桩：记录每次调用的日期参数，返回同一份假数据 */
function stubSummaryDefault() {
  stub.on('GET', '/usage/summary', () => envelope(summaryDto()))
}

/** Asia/Shanghai 的今天 ± offset 天（与视图内的窗口计算一致，后端固定 UTC+8 分桶） */
function isoDate(offsetDays: number): string {
  const formatted = new Intl.DateTimeFormat('en-CA', {
    timeZone: 'Asia/Shanghai',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).format(new Date())
  const [y, m, d] = formatted.split('-').map(Number) as [number, number, number]
  const shifted = new Date(Date.UTC(y, m - 1, d + offsetDays))
  return `${shifted.getUTCFullYear()}-${String(shifted.getUTCMonth() + 1).padStart(2, '0')}-${String(shifted.getUTCDate()).padStart(2, '0')}`
}

async function mountStats() {
  // 显式创建并激活 pinia，再交给挂载的 app：需要先改 theme store 状态的
  // 用例（如调色板兜底跟随主题）拿到的必须与组件内同一个 store 实例
  const pinia = createPinia()
  setActivePinia(pinia)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/stats', name: 'stats', component: StatsView }],
  })
  await router.push('/stats')
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  return mount(StatsView, { global: { plugins: [pinia, i18n, router] } })
}

function usageCalls(): string[] {
  return stub.calls.filter((c) => c.url.includes('/usage/summary')).map((c) => c.url)
}

/** 取某个维度卡片里的第一份图表 option */
function chartOptionOf(wrapper: Awaited<ReturnType<typeof mountStats>>, testid: string) {
  return wrapper.find(`[data-testid="${testid}"]`).findComponent({ name: 'VChart' }).props('option')
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stubSummaryDefault()
})

afterEach(() => {
  stub.restore()
  for (const token of [
    '--am-primary',
    '--am-panel',
    '--am-border',
    '--am-text',
    '--am-text-secondary',
  ]) {
    document.documentElement.style.removeProperty(token)
  }
})

describe('统计页（J1）', () => {
  it('渲染概览卡片、维度环形图容器与明细表', async () => {
    const wrapper = await mountStats()
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('统计')
    // 概览：调用次数、token（千分位）、费用
    expect(wrapper.find('[data-testid="stats-overview-calls"]').text()).toContain('140')
    expect(wrapper.find('[data-testid="stats-overview-tokens"]').text()).toContain('2,000')
    expect(wrapper.find('[data-testid="stats-overview-cost"]').text()).toContain('3.5')
    // 桩对上一个区间返回同一份数据：数值持平
    expect(wrapper.find('[data-testid="stats-overview-calls"]').text()).toContain('与上一周期持平')

    // 三个维度各有环形图容器与明细表
    expect(wrapper.findAll('.vchart-stub')).toHaveLength(4) // 按天趋势 + 三个环形图
    const providerSection = wrapper.find('[data-testid="stats-dimension-provider"]')
    const businessSection = wrapper.find('[data-testid="stats-dimension-business"]')
    const modelSection = wrapper.find('[data-testid="stats-dimension-model"]')
    expect(modelSection.exists()).toBe(true)
    expect(providerSection.text()).toContain('智谱渠道')
    expect(providerSection.text()).toContain('按服务渠道')
    expect(businessSection.text()).toContain('对话')
    expect(businessSection.text()).toContain('向量')
    // 业务类型表带 token 列（embedding 不计 token 显示 —）
    expect(businessSection.text()).toContain('1,800')
    expect(businessSection.text()).toContain('—')
  })

  it('渠道明细表带 token 列：有值显示千分位，不计 token 显示 —', async () => {
    const wrapper = await mountStats()
    await flushPromises()

    const providerSection = wrapper.find('[data-testid="stats-dimension-provider"]')
    expect(providerSection.text()).toContain('Token')
    expect(providerSection.text()).toContain('1,500')
    expect(providerSection.text()).toContain('—')
  })

  it('按模型维度渲染：名称带业务类型，空串模型显示成「未记录模型（…）」', async () => {
    const wrapper = await mountStats()
    await flushPromises()

    const modelSection = wrapper.find('[data-testid="stats-dimension-model"]')
    expect(modelSection.text()).toContain('按模型')
    expect(modelSection.text()).toContain('deepseek-chat（对话）')
    expect(modelSection.text()).toContain('未记录模型（搜索）')
    // 明细表正好两行：空串没有当成一个独立名字渲染（替代恒真的 not.toContain 断言）
    const chart = chartOptionOf(wrapper, 'stats-dimension-model')
    expect(chart.series[0].data.map((d: { name: string }) => d.name)).toEqual([
      'deepseek-chat（对话）',
      '未记录模型（搜索）',
    ])
  })

  it('同一模型出现在两个业务类型：行键不重复，两行都能分辨（P2）', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    try {
      stub.on('GET', '/usage/summary', () =>
        envelope(
          summaryDto({
            by_model: [
              { model: 'deepseek-chat', business_type: 'chat', calls: 60, tokens: 1500, cost: '2.0' },
              {
                model: 'deepseek-chat',
                business_type: 'embedding',
                calls: 40,
                tokens: null,
                cost: '0.5',
              },
              { model: '', business_type: 'search', calls: 10, tokens: null, cost: '0.2' },
              { model: '', business_type: 'asr', calls: 5, tokens: null, cost: '0.1' },
            ],
          }),
        ),
      )
      const wrapper = await mountStats()
      await flushPromises()

      const modelSection = wrapper.find('[data-testid="stats-dimension-model"]')
      expect(modelSection.text()).toContain('deepseek-chat（对话）')
      expect(modelSection.text()).toContain('deepseek-chat（向量）')
      expect(modelSection.text()).toContain('未记录模型（搜索）')
      expect(modelSection.text()).toContain('未记录模型（语音识别）')
      // 后端按「模型 + 业务类型」分组：键带业务类型后不允许再出现重复键告警
      const duplicateKeyWarning = warn.mock.calls.some((args) =>
        args.some((arg) => String(arg).includes('Duplicate keys')),
      )
      expect(duplicateKeyWarning).toBe(false)
      wrapper.unmount()
    } finally {
      warn.mockRestore()
    }
  })

  it('按天趋势图渲染；token / 调用次数切换传给图表', async () => {
    const wrapper = await mountStats()
    await flushPromises()

    const trend = wrapper.find('[data-testid="stats-trend"]')
    expect(trend.exists()).toBe(true)
    const option = trend.findComponent({ name: 'VChart' }).props('option')
    // 默认 token 指标；不计 token 的日子按 0 画
    expect(option.series[0].data).toEqual([100, 200])
    expect(option.series[0].type).toBe('bar')

    await wrapper.find('[data-testid="stats-trend-calls"]').trigger('click')
    const switched = trend.findComponent({ name: 'VChart' }).props('option')
    expect(switched.series[0].data).toEqual([3, 5])
  })

  it('环形图切片颜色来自主色令牌阶梯，tooltip 对名称转义（P2-7）', async () => {
    document.documentElement.style.setProperty('--am-primary', '#112233')
    const wrapper = await mountStats()
    await flushPromises()

    const option = chartOptionOf(wrapper, 'stats-dimension-provider')
    expect(option.series[0].data[0].itemStyle.color).toBe('rgba(17, 34, 51, 1)')
    expect(option.series[0].data[1].itemStyle.color).toBe('rgba(17, 34, 51, 0.85)')

    // tooltip 以 HTML 拼接：渠道名来自接口数据，必须转义后再进 HTML
    const html = option.tooltip.formatter({
      name: '<img src=x onerror=alert(1)>',
      percent: 50,
      data: { calls: 1, costLabel: '1' },
    })
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img src=x onerror=alert(1)&gt;')
  })

  it('暗色令牌下提示框与轴样式取自暗色值（P2；图表组件被替身，卸载断言已无意义故替换）', async () => {
    document.documentElement.style.setProperty('--am-panel', '#1a1a24')
    document.documentElement.style.setProperty('--am-border', '#2a2a38')
    document.documentElement.style.setProperty('--am-text', '#e6e6f0')
    document.documentElement.style.setProperty('--am-text-secondary', '#9a9ab0')
    const wrapper = await mountStats()
    await flushPromises()

    const donut = chartOptionOf(wrapper, 'stats-dimension-provider')
    expect(donut.tooltip.backgroundColor).toBe('#1a1a24')
    expect(donut.tooltip.borderColor).toBe('#2a2a38')
    expect(donut.tooltip.textStyle.color).toBe('#e6e6f0')

    const trend = wrapper
      .find('[data-testid="stats-trend"]')
      .findComponent({ name: 'VChart' })
      .props('option')
    expect(trend.tooltip.textStyle.color).toBe('#e6e6f0')
    expect(trend.xAxis.axisLabel.color).toBe('#9a9ab0')
    expect(trend.yAxis.splitLine.lineStyle.color).toBe('#2a2a38')
    wrapper.unmount()
  })

  it('切换时间范围会带新的请求参数（7 天窗口）', async () => {
    const wrapper = await mountStats()
    await flushPromises()
    const before = usageCalls().length

    await wrapper.find('[data-testid="stats-range-7"]').trigger('click')
    await flushPromises()

    const urls = usageCalls()
    // 本区间 + 上一区间（对比用）
    expect(urls.length).toBe(before + 2)
    const currentUrl = urls[urls.length - 2]!
    const previousUrl = urls[urls.length - 1]!
    expect(currentUrl).toContain(`start_date=${isoDate(-6)}`)
    expect(currentUrl).toContain(`end_date=${isoDate(0)}`)
    // 上一区间紧邻其前
    expect(previousUrl).toContain(`start_date=${isoDate(-13)}`)
    expect(previousUrl).toContain(`end_date=${isoDate(-7)}`)
  })

  it('自定义范围：填日期后点「查看」按新窗口请求', async () => {
    const wrapper = await mountStats()
    await flushPromises()
    const before = usageCalls().length

    await wrapper.find('[data-testid="stats-range-custom"]').trigger('click')
    await wrapper.find('[data-testid="stats-start-date"]').setValue('2026-01-01')
    await wrapper.find('[data-testid="stats-end-date"]').setValue('2026-01-31')
    await wrapper.find('[data-testid="stats-apply"]').trigger('click')
    await flushPromises()

    const urls = usageCalls()
    expect(urls.length).toBe(before + 2)
    expect(urls.at(-2)).toContain('start_date=2026-01-01')
    expect(urls.at(-2)).toContain('end_date=2026-01-31')
    expect(urls.at(-1)).toContain('end_date=2025-12-31')
  })

  it('自定义区间超过 366 天：应用前就提示，不发注定失败的请求（P2-5）', async () => {
    const wrapper = await mountStats()
    await flushPromises()
    const before = usageCalls().length

    await wrapper.find('[data-testid="stats-range-custom"]').trigger('click')
    await wrapper.find('[data-testid="stats-start-date"]').setValue('2024-01-01')
    await wrapper.find('[data-testid="stats-end-date"]').setValue('2026-01-01')
    await wrapper.find('[data-testid="stats-apply"]').trigger('click')

    expect(wrapper.find('[data-testid="stats-range-error"]').text()).toContain('最多 366 天')
    expect(usageCalls().length).toBe(before)
  })

  it('快速切换时间范围：只认最新一次请求的结果，先发的后到不覆盖（P2-3）', async () => {
    let release30!: () => void
    const pending30 = new Promise<void>((resolve) => (release30 = resolve))
    stub.on('GET', '/usage/summary', (call) => {
      const start = new URL(call.url, 'http://localhost').searchParams.get('start_date')
      if (start === isoDate(-29)) {
        // 初始 30 天窗口：挂住，晚于 7 天窗口返回
        return pending30.then(() =>
          envelope(
            summaryDto({
              by_business_type: [{ business_type: 'chat', calls: 999, tokens: 999, cost: '9' }],
            }),
          ),
        )
      }
      return envelope(
        summaryDto({
          by_business_type: [{ business_type: 'chat', calls: 7, tokens: 70, cost: '0.7' }],
        }),
      )
    })

    const wrapper = await mountStats()
    await flushPromises()
    // 初始请求挂起：概览还在骨架屏
    expect(wrapper.find('[data-testid="stats-overview-calls"]').exists()).toBe(false)

    await wrapper.find('[data-testid="stats-range-7"]').trigger('click')
    await flushPromises()
    // 7 天结果已渲染
    expect(wrapper.find('[data-testid="stats-overview-calls"]').text()).toContain('7')

    // 挂起的 30 天结果此刻才到：必须被丢弃，不得覆盖
    release30()
    await flushPromises()
    expect(wrapper.find('[data-testid="stats-overview-calls"]').text()).toContain('7')
    expect(wrapper.find('[data-testid="stats-overview-calls"]').text()).not.toContain('999')
    wrapper.unmount()
  })

  it('接口失败优先展示后端的中文 message（P2-5）', async () => {
    stub.on('GET', '/usage/summary', () =>
      jsonResponse(errorEnvelope(40001, '日期区间不合法'), 400),
    )
    const wrapper = await mountStats()
    await flushPromises()

    expect(wrapper.find('[data-testid="stats-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('日期区间不合法')

    stub.on('GET', '/usage/summary', () => envelope(summaryDto()))
    await wrapper.find('[data-testid="stats-retry"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="stats-error"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="stats-overview-calls"]').text()).toContain('140')
  })

  it('没有数据时显示空态', async () => {
    stub.on('GET', '/usage/summary', () =>
      envelope(
        summaryDto({
          total_input_tokens: 0,
          total_output_tokens: 0,
          total_cost: '0',
          by_business_type: [],
          by_provider: [],
          by_day: [],
          by_model: [],
        }),
      ),
    )
    const wrapper = await mountStats()
    await flushPromises()

    expect(wrapper.find('[data-testid="stats-empty"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('这段时间还没有用量')
    expect(wrapper.find('[data-testid="stats-overview-calls"]').exists()).toBe(false)
  })

  it('有上一周期数据时显示升降变化（箭头与百分比）', async () => {
    stub.on('GET', '/usage/summary', (call) => {
      const query = new URL(call.url, 'http://localhost').searchParams
      const start = query.get('start_date')
      // 上一个区间回一份小一些的数据
      return envelope(
        start && start < isoDate(-29)
          ? summaryDto({
              total_input_tokens: 400,
              total_output_tokens: 300,
              total_cost: '1.0',
              by_business_type: [{ business_type: 'chat', calls: 50, tokens: 700, cost: '1.0' }],
              by_provider: [{ provider_id: 'p1', provider_name: '智谱渠道', calls: 50, cost: '1.0' }],
            })
          : summaryDto(),
      )
    })
    const wrapper = await mountStats()
    await flushPromises()

    const calls = wrapper.find('[data-testid="stats-overview-calls"]').text()
    expect(calls).toContain('上升')
    expect(calls).toContain('180%')
  })

  it('上一周期为 0 时趋势显示「上一周期无数据」，不出现 NaN/∞ 百分比（P3）', async () => {
    stub.on('GET', '/usage/summary', (call) => {
      const query = new URL(call.url, 'http://localhost').searchParams
      const start = query.get('start_date')
      return envelope(
        start && start < isoDate(-29)
          ? summaryDto({
              total_input_tokens: 0,
              total_output_tokens: 0,
              total_cost: '0',
              by_business_type: [],
              by_provider: [],
              by_day: [],
              by_model: [],
            })
          : summaryDto(),
      )
    })
    const wrapper = await mountStats()
    await flushPromises()

    const calls = wrapper.find('[data-testid="stats-overview-calls"]').text()
    expect(calls).toContain('上一周期无数据')
    expect(calls).not.toContain('%')
    expect(calls).not.toContain('NaN')
    expect(calls).not.toContain('Infinity')
  })

  it('上一周期请求失败时显示加载失败，不冒充「上一周期无数据」（P3）', async () => {
    stub.on('GET', '/usage/summary', (call) => {
      const start = new URL(call.url, 'http://localhost').searchParams.get('start_date')
      // 上一周期区间（30 天窗口的上一个起点）失败；本区间正常
      if (start === isoDate(-59)) return jsonResponse(errorEnvelope(50000, '服务繁忙'), 500)
      return envelope(summaryDto())
    })
    const wrapper = await mountStats()
    await flushPromises()

    const calls = wrapper.find('[data-testid="stats-overview-calls"]').text()
    expect(calls).toContain('上一周期数据加载失败')
    expect(calls).not.toContain('上一周期无数据')
    wrapper.unmount()
  })

  it('两个图表的根节点是带固定高度类的普通容器（未分层注入样式会盖掉分层工具类）', async () => {
    const wrapper = await mountStats()
    await flushPromises()

    // vue-echarts 的注入样式会把直接写在 VChart 上的高度类覆盖成 height:100%，
    // 父高度不定时图表塌成 0 高：高度类必须落在普通 div 根节点上
    const trendRoot = wrapper.find('[data-testid="usage-trend-chart"]')
    expect(trendRoot.classes()).toContain('h-56')
    expect(trendRoot.classes()).not.toContain('vchart-stub')
    expect(trendRoot.find('.vchart-stub').classes()).toEqual(
      expect.arrayContaining(['h-full', 'w-full']),
    )

    const donutRoot = wrapper.find('[data-testid="usage-donut"]')
    expect(donutRoot.classes()).toContain('h-52')
    expect(donutRoot.classes()).not.toContain('vchart-stub')
    expect(donutRoot.find('.vchart-stub').classes()).toEqual(
      expect.arrayContaining(['h-full', 'w-full']),
    )
    wrapper.unmount()
  })

  it('费用卡片：上一周期无数据且当前费用为 0 时也显示「上一周期无数据」，不残留「持平」', async () => {
    stub.on('GET', '/usage/summary', (call) => {
      const start = new URL(call.url, 'http://localhost').searchParams.get('start_date')
      // 本区间有用量但费用为 0：修复前费用卡片按 0 对 0 报「持平」
      return envelope(
        start && start < isoDate(-29)
          ? summaryDto({
              total_input_tokens: 0,
              total_output_tokens: 0,
              total_cost: '0',
              by_business_type: [],
              by_provider: [],
              by_day: [],
              by_model: [],
            })
          : summaryDto({ total_cost: '0' }),
      )
    })
    const wrapper = await mountStats()
    await flushPromises()

    const cost = wrapper.find('[data-testid="stats-overview-cost"]').text()
    expect(cost).toContain('上一周期无数据')
    expect(cost).not.toContain('持平')
    // 三张卡片口径一致
    expect(wrapper.find('[data-testid="stats-overview-calls"]').text()).toContain('上一周期无数据')
    expect(wrapper.find('[data-testid="stats-overview-tokens"]').text()).toContain('上一周期无数据')
    wrapper.unmount()
  })

  it('费用卡片：上一周期请求失败且当前费用为 0 时显示加载失败，不残留「持平」', async () => {
    stub.on('GET', '/usage/summary', (call) => {
      const start = new URL(call.url, 'http://localhost').searchParams.get('start_date')
      if (start === isoDate(-59)) return jsonResponse(errorEnvelope(50000, '服务繁忙'), 500)
      return envelope(summaryDto({ total_cost: '0' }))
    })
    const wrapper = await mountStats()
    await flushPromises()

    const cost = wrapper.find('[data-testid="stats-overview-cost"]').text()
    expect(cost).toContain('上一周期数据加载失败')
    expect(cost).not.toContain('持平')
    expect(cost).not.toContain('上一周期无数据')
    wrapper.unmount()
  })

  it('费用卡片：正常对比且两期费用相等时显示「与上一周期持平」', async () => {
    const wrapper = await mountStats()
    await flushPromises()

    // 桩对两期返回同一份费用（3.5）：持平是真实对比的结论，不是无数据的兜底
    expect(wrapper.find('[data-testid="stats-overview-cost"]').text()).toContain('与上一周期持平')
    wrapper.unmount()
  })

  it('按服务渠道：两行同名「未知渠道」合并为一行，次数/Token/费用相加', async () => {
    stub.on('GET', '/usage/summary', () =>
      envelope(
        summaryDto({
          by_provider: [
            {
              provider_id: 'deleted-a',
              provider_name: '未知渠道',
              calls: 10,
              tokens: null,
              cost: '0.1',
            },
            {
              provider_id: 'deleted-b',
              provider_name: '未知渠道',
              calls: 5,
              tokens: 100,
              cost: '0.2',
            },
            { provider_id: 'p1', provider_name: '智谱渠道', calls: 90, tokens: 1500, cost: '2.5' },
          ],
        }),
      ),
    )
    const wrapper = await mountStats()
    await flushPromises()

    const providerSection = wrapper.find('[data-testid="stats-dimension-provider"]')
    const unknownRows = providerSection
      .findAll('tbody tr')
      .filter((row) => row.text().includes('未知渠道'))
    expect(unknownRows).toHaveLength(1)
    expect(unknownRows[0]!.text()).toContain('15') // 次数 10 + 5
    expect(unknownRows[0]!.text()).toContain('100') // Token 0 + 100
    // 费用 0.1 + 0.2 用十进制串相加，不得出现 0.30000000000000004 之类的浮点尾数
    expect(unknownRows[0]!.text()).toContain('0.3')

    // 环形图同样只留一个切片
    const option = chartOptionOf(wrapper, 'stats-dimension-provider')
    const slices = option.series[0].data.filter((d: { name: string }) => d.name === '未知渠道')
    expect(slices).toHaveLength(1)
    expect(slices[0]!.calls).toBe(15)
    wrapper.unmount()
  })

  it('调色板兜底跟随当前主题：暗色紫罗兰下不再回退到写死的亮色值', () => {
    const theme = useThemeStore()
    theme.resolved = 'dark'
    theme.accent = 'violet'
    // 令牌读不到时主色取 ACCENTS 里 violet 的暗色主色（#8447F2），面板取暗色值
    expect(sliceColor(0)).toBe('rgba(132, 71, 242, 1)')
    expect(chartBorderColor()).toBe('#14171F')

    theme.resolved = 'light'
    expect(sliceColor(0)).toBe('rgba(109, 40, 217, 1)')
    expect(chartBorderColor()).toBe('#FFFFFF')
  })
})

describe('统计页对账口径（usage-billing）', () => {
  it('billed_calls > 0 时费用卡标注「已对账金额」；unbilled 为 0 时不提示未计价', async () => {
    stub.on('GET', '/usage/summary', () => envelope(summaryDto({ billed_calls: 12, unbilled_calls: 0 })))
    const wrapper = await mountStats()
    await flushPromises()

    const cost = wrapper.find('[data-testid="stats-overview-cost"]').text()
    expect(wrapper.find('[data-testid="stats-billed-hint"]').exists()).toBe(true)
    expect(cost).toContain('已对账金额')
    expect(wrapper.find('[data-testid="stats-unbilled-hint"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('unbilled_calls > 0 时费用卡提示「其中 N 次调用未计价」', async () => {
    stub.on('GET', '/usage/summary', () => envelope(summaryDto({ billed_calls: 0, unbilled_calls: 7 })))
    const wrapper = await mountStats()
    await flushPromises()

    expect(wrapper.find('[data-testid="stats-unbilled-hint"]').text()).toContain(
      '其中 7 次调用未计价',
    )
    // billed 为 0：不标「已对账金额」
    expect(wrapper.find('[data-testid="stats-billed-hint"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('两数都大于 0 时同时出现；都为 0 时都不出现', async () => {
    stub.on('GET', '/usage/summary', () => envelope(summaryDto({ billed_calls: 5, unbilled_calls: 2 })))
    const both = await mountStats()
    await flushPromises()
    expect(both.find('[data-testid="stats-billed-hint"]').exists()).toBe(true)
    expect(both.find('[data-testid="stats-unbilled-hint"]').exists()).toBe(true)
    both.unmount()

    // 后注册的处理器优先：换成两数都为 0
    stub.on('GET', '/usage/summary', () => envelope(summaryDto({ billed_calls: 0, unbilled_calls: 0 })))
    const none = await mountStats()
    await flushPromises()
    expect(none.find('[data-testid="stats-billed-hint"]').exists()).toBe(false)
    expect(none.find('[data-testid="stats-unbilled-hint"]').exists()).toBe(false)
    none.unmount()
  })
})
