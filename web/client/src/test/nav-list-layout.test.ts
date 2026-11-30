import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, type Pinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import zhCN from '@/locales/zh-CN'

import NavList from '@/components/layout/NavList.vue'

/**
 * NavList 的布局结构（矮窗口防重叠修复）：
 * - 「新对话」入口与「最近会话」标题固定在底部滚动容器（nav-lower）之外，不被压缩；
 * - 功能 + 设置收在同一个可滚动容器（nav-lower）里，容器带内部滚动类
 *   （min-h-0 + overflow-y-auto + max-h-[50%]）；
 * - 会话列表组件（conversation-sidebar）在 nav-lower 之前，占上方剩余空间。
 * jsdom 没有真实布局引擎，这里只断言 DOM 结构与类名，不做任何布局计算断言。
 */

async function mountNav(variant: 'rail' | 'drawer'): Promise<{
  wrapper: VueWrapper
  pinia: Pinia
  router: Router
}> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      // 启动页（原 /）：「新对话」入口的落点
      { path: '/new', name: 'new-chat', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
      // 其余入口（/agents 等）在这个测试里没有对应路由，兜底避免 RouterLink 解析警告
      { path: '/:pathMatch(.*)*', name: 'fallback', component: { template: '<div />' } },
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
  const wrapper = mount(NavList, {
    props: { variant },
    global: { plugins: [pinia, i18n, router] },
  })
  await flushPromises()
  return { wrapper, pinia, router }
}

beforeEach(() => {
  document.body.innerHTML = ''
  // 会话列表挂载时会拉列表与文件夹，给个空数据信封即可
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
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

/** 三条结构断言，rail / drawer 两种变体共用 */
async function assertStructure(variant: 'rail' | 'drawer') {
  const { wrapper } = await mountNav(variant)

  // 底部容器存在，且带有内部滚动类：可收缩、自然高度封顶一半、放不下自己滚
  const lower = wrapper.find('[data-testid="nav-lower"]')
  expect(lower.exists()).toBe(true)
  expect(lower.classes()).toContain('overflow-y-auto')
  expect(lower.classes()).toContain('min-h-0')
  expect(lower.classes()).toContain('max-h-[50%]')

  const lowerEl = lower.element

  // 「新对话」入口与「最近会话」标题在滚动容器之外（不会被卷走也不会被压缩结构覆盖）
  const newChatLink = wrapper
    .findAll('a')
    .find((a) => a.attributes('title') === zhCN.nav.newChat)
  expect(newChatLink).toBeDefined()
  expect(lowerEl.contains(newChatLink!.element)).toBe(false)

  const conversationsTitle = wrapper
    .findAll('p')
    .find((p) => p.text() === zhCN.nav.conversations)
  expect(conversationsTitle).toBeDefined()
  expect(lowerEl.contains(conversationsTitle!.element)).toBe(false)

  // 「功能」「设置」标题与设置入口都在 nav-lower 容器里
  const featuresTitle = wrapper.findAll('p').find((p) => p.text() === zhCN.nav.features)
  const settingsTitle = wrapper.findAll('p').find((p) => p.text() === zhCN.nav.settingsSection)
  expect(featuresTitle).toBeDefined()
  expect(settingsTitle).toBeDefined()
  expect(lowerEl.contains(featuresTitle!.element)).toBe(true)
  expect(lowerEl.contains(settingsTitle!.element)).toBe(true)
  const settingsLink = wrapper
    .findAll('a')
    .find((a) => a.attributes('title') === zhCN.nav.settings)
  expect(settingsLink).toBeDefined()
  expect(lowerEl.contains(settingsLink!.element)).toBe(true)

  // 会话列表组件在 nav-lower 之前（上方区域先于底部区域）
  const sidebar = wrapper.find('[data-testid="conversation-sidebar"]')
  expect(sidebar.exists()).toBe(true)
  const position = sidebar.element.compareDocumentPosition(lowerEl)
  expect(position & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()

  // nav 根节点带溢出裁切兜底
  expect(wrapper.find('nav').classes()).toContain('overflow-hidden')
  expect(wrapper.find('nav').classes()).toContain('min-h-0')
  void wrapper
}

describe('NavList 布局结构（矮窗口防重叠）', () => {
  it('宽屏展开态（rail）：上部固定区 / 会话列表 / 底部滚动容器的顺序与类名正确', async () => {
    await assertStructure('rail')
  })

  it('窄屏抽屉（drawer）：同一套结构，底部容器同样存在且内部滚动', async () => {
    await assertStructure('drawer')
  })
})

describe('「新对话」入口', () => {
  it('指向 /new 启动页（/ 现在直接进主对话），且停留在启动页时高亮', async () => {
    const { wrapper, router } = await mountNav('rail')
    const link = wrapper.findAll('a').find((a) => a.attributes('title') === zhCN.nav.newChat)
    expect(link).toBeDefined()
    expect(link!.attributes('href')).toBe('/new')

    await router.push('/new')
    await flushPromises()
    const active = wrapper.findAll('a').find((a) => a.attributes('title') === zhCN.nav.newChat)
    expect(active!.classes()).toContain('text-primary')
    expect(active!.classes()).toContain('bg-primary-soft')
  })
})
