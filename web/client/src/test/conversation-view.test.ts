import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { ChatMessage } from '@/api/conversations'
import type { ChatStreamEvent } from '@/api/chat-stream'

/* 接口层全部打桩：断言页面动作触发了正确的调用与请求体 */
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
vi.mock('@/lib/chat/image', () => ({
  isSupportedImage: () => true,
  prepareSquareAvatar: vi.fn(async () => ({
    file: new File(['x'], 'avatar.jpg', { type: 'image/jpeg' }),
  })),
  prepareImageFile: vi.fn(async (file: File) => ({ file, compressed: false })),
  MAX_IMAGE_BYTES: 4 * 1024 * 1024,
  MAX_AVATAR_BYTES: 2 * 1024 * 1024,
}))
vi.mock('@/api/chat-stream', () => ({ openChatStream: vi.fn(), openMessageJoinStream: vi.fn() }))
vi.mock('@/api/files', () => ({ apiUploadFile: vi.fn() }))
vi.mock('@/api/usage', () => ({ apiGetConversationUsageSummary: vi.fn() }))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
  Toaster: { template: '<div />' },
}))

import {
  apiDeleteMessage,
  apiGetConversation,
  apiListMessages,
  apiRateMessage,
  apiStopGeneration,
} from '@/api/conversations'
import { apiListAgents } from '@/api/agents'
import { openChatStream, openMessageJoinStream } from '@/api/chat-stream'
import { apiGetConversationUsageSummary, type ConversationUsageSummary } from '@/api/usage'
import { ApiError } from '@/api/client'
import { toast } from 'vue-sonner'
import ConversationView from '@/views/ConversationView.vue'

/** 会话费用摘要的默认桩值：对话主链路还没带会话 ID 时 cost 多半是 null */
function usageSummary(overrides: Partial<ConversationUsageSummary> = {}): ConversationUsageSummary {
  return {
    inputTokens: 120,
    outputTokens: 80,
    cost: null,
    billedCalls: 0,
    unbilledCalls: 0,
    ...overrides,
  }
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

/** u1 → a1 的最小历史（同一分支） */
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

/** 挂起流的控制器：测试里手动放行 */
function hangStream() {
  let release!: () => void
  const done = new Promise<void>((resolve) => (release = resolve))
  vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
    options.onEvent(
      ...streamEvent('message.start', { message_id: 'a-new', model: 'deepseek-chat' }, '1'),
    )
    await done
    // 用户点停止后服务端以 message.done(cancelled) 收尾
    options.onEvent(...streamEvent('message.delta', { delta: '生成中' }, '2'))
    options.onEvent(
      ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'cancelled' }, '3'),
    )
  })
  return { release }
}

const mountedWrappers: ReturnType<typeof mount>[] = []

async function mountView(history: ChatMessage[] = [userMsg(), assistantMsg()]) {
  vi.mocked(apiGetConversation).mockResolvedValue(CONV)
  vi.mocked(apiListMessages).mockResolvedValue({ list: history, hasMore: false })
  vi.mocked(apiListAgents).mockResolvedValue({
    list: [],
    total: 0,
    page: 1,
    pageSize: 100,
  })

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
  // 组件会订阅模块级的 sync 通道并可能挂 Teleport 弹层：未正常卸载的实例会在
  // 后续用例里继续响应事件、patch 已被 body.innerHTML 清掉的 DOM（跨用例污染）。
  // 统一入册，afterEach 里防御式卸载兜底（用例内已卸载的跳过）。
  mountedWrappers.push(wrapper)
  // Markdown 渲染为异步（冷加载 markdown-it 等）：等首条历史内容落地
  const deadline = Date.now() + 3000
  while (!wrapper.text().includes('今天晴') && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 25))
  }
  await flushPromises()
  return { wrapper, router }
}

/** 对话框内容经 Teleport 挂到 body */
function bodyButton(text: string): HTMLButtonElement | undefined {
  return [...document.querySelectorAll<HTMLButtonElement>('button')].find(
    (b) => b.textContent?.trim() === text,
  )
}

