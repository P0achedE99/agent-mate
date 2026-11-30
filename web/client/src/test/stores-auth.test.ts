import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import router from '@/router'
import { toast } from 'vue-sonner'
import type { RouteLocationNormalizedLoaded } from 'vue-router'

// 启动流程失败会弹全局提示：测试里换成 spy，断言文案且不真弹层
vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() } }))

let stub: FetchStub

/** 登录接口的标准响应（web 登录：refresh_token 为 null，刷新令牌走 Cookie） */
function loginResponse() {
  return envelope({
    token: {
      access_token: 'access-1',
      refresh_token: null,
      token_type: 'Bearer',
      access_token_expires_in: 7200,
      refresh_token_expires_in: 2592000,
    },
    user: {
      id: 'u-1',
      email: 'user@example.com',
      nickname: '小明',
      avatar_file_id: null,
      role: 'user',
      status: 'active',
      created_at: '2026-01-01T00:00:00Z',
    },
  })
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  localStorage.clear()
})

afterEach(() => {
  stub.restore()
  vi.restoreAllMocks()
})

/** 受保护路由 / 公开路由（分享页）的最小锚点：公开判定只看 matched 的 meta */
const protectedRoute = {
  matched: [{ meta: { requiresAuth: true } }],
} as unknown as RouteLocationNormalizedLoaded
const publicRoute = { matched: [{ meta: {} }] } as unknown as RouteLocationNormalizedLoaded

