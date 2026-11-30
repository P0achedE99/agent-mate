import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import CitationList from '@/components/chat/CitationList.vue'
import { applyStreamEvent, createStreamDraft, type StreamDraft } from '@/lib/chat/stream-state'
import type { ChatStreamEvent } from '@/api/chat-stream'
import type { Citation } from '@/api/conversations'
import { ApiError } from '@/api/client'
import { handleShortcutEvent, type ShortcutActions } from '@/lib/shortcuts'

/**
 * 知识库引用展示（对话页）：流式 knowledge.hit 去重、卡片文案（页码）、
 * 原文弹层（片段 / 查看上下文成功与失败）、公开页隐藏「查看上下文」、
 * 弹层打开时 Esc 只关弹层不停止生成。
 */

vi.mock('@/api/knowledge', () => ({ apiGetKnowledgeChunk: vi.fn() }))
import { apiGetKnowledgeChunk } from '@/api/knowledge'

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

function ev(event: string, data?: unknown): ChatStreamEvent {
  return { event, data } as ChatStreamEvent
}

const START = ev('message.start', { message_id: 'a-1', model: 'm' })

function kbHit(chunkId: string, overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    title: '产品手册',
    url: null,
    snippet: '第一行片段\n第二行片段',
    page_number: 2,
    document_id: 'doc-1',
    chunk_id: chunkId,
    knowledge_base_id: 'kb-1',
    ...overrides,
  }
}

const kbCitation = (overrides: Partial<Citation> = {}): Citation => ({
  title: '产品手册',
  url: null,
  snippet: '第一行片段\n第二行片段',
  pageNumber: 2,
  documentId: 'doc-1',
  chunkId: 'chunk-1',
  knowledgeBaseId: 'kb-1',
  fileId: null,
  ...overrides,
})

const mountedWrappers: ReturnType<typeof mount>[] = []

