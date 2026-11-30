import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import { setMediaQueryResult } from './setup'

/* 接口层全部打桩：这里只关心头部条本身，不给消息流造数据 */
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
vi.mock('@/api/usage', () => ({ apiGetConversationUsageSummary: vi.fn() }))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
  Toaster: { template: '<div />' },
}))

import { apiGetConversation, apiListMessages } from '@/api/conversations'
import { apiListAgents } from '@/api/agents'
import ConversationView from '@/views/ConversationView.vue'
import { useThemeStore } from '@/stores/theme'
import { useUiStore } from '@/stores/ui'

/** 主对话夹具：isMain=true 让说明条（头部条下面那条）一并渲染，锁住结构顺序 */
const CONV = {
  id: 'c-1',
  agentId: 'agent-1',
  agent: { id: 'agent-1', name: '内置助手', avatarFileId: null, avatarUrl: null, themeColor: null },
  title: '独一份的会话名',
  pinned: false,
  archived: false,
  folderId: null,
  variables: {},
  memoryEnabled: true,
  isMain: true,
  lastMessageAt: null,
  rollingSummaryState: { hasSummary: false, summarizedMessageCount: 0 },
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

const mountedWrappers: ReturnType<typeof mount>[] = []
let stub: FetchStub

async function mountView() {
  vi.mocked(apiGetConversation).mockResolvedValue(CONV)
  vi.mocked(apiListMessages).mockResolvedValue({ list: [], hasMore: false })
  vi.mocked(apiListAgents).mockResolvedValue({ list: [], total: 0, page: 1, pageSize: 100 })

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: ConversationView },
      { path: '/notifications', name: 'notifications', component: { template: '<div />' } },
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

  const pinia = createPinia()
  setActivePinia(pinia)
  const wrapper = mount(ConversationView, {
    global: { plugins: [pinia, i18n, router] },
  })
  mountedWrappers.push(wrapper)
  await flushPromises()
  return { wrapper, router }
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.clearAllMocks()
  localStorage.clear()
  stub = installFetchStub()
  stub.on('GET', '/inbox/summary', () =>
    envelope({ unread: 3, open_total: 0, open_confirms: 0, open_reminders: 0, by_kind: {} }),
  )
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
  stub.restore()
  vi.restoreAllMocks()
})

describe('对话页头部：唯一顶栏', () => {
  it('菜单按钮 + 会话标题 + 智能体切换器 + 四个操作按钮齐全，说明条在头部下面', async () => {
    const { wrapper } = await mountView()

    const headerEl = wrapper.find('[data-testid="conversation-title"]').element.parentElement!
    expect(headerEl).toBeTruthy()
    // 窄屏菜单按钮（中宽屏由 CSS 隐藏，jsdom 只验渲染与行为）
    const menu = wrapper.find('[data-testid="conversation-menu-button"]')
    expect(menu.exists()).toBe(true)
    expect(menu.attributes('aria-label')).toBe('菜单')
    // 标题与智能体切换器
    expect(wrapper.find('[data-testid="conversation-title"]').text()).toBe('独一份的会话名')
    expect(wrapper.find('[data-testid="agent-switcher"]').exists()).toBe(true)
    // 四个操作按钮：铃铛（含未读角标）、主题、快捷键帮助、上下文面板
    expect(wrapper.find('[data-testid="topbar-notifications"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="topbar-notifications-badge"]').text()).toBe('3')
    expect(
      wrapper.findAll('button').some((b) => b.attributes('aria-label') === '切换为深色'),
    ).toBe(true)
    expect(wrapper.find('[data-testid="shortcuts-help-button"]').exists()).toBe(true)
    expect(
      wrapper.findAll('button').some((b) => b.attributes('aria-label') === '上下文面板'),
    ).toBe(true)
    // 说明条仍在头部条下方（DOM 顺序：头部在前、说明条在后）
    const bannerEl = wrapper.find('[data-testid="main-conversation-banner"]').element
    expect(bannerEl).toBeTruthy()
    expect(headerEl.compareDocumentPosition(bannerEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('会话标题在页面里只出现一次（顶栏不再重复展示）', async () => {
    const { wrapper } = await mountView()
    const text = wrapper.text()
    expect(text).toContain('独一份的会话名')
    expect(text.split('独一份的会话名').length - 1).toBe(1)
  })

  it('窄屏菜单按钮唤起移动端抽屉；右侧操作按钮行为不变', async () => {
    setMediaQueryResult('(prefers-color-scheme: dark)', false)
    const { wrapper, router } = await mountView()
    useThemeStore().setMode('light')
    await flushPromises()
    const ui = useUiStore()

    await wrapper.find('[data-testid="conversation-menu-button"]').trigger('click')
    expect(ui.sidebarMobileOpen).toBe(true)

    await wrapper.find('[data-testid="topbar-notifications"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/notifications')

    await wrapper.find('[data-testid="shortcuts-help-button"]').trigger('click')
    expect(ui.shortcutsHelpOpen).toBe(true)

    const context = wrapper.findAll('button').find((b) => b.attributes('aria-label') === '上下文面板')
    const before = ui.contextPanelOpen
    await context!.trigger('click')
    expect(ui.contextPanelOpen).toBe(!before)

    const theme = useThemeStore()
    const themeButton = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '切换为深色')
    await themeButton!.trigger('click')
    expect(theme.resolved).toBe('dark')
  })
})
