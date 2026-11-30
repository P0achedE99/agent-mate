import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createPinia } from 'pinia'
import zhCN from '@/locales/zh-CN'
import MessageList from '@/components/chat/MessageList.vue'
import type { ChatMessage, ToolCallRecord } from '@/api/conversations'

/**
 * 消息列表的贴底跟随：流式正文增长时跟随，用户上滑后不拉回。
 * 确认卡的可见性不靠列表 watch——真实事件顺序是先 tool.call（登记记录，
 * toolCalls.length 变化）后 confirm.required（按 call_id 原地更新，length
 * 不变），watch 对确认卡的出现触发不到；强制滚动由确认卡挂载时的
 * scrollIntoView 兜底（5 分钟被动超时等于静默拒绝，比拉到底更糟）。
 * jsdom 没有真实布局，滚动位置用可编程的 scrollTop / scrollHeight 桩。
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

function assistantMsg(overrides: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id: 'a-1',
    conversationId: 'c-1',
    parentMessageId: 'u-1',
    role: 'assistant',
    content: '正在处理',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'generating',
    usage: null,
    model: 'deepseek-chat',
    errorMessage: null,
    rating: 'none',
    createdAt: '2026-01-01T00:00:02Z',
    ...overrides,
  }
}

function confirmCall(): ToolCallRecord {
  return {
    callId: 'call-9',
    toolName: 'deploy_bot',
    arguments: { env: 'prod' },
    success: null,
    resultSummary: null,
    confirm: {
      status: 'pending',
      approved: null,
      requestedAt: Date.now(),
      error: null,
      readonly: false,
    },
  }
}

/** tool.call 已登记、确认态尚未到达的记录（真实顺序里它先于 confirm.required） */
function plainCall(): ToolCallRecord {
  const call = confirmCall()
  delete call.confirm
  return call
}

/** 给滚动容器桩上可编程的滚动尺寸：记录 scrollTop 被赋值的次数与最终值 */
function stubScroll(el: Element) {
  const state = { scrollTop: 0, writes: 0 }
  Object.defineProperty(el, 'scrollHeight', { configurable: true, value: 1200 })
  Object.defineProperty(el, 'clientHeight', { configurable: true, value: 300 })
  Object.defineProperty(el, 'scrollTop', {
    configurable: true,
    get: () => state.scrollTop,
    set: (value: number) => {
      state.scrollTop = value
      state.writes += 1
    },
  })
  return state
}

const wrappers: ReturnType<typeof mount>[] = []

function mountList(path: ChatMessage[]) {
  const wrapper = mount(MessageList, {
    props: {
      path,
      branches: {},
      streamingId: path[path.length - 1]?.id ?? null,
      conversationGenerating: true,
      loadingEarlier: false,
      hasEarlier: false,
    },
    global: { plugins: [createPinia(), makeI18n()] },
  })
  wrappers.push(wrapper)
  return wrapper
}

beforeEach(() => {
  // 确认卡挂载时会滚进视口；jsdom 未实现该方法，用桩记录调用
  Element.prototype.scrollIntoView = vi.fn()
  document.body.innerHTML = ''
})

afterEach(() => {
  for (const w of wrappers.splice(0)) w.unmount()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('消息列表贴底跟随（真实事件顺序 / 流式增长）', () => {
  it('确认卡出现按真实顺序（tool.call 已登记、confirm.required 原地更新）：列表 watch 不动，卡片 scrollIntoView 兜底', async () => {
    // 服务端先发 tool.call（记录登记，length 1、无确认态）后发 confirm.required
    const wrapper = mountList([assistantMsg({ toolCalls: [plainCall()] })])
    const scroll = stubScroll(wrapper.find('[data-testid="message-scroller"]').element)

    // confirm.required 按 call_id 原地更新记录：toolCalls.length 不变、正文不变，
    // 修复前声称由 length 驱动的列表跟随实际触发不到
    const next = assistantMsg({ toolCalls: [confirmCall()] })
    await wrapper.setProps({ path: [next] })
    await flushPromises()

    expect(scroll.writes).toBe(0)
    expect(scroll.scrollTop).toBe(0)
    // 强制滚动由卡片挂载时的 scrollIntoView 完成（block: nearest）
    expect(Element.prototype.scrollIntoView).toHaveBeenCalledWith({ block: 'nearest' })
  })

  it('流式正文增长仍然跟随（既有行为不回归）', async () => {
    const wrapper = mountList([assistantMsg()])
    const scroll = stubScroll(wrapper.find('[data-testid="message-scroller"]').element)

    await wrapper.setProps({ path: [assistantMsg({ content: '正在处理，稍等' })] })
    await flushPromises()

    expect(scroll.scrollTop).toBe(1200)
  })

  it('用户上滑阅读时正文增长不拉回（回到底部按钮出现）', async () => {
    const wrapper = mountList([assistantMsg()])
    const el = wrapper.find('[data-testid="message-scroller"]').element
    const scroll = stubScroll(el)
    scroll.scrollTop = 0 // 模拟上滑：距底部 900px
    scroll.writes = 0 // 模拟上滑的赋值是测试自己做的，不计入组件的跟随写入

    el.dispatchEvent(new Event('scroll'))
    await wrapper.setProps({ path: [assistantMsg({ content: '正文继续增长' })] })
    await flushPromises()

    expect(scroll.writes).toBe(0)
    expect(wrapper.find('[data-testid="back-to-bottom"]').exists()).toBe(true)
  })
})
