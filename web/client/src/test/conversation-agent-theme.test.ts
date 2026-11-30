import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { ChatMessage, Conversation } from '@/api/conversations'
import type { Agent } from '@/api/agents'

/**
 * 对话页的智能体形象：
 * - 顶部「智能体：名字 · 点击切换」行随当前智能体的主题色着色（名字、头像描边）；
 *   没有头像时不渲染占位，行内布局不留空洞；
 * - 助手消息气泡带主题色点缀（描边 + 极浅底色），用户气泡保持全局主色；
 * - agent.updated：当前会话智能体的形象变更 → 会话摘要与列表条目就地刷新；
 *   其它智能体的事件不动当前会话的显示。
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
vi.mock('@/api/agents', () => ({
  apiListAgents: vi.fn(),
  apiGetAgent: vi.fn(),
  apiGenerateAgentAvatar: vi.fn(),
}))
vi.mock('@/api/chat-stream', () => ({ openChatStream: vi.fn(), openMessageJoinStream: vi.fn() }))
vi.mock('@/api/files', () => ({ apiUploadFile: vi.fn() }))
vi.mock('@/api/usage', () => ({ apiGetConversationUsageSummary: vi.fn() }))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
  Toaster: { template: '<div />' },
}))

import { apiGetConversation, apiListMessages } from '@/api/conversations'
import { apiGetAgent, apiListAgents } from '@/api/agents'
import ConversationView from '@/views/ConversationView.vue'
import { useConversationsStore } from '@/stores/conversations'
import { useSyncStore } from '@/stores/sync'

const THEME = '#8b5cf6'

const CONV = {
  id: 'c-1',
  agentId: 'agent-1',
  agent: { id: 'agent-1', name: '内置助手', avatarFileId: null, avatarUrl: null },
  title: '主题色会话',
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

type ConvFixture = typeof CONV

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
    model: 'glm-4-plus',
    errorMessage: null,
    rating: 'none',
    createdAt: '2026-01-01T00:00:02Z',
    ...overrides,
  }
}

function themedAgent(over: Partial<Agent> = {}): Agent {
  return {
    id: 'agent-1',
    name: '内置助手',
    description: '',
    avatarFileId: null,
    avatarUrl: null,
    themeColor: THEME,
    variables: [],
    systemPrompt: '',
    modelConfig: { providerId: '', modelId: '', temperature: 0.7, topP: 1, maxOutputTokens: 4096 },
    greeting: '',
    suggestedQuestions: [],
    enabledTools: [],
    knowledgeBaseIds: [],
    memoryEnabled: true,
    memoryScope: 'global',
    tone: null,
    toneCustom: '',
    allowSubagent: false,
    isBuiltin: true,
    createdAt: '2026-01-01T00:00:00Z',
    updatedAt: '2026-01-01T00:00:00Z',
    ...over,
  }
}

const mountedWrappers: ReturnType<typeof mount>[] = []

async function mountView(
  options: { agents?: Agent[]; history?: ChatMessage[]; conversation?: Partial<ConvFixture> } = {},
) {
  vi.mocked(apiGetConversation).mockResolvedValue({
    ...CONV,
    ...options.conversation,
    agent: { ...CONV.agent, ...(options.conversation?.agent ?? {}) },
  } as never)
  vi.mocked(apiListMessages).mockResolvedValue({
    list: options.history ?? [userMsg(), assistantMsg()],
    hasMore: false,
  })
  vi.mocked(apiListAgents).mockResolvedValue({
    list: options.agents ?? [themedAgent()],
    total: 1,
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

  const pinia = createPinia()
  setActivePinia(pinia)
  const wrapper = mount(ConversationView, {
    global: {
      plugins: [
        pinia,
        createI18n({
          legacy: false,
          locale: 'zh-CN',
          fallbackLocale: 'zh-CN',
          missingWarn: false,
          fallbackWarn: false,
          messages: { 'zh-CN': zhCN },
        }),
        router,
      ],
    },
  })
  mountedWrappers.push(wrapper)
  // Markdown 渲染为异步（冷加载 markdown-it 等）：等首条历史内容落地
  const deadline = Date.now() + 3000
  while (!wrapper.text().includes('今天晴') && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 25))
  }
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.clearAllMocks()
  localStorage.clear()
})

afterEach(() => {
  for (const w of mountedWrappers.splice(0)) {
    try {
      w.unmount()
    } catch {
      /* 已卸载：忽略 */
    }
  }
  document.body.innerHTML = ''
})

