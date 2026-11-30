import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { ChatMessage, Conversation } from '@/api/conversations'
import type { ChatStreamEvent } from '@/api/chat-stream'

/* 可编程同步事件源：按服务端真实顺序推 message.created，验证实时视图与刷新后一致 */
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
  // 本文件的用例只投递 message.created；主动消息（message.appended）的接线
  // 在 main-conversation.test.ts 里验证，这里仅需注册表存在
  onSyncMessageAppended: (handler: (message: unknown) => void) => {
    syncBus.appendedHandlers.push(handler)
    return () => {
      const index = syncBus.appendedHandlers.indexOf(handler)
      if (index >= 0) syncBus.appendedHandlers.splice(index, 1)
    }
  },
  // message.updated（附件后到整条替换）的接线在本文件新增用例里验证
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
}))
vi.mock('@/api/agents', () => ({ apiListAgents: vi.fn(), apiGetAgent: vi.fn(), apiGenerateAgentAvatar: vi.fn() }))
vi.mock('@/api/chat-stream', () => ({ openChatStream: vi.fn() }))

import { apiGetConversation, apiListMessages } from '@/api/conversations'
import { apiListAgents } from '@/api/agents'
import { openChatStream } from '@/api/chat-stream'
import ConversationView from '@/views/ConversationView.vue'

