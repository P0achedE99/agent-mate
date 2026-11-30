import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import MarkdownContent from '@/components/chat/MarkdownContent.vue'
import CitationList from '@/components/chat/CitationList.vue'

/**
 * 公开页外链（P3）：新标签打开的锚点带 noreferrer，不向外部站点泄露当前页地址。
 * index.html 的 referrer meta 是纯 HTML、jsdom 测不了，这里覆盖 JS 设置的两处 rel。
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

afterEach(() => {
  vi.restoreAllMocks()
})

/** 有界轮询：renderMarkdown 是异步链（净化 → 高亮），全量跑时比单独跑慢 */
async function waitFor(pred: () => boolean, timeoutMs = 5000): Promise<void> {
  const deadline = Date.now() + timeoutMs
  while (!pred() && Date.now() < deadline) {
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 10))
  }
}

describe('外链 rel（P3-11）', () => {
  it('Markdown 外链点击后 target=_blank 且 rel 带 noreferrer', async () => {
    const wrapper = mount(MarkdownContent, {
      props: { text: '[外部文档](https://example.com/doc)' },
      global: { plugins: [createPinia(), i18n] },
    })
    await waitFor(() => wrapper.find('a').exists())

    const anchor = wrapper.find('a[href="https://example.com/doc"]')
    expect(anchor.exists()).toBe(true)
    anchor.element.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    expect(anchor.element.getAttribute('target')).toBe('_blank')
    expect(anchor.element.getAttribute('rel')).toContain('noreferrer')
    expect(anchor.element.getAttribute('rel')).toContain('noopener')
  })

  it('引用来源卡片：有链接的条目 rel 带 noreferrer', () => {
    const wrapper = mount(CitationList, {
      props: {
        citations: [
          {
            title: '复盘方法论',
            url: 'https://example.com/a',
            snippet: '',
            pageNumber: null,
            documentId: 'doc-1',
            chunkId: 'chunk-1',
            // 无知识库归属的联网引用（走 a 链接渲染的分支）
            knowledgeBaseId: null,
            fileId: null,
          },
        ],
      },
      global: { plugins: [createPinia(), i18n] },
    })
    const anchor = wrapper.find('a')
    expect(anchor.attributes('target')).toBe('_blank')
    expect(anchor.attributes('rel')).toContain('noreferrer')
    expect(anchor.attributes('rel')).toContain('noopener')
  })
})
