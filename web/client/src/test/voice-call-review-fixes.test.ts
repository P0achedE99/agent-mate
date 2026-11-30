import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { ChatMessage, ToolCallRecord } from '@/api/conversations'
import type { ChatStreamEvent } from '@/api/chat-stream'

/**
 * 语音通话相关的视图回归：
 * - 编辑重发在开流往返窗口（请求已发出、message.start 未到）内被拒时，
 *   先行落下的乐观用户消息必须被撤销，不留永远没有回答的幽灵消息，
 *   且编辑内容不能静默丢弃（放回输入框并提示）；
 * - 往返窗口内重新生成按钮随会话锁一并禁用，双击不再误弹「生成中」提示；
 * - 过程行（tool.call 登记）出现时恢复贴底跟随：toolCalls.length 在列表
 *   跟随的 watch 键里，过程行增高而正文不变也要滚动；确认卡的原地更新
 *   （length 不变）仍不触发列表滚动，由卡片 scrollIntoView 兜底。
 *
 * 开流 / 接口全部打桩，不真实调用。
 */

const h = vi.hoisted(() => {
  const device = {
    onChunk: null as ((chunk: { samples: Float32Array; sampleRate: number }) => void) | null,
    async start(onChunk: (chunk: { samples: Float32Array; sampleRate: number }) => void) {
      this.onChunk = onChunk
    },
    async stop() {
      this.onChunk = null
    },
  }
  return { device }
})

vi.mock('@/lib/audio', () => ({
  MicDeviceError: class extends Error {},
  VoiceRecorder: class {
    constructor(public options: Record<string, unknown>) {}
  },
  createMicrophoneDevice: () => h.device,
}))

vi.mock('@/lib/audio/speech-playback', () => ({
  unlockSpeechAudio: vi.fn(),
  speakMessage: vi.fn(),
  startStreamFollow: vi.fn(),
  feedStream: vi.fn(),
  endStreamFollow: vi.fn(),
  pauseSpeech: vi.fn(),
  resumeSpeech: vi.fn(),
  retrySpeech: vi.fn(),
  stopAll: vi.fn(),
  useSpeechPlaybackState: () => ({
    messageId: null,
    kind: null,
    status: 'idle',
    segmentIndex: 0,
    error: null,
    retryable: false,
  }),
  configureSpeechPlayback: vi.fn(),
  resetSpeechPlaybackForTest: vi.fn(),
}))

vi.mock('@/api/voice', () => ({
  apiTranscribe: vi.fn(async () => ({ text: '', language: null, durationMs: 0 })),
  apiListVoices: vi.fn(async () => []),
}))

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

import { openChatStream } from '@/api/chat-stream'
import { apiGetConversation, apiListMessages } from '@/api/conversations'
import { toast } from 'vue-sonner'
import MessageList from '@/components/chat/MessageList.vue'
import ConversationView from '@/views/ConversationView.vue'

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

function assistantMsg(): ChatMessage {
  return {
    id: 'a1',
    conversationId: 'c-1',
    parentMessageId: 'u1',
    role: 'assistant',
    content: '你好呀',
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

async function mountView() {
  vi.mocked(apiGetConversation).mockResolvedValue(CONV as never)
  vi.mocked(apiListMessages).mockResolvedValue({
    list: [userMsg(), assistantMsg()],
    hasMore: false,
  } as never)
  vi.mocked(await import('@/api/agents')).apiListAgents.mockResolvedValue({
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
    attachTo: document.body,
  })
  const deadline = Date.now() + 3000
  while (!wrapper.text().includes('你好呀') && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 25))
  }
  await flushPromises()
  return wrapper
}

async function waitUntil(condition: () => boolean, timeout = 3000): Promise<void> {
  const deadline = Date.now() + timeout
  while (!condition() && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 10))
    await flushPromises()
  }
  if (!condition()) throw new Error('waitUntil 超时：条件在时限内未成立')
}

beforeEach(() => {
  setActivePinia(createPinia())
  document.body.innerHTML = ''
  vi.clearAllMocks()
})

afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('编辑重发在开流往返窗口内被拒', () => {
  it('窗口内被拒：撤掉乐观消息、编辑内容放回输入框并提示；窗口结束后重发照常入列', async () => {
    const wrapper = await mountView()
    let release!: () => void
    try {
      // 先打开编辑器（此刻没有在途流，编辑按钮可用）
      const editButton = wrapper
        .findAll('button')
        .find((b) => b.attributes('aria-label') === '编辑后重发')
      expect(editButton).toBeTruthy()
      await editButton!.trigger('click')
      await flushPromises()
      const textarea = wrapper.find('[data-testid="message-item"] textarea')
      await textarea.setValue('编辑前的占位')

      // 第一条流挂住且不投递 message.start：进入开流往返窗口（generating 仍为
      // false）。往返窗口内消息操作按钮随会话锁禁用，这里模拟的是「编辑器
      // 已打开、保存落在窗口内」的真实时序
      const gate = new Promise<void>((resolve) => (release = resolve))
      vi.mocked(openChatStream).mockImplementationOnce(async () => {
        await gate
      })
      await wrapper.find('textarea[aria-label="消息输入框"]').setValue('占住窗口的消息')
      await wrapper.find('[data-testid="send-button"]').trigger('click')
      await flushPromises()
      expect(vi.mocked(openChatStream)).toHaveBeenCalledTimes(1)

      // 窗口内保存编辑：runStream 拒绝受理，乐观消息必须被撤销
      const editor = wrapper.find('[data-testid="message-item"] textarea')
      await editor.setValue('编辑后的新内容')
      const save = wrapper.findAll('button').find((b) => b.text().trim() === '保存并重发')
      await save!.trigger('click')
      await flushPromises()

      // 幽灵消息不存在；也没有为这次编辑开出第二条流
      const listText = wrapper.find('[data-testid="message-scroller"]').text()
      expect(listText).not.toContain('编辑后的新内容')
      expect(vi.mocked(openChatStream)).toHaveBeenCalledTimes(1)
      // 原消息仍在；编辑后的正文放回输入框（不丢用户内容）并给出提示
      expect(listText).toContain('帮我看天气')
      expect(
        (wrapper.find('textarea[aria-label="消息输入框"]').element as HTMLTextAreaElement).value,
      ).toBe('编辑后的新内容')
      expect(vi.mocked(toast.error)).toHaveBeenCalledWith('上一条回复还在生成中，请先停止或稍候')

      // 窗口结束（挂住的流终结，无事件的流按失败收尾、乐观消息照规则撤掉）
      release()
      await waitUntil(() => !wrapper.text().includes('占住窗口的消息'))
      await flushPromises()

      // 正向对照：窗口外编辑重发被受理，乐观消息入列、第二条流开出
      vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
        options.onEvent(...streamEvent('message.start', { message_id: 'a-e', model: 'm' }, '1'))
        options.onEvent(
          ...streamEvent('message.done', { message_id: 'a-e', finish_reason: 'stop' }, '2'),
        )
      })
      const editButton2 = wrapper
        .findAll('button')
        .find((b) => b.attributes('aria-label') === '编辑后重发')
      await editButton2!.trigger('click')
      await flushPromises()
      const textarea2 = wrapper.find('[data-testid="message-item"] textarea')
      await textarea2.setValue('编辑后的新内容')
      const save2 = wrapper.findAll('button').find((b) => b.text().trim() === '保存并重发')
      await save2!.trigger('click')
      await waitUntil(() => wrapper.text().includes('编辑后的新内容'))
      expect(vi.mocked(openChatStream)).toHaveBeenCalledTimes(2)
    } finally {
      release?.()
      await flushPromises()
      wrapper.unmount()
    }
  })

  it('输入框已有草稿时被拒：不覆盖草稿，编辑正文放进失败提示不丢内容', async () => {
    const wrapper = await mountView()
    let release!: () => void
    try {
      // 先打开编辑器（此刻没有在途流；往返窗口内编辑按钮禁用，打不开）
      const editButton = wrapper
        .findAll('button')
        .find((b) => b.attributes('aria-label') === '编辑后重发')
      expect(editButton).toBeTruthy()
      await editButton!.trigger('click')
      await flushPromises()

      // 第一条流挂住且不投递 message.start：进入开流往返窗口
      const gate = new Promise<void>((resolve) => (release = resolve))
      vi.mocked(openChatStream).mockImplementationOnce(async () => {
        await gate
      })
      await wrapper.find('textarea[aria-label="消息输入框"]').setValue('占住窗口的消息')
      await wrapper.find('[data-testid="send-button"]').trigger('click')
      await flushPromises()
      expect(vi.mocked(openChatStream)).toHaveBeenCalledTimes(1)

      // 窗口期内用户在输入框打下新草稿，然后保存编辑（修复前保存被拒会把
      // 编辑正文回填进输入框，盖掉用户正在打的草稿）
      await wrapper.find('textarea[aria-label="消息输入框"]').setValue('用户正在打的草稿')
      const editor = wrapper.find('[data-testid="message-item"] textarea')
      await editor.setValue('编辑后的新内容')
      const save = wrapper.findAll('button').find((b) => b.text().trim() === '保存并重发')
      await save!.trigger('click')
      await flushPromises()

      // 输入框草稿原样保留；编辑正文没有静默丢弃——并进生成锁提示
      const input = wrapper.find('textarea[aria-label="消息输入框"]').element as HTMLTextAreaElement
      expect(input.value).toBe('用户正在打的草稿')
      expect(vi.mocked(toast.error)).toHaveBeenCalledWith(
        '上一条回复还在生成中，请先停止或稍候：编辑后的新内容',
      )
      // 乐观消息已被撤掉，编辑内容没有变成消息
      expect(wrapper.find('[data-testid="message-scroller"]').text()).not.toContain('编辑后的新内容')
    } finally {
      release?.()
      await flushPromises()
      wrapper.unmount()
    }
  })

  it('往返窗口内重新生成按钮随会话锁一并禁用：双击不再误弹「生成中」提示', async () => {
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async () => {
      await gate
    })
    const wrapper = await mountView()
    try {
      await wrapper.find('textarea[aria-label="消息输入框"]').setValue('占住窗口的消息')
      await wrapper.find('[data-testid="send-button"]').trigger('click')
      await flushPromises()
      // 窗口内（generating 仍为 false）重新生成按钮即已禁用：
      // 修复前只看 generating，双击的第二下被拒后误弹「上一条回复还在生成中」
      const regenerate = wrapper
        .findAll('button')
        .find((b) => b.attributes('aria-label') === '重新生成')
      expect(regenerate).toBeTruthy()
      expect(regenerate!.attributes('disabled')).toBeDefined()
      expect(vi.mocked(toast.error)).not.toHaveBeenCalled()

      // 窗口结束后恢复可用
      release()
      await waitUntil(() => !wrapper.text().includes('占住窗口的消息'))
      await flushPromises()
      expect(regenerate!.attributes('disabled')).toBeUndefined()
      expect(vi.mocked(toast.error)).not.toHaveBeenCalled()
    } finally {
      release()
      await flushPromises()
      wrapper.unmount()
    }
  })
})

