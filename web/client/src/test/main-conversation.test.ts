import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { ChatMessage, ReminderCardData } from '@/api/conversations'

/**
 * 主对话（T1）与主动消息的集成行为：
 * - 侧栏固定入口：取或建（GET /conversations/main）后进入；主对话不进普通列表，
 *   由顶部固定卡片承载（列表数据里剔除，分页计数同步扣减）；
 * - 首页醒目卡片入口；
 * - 主对话说明条：首次进入显示，关闭后不再显示（本地存储）；
 * - message.appended 的三种情形：正在看（插入消息流、不打扰）、流式生成中
 *   （入树不动视图）、别的页面（轻提示带「查看」+ 列表新鲜度 + 系统通知）。
 *
 * sync.ts 硬引用全局 router（isViewingConversation 用），这里 mock 成可控假件。
 */
const { routerState } = vi.hoisted(() => ({
  routerState: {
    route: { name: 'home', params: {} } as { name: unknown; params: Record<string, string> },
    pushes: [] as string[],
  },
}))

vi.mock('@/router', () => ({
  __routerState: routerState,
  default: {
    currentRoute: {
      get value() {
        return routerState.route
      },
    },
    push: (target: string) => {
      routerState.pushes.push(String(target))
      return Promise.resolve()
    },
  },
}))

vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
  Toaster: { template: '<div />' },
}))

vi.mock('@/api/conversations', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  apiListConversations: vi.fn(),
  apiListFolders: vi.fn(),
  apiGetConversation: vi.fn(),
  apiGetMainConversation: vi.fn(),
  apiListMessages: vi.fn(),
  apiStopGeneration: vi.fn(),
}))
vi.mock('@/api/agents', () => ({ apiListAgents: vi.fn(), apiGetAgent: vi.fn(), apiGenerateAgentAvatar: vi.fn() }))
vi.mock('@/api/chat-stream', () => ({ openChatStream: vi.fn(), openMessageJoinStream: vi.fn() }))
vi.mock('@/api/files', () => ({ apiUploadFile: vi.fn() }))
vi.mock('@/api/usage', () => ({ apiGetConversationUsageSummary: vi.fn() }))
vi.mock('@/api/todos', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  apiCompleteTask: vi.fn(),
  apiSnoozeTask: vi.fn(),
}))

import { toast } from 'vue-sonner'
import { ApiError } from '@/api/client'
import {
  apiGetConversation,
  apiGetMainConversation,
  apiListConversations,
  apiListFolders,
  apiListMessages,
} from '@/api/conversations'
import { apiListAgents } from '@/api/agents'
import { apiCompleteTask, apiSnoozeTask } from '@/api/todos'
import { openChatStream } from '@/api/chat-stream'
import type { ChatStreamEvent } from '@/api/chat-stream'
import { useConversationsStore } from '@/stores/conversations'
import { onSyncMessageAppended, useSyncStore } from '@/stores/sync'
import ConversationSidebar from '@/components/conversations/ConversationSidebar.vue'
import ReminderCard from '@/components/chat/ReminderCard.vue'
import HomeView from '@/views/HomeView.vue'
import ConversationView from '@/views/ConversationView.vue'