afterEach(() => {
  // 旧实例的 watch/订阅会继续响应事件，必须随用例结束卸载；
  // 用例内已自行卸载的实例再卸载会抛错，吞掉即可（卸载本身已达成目的）
  for (const w of mountedWrappers.splice(0)) {
    try {
      w.unmount()
    } catch {
      /* 已卸载：忽略 */
    }
  }
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

beforeEach(() => {
  document.body.innerHTML = ''
  vi.clearAllMocks()
})

afterEach(() => {
  vi.restoreAllMocks()
})

/** 等动态 import（markdown-it 等）与后续微任务全部落地 */
async function settle() {
  await flushPromises()
  await new Promise((resolve) => setTimeout(resolve, 0))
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

describe('对话视图：发送与停止', () => {
  it('发送：带正文与 parent_message_id（当前路径末尾），事件归并后渲染正文', async () => {
    scriptStream([
      streamEvent('message.start', { message_id: 'a-new', model: 'deepseek-chat' }, '1'),
      streamEvent('message.delta', { delta: '今天' }, '2'),
      streamEvent('message.delta', { delta: '晴，26 度' }, '3'),
      streamEvent('usage', { input_tokens: 10, output_tokens: 6, cost: '0.001' }, '4'),
      streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '5'),
    ])
    const { wrapper } = await mountView()
    await sendMessage(wrapper, '明天呢？')

    const options = vi.mocked(openChatStream).mock.calls.at(-1)![0]!
    expect(options.body).toEqual({ content: '明天呢？', parent_message_id: 'a1' })
    expect(options.regenerateMessageId).toBeUndefined()

    // 流式产出已渲染
    const text = wrapper.text()
    expect(text).toContain('今天晴，26 度')
    // 用户消息先出现在列表里
    expect(text).toContain('明天呢？')
    // 用量与模型
    expect(text).toContain('deepseek-chat')
  })

  it('空会话发送不带 parent_message_id', async () => {
    scriptStream([
      streamEvent('message.start', { message_id: 'a-first', model: 'm' }, '1'),
      streamEvent('message.done', { message_id: 'a-first', finish_reason: 'stop' }, '2'),
    ])
    const { wrapper } = await mountView([])
    await sendMessage(wrapper, '你好')
    expect(vi.mocked(openChatStream).mock.calls.at(-1)![0]!.body).toEqual({ content: '你好' })
  })

  it('生成中变停止按钮，点击调用 stop；cancelled 结束显示已停止提示', async () => {
    vi.mocked(apiStopGeneration).mockResolvedValue(undefined)
    const { release } = hangStream()
    const { wrapper } = await mountView()
    await sendMessage(wrapper, '慢慢想')
    await flushPromises()

    // 正在生成：显示停止按钮与生成徽标
    expect(wrapper.find('[data-testid="stop-button"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="generating-badge"]').exists()).toBe(true)

    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await flushPromises()
    expect(apiStopGeneration).toHaveBeenCalledWith('c-1')

    release()
    await flushPromises()

    // cancelled → stopped：显示已停止提示，停止按钮消失
    expect(wrapper.text()).toContain('已停止生成')
    expect(wrapper.find('[data-testid="stop-button"]').exists()).toBe(false)
  })

  it('409 会话锁提示后端中文文案，乐观用户消息回滚', async () => {
    const { wrapper } = await mountView()
    // 模拟发送被 409 拒绝（统一错误信封翻译出的 ApiError）
    vi.mocked(openChatStream).mockImplementationOnce(async () => {
      throw new ApiError('上一条回复还在生成中，请稍候或先停止生成', 409, '40903')
    })
    await sendMessage(wrapper, '插队消息')
    await settle()

    expect(toast.error).toHaveBeenCalledWith('上一条回复还在生成中，请稍候或先停止生成')
    // 没有助手回复 → 乐观插入的用户消息被撤掉
    expect(wrapper.text()).not.toContain('插队消息')
    expect(wrapper.find('[data-testid="stop-button"]').exists()).toBe(false)
  })
})

describe('对话视图：重新生成与分支', () => {
  it('重新生成后新消息成为兄弟，出现分支切换器 2/2', async () => {
    scriptStream([
      streamEvent('message.start', { message_id: 'a1r', model: 'deepseek-chat' }, '1'),
      streamEvent('message.delta', { delta: '另一种回答' }, '2'),
      streamEvent('message.done', { message_id: 'a1r', finish_reason: 'stop' }, '3'),
    ])
    const { wrapper } = await mountView()
    // 历史只有一条回答：无分支切换器
    expect(wrapper.find('[data-testid="branch-switcher"]').exists()).toBe(false)

    // 点助手的「重新生成」
    const regenerate = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '重新生成')
    await regenerate!.trigger('click')
    await flushPromises()

    // 重新生成接口：以 a1 为目标，新消息 a1r 与 a1 同父
    const options = vi.mocked(openChatStream).mock.calls.at(-1)![0]!
    expect(options.regenerateMessageId).toBe('a1')

    // 自动切到新分支：a1r 成为当前展示；a1 与 a1r 同级 → 切换器 2/2
    expect(wrapper.find('[data-testid="branch-switcher"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('2/2')
    expect(wrapper.text()).toContain('另一种回答')
  })

  it('生成中禁止切换分支与重新生成', async () => {
    vi.mocked(apiStopGeneration).mockResolvedValue(undefined)
    const { release } = hangStream()
    const { wrapper } = await mountView()
    await sendMessage(wrapper, '生成中')
    await flushPromises()

    // 重新生成按钮禁用
    const regenerate = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '重新生成')
    expect(regenerate!.attributes('disabled')).toBeDefined()
    // 分支切换按钮（若渲染）禁用——这里流式中的新消息暂无兄弟，仅断言按钮状态
    expect(wrapper.find('[data-testid="generating-badge"]').exists()).toBe(true)

    release()
    await flushPromises()
  })
})

describe('对话视图：编辑后重发（E5）', () => {
  it('保存后请求体带 edit_of，不带 parent_message_id', async () => {
    scriptStream([
      streamEvent('message.start', { message_id: 'a-e', model: 'm' }, '1'),
      streamEvent('message.done', { message_id: 'a-e', finish_reason: 'stop' }, '2'),
    ])
    const { wrapper } = await mountView()

    const editButton = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '编辑后重发')
    expect(editButton).toBeTruthy()
    await editButton!.trigger('click')
    await flushPromises()

    // 编辑态出现编辑框（预填原文）；注意避开输入栏的 textarea
    const textarea = wrapper.find('[data-testid="message-item"] textarea')
    expect((textarea.element as HTMLTextAreaElement).value).toBe('帮我看天气')
    await textarea.setValue('改后的消息')
    const save = wrapper.findAll('button').find((b) => b.text().trim() === '保存并重发')
    await save!.trigger('click')
    await settle()

    const options = vi.mocked(openChatStream).mock.calls.at(-1)![0]!
    expect(options.body).toEqual({ content: '改后的消息', edit_of: 'u1' })
    expect(options.body?.parent_message_id).toBeUndefined()
  })
})

describe('对话视图：删除消息（E1）与反馈（E6）', () => {
  it('删除要确认，确认文案说明会连后代一起删；确认后调接口', async () => {
    vi.mocked(apiDeleteMessage).mockResolvedValue(undefined)
    const { wrapper } = await mountView()

    const deleteButton = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '删除消息')
    await deleteButton!.trigger('click')
    await flushPromises()

    // 确认对话框经 Teleport 挂到 body
    expect(document.body.textContent).toContain('删除这条消息？')
    expect(document.body.textContent).toContain('这条消息及其之后的对话都会被删除')
    const confirm = bodyButton('删除')
    await confirm!.click()
    await settle()

    expect(apiDeleteMessage).toHaveBeenCalledWith('u1')
    // u1 连同后代 a1 都从视图消失
    expect(wrapper.text()).not.toContain('帮我看天气')
    expect(wrapper.text()).not.toContain('今天晴')
  })

  it('点赞调用反馈接口', async () => {
    vi.mocked(apiRateMessage).mockResolvedValue(undefined)
    const { wrapper } = await mountView()
    const like = wrapper.findAll('button').find((b) => b.attributes('aria-label') === '点赞')
    await like!.trigger('click')
    await flushPromises()
    expect(apiRateMessage).toHaveBeenCalledWith('a1', 'like')
  })
})

