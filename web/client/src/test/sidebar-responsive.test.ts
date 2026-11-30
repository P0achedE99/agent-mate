import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import { setMediaQueryResult } from './setup'

import ConversationSidebar from '@/components/conversations/ConversationSidebar.vue'
import TopBar from '@/components/layout/TopBar.vue'
import { handleShortcutEvent } from '@/lib/shortcuts'
import { useUiStore } from '@/stores/ui'

/**
 * 侧栏响应式（W3）：
 * - 宽屏收起：窄条只有「会话」按钮，点击弹出浮层抽屉（含搜索），Esc 关闭；
 * - 中屏（768–1279）：图标态同样走浮层抽屉；收起/展开按钮不应出现（CSS 断点，
 *   jsdom 验证不了，见报告）；
 * - 顶栏展开按钮：仅宽屏 + 收起态显示，点击即展开。
 * jsdom 能验证的是渲染条件与交互逻辑；像素/滚动条只能浏览器里看。
 */

async function mountWith(
  component: Parameters<typeof mount>[0],
  wide = true,
  props: Record<string, unknown> = {},
) {
  setMediaQueryResult('(min-width: 1280px)', wide)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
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
  const pinia = createPinia()
  const wrapper = mount(component, {
    props: props as never,
    global: { plugins: [pinia, i18n, router] },
  })
  mountedWrappers.push(wrapper)
  await flushPromises()
  return { wrapper, pinia }
}

const mountedWrappers: ReturnType<typeof mount>[] = []

