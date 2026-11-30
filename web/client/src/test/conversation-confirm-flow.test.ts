import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { ChatMessage } from '@/api/conversations'
import type { ChatStreamEvent } from '@/api/chat-stream'

/* 视图层接线（发送 / 停止 / 旁观接入）与敏感操作确认的集成；接口层打桩 */

/** 可编程同步事件源：message.created 走这条通道，测试直接投递给订阅者 */
const syncBus = vi.hoisted(() => ({
  handlers: [] as Array<(message: unknown) => void>,
  appendedHandlers: [] as Array<(message: unknown) => void>,
  updatedHandlers: [] as Array<(message: unknown) => void>,
}))

vi.mock('@/stores/sync', () => ({
  onSyncMessageCreated: (handler: (message: unknown) => void) => {
    syncBus.handlers.push(handler)
    return () => {
      const index = syncBus.handlers.indexOf(handler)
      if (index >= 0) syncBus.handlers.splice(index, 1)
    }
  },
  // 本文件的用例只投递 message.created；主动消息（message.appended）与整条
  // 更新（message.updated）的接线在各自用例文件里验证，这里仅需注册表存在
  onSyncMessageAppended: (handler: (message: unknown) => void) => {
    syncBus.appendedHandlers.push(handler)
    return () => {
      const index = syncBus.appendedHandlers.indexOf(handler)
      if (index >= 0) syncBus.appendedHandlers.splice(index, 1)
    }
  },
  onSyncMessageUpdated: (handler: (message: unknown) => void) => {
    syncBus.updatedHandlers.push(handler)
    return () => {
      const index = syncBus.updatedHandlers.indexOf(handler)
      if (index >= 0) syncBus.updatedHandlers.splice(index, 1)
    }
  },
  // 智能体形象变更（agent.updated）：本文件不投递，仅需注册与退订存在
  onSyncAgentUpdated: () => () => {},
}))

vi.mock('@/api/conversations', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  apiGetConversation: vi.fn(),
  apiListMessages: vi.fn(),
  apiStopGeneration: vi.fn(),
  apiDeleteMessage: vi.fn(),
  apiRateMessage: vi.fn(),
  apiUpdateConversation: vi.fn(),
  apiConfirmToolCall: vi.fn(),
}))
vi.mock('@/api/agents', () => ({ apiListAgents: vi.fn(), apiGetAgent: vi.fn(), apiGenerateAgentAvatar: vi.fn() }))
vi.mock('@/api/chat-stream', () => ({ openChatStream: vi.fn(), openMessageJoinStream: vi.fn() }))
vi.mock('@/api/files', () => ({ apiUploadFile: vi.fn() }))
vi.mock('@/lib/chat/image', () => ({
  isSupportedImage: () => true,
  prepareSquareAvatar: vi.fn(async () => ({
    file: new File(['x'], 'avatar.jpg', { type: 'image/jpeg' }),
  })),
  prepareImageFile: vi.fn(async (file: File) => ({ file, compressed: false })),
  MAX_IMAGE_BYTES: 4 * 1024 * 1024,
  MAX_AVATAR_BYTES: 2 * 1024 * 1024,
}))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
  Toaster: { template: '<div />' },
}))

import {
  apiConfirmToolCall,
  apiGetConversation,
  apiListMessages,
  apiStopGeneration,
} from '@/api/conversations'
import { apiListAgents } from '@/api/agents'
import { openChatStream, openMessageJoinStream } from '@/api/chat-stream'
import ConversationView from '@/views/ConversationView.vue'

const CONV = {
  id: 'c-1',
  agentId: 'agent-1',
  agent: { id: 'agent-1', name: '内置助手', avatarFileId: null, avatarUrl: null, themeColor: null },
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
    content: '今天晴',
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

/** 让 openChatStream 按脚本派发事件 */
function scriptStream(
  script: Array<[ChatStreamEvent, { event: string; data: string; id?: string }]>,
) {
  vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
    for (const [event, sse] of script) options.onEvent(event, sse)
  })
}

const mountedWrappers: ReturnType<typeof mount>[] = []

