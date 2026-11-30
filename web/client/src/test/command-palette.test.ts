import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import { createPinia, getActivePinia, setActivePinia, type Pinia } from 'pinia'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, installFetchStub, jsonResponse, errorEnvelope, type FetchStub } from './helpers'
import { useUiStore } from '@/stores/ui'
import { useChatContextStore } from '@/stores/chat-context'
import { handleShortcutEvent, type ShortcutActions } from '@/lib/shortcuts'
import type { SearchItem } from '@/api/search'
import CommandPalette, {
  formatRelativeTime,
  groupLabelKey,
  highlightParts,
  itemIcon,
  resolveItemTarget,
  type RelativeTimeLabels,
} from '@/components/layout/CommandPalette.vue'

/**
 * 命令面板（Ctrl/Cmd+K 改绑后的落点）：
 * - 纯逻辑（高亮切片、相对时间、类型分组与跳转目标）直接断言；
 * - 组件级：防抖请求、空输入不发请求、分组渲染、未知类型容错、
 *   键盘导航与 Enter 跳转、三态（加载/空/失败+重试）、Esc 关闭；
 * - 布局壳级：无弹层时 K 打开面板、面板打开时 Esc 只关面板不停止生成。
 */

function zhLabels(): RelativeTimeLabels {
  return {
    justNow: '刚刚',
    minutesAgo: (n) => `${n} 分钟前`,
    hoursAgo: (n) => `${n} 小时前`,
    daysAgo: (n) => `${n} 天前`,
  }
}

describe('高亮切片（highlightParts）', () => {
  it('命中处切开并标记 hit，大小写不敏感，多次命中连续切片（按查询长度取子串）', () => {
    expect(highlightParts('PostgreSQL 入门与 PostgreSQL 进阶', 'postgres')).toEqual([
      { text: 'PostgreS', hit: true },
      { text: 'QL 入门与 ', hit: false },
      { text: 'PostgreS', hit: true },
      { text: 'QL 进阶', hit: false },
    ])
    expect(highlightParts('PostgreSQL 入门', 'postgresql')).toEqual([
      { text: 'PostgreSQL', hit: true },
      { text: ' 入门', hit: false },
    ])
  })

  it('查询为空或只有空白时整段原样返回', () => {
    expect(highlightParts('纯文本', '   ')).toEqual([{ text: '纯文本', hit: false }])
  })

  it('无命中时返回单段未命中切片', () => {
    expect(highlightParts('纯文本', '不存在')).toEqual([{ text: '纯文本', hit: false }])
  })
})

describe('相对时间（formatRelativeTime）', () => {
  const NOW = Date.UTC(2026, 5, 2, 12, 0, 0)
  const iso = (msBefore: number) => new Date(NOW - msBefore).toISOString()

  it('一分钟内显示「刚刚」，其后按分钟/小时/天递进', () => {
    expect(formatRelativeTime(iso(30_000), NOW, zhLabels())).toBe('刚刚')
    expect(formatRelativeTime(iso(5 * 60_000), NOW, zhLabels())).toBe('5 分钟前')
    expect(formatRelativeTime(iso(2 * 3_600_000), NOW, zhLabels())).toBe('2 小时前')
    expect(formatRelativeTime(iso(3 * 86_400_000), NOW, zhLabels())).toBe('3 天前')
  })

  it('未来时间按 0 处理显示「刚刚」；缺失或非法时间返回空串', () => {
    expect(formatRelativeTime(iso(-60_000), NOW, zhLabels())).toBe('刚刚')
    expect(formatRelativeTime(null, NOW, zhLabels())).toBe('')
    expect(formatRelativeTime('不是时间', NOW, zhLabels())).toBe('')
  })
})