describe('ChatInput：上传中回车与附件上限（P1-7）', () => {
  it('上传中按回车：不发送、输入保留，上传完成后可正常发送', async () => {
    const { wrapper } = await mountView()
    const { apiUploadFile } = await import('@/api/files')
    let resolveUpload: (value: {
      id: string
      fileName: string
      mimeType: string
      sizeBytes: number
      purpose: 'image'
      createdAt: string
    }) => void = () => {}
    vi.mocked(apiUploadFile).mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveUpload = resolve as unknown as typeof resolveUpload
        }),
    )
    const fileInput = wrapper.find('input[type="file"]')
    const el = fileInput.element as HTMLInputElement
    Object.defineProperty(el, 'files', {
      value: [new File(['x'], 'a.png', { type: 'image/png' })],
      configurable: true,
    })
    await fileInput.trigger('change')
    await flushPromises()

    await wrapper.find('textarea').setValue('带图消息')
    await wrapper.find('textarea').trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(wrapper.emitted('send') ?? []).toHaveLength(0)
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('带图消息')

    resolveUpload({
      id: 'f-1',
      fileName: 'a.png',
      mimeType: 'image/png',
      sizeBytes: 10,
      purpose: 'image',
      createdAt: '2026-01-01T00:00:00Z',
    })
    await flushPromises()
    await wrapper.find('textarea').trigger('keydown', { key: 'Enter' })
    await flushPromises()
    // 视图层断言：发送动作已触发开流
    expect(vi.mocked(openChatStream).mock.calls.at(-1)?.[0]?.body).toMatchObject({
      content: '带图消息',
      attachment_ids: ['f-1'],
    })
  })

  it('附件上限 9 个：第 10 个被忽略', async () => {
    const { wrapper } = await mountView()
    const { apiUploadFile } = await import('@/api/files')
    vi.mocked(apiUploadFile).mockResolvedValue({
      id: 'f-x',
      fileName: 'a.png',
      mimeType: 'image/png',
      sizeBytes: 10,
      purpose: 'image',
      createdAt: '2026-01-01T00:00:00Z',
      expiresAt: null,
      expired: false,
    })
    const fileInput = wrapper.find('input[type="file"]')
    const el = fileInput.element as HTMLInputElement
    for (let i = 0; i < 10; i++) {
      Object.defineProperty(el, 'files', {
        value: [new File(['x'], `f${i}.png`, { type: 'image/png' })],
        configurable: true,
      })
      await fileInput.trigger('change')
    }
    await flushPromises()
    const chips = wrapper.findAll('[data-status="done"]')
    expect(chips.length).toBe(9)
    expect(wrapper.text()).toContain('f8.png')
    expect(wrapper.text()).not.toContain('f9.png')
  })
})

