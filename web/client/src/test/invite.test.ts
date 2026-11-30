import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { envelope, installFetchStub, jsonResponse, errorEnvelope, type FetchStub } from './helpers'
import { useAuthStore } from '@/stores/auth'

/** 邀请制：强制改密状态机、11109 跳转、管理员页操作、注册入口移除 */

vi.mock('@/api/admin', () => ({
  apiListAdminUsers: vi.fn(),
  apiCreateAdminUser: vi.fn(),
  apiResetAdminUserPassword: vi.fn(),
  apiUpdateAdminUser: vi.fn(),
}))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

import {
  apiCreateAdminUser,
  apiListAdminUsers,
  apiResetAdminUserPassword,
  apiUpdateAdminUser,
} from '@/api/admin'
import { toast } from 'vue-sonner'
import { apiRequest } from '@/api/client'
import ForceChangePasswordView from '@/views/ForceChangePasswordView.vue'
import LoginView from '@/views/LoginView.vue'
import { apiGetCurrentUser } from '@/api/users'
import zhCN from '@/locales/zh-CN'
import AdminUsersView from '@/views/AdminUsersView.vue'

let stub: FetchStub

/** 本文件挂过的组件实例：路由是单例，旧 app 必须随用例结束卸载 */
const mountedWrappers: ReturnType<typeof mount>[] = []

function loginStub(over: Record<string, unknown> = {}) {
  stub.on('POST', '/auth/login', () =>
    envelope({
      token: {
        access_token: 'access-1',
        refresh_token: null,
        token_type: 'Bearer',
        access_token_expires_in: 7200,
        refresh_token_expires_in: 2592000,
      },
      user: {
        id: 'u-1',
        email: 'u@example.com',
        nickname: '小明',
        avatar_file_id: null,
        role: 'user',
        status: 'active',
        must_change_password: false,
        created_at: '2026-01-01T00:00:00Z',
        ...over,
      },
    }),
  )
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  localStorage.clear()
})

afterEach(() => {
  for (const w of mountedWrappers.splice(0)) w.unmount()
  stub.restore()
  vi.useRealTimers()
})