describe('类型分组与跳转目标', () => {
  /** 组装最小合法的客户端结果模型；type 放宽为 string 以覆盖未知类型的容错路径 */
  function item(
    partial: Omit<Partial<SearchItem>, 'type'> & { type: string; id: string },
  ): SearchItem {
    return {
      title: '',
      snippet: null,
      knowledgeBaseId: null,
      updatedAt: '',
      ...partial,
    } as SearchItem
  }

  it('分组文案键：已知类型各就各位，未知类型走「其他」', () => {
    expect(groupLabelKey('conversation')).toBe('commandPalette.groupConversation')
    expect(groupLabelKey('voice_note')).toBe('commandPalette.groupVoiceNote')
    expect(groupLabelKey('note')).toBe('commandPalette.groupNote')
    expect(groupLabelKey('future_type')).toBe('commandPalette.groupOther')
    expect(itemIcon('voice_note')).toBe('mic')
    expect(itemIcon('note')).toBe('pencil')
    expect(itemIcon('future_type')).toBe('more')
  })

  it('跳转目标：会话/智能体/知识库按 ID，文档带库 ID 与标题定位，速记进详情路由', () => {
    expect(resolveItemTarget(item({ type: 'conversation', id: 'c1' }))).toEqual({ path: '/c/c1' })
    expect(resolveItemTarget(item({ type: 'agent', id: 'a1' }))).toEqual({ path: '/agents/a1' })
    expect(resolveItemTarget(item({ type: 'knowledge_base', id: 'k1' }))).toEqual({
      path: '/knowledge/k1',
    })
    expect(
      resolveItemTarget(
        item({ type: 'document', id: 'd1', knowledgeBaseId: 'k1', title: '产品手册' }),
      ),
    ).toEqual({ path: '/knowledge/k1', query: { q: '产品手册' } })
    expect(resolveItemTarget(item({ type: 'voice_note', id: 'v1' }))).toEqual({
      path: '/voice-notes/v1',
    })
    // 笔记（M4）：没有独立详情页，落到笔记页
    expect(resolveItemTarget(item({ type: 'note', id: 'n1' }))).toEqual({ path: '/notes' })
  })

  it('文档缺库 ID、未知类型：返回 null（由界面显示「暂不支持打开」）', () => {
    expect(
      resolveItemTarget(item({ type: 'document', id: 'd1', knowledgeBaseId: null })),
    ).toBeNull()
    expect(resolveItemTarget(item({ type: 'future_type', id: 'x' }))).toBeNull()
  })
})

// ---- 组件级 ----

function makeItem(overrides: Record<string, unknown> = {}) {
  return {
    type: 'conversation',
    id: 'c-1',
    title: '旅行计划',
    snippet: null,
    knowledge_base_id: null,
    updated_at: '2026-05-01T00:00:00Z',
    ...overrides,
  }
}

const FIXTURES = [
  makeItem({ id: 'c-1', title: '旅行计划', snippet: null }),
  makeItem({
    type: 'document',
    id: 'd-1',
    title: '旅行攻略文档',
    snippet: '文档正文提到旅行保险',
    knowledge_base_id: 'kb-9',
  }),
]

function searchEnvelope(results: unknown[]) {
  return envelope({ query: '旅行', results })
}

let stub: FetchStub
let wrapper: VueWrapper | null = null
let router: Router
let pinia: Pinia

async function mountPalette() {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
      { path: '/agents', name: 'agents', component: { template: '<div />' } },
      { path: '/agents/:id', name: 'agent-detail', component: { template: '<div />' } },
      { path: '/memory', name: 'memory', component: { template: '<div />' } },
      { path: '/knowledge', name: 'knowledge', component: { template: '<div />' } },
      { path: '/knowledge/:kbId', name: 'knowledge-detail', component: { template: '<div />' } },
      { path: '/stats', name: 'stats', component: { template: '<div />' } },
      { path: '/todos', name: 'todos', component: { template: '<div />' } },
      { path: '/voice-notes/:noteId', name: 'voice-note-detail', component: { template: '<div />' } },
      { path: '/settings', name: 'settings', component: { template: '<div />' } },
    ],
  })
  await router.push('/')
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  pinia = getActivePinia() as Pinia
  wrapper = mount(CommandPalette, {
    attachTo: document.body,
    global: { plugins: [pinia, i18n, router] },
  })
  await flushPromises()
  return useUiStore(pinia)
}

