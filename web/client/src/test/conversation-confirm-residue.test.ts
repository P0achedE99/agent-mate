import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { ChatMessage } from '@/api/conversations'
import type { ChatStreamEvent } from '@/api/chat-stream'

/*
 * 流已终结却无人承接结果时的确认态清理，与停止生成请求的时序保护：
 * 1) 流失败收尾且没有落库快照接手时，残留的待确认卡置为已停止（不可再答）；
 * 2) 停止请求成功之前确认卡保持待确认，失败时不置停（服务端仍在等，可再批准）。
 * 接口层全部打桩，不连真实服务。
 */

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

import { apiGetConversation, apiListMessages, apiStopGeneration } from '@/api/conversations'
import { apiListAgents } from '@/api/agents'
import { openChatStream, openMessageJoinStream } from '@/api/chat-stream'
import { ApiError } from '@/api/client'
import { toast } from 'vue-sonner'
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

const CONFIRM_EVENT = streamEvent(
  'confirm.required',
  { call_id: 'call-9', tool_name: 'deploy_bot', arguments: { env: 'prod' } },
  '2',
)

const mountedWrappers: ReturnType<typeof mount>[] = []

async function mountView(
  history: ChatMessage[] = [userMsg(), assistantMsg()],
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

  const wrapper = mount(ConversationView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  mountedWrappers.push(wrapper)
  // Markdown 渲染为异步（冷加载 markdown-it 等）：等目标文本落地再返回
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

/** 挂起流：先派发 start + 待确认事件，等测试放行后再收尾 */
function hangStreamWithConfirm() {
  let release!: () => void
  const done = new Promise<void>((resolve) => (release = resolve))
  vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
    options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
    options.onEvent(...CONFIRM_EVENT)
    await done
    options.onEvent(
      ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'cancelled' }, '3'),
    )
  })
  return { release }
}

