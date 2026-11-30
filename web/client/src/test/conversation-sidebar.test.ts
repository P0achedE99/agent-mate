import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'

/* 会话接口打桩：侧栏动作应触发正确的调用 */
vi.mock('@/api/conversations', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  apiListConversations: vi.fn(),
  apiBatchDeleteConversations: vi.fn(),
  apiUpdateConversation: vi.fn(),
  apiListFolders: vi.fn(),
  apiExportConversationWord: vi.fn(),
}))
vi.mock('@/api/agents', () => ({
  apiListAgents: vi.fn(),
  apiGetAgent: vi.fn(),
  apiGenerateAgentAvatar: vi.fn(),
}))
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
  apiBatchDeleteConversations,
  apiExportConversationWord,
  apiListConversations,
  apiListFolders,
  apiUpdateConversation,
} from '@/api/conversations'
import { apiGetAgent, type Agent } from '@/api/agents'
import { ApiError } from '@/api/client'
import { toast } from 'vue-sonner'
import { useConversationsStore } from '@/stores/conversations'
import { useChatContextStore } from '@/stores/chat-context'
import { useSyncStore } from '@/stores/sync'
import { useUiStore } from '@/stores/ui'
import ConversationSidebar from '@/components/conversations/ConversationSidebar.vue'

function conversation(id: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    agentId: 'agent-1',
    agent: { id: 'agent-1', name: '内置助手', avatarFileId: null, avatarUrl: null, themeColor: null },
    title: `会话-${id}`,
    pinned: false,
    archived: false,
    folderId: null,
    variables: {},
    memoryEnabled: true,
    lastMessageAt: null,
    rollingSummaryState: { hasSummary: false, summarizedMessageCount: 0 },
    createdAt: '2026-01-01T00:00:00Z',
    updatedAt: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

async function mountSidebar(variant: 'rail' | 'drawer' = 'drawer') {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
    ],
  })
  const pinia = createPinia()
  // 触发一次导航，router.isReady 才会就绪（未安装 app 时不自动初始化）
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
  const wrapper = mount(ConversationSidebar, {
    props: { variant },
    global: { plugins: [pinia, i18n, router] },
  })
  await flushPromises()
  return { wrapper, router, pinia }
}

function bodyButton(text: string): HTMLButtonElement | undefined {
  return [...document.querySelectorAll<HTMLButtonElement>('button')].find(
    (b) => b.textContent?.trim() === text,
  )
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiListConversations).mockResolvedValue({
    list: [conversation('c-1'), conversation('c-2')],
    total: 2,
    page: 1,
    pageSize: 20,
  })
  vi.mocked(apiListFolders).mockResolvedValue([])
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('会话侧栏：搜索防抖（B5）', () => {
  it('输入停顿 300ms 后才发一次搜索请求', async () => {
    // 先挂载（真实时钟），再切标准假时钟：断言不依赖两次输入之间的真实间隔
    const { wrapper } = await mountSidebar()
    expect(apiListConversations).toHaveBeenCalledTimes(1) // 首次加载

    vi.useFakeTimers()
    const input = wrapper.find('[data-testid="conversation-search"]')
    await input.setValue('周')
    await input.setValue('周报')
    await input.setValue('周报整理')
    // 防抖期内没有请求
    expect(apiListConversations).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(350)
    expect(apiListConversations).toHaveBeenCalledTimes(2)
    expect(vi.mocked(apiListConversations).mock.calls[1]?.[0]).toMatchObject({ search: '周报整理' })

    // 清空恢复全部
    await input.setValue('')
    await vi.advanceTimersByTimeAsync(350)
    expect(vi.mocked(apiListConversations).mock.calls.at(-1)?.[0]).toMatchObject({
      search: undefined,
    })
  })
})

