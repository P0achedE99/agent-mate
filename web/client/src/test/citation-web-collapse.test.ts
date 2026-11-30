import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import CitationList from '@/components/chat/CitationList.vue'
import type { Citation } from '@/api/conversations'

/**
 * 参考网页折叠（用户反馈：联网来源只显示一条，其余点开展开）：
 * 联网来源默认只显示第一条（序号照全局编号），其余收进「展开其余 N 个来源」；
 * 知识库 / 附件引用不受影响；展开状态按消息记在组件内，重挂载回到默认收起。
 */

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

function web(title: string, url: string): Citation {
  return {
    title,
    url,
    snippet: `${title}的摘录`,
    pageNumber: null,
    documentId: null,
    chunkId: null,
    knowledgeBaseId: null,
    fileId: null,
  }
}

function kb(title: string): Citation {
  return {
    title,
    url: null,
    snippet: '第一行片段',
    pageNumber: 2,
    documentId: 'doc-1',
    chunkId: `chunk-${title}`,
    knowledgeBaseId: 'kb-1',
    fileId: null,
  }
}

const wrappers: ReturnType<typeof mount>[] = []

async function mountList(citations: Citation[]) {
  const wrapper = mount(CitationList, {
    props: { citations },
    global: { plugins: [i18n] },
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

const cardTitles = (wrapper: ReturnType<typeof mount>) =>
  wrapper.findAll('[data-testid="citation-card"]').map((card) => card.text())

afterEach(() => {
  for (const w of wrappers.splice(0)) w.unmount()
  document.body.innerHTML = ''
})

describe('参考网页默认折叠', () => {
  it('三条联网来源 + 一条知识库引用：默认只显示第一条联网来源，知识库不受影响', async () => {
    const wrapper = await mountList([
      web('网页A', 'https://a.example/x'),
      web('网页B', 'https://b.example/y'),
      web('网页C', 'https://c.example/z'),
      kb('产品手册'),
    ])
    // 默认可见卡片：网页A + 知识库卡；网页B/C 收起
    expect(cardTitles(wrapper)).toHaveLength(2)
    expect(wrapper.text()).toContain('网页A')
    expect(wrapper.text()).not.toContain('网页B')
    expect(wrapper.text()).not.toContain('网页C')
    expect(wrapper.text()).toContain('产品手册')
    // 分组标题「参考网页」出现在第一条联网来源上
    expect(wrapper.find('[data-testid="citation-web-title"]').text()).toBe('参考网页')
    // 序号照全局编号：第一条联网来源仍是 1，知识库引用仍是 4
    const ordinals = wrapper
      .findAll('[data-testid="citation-card"]')
      .map((card) => card.find('span').text())
    expect(ordinals).toEqual(['1', '4'])
  })

  it('「展开其余 N 个来源」点击后全部可见，按钮变「收起」', async () => {
    const wrapper = await mountList([
      web('网页A', 'https://a.example/x'),
      web('网页B', 'https://b.example/y'),
      web('网页C', 'https://c.example/z'),
    ])
    const toggle = () => wrapper.find('[data-testid="citation-web-toggle"]')
    expect(toggle().text()).toBe('展开其余 2 个来源')
    expect(toggle().attributes('aria-expanded')).toBe('false')

    await toggle().trigger('click')
    expect(cardTitles(wrapper)).toHaveLength(3)
    expect(wrapper.text()).toContain('网页B')
    expect(wrapper.text()).toContain('网页C')
    expect(toggle().text()).toBe('收起')
    expect(toggle().attributes('aria-expanded')).toBe('true')

    // 再点收起：回到只显示第一条
    await toggle().trigger('click')
    expect(cardTitles(wrapper)).toHaveLength(1)
    expect(toggle().attributes('aria-expanded')).toBe('false')
  })

  it('只有一条联网来源时不显示展开按钮', async () => {
    const wrapper = await mountList([web('网页A', 'https://a.example/x'), kb('产品手册')])
    expect(wrapper.find('[data-testid="citation-web-toggle"]').exists()).toBe(false)
    expect(cardTitles(wrapper)).toHaveLength(2)
    expect(wrapper.find('[data-testid="citation-web-title"]').exists()).toBe(true)
  })

  it('全是知识库引用时没有参考网页分组，显示不受影响', async () => {
    const wrapper = await mountList([kb('产品手册'), kb('接口文档')])
    expect(wrapper.find('[data-testid="citation-web-title"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="citation-web-toggle"]').exists()).toBe(false)
    expect(cardTitles(wrapper)).toHaveLength(2)
  })

  it('展开状态按消息记在组件内：重新挂载回到默认收起', async () => {
    const citations = [web('网页A', 'https://a.example/x'), web('网页B', 'https://b.example/y')]
    const wrapper = await mountList(citations)
    await wrapper.find('[data-testid="citation-web-toggle"]').trigger('click')
    expect(cardTitles(wrapper)).toHaveLength(2)
    wrapper.unmount()

    // 切会话 / 重挂载后组件是新的：回到默认只显示第一条
    const again = await mountList(citations)
    expect(cardTitles(again)).toHaveLength(1)
    expect(again.find('[data-testid="citation-web-toggle"]').text()).toBe('展开其余 1 个来源')
  })
})