afterEach(() => {
  for (const w of mountedWrappers.splice(0)) w.unmount()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

beforeEach(() => {
  document.body.innerHTML = ''
  vi.clearAllMocks()
})

describe('对话视图：流终结后残留的待确认清理', () => {
  it('断线续传耗尽置为失败后：残留的待确认卡置为已停止、按钮消失', async () => {
    let attempts = 0
    vi.mocked(openChatStream).mockImplementation(async (options) => {
      attempts += 1
      if (attempts === 1) {
        options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
        options.onEvent(...CONFIRM_EVENT)
      }
      // 首次开流与两次续传都网络中断（非 ApiError 才走续传路径）
      throw new Error('网络中断')
    })
    const wrapper = await mountView()
    await sendMessage(wrapper, '部署一下')
    await settle()

    // 三次尝试全部失败（1 次开流 + 2 次续传）
    expect(attempts).toBe(3)
    const card = wrapper.find('[data-testid="tool-confirm-card"]')
    expect(card.exists()).toBe(true)
    expect(card.attributes('data-confirm-status')).toBe('stopped')
    expect(wrapper.find('[data-testid="confirm-stopped"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="confirm-reject"]').exists()).toBe(false)
  })

  it('有落库快照接手时确认态随快照消失，不额外渲染已停止卡', async () => {
    // 服务端随 message.created 下发的落库版本没有确认态：流挂起期间经同步通道
    // 到达（流式中的消息先记录到 persistedDuringStream，收尾用它替换草稿），
    // 确认卡不留残迹
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      options.onEvent(...CONFIRM_EVENT)
      // 同步通道走真实 store：handleEvent 接收 snake_case DTO 并经 mapMessage 转换
      const { useSyncStore } = await import('@/stores/sync')
      useSyncStore().handleEvent({
        event: 'message.created',
        data: {
          message: {
            id: 'a-new',
            conversation_id: 'c-1',
            parent_message_id: 'u1',
            role: 'assistant',
            content: '部署完成，已上线',
            reasoning_content: null,
            tool_calls: [
              {
                call_id: 'call-9',
                tool_name: 'deploy_bot',
                arguments: { env: 'prod' },
                success: true,
                result_summary: '部署完成',
              },
            ],
            citations: [],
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
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '3'),
      )
    })
    const wrapper = await mountView()
    await sendMessage(wrapper, '部署一下')
    await settle()

    expect(wrapper.find('[data-testid="tool-confirm-card"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('部署完成，已上线')
  })

  it('旁观流收到 done 但没有 tool.result 清确认时：残留待确认置为已停止', async () => {
    vi.mocked(openMessageJoinStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-gen', model: 'm' }, '1'))
      options.onEvent(...CONFIRM_EVENT)
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-gen', finish_reason: 'stop' }, '3'),
      )
    })
    const wrapper = await mountView(
      [userMsg(), assistantMsg({ id: 'a-gen', status: 'generating', content: '' })],
      '帮我看天气',
    )
    await settle()

    const card = wrapper.find('[data-testid="tool-confirm-card"]')
    expect(card.exists()).toBe(true)
    expect(card.attributes('data-confirm-status')).toBe('stopped')
    expect(wrapper.find('[data-testid="confirm-stopped"]').exists()).toBe(true)
  })

  it('旁观流非 done 放弃（断线后无续传）：只读卡同样落到已停止（P3）', async () => {
    vi.mocked(openMessageJoinStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-gen', model: 'm' }, '1'))
      options.onEvent(...CONFIRM_EVENT)
      // 断线抛错：续传一次（桩已耗尽、静默返回）后放弃，phase 仍是 streaming。
      // 修复前只有 phase === 'done' 才置停，只读卡一直停在「等待确认中」
      throw new Error('网络中断')
    })
    const wrapper = await mountView(
      [userMsg(), assistantMsg({ id: 'a-gen', status: 'generating', content: '' })],
      '帮我看天气',
    )
    await settle()

    const card = wrapper.find('[data-testid="tool-confirm-card"]')
    expect(card.exists()).toBe(true)
    expect(card.attributes('data-confirm-status')).toBe('stopped')
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(false)
  })
})

describe('对话视图：停止生成与确认卡时序', () => {
  it('停止请求成功之前确认卡保持待确认，成功后才置为已停止', async () => {
    let resolveStop!: () => void
    vi.mocked(apiStopGeneration).mockImplementationOnce(
      () =>
        new Promise<void>((resolve) => {
          resolveStop = resolve
        }),
    )
    const { release } = hangStreamWithConfirm()
    const wrapper = await mountView()
    await sendMessage(wrapper, '慢慢来')
    await flushPromises()
    expect(
      wrapper.find('[data-testid="tool-confirm-card"]').attributes('data-confirm-status'),
    ).toBe('pending')

    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await flushPromises()
    // 停止请求还在路上：卡片保持待确认（按钮仍在）
    expect(vi.mocked(apiStopGeneration)).toHaveBeenCalledWith('c-1')
    expect(
      wrapper.find('[data-testid="tool-confirm-card"]').attributes('data-confirm-status'),
    ).toBe('pending')
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(true)

    resolveStop()
    await flushPromises()
    // 服务端受理后才置为已停止，不再可回答
    expect(
      wrapper.find('[data-testid="tool-confirm-card"]').attributes('data-confirm-status'),
    ).toBe('stopped')
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(false)

    release()
    await settle()
  })

  it('停止请求失败：确认卡保持待确认（按钮仍在），提示失败', async () => {
    vi.mocked(apiStopGeneration).mockRejectedValueOnce(
      new ApiError('停止请求失败，请稍后重试', 500, '50000', true),
    )
    const { release } = hangStreamWithConfirm()
    const wrapper = await mountView()
    await sendMessage(wrapper, '慢慢来')
    await flushPromises()

    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await flushPromises()
    // 失败时不置停：服务端仍在等确认，用户还能批准或重试停止
    const card = wrapper.find('[data-testid="tool-confirm-card"]')
    expect(card.attributes('data-confirm-status')).toBe('pending')
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="confirm-reject"]').exists()).toBe(true)
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('停止请求失败，请稍后重试')

    release()
    await settle()
  })

  it('停止请求慢响应（204 晚于收尾）：不覆盖已对账的落库快照（P2）', async () => {
    let resolveStop!: () => void
    vi.mocked(apiStopGeneration).mockImplementationOnce(
      () =>
        new Promise<void>((resolve) => {
          resolveStop = resolve
        }),
    )
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      options.onEvent(...CONFIRM_EVENT)
      await done
      // 停止请求在途时流自行收尾：落库快照经同步通道接手，确认态随快照消失
      const { useSyncStore } = await import('@/stores/sync')
      useSyncStore().handleEvent({
        event: 'message.created',
        data: {
          message: {
            id: 'a-new',
            conversation_id: 'c-1',
            parent_message_id: 'u1',
            role: 'assistant',
            content: '部署完成，已上线',
            reasoning_content: null,
            tool_calls: [
              {
                call_id: 'call-9',
                tool_name: 'deploy_bot',
                arguments: { env: 'prod' },
                success: true,
                result_summary: '部署完成',
              },
            ],
            citations: [],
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
      options.onEvent(...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '3'))
    })
    const wrapper = await mountView()
    await sendMessage(wrapper, '部署一下')
    await flushPromises()
    expect(
      wrapper.find('[data-testid="tool-confirm-card"]').attributes('data-confirm-status'),
    ).toBe('pending')

    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await flushPromises()
    // 204 还在路上时流已收尾：快照接手、确认卡消失
    release()
    await settle()
    expect(wrapper.find('[data-testid="tool-confirm-card"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('部署完成，已上线')

    // 204 晚到：不得把流式草稿（含确认态）重新写回已对账的消息。
    // 修复前无条件 markConfirmsStopped + patch，已消失的确认卡会重新出现
    resolveStop()
    await settle()
    expect(wrapper.find('[data-testid="tool-confirm-card"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('部署完成，已上线')
  })

  it('停止请求慢响应期间新一轮已收到 confirm.required：晚到的置位不误杀新卡（P2）', async () => {
    let resolveStop!: () => void
    vi.mocked(apiStopGeneration).mockImplementationOnce(
      () =>
        new Promise<void>((resolve) => {
          resolveStop = resolve
        }),
    )
    let releaseFirst!: () => void
    const firstDone = new Promise<void>((resolve) => (releaseFirst = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-1', model: 'm' }, '1'))
      options.onEvent(...CONFIRM_EVENT)
      await firstDone
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-1', finish_reason: 'cancelled' }, '3'),
      )
    })
    const CONFIRM_EVENT_2 = streamEvent(
      'confirm.required',
      { call_id: 'call-10', tool_name: 'deploy_bot', arguments: { env: 'prod' } },
      '5',
    )
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-2', model: 'm' }, '4'))
      options.onEvent(...CONFIRM_EVENT_2)
      await new Promise<void>(() => {})
    })
    const wrapper = await mountView()
    await sendMessage(wrapper, '部署一下')
    await flushPromises()

    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await flushPromises()
    // 第一轮流收尾（stopped 卡保留），期间用户再发一句：新一轮拿到自己的待确认卡
    releaseFirst()
    await settle()
    await sendMessage(wrapper, '再问一句')
    await flushPromises()
    const pendingCards = () =>
      wrapper
        .findAll('[data-testid="tool-confirm-card"]')
        .filter((c) => c.attributes('data-confirm-status') === 'pending')
    expect(pendingCards().length).toBe(1)
    expect(pendingCards()[0]!.find('[data-testid="confirm-approve"]').exists()).toBe(true)

    // 204 晚到：不得把新一轮的待确认卡直接置成已停止（按钮从未出现就消失）
    resolveStop()
    await settle()
    expect(pendingCards().length).toBe(1)
    expect(pendingCards()[0]!.find('[data-testid="confirm-approve"]').exists()).toBe(true)
  })

  it('停止请求在途时并发触发（停止按钮 / Esc）：只发一次 POST（P2）', async () => {
    let resolveStop!: () => void
    vi.mocked(apiStopGeneration).mockImplementationOnce(
      () =>
        new Promise<void>((resolve) => {
          resolveStop = resolve
        }),
    )
    const { release } = hangStreamWithConfirm()
    const wrapper = await mountView()
    await sendMessage(wrapper, '慢慢来')
    await flushPromises()

    // 第二击落在在途窗口内：防重标记拦下，不再发第二次请求
    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="stop-button"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(apiStopGeneration)).toHaveBeenCalledTimes(1)

    resolveStop()
    await flushPromises()
    release()
    await settle()
  })
})