describe('会话侧栏：多选与批量删除（E2）', () => {
  it('勾选两个会话 → 确认对话框说明后果 → 确认后带 ids 调批量删除', async () => {
    vi.mocked(apiBatchDeleteConversations).mockResolvedValue({ deleted: 2, skipped: 0 })
    const { wrapper } = await mountSidebar()

    await wrapper.find('[data-testid="enter-selection"]').trigger('click')
    await flushPromises()

    const checkboxes = wrapper.findAll('input[type="checkbox"]')
    expect(checkboxes).toHaveLength(2)
    // 勾选逻辑挂在 click 事件上，用 trigger 走同一路径
    await checkboxes[0]!.trigger('click')
    await checkboxes[1]!.trigger('click')

    await wrapper.find('[data-testid="batch-delete-button"]').trigger('click')
    await flushPromises()

    // 确认对话框（Teleport 到 body）说明不可恢复
    expect(document.body.textContent).toContain('删除所选会话？')
    expect(document.body.textContent).toContain('选中的 2 个会话及其全部消息将被删除')

    const confirm = bodyButton('删除')
    await confirm!.click()
    await flushPromises()

    expect(apiBatchDeleteConversations).toHaveBeenCalledWith(['c-1', 'c-2'])
    // 删除后退出多选、列表刷新
    expect(wrapper.find('[data-testid="batch-delete-button"]').exists()).toBe(false)
    expect(apiListConversations).toHaveBeenCalled()
  })
})

