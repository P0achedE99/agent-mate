import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import MessageItem from '@/components/chat/MessageItem.vue'
import type { ChatMessage, ToolCallRecord } from '@/api/conversations'

/**
 * 流式状态行（首字前给用户可感的进度）：气泡位置显示「思考中 / 调用工具中 ·
 * 已用 N 秒」，秒数每秒走一次；正文首字到达后状态行消失、气泡接管；思考文字
 * 默认收起可展开；无推理内容时不残留空的思考块。
 */

function assistantMsg(overrides: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id: 'a-1',
    conversationId: 'c-1',
    parentMessageId: 'u-1',
    role: 'assistant',
    content: '',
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

function pendingCall(): ToolCallRecord {
  return {
    callId: 'call-1',
    toolName: 'web_search',
    arguments: { query: '天气' },
    success: null,
    resultSummary: null,
  }
}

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

const wrappers: VueWrapper[] = []

/** Markdown 渲染是异步的（冷加载 markdown-it 等）：轮询等正文落地 */
async function waitForText(wrapper: VueWrapper, text: string): Promise<void> {
  const deadline = Date.now() + 3000
  while (!wrapper.text().includes(text) && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 25))
    await flushPromises()
  }
}

async function mountItem(message: ChatMessage, streaming = true): Promise<VueWrapper> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
  })
  await router.push('/')
  const wrapper = mount(MessageItem, {
    props: { message, streaming, conversationGenerating: true, branch: null },
    global: { plugins: [createPinia(), makeI18n(), router] },
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  document.body.innerHTML = ''
})

afterEach(() => {
  vi.useRealTimers()
  for (const w of wrappers.splice(0)) w.unmount()
  document.body.innerHTML = ''
})

describe('MessageItem：流式状态行', () => {
  it('首字之前：气泡位置显示状态行（思考中 · 已用 0 秒），不渲染空气泡', async () => {
    const wrapper = await mountItem(assistantMsg())
    expect(wrapper.text()).toContain('思考中 · 已用 0 秒')
    expect(wrapper.find('[data-testid="message-bubble"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('秒数每秒走一次（从开始流式起算）', async () => {
    vi.useFakeTimers()
    const wrapper = await mountItem(assistantMsg())
    expect(wrapper.text()).toContain('已用 0 秒')
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(wrapper.text()).toContain('思考中 · 已用 5 秒')
    wrapper.unmount()
  })

  it('工具调用尚未返回：状态行切到「调用工具中」，秒数继续累计', async () => {
    vi.useFakeTimers()
    const wrapper = await mountItem(assistantMsg({ toolCalls: [pendingCall()] }))
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(wrapper.text()).toContain('调用工具中 · 已用 2 秒')
    expect(wrapper.find('[data-testid="message-bubble"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('工具结果已回、正文未出：回到「思考中 · 已用 N 秒」', async () => {
    const wrapper = await mountItem(
      assistantMsg({ toolCalls: [{ ...pendingCall(), success: true, resultSummary: '晴' }] }),
    )
    expect(wrapper.text()).toContain('思考中 · 已用 0 秒')
    expect(wrapper.text()).not.toContain('调用工具中')
    wrapper.unmount()
  })

  it('正文首字到达：状态行消失、气泡接管正文，思考头退为「思考过程」', async () => {
    const wrapper = await mountItem(
      assistantMsg({ content: '北京今天晴', reasoningContent: '先想一下' }),
    )
    await waitForText(wrapper, '北京今天晴')
    expect(wrapper.text()).not.toContain('已用')
    expect(wrapper.text()).not.toContain('思考中')
    expect(wrapper.find('[data-testid="message-bubble"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('北京今天晴')
    expect(wrapper.find('[data-testid="thinking-label"]').text()).toBe('思考过程')
    wrapper.unmount()
  })

  it('无推理内容：正文到达后思考块整个消失，不残留空占位', async () => {
    const wrapper = await mountItem(assistantMsg({ content: '北京今天晴' }))
    expect(wrapper.find('[data-testid="thinking-block"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('思考文字默认收起，在消息里点击可展开实时查看', async () => {
    const wrapper = await mountItem(assistantMsg({ reasoningContent: '用户想查天气' }))
    expect(wrapper.text()).not.toContain('用户想查天气')
    await wrapper.find('[data-testid="thinking-toggle"]').trigger('click')
    expect(wrapper.text()).toContain('用户想查天气')
    wrapper.unmount()
  })

  it('流式结束：状态行消失且计时器清理（无推理时不残留思考块）', async () => {
    vi.useFakeTimers()
    const wrapper = await mountItem(assistantMsg())
    await wrapper.setProps({ streaming: false })
    await vi.advanceTimersByTimeAsync(10_000)
    await flushPromises()
    expect(wrapper.text()).not.toContain('已用')
    expect(wrapper.find('[data-testid="thinking-block"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="message-bubble"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('非流式历史消息：无状态行、无思考块，气泡正常渲染', async () => {
    const wrapper = await mountItem(assistantMsg({ content: '历史回答', status: 'completed' }), false)
    expect(wrapper.text()).not.toContain('已用')
    expect(wrapper.find('[data-testid="thinking-block"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="message-bubble"]').exists()).toBe(true)
    wrapper.unmount()
  })
})