/** 面板内容经 Teleport 挂到 body：一律从 document.body 查 */
function bodyElement(testId: string): Element | null {
  return document.body.querySelector(`[data-testid="${testId}"]`)
}

function bodyInput(): HTMLInputElement {
  return document.body.querySelector<HTMLInputElement>('[data-testid="command-palette-input"]')!
}

function typeQuery(value: string) {
  const input = bodyInput()
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

function searchCalls(): FetchStub['calls'] {
  return stub.calls.filter((call) => call.url.includes('/search'))
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stub.on('GET', '/search', (call) => {
    const q = new URL(`http://test${call.url}`).searchParams.get('q') ?? ''
    if (q === '空空如也') return searchEnvelope([])
    return searchEnvelope(FIXTURES)
  })
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  document.body.innerHTML = ''
  stub.restore()
  vi.restoreAllMocks()
})

describe('命令面板：打开与快速动作', () => {
  it('打开即渲染弹层并聚焦输入框；空输入显示快速动作', async () => {
    const ui = await mountPalette()
    expect(bodyElement('command-palette')).toBeNull()

    ui.openCommandPalette()
    await flushPromises()
    expect(bodyElement('command-palette')).not.toBeNull()
    expect(document.activeElement).toBe(bodyInput())
    expect(bodyElement('palette-action-new-chat')).not.toBeNull()
    expect(bodyElement('palette-action-shortcuts')).not.toBeNull()
  })

  it('点击快速动作：新建对话去启动页并关闭面板', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()

    document.body
      .querySelector<HTMLButtonElement>('[data-testid="palette-action-new-chat"]')!
      .click()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/new')
    expect(ui.commandPaletteOpen).toBe(false)
    expect(bodyElement('command-palette')).toBeNull()
  })

  it('快捷键说明动作：关闭面板并打开说明对话框', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()

    document.body
      .querySelector<HTMLButtonElement>('[data-testid="palette-action-shortcuts"]')!
      .click()
    await flushPromises()
    expect(ui.commandPaletteOpen).toBe(false)
    expect(ui.shortcutsHelpOpen).toBe(true)
  })

  it('新建待办动作：带 ?new=1 意图跳到待办页（点击与键盘 Enter 都生效）', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()

    document.body.querySelector<HTMLButtonElement>('[data-testid="palette-action-new-todo"]')!.click()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/todos')
    expect(router.currentRoute.value.query.new).toBe('1')
    expect(ui.commandPaletteOpen).toBe(false)

    // 键盘路径同样生效：重开面板，下移到「新建待办」（第 6 个动作）再回车
    ui.openCommandPalette()
    await flushPromises()
    const input = bodyInput()
    for (let i = 0; i < 5; i += 1) {
      input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    }
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/todos')
    expect(router.currentRoute.value.query.new).toBe('1')
    expect(ui.commandPaletteOpen).toBe(false)
  })

  it('切换路由时自动关闭面板', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()
    expect(bodyElement('command-palette')).not.toBeNull()

    await router.push('/memory')
    await flushPromises()
    expect(ui.commandPaletteOpen).toBe(false)
    expect(bodyElement('command-palette')).toBeNull()
  })
})