describe('登录态', () => {
  it('登录成功：请求带邮箱/密码/设备名/平台，令牌与用户落入登录态', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const auth = useAuthStore()

    stub.on('POST', '/auth/login', () => loginResponse())
    const session = await auth.login({
      email: 'user@example.com',
      password: 'password-8',
      deviceName: 'Chrome 130 · Windows',
      platform: 'web',
    })

    expect(session.user.nickname).toBe('小明')
    expect(auth.isAuthenticated).toBe(true)
    expect(stub.getTokens().accessToken).toBe('access-1')
    // 刷新令牌不落本地：只留非敏感会话标记
    expect(localStorage.getItem('am.session')).toBe('1')
    expect(localStorage.getItem('am.refresh')).toBeNull()
    expect(localStorage.getItem('am.refresh_expires_at')).toBeNull()

    const call = stub.calls[0]
    expect(call.url).toBe('/api/v1/auth/login')
    expect(call.method).toBe('POST')
    expect(call.body).toEqual({
      email: 'user@example.com',
      password: 'password-8',
      device_name: 'Chrome 130 · Windows',
      platform: 'web',
    })
  })

  it('登录失败：抛出后端 message，不进入登录态', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const auth = useAuthStore()

    stub.on('POST', '/auth/login', () => jsonResponse(errorEnvelope(11103, '邮箱或密码错误'), 401))

    await expect(
      auth.login({
        email: 'user@example.com',
        password: 'wrong-pass',
        deviceName: 'x',
        platform: 'web',
      }),
    ).rejects.toThrow('邮箱或密码错误')
    expect(auth.isAuthenticated).toBe(false)
    expect(stub.getTokens().accessToken).toBeNull()
  })

  it('启动时刷新成功：恢复登录态并取当前用户', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    // 有会话标记（服务端下发过刷新 Cookie）
    localStorage.setItem('am.session', '1')

    stub.on('POST', '/auth/token/refresh', () =>
      envelope({
        access_token: 'access-new',
        refresh_token: null,
        access_token_expires_in: 7200,
        refresh_token_expires_in: 2592000,
      }),
    )
    stub.on('GET', '/users/me', () =>
      envelope({
        id: 'u-1',
        email: 'user@example.com',
        nickname: '小明',
        avatar_file_id: null,
        role: 'user',
        status: 'active',
        created_at: '2026-01-01T00:00:00Z',
      }),
    )

    const auth = useAuthStore()
    await auth.bootstrap()

    expect(auth.isAuthenticated).toBe(true)
    expect(auth.user?.nickname).toBe('小明')
    expect(stub.getTokens().accessToken).toBe('access-new')
    // 刷新请求不带请求体令牌（靠 Cookie）
    const refreshCall = stub.calls.find((c) => c.url.endsWith('/auth/token/refresh'))
    expect(refreshCall?.body).toEqual({})
  })

  it('启动时刷新失效：清理凭证（含会话标记）进入游客态', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    localStorage.setItem('am.session', '1')

    stub.on('POST', '/auth/token/refresh', () =>
      jsonResponse(errorEnvelope(40102, '登录已过期，请重新登录'), 401),
    )

    const auth = useAuthStore()
    await auth.bootstrap()

    expect(auth.isAuthenticated).toBe(false)
    expect(auth.user).toBeNull()
    expect(stub.getTokens().accessToken).toBeNull()
    expect(localStorage.getItem('am.session')).toBeNull()
  })

  it('没有会话标记：直接进入游客态，不发起刷新', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const auth = useAuthStore()
    await auth.bootstrap()
    expect(auth.isAuthenticated).toBe(false)
    expect(stub.calls).toHaveLength(0)
  })

  it('启动续期确定性失败且在受保护页：提示登录已过期并回登录页', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    localStorage.setItem('am.session', '1')
    stub.on('POST', '/auth/token/refresh', () =>
      jsonResponse(errorEnvelope(40102, '登录已过期，请重新登录'), 401),
    )
    const push = vi.spyOn(router, 'push').mockResolvedValue(undefined)

    const auth = useAuthStore()
    await auth.bootstrap(protectedRoute)

    expect(auth.status).toBe('guest')
    expect(auth.isAuthenticated).toBe(false)
    expect(toast.error).toHaveBeenCalledWith('登录已过期，请重新登录')
    expect(push).toHaveBeenCalledWith({ name: 'login' })
  })

  it('启动续期确定性失败但在公开页（分享页等）：不打扰访客，不弹提示不跳登录', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    localStorage.setItem('am.session', '1')
    stub.on('POST', '/auth/token/refresh', () =>
      jsonResponse(errorEnvelope(40102, '登录已过期，请重新登录'), 401),
    )
    const push = vi.spyOn(router, 'push').mockResolvedValue(undefined)

    const auth = useAuthStore()
    await auth.bootstrap(publicRoute)

    // 本地登录态照常清理（游客态），但对访客零打扰
    expect(auth.status).toBe('guest')
    expect(toast.error).not.toHaveBeenCalled()
    expect(push).not.toHaveBeenCalled()
  })

  it('启动确认游客态时清掉全部草稿（启动失败时 user 为空，按用户清不到）', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const { saveDraft, loadDraft } = await import('@/lib/chat/draft-store')
    // 上个会话留下的任意用户草稿
    saveDraft('u1', 'c-1', { text: '残留草稿', attachments: [] })
    saveDraft('u2', 'c-2', { text: '另一个人的', attachments: [] })

    const auth = useAuthStore()
    await auth.bootstrap() // 无会话标记 → 游客态

    expect(auth.status).toBe('guest')
    expect(loadDraft('u1', 'c-1')).toBeNull()
    expect(loadDraft('u2', 'c-2')).toBeNull()
  })

  it('resetToGuest 在 user 为空（如启动失败归类）时也清掉全部草稿', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const { saveDraft, loadDraft } = await import('@/lib/chat/draft-store')
    saveDraft('u9', 'c-9', { text: '无主草稿', attachments: [] })

    const auth = useAuthStore()
    auth.user = null
    auth.resetToGuest()

    expect(loadDraft('u9', 'c-9')).toBeNull()
  })

  it('登出：先调接口吊销刷新令牌，再清理本地登录态', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const auth = useAuthStore()

    stub.on('POST', '/auth/login', () => loginResponse())
    stub.on('POST', '/auth/logout', () => envelope(null))
    await auth.login({
      email: 'user@example.com',
      password: 'password-8',
      deviceName: 'x',
      platform: 'web',
    })

    await auth.logout()
    expect(auth.isAuthenticated).toBe(false)
    expect(stub.getTokens().accessToken).toBeNull()
    // 登出后本地会话标记一并清除（刷新 Cookie 由服务端在登出响应里清掉）
    expect(localStorage.getItem('am.session')).toBeNull()

    // 登录后有一条异步补记设备的 GET /auth/devices（D3），登出调用按 URL 找
    const logoutCall = stub.calls.find((call) => call.url.endsWith('/auth/logout'))
    expect(logoutCall).toBeTruthy()
    expect(logoutCall!.method).toBe('POST')
    expect(logoutCall!.body).toBeUndefined()
  })

  it('登出接口失败（令牌已失效）也照常清理本地状态', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const auth = useAuthStore()

    stub.on('POST', '/auth/login', () => loginResponse())
    stub.on('POST', '/auth/logout', () => jsonResponse(errorEnvelope(10002, '请先登录'), 401))
    await auth.login({
      email: 'user@example.com',
      password: 'password-8',
      deviceName: 'x',
      platform: 'web',
    })

    await auth.logout()
    expect(auth.isAuthenticated).toBe(false)
    expect(stub.getTokens().accessToken).toBeNull()
  })
})