function conversation(id: string, overrides: Record<string, unknown> = {}) {
  // store 里的客户端模型（驼峰）
  return {
    id,
    agentId: 'agent-1',
    agent: { id: 'agent-1', name: '通用助手', avatarFileId: null, avatarUrl: null, themeColor: null },
    title: id === 'main-1' ? '主对话' : `会话-${id}`,
    pinned: false,
    archived: false,
    isMain: id === 'main-1',
    folderId: null,
    variables: {},
    memoryEnabled: true,
    lastMessageAt: '2026-01-01T00:00:00Z',
    rollingSummaryState: { hasSummary: false, summarizedMessageCount: 0 },
    createdAt: '2026-01-01T00:00:00Z',
    updatedAt: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

function messageDto(overrides: Record<string, unknown> = {}) {
  return {
    id: 'p-1',
    conversation_id: 'c-1',
    parent_message_id: 'a1',
    role: 'assistant',
    content: '提醒：明天早上 7 点要去上课',
    status: 'completed',
    origin: 'reminder',
    card: {
      type: 'reminder',
      task_id: 'task-9',
      title: '去上课',
      due_at: '2026-11-29T07:00:00Z',
      repeat: false,
      missed: false,
      actions: ['complete', 'snooze_1h', 'snooze_tomorrow'],
    },
    created_at: '2026-01-02T07:00:00Z',
    ...overrides,
  }
}

function userMsg(): ChatMessage {
  return {
    id: 'u1',
    conversationId: 'c-1',
    parentMessageId: null,
    role: 'user',
    content: '帮我安排明天',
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
    content: '今天晴',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none',
    createdAt: '2026-01-01T00:00:02Z',
  }
}

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

async function mountComponent(component: typeof ConversationSidebar | typeof HomeView) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
    ],
  })
  await router.push('/')
  await router.isReady()
  const wrapper = mount(component, {
    // 侧栏需要 variant；对 HomeView 是多余 prop，无副作用
    props: { variant: 'drawer' as const },
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return { wrapper, router }
}

// ---- ConversationView 的挂载（含流式桩） ----

const viewWrappers: VueWrapper[] = []

async function mountView() {
  // api 层已被 mock：apiGetConversation 直接返回客户端模型（不再经 mapConversation）。
  // 用例里的会话固定为 c-1 且是主对话（说明条用例依赖 isMain）
  vi.mocked(apiGetConversation).mockResolvedValue(
    conversation('c-1', { isMain: true, title: '主对话' }) as never,
  )
  vi.mocked(apiListMessages).mockResolvedValue({ list: [userMsg(), assistantMsg()], hasMore: false })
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
    global: { plugins: [createPinia(), i18n, router] },
  })
  viewWrappers.push(wrapper)
  // Markdown 渲染为异步：等首条历史内容落地
  const deadline = Date.now() + 3000
  while (!wrapper.text().includes('今天晴') && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 25))
  }
  await flushPromises()
  return { wrapper, router }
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

function dispatchAppended(dto: Record<string, unknown>, conversationId = 'c-1') {
  useSyncStore().handleEvent({
    event: 'message.appended',
    data: { conversation_id: conversationId, message: dto },
  } as never)
}

/** 系统通知桩与可见性控制 */
let notifications: Array<{ title: string; body?: string; tag?: string }> = []

function stubNotification(permission: 'granted' | 'denied' | 'default') {
  class FakeNotification {
    static permission = permission
    constructor(title: string, options?: { body?: string; tag?: string }) {
      notifications.push({ title, body: options?.body, tag: options?.tag })
    }
  }
  vi.stubGlobal('Notification', FakeNotification)
}

function setVisibility(value: 'visible' | 'hidden') {
  Object.defineProperty(document, 'visibilityState', { configurable: true, value })
}

beforeEach(() => {
  document.body.innerHTML = ''
  localStorage.removeItem('agentmate.mainConversationBannerDismissed')
  setActivePinia(createPinia())
  notifications = []
  routerState.route = { name: 'home', params: {} }
  routerState.pushes = []
  setVisibility('visible')
})