describe('对话页：主题色随当前智能体', () => {
  it('切换行带主题色：触发器带强调色变量、名字着色；无头像时不渲染占位', async () => {
    const wrapper = await mountView()
    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    expect(trigger.exists()).toBe(true)
    expect(trigger.attributes('style')).toContain('--am-primary')
    expect(trigger.attributes('style')).toContain(THEME)
    // 名字着色（span 带 text-primary），触发器本体保持中性
    expect(trigger.find('span.text-primary').exists()).toBe(true)
    // 该智能体没有头像：行里不出现头像占位（首字 / 图标），名字紧随其后不留空洞
    expect(trigger.find('img').exists()).toBe(false)
    expect(trigger.text()).toContain('内置助手')
  })

  it('有头像时头像带主题色描边', async () => {
    const wrapper = await mountView({
      agents: [themedAgent({ avatarUrl: 'https://cdn.example.com/a.png' })],
      conversation: {
        agent: {
          id: 'agent-1',
          name: '内置助手',
          avatarFileId: 'f-1',
          avatarUrl: 'https://cdn.example.com/a.png',
        } as unknown as ConvFixture['agent'],
      },
    })
    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    const img = trigger.find('img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('https://cdn.example.com/a.png')
    // 描边样式挂在包裹 span 上
    expect(img.element.parentElement?.getAttribute('style') ?? '').toContain(THEME)
  })

  it('没有主题色时切换行与全局样式一致（无强调色变量）', async () => {
    const wrapper = await mountView({ agents: [themedAgent({ themeColor: null })] })
    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    expect(trigger.attributes('style')).toBeUndefined()
  })

  it('助手气泡带主题色点缀（描边 + 极浅底色），用户气泡保持全局主色', async () => {
    const wrapper = await mountView()
    const items = wrapper.findAll('[data-testid="message-item"]')
    expect(items).toHaveLength(2)
    // 助手气泡：正文容器带 borderColor / backgroundColor 的主题色混合
    const assistantBubble = items[1].find('div.shadow-e1')
    expect(assistantBubble.exists()).toBe(true)
    const style = assistantBubble.attributes('style') ?? ''
    expect(style).toContain('border-color')
    expect(style).toContain(THEME)
    expect(style).toContain('background-color')
    // 正文文字仍是前景色：气泡类名没有把正文放到深色底（text-fg 继承不变）
    expect(assistantBubble.classes().join(' ')).not.toContain('text-primary')
    // 用户气泡：主题（全局主色浅底）不变
    expect(items[0].html()).toContain('bg-primary-soft')
  })
})

describe('对话页：主题色优先取会话摘要（conversation.agent.themeColor）', () => {
  it('智能体列表为空时：切换行仍按会话摘要里的主题色着色', async () => {
    const wrapper = await mountView({
      agents: [],
      conversation: { agent: { themeColor: '#34d399' } as unknown as ConvFixture['agent'] },
    })
    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    expect(trigger.attributes('style')).toContain('--am-primary')
    expect(trigger.attributes('style')).toContain('#34d399')
    expect(trigger.find('span.text-primary').exists()).toBe(true)
    expect(trigger.text()).toContain('内置助手')
    wrapper.unmount()
  })

  it('智能体列表不含当前智能体时：同样按会话摘要的主题色着色', async () => {
    const wrapper = await mountView({
      agents: [themedAgent({ id: 'agent-other', name: '别的助手' })],
      conversation: { agent: { themeColor: '#34d399' } as unknown as ConvFixture['agent'] },
    })
    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    expect(trigger.attributes('style')).toContain('#34d399')
    wrapper.unmount()
  })

  it('摘要里 themeColor 为 null：退回原行为，从智能体列表查找着色', async () => {
    const wrapper = await mountView({
      conversation: { agent: { themeColor: null } as unknown as ConvFixture['agent'] },
    })
    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    expect(trigger.attributes('style')).toContain(THEME)
    wrapper.unmount()
  })
})

describe('对话页：conversation.updated 的摘要同步', () => {
  it('列表条目的摘要变化：顶部切换行就地换上新的头像与主题色（同一组件实例）', async () => {
    const wrapper = await mountView()
    const store = useConversationsStore()
    store.items = [
      {
        ...CONV,
        agent: {
          id: 'agent-1',
          name: '内置助手',
          avatarFileId: 'f-1',
          avatarUrl: 'https://cdn.example.com/fresh.png',
          themeColor: '#34d399',
        },
      } as Conversation,
    ]
    await flushPromises()

    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    const img = trigger.find('img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('https://cdn.example.com/fresh.png')
    expect(trigger.attributes('style')).toContain('#34d399')
    // 不整页重载：消息仍在（同一组件实例）
    expect(wrapper.text()).toContain('今天晴')
    wrapper.unmount()
  })

  it('其他设备切换智能体（E4）：顶部就地换成新智能体，agentId 一起同步', async () => {
    const wrapper = await mountView()
    const store = useConversationsStore()
    store.items = [
      {
        ...CONV,
        agentId: 'agent-2',
        agent: {
          id: 'agent-2',
          name: '代码助手',
          avatarFileId: null,
          avatarUrl: null,
          themeColor: '#34d399',
        },
      } as Conversation,
    ]
    await flushPromises()

    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    expect(trigger.text()).toContain('代码助手')
    expect(trigger.attributes('style')).toContain('#34d399')
    expect(trigger.find('img').exists()).toBe(false)
    wrapper.unmount()
  })

  it('列表条目是其它会话的摘要：不影响当前页的显示', async () => {
    const wrapper = await mountView()
    const store = useConversationsStore()
    store.items = [
      {
        ...CONV,
        id: 'c-2',
        agent: {
          id: 'agent-9',
          name: '别的助手',
          avatarFileId: null,
          avatarUrl: 'https://cdn.example.com/other.png',
          themeColor: '#f59e0b',
        },
      } as Conversation,
    ]
    await flushPromises()

    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    expect(trigger.find('img').exists()).toBe(false)
    expect(trigger.attributes('style')).toContain(THEME) // 仍走列表回退的主题色
    expect(trigger.text()).toContain('内置助手')
    wrapper.unmount()
  })
})

describe('对话页：agent.updated 实时刷新', () => {
  it('当前会话智能体的形象变更：会话摘要与切换行就地刷新（不整页重载）', async () => {
    const wrapper = await mountView()
    vi.mocked(apiGetAgent).mockResolvedValue(
      themedAgent({
        avatarUrl: 'https://cdn.example.com/fresh.png',
        themeColor: '#f59e0b',
      }),
    )
    const store = useSyncStore()
    store.handleEvent({ event: 'agent.updated', data: { agent_id: 'agent-1' } } as never)
    await flushPromises()

    expect(apiGetAgent).toHaveBeenCalledWith('agent-1')
    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    // 会话里的智能体摘要已换成新形象：头像出现且主题色更新
    const img = trigger.find('img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('https://cdn.example.com/fresh.png')
    expect(trigger.attributes('style')).toContain('#f59e0b')
    // 描边样式挂在包裹 span 上
    expect(img.element.parentElement?.getAttribute('style') ?? '').toContain('#f59e0b')
    // 不整页重载：消息仍在（同一组件实例）
    expect(wrapper.text()).toContain('今天晴')
  })

  it('其它智能体的事件：不改动当前会话的显示', async () => {
    const wrapper = await mountView()
    vi.mocked(apiGetAgent).mockResolvedValue(
      themedAgent({ id: 'agent-9', avatarUrl: 'https://cdn.example.com/other.png' }),
    )
    const store = useSyncStore()
    store.handleEvent({ event: 'agent.updated', data: { agent_id: 'agent-9' } } as never)
    await flushPromises()

    const trigger = wrapper.find('[data-testid="agent-switcher"]')
    expect(trigger.find('img').exists()).toBe(false) // 当前会话智能体没有头像：仍不渲染
    expect(trigger.attributes('style')).toContain(THEME) // 主题色仍是原值
    expect(wrapper.text()).not.toContain('other.png')
  })
})
