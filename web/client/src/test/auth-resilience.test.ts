import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import { ApiError } from '@/api/client'

/**
 * 登录态韧性（编排者补充项）：
 * - 只有刷新接口明确 401（令牌无效/过期/吊销/重放）或 403（账号停用/注销）
 *   才清会话进游客态；
 * - 网络错误 / 5xx / 429 等暂时性失败：保留会话，进入 reconnecting 态，
 *   自动指数退避重试，恢复后回到已登录；期间不调 onUnauthorized；
 * - 运行期的 401 单飞续期同样区分：暂时性失败不登出，原请求以可重试错误结束。
 */

let stub: FetchStub

function userEnvelope() {
  return envelope({
    id: 'u-1',
    email: 'user@example.com',
    nickname: '小明',
    avatar_file_id: null,
    role: 'user',
    status: 'active',
    created_at: '2026-01-01T00:00:00Z',
  })
}

function refreshEnvelope() {
  return envelope({
    access_token: 'access-new',
    refresh_token: null,
    access_token_expires_in: 7200,
    refresh_token_expires_in: 2592000,
  })
}

/** Cookie 化后的「已有会话」：刷新令牌在前端已无落盘形态 */
function seedSession() {
  localStorage.setItem('am.session', '1')
}

/** 刷新接口的可切换桩：refreshOk=false 时按指定方式失败 */
function installRefreshStub(mode: 'ok' | '500' | '429' | '401' | 'network') {
  stub.on('POST', '/auth/token/refresh', () => {
    if (mode === 'ok') return refreshEnvelope()
    if (mode === '500') return jsonResponse(errorEnvelope(50000, '内部错误'), 500)
    if (mode === '429') return jsonResponse(errorEnvelope(42901, '请求过于频繁'), 429)
    if (mode === '401') return jsonResponse(errorEnvelope(40102, '登录已过期，请重新登录'), 401)
    throw new TypeError('fetch failed: network down')
  })
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  localStorage.clear()
})

afterEach(() => {
  stub.restore()
  vi.useRealTimers()
})

describe('启动续期的失败分类', () => {
  it('刷新明确 401（令牌失效/重放）：清令牌进游客态，不保留刷新令牌', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    seedSession()
    installRefreshStub('401')

    const auth = useAuthStore()
    await auth.bootstrap()

    expect(auth.status).toBe('guest')
    expect(auth.isAuthenticated).toBe(false)
    expect(stub.getTokens()).toEqual({ accessToken: null })
    expect(localStorage.getItem('am.session')).toBeNull()
  })

  it('刷新 500：保留会话进重连态；服务恢复后自动重试成功回到已登录', async () => {
    vi.useFakeTimers()
    const { useAuthStore } = await import('@/stores/auth')
    seedSession()

    let refreshOk = false
    stub.on('POST', '/auth/token/refresh', () =>
      refreshOk ? refreshEnvelope() : jsonResponse(errorEnvelope(50000, '内部错误'), 500),
    )
    stub.on('GET', '/users/me', () => userEnvelope())

    const auth = useAuthStore()
    const booting = auth.bootstrap()
    await vi.advanceTimersByTimeAsync(0)
    await booting

    // 不登出：会话标记还在，状态是重连中，且没有触发登录页跳转
    expect(auth.status).toBe('reconnecting')
    expect(auth.isAuthenticated).toBe(false)
    expect(stub.getTokens().accessToken).toBeNull()
    expect(localStorage.getItem('am.session')).toBe('1')
    expect(stub.unauthorizedCount).toBe(0)

    // 服务恢复：退避定时器（首次 1s）触发自动重试，回到已登录
    refreshOk = true
    await vi.advanceTimersByTimeAsync(2000)
    expect(auth.status).toBe('authed')
    expect(auth.user?.nickname).toBe('小明')
    expect(stub.getTokens().accessToken).toBe('access-new')
  })

  it('刷新 429 / 网络错误：同样保留令牌进重连态', async () => {
    for (const mode of ['429', 'network'] as const) {
      vi.useFakeTimers()
      const { useAuthStore } = await import('@/stores/auth')
      seedSession()
      installRefreshStub(mode)

      const auth = useAuthStore()
      const booting = auth.bootstrap()
      await vi.advanceTimersByTimeAsync(0)
      await booting

      expect(auth.status).toBe('reconnecting')
      expect(localStorage.getItem('am.session')).toBe('1')
      expect(stub.getTokens().accessToken).toBeNull()
      expect(stub.unauthorizedCount).toBe(0)
      auth.stopReconnectTimer()
      vi.useRealTimers()
      setActivePinia(createPinia())
      stub = installFetchStub()
      localStorage.clear()
    }
  })

  it('续期成功但取当前用户失败：不登出，重试后恢复已登录', async () => {
    vi.useFakeTimers()
    const { useAuthStore } = await import('@/stores/auth')
    seedSession()
    installRefreshStub('ok')
    let meOk = false
    stub.on('GET', '/users/me', () =>
      meOk ? userEnvelope() : jsonResponse(errorEnvelope(50000, '内部错误'), 500),
    )

    const auth = useAuthStore()
    const booting = auth.bootstrap()
    await vi.advanceTimersByTimeAsync(0)
    await booting

    expect(auth.status).toBe('reconnecting')
    // 刷新已成功：访问令牌已更新且保留
    expect(stub.getTokens().accessToken).toBe('access-new')

    meOk = true
    await vi.advanceTimersByTimeAsync(9000)
    expect(auth.status).toBe('authed')
  })

  it('手动重试按钮：reconnect() 立即重试并恢复', async () => {
    vi.useFakeTimers()
    const { useAuthStore } = await import('@/stores/auth')
    seedSession()

    let refreshOk = false
    stub.on('POST', '/auth/token/refresh', () =>
      refreshOk ? refreshEnvelope() : jsonResponse(errorEnvelope(50000, '内部错误'), 500),
    )
    stub.on('GET', '/users/me', () => userEnvelope())

    const auth = useAuthStore()
    const booting = auth.bootstrap()
    await vi.advanceTimersByTimeAsync(0)
    await booting
    expect(auth.status).toBe('reconnecting')

    refreshOk = true
    await auth.reconnect()
    expect(auth.status).toBe('authed')
    expect(auth.user?.nickname).toBe('小明')
  })
})