describe('强制改密状态机（邀请制）', () => {
  it('登录响应带 must_change_password 时进入强制状态', async () => {
    const auth = useAuthStore()
    loginStub({ must_change_password: true })
    await auth.login({
      email: 'u@example.com',
      password: 'password-8',
      deviceName: 'x',
      platform: 'web',
    })
    expect(auth.mustChangePassword).toBe(true)
    expect(auth.user?.mustChangePassword).toBe(true)
  })

  it('整页改密：前端校验长度与一致性；成功后解除状态并可进入原页面', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const auth = useAuthStore()
    loginStub({ must_change_password: true })
    await auth.login({
      email: 'u@example.com',
      password: 'initial-pw',
      deviceName: 'x',
      platform: 'web',
    })
    stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/first-password', name: 'first-password', component: ForceChangePasswordView },
        { path: '/', name: 'home', component: { template: '<div />' } },
      ],
    })
    await router.push({ name: 'first-password', query: { redirect: '/' } })
    await router.isReady()
    const i18n = createI18n({
      legacy: false,
      locale: 'zh-CN',
      fallbackLocale: 'zh-CN',
      missingWarn: false,
      fallbackWarn: false,
      messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
    })
    const wrapper = mount(ForceChangePasswordView, {
      global: { plugins: [pinia, i18n, router], stubs: { ConversationSidebar: true } },
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    // 一致性校验
    await wrapper.find('[data-testid="fp-current"]').setValue('initial-pw')
    await wrapper.find('[data-testid="fp-next"]').setValue('newpassword-8')
    await wrapper.find('[data-testid="fp-confirm"]').setValue('newpassword-9')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).toContain('两次输入的密码不一致')

    // 长度校验
    await wrapper.find('[data-testid="fp-next"]').setValue('短密码')
    await wrapper.find('[data-testid="fp-confirm"]').setValue('短密码')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).toContain('新密码至少 8 位')

    // 成功：调改密接口，解除状态并按 redirect 进入
    stub.on('PUT', '/users/me/password', () => envelope(null))
    stub.on('GET', '/users/me', () =>
      envelope({
        id: 'u-1',
        email: 'u@example.com',
        nickname: '小明',
        avatar_file_id: null,
        role: 'user',
        status: 'active',
        must_change_password: false,
        created_at: '2026-01-01T00:00:00Z',
      }),
    )
    await wrapper.find('[data-testid="fp-next"]').setValue('newpassword-8')
    await wrapper.find('[data-testid="fp-confirm"]').setValue('newpassword-8')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(auth.mustChangePassword).toBe(false)
    expect(auth.status).toBe('authed')
    expect(router.currentRoute.value.path).toBe('/')
  })

  it('403 且业务码 11109：触发统一跳转回调（client 钩子）', async () => {
    stub.restore()
    const onPasswordChangeRequired = vi.fn()
    stub = installFetchStub({ onPasswordChangeRequired: () => onPasswordChangeRequired() })
    stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
    stub.on('GET', '/users/me', () =>
      jsonResponse(errorEnvelope(11109, '请先设置新密码后再使用'), 403),
    )

    await expect(apiGetCurrentUser()).rejects.toMatchObject({ status: 403, code: '11109' })
    expect(onPasswordChangeRequired).toHaveBeenCalledTimes(1)
  })

  it('公开（anonymous）请求 403/11109：豁免改密钩子，不打扰匿名访客', async () => {
    stub.restore()
    const onPasswordChangeRequired = vi.fn()
    stub = installFetchStub({ onPasswordChangeRequired: () => onPasswordChangeRequired() })
    stub.on('GET', '/shares/tok-x', () =>
      jsonResponse(errorEnvelope(11109, '请先设置新密码后再使用'), 403),
    )

    await expect(
      apiRequest('/shares/tok-x', { anonymous: true, skipAuthRefresh: true }),
    ).rejects.toMatchObject({ status: 403, code: '11109' })
    expect(onPasswordChangeRequired).not.toHaveBeenCalled()

    // 对照：同一业务码走正常（带登录态）路径仍触发钩子
    stub.on('GET', '/users/me', () =>
      jsonResponse(errorEnvelope(11109, '请先设置新密码后再使用'), 403),
    )
    await expect(apiGetCurrentUser()).rejects.toMatchObject({ status: 403, code: '11109' })
    expect(onPasswordChangeRequired).toHaveBeenCalledTimes(1)
  })

  it('刷新恢复路径行为不变：启动取到待改密用户仍被送往改密页', async () => {
    document.body.innerHTML = ''
    localStorage.setItem('am.session', '1')
    stub.on('POST', '/auth/token/refresh', () =>
      envelope({
        access_token: 'access-1',
        refresh_token: null,
        token_type: 'Bearer',
        access_token_expires_in: 7200,
        refresh_token_expires_in: 2592000,
      }),
    )
    stub.on('GET', '/users/me', () =>
      envelope({
        id: 'u-1',
        email: 'u@example.com',
        nickname: '小明',
        avatar_file_id: null,
        role: 'user',
        status: 'active',
        must_change_password: true,
        created_at: '2026-01-01T00:00:00Z',
      }),
    )
    const auth = useAuthStore()
    const router = (await import('@/router')).default
    await auth.bootstrap()
    await flushPromises()

    expect(auth.mustChangePassword).toBe(true)
    expect(router.currentRoute.value.name).toBe('first-password')
  })
})