beforeEach(() => {
  document.body.innerHTML = ''
  vi.stubGlobal(
    'fetch',
    vi.fn(
      async () =>
        new Response(
          JSON.stringify({
            code: 0,
            message: 'ok',
            data: { list: [], total: 0, page: 1, page_size: 20 },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        ),
    ),
  )
})

afterEach(() => {
  // 卸载组件：Teleport 残留与 document 级监听必须随组件清理，
  // 否则上一个用例的浮层会留在 body 里干扰下一个用例
  for (const wrapper of mountedWrappers.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('侧栏图标态的浮层抽屉', () => {
  it('宽屏收起：窄条只有「会话」按钮，不渲染搜索框与操作按钮', async () => {
    const { wrapper, pinia } = await mountWith(ConversationSidebar, true, { variant: 'rail' })
    const ui = useUiStore(pinia)
    ui.sidebarCollapsed = true
    await flushPromises()

    expect(wrapper.find('[data-testid="rail-conversations-button"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="conversation-search"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="archived-view-toggle"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="enter-selection"]').exists()).toBe(false)
  })

  it('点击「会话」按钮打开浮层抽屉，抽屉里有搜索框与会话列表工具', async () => {
    const { wrapper, pinia } = await mountWith(ConversationSidebar, true, { variant: 'rail' })
    const ui = useUiStore(pinia)
    ui.sidebarCollapsed = true
    await flushPromises()

    await wrapper.find('[data-testid="rail-conversations-button"]').trigger('click')
    await flushPromises()

    const drawer = document.body.querySelector('[data-testid="rail-drawer"]')
    expect(drawer).not.toBeNull()
    expect(document.body.querySelector('[data-testid="rail-drawer-overlay"]')).not.toBeNull()
    // 抽屉里是完整列表（drawer 变体）：搜索框、归档切换、多选入口都在
    expect(drawer!.querySelector('[data-testid="conversation-search"]')).not.toBeNull()
    expect(drawer!.querySelector('[data-testid="archived-view-toggle"]')).not.toBeNull()
    expect(drawer!.querySelector('[data-testid="enter-selection"]')).not.toBeNull()
  })

  it('按 Esc 关闭抽屉', async () => {
    const { wrapper, pinia } = await mountWith(ConversationSidebar, true, { variant: 'rail' })
    const ui = useUiStore(pinia)
    ui.sidebarCollapsed = true
    await flushPromises()

    await wrapper.find('[data-testid="rail-conversations-button"]').trigger('click')
    await flushPromises()
    expect(document.body.querySelector('[data-testid="rail-drawer"]')).not.toBeNull()

    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(document.body.querySelector('[data-testid="rail-drawer"]')).toBeNull()
  })

  it('P1：抽屉的 Esc 处理拦截事件，不再让 window 上的全局处理器顺手停止生成', async () => {
    const { wrapper, pinia } = await mountWith(ConversationSidebar, true, { variant: 'rail' })
    const ui = useUiStore(pinia)
    ui.sidebarCollapsed = true
    await flushPromises()

    // 模拟布局壳：生成中 + 全局快捷键挂 window（document 上的抽屉监听先触发）
    const stopGeneration = vi.fn()
    const windowListener = (event: KeyboardEvent) =>
      handleShortcutEvent(event, {
        isAuthenticated: () => true,
        isGenerating: () => true,
        isNavDrawerOpen: () => ui.sidebarMobileOpen,
        newChat: () => {},
        openCommandPalette: () => {},
        openAgentSwitcher: () => {},
        stopGeneration,
        openShortcutsHelp: () => {},
      })
    window.addEventListener('keydown', windowListener)
    try {
      await wrapper.find('[data-testid="rail-conversations-button"]').trigger('click')
      await flushPromises()
      expect(document.body.querySelector('[data-testid="rail-drawer"]')).not.toBeNull()

      const event = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
      // 与真实路径一致：抽屉监听在 document，先关抽屉并拦截；window 只收到被拦截的事件
      document.dispatchEvent(event)
      await flushPromises()

      expect(document.body.querySelector('[data-testid="rail-drawer"]')).toBeNull()
      expect(stopGeneration).not.toHaveBeenCalled()
    } finally {
      window.removeEventListener('keydown', windowListener)
    }
  })

  it('P3：图标态解除时抽屉复位，Esc 不再被残留监听吞掉', async () => {
    const { wrapper, pinia } = await mountWith(ConversationSidebar, true, { variant: 'rail' })
    const ui = useUiStore(pinia)
    ui.sidebarCollapsed = true
    await flushPromises()

    await wrapper.find('[data-testid="rail-conversations-button"]').trigger('click')
    await flushPromises()
    expect(document.body.querySelector('[data-testid="rail-drawer"]')).not.toBeNull()

    // 收起被取消（等价于窗口拉宽出图标态）：抽屉随 iconMode 复位，
    // document 上的 Esc 监听必须随之移除
    ui.sidebarCollapsed = false
    await flushPromises()
    expect(document.body.querySelector('[data-testid="rail-drawer"]')).toBeNull()

    const stopGeneration = vi.fn()
    const windowListener = (event: KeyboardEvent) =>
      handleShortcutEvent(event, {
        isAuthenticated: () => true,
        isGenerating: () => true,
        isNavDrawerOpen: () => ui.sidebarMobileOpen,
        newChat: () => {},
        openCommandPalette: () => {},
        openAgentSwitcher: () => {},
        stopGeneration,
        openShortcutsHelp: () => {},
      })
    window.addEventListener('keydown', windowListener)
    try {
      // 监听若还残留，会先吞掉 Esc（preventDefault），window 上的处理器对
      // defaultPrevented 事件直接让位——stopGeneration 就是 0 次
      const event = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
      document.dispatchEvent(event)
      expect(stopGeneration).toHaveBeenCalledTimes(1)
    } finally {
      window.removeEventListener('keydown', windowListener)
    }
  })

  it('抽屉里的搜索框可用（输入触发防抖后的请求）', async () => {
    const { wrapper, pinia } = await mountWith(ConversationSidebar, true, { variant: 'rail' })
    const ui = useUiStore(pinia)
    ui.sidebarCollapsed = true
    await flushPromises()

    await wrapper.find('[data-testid="rail-conversations-button"]').trigger('click')
    await flushPromises()
    const input = document.body.querySelector<HTMLInputElement>(
      '[data-testid="rail-drawer"] [data-testid="conversation-search"]',
    )
    expect(input).not.toBeNull()

    const fetchMock = vi.mocked(globalThis.fetch)
    input!.value = '旅行'
    input!.dispatchEvent(new Event('input', { bubbles: true }))
    await new Promise((resolve) => setTimeout(resolve, 400))
    expect(fetchMock.mock.calls.length).toBeGreaterThan(0)
    const searched = fetchMock.mock.calls.some(
      (call) =>
        String(call[0]).includes('search=') && String(call[0]).includes(encodeURIComponent('旅行')),
    )
    expect(searched).toBe(true)
  })

  it('未收起（宽屏展开态）时不显示「会话」按钮，列表正常渲染', async () => {
    const { wrapper } = await mountWith(ConversationSidebar, true, { variant: 'rail' })
    expect(wrapper.find('[data-testid="rail-conversations-button"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="conversation-search"]').exists()).toBe(true)
  })
})

describe('顶栏的展开侧栏入口', () => {
  it('宽屏 + 收起态显示展开按钮，点击后展开且按钮消失', async () => {
    const { wrapper, pinia } = await mountWith(TopBar, true)
    const ui = useUiStore(pinia)
    ui.sidebarCollapsed = true
    await flushPromises()

    const button = wrapper.find('[data-testid="topbar-expand-sidebar"]')
    expect(button.exists()).toBe(true)
    expect(button.attributes('aria-label')).toBe('展开侧栏')

    await button.trigger('click')
    expect(ui.sidebarCollapsed).toBe(false)
    await flushPromises()
    expect(wrapper.find('[data-testid="topbar-expand-sidebar"]').exists()).toBe(false)
  })

  it('非宽屏不显示展开按钮（中屏图标态不误导）', async () => {
    const { wrapper, pinia } = await mountWith(TopBar, false)
    const ui = useUiStore(pinia)
    ui.sidebarCollapsed = true
    await flushPromises()
    expect(wrapper.find('[data-testid="topbar-expand-sidebar"]').exists()).toBe(false)
  })
})