async function mountList(citations: Citation[], props: Record<string, unknown> = {}) {
  const wrapper = mount(CitationList, {
    props: { citations, ...props },
    global: { plugins: [i18n] },
  })
  mountedWrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

/** 弹层经 Teleport 挂到 body：一律从 document.body 查，不走 wrapper */
function bodyElement(testId: string): Element | null {
  return document.body.querySelector(`[data-testid="${testId}"]`)
}

function bodyButton(testId: string): HTMLButtonElement | null {
  return document.body.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`)
}

/** 与布局壳一致的 window 级全局快捷键监听（生成中） */
function installWindowShortcuts(stopGeneration: ReturnType<typeof vi.fn>) {
  const actions: ShortcutActions = {
    isAuthenticated: () => true,
    isGenerating: () => true,
    isNavDrawerOpen: () => false,
    newChat: () => {},
    openCommandPalette: () => {},
    openAgentSwitcher: () => {},
    stopGeneration,
    openShortcutsHelp: () => {},
  }
  const listener = (event: KeyboardEvent) => handleShortcutEvent(event, actions)
  window.addEventListener('keydown', listener)
  return () => window.removeEventListener('keydown', listener)
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.clearAllMocks()
})

afterEach(() => {
  // 先卸载再清 body：残留实例的 document 监听与 Teleport 子树会串场
  for (const w of mountedWrappers.splice(0)) w.unmount()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('流式 knowledge.hit 去重（stream-state）', () => {
  it('自动命中在前、工具命中在后：按 chunk_id 去重，顺序与序号连续', () => {
    let draft: StreamDraft = createStreamDraft()
    draft = applyStreamEvent(draft, START)
    draft = applyStreamEvent(draft, ev('knowledge.hit', { chunks: [kbHit('c1'), kbHit('c2')] }))
    // 工具检索再次命中 c1（重复）并新增 c3
    draft = applyStreamEvent(draft, ev('knowledge.hit', { chunks: [kbHit('c1'), kbHit('c3')] }))

    expect(draft.citations.map((c) => c.chunkId)).toEqual(['c1', 'c2', 'c3'])
  })

  it('chunk_id 为空的联网引用按 url 去重；两者都空的保底追加', () => {
    let draft: StreamDraft = createStreamDraft()
    draft = applyStreamEvent(draft, START)
    draft = applyStreamEvent(
      draft,
      ev('knowledge.hit', {
        chunks: [
          { title: '网页A', url: 'https://a.example/x', snippet: 's' },
          { title: '无名', url: null, chunk_id: null, knowledge_base_id: null, snippet: 's' },
        ],
      }),
    )
    draft = applyStreamEvent(
      draft,
      ev('knowledge.hit', {
        chunks: [
          { title: '网页A', url: 'https://a.example/x', snippet: 's' },
          { title: '网页B', url: 'https://b.example/y', snippet: 's' },
        ],
      }),
    )

    // 网页A 去重；无 chunk 无 url 的无名条目不去重（保底追加）
    expect(draft.citations.map((c) => c.title)).toEqual(['网页A', '无名', '网页B'])
  })

  it('去重后的序号在卡片上连续（列表下标 + 1）', async () => {
    const citations: Citation[] = [
      kbCitation({ chunkId: 'c1' }),
      kbCitation({ chunkId: 'c2', title: '接口文档' }),
    ]
    const wrapper = await mountList(citations)
    const ordinals = wrapper
      .findAll('[data-testid="citation-card"]')
      .map((card) => card.find('span').text())
    expect(ordinals).toEqual(['1', '2'])
    wrapper.unmount()
  })
})

describe('引用卡片文案', () => {
  it('知识库卡片：标题 + 第 N 页 + 片段首行（不显示后续行）', async () => {
    const wrapper = await mountList([kbCitation()])
    const card = wrapper.find('[data-testid="citation-card"]')
    expect(card.text()).toContain('产品手册')
    expect(card.text()).toContain('第 2 页')
    expect(card.text()).toContain('第一行片段')
    expect(card.text()).not.toContain('第二行片段')
    wrapper.unmount()
  })

  it('无页码时省略页码标注', async () => {
    const wrapper = await mountList([kbCitation({ pageNumber: null })])
    expect(wrapper.find('[data-testid="citation-page"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('联网引用保持现状：链接、域名、两行摘录', async () => {
    const wrapper = await mountList([
      {
        title: '官网新闻',
        url: 'https://www.example.com/news/1',
        snippet: '联网摘录',
        pageNumber: null,
        documentId: null,
        chunkId: null,
        knowledgeBaseId: null,
        fileId: null,
      },
    ])
    const anchor = wrapper.find('a[data-testid="citation-card"]')
    expect(anchor.exists()).toBe(true)
    expect(anchor.attributes('href')).toBe('https://www.example.com/news/1')
    expect(wrapper.text()).toContain('example.com')
    expect(wrapper.text()).toContain('联网摘录')
    wrapper.unmount()
  })
})

describe('原文弹层', () => {
  it('点知识库卡片打开弹层：直接展示完整片段，不发请求', async () => {
    const wrapper = await mountList([kbCitation()])
    expect(bodyElement('citation-dialog')).toBeNull()

    await wrapper.find('[data-testid="citation-card"]').trigger('click')
    expect(bodyElement('citation-dialog')).not.toBeNull()
    expect(bodyElement('citation-snippet')?.textContent).toContain('第二行片段')
    expect(vi.mocked(apiGetKnowledgeChunk)).not.toHaveBeenCalled()
  })

  it('查看上下文成功：显示上下文与页码/章节标注', async () => {
    vi.mocked(apiGetKnowledgeChunk).mockResolvedValueOnce({
      id: 'chunk-1',
      knowledgeBaseId: 'kb-1',
      documentId: 'doc-1',
      chunkIndex: 3,
      content: '第一行片段\n第二行片段',
      page: 4,
      section: '安装步骤',
      tokenCount: 100,
      contextBefore: '上文内容',
      contextAfter: '下文内容',
    })
    const wrapper = await mountList([kbCitation()])
    await wrapper.find('[data-testid="citation-card"]').trigger('click')

    bodyButton('citation-context-button')!.click()
    await flushPromises()

    expect(vi.mocked(apiGetKnowledgeChunk)).toHaveBeenCalledWith('kb-1', 'chunk-1')
    const context = bodyElement('citation-context')
    expect(context?.textContent).toContain('上文内容')
    expect(context?.textContent).toContain('下文内容')
    expect(bodyElement('citation-source')?.textContent).toContain('第 4 页')
    expect(bodyElement('citation-source')?.textContent).toContain('安装步骤')
  })

  it('查看上下文失败（403/404 等）：显示中文说明，可重试', async () => {
    vi.mocked(apiGetKnowledgeChunk).mockRejectedValueOnce(
      new ApiError('没有访问权限', 403, '12202'),
    )
    const wrapper = await mountList([kbCitation()])
    await wrapper.find('[data-testid="citation-card"]').trigger('click')
    bodyButton('citation-context-button')!.click()
    await flushPromises()

    expect(bodyElement('citation-context-error')?.textContent).toBe(
      '暂时无法查看上下文：你可能没有该知识库的访问权限，或内容已被删除。',
    )
    // 失败后保留入口，可再次尝试
    expect(bodyButton('citation-context-button')).not.toBeNull()
  })

  it('公开分享页（allow-context=false）：弹层只显示片段，没有「查看上下文」入口', async () => {
    const wrapper = await mountList([kbCitation()], { allowContext: false })
    await wrapper.find('[data-testid="citation-card"]').trigger('click')

    expect(bodyElement('citation-dialog')).not.toBeNull()
    expect(bodyElement('citation-context-button')).toBeNull()
    expect(bodyElement('citation-snippet')?.textContent).toContain('第一行片段')
  })

  it('弹层打开时按 Esc 只关弹层，不触发停止生成', async () => {
    const wrapper = await mountList([kbCitation()])
    await wrapper.find('[data-testid="citation-card"]').trigger('click')
    expect(bodyElement('citation-dialog')).not.toBeNull()

    const stopGeneration = vi.fn()
    const removeWindowListener = installWindowShortcuts(stopGeneration)
    try {
      const event = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
      document.dispatchEvent(event)
      await flushPromises()

      expect(bodyElement('citation-dialog')).toBeNull()
      expect(event.defaultPrevented).toBe(true)
      // 全局处理器对「已被其他处理器消费」的事件直接让位：不会停止生成
      expect(stopGeneration).not.toHaveBeenCalled()
    } finally {
      removeWindowListener()
    }
  })

  it('弹层没开时 Esc 不拦截：生成中按原规则停止生成', async () => {
    await mountList([kbCitation()])
    const stopGeneration = vi.fn()
    const removeWindowListener = installWindowShortcuts(stopGeneration)
    try {
      const event = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
      document.dispatchEvent(event)
      await flushPromises()

      expect(stopGeneration).toHaveBeenCalledTimes(1)
    } finally {
      removeWindowListener()
    }
  })

  it('点关闭按钮与点遮罩都能关掉弹层', async () => {
    const wrapper = await mountList([kbCitation()])
    await wrapper.find('[data-testid="citation-card"]').trigger('click')

    bodyButton('citation-dialog-close')!.click()
    await flushPromises()
    expect(bodyElement('citation-dialog')).toBeNull()

    await wrapper.find('[data-testid="citation-card"]').trigger('click')
    bodyElement('citation-dialog')!.dispatchEvent(new MouseEvent('click'))
    await flushPromises()
    expect(bodyElement('citation-dialog')).toBeNull()
  })
})
