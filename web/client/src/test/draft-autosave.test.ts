import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import ChatInput from '@/components/chat/ChatInput.vue'
import ConversationView from '@/views/ConversationView.vue'
import { useAuthStore } from '@/stores/auth'
import type { UserProfile } from '@/api/auth'
import type { ChatMessage } from '@/api/conversations'
import type { ChatStreamEvent } from '@/api/chat-stream'
import { ApiError, apiRequest, configureApiClient, resetApiClient } from '@/api/client'
import {
  isDraftWriteBlocked,
  loadDraft,
  markDraftSessionActive,
  saveDraft,
} from '@/lib/chat/draft-store'

/* 草稿自动保存（B7）：防抖写入、进入恢复、开流成功清除、开流失败保留、登出清理 */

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

import { apiGetConversation, apiListMessages } from '@/api/conversations'
import { apiListAgents } from '@/api/agents'
import { openChatStream } from '@/api/chat-stream'

const DRAFT_KEY = 'am.draft.u1.c-1'

const USER: UserProfile = {
  id: 'u1',
  email: 'u1@example.com',
  nickname: '用户一',
  avatarFileId: null,
  role: 'user',
  status: 'active',
  mustChangePassword: false,
  createdAt: '2026-01-01T00:00:00Z',
}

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

const ATTACHMENT = {
  fileId: 'file-1',
  fileName: '截图.png',
  mimeType: 'image/png',
  sizeBytes: 2048,
}

async function makeI18n() {
  return createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
}

/** 建好已登录的 pinia，返回 pinia（挂组件时复用同一个实例） */
function login() {
  const pinia = createPinia()
  setActivePinia(pinia)
  const auth = useAuthStore()
  auth.user = { ...USER }
  auth.status = 'authed'
  return pinia
}

async function mountInput(draftKey: string | null = 'c-1') {
  const pinia = login()
  return mount(ChatInput, {
    props: { generating: false, draftKey },
    global: { plugins: [pinia, await makeI18n()] },
  })
}

