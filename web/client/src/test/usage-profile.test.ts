import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import {
  heatmapCellSize,
  heatmapColumns,
  heatmapSummary,
  hourAxis,
  hourBars,
  hourTickStep,
  hourTicks,
  levelOf,
  weekdayBars,
  weekdayIndex,
} from '@/components/stats/profile'
import UsageProfile from '@/components/stats/UsageProfile.vue'
import StatsView from '@/views/StatsView.vue'
import { apiGetUsageProfile } from '@/api/usage'

/**
 * 使用画像（活跃热力图 / 时段与星期分布 / 常用智能体）：
 * 纯函数的换算（格子布局、颜色档位、条形图百分比）、接口映射、
 * 组件渲染、范围切换、空态与失败重试。
 */

let stub: FetchStub

function profileDto(over: Record<string, unknown> = {}) {
  return {
    range: { start_date: '2026-03-09', end_date: '2026-03-15' },
    totals: {
      user_messages: 30,
      assistant_messages: 40,
      conversations: 5,
      proactive_messages: 3,
      tool_calls: 12,
    },
    // 2026-03-09 是周一：一周整，只有 3/10 与 3/15 有消息
    heatmap: [
      { date: '2026-03-09', count: 0 },
      { date: '2026-03-10', count: 4 },
      { date: '2026-03-11', count: 0 },
      { date: '2026-03-12', count: 0 },
      { date: '2026-03-13', count: 8 },
      { date: '2026-03-14', count: 0 },
      { date: '2026-03-15', count: 2 },
    ],
    // 契约恒 24 个小时桶（0-23 点，无消息补零）；9 点最活跃、23 点 1/4
    by_hour: Array.from({ length: 24 }, (_, hour) => ({
      hour,
      count: hour === 9 ? 20 : hour === 23 ? 5 : 0,
    })),
    // 契约恒 7 个元素（周一到周日）
    by_weekday: [1, 2, 3, 4, 5, 6, 7].map((weekday) => ({
      weekday,
      count: weekday === 2 ? 4 : weekday === 5 ? 8 : weekday === 7 ? 2 : 0,
    })),
    top_agents: [
      { id: 'a-1', name: '通用助手', is_builtin: true, messages: 30, conversations: 3 },
      { id: 'a-2', name: '翻译官', is_builtin: false, messages: 10, conversations: 2 },
    ],
    streak: { current: 1, longest: 2 },
    busiest_day: { date: '2026-03-13', count: 8 },
    ...over,
  }
}

function stubProfileDefault() {
  stub.on('GET', '/usage/profile', () => envelope(profileDto()))
  // 统计页主区的接口（通过 StatsView 挂载时需要）
  stub.on('GET', '/usage/summary', () =>
    envelope({
      start_date: '2026-03-01',
      end_date: '2026-03-31',
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cost: '0',
      billed_calls: 0,
      unbilled_calls: 0,
      by_business_type: [],
      by_provider: [],
      by_day: [],
      by_model: [],
    }),
  )
}

beforeEach(() => {
  stub = installFetchStub()
  stubProfileDefault()
})

afterEach(() => {
  stub.restore()
})

// ---- 纯函数 ----