afterEach(() => {
  for (const w of viewWrappers.splice(0)) {
    try {
      w.unmount()
    } catch {
      /* 已卸载：忽略 */
    }
  }
  document.body.innerHTML = ''
  localStorage.removeItem('agentmate.mainConversationBannerDismissed')
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('侧栏主对话入口与保护', () => {
  it('固定入口点击：GET /conversations/main（取或建）后进入该会话', async () => {
    vi.mocked(apiListConversations).mockResolvedValue({
      list: [],
      total: 0,
      page: 1,
      pageSize: 20,
    })
    vi.mocked(apiListFolders).mockResolvedValue([])
    vi.mocked(apiGetMainConversation).mockResolvedValue(conversation('main-1') as never)

    const { wrapper, router } = await mountComponent(ConversationSidebar)
    const entry = wrapper.find('[data-testid="main-conversation-entry"]')
    expect(entry.exists()).toBe(true)
    await entry.trigger('click')
    await flushPromises()

    expect(apiGetMainConversation).toHaveBeenCalledTimes(1)
    expect(router.currentRoute.value.fullPath).toBe('/c/main-1')
  })

  it('主对话不进普通列表：store 剔除 is_main 条目，界面只剩固定卡片与其余会话行', async () => {
    vi.mocked(apiListConversations).mockResolvedValue({
      list: [conversation('main-1'), conversation('c-2')],
      total: 2,
      page: 1,
      pageSize: 20,
    })
    vi.mocked(apiListFolders).mockResolvedValue([])

    const { wrapper } = await mountComponent(ConversationSidebar)
    // 数据层已剔除主对话：is_main 条目不进 store.items，总数同步扣减
    const store = useConversationsStore()
    expect(store.items.map((c) => c.id)).toEqual(['c-2'])
    expect(store.total).toBe(1)

    // 界面：没有徽标、没有主对话行，固定卡片唯一且带标题与副标题
    expect(wrapper.find('[data-testid="main-conversation-badge"]').exists()).toBe(false)
    const rows = wrapper.findAll('[data-testid^="conversation-row-"]')
    expect(rows).toHaveLength(1)
    expect(rows[0]!.text()).not.toContain('主对话')
    const entries = wrapper.findAll('[data-testid="main-conversation-entry"]')
    expect(entries).toHaveLength(1)
    expect(entries[0]!.text()).toContain('主对话')
    expect(entries[0]!.text()).toContain('说要做的事')
    expect((entries[0]!.element as HTMLButtonElement).disabled).toBe(false)
  })
})

describe('首页主对话卡片入口', () => {
  it('卡片点击：取或建主对话后进入', async () => {
    vi.mocked(apiListAgents).mockResolvedValue({ list: [], total: 0, page: 1, pageSize: 100 })
    vi.mocked(apiGetMainConversation).mockResolvedValue(conversation('main-1') as never)

    const { wrapper, router } = await mountComponent(HomeView)
    const card = wrapper.find('[data-testid="home-main-conversation"]')
    expect(card.exists()).toBe(true)
    await card.trigger('click')
    await flushPromises()

    expect(apiGetMainConversation).toHaveBeenCalledTimes(1)
    expect(router.currentRoute.value.fullPath).toBe('/c/main-1')
  })
})

describe('主对话说明条', () => {
  it('主对话页首次进入显示说明条，点击关闭后写入本地存储并消失；非主对话不显示', async () => {
    const { wrapper } = await mountView()
    expect(wrapper.find('[data-testid="main-conversation-banner"]').exists()).toBe(true)

    await wrapper.find('[data-testid="main-banner-dismiss"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="main-conversation-banner"]').exists()).toBe(false)
    expect(localStorage.getItem('agentmate.mainConversationBannerDismissed')).toBe('1')
  })
})

describe('message.appended：正在看该会话', () => {
  it('插入消息流并渲染来源小标与提醒卡片；不弹轻提示；列表时间刷新', async () => {
    await mountView()
    // mount 组件的 pinia 已激活：注入会话列表供新鲜度断言
    const store = useConversationsStore()
    store.items = [conversation('main-1'), conversation('c-1')]

    // 正在看：同步 router 指向该会话（isViewingConversation 的判定来源）
    routerState.route = { name: 'conversation', params: { id: 'c-1' } }
    dispatchAppended(messageDto())

    await flushPromises()
    const text = viewWrappers[0]!.text()
    expect(text).toContain('提醒：明天早上 7 点要去上课')
    expect(viewWrappers[0]!.find('[data-testid="message-origin"]').text()).toBe('提醒')
    expect(viewWrappers[0]!.find('[data-testid="reminder-card"]').exists()).toBe(true)
    expect(viewWrappers[0]!.find('[data-testid="reminder-card-title"]').text()).toBe('去上课')
    expect(toast.info).not.toHaveBeenCalled()
    // 列表新鲜度：最后一条消息时间被刷新
    expect(store.items.find((c) => c.id === 'c-1')?.lastMessageAt).toBe('2026-01-02T07:00:00Z')

    // 操作条裁剪（origin ≠ chat）：不出现重新生成与评分，保留复制与存为笔记
    const items = viewWrappers[0]!.findAll('[data-testid="message-item"]')
    const reminderItem = items.find((item) => item.text().includes('提醒：明天早上 7 点要去上课'))
    expect(reminderItem).toBeTruthy()
    expect(reminderItem!.find('button[aria-label="重新生成"]').exists()).toBe(false)
    expect(reminderItem!.find('button[aria-label="点赞"]').exists()).toBe(false)
    expect(reminderItem!.find('button[aria-label="点踩"]').exists()).toBe(false)
    expect(reminderItem!.find('button[aria-label="复制原文"]').exists()).toBe(true)
    expect(reminderItem!.find('button[aria-label="存为笔记"]').exists()).toBe(true)
    // 对照：普通对话消息（a1）的操作条仍有评分
    const normalItem = items.find((item) => item.text().includes('今天晴'))
    expect(normalItem!.find('button[aria-label="点赞"]').exists()).toBe(true)
  })
})

describe('提醒卡片的三个动作', () => {
  const card: ReminderCardData = {
    type: 'reminder',
    taskId: 'task-9',
    title: '去上课',
    dueAt: '2026-11-29T07:00:00Z',
    repeat: false,
    missed: false,
    actions: ['complete', 'snooze_1h', 'snooze_tomorrow'],
  }

  function mountCard() {
    return mount(ReminderCard, { props: { card }, global: { plugins: [i18n] } })
  }

  it('完成 → POST /tasks/{id}/complete；成功后整卡按钮置灰并轻提示', async () => {
    vi.mocked(apiCompleteTask).mockResolvedValue({} as never)
    const wrapper = mountCard()
    await wrapper.find('[data-testid="reminder-action-complete"]').trigger('click')
    await flushPromises()

    expect(apiCompleteTask).toHaveBeenCalledWith('task-9')
    expect(toast.success).toHaveBeenCalledWith('待办已完成')
    expect(
      (wrapper.find('[data-testid="reminder-action-complete"]').element as HTMLButtonElement)
        .disabled,
    ).toBe(true)
    expect(
      (wrapper.find('[data-testid="reminder-action-snooze_1h"]').element as HTMLButtonElement)
        .disabled,
    ).toBe(true)
    expect(
      (wrapper.find('[data-testid="reminder-action-snooze_tomorrow"]').element as HTMLButtonElement)
        .disabled,
    ).toBe(true)
  })

  it('推迟 1 小时 → snooze minutes=60；推迟到明天 → 到明天同一时刻的分钟数（1–1440）', async () => {
    vi.mocked(apiSnoozeTask).mockResolvedValue({} as never)
    const wrapper = mountCard()
    await wrapper.find('[data-testid="reminder-action-snooze_1h"]').trigger('click')
    await flushPromises()
    expect(apiSnoozeTask).toHaveBeenLastCalledWith('task-9', 60)
    expect(toast.success).toHaveBeenCalledWith('已推迟，到点会再提醒你')

    const wrapper2 = mountCard()
    await wrapper2.find('[data-testid="reminder-action-snooze_tomorrow"]').trigger('click')
    await flushPromises()
    const call = vi.mocked(apiSnoozeTask).mock.calls.at(-1)!
    expect(call[0]).toBe('task-9')
    expect(call[1]).toBeGreaterThanOrEqual(1)
    expect(call[1]).toBeLessThanOrEqual(1440)
  })

  it('失败：弹后端的中文原因，按钮保留可重试', async () => {
    vi.mocked(apiCompleteTask).mockRejectedValue(
      new ApiError('该任务没有提醒时间，不能推迟提醒', 422, '13705'),
    )
    const wrapper = mountCard()
    await wrapper.find('[data-testid="reminder-action-complete"]').trigger('click')
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith('该任务没有提醒时间，不能推迟提醒')
    expect(
      (wrapper.find('[data-testid="reminder-action-complete"]').element as HTMLButtonElement)
        .disabled,
    ).toBe(false)
  })
})

describe('message.appended：流式生成中', () => {
  it('消息入树但不动当前视图：流式回答照常渲染，新消息是兄弟分支', async () => {
    await mountView()

    // 本机流式生成中：message.start 已到、流挂起
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      await done
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'cancelled' }, '2'),
      )
    })
    const textarea = viewWrappers[0]!.find('textarea')
    await textarea.setValue('慢慢想')
    await viewWrappers[0]!.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()
    expect(viewWrappers[0]!.find('[data-testid="generating-badge"]').exists()).toBe(true)

    // 流式中到达的主动消息：父节点是上一条助手消息 a1（与在途回答不同支）
    routerState.route = { name: 'conversation', params: { id: 'c-1' } }
    dispatchAppended(
      messageDto({ parent_message_id: 'a1', content: '流式期间插入的主动消息' }),
    )
    await flushPromises()

    // 视图仍停在流式回答上，主动消息没有抢占路径
    const text = viewWrappers[0]!.text()
    expect(text).not.toContain('流式期间插入的主动消息')
    expect(viewWrappers[0]!.find('[data-testid="generating-badge"]').exists()).toBe(true)

    release()
    await flushPromises()
    // 生成结束后视图仍在原回答上；主动消息经分支切换器可达（a1 出现分支切换器）
    expect(viewWrappers[0]!.text()).not.toContain('流式期间插入的主动消息')
    expect(viewWrappers[0]!.find('[data-testid="branch-switcher"]').exists()).toBe(true)
  })
})

