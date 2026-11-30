import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia, type Pinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { UserProfile } from '@/api/auth'

import NavList from '@/components/layout/NavList.vue'
import { useAuthStore } from '@/stores/auth'

/**
 * 侧栏「管理员」分区：仅 admin 角色渲染（标题 + 用户管理 / 系统设置 /
 * 运行监控三个入口）；普通用户与未登录用户完全看不到这个分区。
 */

const ADMIN_USER: UserProfile = {
  id: 'u-admin',
  email: 'admin@example.com',
  nickname: '管理员',
  avatarFileId: null,
  role: 'admin',
  status: 'active',
  mustChangePassword: false,
  createdAt: '2026-01-01T00:00:00Z',
}

const NORMAL_USER: UserProfile = { ...ADMIN_USER, id: 'u-1', email: 'u@example.com', role: 'user' }

async function mountNav(): Promise<{ wrapper: ReturnType<typeof mount>; pinia: Pinia; router: Router }> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
      // 其余入口在这个测试里没有对应路由，兜底避免 RouterLink 解析警告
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
  setActivePinia(pinia)
  const wrapper = mount(NavList, {
    props: { variant: 'rail' },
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

describe('侧栏管理员分区', () => {
  it('管理员看到标题与三个入口：用户管理 / 系统设置 / 运行监控', async () => {
    const { wrapper, pinia } = await mountNav()
    useAuthStore(pinia).setUser(ADMIN_USER)
    await flushPromises()

    expect(wrapper.find('[data-testid="nav-admin-section"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="nav-admin-adminUsers"]').text()).toContain('用户管理')
    expect(wrapper.find('[data-testid="nav-admin-adminProviders"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="nav-admin-adminSettings"]').text()).toContain('系统设置')
    expect(wrapper.find('[data-testid="nav-admin-adminSettings"]').attributes('href')).toBe(
      '/admin/settings',
    )
    expect(wrapper.find('[data-testid="nav-admin-adminMonitor"]').text()).toContain('运行监控')
    expect(wrapper.find('[data-testid="nav-admin-adminMonitor"]').attributes('href')).toBe(
      '/admin/monitor',
    )
  })

  it('普通用户看不到管理员分区（标题与四个入口都不渲染）', async () => {
    const { wrapper, pinia } = await mountNav()
    useAuthStore(pinia).setUser(NORMAL_USER)
    await flushPromises()

    expect(wrapper.find('[data-testid="nav-admin-section"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="nav-admin-adminUsers"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="nav-admin-adminSettings"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="nav-admin-adminMonitor"]').exists()).toBe(false)
    // 「设置」分区本身还在
    expect(wrapper.text()).toContain('设置')
  })

  it('未登录（user 为空）时不渲染管理员分区', async () => {
    const { wrapper } = await mountNav()
    await flushPromises()

    expect(wrapper.find('[data-testid="nav-admin-section"]').exists()).toBe(false)
  })

  it('角色从管理员变成普通用户后分区消失（响应式，无需重新挂载）', async () => {
    const { wrapper, pinia } = await mountNav()
    useAuthStore(pinia).setUser(ADMIN_USER)
    await flushPromises()
    expect(wrapper.find('[data-testid="nav-admin-section"]').exists()).toBe(true)

    useAuthStore(pinia).setUser(NORMAL_USER)
    await flushPromises()
    expect(wrapper.find('[data-testid="nav-admin-section"]').exists()).toBe(false)
  })
})