describe('使用画像纯函数', () => {
  it('levelOf 分 5 档：0 条为第 0 档，按相对最大值取档并封顶', () => {
    expect(levelOf(0, 8)).toBe(0)
    expect(levelOf(5, 0)).toBe(0) // 区间无任何消息：全部第 0 档
    expect(levelOf(2, 8)).toBe(1)
    expect(levelOf(4, 8)).toBe(2)
    expect(levelOf(7, 8)).toBe(4)
    expect(levelOf(8, 8)).toBe(4)
    expect(levelOf(100, 8)).toBe(4) // 超出封顶
  })

  it('weekdayIndex：0=周一 … 6=周日，跨年日期不错位', () => {
    expect(weekdayIndex('2026-03-09')).toBe(0) // 周一
    expect(weekdayIndex('2026-03-15')).toBe(6) // 周日
    expect(weekdayIndex('2025-12-28')).toBe(6) // 周日（跨年前后）
    expect(weekdayIndex('2026-01-01')).toBe(3) // 周四
  })

  it('heatmapColumns 按周排列：首列按第一天星期补齐，尾列 null 补齐', () => {
    // 3/30 是周一：4 天（3/30~4/2，跨月）排 1 列，行 4-6 补 null
    const columns = heatmapColumns([
      { date: '2026-03-30', count: 0 },
      { date: '2026-03-31', count: 3 },
      { date: '2026-04-01', count: 0 },
      { date: '2026-04-02', count: 6 },
    ])
    expect(columns).toHaveLength(1)
    expect(columns[0]).toHaveLength(7)
    expect(columns[0]![0]).toMatchObject({ date: '2026-03-30', count: 0, level: 0 })
    expect(columns[0]![1]).toMatchObject({ date: '2026-03-31', count: 3, level: 2 })
    expect(columns[0]![3]).toMatchObject({ date: '2026-04-02', count: 6, level: 4 })
    expect(columns[0]![4]).toBeNull()
  })

  it('heatmapColumns：周日开始的区间先补首列空格，90 天排满整周列', () => {
    // 2026-03-15 是周日：首列前 6 行为 null
    const oneWeek = heatmapColumns([{ date: '2026-03-15', count: 1 }])
    expect(oneWeek).toHaveLength(1)
    expect(oneWeek[0]!.slice(0, 6)).toEqual(Array<null>(6).fill(null))
    expect(oneWeek[0]![6]).toMatchObject({ date: '2026-03-15' })

    const days = Array.from({ length: 90 }, (_, i) => {
      const d = new Date(Date.UTC(2025, 11, 18 + i)) // 2025-12-18（周四）起连续 90 天
      const iso = d.toISOString().slice(0, 10)
      return { date: iso, count: i % 5 }
    })
    // 周四起：3 格空位 + 90 天 = 93 格 → 14 列（末列 2 格 + 5 null）
    expect(heatmapColumns(days)).toHaveLength(14)
  })

  it('heatmapColumns 空序列返回空数组；heatmapSummary 统计活跃天数与总量', () => {
    expect(heatmapColumns([])).toEqual([])
    const summary = heatmapSummary([
      { date: '2026-03-09', count: 0 },
      { date: '2026-03-10', count: 4 },
      { date: '2026-03-15', count: 2 },
    ])
    expect(summary).toEqual({ activeDays: 2, total: 6 })
  })

  it('hourBars / weekdayBars：相对最大值的百分比，全零区间为 0%', () => {
    const hours = hourBars(
      [
        { hour: 0, count: 0 },
        { hour: 9, count: 20 },
        { hour: 23, count: 5 },
      ],
      (hour) => `${hour}点`,
    )
    expect(hours).toHaveLength(3)
    expect(hours[0]).toEqual({ hour: 0, label: '0点', count: 0, percent: 0 })
    expect(hours[1]).toEqual({ hour: 9, label: '9点', count: 20, percent: 100 })
    expect(hours[2]).toEqual({ hour: 23, label: '23点', count: 5, percent: 25 })

    expect(weekdayBars([], () => 'x')).toEqual([])
    expect(weekdayBars([{ weekday: 3, count: 0 }], (w) => `周${w}`).map((b) => b.percent)).toEqual([0])
  })

  it('hourTickStep / hourTicks：容器越窄刻度越稀，未知宽度按 6 小时兜底', () => {
    expect(hourTickStep(0)).toBe(6)
    expect(hourTickStep(-1)).toBe(6)
    // 轴行独立后档位只看相邻标签是否放得下「N 点」后缀：
    // <420px 6 小时一档、420–679px 3 小时一档、≥680px 逐小时
    expect(hourTickStep(419)).toBe(6)
    expect(hourTickStep(420)).toBe(3)
    expect(hourTickStep(679)).toBe(3)
    expect(hourTickStep(680)).toBe(1)
    expect(hourTicks(0)).toEqual([0, 6, 12, 18])
    expect(hourTicks(500)).toEqual([0, 3, 6, 9, 12, 15, 18, 21])
    expect(hourTicks(700)).toHaveLength(24)
  })

  it('hourAxis：<420px 轴上只标数字（单位留给无障碍标签），未知宽度同样兜底', () => {
    expect(hourAxis(0)).toEqual({ hours: [0, 6, 12, 18], bare: true })
    expect(hourAxis(419)).toMatchObject({ bare: true })
    expect(hourAxis(420)).toEqual({ bare: false, hours: [0, 3, 6, 9, 12, 15, 18, 21] })
    expect(hourAxis(680)).toMatchObject({ bare: false })
    expect(hourAxis(680)!.hours).toHaveLength(24)
  })

  it('heatmapCellSize：按列数均分并夹在 20-36px，未测量宽度取最小值', () => {
    expect(heatmapCellSize(0, 5)).toBe(20)
    expect(heatmapCellSize(300, 14)).toBe(20) // 均分低于下限取下限
    expect(heatmapCellSize(200, 5)).toBe(28) // 区间内向下取整，合计不超容器宽
    expect(heatmapCellSize(620, 14)).toBe(36) // 均分超上限取上限
    expect(heatmapCellSize(400, 1)).toBe(36)
    expect(heatmapCellSize(300, 0)).toBe(20) // 无列数：不参与计算
  })
})