describe('直接登录的改密拦截（守卫 + 登录页分流）', () => {
  /** 用真实路由表与守卫走完「提交登录 → 落页」的完整链路 */
  async function mountLoginAt(initial: string) {
    document.body.innerHTML = ''
    const pinia = createPinia()
    setActivePinia(pinia)
    const auth = useAuthStore()
    vi.spyOn(auth, 'bootstrap').mockResolvedValue()
    const router = (await import('@/router')).default
    await router.push(initial)
    await router.isReady()
    // 预热路由懒加载组件：测试环境里由组件事件触发的导航发起的首次
    // 动态 import 会悬挂不返回，先在测试侧加载让导航直接命中缓存
    await Promise.all([
      import('@/layouts/AppLayout.vue'),
      import('@/views/HomeView.vue'),
      import('@/views/AgentsView.vue'),
    ])
    const i18n = createI18n({
      legacy: false,
      locale: 'zh-CN',
      fallbackLocale: 'zh-CN',
      missingWarn: false,
      fallbackWarn: false,
      messages: { 'zh-CN': zhCN },
    })
    const wrapper = mount(LoginView, { global: { plugins: [pinia, i18n, router] } })
    mountedWrappers.push(wrapper)
    return { wrapper, auth, router }
  }

  async function submitLoginForm(wrapper: Awaited<ReturnType<typeof mountLoginAt>>['wrapper']) {
    await wrapper.find('input#email').setValue('u@example.com')
    await wrapper.find('input[type="password"]').setValue('password-8')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
  }

  it('待改密用户直接登录：不落首页，直接到改密页并带原 redirect', async () => {
    loginStub({ must_change_password: true })
    const { wrapper, router } = await mountLoginAt('/login?redirect=/c/c-9')
    await submitLoginForm(wrapper)

    expect(router.currentRoute.value.name).toBe('first-password')
    expect(router.currentRoute.value.query.redirect).toBe('/c/c-9')
  })

  it('普通用户直接登录：仍按 redirect 落到原页面', async () => {
    loginStub({ must_change_password: false })
    const { wrapper, router } = await mountLoginAt('/login?redirect=/agents')
    await submitLoginForm(wrapper)

    expect(router.currentRoute.value.path).toBe('/agents')
  })

  it('守卫兜底：已登录且待改密时访问任何受保护页都被送回改密页', async () => {
    document.body.innerHTML = ''
    const pinia = createPinia()
    setActivePinia(pinia)
    const auth = useAuthStore()
    vi.spyOn(auth, 'bootstrap').mockResolvedValue()
    auth.user = {
      id: 'u-1',
      email: 'u@example.com',
      nickname: '小明',
      avatarFileId: null,
      role: 'user',
      status: 'active',
      mustChangePassword: true,
      createdAt: '2026-01-01T00:00:00Z',
    }
    auth.status = 'authed'
    auth.mustChangePassword = true
    const router = (await import('@/router')).default
    await router.push('/')
    await router.isReady()
    await router.push('/agents')

    expect(router.currentRoute.value.name).toBe('first-password')
    expect(router.currentRoute.value.query.redirect).toBe('/agents')

    // 改密页本身可停留
    await router.push('/first-password')
    expect(router.currentRoute.value.name).toBe('first-password')
  })

  it('守卫不影响普通用户：已登录且无需改密时正常浏览', async () => {
    document.body.innerHTML = ''
    const pinia = createPinia()
    setActivePinia(pinia)
    const auth = useAuthStore()
    vi.spyOn(auth, 'bootstrap').mockResolvedValue()
    auth.user = {
      id: 'u-1',
      email: 'u@example.com',
      nickname: '小明',
      avatarFileId: null,
      role: 'user',
      status: 'active',
      mustChangePassword: false,
      createdAt: '2026-01-01T00:00:00Z',
    }
    auth.status = 'authed'
    const router = (await import('@/router')).default
    await router.push('/')
    await router.isReady()
    await router.push('/agents')

    expect(router.currentRoute.value.name).toBe('agents')
  })
})

