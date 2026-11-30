import { afterEach, describe, expect, it } from 'vitest'
import { mount, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import ThinkingBlock from '@/components/chat/ThinkingBlock.vue'

/**
 * 思考过程区（B4 对齐新口径）：生成中默认折叠，折叠头即状态行（「思考中 /
 * 调用工具中 · 已用 N 秒」）；有思考文字时可展开实时查看；正文开始后（status
 * 为 null）标题退为「思考过程」且不带秒数；完成后保持折叠、可展开，且自动收起。
 */

function makeI18n() {
  return createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
}

function mountBlock(props: {
  content: string
  active: boolean
  status: 'thinking' | 'tooling' | null
  elapsedSeconds: number
}): VueWrapper {
  return mount(ThinkingBlock, { props, global: { plugins: [makeI18n()] } })
}

afterEach(() => {
  document.body.innerHTML = ''
})

describe('ThinkingBlock：折叠头即状态行', () => {
  it('生成中默认折叠：显示「思考中 · 已用 N 秒」，思考文字不可见', () => {
    const wrapper = mountBlock({
      content: '用户想查天气，先调工具',
      active: true,
      status: 'thinking',
      elapsedSeconds: 3,
    })
    expect(wrapper.find('[data-testid="thinking-block"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="thinking-label"]').text()).toBe('思考中 · 已用 3 秒')
    expect(wrapper.text()).not.toContain('用户想查天气')
    expect(wrapper.find('[data-testid="thinking-toggle"]').attributes('aria-expanded')).toBe(
      'false',
    )
    wrapper.unmount()
  })

  it('点击展开实时查看思考文字，再点收起', async () => {
    const wrapper = mountBlock({
      content: '用户想查天气，先调工具',
      active: true,
      status: 'thinking',
      elapsedSeconds: 0,
    })
    await wrapper.find('[data-testid="thinking-toggle"]').trigger('click')
    expect(wrapper.find('[data-testid="thinking-toggle"]').attributes('aria-expanded')).toBe('true')
    expect(wrapper.text()).toContain('用户想查天气，先调工具')
    await wrapper.find('[data-testid="thinking-toggle"]').trigger('click')
    expect(wrapper.find('[data-testid="thinking-toggle"]').attributes('aria-expanded')).toBe('false')
    expect(wrapper.text()).not.toContain('用户想查天气')
    wrapper.unmount()
  })

  it('调用工具中：状态行显示「调用工具中 · 已用 N 秒」', () => {
    const wrapper = mountBlock({
      content: '先想想怎么查',
      active: true,
      status: 'tooling',
      elapsedSeconds: 12,
    })
    expect(wrapper.find('[data-testid="thinking-label"]').text()).toBe('调用工具中 · 已用 12 秒')
    wrapper.unmount()
  })

  it('无思考文字时是纯状态行：不出展开按钮与箭头', () => {
    const wrapper = mountBlock({ content: '', active: true, status: 'thinking', elapsedSeconds: 0 })
    expect(wrapper.find('[data-testid="thinking-toggle"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="thinking-label"]').text()).toBe('思考中 · 已用 0 秒')
    wrapper.unmount()
  })

  it('正文开始后（status 为 null）：标题退为「思考过程」，不再显示秒数，仍可展开', async () => {
    const wrapper = mountBlock({
      content: '用户想查天气，先调工具',
      active: true,
      status: null,
      elapsedSeconds: 9,
    })
    expect(wrapper.find('[data-testid="thinking-label"]').text()).toBe('思考过程')
    expect(wrapper.text()).not.toContain('已用')
    expect(wrapper.text()).not.toContain('用户想查天气')
    await wrapper.find('[data-testid="thinking-toggle"]').trigger('click')
    expect(wrapper.text()).toContain('用户想查天气，先调工具')
    wrapper.unmount()
  })

  it('完成后保持折叠、可展开回看；生成中展开过则随完成自动收起', async () => {
    const wrapper = mountBlock({
      content: '思考全文',
      active: true,
      status: 'thinking',
      elapsedSeconds: 1,
    })
    // 生成中用户展开
    await wrapper.find('[data-testid="thinking-toggle"]').trigger('click')
    expect(wrapper.text()).toContain('思考全文')
    // 完成（active=false）：自动收起，秒数撤下
    await wrapper.setProps({ active: false, status: null })
    expect(wrapper.find('[data-testid="thinking-label"]').text()).toBe('思考过程')
    expect(wrapper.text()).not.toContain('思考全文')
    // 仍可展开回看
    await wrapper.find('[data-testid="thinking-toggle"]').trigger('click')
    expect(wrapper.text()).toContain('思考全文')
    wrapper.unmount()
  })
})
