import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { ChatMessage } from '@/api/conversations'
import type { ChatStreamEvent } from '@/api/chat-stream'

/**
 * 边生成边朗读的视图接线（W7）与消息朗读按钮（G4）：
 * 朗读管理是全局单份，这里打桩断言视图在正确的时机调用它——
 * - 开关打开：message.start 启动跟随、delta 喂入累积正文、done 收尾；
 * - 开关关闭：全程不碰朗读；
 * - 停止生成：同时停止朗读；
 * - 消息上的朗读按钮：speakMessage / 播放中的停止与暂停。
 */

const h = vi.hoisted(() => ({ autoRead: false }))

vi.mock('@/lib/audio/speech-playback', async () => {
  const { reactive } = await import('vue')
  const state = reactive({
    messageId: null as string | null,
    kind: null as 'message' | 'stream' | null,
    status: 'idle' as 'idle' | 'speaking' | 'paused' | 'error',
    segmentIndex: 0,
    error: null,
    retryable: false,
  })
  return {
    state,
    speakMessage: vi.fn(),
    startStreamFollow: vi.fn(),
    feedStream: vi.fn(),
    endStreamFollow: vi.fn(),
    pauseSpeech: vi.fn(),
    resumeSpeech: vi.fn(),
    retrySpeech: vi.fn(),
    stopAll: vi.fn(),
    useSpeechPlaybackState: () => state,
    configureSpeechPlayback: vi.fn(),
    resetSpeechPlaybackForTest: vi.fn(),
  }
})

vi.mock('@/stores/sync', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  onSyncMessageCreated: vi.fn((handler: (message: ChatMessage) => void) => {
    syncHandlers.add(handler)
    return () => syncHandlers.delete(handler)
  }),
}))

/** 测试里模拟「其他设备的新消息」到达（触发旁观接入） */
const syncHandlers = new Set<(message: ChatMessage) => void>()
function emitSyncMessageCreated(message: ChatMessage) {
  for (const handler of [...syncHandlers]) handler(message)
}

vi.mock('@/api/conversations', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  apiGetConversation: vi.fn(),
  apiListMessages: vi.fn(),
  apiStopGeneration: vi.fn(),
  apiDeleteMessage: vi.fn(),
  apiRateMessage: vi.fn(),
  apiUpdateConversation: vi.fn(),
}))
vi.mock('@/api/agents', () => ({ apiListAgents: vi.fn(), apiGetAgent: vi.fn(), apiGenerateAgentAvatar: vi.fn() }))
vi.mock('@/api/chat-stream', () => ({ openChatStream: vi.fn(), openMessageJoinStream: vi.fn() }))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
  Toaster: { template: '<div />' },
}))

import {
  endStreamFollow,
  feedStream,
  speakMessage,
  startStreamFollow,
  stopAll,
  useSpeechPlaybackState,
} from '@/lib/audio/speech-playback'
import { apiGetConversation, apiListMessages, apiStopGeneration } from '@/api/conversations'
import { apiListAgents } from '@/api/agents'
import { openChatStream, openMessageJoinStream } from '@/api/chat-stream'
import ConversationView from '@/views/ConversationView.vue'
import MessageItem from '@/components/chat/MessageItem.vue'

const CONV = {
  id: 'c-1',
  agentId: 'agent-1',
  agent: { id: 'agent-1', name: '内置助手', avatarFileId: null, avatarUrl: null },
  title: '测试会话',
  pinned: false,
  archived: false,
  folderId: null,
  variables: {},
  memoryEnabled: true,
  lastMessageAt: null,
  rollingSummaryState: { hasSummary: false, summarizedMessageCount: 0 },
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

function userMsg(): ChatMessage {
  return {
    id: 'u1',
    conversationId: 'c-1',
    parentMessageId: null,
    role: 'user',
    content: '帮我看天气',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none',
    createdAt: '2026-01-01T00:00:01Z',
  }
}

function assistantMsg(overrides: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id: 'a1',
    conversationId: 'c-1',
    parentMessageId: 'u1',
    role: 'assistant',
    content: '今天晴，适合出门。',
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

function streamEvent(
  event: string,
  data: unknown,
  id?: string,
): [ChatStreamEvent, { event: string; data: string; id?: string }] {
  return [
    { event, data } as ChatStreamEvent,
    { event, data: JSON.stringify(data ?? ''), ...(id ? { id } : {}) },
  ]
}

async function mountView(history: ChatMessage[] = [userMsg(), assistantMsg()]) {
  vi.mocked(apiGetConversation).mockResolvedValue(CONV as never)
  vi.mocked(apiListMessages).mockResolvedValue({ list: history, hasMore: false } as never)
  vi.mocked(apiListAgents).mockResolvedValue({
    list: [],
    total: 0,
    page: 1,
    pageSize: 100,
  } as never)

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: ConversationView },
    ],
  })
  await router.push('/c/c-1')
  await router.isReady()

  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })

  const wrapper = mount(ConversationView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  // 等历史内容渲染落地
  const deadline = Date.now() + 3000
  while (!wrapper.text().includes('今天晴') && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 25))
  }
  await flushPromises()
  return { wrapper, router }
}