describe('命令面板：搜索请求', () => {
  it('输入后 250ms 防抖：连续输入只发一次请求，带最新关键词', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()

    typeQuery('旅')
    typeQuery('旅行')
    typeQuery('旅行计划')
    await flushPromises()
    expect(searchCalls().length).toBe(0)

    await new Promise((resolve) => setTimeout(resolve, 400))
    await flushPromises()
    expect(searchCalls().length).toBe(1)
    expect(new URL(`http://test${searchCalls()[0].url}`).searchParams.get('q')).toBe('旅行计划')
    // 结果渲染成分组列表
    expect(bodyElement('palette-item-conversation-c-1')).not.toBeNull()
  })

  it('空输入或只有空白不发请求，且切回快速动作视图', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()

    typeQuery('   ')
    await new Promise((resolve) => setTimeout(resolve, 400))
    await flushPromises()
    expect(searchCalls().length).toBe(0)
    expect(bodyElement('palette-action-new-chat')).not.toBeNull()
  })

  it('加载中与结果互斥：先显示加载文案，响应到达后显示分组', async () => {
    // 用对象包住释放函数，避免 TS 把闭包内赋值误判为恒空
    const gate: { release: () => void } = { release: () => {} }
    const pending = new Promise<unknown>((resolve) => {
      gate.release = () => resolve(searchEnvelope(FIXTURES))
    })
    stub.on('GET', '/search', () => pending)

    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()
    typeQuery('旅行')
    await new Promise((resolve) => setTimeout(resolve, 400))
    await flushPromises()

    expect(bodyElement('palette-loading')).not.toBeNull()
    expect(bodyElement('palette-action-new-chat')).toBeNull()

    gate.release()
    await flushPromises()

    expect(bodyElement('palette-loading')).toBeNull()
    expect(bodyElement('palette-item-conversation-c-1')).not.toBeNull()
  })

  it('空结果显示「没有找到匹配的结果」', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()

    typeQuery('空空如也')
    await new Promise((resolve) => setTimeout(resolve, 400))
    await flushPromises()
    expect(bodyElement('palette-empty')?.textContent).toContain('没有找到匹配的结果')
  })

  it('请求失败显示错误文案与重试按钮，重试成功后恢复结果', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()
    stub.on('GET', '/search', () => jsonResponse(errorEnvelope(50001, '服务异常'), 500))

    typeQuery('旅行')
    await new Promise((resolve) => setTimeout(resolve, 400))
    await flushPromises()
    expect(bodyElement('palette-error')?.textContent).toContain('搜索失败')
    expect(bodyElement('palette-retry')).not.toBeNull()
    expect(searchCalls().length).toBe(1)

    // 重试：新请求成功（全局处理器覆盖失败桩）
    stub.on('GET', '/search', () => searchEnvelope(FIXTURES))
    document.body.querySelector<HTMLButtonElement>('[data-testid="palette-retry"]')!.click()
    await flushPromises()
    expect(searchCalls().length).toBe(2)
    expect(bodyElement('palette-error')).toBeNull()
    expect(bodyElement('palette-item-conversation-c-1')).not.toBeNull()
  })
})