// ---- 消息列表贴底跟随（过程行出现时也要跟随） ----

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

function streamingAssistant(toolCalls: ToolCallRecord[]): ChatMessage {
  return { ...assistantMsg(), status: 'generating', toolCalls }
}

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

describe('过程行出现时贴底跟随', () => {
  it('tool.call 登记使 toolCalls.length 变化：正文未增也滚动跟随，确认卡由 scrollIntoView 兜底', async () => {
    const wrapper = mount(MessageList, {
      props: {
        path: [streamingAssistant([])],
        branches: {},
        streamingId: 'a1',
        conversationGenerating: true,
        loadingEarlier: false,
        hasEarlier: false,
      },
      global: { plugins: [createPinia(), makeI18n()] },
    })
    const scroll = stubScroll(wrapper.find('[data-testid="message-scroller"]').element)

    // 修复前 watch 键里没有 toolCalls.length：过程行渲染增高而正文不变，视图不跟随
    await wrapper.setProps({ path: [streamingAssistant([plainCall()])] })
    await flushPromises()
    expect(scroll.scrollTop).toBe(1200)

    // 确认卡按 call_id 原地更新（length 不变）：列表不动，由卡片挂载时的
    // scrollIntoView 兜底——桩必须被真实调用，否则兜底断了也无从发现
    const originalScrollIntoView = Element.prototype.scrollIntoView
    const scrollIntoView = vi.fn()
    Element.prototype.scrollIntoView =
      scrollIntoView as unknown as typeof Element.prototype.scrollIntoView
    try {
      scroll.writes = 0
      await wrapper.setProps({ path: [streamingAssistant([confirmCall()])] })
      await flushPromises()
      expect(scroll.writes).toBe(0)
      expect(scrollIntoView).toHaveBeenCalledWith({ block: 'nearest' })
    } finally {
      Element.prototype.scrollIntoView = originalScrollIntoView
      wrapper.unmount()
    }
  })
})