describe('管理员页（邀请制）', () => {
  const ADMIN = {
    id: 'u-admin',
    email: 'admin@example.com',
    nickname: '管理员',
    avatarFileId: null,
    role: 'admin' as const,
    status: 'active' as const,
    mustChangePassword: false,
    createdAt: '2026-01-01T00:00:00Z',
    lastLoginAt: null,
  }
  const MEMBER = {
    id: 'u-2',
    email: 'member@example.com',
    nickname: '成员',
    avatarFileId: null,
    role: 'user' as const,
    status: 'active' as const,
    mustChangePassword: true,
    createdAt: '2026-01-02T00:00:00Z',
    lastLoginAt: '2026-01-03T00:00:00Z',
  }

  function mountAdmin(loginAsSelf = false) {
    document.body.innerHTML = ''
    const pinia = createPinia()
    setActivePinia(pinia)
    if (loginAsSelf) {
      // 当前登录的管理员正是列表里的 u-admin：验证自己那一行不出现自操作入口
      const auth = useAuthStore()
      auth.user = {
        id: 'u-admin',
        email: 'admin@example.com',
        nickname: '管理员',
        avatarFileId: null,
        role: 'admin',
        status: 'active',
        mustChangePassword: false,
        createdAt: '2026-01-01T00:00:00Z',
      }
    }
    const wrapper = mount(AdminUsersView, {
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
        ],
      },
    })
    mountedWrappers.push(wrapper)
    return wrapper
  }

  beforeEach(() => {
    vi.mocked(apiListAdminUsers).mockResolvedValue({
      list: [ADMIN, MEMBER],
      total: 2,
      page: 1,
      pageSize: 20,
    })
  })

  afterEach(() => vi.clearAllMocks())

  it('列表展示邮箱、角色、状态、待改密码与最近登录', async () => {
    const wrapper = await mountAdmin()
    await flushPromises()
    const text = wrapper.text()
    expect(text).toContain('admin@example.com')
    expect(text).toContain('member@example.com')
    expect(text).toContain('管理员')
    expect(text).toContain('已启用')
    expect(text).toContain('待改密码')
    expect(text).toContain('最近登录')
  })

  it('新建用户成功后弹窗展示一次性初始密码，并带只显示一次的提示', async () => {
    vi.mocked(apiCreateAdminUser).mockResolvedValue({
      user: { ...MEMBER, id: 'u-new', email: 'new@example.com' },
      initialPassword: 'Init-Pass-2026',
    })
    const wrapper = await mountAdmin()
    await flushPromises()

    await wrapper.find('[data-testid="admin-create"]').trigger('click')
    await flushPromises()
    const email = document.body.querySelector<HTMLInputElement>(
      '[data-testid="admin-create-email"]',
    )!
    email.value = 'new@example.com'
    email.dispatchEvent(new Event('input', { bubbles: true }))
    const nickname = document.body.querySelector<HTMLInputElement>(
      '[data-testid="admin-create-nickname"]',
    )!
    nickname.value = '新人'
    nickname.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    await [...document.querySelectorAll('button')]
      .find((b) => b.getAttribute('data-testid') === 'admin-create-submit')!
      .click()
    await flushPromises()

    expect(apiCreateAdminUser).toHaveBeenCalledWith({
      email: 'new@example.com',
      nickname: '新人',
      role: 'user',
    })
    const value = document.body.querySelector<HTMLInputElement>(
      '[data-testid="initial-password-value"]',
    )!
    expect(value.value).toBe('Init-Pass-2026')
    expect(document.body.textContent).toContain('只显示这一次')
  })

  it('新建邮箱已存在（409）时原样展示后端说明', async () => {
    vi.mocked(apiCreateAdminUser).mockRejectedValue(
      new (await import('@/api/client')).ApiError('该邮箱已存在', 409, '11201'),
    )
    const wrapper = await mountAdmin()
    await flushPromises()
    await wrapper.find('[data-testid="admin-create"]').trigger('click')
    await flushPromises()
    const email = document.body.querySelector<HTMLInputElement>(
      '[data-testid="admin-create-email"]',
    )!
    email.value = 'dup@example.com'
    email.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    await [...document.querySelectorAll('button')]
      .find((b) => b.getAttribute('data-testid') === 'admin-create-submit')!
      .click()
    await flushPromises()
    expect(document.body.textContent).toContain('该邮箱已存在')
  })

  it('重置密码：二次确认后调用接口并展示新的初始密码', async () => {
    vi.mocked(apiResetAdminUserPassword).mockResolvedValue({ initialPassword: 'New-Pass-777' })
    const wrapper = await mountAdmin()
    await flushPromises()

    await wrapper.find(`[data-testid="admin-reset-u-2"]`).trigger('click')
    await flushPromises()
    // 二次确认说明所有设备会被下线
    expect(document.body.textContent).toContain('所有设备会被下线')
    await [...document.querySelectorAll('button')]
      .find((b) => b.textContent?.trim() === '重置并展示新密码')!
      .click()
    await flushPromises()

    expect(apiResetAdminUserPassword).toHaveBeenCalledWith('u-2')
    const value = document.body.querySelector<HTMLInputElement>(
      '[data-testid="initial-password-value"]',
    )!
    expect(value.value).toBe('New-Pass-777')
  })

  it('停用：二次确认说明设备会被下线，确认后调用 PATCH status=disabled', async () => {
    vi.mocked(apiUpdateAdminUser).mockResolvedValue({ ...MEMBER, status: 'disabled' })
    const wrapper = await mountAdmin()
    await flushPromises()

    await wrapper.find('[data-testid="admin-status-u-2"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('所有设备会被下线')
    await [...document.querySelectorAll('button')]
      .find((b) => b.getAttribute('data-testid') === 'status-confirm')!
      .click()
    await flushPromises()

    expect(apiUpdateAdminUser).toHaveBeenCalledWith('u-2', { status: 'disabled' })
  })

  it('修改用户 422（不能修改自己）时原样展示后端说明', async () => {
    vi.mocked(apiUpdateAdminUser).mockRejectedValue(
      new (await import('@/api/client')).ApiError('不能修改自己的角色或状态', 422, '11203'),
    )
    const wrapper = await mountAdmin()
    await flushPromises()

    await wrapper.find('[data-testid="admin-edit-u-2"]').trigger('click')
    await flushPromises()
    const nickname = document.body.querySelector<HTMLInputElement>(
      '[data-testid="admin-edit-nickname"]',
    )!
    nickname.value = '改名'
    nickname.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    await [...document.querySelectorAll('button')]
      .find((b) => b.getAttribute('data-testid') === 'admin-edit-submit')!
      .click()
    await flushPromises()
    expect(document.body.textContent).toContain('不能修改自己的角色或状态')
  })

  it('管理员自己那一行不显示「重置密码」「停用」，并带当前登录徽标', async () => {
    const wrapper = await mountAdmin(true)
    await flushPromises()

    expect(wrapper.find('[data-testid="admin-reset-u-admin"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="admin-status-u-admin"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('当前登录')
    // 其他用户行不受影响
    expect(wrapper.find('[data-testid="admin-reset-u-2"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="admin-status-u-2"]').exists()).toBe(true)
  })

  it('重置自己密码的 422（11114）给出看得懂的提示', async () => {
    // 自己那一行按钮已隐藏，这里直接在他人行上模拟后端 11114 的兜底路径
    vi.mocked(apiResetAdminUserPassword).mockRejectedValue(
      new (await import('@/api/client')).ApiError(
        '不能重置自己的密码，请使用修改密码功能',
        422,
        '11114',
      ),
    )
    const wrapper = await mountAdmin()
    await flushPromises()

    await wrapper.find('[data-testid="admin-reset-u-2"]').trigger('click')
    await flushPromises()
    await [...document.querySelectorAll('button')]
      .find((b) => b.textContent?.trim() === '重置并展示新密码')!
      .click()
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining('不能重置自己'))
  })
})