describe('命令面板：结果渲染与键盘', () => {
  it('按类型分组展示（含速记），未知类型落「其他」且不报错；片段与标题高亮命中词', async () => {
    const now = Date.now()
    const recent = new Date(now - 2 * 3_600_000).toISOString()
    vi.spyOn(Date, 'now').mockReturnValue(now)
    stub.on('GET', '/search', () =>
      searchEnvelope([
        makeItem({ id: 'c-1', title: '旅行计划', snippet: null, updated_at: recent }),
        makeItem({
          type: 'document',
          id: 'd-1',
          title: '旅行攻略',
          snippet: '关于旅行保险的说明',
          knowledge_base_id: 'kb-9',
          updated_at: recent,
        }),
        makeItem({ type: 'voice_note', id: 'v-1', title: '速记：带伞', updated_at: recent }),
        makeItem({ type: 'future_type', id: 'f-1', title: '未知类型条目', updated_at: recent }),
      ]),
    )

    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()
    typeQuery('旅行')
    await new Promise((resolve) => setTimeout(resolve, 400))
    await flushPromises()

    const text = bodyElement('command-palette-results')?.textContent ?? ''
    expect(text).toContain('会话')
    expect(text).toContain('文档')
    expect(text).toContain('速记')
    expect(text).toContain('其他')
    expect(text).toContain('2 小时前')
    expect(bodyElement('palette-item-voice_note-v-1')).not.toBeNull()
    expect(bodyElement('palette-item-future_type-f-1')).not.toBeNull()

    // 命中词高亮：mark 元素出现在标题与片段里
    const marks = [...document.body.querySelectorAll('mark')].map((mark) => mark.textContent)
    expect(marks).toContain('旅行')
    // 片段是后代节点，不能用 bodyElement 的整串 testid 查
    const snippet = document.body.querySelector(
      '[data-testid="palette-item-document-d-1"] [data-testid="palette-item-snippet"]',
    )
    expect(snippet?.querySelectorAll('mark')).toHaveLength(1)
  })

  it('键盘：上下键移动激活项，Enter 打开会话并关闭面板', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()
    typeQuery('旅行')
    await new Promise((resolve) => setTimeout(resolve, 400))
    await flushPromises()

    const input = bodyInput()
    const firstRow = document.body.querySelector('[data-testid="palette-item-conversation-c-1"]')
    expect(firstRow?.getAttribute('aria-selected')).toBe('true')

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    await flushPromises()
    const secondRow = document.body.querySelector('[data-testid="palette-item-document-d-1"]')
    expect(firstRow?.getAttribute('aria-selected')).toBe('false')
    expect(secondRow?.getAttribute('aria-selected')).toBe('true')

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/knowledge/kb-9')
    expect(router.currentRoute.value.query.q).toBe('旅行攻略文档')
    expect(ui.commandPaletteOpen).toBe(false)
    expect(bodyElement('command-palette')).toBeNull()
  })

  it('空输入时 Enter 执行当前快速动作（默认第一项：新建对话）', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()

    bodyInput().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/new')
    expect(ui.commandPaletteOpen).toBe(false)
  })

  it('速记按 Enter 跳详情路由；未知类型不跳转并显示「暂不支持打开」', async () => {
    stub.on('GET', '/search', () =>
      searchEnvelope([
        makeItem({ type: 'voice_note', id: 'v-1', title: '速记：带伞' }),
        makeItem({ type: 'future_type', id: 'f-1', title: '未知类型条目' }),
      ]),
    )
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()
    typeQuery('旅行')
    await new Promise((resolve) => setTimeout(resolve, 400))
    await flushPromises()

    // 第一条是速记：Enter 直接进详情路由并关面板
    const input = bodyInput()
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/voice-notes/v-1')
    expect(ui.commandPaletteOpen).toBe(false)

    // 再打开面板，移到未知类型：只提示、面板不关、路由不动
    ui.openCommandPalette()
    await flushPromises()
    typeQuery('旅行')
    await new Promise((resolve) => setTimeout(resolve, 400))
    await flushPromises()
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(bodyElement('palette-unsupported')?.textContent).toContain('暂不支持打开')
    expect(ui.commandPaletteOpen).toBe(true)
    expect(router.currentRoute.value.path).toBe('/voice-notes/v-1')
  })
})

describe('命令面板：Esc 口径', () => {
  it('面板打开时 Esc 只关面板；与布局壳一致的 window 处理器不停止生成', async () => {
    const ui = await mountPalette()
    ui.openCommandPalette()
    await flushPromises()
    expect(bodyElement('command-palette')).not.toBeNull()

    const chatContext = useChatContextStore()
    chatContext.generating = true
    const stopGeneration = vi.fn(() => {
      chatContext.generating = false
    })
    // 与布局壳一致的 window 级快捷键监听：面板的 document 监听应先消费 Esc
    const actions: ShortcutActions = {
      isAuthenticated: () => true,
      isGenerating: () => chatContext.generating,
      isNavDrawerOpen: () => false,
      newChat: () => {},
      openCommandPalette: () => {},
      openAgentSwitcher: () => {},
      stopGeneration,
      openShortcutsHelp: () => {},
    }
    const listener = (event: KeyboardEvent) => handleShortcutEvent(event, actions)
    window.addEventListener('keydown', listener)
    try {
      const event = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
      document.dispatchEvent(event)
      await flushPromises()

      expect(bodyElement('command-palette')).toBeNull()
      expect(event.defaultPrevented).toBe(true)
      expect(stopGeneration).not.toHaveBeenCalled()
    } finally {
      window.removeEventListener('keydown', listener)
    }
  })
})

