import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import MarkdownContent from '@/components/chat/MarkdownContent.vue'

/**
 * 代码块结构（回退路径，即流式/高亮不可用时的路径）：
 * 头部（语言标签 + 复制按钮）必须插在包裹层 div.am-code-block 里、pre 之外——
 * pre 是横向滚动容器，头部塞在里面会跟着代码左右滚，还会被 pre 的内边距
 * 往里推一圈（与代码第一列对不齐）。只断言结构，不做布局计算。
 */

vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

/** 有界轮询：渲染是异步链（markdown-it → 组件增强），全量跑时比单独跑慢 */
async function waitFor(pred: () => boolean, timeoutMs = 5000): Promise<void> {
  const deadline = Date.now() + timeoutMs
  while (!pred() && Date.now() < deadline) {
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 10))
  }
}

describe('代码块结构（回退路径）', () => {
  it('头部在包裹层里、pre 之外，与代码区同父相邻（左对齐的结构基础）', async () => {
    const wrapper = mount(MarkdownContent, {
      props: { text: '```ts\nconst a = 1\n```\n', streaming: true },
      global: { plugins: [createPinia(), i18n] },
    })
    await waitFor(() => wrapper.find('.am-code-block').exists())

    const block = wrapper.get('.am-code-block')
    expect(block.element.tagName).toBe('DIV')
    const header = block.get('.am-code-header')
    const pre = block.get('pre')
    // 头部与代码区同一直接父级：头部贴包裹边，不会被 pre 的内边距往里推
    expect(header.element.parentElement).toBe(block.element)
    expect(pre.element.parentElement).toBe(block.element)
    // 头部在前、代码区紧随其后
    expect(header.element.nextElementSibling).toBe(pre.element)
    // 语言标签取围栏语言名，复制按钮仍在头部里（行为不变）
    expect(header.text()).toContain('ts')
    expect(header.find('button').exists()).toBe(true)
  })

  it('头部不在滚动容器 pre 内部，代码横向滚动时头部不会跟着滚', async () => {
    const wrapper = mount(MarkdownContent, {
      props: { text: '```js\nconst veryLong = "a".repeat(1000)\n```\n', streaming: true },
      global: { plugins: [createPinia(), i18n] },
    })
    await waitFor(() => wrapper.find('.am-code-block').exists())

    const pre = wrapper.get('.am-code-block pre')
    expect(pre.element.querySelector('.am-code-header')).toBeNull()
    expect(pre.element.contains(wrapper.get('.am-code-header').element)).toBe(false)
  })

  it('流式增量重渲染后仍只有一个包裹层，头部不落进 pre', async () => {
    const wrapper = mount(MarkdownContent, {
      props: { text: '```js\nconst a = 1\n```\n', streaming: true },
      global: { plugins: [createPinia(), i18n] },
    })
    await waitFor(() => wrapper.find('.am-code-block').exists())
    await wrapper.setProps({ text: '```js\nconst a = 1\nconst b = 2\n```\n' })
    await waitFor(() => wrapper.findAll('.am-code-header').length === 1)

    const block = wrapper.get('.am-code-block')
    // 无嵌套包裹（不会越包越深）
    expect(block.findAll('.am-code-block').length).toBe(0)
    expect(block.findAll('.am-code-header').length).toBe(1)
    expect(block.get('pre').element.querySelector('.am-code-header')).toBeNull()
  })
})