describe('注册入口移除（邀请制）', () => {
  it('路由表中不再有 /register', async () => {
    const router = (await import('@/router')).default
    // 兜底路由接管：落到 not-found，说明没有专门的注册路由
    expect(router.resolve('/register').name).toBe('not-found')
  })
})

describe('管理员路由守卫（邀请制）', () => {
  it('非 admin 访问 /admin/users 被送回首页（首页即主对话，落到 /c/<主对话>）', async () => {
    document.body.innerHTML = ''
    const pinia = createPinia()
    setActivePinia(pinia)
    const auth = useAuthStore()
    vi.spyOn(auth, 'bootstrap').mockResolvedValue()
    auth.user = {
      id: 'u-1',
      email: 'a@b.c',
      nickname: '普通',
      avatarFileId: null,
      role: 'user',
      status: 'active',
      mustChangePassword: false,
      createdAt: '2026-01-01T00:00:00Z',
    }
    auth.status = 'authed'
    // 首页现在会取或建主对话后重定向进去：给桩固定 ID，断言落点
    stub.on('GET', '/conversations/main', () =>
      envelope({
        id: 'main-1',
        agent_id: 'agent-1',
        agent: {
          id: 'agent-1',
          name: '通用助手',
          avatar_file_id: null,
          avatar_url: null,
          theme_color: null,
        },
        title: '主对话',
        pinned: false,
        archived: false,
        is_main: true,
        folder_id: null,
        variables: {},
        memory_enabled: true,
        last_message_at: null,
        rolling_summary_state: { has_summary: false, summarized_message_count: 0 },
        created_at: '2026-01-01T00:00:00Z',
        updated_at: '2026-01-01T00:00:00Z',
      }),
    )
    const router = (await import('@/router')).default
    await router.push('/')
    await router.isReady()
    await router.push('/admin/users')
    expect(router.currentRoute.value.fullPath).toBe('/c/main-1')
  })

  it('admin 可以停留在 /admin/users', async () => {
    document.body.innerHTML = ''
    const pinia = createPinia()
    setActivePinia(pinia)
    const auth = useAuthStore()
    vi.spyOn(auth, 'bootstrap').mockResolvedValue()
    auth.user = {
      id: 'u-1',
      email: 'a@b.c',
      nickname: '管理员',
      avatarFileId: null,
      role: 'admin',
      status: 'active',
      mustChangePassword: false,
      createdAt: '2026-01-01T00:00:00Z',
    }
    auth.status = 'authed'
    const router = (await import('@/router')).default
    await router.push('/')
    await router.isReady()
    await router.push('/admin/users')
    expect(router.currentRoute.value.path).toBe('/admin/users')
  })
})