describe('P1-5 流式中切换会话', () => {
  it('切换会话：视图切到新会话且不含旧会话内容，流式状态清空', async () => {
    const { wrapper, router } = await mountView()
    // 让 A 的流挂起：openChatStream 已被 mock，这里改成挂起的实现
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(
        { event: 'message.start', data: { message_id: 'a-hang', model: 'm' } } as never,
        { event: 'message.start', data: '{"message_id":"a-hang","model":"m"}' },
      )
      await new Promise(() => {})
    })
    // 先发起一次发送（会触发挂起的流）
    const textarea = wrapper.find('textarea')
    await textarea.setValue('A 的消息')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="generating-badge"]').exists()).toBe(true)

    await router.push('/c/B')
    await flushPromises()

    // AppLayout 对会话路由加了 :key：重挂载后是新会话的视图
    expect(wrapper.text()).not.toContain('A 的消息')
    expect(wrapper.find('[data-testid="stop-button"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="generating-badge"]').exists()).toBe(false)
  })
})

// ---------- E7：接入进行中的回答 ----------

describe('E7 接入进行中的回答', () => {
  it('同步事件先于接入流到达：不产生重复消息或多余分支', async () => {
    // 邀请制用例之后的测试：显式建立并激活本用例的 pinia，避免全局活动实例歧义
    const pinia = createPinia()
    setActivePinia(pinia)
    // 用持久 mock：重复派发/重复连接都幂等地返回同一脚本
    vi.mocked(openMessageJoinStream).mockImplementation(async (options) => {
      expect(options.messageId).toBe('a-gen')
      options.onEvent(...streamEvent('message.start', { message_id: 'a-gen', model: 'm' }, '1'))
      options.onEvent(...streamEvent('message.delta', { delta: '接入的回答' }, '2'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-gen', finish_reason: 'stop' }, '3'),
      )
    })
    const { wrapper } = await mountView([userMsg()])
    const syncStore = (await import('@/stores/sync')).useSyncStore()
    // 服务端下发的是 snake_case DTO，经 mapMessage 转换
    syncStore.handleEvent({
      event: 'message.created',
      data: {
        message: {
          id: 'a-gen',
          conversation_id: 'c-1',
          parent_message_id: 'u1',
          role: 'assistant',
          content: '',
          reasoning_content: null,
          tool_calls: [],
          citations: [],
          attachments: [],
          status: 'generating',
          usage: null,
          model: 'm',
          error_message: null,
          rating: 'none',
          created_at: '2026-01-01T00:00:05Z',
        },
      },
    } as never)
    await settle()

    const items = wrapper.findAll('[data-testid="message-item"]')
    expect(items).toHaveLength(2)
    expect(wrapper.find('[data-testid="branch-switcher"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('接入的回答')
  })

  it('进入有 generating 消息的会话：打开接入流并实时渲染思考/工具/正文，结束后对账', async () => {
    let emitDone: (() => void) | null = null
    vi.mocked(openMessageJoinStream).mockImplementationOnce(async (options) => {
      expect(options.conversationId).toBe('c-1')
      expect(options.messageId).toBe('a-gen')
      options.onEvent(
        ...streamEvent('message.start', { message_id: 'a-gen', model: 'deepseek-chat' }, '1'),
      )
      options.onEvent(...streamEvent('thinking.delta', { delta: '先想一下' }, '2'))
      options.onEvent(
        ...streamEvent(
          'tool.call',
          { call_id: 'c1', tool_name: 'get_weather', arguments: { city: '北京' } },
          '3',
        ),
      )
      options.onEvent(
        ...streamEvent('tool.result', { call_id: 'c1', success: true, summary: '晴' }, '4'),
      )
      options.onEvent(...streamEvent('message.delta', { delta: '北京今天晴' }, '5'))
      // 不发 done：先断言流式中的实时渲染
      await new Promise<void>((resolve) => {
        emitDone = () => {
          options.onEvent(
            ...streamEvent('message.done', { message_id: 'a-gen', finish_reason: 'stop' }, '6'),
          )
          resolve()
        }
      })
    })
    const { wrapper } = await mountView([
      userMsg(),
      assistantMsg({ id: 'a-gen', status: 'generating', content: '' }),
    ])
    await settle()

    // 流式中：思考默认收起（折叠头即状态行，可展开实时查看）、工具过程条、
    // 正文、停止按钮
    expect(wrapper.find('[data-testid="thinking-block"]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('先想一下')
    await wrapper.find('[data-testid="thinking-toggle"]').trigger('click')
    expect(wrapper.text()).toContain('先想一下')
    expect(wrapper.text()).toContain('天气')
    expect(wrapper.text()).toContain('晴')
    expect(wrapper.text()).toContain('北京今天晴')
    expect(wrapper.find('[data-testid="stop-button"]').exists()).toBe(true)
    const regenerate = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '重新生成')
    expect(regenerate?.attributes('disabled')).toBeDefined()

    emitDone!()
    await settle()
    // 对账：接入结束，停止按钮消失
    expect(wrapper.find('[data-testid="stop-button"]').exists()).toBe(false)
    expect(openMessageJoinStream).toHaveBeenCalledTimes(1)
  })

  it('旁观状态下点击停止：调用停止接口', async () => {
    vi.mocked(apiStopGeneration).mockResolvedValue(undefined)
    let emitDone: (() => void) | null = null
    vi.mocked(openMessageJoinStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-gen', model: 'm' }, '1'))
      await new Promise<void>((resolve) => {
        emitDone = () => {
          options.onEvent(
            ...streamEvent(
              'message.done',
              { message_id: 'a-gen', finish_reason: 'cancelled' },
              '2',
            ),
          )
          resolve()
        }
      })
    })
    const { wrapper } = await mountView([
      userMsg(),
      assistantMsg({ id: 'a-gen', status: 'generating', content: '' }),
    ])
    await settle()

    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await flushPromises()
    expect(apiStopGeneration).toHaveBeenCalledWith('c-1')

    emitDone!()
    await settle()
    expect(wrapper.find('[data-testid="stop-button"]').exists()).toBe(false)
  })

  it('404：静默忽略，不影响视图', async () => {
    const { ApiError } = await import('@/api/client')
    vi.mocked(openMessageJoinStream).mockRejectedValueOnce(new ApiError('消息不存在', 404, '40400'))
    const { wrapper } = await mountView([
      userMsg(),
      assistantMsg({ id: 'a-gen', status: 'generating', content: '' }),
    ])
    await settle()
    expect(openMessageJoinStream).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('帮我看天气')
  })

  it('切换会话：接入流被关闭（signal 中止）', async () => {
    vi.mocked(openMessageJoinStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-gen', model: 'm' }, '1'))
      await new Promise(() => {})
    })
    const { wrapper, router } = await mountView([
      userMsg(),
      assistantMsg({ id: 'a-gen', status: 'generating', content: '' }),
    ])
    const options = vi.mocked(openMessageJoinStream).mock.calls[0]![0] as { signal?: AbortSignal }
    expect(options.signal?.aborted).toBe(false)

    await router.push('/c/c-2')
    await flushPromises()
    expect(options.signal?.aborted).toBe(true)
    expect(wrapper.find('[data-testid="stop-button"]').exists()).toBe(false)
  })
})

// ---------- 知识库引用：流式去重与收尾对账 ----------

/** knowledge.hit 的分块形状（snake_case，与后端契约一致） */
function kbChunk(chunkId: string): Record<string, unknown> {
  return {
    title: '产品手册',
    url: null,
    snippet: '片段内容',
    page_number: 2,
    document_id: 'doc-1',
    chunk_id: chunkId,
    knowledge_base_id: 'kb-1',
  }
}

describe('知识库引用：流式去重与收尾对账', () => {
  it('流式期间落库版本到达不覆盖草稿；流结束用落库引用替换草稿', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      options.onEvent(...streamEvent('knowledge.hit', { chunks: [kbChunk('c1')] }, '2'))
      await done
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '3'),
      )
    })
    const { wrapper } = await mountView([userMsg()])
    const textarea = wrapper.find('textarea')
    await textarea.setValue('查资料')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()

    // 流式中的草稿引用：只有一张卡
    expect(wrapper.findAll('[data-testid="citation-card"]')).toHaveLength(1)

    // 落库版本（同步通道）在流结束前到达：联网引用在前、知识库在后
    const syncStore = (await import('@/stores/sync')).useSyncStore()
    syncStore.handleEvent({
      event: 'message.created',
      data: {
        message: {
          id: 'a-new',
          conversation_id: 'c-1',
          parent_message_id: 'u1',
          role: 'assistant',
          content: '回答正文 [1] [2]',
          reasoning_content: null,
          tool_calls: [],
          citations: [
            {
              title: '联网快照',
              url: 'https://example.com/a',
              snippet: '联网摘录',
              page_number: null,
              document_id: null,
              chunk_id: null,
              knowledge_base_id: null,
            },
            kbChunk('c1'),
          ],
          attachments: [],
          status: 'completed',
          usage: null,
          model: 'm',
          error_message: null,
          rating: 'none',
          created_at: '2026-01-01T00:00:05Z',
        },
      },
    } as never)
    await settle()

    // 流式仍以本地草稿为准：不出现落库的联网引用
    const midCards = wrapper.findAll('[data-testid="citation-card"]')
    expect(midCards).toHaveLength(1)
    expect(midCards[0]!.text()).not.toContain('联网快照')

    release()
    await settle()

    // 收尾以落库引用为准：联网在前、知识库在后，序号与正文 [1] [2] 一致
    const cards = wrapper.findAll('[data-testid="citation-card"]')
    expect(cards).toHaveLength(2)
    expect(cards[0]!.text()).toContain('联网快照')
    expect(cards[1]!.text()).toContain('产品手册')
  })
})