async function mountView(
  history: ChatMessage[] = [userMsg(), assistantMsg()],
  /** Markdown 异步渲染（冷加载）落地后应出现的目标文本，避免空等 */
  waitText = '今天晴',
) {
  vi.mocked(apiGetConversation).mockResolvedValue(CONV)
  vi.mocked(apiListMessages).mockResolvedValue({ list: history, hasMore: false })
  vi.mocked(apiListAgents).mockResolvedValue({ list: [], total: 0, page: 1, pageSize: 100 })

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
  setActivePinia(createPinia())

  const wrapper = mount(ConversationView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  mountedWrappers.push(wrapper)
  // Markdown 渲染为异步（冷加载 markdown-it 等）：等历史内容真正落地再返回
  const deadline = Date.now() + 3000
  while (!wrapper.text().includes(waitText) && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 25))
  }
  await flushPromises()
  return wrapper
}

/** 等动态 import（markdown-it 等）与后续微任务全部落地 */
async function settle() {
  await flushPromises()
  await new Promise((resolve) => setTimeout(resolve, 0))
  await flushPromises()
  await new Promise((resolve) => setTimeout(resolve, 0))
  await flushPromises()
}

async function sendMessage(wrapper: ReturnType<typeof mount>, text: string) {
  await wrapper.find('textarea').setValue(text)
  await wrapper.find('[data-testid="send-button"]').trigger('click')
  await settle()
}

const CONFIRM_EVENT = streamEvent(
  'confirm.required',
  { call_id: 'call-9', tool_name: 'deploy_bot', arguments: { env: 'prod' } },
  '2',
)