async function settle() {
  await flushPromises()
  await new Promise((resolve) => setTimeout(resolve, 0))
  await flushPromises()
}

async function sendMessage(
  wrapper: Awaited<ReturnType<typeof mountView>>['wrapper'],
  text: string,
) {
  const textarea = wrapper.find('textarea')
  await textarea.setValue(text)
  await wrapper.find('[data-testid="send-button"]').trigger('click')
  await settle()
}

beforeEach(() => {
  setActivePinia(createPinia())
  document.body.innerHTML = ''
  localStorage.clear()
  h.autoRead = false
  vi.clearAllMocks()
})

afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('ConversationView：边生成边朗读接线（W7）', () => {
  it('start 启动跟随、delta 按归并帧喂入累积正文、done 收尾残句（开关判断在朗读管理内部）', async () => {
    localStorage.setItem('am.speech.auto-read', '1')
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(
        ...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'),
      )
      options.onEvent(...streamEvent('message.delta', { delta: '今天' }, '2'))
      options.onEvent(...streamEvent('message.delta', { delta: '晴，26 度。' }, '3'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '4'),
      )
    })
    const { wrapper } = await mountView()
    await sendMessage(wrapper, '帮我看天气')
    expect(startStreamFollow).toHaveBeenCalledWith('a-new')
    // 增量按帧归并：至少喂过一次，最后一次是累积全文
    expect(feedStream).toHaveBeenCalled()
    expect(feedStream).toHaveBeenLastCalledWith('a-new', '今天晴，26 度。')
    expect(endStreamFollow).toHaveBeenCalledWith('a-new', '今天晴，26 度。')
    wrapper.unmount()
  })

  it('旁观接入路径同样接线：start 跟随、delta 喂入、done 收尾', async () => {
    localStorage.setItem('am.speech.auto-read', '1')
    vi.mocked(openMessageJoinStream).mockImplementationOnce(async (options) => {
      options.onEvent(
        ...streamEvent('message.start', { message_id: 'a-gen', model: 'm' }, '1'),
      )
      options.onEvent(...streamEvent('message.delta', { delta: '接入的回答。' }, '2'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-gen', finish_reason: 'stop' }, '3'),
      )
    })
    const { wrapper } = await mountView()
    // 其他设备正在生成一条回答 → 触发旁观接入流
    emitSyncMessageCreated(
      assistantMsg({ id: 'a-gen', status: 'generating', content: '' }),
    )
    const deadline = Date.now() + 2000
    while (!wrapper.text().includes('接入的回答') && Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 25))
    }
    await settle()
    expect(startStreamFollow).toHaveBeenCalledWith('a-gen')
    expect(feedStream).toHaveBeenLastCalledWith('a-gen', '接入的回答。')
    expect(endStreamFollow).toHaveBeenCalledWith('a-gen', '接入的回答。')
    wrapper.unmount()
  })

  it('点「停止生成」：同时停止朗读（stopAll）', async () => {
    localStorage.setItem('am.speech.auto-read', '1')
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(
        ...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'),
      )
      options.onEvent(...streamEvent('message.delta', { delta: '慢慢生成' }, '2'))
      await done
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'cancelled' }, '3'),
      )
    })
    vi.mocked(apiStopGeneration).mockResolvedValue(undefined as never)
    const { wrapper } = await mountView()
    await sendMessage(wrapper, '帮我看天气')
    expect(startStreamFollow).toHaveBeenCalledWith('a-new')
    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await settle()
    expect(stopAll).toHaveBeenCalled()
    release()
    await settle()
    // done(cancelled) 到达时朗读已停，收尾是空操作（不再以流式会话重复启动）
    expect(endStreamFollow).toHaveBeenCalledWith('a-new', '慢慢生成')
    wrapper.unmount()
  })

  it('切换会话：朗读停止（挂载时的 immediate watch 也会停一次，比对其增量）', async () => {
    localStorage.setItem('am.speech.auto-read', '1')
    const { wrapper, router } = await mountView()
    const callsAfterMount = vi.mocked(stopAll).mock.calls.length
    expect(callsAfterMount).toBeGreaterThanOrEqual(1)
    await router.push('/c/c-2')
    await settle()
    expect(vi.mocked(stopAll).mock.calls.length).toBeGreaterThan(callsAfterMount)
    wrapper.unmount()
  })
})