describe('P1-3 开流失败回填草稿：文字与附件一起恢复', () => {
  it('开流失败：原文与附件缩略图回到输入框，不重新上传即可再次发送', async () => {
    const { apiUploadFile } = await import('@/api/files')
    vi.mocked(apiUploadFile).mockResolvedValue({
      id: 'f-1',
      fileName: '截图.png',
      mimeType: 'image/png',
      sizeBytes: 10,
      purpose: 'image',
      createdAt: '2026-01-01T00:00:00Z',
      expiresAt: null,
      expired: false,
    })
    vi.mocked(openChatStream).mockRejectedValueOnce(new ApiError('开流被拒', 409, '40903'))
    const { wrapper } = await mountView()

    // 先传一张图
    const fileInput = wrapper.find('input[type="file"]')
    Object.defineProperty(fileInput.element as HTMLInputElement, 'files', {
      value: [new File(['x'], '截图.png', { type: 'image/png' })],
      configurable: true,
    })
    await fileInput.trigger('change')
    await flushPromises()

    await wrapper.find('textarea').setValue('带图消息')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await settle()

    // 文字与附件都回到输入框（附件不再被 void 掉）
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('带图消息')
    expect(wrapper.find('[data-status="done"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('截图.png')

    // 不重新上传即可再次发送，并带上原文件 ID
    scriptStream([
      streamEvent('message.start', { message_id: 'a-retry', model: 'm' }, '1'),
      streamEvent('message.done', { message_id: 'a-retry', finish_reason: 'stop' }, '2'),
    ])
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await settle()

    expect(vi.mocked(apiUploadFile)).toHaveBeenCalledTimes(1)
    const options = vi.mocked(openChatStream).mock.calls.at(-1)![0]!
    expect(options.body).toMatchObject({ content: '带图消息', attachment_ids: ['f-1'] })
  })
})

describe('P2-6 重新生成 / 编辑重发失败不回填输入框', () => {
  it('重新生成失败：输入框保持空，不把上一条已发送的消息盖进输入框', async () => {
    vi.mocked(openChatStream).mockRejectedValueOnce(new ApiError('有会话正在生成', 409, 'conflict'))
    const { wrapper } = await mountView()

    const regenerate = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '重新生成')
    await regenerate!.trigger('click')
    await settle()

    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('')
    // 失败提示走了 toast（mock，不渲染 DOM）
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('有会话正在生成')
  })

  it('编辑后重发失败：输入栏保持空（编辑框内容不算回填对象）', async () => {
    vi.mocked(openChatStream).mockRejectedValueOnce(new ApiError('有会话正在生成', 409, 'conflict'))
    const { wrapper } = await mountView()

    const editButton = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '编辑后重发')
    await editButton!.trigger('click')
    await flushPromises()
    const textarea = wrapper.find('[data-testid="message-item"] textarea')
    await textarea.setValue('改后的消息')
    const save = wrapper.findAll('button').find((b) => b.text().trim() === '保存并重发')
    await save!.trigger('click')
    await settle()

    // 输入栏（最后一个 textarea）保持空：回车不会把「帮我看天气」再发一遍
    const inputArea = wrapper.find('div.border-t textarea')
    expect((inputArea.element as HTMLTextAreaElement).value).toBe('')
  })
})