// ---- 接口映射 ----

describe('使用画像接口映射', () => {
  it('GET /usage/profile?days=N，snake_case 映射为 camelCase', async () => {
    const profile = await apiGetUsageProfile(7)
    expect(stub.calls[0]!.url).toBe('/api/v1/usage/profile?days=7')
    expect(profile.range).toEqual({ startDate: '2026-03-09', endDate: '2026-03-15' })
    expect(profile.totals).toEqual({
      userMessages: 30,
      assistantMessages: 40,
      conversations: 5,
      proactiveMessages: 3,
      toolCalls: 12,
    })
    expect(profile.heatmap[1]).toEqual({ date: '2026-03-10', count: 4 })
    expect(profile.byHour).toHaveLength(24)
    expect(profile.byHour[9]).toEqual({ hour: 9, count: 20 })
    expect(profile.byWeekday).toHaveLength(7)
    expect(profile.byWeekday[1]).toEqual({ weekday: 2, count: 4 })
    expect(profile.topAgents[0]).toEqual({
      id: 'a-1',
      name: '通用助手',
      isBuiltin: true,
      messages: 30,
      conversations: 3,
    })
    expect(profile.streak).toEqual({ current: 1, longest: 2 })
    expect(profile.busiestDay).toEqual({ date: '2026-03-13', count: 8 })
  })

  it('缺省 30 天；busiest_day 为 null 时映射为 null', async () => {
    stub.on('GET', '/usage/profile', () =>
      envelope(profileDto({ busiest_day: null, top_agents: [] })),
    )
    const profile = await apiGetUsageProfile()
    expect(stub.calls.at(-1)!.url).toBe('/api/v1/usage/profile?days=30')
    expect(profile.busiestDay).toBeNull()
    expect(profile.topAgents).toEqual([])
  })
})

// ---- 组件渲染 ----

async function mountProfile() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/agents/:id', name: 'agent-detail', component: { template: '<div />' } }],
  })
  await router.push('/')
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  return mount(UsageProfile, { global: { plugins: [i18n, router] } })
}