beforeEach(() => {
  localStorage.clear()
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  document.body.innerHTML = ''
  vi.clearAllMocks()
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('草稿自动保存（B7）', () => {
  it('输入变化后 300ms 防抖写入；期间继续输入只保留最后一次', async () => {
    const wrapper = await mountInput()

    await wrapper.find('textarea').setValue('第一版')
    await vi.advanceTimersByTimeAsync(100)
    await wrapper.find('textarea').setValue('第二版')
    await vi.advanceTimersByTimeAsync(200)
    // 距最后一次输入只有 200ms：还没写
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull()

    await vi.advanceTimersByTimeAsync(100)
    expect(loadDraft('u1', 'c-1')?.text).toBe('第二版')
  })

  it('清空输入后草稿一并移除（空草稿等于无草稿）', async () => {
    const wrapper = await mountInput()
    await wrapper.find('textarea').setValue('先写一点')
    await vi.advanceTimersByTimeAsync(300)
    expect(loadDraft('u1', 'c-1')?.text).toBe('先写一点')

    await wrapper.find('textarea').setValue('')
    await vi.advanceTimersByTimeAsync(300)
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull()
    wrapper.unmount()
  })

  it('离开会话（卸载）时立即补写，不等防抖', async () => {
    const wrapper = await mountInput()
    await wrapper.find('textarea').setValue('还没落盘')
    // 防抖未到就卸载
    wrapper.unmount()
    expect(loadDraft('u1', 'c-1')?.text).toBe('还没落盘')
  })

  it('关闭页面前（pagehide）立即补写', async () => {
    const wrapper = await mountInput()
    await wrapper.find('textarea').setValue('关页面前')
    // 不等防抖，直接模拟页面隐藏
    window.dispatchEvent(new Event('pagehide'))
    expect(loadDraft('u1', 'c-1')?.text).toBe('关页面前')
    wrapper.unmount()
  })

  it('进入会话时恢复草稿：文字与附件元数据回填，草稿仍保留', async () => {
    saveDraft('u1', 'c-1', { text: '上次没发出去', attachments: [ATTACHMENT] })
    const wrapper = await mountInput()

    const textarea = wrapper.find('textarea')
    expect((textarea.element as HTMLTextAreaElement).value).toBe('上次没发出去')
    // 附件按元数据重建（done 态，可再次发送），不触发上传
    expect(wrapper.text()).toContain('截图.png')
    // 恢复后草稿不删，直到发送成功开流
    expect(loadDraft('u1', 'c-1')?.text).toBe('上次没发出去')
  })

  it('输入框已有内容时不覆盖（不覆盖用户正在输入的内容）', async () => {
    saveDraft('u1', 'c-2', { text: '另一份草稿', attachments: [] })
    const wrapper = await mountInput(null)
    await wrapper.find('textarea').setValue('正在输入的内容')
    // 会话键变化（重新进入另一会话）：已有内容不让位
    await wrapper.setProps({ draftKey: 'c-2' })
    await flushPromises()
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('正在输入的内容')
    // 另一会话的草稿未被消费掉
    expect(loadDraft('u1', 'c-2')?.text).toBe('另一份草稿')
  })

  it('开流成功后草稿清除（经对话视图的发送流程）', async () => {
    const pinia = login()
    vi.mocked(apiGetConversation).mockResolvedValue(CONV)
    vi.mocked(apiListMessages).mockResolvedValue({ list: [], hasMore: false })
    vi.mocked(apiListAgents).mockResolvedValue({ list: [], total: 0, page: 1, pageSize: 100 })
    // 草稿带附件元数据：恢复后附件直接可发送（不重新上传）
    saveDraft('u1', 'c-1', { text: '要发送的草稿', attachments: [ATTACHMENT] })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/c/:id', name: 'conversation', component: ConversationView },
      ],
    })
    await router.push('/c/c-1')
    await router.isReady()
    const wrapper = mount(ConversationView, {
      global: { plugins: [pinia, await makeI18n(), router] },
    })
    await flushPromises()

    // 草稿先恢复到输入框
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('要发送的草稿')

    const startEvent = {
      event: 'message.start',
      data: { message_id: 'a-new', model: 'deepseek-chat' },
    } as ChatStreamEvent
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(startEvent, {
        event: 'message.start',
        data: JSON.stringify(startEvent.data),
        id: '1',
      })
    })

    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()

    // 开流成功：草稿（含附件元数据）删除
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull()
    // 发送体带上草稿里恢复的附件文件 ID
    const options = vi.mocked(openChatStream).mock.calls.at(-1)![0]!
    expect(options.body).toMatchObject({ content: '要发送的草稿', attachment_ids: ['file-1'] })
    wrapper.unmount()
  })

  it('开流失败时草稿不丢，回填后继续保留（同一恢复逻辑）', async () => {
    const pinia = login()
    vi.mocked(apiGetConversation).mockResolvedValue(CONV)
    vi.mocked(apiListMessages).mockResolvedValue({ list: [], hasMore: false })
    vi.mocked(apiListAgents).mockResolvedValue({ list: [], total: 0, page: 1, pageSize: 100 })
    saveDraft('u1', 'c-1', { text: '会失败的草稿', attachments: [ATTACHMENT] })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/c/:id', name: 'conversation', component: ConversationView },
      ],
    })
    await router.push('/c/c-1')
    await router.isReady()
    const wrapper = mount(ConversationView, {
      global: { plugins: [pinia, await makeI18n(), router] },
    })
    await flushPromises()

    vi.mocked(openChatStream).mockImplementationOnce(async () => {
      throw new ApiError('有会话正在生成', 409, 'conflict')
    })
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(300)

    // 开流失败：原文与附件一起回填输入框（与恢复草稿共用 restoreDraft），草稿仍在
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('会失败的草稿')
    expect(wrapper.text()).toContain('截图.png')
    const restored = loadDraft('u1', 'c-1')
    expect(restored?.text).toBe('会失败的草稿')
    expect(restored?.attachments).toEqual([ATTACHMENT])
    wrapper.unmount()
  })

  it('发送后、开流结果未知前离开会话：视图卸载时直接清草稿（不依赖输入框实例）', async () => {
    const pinia = login()
    vi.mocked(apiGetConversation).mockResolvedValue(CONV)
    vi.mocked(apiListMessages).mockResolvedValue({ list: [], hasMore: false })
    vi.mocked(apiListAgents).mockResolvedValue({ list: [], total: 0, page: 1, pageSize: 100 })
    saveDraft('u1', 'c-1', { text: '发出去就删', attachments: [] })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/c/:id', name: 'conversation', component: ConversationView },
      ],
    })
    await router.push('/c/c-1')
    await router.isReady()
    const wrapper = mount(ConversationView, {
      global: { plugins: [pinia, await makeI18n(), router] },
    })
    await flushPromises()

    // 开流挂起：HTTP 往返未返回，开流成功与否未知（用户此刻切走）
    vi.mocked(openChatStream).mockImplementationOnce(() => new Promise(() => {}))

    await wrapper.find('textarea').setValue('发出去就删')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()
    expect(loadDraft('u1', 'c-1')?.text).toBe('发出去就删')

    // 离开会话（视图卸载）：草稿按「用户 + 会话」被视图直接清掉
    wrapper.unmount()
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull()
  })

  it('登出清理：resetToGuest 清掉当前用户的草稿，其他用户不受影响', () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const auth = useAuthStore()
    auth.user = { ...USER }
    saveDraft('u1', 'c-1', { text: '我的草稿', attachments: [] })
    saveDraft('u1', 'c-2', { text: '另一份', attachments: [] })
    saveDraft('u2', 'c-1', { text: '别人的草稿', attachments: [] })

    auth.resetToGuest()

    expect(loadDraft('u1', 'c-1')).toBeNull()
    expect(loadDraft('u1', 'c-2')).toBeNull()
    expect(loadDraft('u2', 'c-1')?.text).toBe('别人的草稿')
    expect(auth.user).toBeNull()
  })

  it('损坏数据被清掉：进入会话输入框为空', async () => {
    localStorage.setItem(DRAFT_KEY, '{{{broken')
    const wrapper = await mountInput()
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('')
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull()
    wrapper.unmount()
  })
})