describe('MessageItem：消息朗读按钮（G4）', () => {
  function mountItem(message = assistantMsg()) {
    const i18n = createI18n({
      legacy: false,
      locale: 'zh-CN',
      fallbackLocale: 'zh-CN',
      missingWarn: false,
      fallbackWarn: false,
      messages: { 'zh-CN': zhCN },
    })
    return mount(MessageItem, {
      props: {
        message,
        streaming: false,
        conversationGenerating: false,
        branch: null,
      },
      global: { plugins: [createPinia(), i18n] },
    })
  }

  it('点朗读：用完整正文调用 speakMessage', async () => {
    const wrapper = mountItem()
    await settle()
    await wrapper.find('[data-testid="message-speak"]').trigger('click')
    expect(speakMessage).toHaveBeenCalledWith('a1', '今天晴，适合出门。')
    wrapper.unmount()
  })

  it('本条正在朗读：状态条显示第 N 句，按钮变为停止，可暂停/继续', async () => {
    const wrapper = mountItem()
    await settle()
    const state = useSpeechPlaybackState()
    state.messageId = 'a1'
    state.kind = 'message'
    state.status = 'speaking'
    state.segmentIndex = 3
    await flushPromises()
    expect(wrapper.text()).toContain('正在朗读 第 3 句')
    expect(wrapper.find('[data-testid="speech-bar"]').exists()).toBe(true)

    await wrapper.find('[data-testid="speech-pause-toggle"]').trigger('click')
    const { pauseSpeech } = await import('@/lib/audio/speech-playback')
    expect(vi.mocked(pauseSpeech)).toHaveBeenCalledTimes(1)

    state.status = 'paused'
    await flushPromises()
    expect(wrapper.text()).toContain('朗读已暂停')
    await wrapper.find('[data-testid="speech-pause-toggle"]').trigger('click')
    const { resumeSpeech } = await import('@/lib/audio/speech-playback')
    expect(vi.mocked(resumeSpeech)).toHaveBeenCalledTimes(1)

    await wrapper.find('[data-testid="message-speak"]').trigger('click')
    expect(stopAll).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('朗读失败：状态条展示错误并可重试（手动朗读）', async () => {
    const wrapper = mountItem()
    await settle()
    const state = useSpeechPlaybackState()
    state.messageId = 'a1'
    state.kind = 'message'
    state.status = 'error'
    state.error = null
    state.retryable = true
    await flushPromises()
    expect(wrapper.text()).toContain('朗读失败，请稍后重试')
    await wrapper.find('[data-testid="speech-retry"]').trigger('click')
    const { retrySpeech } = await import('@/lib/audio/speech-playback')
    expect(vi.mocked(retrySpeech)).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('卸载（消息被删除 / 换分支 / 切会话）：正在播本条就停止', async () => {
    const wrapper = mountItem()
    await settle()
    const state = useSpeechPlaybackState()
    state.messageId = 'a1'
    state.status = 'speaking'
    wrapper.unmount()
    expect(stopAll).toHaveBeenCalledTimes(1)
  })

  it('用户消息与失败消息没有朗读按钮', async () => {
    const wrapper = mountItem(userMsg())
    await settle()
    expect(wrapper.find('[data-testid="message-speak"]').exists()).toBe(false)
    wrapper.unmount()

    const failed = mountItem(assistantMsg({ status: 'failed', errorMessage: '生成失败' }))
    await settle()
    expect(failed.find('[data-testid="message-speak"]').exists()).toBe(false)
    failed.unmount()
  })
})
