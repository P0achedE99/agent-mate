import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import ToolTrail from '@/components/chat/ToolTrail.vue'
import type { ToolCallRecord } from '@/api/conversations'

/**
 * 联网过程行合并（用户反馈：一次回答搜五六次不堆一屏）：
 * 相邻的 web_search / fetch_url 合并成「联网搜索 · N 步」分组行默认收起，
 * 点击展开成逐条过程行；夹其它工具断开；只有一条不套分组头；
 * knowledge_search 不并入；流式期间步数与状态实时更新且不丢展开状态。
 */

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

function call(overrides: Partial<ToolCallRecord> = {}): ToolCallRecord {
  return {
    callId: 'c-1',
    toolName: 'web_search',
    arguments: { query: '天气' },
    success: null,
    resultSummary: null,
    ...overrides,
  }
}

function mountTrail(calls: ToolCallRecord[]) {
  return mount(ToolTrail, { props: { calls }, global: { plugins: [i18n] } })
}

const groupHead = (wrapper: ReturnType<typeof mount>) =>
  wrapper.find('[data-testid="tool-trail-group"]')

describe('联网调用合并分组', () => {
  it('相邻的 3 次 web_search + 1 次 fetch_url 显示成一行分组头，默认收起，点击展开成 4 行', async () => {
    const calls = [
      call({ callId: 'c-1', success: true }),
      call({ callId: 'c-2', success: true }),
      call({ callId: 'c-3', success: true }),
      call({ callId: 'c-4', toolName: 'fetch_url', arguments: { url: 'https://a.example' } }),
    ]
    const wrapper = mountTrail(calls)

    const head = groupHead(wrapper)
    expect(head.exists()).toBe(true)
    expect(head.text()).toContain('联网搜索 · 4 步')
    // 默认收起：只有分组头一个按钮，组员行不渲染
    expect(head.attributes('aria-expanded')).toBe('false')
    expect(wrapper.findAll('button')).toHaveLength(1)

    await head.trigger('click')
    expect(groupHead(wrapper).attributes('aria-expanded')).toBe('true')
    // 展开后是 4 行逐条过程行（含网页读取的显示名）
    const memberButtons = wrapper.findAll('[data-testid="tool-trail-group-content"] button')
    expect(memberButtons).toHaveLength(4)
    expect(wrapper.text()).toContain('网页读取')
  })

  it('中间夹着计算器断成两组；组里只有一个调用时不套分组头', () => {
    const calls = [
      call({ callId: 'c-1', success: true }),
      call({ callId: 'c-2', toolName: 'calculator', success: true }),
      call({ callId: 'c-3', success: true }),
      call({ callId: 'c-4', success: true }),
    ]
    const wrapper = mountTrail(calls)
    // 第一组只有 1 条 → 普通行；第二组 2 条 → 分组头
    expect(wrapper.findAll('[data-testid="tool-trail-group"]')).toHaveLength(1)
    expect(groupHead(wrapper).text()).toContain('联网搜索 · 2 步')
    // 未分组的联网行与计算器行照常显示
    expect(wrapper.text()).toContain('计算器')
    expect(wrapper.text()).toContain('联网搜索')
  })

  it('只有一个联网调用时照普通行显示，不出现分组头', () => {
    const wrapper = mountTrail([call({ callId: 'c-1' })])
    expect(groupHead(wrapper).exists()).toBe(false)
    expect(wrapper.text()).toContain('联网搜索')
    expect(wrapper.findAll('button')).toHaveLength(1)
  })

  it('knowledge_search 不并入联网分组（属知识库一族）', () => {
    const calls = [
      call({ callId: 'c-1', success: true }),
      call({ callId: 'c-2', success: true }),
      call({ callId: 'c-3', toolName: 'knowledge_search', success: true }),
    ]
    const wrapper = mountTrail(calls)
    expect(groupHead(wrapper).text()).toContain('联网搜索 · 2 步')
    // 知识库检索是组外普通行（联网组默认收起，可见的组员行只有它）
    expect(wrapper.text()).toContain('知识库检索')
    expect(wrapper.findAll('[data-testid="tool-trail-group-content"] button')).toHaveLength(1)
  })
})

describe('流式期间的分组行', () => {
  it('步数与状态实时更新（进行中 → 失败 → 成功），已展开的不自动收起', async () => {
    const wrapper = mountTrail([call({ callId: 'c-1', success: null })])
    // 单条时还是普通行（不套分组头），进行中
    expect(groupHead(wrapper).exists()).toBe(false)
    expect(wrapper.text()).toContain('进行中')

    // 第二个联网调用到达：变分组行，组内有进行中的显示进行中
    await wrapper.setProps({
      calls: [call({ callId: 'c-1', success: true }), call({ callId: 'c-2', success: null })],
    })
    const head = groupHead(wrapper)
    expect(head.text()).toContain('联网搜索 · 2 步')
    expect(head.text()).toContain('进行中')

    // 用户展开分组
    await head.trigger('click')
    expect(wrapper.findAll('[data-testid="tool-trail-group-content"] button')).toHaveLength(2)

    // c-2 失败收尾：部分失败按规则显示成功（不是全部失败），展开状态不丢
    await wrapper.setProps({
      calls: [
        call({ callId: 'c-1', success: true }),
        call({ callId: 'c-2', success: false, resultSummary: '搜索超时' }),
      ],
    })
    const partial = groupHead(wrapper)
    expect(partial.text()).toContain('联网搜索 · 2 步')
    expect(partial.text()).not.toContain('进行中')
    expect(partial.attributes('aria-expanded')).toBe('true')
    expect(partial.find('.text-success').exists()).toBe(true)

    // 全部失败才显示失败样式
    await wrapper.setProps({
      calls: [
        call({ callId: 'c-1', success: false, resultSummary: '搜索超时' }),
        call({ callId: 'c-2', success: false, resultSummary: '搜索超时' }),
      ],
    })
    const failed = groupHead(wrapper)
    expect(failed.attributes('aria-expanded')).toBe('true')
    expect(failed.find('.text-danger').exists()).toBe(true)

    // 第三个成功调用并入：步数更新为 3，仍保持展开
    await wrapper.setProps({
      calls: [
        call({ callId: 'c-1', success: false, resultSummary: '搜索超时' }),
        call({ callId: 'c-2', success: false, resultSummary: '搜索超时' }),
        call({ callId: 'c-3', success: true }),
      ],
    })
    expect(groupHead(wrapper).text()).toContain('联网搜索 · 3 步')
    expect(groupHead(wrapper).attributes('aria-expanded')).toBe('true')
    expect(wrapper.findAll('[data-testid="tool-trail-group-content"] button')).toHaveLength(3)
  })

  it('展开分组后组员行仍可各自展开看入参与结果摘要', async () => {
    const calls = [
      call({ callId: 'c-1', success: true, resultSummary: '已检索 5 条' }),
      call({ callId: 'c-2', success: true, resultSummary: '已检索 3 条' }),
    ]
    const wrapper = mountTrail(calls)
    await groupHead(wrapper).trigger('click')
    // 点第一个组员行：展开入参与结果摘要
    const members = wrapper.findAll('[data-testid="tool-trail-group-content"] button')
    await members[0]!.trigger('click')
    expect(wrapper.text()).toContain('入参')
    expect(wrapper.text()).toContain('已检索 5 条')
    // 第二个组员行不受影响
    expect(wrapper.text()).not.toContain('已检索 3 条')
  })
})