describe('会话侧栏：置顶与归档（B5）', () => {
  it('点击归档按钮切换到归档视图，列表按 archived=true 拉取', async () => {
    const { wrapper } = await mountSidebar()
    await wrapper.find('[data-testid="archived-view-toggle"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(apiListConversations).mock.calls.at(-1)?.[0]).toMatchObject({ archived: true })
  })

  it('置顶动作调用 PATCH pinned=true', async () => {
    vi.mocked(apiUpdateConversation).mockResolvedValue(conversation('c-1', { pinned: true }))
    const { wrapper } = await mountSidebar()

    // 通过 store 直接验证动作（行内菜单在 reka-ui 浮层里，点击断言交由视图测试覆盖）
    const store = useConversationsStore()
    await store.update('c-1', { pinned: true })
    expect(apiUpdateConversation).toHaveBeenCalledWith('c-1', { pinned: true })
    void wrapper
  })
})

describe('P2 会话级记忆开关（菜单入口）', () => {
  it('菜单项「在本对话中使用记忆」：请求体 memory_enabled 同步，与右侧面板同一语义', async () => {
    vi.mocked(apiUpdateConversation).mockImplementation(
      async (id: string, patch: { memoryEnabled?: boolean }) =>
        conversation(id, { memoryEnabled: patch?.memoryEnabled ?? true }),
    )
    const { wrapper } = await mountSidebar()
    const store = useConversationsStore()
    expect(store.items.find((c) => c.id === 'c-1')?.memoryEnabled).toBe(true)

    // 取消勾选（= 本对话不使用记忆）
    await store.update('c-1', { memoryEnabled: false })
    expect(apiUpdateConversation).toHaveBeenLastCalledWith('c-1', { memoryEnabled: false })
    expect(store.items.find((c) => c.id === 'c-1')?.memoryEnabled).toBe(false)

    // 再勾选恢复（= 本对话使用记忆）
    await store.update('c-1', { memoryEnabled: true })
    expect(apiUpdateConversation).toHaveBeenLastCalledWith('c-1', { memoryEnabled: true })
    expect(store.items.find((c) => c.id === 'c-1')?.memoryEnabled).toBe(true)
    void wrapper
  })
})

describe('主对话去重：固定入口唯一（T1）', () => {
  it('列表接口返回主对话时：数据层剔除，界面只有普通会话行、无徽标', async () => {
    vi.mocked(apiListConversations).mockResolvedValue({
      list: [
        conversation('m-1', { title: '主对话', isMain: true }),
        conversation('c-1'),
        conversation('c-2'),
      ],
      total: 3,
      page: 1,
      pageSize: 20,
    })
    const { wrapper } = await mountSidebar()
    const store = useConversationsStore()
    // is_main 条目不进 store.items，总数同步扣减（主对话由固定卡片承载）
    expect(store.items.map((c) => c.id)).toEqual(['c-1', 'c-2'])
    expect(store.total).toBe(2)
    expect(store.hasMore).toBe(false)

    const rows = wrapper.findAll('[data-testid^="conversation-row-"]')
    expect(rows).toHaveLength(2)
    expect(wrapper.text()).not.toContain('会话-m-1')
    expect(wrapper.find('[data-testid="main-conversation-badge"]').exists()).toBe(false)

    // 固定卡片唯一：标题 + 副标题
    const entries = wrapper.findAll('[data-testid="main-conversation-entry"]')
    expect(entries).toHaveLength(1)
    expect(entries[0]!.text()).toContain('主对话')
    expect(entries[0]!.text()).toContain('说要做的事')
    // 与普通会话之间有「最近会话」分区标题隔开
    expect(wrapper.find('[data-testid="recent-conversations-heading"]').exists()).toBe(true)
  })

  it('分页计数剔除主对话：加载到末页后 hasMore 收敛，不再多发请求', async () => {
    // 服务端 total 含主对话：pageSize=2 时第一页是 [主对话, c-1]，第二页是 [c-2]
    vi.mocked(apiListConversations).mockImplementation(async (query) => {
      const page = query?.page ?? 1
      return page === 1
        ? {
            list: [conversation('m-1', { title: '主对话', isMain: true }), conversation('c-1')],
            total: 3,
            page: 1,
            pageSize: 20,
          }
        : { list: [conversation('c-2')], total: 3, page, pageSize: 20 }
    })
    const { wrapper } = await mountSidebar()
    const store = useConversationsStore()
    // 第一页剔除主对话后剩 1 条，接口 total 3 → 本地口径 2
    expect(store.items.map((c) => c.id)).toEqual(['c-1'])
    expect(store.total).toBe(2)
    expect(store.hasMore).toBe(true)

    await store.loadMore()
    expect(store.items.map((c) => c.id)).toEqual(['c-1', 'c-2'])
    expect(store.total).toBe(2)
    expect(store.hasMore).toBe(false)

    // 末页之后滚动加载直接短路，不再发请求
    const callsBefore = vi.mocked(apiListConversations).mock.calls.length
    await store.loadMore()
    expect(vi.mocked(apiListConversations).mock.calls.length).toBe(callsBefore)
    expect(wrapper.findAll('[data-testid^="conversation-row-"]')).toHaveLength(2)
  })

  it('只有主对话时：普通列表显示「还没有其它对话」空态，不再用通用空文案', async () => {
    vi.mocked(apiListConversations).mockResolvedValue({
      list: [conversation('m-1', { title: '主对话', isMain: true })],
      total: 1,
      page: 1,
      pageSize: 20,
    })
    const { wrapper } = await mountSidebar()
    expect(wrapper.text()).toContain('主对话在上方')
    expect(wrapper.text()).not.toContain('还没有会话，点上方')
    expect(wrapper.findAll('[data-testid^="conversation-row-"]')).toHaveLength(0)
  })

  it('正在看主对话时卡片呈选中态；切到普通会话后回到未选中态', async () => {
    vi.mocked(apiListConversations).mockResolvedValue({
      list: [conversation('m-1', { title: '主对话', isMain: true }), conversation('c-1')],
      total: 2,
      page: 1,
      pageSize: 20,
    })
    const { wrapper, router } = await mountSidebar()
    const entry = wrapper.find('[data-testid="main-conversation-entry"]')
    // 首页：未选中（中性底色描边，不再亮主色——否则与当前会话行像两个选中项）
    expect(entry.classes()).toContain('border-line')
    expect(entry.classes()).not.toContain('border-primary')
    expect(entry.attributes('aria-current')).toBeUndefined()

    await router.push('/c/m-1')
    await flushPromises()
    // 看主对话：选中态（主色描边）
    expect(entry.classes()).toContain('border-primary')
    expect(entry.attributes('aria-current')).toBe('true')

    await router.push('/c/c-1')
    await flushPromises()
    expect(entry.attributes('aria-current')).toBeUndefined()
    expect(entry.classes()).toContain('border-line')
    expect(entry.classes()).not.toContain('border-primary')
  })

  it('图标态：窄条只有会话按钮；浮层抽屉里固定卡片唯一、列表无主对话行', async () => {
    vi.mocked(apiListConversations).mockResolvedValue({
      list: [conversation('m-1', { title: '主对话', isMain: true }), conversation('c-1')],
      total: 2,
      page: 1,
      pageSize: 20,
    })
    const { wrapper } = await mountSidebar('rail')
    // 收起进入图标态
    useUiStore().sidebarCollapsed = true
    await flushPromises()

    expect(wrapper.find('[data-testid="rail-conversations-button"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="main-conversation-entry"]').exists()).toBe(false)
    expect(wrapper.findAll('[data-testid^="conversation-row-"]')).toHaveLength(0)

    // 打开浮层抽屉：里面是同一份过滤后的列表 + 一张固定卡片（与宽屏一致）
    await wrapper.find('[data-testid="rail-conversations-button"]').trigger('click')
    await flushPromises()
    expect(document.querySelectorAll('[data-testid="rail-drawer"]')).toHaveLength(1)
    expect(document.querySelectorAll('[data-testid="main-conversation-entry"]')).toHaveLength(1)
    expect(
      document.querySelectorAll('[data-testid="recent-conversations-heading"]'),
    ).toHaveLength(1)
    expect(document.querySelectorAll('[data-testid^="conversation-row-"]')).toHaveLength(1)
  })
})

/** DropdownMenu 内容经 Portal 挂到 body，从 document 上查 */
function bodyItem(selector: string): HTMLElement | null {
  return document.querySelector<HTMLElement>(selector)
}

describe('会话操作菜单：导出 Word', () => {
  beforeEach(() => {
    vi.mocked(apiExportConversationWord).mockReset()
  })

  it('菜单项渲染在「分享」附近；点击带会话发起请求并提示成功', async () => {
    vi.mocked(apiExportConversationWord).mockResolvedValue('会话-c-1.docx')
    const { wrapper } = await mountSidebar()
    await wrapper.find('[data-testid="row-menu-button"]').trigger('click')
    await flushPromises()

    const item = bodyItem('[data-testid="row-export-word-action"]')
    expect(item).not.toBeNull()
    expect(item!.textContent).toContain('导出 Word')
    // 与「分享…」同一个菜单（会话操作菜单）
    expect(document.body.textContent).toContain('分享…')

    item!.click()
    await flushPromises()
    expect(apiExportConversationWord).toHaveBeenCalledTimes(1)
    expect(vi.mocked(apiExportConversationWord).mock.calls[0]?.[0]).toMatchObject({
      id: 'c-1',
      title: '会话-c-1',
    })
    expect(toast.success).toHaveBeenCalledWith('已导出「会话-c-1.docx」')
  })

  it('请求期间菜单项显示进行中且菜单保持打开，完成后收起菜单', async () => {
    let resolve!: (name: string) => void
    vi.mocked(apiExportConversationWord).mockImplementation(
      () =>
        new Promise<string>((r) => {
          resolve = r
        }),
    )
    const { wrapper } = await mountSidebar()
    await wrapper.find('[data-testid="row-menu-button"]').trigger('click')
    await flushPromises()
    bodyItem('[data-testid="row-export-word-action"]')!.click()
    await flushPromises()

    // 进行中：菜单没关，文案切到「导出中…」
    const busy = bodyItem('[data-testid="row-export-word-action"]')
    expect(busy).not.toBeNull()
    expect(busy!.textContent).toContain('导出中…')

    resolve('done.docx')
    await flushPromises()
    // 完成后菜单收起，成功提示带文件名
    expect(bodyItem('[data-testid="row-export-word-action"]')).toBeNull()
    expect(toast.success).toHaveBeenCalledWith('已导出「done.docx」')
  })

  it('失败时给后端中文说明的 toast，不误报成功', async () => {
    vi.mocked(apiExportConversationWord).mockRejectedValue(
      new ApiError('导出文档生成失败，请稍后重试或减少会话内容', 500, '11526', true),
    )
    const { wrapper } = await mountSidebar()
    await wrapper.find('[data-testid="row-menu-button"]').trigger('click')
    await flushPromises()
    bodyItem('[data-testid="row-export-word-action"]')!.click()
    await flushPromises()
    expect(toast.error).toHaveBeenCalledWith('导出文档生成失败，请稍后重试或减少会话内容')
    expect(toast.success).not.toHaveBeenCalled()
  })
})

/** 生成中的会话不可分享（P2-4）：固化规则跳过生成中的消息，分享会永久缺最后一条回答 */
describe('会话操作菜单：生成中禁用分享（P2-4）', () => {
  it('当前会话正在生成回复时分享项禁用并带悬停说明，生成结束后恢复', async () => {
    const { wrapper, pinia } = await mountSidebar()
    const chatContext = useChatContextStore(pinia)
    chatContext.setConversation(conversation('c-1'))
    chatContext.setMeta(4, true)
    await wrapper.find('[data-testid="row-menu-button"]').trigger('click')
    await flushPromises()

    const share = document.querySelector<HTMLElement>('[data-testid="row-share-action"]')
    expect(share).not.toBeNull()
    expect(share!.hasAttribute('data-disabled')).toBe(true)
    expect(share!.getAttribute('title')).toContain('等智能体回复完再分享')

    // 生成结束后恢复可用，悬停说明撤掉
    chatContext.setMeta(5, false)
    await flushPromises()
    const restored = document.querySelector<HTMLElement>('[data-testid="row-share-action"]')
    expect(restored!.hasAttribute('data-disabled')).toBe(false)
    expect(restored!.getAttribute('title')).toBeNull()
  })

  it('生成中的是其它会话时不拦截本行的分享', async () => {
    const { wrapper, pinia } = await mountSidebar()
    const chatContext = useChatContextStore(pinia)
    chatContext.setConversation(conversation('c-2'))
    chatContext.setMeta(4, true)
    await wrapper.find('[data-testid="row-menu-button"]').trigger('click')
    await flushPromises()
    // 行内菜单是 c-1 的：c-2 正在生成不影响 c-1 可分享
    const share = document.querySelector<HTMLElement>('[data-testid="row-share-action"]')
    expect(share!.hasAttribute('data-disabled')).toBe(false)
  })

  it('选中禁用项不会打开分享对话框；禁用原因常显可读（触屏/读屏）', async () => {
    const { wrapper, pinia } = await mountSidebar()
    const chatContext = useChatContextStore(pinia)
    chatContext.setConversation(conversation('c-1'))
    chatContext.setMeta(4, true)
    await wrapper.find('[data-testid="row-menu-button"]').trigger('click')
    await flushPromises()

    const share = document.querySelector<HTMLElement>('[data-testid="row-share-action"]')
    expect(share!.hasAttribute('data-disabled')).toBe(true)
    // 常显的原因说明在菜单项里：不依赖 hover 的 title
    expect(document.querySelector('[data-testid="row-share-blocked-hint"]')?.textContent).toContain(
      '等智能体回复完再分享',
    )

    // 点击禁用项不触发 select：分享对话框不开
    share!.click()
    await flushPromises()
    expect(document.querySelector('[data-testid="share-loading"]')).toBeNull()
    expect(document.body.textContent).not.toContain('分享这个对话')
  })
})

/** 会话行行首的智能体视觉（头像 / 空心圆环），与安卓端抽屉会话行同口径 */
describe('会话行：智能体头像与主题色', () => {
  it('有头像：渲染图片并带主题色描边，不出现空心圆环', async () => {
    vi.mocked(apiListConversations).mockResolvedValue({
      list: [
        conversation('c-1', {
          agent: {
            id: 'agent-1',
            name: '内置助手',
            avatarFileId: 'f-1',
            avatarUrl: 'https://cdn.example.com/a.png',
            themeColor: '#34d399',
          },
        }),
      ],
      total: 1,
      page: 1,
      pageSize: 20,
    })
    const { wrapper } = await mountSidebar()
    const row = wrapper.find('[data-testid="conversation-row-c-1"]')
    const img = row.find('img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('https://cdn.example.com/a.png')
    // 描边样式挂在包裹 span 上
    expect(img.element.parentElement?.getAttribute('style') ?? '').toContain('#34d399')
    expect(row.find('[data-testid="agent-avatar-ring"]').exists()).toBe(false)
  })

  it('无头像但有主题色：空心主题色圆环（无图片、不占名字位置）', async () => {
    vi.mocked(apiListConversations).mockResolvedValue({
      list: [
        conversation('c-1', {
          agent: {
            id: 'agent-1',
            name: '内置助手',
            avatarFileId: null,
            avatarUrl: null,
            themeColor: '#34d399',
          },
        }),
      ],
      total: 1,
      page: 1,
      pageSize: 20,
    })
    const { wrapper } = await mountSidebar()
    const row = wrapper.find('[data-testid="conversation-row-c-1"]')
    const ring = row.find('[data-testid="agent-avatar-ring"]')
    expect(ring.exists()).toBe(true)
    expect(row.find('img').exists()).toBe(false)
    expect(ring.attributes('style') ?? '').toContain('#34d399')
  })

  it('都没有：不占位（无图片无圆环），标题照常显示', async () => {
    const { wrapper } = await mountSidebar()
    const row = wrapper.find('[data-testid="conversation-row-c-1"]')
    expect(row.find('img').exists()).toBe(false)
    expect(row.find('[data-testid="agent-avatar-ring"]').exists()).toBe(false)
    expect(row.text()).toContain('会话-c-1')
  })

  it('conversation.updated 到达：会话行的头像与主题色在原 DOM 节点上就地换新', async () => {
    const { wrapper } = await mountSidebar()
    const before = wrapper.find('[data-testid="conversation-row-c-1"]').element
    const store = useConversationsStore()
    store.applySyncEvent({
      conversation_id: 'c-1',
      action: 'updated',
      conversation: {
        id: 'c-1',
        agent_id: 'agent-1',
        agent: {
          id: 'agent-1',
          name: '内置助手',
          avatar_file_id: 'f-9',
          avatar_url: 'https://cdn.example.com/new.png',
          theme_color: '#34d399',
        },
        title: '会话-c-1',
        pinned: false,
        archived: false,
        folder_id: null,
        created_at: '2026-01-01T00:00:00Z',
        updated_at: '2026-01-02T00:00:00Z',
      },
    })
    await flushPromises()

    // 同一 DOM 节点（v-for key 复用），头像与主题色就地换上
    const row = wrapper.find('[data-testid="conversation-row-c-1"]')
    expect(row.element).toBe(before)
    const img = row.find('img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('https://cdn.example.com/new.png')
    expect(img.element.parentElement?.getAttribute('style') ?? '').toContain('#34d399')
  })

  it('agent.updated 到达：绑定该智能体的会话行重新拉取摘要并就地刷新', async () => {
    vi.mocked(apiGetAgent).mockResolvedValue({
      id: 'agent-1',
      name: '内置助手',
      avatarFileId: 'f-1',
      avatarUrl: 'https://cdn.example.com/fresh.png',
      themeColor: '#f59e0b',
    } as unknown as Agent)
    const { wrapper } = await mountSidebar()
    const store = useSyncStore()
    store.handleEvent({ event: 'agent.updated', data: { agent_id: 'agent-1' } } as never)
    await flushPromises()

    expect(apiGetAgent).toHaveBeenCalledWith('agent-1')
    // 两行都绑定 agent-1：摘要一起换新
    for (const id of ['c-1', 'c-2']) {
      const img = wrapper.find(`[data-testid="conversation-row-${id}"] img`)
      expect(img.exists()).toBe(true)
      expect(img.attributes('src')).toBe('https://cdn.example.com/fresh.png')
      expect(img.element.parentElement?.getAttribute('style') ?? '').toContain('#f59e0b')
    }
  })

  it('agent.updated 拉取失败（如已删除）时静默：行保持原样', async () => {
    vi.mocked(apiGetAgent).mockRejectedValue(new Error('gone'))
    const { wrapper } = await mountSidebar()
    const store = useSyncStore()
    store.handleEvent({ event: 'agent.updated', data: { agent_id: 'agent-1' } } as never)
    await flushPromises()
    expect(wrapper.find('[data-testid="conversation-row-c-1"] img').exists()).toBe(false)
    expect(wrapper.find('[data-testid="conversation-row-c-1"]').text()).toContain('会话-c-1')
  })
})

describe('行内「…」菜单按钮（界面验收 D2）', () => {
  it('「…」按钮在行本体（锚点）之外：左键打开菜单且不触发会话导航', async () => {
    const { wrapper, router } = await mountSidebar()
    const row = wrapper.find('[data-testid="conversation-row-c-1"]')

    // 结构钉住：按钮是行本体的兄弟节点，不再嵌在 <a> 里（嵌套交互元素 +
    // 锚点默认导航是 D2 的根因）；行本体仍是通往会话的链接
    const anchor = row.find('a')
    expect(anchor.exists()).toBe(true)
    expect(anchor.attributes('href')).toBe('/c/c-1')
    expect(anchor.find('[data-testid="row-menu-button"]').exists()).toBe(false)
    expect(row.find('[data-testid="row-menu-button"]').exists()).toBe(true)

    // 左键「…」：打开菜单，路由不动
    await row.find('[data-testid="row-menu-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="row-menu-trigger"]').exists()).toBe(true)
    expect(router.currentRoute.value.path).toBe('/')
    wrapper.unmount()
  })

  it('「…」是原生 button（type=button）：键盘 Enter/空格可激活打开菜单', async () => {
    const { wrapper } = await mountSidebar()
    const button = wrapper.find('[data-testid="conversation-row-c-1"] [data-testid="row-menu-button"]')
    expect(button.element.tagName).toBe('BUTTON')
    expect(button.attributes('type')).toBe('button')

    // 原生 button 的 Enter/空格激活最终表现为 click：菜单打开
    await button.trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="row-menu-trigger"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('右键行本体仍打开行内菜单（行为不变）', async () => {
    const { wrapper } = await mountSidebar()
    await wrapper.find('[data-testid="conversation-row-c-1"] a').trigger('contextmenu')
    await flushPromises()
    expect(wrapper.find('[data-testid="row-menu-trigger"]').exists()).toBe(true)
    wrapper.unmount()
  })
})
