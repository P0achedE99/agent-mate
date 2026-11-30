import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import MessageItem from '@/components/chat/MessageItem.vue'
import { toast } from 'vue-sonner'
import type { ChatMessage } from '@/api/conversations'

/**
 * 存为笔记（M4，MessageItem 操作条）：无划选存整条、划选正文子串存片段、
 * 选区与原文对不上回退整条并提示、提交的 from-message 请求体、成功轻提示带
 * 「查看」跳笔记页。片段子串校验本身（resolveNoteExcerpt）在 api-notes 用例覆盖。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub
let wrapper: VueWrapper | null = null
let router: Router

const CONTENT = '今天晴，适合出门。记得带伞。'

function assistantMsg(overrides: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id: 'a1',
    conversationId: 'c-1',
    parentMessageId: 'u1',
    role: 'assistant',
    content: CONTENT,
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: 'deepseek-chat',
    errorMessage: null,
    rating: 'none',
    createdAt: '2026-01-01T00:00:02Z',
    ...overrides,
  }
}

async function mountItem(message: ChatMessage): Promise<void> {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/notes', name: 'notes', component: { template: '<div class="notes-stub" />' } },
      { path: '/', name: 'home', component: { template: '<div class="home-stub" />' } },
    ],
  })
  await router.push('/')
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(MessageItem, {
    attachTo: document.body,
    props: { message, streaming: false, conversationGenerating: false, branch: null },
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
}

async function clickBody(selector: string): Promise<void> {
  const el = document.querySelector<HTMLElement>(selector)
  if (!el) throw new Error(`找不到元素 ${selector}`)
  el.click()
  await flushPromises()
}

/** 弹层内容经 Teleport 挂在 body 上，断言一律走 document 而不是 wrapper.find */
function bodyText(testid: string): string {
  const el = document.querySelector(`[data-testid="${testid}"]`)
  if (!el) throw new Error(`找不到元素 ${testid}`)
  return el.textContent ?? ''
}

function bodyExists(testid: string): boolean {
  return document.querySelector(`[data-testid="${testid}"]`) != null
}

/** 模拟一次落在本条消息正文里的划选：document.getSelection 返回伪选区并广播 selectionchange */
function mockSelection(text: string | null): void {
  const anchor =
    document.querySelector<HTMLElement>('.am-prose') ?? document.body
  const selection = {
    isCollapsed: text === null,
    anchorNode: anchor,
    toString: () => text ?? '',
  }
  vi.spyOn(document, 'getSelection').mockReturnValue(selection as unknown as Selection)
  document.dispatchEvent(new Event('selectionchange'))
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stub.on('POST', '/notes/from-message', () =>
    envelope({
      id: 'n-9',
      title: '今天晴，适合出门。记得带伞。',
      content: CONTENT,
      tags: [],
      source: { conversation_id: 'c-1', message_id: 'a1' },
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    }),
  )
  vi.mocked(toast.success).mockClear()
  vi.mocked(toast.error).mockClear()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('存为笔记（MessageItem）', () => {
  it('助手消息有「存为笔记」按钮；用户消息没有', async () => {
    await mountItem(assistantMsg())
    expect(wrapper!.find('[data-testid="message-save-note"]').exists()).toBe(true)
    wrapper?.unmount()
    wrapper = null
    document.body.innerHTML = ''
    const user = assistantMsg({ id: 'u1', role: 'user', parentMessageId: null })
    await mountItem(user)
    expect(wrapper!.find('[data-testid="message-save-note"]').exists()).toBe(false)
  })

  it('无划选：提示存整条，提交体不带 excerpt', async () => {
    await mountItem(assistantMsg())
    mockSelection(null)
    await clickBody('[data-testid="message-save-note"]')
    expect(bodyText('save-note-scope')).toBe(
      '没有划选片段，将保存整条回答',
    )
    expect(bodyText('save-note-preview')).toBe(CONTENT)
    await clickBody('[data-testid="save-note-submit"]')
    expect(stub.calls[0]!.body).toEqual({
      conversation_id: 'c-1',
      message_id: 'a1',
      tags: [],
    })
    expect(toast.success).toHaveBeenCalled()
    // 轻提示带「查看」：点击跳到笔记页
    const options = vi.mocked(toast.success).mock.calls[0]?.[1] as {
      action?: { onClick?: () => void }
    }
    options?.action?.onClick?.()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/notes')
  })

  it('划选正文子串：提示存片段，提交体带 excerpt', async () => {
    await mountItem(assistantMsg())
    mockSelection('今天晴，适合出门。')
    await clickBody('[data-testid="message-save-note"]')
    expect(bodyText('save-note-scope')).toBe('将保存选中的片段')
    expect(bodyText('save-note-preview')).toBe('今天晴，适合出门。')
    // 顺手加一个标签再提交
    const tagInput = document.querySelector<HTMLInputElement>('[data-testid="save-note-tag-input"]')!
    tagInput.value = '生活'
    tagInput.dispatchEvent(new Event('input', { bubbles: true }))
    tagInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    await clickBody('[data-testid="save-note-submit"]')
    expect(stub.calls[0]!.body).toEqual({
      conversation_id: 'c-1',
      message_id: 'a1',
      excerpt: '今天晴，适合出门。',
      tags: ['生活'],
    })
  })

  it('选区与原文对不上（渲染差异）：回退存整条并给对应提示', async () => {
    await mountItem(assistantMsg())
    // 渲染后的文本没有 Markdown 标记；这里选一段原文里不存在的话
    mockSelection('今天晴适合出门（无标点）')
    await clickBody('[data-testid="message-save-note"]')
    expect(bodyText('save-note-scope')).toBe(
      '选中的片段与原文对不上，将保存整条回答',
    )
    await clickBody('[data-testid="save-note-submit"]')
    expect(stub.calls[0]!.body).toEqual({
      conversation_id: 'c-1',
      message_id: 'a1',
      tags: [],
    })
  })

  it('后端拒绝（422/15002 非子串）：toast 展示后端说明，弹层保持打开', async () => {
    // 直接返回 Response（带 422 状态码与错误信封），不走 envelope 包装
    stub.on('POST', '/notes/from-message', () => error422())
    await mountItem(assistantMsg())
    await clickBody('[data-testid="message-save-note"]')
    await clickBody('[data-testid="save-note-submit"]')
    expect(toast.error).toHaveBeenCalledWith('片段不是消息正文的子串')
    expect(bodyExists('save-note-form')).toBe(true)
  })

  it('失败的消息（failed）没有存为笔记按钮', async () => {
    await mountItem(assistantMsg({ status: 'failed', errorMessage: '出错了' }))
    expect(wrapper!.find('[data-testid="message-save-note"]').exists()).toBe(false)
  })
})

function error422(): Response {
  return new Response(JSON.stringify({ code: 15002, message: '片段不是消息正文的子串', data: null }), {
    status: 422,
    headers: { 'Content-Type': 'application/json' },
  })
}