describe('使用画像组件', () => {
  it('渲染关键数字、热力图格子、条形图与常用智能体', async () => {
    const wrapper = await mountProfile()
    await flushPromises()

    expect(wrapper.find('[data-testid="usage-profile"]').exists()).toBe(true)
    // 关键数字：消息数 = 用户 + 助手
    expect(wrapper.find('[data-testid="profile-metric-messages"]').text()).toContain('70')
    expect(wrapper.find('[data-testid="profile-metric-conversations"]').text()).toContain('5')
    expect(wrapper.find('[data-testid="profile-metric-streak"]').text()).toContain('1 天')
    expect(wrapper.find('[data-testid="profile-metric-busiest"]').text()).toContain('2026-03-13')
    expect(wrapper.find('[data-testid="profile-metric-busiest"]').text()).toContain('8')

    // 热力图：7 天 7 个格子，档位与文字摘要就位；表格语义成立且是唯一
    // Tab 停靠点（90 个格子逐格 Tab 不可接受），格子带 aria 标签供读屏
    expect(wrapper.findAll('[data-testid^="profile-cell-"]')).toHaveLength(7)
    expect(wrapper.find('[data-testid="profile-heatmap-summary"]').text()).toContain('3 天有消息')
    const table = wrapper.find('[data-testid="profile-heatmap"] table')
    expect(table.attributes('role')).toBeUndefined() // 不再是 presentation：行表头/读屏导航语义成立
    expect(table.attributes('tabindex')).toBe('0')
    expect(table.attributes('aria-label')).toBeTruthy()
    expect(table.find('caption').classes()).toContain('sr-only')
    const cell = wrapper.find('[data-testid="profile-cell-2026-03-13"]')
    expect(cell.attributes('data-level')).toBe('4')
    expect(cell.attributes('tabindex')).toBeUndefined()
    expect(cell.attributes('aria-label')).toContain('2026-03-13')
    expect(cell.attributes('aria-label')).toContain('8 条消息')
    // 格子尺寸随容器宽度缩放：jsdom 测不出宽度（0）→ 最小边长 20px
    expect(cell.attributes('style')).toContain('width: 20px')
    expect(cell.attributes('style')).toContain('height: 20px')
    // 网格下方一行起止日期说明（列按周排列）
    const rangeLine = wrapper.find('[data-testid="profile-heatmap-range"]')
    expect(rangeLine.text()).toContain('2026-03-09')
    expect(rangeLine.text()).toContain('2026-03-15')

    // 时段条形图：24 根、星期条形图：7 根
    expect(wrapper.find('[data-testid="profile-hours"]').findAll('li')).toHaveLength(24)
    expect(wrapper.find('[data-testid="profile-weekdays"]').findAll('li')).toHaveLength(7)
    // 条形高度按百分比换算且作用在条身上（9 点是最大值 → 100%），相对柱列整高
    const hoursRoot = wrapper.find('[data-testid="profile-hours"]')
    const hourBars = hoursRoot.findAll('li')
    expect(hourBars[9]!.find('.bg-primary\\/70').attributes('style')).toContain('height: 100%')
    expect(hourBars[23]!.find('.bg-primary\\/70').attributes('style')).toContain('height: 25%')
    // 每根柱的无障碍标签带完整「N 点：N 条消息」（轴上只标数字时单位在这里）
    expect(hourBars[9]!.attributes('aria-label')).toContain('9 点')
    expect(hourBars[9]!.attributes('aria-label')).toContain('20 条消息')
    // 轴行独立于柱列：柱列里没有任何文字，柱子不会压住标签
    expect(hoursRoot.find('ul span').exists()).toBe(false)
    // jsdom 测不出容器宽（0）→ 最保守兜底：6 小时一档、只标数字，共 4 个刻度
    const hourAxisRow = hoursRoot.find('[data-testid="profile-hours-axis"]')
    expect(hourAxisRow.attributes('aria-hidden')).toBe('true')
    const hourLabels = hourAxisRow.findAll('span')
    expect(hourLabels.map((s) => s.text())).toEqual(['0', '6', '12', '18'])
    // 刻度按 小时/23 比例居中定位（0 在最左，18 在 18/23 ≈ 78.3%），整行不裁字
    expect(hourLabels.every((s) => s.classes().includes('absolute'))).toBe(true)
    expect(hourLabels[0]!.attributes('style')).toContain('left: 0%')
    expect(hourLabels[3]!.attributes('style')).toContain('left: 78.26')
    for (const label of hourLabels) {
      expect(label.classes()).toContain('whitespace-nowrap')
      expect(label.classes()).not.toContain('truncate')
    }

    // 常用智能体：可点击进入详情页、内置标记就位
    const links = wrapper.findAll('a[data-testid^="profile-agent-"]')
    expect(links).toHaveLength(2)
    expect(links[0]!.attributes('href')).toBe('/agents/a-1')
    expect(wrapper.text()).toContain('内置')
    expect(wrapper.text()).toContain('翻译官')
    wrapper.unmount()
  })

  it('已删除的智能体（占位文案）只展示不渲染成链接，名称本地化', async () => {
    stub.on('GET', '/usage/profile', () =>
      envelope(
        profileDto({
          top_agents: [
            { id: 'a-1', name: '通用助手', is_builtin: true, messages: 30, conversations: 3 },
            { id: 'gone', name: '未知智能体', is_builtin: false, messages: 4, conversations: 1 },
          ],
        }),
      ),
    )
    const wrapper = await mountProfile()
    await flushPromises()

    const deleted = wrapper.find('[data-testid="profile-agent-gone"]')
    expect(deleted.exists()).toBe(true)
    expect(deleted.element.tagName).toBe('SPAN') // 不是 <a>：没有可去的详情页
    expect(deleted.text()).toBe('未知智能体')
    // 正常行仍是链接
    const link = wrapper.find('a[data-testid="profile-agent-a-1"]')
    expect(link.exists()).toBe(true)
    expect(link.attributes('href')).toBe('/agents/a-1')
    wrapper.unmount()
  })

  it('切换时间范围带新的 days 参数，只认最新结果', async () => {
    let release90!: () => void
    const pending90 = new Promise<void>((resolve) => (release90 = resolve))
    stub.on('GET', '/usage/profile', (call) => {
      if (call.url.includes('days=90')) {
        return pending90.then(() =>
          envelope(profileDto({ totals: { user_messages: 999, assistant_messages: 0, conversations: 9, proactive_messages: 0, tool_calls: 0 } })),
        )
      }
      return envelope(profileDto())
    })

    const wrapper = await mountProfile()
    await flushPromises()
    expect(wrapper.find('[data-testid="profile-metric-messages"]').text()).toContain('70')

    await wrapper.find('[data-testid="profile-days-7"]').trigger('click')
    await flushPromises()
    const urls = stub.calls.filter((c) => c.url.includes('/usage/profile')).map((c) => c.url)
    expect(urls.at(-1)).toContain('days=7')
    expect(wrapper.find('[data-testid="profile-metric-messages"]').text()).toContain('70')

    // 挂起的 90 天结果此刻才到：不得覆盖 7 天的数据
    release90()
    await flushPromises()
    expect(wrapper.find('[data-testid="profile-metric-messages"]').text()).toContain('70')
    expect(wrapper.find('[data-testid="profile-metric-messages"]').text()).not.toContain('999')
    wrapper.unmount()
  })

  it('同一跨度重复点击不发新请求', async () => {
    const wrapper = await mountProfile()
    await flushPromises()
    const before = stub.calls.filter((c) => c.url.includes('/usage/profile')).length
    await wrapper.find('[data-testid="profile-days-30"]').trigger('click')
    await flushPromises()
    const after = stub.calls.filter((c) => c.url.includes('/usage/profile')).length
    expect(after).toBe(before)
    wrapper.unmount()
  })

  it('空数据有友好的空态，不出关键数字', async () => {
    stub.on('GET', '/usage/profile', () =>
      envelope(
        profileDto({
          totals: {
            user_messages: 0,
            assistant_messages: 0,
            conversations: 0,
            proactive_messages: 0,
            tool_calls: 0,
          },
          heatmap: [],
          by_hour: [],
          by_weekday: [],
          top_agents: [],
          busiest_day: null,
        }),
      ),
    )
    const wrapper = await mountProfile()
    await flushPromises()

    expect(wrapper.find('[data-testid="profile-empty"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('这段时间还没有消息')
    expect(wrapper.find('[data-testid="profile-metric-messages"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('加载失败可重试', async () => {
    stub.on('GET', '/usage/profile', () => jsonResponse(errorEnvelope(50000, '服务繁忙'), 500))
    const wrapper = await mountProfile()
    await flushPromises()

    expect(wrapper.find('[data-testid="profile-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('服务繁忙')

    stub.on('GET', '/usage/profile', () => envelope(profileDto()))
    await wrapper.find('[data-testid="profile-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="profile-error"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="profile-metric-messages"]').text()).toContain('70')
    wrapper.unmount()
  })

  it('统计页嵌入使用画像区（放在用量 / 费用区块之前）', async () => {
    const pinia = (await import('pinia')).createPinia()
    const { setActivePinia } = await import('pinia')
    setActivePinia(pinia)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/agents/:id', name: 'agent-detail', component: { template: '<div />' } },
        { path: '/stats', name: 'stats', component: StatsView },
      ],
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
    const consoleWarn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    try {
      const wrapper = mount(StatsView, { global: { plugins: [pinia, i18n, router] } })
      await flushPromises()
      expect(wrapper.find('[data-testid="usage-profile"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="usage-profile"]').text()).toContain('使用画像')
      wrapper.unmount()
    } finally {
      consoleWarn.mockRestore()
    }
  })
})