// ---------------------------------------------------------------------------
// 会话费用行（usage-billing）：打开拉一次；生成结束 65 秒后再拉；失败静默
// ---------------------------------------------------------------------------

describe('对话视图：会话费用行', () => {
  // 本文件没有把 wrapper 收进 mountedWrappers 的兜底：用例中途断言失败会跳过
  // 尾部的 unmount，泄漏的实例带着窗口 focus 监听与 65 秒延迟刷新定时器存活，
  // 之后 document.body.innerHTML 被清空再触发 patch 就会崩（污染后续用例）。
  // 因此这里一律 try/finally 卸载。
  it('打开会话拉一次摘要；有金额显示 ¥（去尾零），null 显示 -', async () => {
    vi.mocked(apiGetConversationUsageSummary).mockResolvedValue(
      usageSummary({ cost: '12.5000', billedCalls: 3, unbilledCalls: 0 }),
    )
    const first = await mountView()
    try {
      await settle()

      expect(apiGetConversationUsageSummary).toHaveBeenCalledWith('c-1')
      const line = first.wrapper.find('[data-testid="usage-cost-line"]')
      expect(line.exists()).toBe(true)
      expect(line.text()).toContain('费用 ¥12.5')
      expect(first.wrapper.find('[data-testid="usage-pending-hint"]').exists()).toBe(false)
    } finally {
      first.wrapper.unmount()
    }

    // 对话主链路还没带会话 ID：cost 为 null 时显示「-」，不按 0 展示也不报错
    vi.mocked(apiGetConversationUsageSummary).mockClear()
    vi.mocked(apiGetConversationUsageSummary).mockResolvedValue(usageSummary({ cost: null }))
    const second = await mountView()
    try {
      await settle()
      expect(second.wrapper.find('[data-testid="usage-cost-line"]').text()).toContain('费用 -')
    } finally {
      second.wrapper.unmount()
    }
  })

  it('unbilled_calls > 0 时有待对账提示（悬浮说明带次数）', async () => {
    vi.mocked(apiGetConversationUsageSummary).mockResolvedValue(
      usageSummary({ cost: '0.0450', billedCalls: 2, unbilledCalls: 3 }),
    )
    const { wrapper } = await mountView()
    try {
      await settle()

      const hint = wrapper.find('[data-testid="usage-pending-hint"]')
      expect(hint.exists()).toBe(true)
      expect(hint.attributes('title')).toContain('还有 3 次调用的费用待对账')
    } finally {
      wrapper.unmount()
    }
  })

  it('摘要拉取失败静默：费用行不渲染，会话照常可用', async () => {
    vi.mocked(apiGetConversationUsageSummary).mockRejectedValue(new ApiError('服务繁忙', 500))
    const { wrapper } = await mountView()
    try {
      await settle()

      expect(wrapper.find('[data-testid="usage-cost-line"]').exists()).toBe(false)
      expect(wrapper.text()).toContain('今天晴')
    } finally {
      wrapper.unmount()
    }
  })

  it('每轮生成结束后延迟 65 秒再拉一次（对账每 60 秒一轮）', async () => {
    vi.mocked(apiGetConversationUsageSummary).mockResolvedValue(usageSummary({ cost: '3' }))
    const { wrapper } = await mountView()
    try {
      await settle()
      const initialCalls = vi.mocked(apiGetConversationUsageSummary).mock.calls.length

      // 在发送前就 fake setTimeout：延迟刷新的定时器必须是 fake 的才能推进。
      // 未推进的 fake 定时器在 useRealTimers 时直接丢弃，不会泄漏进真实时间轴
      vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
      try {
        // 发一轮完整生成（start → done）：结束后立即不拉（等对账窗口）
        scriptStream([
          streamEvent('message.start', { message_id: 'a-cost', model: 'm' }, '1'),
          streamEvent('message.done', { message_id: 'a-cost', finish_reason: 'stop' }, '2'),
        ])
        await wrapper.find('textarea').setValue('再问一句')
        await wrapper.find('[data-testid="send-button"]').trigger('click')
        await flushPromises()
        const afterSend = vi.mocked(apiGetConversationUsageSummary).mock.calls.length
        expect(afterSend).toBe(initialCalls)

        await vi.advanceTimersByTimeAsync(64_000)
        expect(vi.mocked(apiGetConversationUsageSummary).mock.calls.length).toBe(afterSend)
        await vi.advanceTimersByTimeAsync(2_000)
        expect(vi.mocked(apiGetConversationUsageSummary).mock.calls.length).toBe(afterSend + 1)
      } finally {
        vi.useRealTimers()
      }
    } finally {
      wrapper.unmount()
    }
  })
})
