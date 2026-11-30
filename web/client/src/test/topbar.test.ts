import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import TopBar from '@/components/layout/TopBar.vue'
import { useInboxStore } from '@/stores/inbox'
import { useThemeStore } from '@/stores/theme'
import { useUiStore } from '@/stores/ui'

/**
 * 顶栏通知铃铛（M4 起角标与侧栏「收件箱」入口共用 /inbox/summary 一份摘要）：
 * 验证挂载补拉摘要、角标 99+ 封顶、aria-label 可读口径、点击进通知中心。
 * 右侧操作按钮抽到 TopBarActions 后，这里同时验证：对话路由下整个顶栏不渲染、
 * 其它路由照常、抽出的四个按钮行为不变。
 * 只读挂载 TopBar.vue，不改它。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub
let wrapper: VueWrapper | null = null
let router: Router

async function mountTopBar(path = '/', pinia = createPinia()) {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
      { path: '/notifications', name: 'notifications', component: { template: '<div />' } },
      // 与真实路由同口径：meta.title 是文案键，顶栏据此显示页面名
      {
        path: '/settings',
        name: 'settings',
        component: { template: '<div />' },
        meta: { title: 'settings.nav.account' },
      },
    ],
  })
  await router.push(path)
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(TopBar, {
    global: { plugins: [pinia, i18n, router] },
  })
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stub.on('GET', '/inbox/summary', () =>
    envelope({
      unread: 5,
      open_total: 3,
      open_confirms: 1,
      open_reminders: 2,
      by_kind: { reminder: 2, confirm: 1 },
    }),
  )
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
  document.body.innerHTML = ''
})

describe('顶栏通知铃铛', () => {
  it('挂载时补拉收件箱摘要（ensureLoaded），角标与 store 一致', async () => {
    const view = await mountTopBar()
    expect(stub.calls.some((c) => c.url.includes('/inbox/summary'))).toBe(true)
    expect(useInboxStore().summary.unread).toBe(5)
    expect(view.find('[data-testid="topbar-notifications-badge"]').text()).toBe('5')
  })

  it('角标 99+ 封顶：超过 99 条只显示 99+，aria-label 仍带完整数字', async () => {
    const view = await mountTopBar()
    useInboxStore().summary.unread = 120
    await flushPromises()
    expect(view.find('[data-testid="topbar-notifications-badge"]').text()).toBe('99+')
    expect(view.find('[data-testid="topbar-notifications"]').attributes('aria-label')).toBe(
      '有 120 条未读通知',
    )
  })

  it('无未读：不渲染角标，aria-label 落到「通知」', async () => {
    const view = await mountTopBar()
    useInboxStore().summary.unread = 0
    await flushPromises()
    expect(view.find('[data-testid="topbar-notifications-badge"]').exists()).toBe(false)
    expect(view.find('[data-testid="topbar-notifications"]').attributes('aria-label')).toBe('通知')
  })

  it('点击铃铛跳转通知中心', async () => {
    const view = await mountTopBar()
    await view.find('[data-testid="topbar-notifications"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/notifications')
  })
})

describe('顶栏按路由显隐', () => {
  it('对话路由下整个顶栏不渲染（会话名由会话头部唯一展示）', async () => {
    const view = await mountTopBar('/c/c-1')
    expect(view.find('header').exists()).toBe(false)
    expect(view.findAll('button')).toHaveLength(0)
    expect(view.find('[data-testid="topbar-notifications"]').exists()).toBe(false)
  })

  it('其它路由照常渲染顶栏', async () => {
    const view = await mountTopBar('/')
    expect(view.find('header').exists()).toBe(true)
    expect(view.find('[data-testid="topbar-notifications"]').exists()).toBe(true)
  })

  it('顶栏标题：路由 meta.title 的文案键优先于应用名（界面验收）', async () => {
    // 带 meta.title 的路由显示页面名（settings.nav.account → 账号）
    const view = await mountTopBar('/settings')
    expect(view.text()).toContain('账号')
    // 无 meta.title 的路由回落应用名
    const home = await mountTopBar('/')
    expect(home.text()).toContain('AgentMate')
  })
})

describe('抽出的操作按钮（TopBarActions）行为不变', () => {
  it('主题按钮一键切换明暗', async () => {
    // 组件用挂载传入的 pinia：先建好并激活同一份，再设初始亮色
    const pinia = createPinia()
    setActivePinia(pinia)
    useThemeStore().setMode('light')
    const view = await mountTopBar('/', pinia)
    const button = view.findAll('button').find((b) => b.attributes('aria-label') === '切换为深色')
    expect(button).toBeTruthy()
    await button!.trigger('click')
    expect(useThemeStore().resolved).toBe('dark')
  })

  it('快捷键帮助按钮打开帮助弹窗，上下文面板按钮切换开关态', async () => {
    const view = await mountTopBar()
    const ui = useUiStore()
    expect(ui.shortcutsHelpOpen).toBe(false)
    await view.find('[data-testid="shortcuts-help-button"]').trigger('click')
    expect(ui.shortcutsHelpOpen).toBe(true)

    const context = view.findAll('button').find((b) => b.attributes('aria-label') === '上下文面板')
    expect(context).toBeTruthy()
    const before = ui.contextPanelOpen
    expect(context!.attributes('aria-pressed')).toBe(String(before))
    await context!.trigger('click')
    expect(ui.contextPanelOpen).toBe(!before)
  })
})