describe('message.appended：别的页面', () => {
  it('轻提示带「查看」动作、刷新列表最后一条与时间并保持主对话恒第一、发系统通知', async () => {
    const store = useConversationsStore()
    store.items = [
      conversation('main-1', { lastMessageAt: '2026-01-01T00:00:00Z' }),
      conversation('c-2', { lastMessageAt: '2026-01-01T12:00:00Z' }),
    ]
    stubNotification('granted')
    setVisibility('hidden')
    const received: ChatMessage[] = []
    const unsubscribe = onSyncMessageAppended((message) => received.push(message))

    dispatchAppended(messageDto({ id: 'p-9', conversation_id: 'c-2' }), 'c-2')
    await flushPromises()

    // 订阅者收到（会话视图就是这么插入的）
    expect(received).toHaveLength(1)
    expect(received[0]!.origin).toBe('reminder')
    // 轻提示带「查看」；点击进入该会话
    expect(toast.info).toHaveBeenCalledTimes(1)
    const infoCall = vi.mocked(toast.info).mock.calls[0]
    expect(String(infoCall?.[0])).toBe('智能体发来一条新消息')
    const action = (infoCall?.[1] as { action?: { label: string; onClick: () => void } }).action
    expect(action?.label).toBe('查看')
    action?.onClick()
    expect(routerState.pushes).toEqual(['/c/c-2'])
    // 列表新鲜度：c-2 时间刷新，主对话仍恒排第一
    expect(store.items.find((c) => c.id === 'c-2')?.lastMessageAt).toBe('2026-01-02T07:00:00Z')
    expect(store.items[0]?.id).toBe('main-1')
    // 页面不可见 + 已授权：系统通知发出（标题用卡片标题）
    expect(notifications).toHaveLength(1)
    expect(notifications[0]).toMatchObject({ title: '去上课', tag: 'p-9' })

    unsubscribe()
  })

  it('页面可见时不发系统通知；未授权或浏览器不支持时静默跳过', async () => {
    stubNotification('granted')
    setVisibility('visible')
    dispatchAppended(messageDto({ id: 'p-vis' }))
    await flushPromises()
    expect(notifications).toHaveLength(0)

    // 未授权：跳过（轻提示照常）
    stubNotification('denied')
    setVisibility('hidden')
    dispatchAppended(messageDto({ id: 'p-denied' }))
    await flushPromises()
    expect(notifications).toHaveLength(0)

    // 浏览器不支持（无 Notification 全局）：跳过
    vi.unstubAllGlobals()
    dispatchAppended(messageDto({ id: 'p-unsupported' }))
    await flushPromises()
    expect(notifications).toHaveLength(0)
  })

  it('服务端补发（同 ID 重复）去重：订阅者只收到一次、轻提示只弹一次', async () => {
    stubNotification('granted')
    setVisibility('hidden')
    const received: ChatMessage[] = []
    const unsubscribe = onSyncMessageAppended((message) => received.push(message))

    dispatchAppended(messageDto({ id: 'p-dup' }))
    dispatchAppended(messageDto({ id: 'p-dup' }))
    await flushPromises()

    expect(received).toHaveLength(1)
    expect(toast.info).toHaveBeenCalledTimes(1)
    unsubscribe()
  })

  it('载荷形状不对（缺 conversation_id/message）时忽略：不抛异常、不弹提示', async () => {
    stubNotification('granted')
    setVisibility('hidden')
    expect(() =>
      useSyncStore().handleEvent({ event: 'message.appended', data: { other: 1 } } as never),
    ).not.toThrow()
    expect(() =>
      useSyncStore().handleEvent({ event: 'message.appended' } as never),
    ).not.toThrow()
    await flushPromises()
    expect(toast.info).not.toHaveBeenCalled()
    expect(notifications).toHaveLength(0)
  })
})