// ---- 复审遗留问题（第二轮修复）的回归用例 ----

function userMessage(id: string, content: string): ChatMessage {
  return {
    id,
    conversationId: 'c-1',
    parentMessageId: null,
    role: 'user',
    content,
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

function assistantMessage(id: string, parent: string, content: string): ChatMessage {
  return {
    id,
    conversationId: 'c-1',
    parentMessageId: parent,
    role: 'assistant',
    content,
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

/** 复用登录态挂载对话视图（草稿用例都需要 auth.user） */
async function mountConversation(history: ChatMessage[]) {
  const pinia = login()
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
  const wrapper = mount(ConversationView, {
    global: { plugins: [pinia, await makeI18n(), router] },
  })
  await flushPromises()
  return { wrapper, router }
}

describe('开流成功只清待清的草稿（P2 回归）', () => {
  it('重新生成开流成功：输入框里未发送的新草稿不被删', async () => {
    saveDraft('u1', 'c-1', { text: '正在输入的新草稿', attachments: [] })
    const { wrapper } = await mountConversation([
      userMessage('u1', '第一条'),
      assistantMessage('a1', 'u1', '第一条回答'),
    ])
    // 草稿已恢复进输入框
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe(
      '正在输入的新草稿',
    )

    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a1r', model: 'm' }, '1'))
      options.onEvent(...streamEvent('message.done', { message_id: 'a1r', finish_reason: 'stop' }, '2'))
    })
    const regenerate = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '重新生成')
    await regenerate!.trigger('click')
    await flushPromises()

    // 重新生成不是 send() 发起的流：没有「待清除」标记，草稿原样保留
    expect(loadDraft('u1', 'c-1')?.text).toBe('正在输入的新草稿')
    wrapper.unmount()
  })

  it('发送后、开流前输入的下一句：开流成功清旧草稿后立即写回', async () => {
    let emitStart!: () => void
    const started = new Promise<void>((resolve) => (emitStart = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      await started
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      options.onEvent(...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '2'))
    })
    const { wrapper } = await mountConversation([])

    await wrapper.find('textarea').setValue('第一句')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()
    // HTTP 往返未回来，用户已经开始输入下一句
    await wrapper.find('textarea').setValue('正在输入的下一句')
    emitStart()
    await flushPromises()

    // 旧草稿（第一句）被清，输入框此刻的下一句被立即写回，不是空
    expect(loadDraft('u1', 'c-1')?.text).toBe('正在输入的下一句')
    wrapper.unmount()
  })

  it('提交待开流时切到另一会话再离开：只清提交会话的草稿，不误删别的会话（P3）', async () => {
    saveDraft('u1', 'c-1', { text: '第一会话的消息', attachments: [] })
    const { wrapper, router } = await mountConversation([])
    vi.mocked(openChatStream).mockImplementationOnce(() => new Promise(() => {}))
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe(
      '第一会话的消息',
    )

    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()
    // 开流挂起：草稿归属未定，先不被清
    expect(loadDraft('u1', 'c-1')?.text).toBe('第一会话的消息')

    // 切到 c-2：其草稿恢复进输入框
    saveDraft('u1', 'c-2', { text: '另一个会话的草稿', attachments: [] })
    await router.push('/c/c-2')
    await flushPromises()
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe(
      '另一个会话的草稿',
    )

    // 离开页面：待清的只有 c-1；c-2 的草稿经卸载补写保留
    wrapper.unmount()
    expect(localStorage.getItem('am.draft.u1.c-1')).toBeNull()
    expect(loadDraft('u1', 'c-2')?.text).toBe('另一个会话的草稿')
  })
})

