import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, getActivePinia, setActivePinia, type Pinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { defineComponent, h, onMounted, onUnmounted } from 'vue'

/**
 * 布局壳 RouterView 的 key（审查 P1-1 第 2 部分）：
 * - 会话路由（/c/）保留完整路径：查询参数一变仍重挂载（切换会话不复用
 *   旧实例的流式状态是原有意图，予以保留）；
 * - 非会话路由（知识库等）只用 path：筛选/搜索/页码写进查询参数后
 *   不再整页重挂载（搜索框丢焦点、翻页重复请求、闪整页骨架）。
 */

// 布局壳的重型子组件与布局无关，桩掉避免牵扯会话/智能体数据
vi.mock('@/components/layout/SideNav.vue', () => ({ default: { template: '<nav data-testid="sidenav-stub" />' } }))
vi.mock('@/components/layout/TopBar.vue', () => ({ default: { template: '<header data-testid="topbar-stub" />' } }))
vi.mock('@/components/layout/ContextPanel.vue', () => ({ default: { template: '<aside data-testid="context-stub" />' } }))
vi.mock('@/components/layout/ShortcutsDialog.vue', () => ({ default: { template: '<div />' } }))

import AppLayout from '@/layouts/AppLayout.vue'
import { useAuthStore } from '@/stores/auth'
import { useSyncStore } from '@/stores/sync'

/** 记录每个路由组件被挂载/卸载的次数：查询参数变化是否重挂载就看它 */
const mounted: Record<string, number> = {}

function countingPage(name: string) {
  return defineComponent({
    setup() {
      onMounted(() => {
        mounted[name] = (mounted[name] ?? 0) + 1
      })
      onUnmounted(() => {
        mounted[`unmounted:${name}`] = (mounted[`unmounted:${name}`] ?? 0) + 1
      })
      return () => h('div', { 'data-testid': `page-${name}` }, name)
    },
  })
}

let wrapper: VueWrapper | null = null
let router: Router

async function mountLayout(initial: string) {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', component: countingPage('home') },
      { path: '/c/:id', name: 'conversation', component: countingPage('conversation') },
      { path: '/knowledge', name: 'knowledge', component: countingPage('knowledge') },
      { path: '/knowledge/:kbId', name: 'knowledge-detail', component: countingPage('knowledge-detail') },
    ],
  })
  await router.push(initial)
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  const auth = useAuthStore()
  auth.status = 'authed'
  // 布局壳会在 authed 时拉起同步通道；布局用例不关心通道，桩掉避免真实连接
  vi.spyOn(useSyncStore(), 'ensureStarted').mockImplementation(() => {})
  // 必须复用当前活动的 pinia：新建实例会让上面设置的登录态落空
  const pinia = getActivePinia() as Pinia
  wrapper = mount(AppLayout, {
    global: { plugins: [pinia, i18n, router] },
  })
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  setActivePinia(createPinia())
  for (const key of Object.keys(mounted)) delete mounted[key]
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  document.body.innerHTML = ''
})

describe('布局壳 RouterView 的 key', () => {
  it('会话路由查询参数变化仍重挂载，知识库路由查询参数变化不重挂载', async () => {
    await mountLayout('/knowledge')
    expect(mounted.knowledge).toBe(1)

    // 知识库列表：搜索、页码写进查询参数，不应整页重建
    await router.push({ path: '/knowledge', query: { q: '手册' } })
    await flushPromises()
    await router.push({ path: '/knowledge', query: { q: '手册', page: '2' } })
    await flushPromises()
    expect(mounted.knowledge).toBe(1)

    // 进入知识库详情：path 变了，正常挂载一次
    await router.push('/knowledge/kb-1')
    await flushPromises()
    expect(mounted['knowledge-detail']).toBe(1)
    // 详情页切换文档页签（查询参数变化）也不重挂载
    await router.push({ path: '/knowledge/kb-1', query: { tab: 'search' } })
    await flushPromises()
    expect(mounted['knowledge-detail']).toBe(1)

    // 会话路由保留完整路径：查询参数一变就重挂载（原有意图）
    await router.push('/c/c-1')
    await flushPromises()
    expect(mounted.conversation).toBe(1)
    await router.push({ path: '/c/c-1', query: { at: 'm-9' } })
    await flushPromises()
    expect(mounted.conversation).toBe(2)
    // 会话之间切换（path 变化）同样重挂载
    await router.push('/c/c-2')
    await flushPromises()
    expect(mounted.conversation).toBe(3)
    // 整个过程中知识库页面没有再被挂载过
    expect(mounted.knowledge).toBe(1)
    expect(mounted['knowledge-detail']).toBe(1)
  })
})