afterEach(() => {
  for (const w of mountedWrappers.splice(0)) w.unmount()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

beforeEach(() => {
  document.body.innerHTML = ''
  vi.clearAllMocks()
  syncBus.handlers = []
  syncBus.updatedHandlers = []
  vi.mocked(apiConfirmToolCall).mockResolvedValue(undefined)
})

describe('对话视图：敏感操作确认接线', () => {
  it('发送流收到 confirm.required → 消息下方出现待确认卡，点允许调确认接口', async () => {
    scriptStream([
      streamEvent('message.start', { message_id: 'a-new', model: 'deepseek-chat' }, '1'),
      CONFIRM_EVENT,
    ])
    const wrapper = await mountView()
    await sendMessage(wrapper, '部署一下')

    const card = wrapper.find('[data-testid="tool-confirm-card"]')
    expect(card.exists()).toBe(true)
    expect(card.text()).toContain('deploy_bot')
    expect(card.text()).toContain('剩余 5:00')
    // 过程行不重复展示待确认调用（脚本里没有其它调用，过程行不出现）
    expect(wrapper.find('[data-testid="tool-trail"]').exists()).toBe(false)

    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(apiConfirmToolCall)).toHaveBeenCalledWith('c-1', 'call-9', true)
    expect(wrapper.find('[data-testid="confirm-allowed"]').exists()).toBe(true)
  })

  it('点拒绝提交 approve=false', async () => {
    scriptStream([
      streamEvent('message.start', { message_id: 'a-new', model: 'deepseek-chat' }, '1'),
      CONFIRM_EVENT,
    ])
    const wrapper = await mountView()
    await sendMessage(wrapper, '部署一下')

    await wrapper.find('[data-testid="confirm-reject"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(apiConfirmToolCall)).toHaveBeenCalledWith('c-1', 'call-9', false)
    expect(wrapper.find('[data-testid="confirm-rejected"]').exists()).toBe(true)
  })

  it('tool.result（拒绝摘要）到达后确认卡收起为普通过程行', async () => {
    scriptStream([
      streamEvent('message.start', { message_id: 'a-new', model: 'deepseek-chat' }, '1'),
      CONFIRM_EVENT,
      streamEvent(
        'tool.result',
        { call_id: 'call-9', success: false, summary: '用户拒绝了本次操作' },
        '3',
      ),
    ])
    const wrapper = await mountView()
    await sendMessage(wrapper, '部署一下')
    await settle()

    expect(wrapper.find('[data-testid="tool-confirm-card"]').exists()).toBe(false)
    // 摘要原文在过程行展开后可见
    await wrapper.find('[data-testid="tool-trail"] button').trigger('click')
    expect(wrapper.text()).toContain('用户拒绝了本次操作')
  })

  it('停止生成：在途确认卡置为已停止；tool.result 到达后收起', async () => {
    vi.mocked(apiStopGeneration).mockResolvedValue(undefined)
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      options.onEvent(...CONFIRM_EVENT)
      await done
      // 用户点停止后服务端把在途确认按拒绝收尾，摘要是「已停止」
      options.onEvent(
        ...streamEvent(
          'tool.result',
          { call_id: 'call-9', success: false, summary: '已停止' },
          '3',
        ),
      )
      options.onEvent(...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'cancelled' }, '4'))
    })
    const wrapper = await mountView()
    await sendMessage(wrapper, '慢慢来')
    await flushPromises()
    expect(wrapper.find('[data-testid="tool-confirm-card"]').attributes('data-confirm-status')).toBe(
      'pending',
    )

    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await flushPromises()
    expect(apiStopGeneration).toHaveBeenCalledWith('c-1')
    expect(wrapper.find('[data-testid="tool-confirm-card"]').attributes('data-confirm-status')).toBe(
      'stopped',
    )
    expect(wrapper.find('[data-testid="confirm-stopped"]').exists()).toBe(true)
    // 已停止后不能再回答
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(false)

    release()
    await settle()
    expect(wrapper.find('[data-testid="tool-confirm-card"]').exists()).toBe(false)
    // 与真实服务端一致：过程行展开后摘要是「已停止」
    await wrapper.find('[data-testid="tool-trail"] button').trigger('click')
    expect(wrapper.text()).toContain('已停止')
  })

  it('中途加入（旁观）只显示只读确认卡，不出现回答按钮', async () => {
    vi.mocked(openMessageJoinStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a1', model: 'm' }, '1'))
      options.onEvent(...CONFIRM_EVENT)
      // 生成还在进行：挂起直到测试结束卸载
      await new Promise<void>(() => {})
    })
    // 历史里的助手消息是空正文的 generating 占位：等用户消息渲染落地即可，
    // 不等一个这条流里永远不会出现的回答文本
    const wrapper = await mountView(
      [userMsg(), assistantMsg({ status: 'generating', content: '' })],
      '帮我看天气',
    )
    await settle()

    expect(openMessageJoinStream).toHaveBeenCalled()
    const card = wrapper.find('[data-testid="tool-confirm-card"]')
    expect(card.exists()).toBe(true)
    expect(card.find('[data-testid="confirm-readonly-hint"]').exists()).toBe(true)
    expect(card.find('[data-testid="confirm-approve"]').exists()).toBe(false)
    expect(card.find('[data-testid="confirm-reject"]').exists()).toBe(false)
    expect(vi.mocked(apiConfirmToolCall)).not.toHaveBeenCalled()
  })

  it('落库快照替换草稿后确认态不残留：确认卡收起为普通过程行', async () => {
    // 服务端随 message.created 下发的落库版本没有确认态（mapMessage 不产出
    // confirm），流结束后收尾对账用它替换草稿，确认卡必须随之消失
    const snapshot = assistantMsg({
      id: 'a-new',
      content: '部署完成，已上线',
      status: 'completed',
      toolCalls: [
        {
          callId: 'call-9',
          toolName: 'deploy_bot',
          arguments: { env: 'prod' },
          success: true,
          resultSummary: '部署完成',
        },
      ],
    })
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      options.onEvent(...CONFIRM_EVENT)
      // 流挂起期间快照经同步通道到达（流式中的消息以本地草稿为准，先记录）
      for (const handler of [...syncBus.handlers]) handler(snapshot)
      options.onEvent(...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '2'))
    })
    const wrapper = await mountView()
    await sendMessage(wrapper, '部署一下')
    await settle()

    expect(wrapper.find('[data-testid="tool-confirm-card"]').exists()).toBe(false)
    // 快照的工具调用落在普通过程行，确认态没有残留在任何卡片上
    const trail = wrapper.find('[data-testid="tool-trail"]')
    expect(trail.exists()).toBe(true)
    await trail.find('button').trigger('click')
    expect(trail.text()).toContain('部署完成')
  })
})