describe('登录过期兜底：清草稿不被卸载补写抵消（P2 回归）', () => {
  it('401 兜底清草稿并封锁写入后，pagehide / 卸载的补写不会把输入写回', async () => {
    const wrapper = await mountInput()
    await wrapper.find('textarea').setValue('要被清掉的草稿')
    await vi.advanceTimersByTimeAsync(300)
    expect(loadDraft('u1', 'c-1')?.text).toBe('要被清掉的草稿')

    // 走默认 onUnauthorized 的配置：跳转用注入的 navigate spy
    const navigate = vi.fn()
    const fetchMock = vi.fn(async () =>
      new Response(JSON.stringify({ code: 40102, message: '登录已过期', data: null }), {
        status: 401,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    configureApiClient({ fetchImpl: fetchMock as unknown as typeof fetch, navigate })
    try {
      await expect(apiRequest('/secure')).rejects.toMatchObject({ status: 401 })
      expect(navigate).toHaveBeenCalledTimes(1)
      expect(navigate.mock.calls[0]![0]).toContain('/login')
      expect(localStorage.getItem(DRAFT_KEY)).toBeNull()
      expect(isDraftWriteBlocked()).toBe(true)

      // 卸载补写路径一：关页面前（pagehide）的 flush
      window.dispatchEvent(new Event('pagehide'))
      expect(localStorage.getItem(DRAFT_KEY)).toBeNull()
      // 卸载补写路径二：组件卸载的 flushDraft
      wrapper.unmount()
      expect(localStorage.getItem(DRAFT_KEY)).toBeNull()
    } finally {
      resetApiClient()
      // 封锁是模块级状态：解除，避免污染其他用例
      markDraftSessionActive()
    }
  })
})