describe('运行期 401 单飞续期的失败分类', () => {
  it('续期遇到 500：原请求以可重试错误结束，不清令牌、不跳登录页', async () => {
    const { apiGetCurrentUser } = await import('@/api/users')

    seedSession()
    stub.setTokens({ accessToken: 'access-old' })
    installRefreshStub('500')
    let meCalls = 0
    stub.on('GET', '/users/me', () => {
      meCalls += 1
      if (meCalls === 1) return jsonResponse(errorEnvelope(40101, '令牌已过期'), 401)
      return userEnvelope()
    })

    await expect(apiGetCurrentUser()).rejects.toMatchObject({
      name: 'ApiError',
      retryable: true,
      code: 'refresh_retryable',
    })
    // 会话保留、没有触发 onUnauthorized
    expect(stub.getTokens().accessToken).toBe('access-old')
    expect(localStorage.getItem('am.session')).toBe('1')
    expect(stub.unauthorizedCount).toBe(0)
  })

  it('续期恢复后重放成功：拿到数据并更新令牌', async () => {
    const { apiGetCurrentUser } = await import('@/api/users')

    seedSession()
    stub.setTokens({ accessToken: 'access-old' })
    let refreshOk = false
    stub.on('POST', '/auth/token/refresh', () =>
      refreshOk ? refreshEnvelope() : jsonResponse(errorEnvelope(50000, '内部错误'), 500),
    )
    // 旧访问令牌一律 401；续期成功后的新令牌才放行
    stub.on('GET', '/users/me', (call) =>
      call.headers.Authorization === 'Bearer access-new'
        ? userEnvelope()
        : jsonResponse(errorEnvelope(40101, '令牌已过期'), 401),
    )

    await expect(apiGetCurrentUser()).rejects.toBeInstanceOf(ApiError)
    refreshOk = true
    const profile = await apiGetCurrentUser()
    expect(profile.nickname).toBe('小明')
    expect(stub.getTokens().accessToken).toBe('access-new')
    expect(stub.unauthorizedCount).toBe(0)
  })

  it('续期确认 401（重放检测）：清令牌并触发 onUnauthorized', async () => {
    const { apiGetCurrentUser } = await import('@/api/users')

    seedSession()
    stub.setTokens({ accessToken: 'access-old' })
    installRefreshStub('401')
    stub.on('GET', '/users/me', () => jsonResponse(errorEnvelope(40101, '令牌已过期'), 401))

    await expect(apiGetCurrentUser()).rejects.toMatchObject({ status: 401, code: 'unauthorized' })
    expect(stub.getTokens()).toEqual({ accessToken: null })
    expect(localStorage.getItem('am.session')).toBeNull()
    expect(stub.unauthorizedCount).toBe(1)
  })
})