// ---- 布局壳级集成：K 打开面板（无弹层时）、已有弹层时 K 不触发 ----

vi.mock('@/components/layout/SideNav.vue', () => ({ default: { template: '<nav />' } }))
vi.mock('@/components/layout/TopBar.vue', () => ({ default: { template: '<header />' } }))
vi.mock('@/components/layout/ContextPanel.vue', () => ({ default: { template: '<aside />' } }))
vi.mock('@/components/layout/ShortcutsDialog.vue', () => ({ default: { template: '<div />' } }))

import AppLayout from '@/layouts/AppLayout.vue'
import { useAuthStore } from '@/stores/auth'
import { useSyncStore } from '@/stores/sync'

describe('布局壳集成：Ctrl/Cmd+K 与命令面板', () => {
  async function mountLayout() {
    router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', component: { template: '<div>home</div>' } },
        { path: '/c/:id', component: { template: '<div>conversation</div>' } },
      ],
    })
    await router.push('/')
    await router.isReady()
    const i18n = createI18n({
      legacy: false,
      locale: 'zh-CN',
      fallbackLocale: 'zh-CN',
      missingWarn: false,
      fallbackWarn: false,
      messages: { 'zh-CN': zhCN },
    })
    const auth = useAuthStore()
    auth.status = 'authed'
    // isAuthenticated 还要求已有用户信息，快捷键判定才会在布局壳里生效
    auth.user = {
      id: 'u-1',
      email: 'tester@example.com',
      nickname: '测试员',
      avatarFileId: null,
      role: 'user',
      status: 'active',
      mustChangePassword: false,
      createdAt: '2026-01-01T00:00:00Z',
    }
    // 布局壳在 authed 时拉起同步通道；集成用例不关心通道，桩掉
    vi.spyOn(useSyncStore(), 'ensureStarted').mockImplementation(() => {})
    wrapper = mount(AppLayout, {
      global: { plugins: [getActivePinia() as Pinia, i18n, router] },
    })
    await flushPromises()
    return useUiStore(getActivePinia() as Pinia)
  }

  it('无弹层时 Ctrl+K 打开命令面板；面板打开时再按 K 不重复触发', async () => {
    const ui = await mountLayout()
    expect(bodyElement('command-palette')).toBeNull()

    window.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, cancelable: true, bubbles: true }),
    )
    await flushPromises()
    expect(bodyElement('command-palette')).not.toBeNull()
    expect(ui.commandPaletteOpen).toBe(true)

    // 面板自己是弹层：K 交给 hasOpenOverlay 判定，不再重复触发动作
    window.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, cancelable: true, bubbles: true }),
    )
    await flushPromises()
    expect(ui.commandPaletteOpen).toBe(true)
    expect(bodyElement('command-palette')).not.toBeNull()
  })

  it('已有其它弹层时 Ctrl+K 不打开面板', async () => {
    const ui = await mountLayout()
    const overlay = document.createElement('div')
    overlay.setAttribute('role', 'dialog')
    document.body.appendChild(overlay)
    try {
      window.dispatchEvent(
        new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, cancelable: true, bubbles: true }),
      )
      await flushPromises()
      expect(ui.commandPaletteOpen).toBe(false)
      expect(bodyElement('command-palette')).toBeNull()
    } finally {
      overlay.remove()
    }
  })
})