const CONV: Conversation = {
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

function msg(
  id: string,
  role: 'user' | 'assistant',
  parentMessageId: string | null,
  content: string,
  createdAt: string,
): ChatMessage {
  return {
    id,
    conversationId: 'c-1',
    parentMessageId,
    role,
    content,
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: role === 'assistant' ? 'deepseek-chat' : null,
    errorMessage: null,
    rating: 'none',
    createdAt,
  }
}

const U1 = msg('u1', 'user', null, '第一条提问', '2026-01-01T00:00:01Z')
const A1 = msg('a1', 'assistant', 'u1', '第一条回答', '2026-01-01T00:00:02Z')

/** 服务端随 message.created 下发的正式用户消息（内容与发送一致） */
function syncUser(
  id: string,
  parent: string | null,
  content: string,
  createdAt: string,
): ChatMessage {
  return msg(id, 'user', parent, content, createdAt)
}

async function mountView(history: ChatMessage[] = []) {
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
  const wrapper = mount(ConversationView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return wrapper
}

async function settle() {
  await flushPromises()
  await new Promise((resolve) => setTimeout(resolve, 0))
  await flushPromises()
}

/** 等 Markdown 异步渲染（冷加载 markdown-it 需要若干个宏任务）出目标文本 */
async function waitForText(
  wrapper: Awaited<ReturnType<typeof mountView>>,
  text: string,
  timeoutMs = 5000,
) {
  const deadline = Date.now() + timeoutMs
  while (!wrapper.text().includes(text)) {
    if (Date.now() > deadline) throw new Error(`等待文本超时：${text}`)
    await new Promise((resolve) => setTimeout(resolve, 25))
  }
}

async function sendViaUi(wrapper: Awaited<ReturnType<typeof mountView>>, text: string) {
  await wrapper.find('textarea').setValue(text)
  await wrapper.find('[data-testid="send-button"]').trigger('click')
  await settle()
}

function emitSync(message: ChatMessage) {
  for (const handler of [...syncBus.handlers]) handler(message)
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

/** 断言实时视图与刷新后一致：恰好 path 上这些消息、顺序正确、无分支切换器 */
async function expectView(wrapper: Awaited<ReturnType<typeof mountView>>, contents: string[]) {
  // 最后一条内容渲染完成（Markdown 异步渲染需要等若干宏任务）
  await waitForText(wrapper, contents[contents.length - 1]!)
  const items = wrapper.findAll('[data-testid="message-item"]')
  expect(items).toHaveLength(contents.length)
  const rendered = items.map((item) => item.text())
  contents.forEach((content, index) => {
    expect(rendered[index]).toContain(content)
  })
  // 没有多余兄弟：任何位置都不出现分支切换器
  expect(wrapper.find('[data-testid="branch-switcher"]').exists()).toBe(false)
  // 用户内容只出现一次（没有被当成并列兄弟重复渲染）
  const userContents = contents.filter((_, index) => index % 2 === 0)
  for (const content of userContents) {
    const matches = wrapper.text().split(content).length - 1
    expect(matches).toBe(1)
  }
}

beforeEach(() => {
  document.body.innerHTML = ''
  syncBus.handlers = []
  syncBus.updatedHandlers = []
  vi.clearAllMocks()
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('同步 message.created 与乐观视图的合并', () => {
  it('早到：用户消息的同步事件先于 message.start 到达（复现 A 的根源）', async () => {
    const wrapper = await mountView([])
    // 服务端先存用户消息再开流：同步事件可能先于流的 message.start 到达
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      emitSync(syncUser('u-real-2', null, '请只回复：一', '2026-01-01T00:00:10Z'))
      options.onEvent(
        ...streamEvent('message.start', { message_id: 'a-real-2', model: 'deepseek-chat' }, '1'),
      )
      options.onEvent(...streamEvent('message.delta', { delta: '我是一' }, '2'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-real-2', finish_reason: 'stop' }, '3'),
      )
    })
    await sendViaUi(wrapper, '请只回复：一')

    // 树上恰好两个节点：正式用户消息 + 回答；父链 用户→助手；无并列兄弟
    await expectView(wrapper, ['请只回复：一', '我是一'])
    expect(wrapper.text()).not.toContain('请只回复：请只回复')
    // 乐观临时 ID 已被替换：文本里不应残留重复气泡
  }, 20000)

  it('第二条（复现 B）：非空会话里同步早到，视图保持完整路径', async () => {
    const wrapper = await mountView([U1, A1])
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      emitSync(syncUser('u-real-2', 'a1', '请只回复四个字：第二条到', '2026-01-01T00:00:11Z'))
      options.onEvent(
        ...streamEvent('message.start', { message_id: 'a-real-2', model: 'deepseek-chat' }, '1'),
      )
      options.onEvent(...streamEvent('message.delta', { delta: '第二条到' }, '2'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-real-2', finish_reason: 'stop' }, '3'),
      )
    })
    await sendViaUi(wrapper, '请只回复四个字：第二条到')

    await expectView(wrapper, ['第一条提问', '第一条回答', '请只回复四个字：第二条到', '第二条到'])
  }, 20000)

  it('正常顺序：同步事件在流式过程中到达', async () => {
    const wrapper = await mountView([U1, A1])
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-real-2', model: 'm' }, '1'))
      options.onEvent(...streamEvent('message.delta', { delta: '第二条到' }, '2'))
      // 服务端在开流后立刻广播用户消息；这里在流中途送达
      emitSync(syncUser('u-real-2', 'a1', '请只回复四个字：第二条到', '2026-01-01T00:00:11Z'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-real-2', finish_reason: 'stop' }, '3'),
      )
    })
    await sendViaUi(wrapper, '请只回复四个字：第二条到')

    await expectView(wrapper, ['第一条提问', '第一条回答', '请只回复四个字：第二条到', '第二条到'])
  }, 20000)

  it('晚到：全部同步事件在流结束后才到达，树最终一致', async () => {
    const wrapper = await mountView([U1, A1])
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-real-2', model: 'm' }, '1'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-real-2', finish_reason: 'stop' }, '2'),
      )
    })
    await sendViaUi(wrapper, '请只回复四个字：第二条到')
    // 流已结束但同步事件一个都没到：本地仍显示乐观用户消息 + 本地草稿回答
    expect(wrapper.findAll('[data-testid="message-item"]')).toHaveLength(4)

    // 稍后（如断线重连补发）依次送达
    emitSync(syncUser('u-real-2', 'a1', '请只回复四个字：第二条到', '2026-01-01T00:00:11Z'))
    await settle()
    emitSync(msg('a-real-2', 'assistant', 'u-real-2', '第二条到', '2026-01-01T00:00:12Z'))
    await settle()

    await expectView(wrapper, ['第一条提问', '第一条回答', '请只回复四个字：第二条到', '第二条到'])
  }, 20000)

  it('乱序：助手消息的同步事件先于用户消息到达，不产生孤儿根、不跳视图', async () => {
    const wrapper = await mountView([U1, A1])
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-real-2', model: 'm' }, '1'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-real-2', finish_reason: 'stop' }, '2'),
      )
    })
    await sendViaUi(wrapper, '请只回复四个字：第二条到')
    const before = wrapper.findAll('[data-testid="message-item"]').length
    expect(before).toBe(4)

    // 助手消息先到：它的父节点（正式用户消息）还不在树里，必须暂存而非入树
    emitSync(msg('a-real-2', 'assistant', 'u-real-2', '第二条到', '2026-01-01T00:00:12Z'))
    await settle()
    // 视图不能跳成只剩回答，也不能多出节点
    expect(wrapper.findAll('[data-testid="message-item"]')).toHaveLength(4)
    expect(wrapper.text()).toContain('第一条提问')

    // 用户消息到达后补挂，树收敛
    emitSync(syncUser('u-real-2', 'a1', '请只回复四个字：第二条到', '2026-01-01T00:00:11Z'))
    await settle()
    await expectView(wrapper, ['第一条提问', '第一条回答', '请只回复四个字：第二条到', '第二条到'])
  }, 20000)

  it('重复：同一消息的同步事件多次到达不产生重复节点', async () => {
    const wrapper = await mountView([U1, A1])
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-real-2', model: 'm' }, '1'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-real-2', finish_reason: 'stop' }, '2'),
      )
    })
    await sendViaUi(wrapper, '请只回复四个字：第二条到')

    const user = syncUser('u-real-2', 'a1', '请只回复四个字：第二条到', '2026-01-01T00:00:11Z')
    const assistant = msg('a-real-2', 'assistant', 'u-real-2', '第二条到', '2026-01-01T00:00:12Z')
    emitSync(user)
    emitSync(user)
    await settle()
    emitSync(assistant)
    emitSync(assistant)
    await settle()

    await expectView(wrapper, ['第一条提问', '第一条回答', '请只回复四个字：第二条到', '第二条到'])
  }, 20000)

  it('内容有差异时也能按同父唯一候选替换乐观消息', async () => {
    const wrapper = await mountView([U1, A1])
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-real-2', model: 'm' }, '1'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-real-2', finish_reason: 'stop' }, '2'),
      )
    })
    await sendViaUi(wrapper, '请只回复四个字：第二条到')

    // 服务端可能对内容做了归一化（如首尾空白），同父唯一候选仍应替换而不是并列
    emitSync(syncUser('u-real-2', 'a1', ' 请只回复四个字：第二条到 ', '2026-01-01T00:00:11Z'))
    await settle()
    emitSync(msg('a-real-2', 'assistant', 'u-real-2', '第二条到', '2026-01-01T00:00:12Z'))
    await settle()

    expect(wrapper.findAll('[data-testid="message-item"]')).toHaveLength(4)
    expect(wrapper.find('[data-testid="branch-switcher"]').exists()).toBe(false)
  }, 20000)
})

describe('同步 message.updated 与整条替换', () => {
  function emitUpdated(message: ChatMessage) {
    for (const handler of [...syncBus.updatedHandlers]) handler(message)
  }

  /** 生视频完成后服务端把文件挂回消息再发 message.updated 的更新版本 */
  function updatedA1(overrides: Partial<ChatMessage> = {}): ChatMessage {
    return {
      ...msg('a1', 'assistant', 'u1', '回答已补上生成的视频', '2026-01-01T00:00:02Z'),
      attachments: [
        {
          fileId: 'file-video-1',
          fileName: '生成的视频.mp4',
          mimeType: 'video/mp4',
          sizeBytes: 2048,
          textStatus: null,
          pageCount: null,
          charCount: null,
          expiresAt: null,
          expired: false,
        },
      ],
      ...overrides,
    }
  }

  it('正在看会话时整条替换树里的消息：附件后到界面立刻更新', async () => {
    const wrapper = await mountView([U1, A1])

    emitUpdated(updatedA1())
    await settle()

    // 仍是两条消息（替换而非并列），内容换成服务端更新后的版本
    await expectView(wrapper, ['第一条提问', '回答已补上生成的视频'])
    expect(wrapper.text()).not.toContain('第一条回答')
    expect(wrapper.findAll('[data-testid="message-item"]')).toHaveLength(2)
  }, 20000)

  it('其他会话的 message.updated 不打扰当前视图', async () => {
    const wrapper = await mountView([U1, A1])

    emitUpdated(updatedA1({ conversationId: 'c-2' }))
    await settle()

    await expectView(wrapper, ['第一条提问', '第一条回答'])
  }, 20000)

  it('树里没有的消息（其他分支/未加载）不因更新事件入树', async () => {
    const wrapper = await mountView([U1, A1])

    emitUpdated(updatedA1({ id: 'a-elsewhere', parentMessageId: 'u1' }))
    await settle()

    // 更新只作用于已有消息：不新增节点，也不暂存挂载
    await expectView(wrapper, ['第一条提问', '第一条回答'])
    expect(wrapper.findAll('[data-testid="message-item"]')).toHaveLength(2)
  }, 20000)
})
