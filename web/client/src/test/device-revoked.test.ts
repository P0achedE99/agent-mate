import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import {
  envelope,
  errorEnvelope,
  installFetchStub,
  jsonResponse,
  type FetchStub,
} from './helpers'
import {
  apiGet,
  clearCurrentDeviceId,
  configureApiClient,
  getCurrentDeviceId,
} from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import { onSyncDeviceRevoked, useSyncStore } from '@/stores/sync'
import { toast } from 'vue-sonner'

/**
 * 界面验收 D3：device.revoked 按用户广播，客户端必须比对设备——
 * - 下线别的设备（设置页、改密）不得把本机登出，只刷新设备列表；
 * - 被下线的是本机才清登录态回登录页；
 * - 记不住本机设备 ID 时查设备列表兜底判定；
 * - 401 兜底跳转的 redirect 只取站内非登录页路径，不得嵌套。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub

function deviceDto(id: string, isCurrent: boolean) {
  return {
    id,
    device_name: `设备-${id}`,
    platform: 'web',
    is_current: isCurrent,
    last_active_at: '2026-01-01T00:00:00Z',
    expires_at: '2026-02-01T00:00:00Z',
    created_at: '2026-01-01T00:00:00Z',
  }
}

function loginStub(ownDeviceId = 'd-self') {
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
        email: 'user@example.com',
        nickname: '小明',
        avatar_file_id: null,
        role: 'user',
        status: 'active',
        created_at: '2026-01-01T00:00:00Z',
      },
    }),
  )
  // 登录后补记本机设备：is_current 的那台
  stub.on('GET', '/auth/devices', () =>
    envelope({
      list: [deviceDto(ownDeviceId, true), deviceDto('d-other', false)],
      total: 2,
      page: 1,
      page_size: 20,
    }),
  )
}

/** 直接触发一次同步事件并等异步处理落定 */
async function emitDeviceRevoked(deviceId: string | null) {
  useSyncStore().handleEvent({
    event: 'device.revoked',
    data: deviceId === null ? {} : { device_id: deviceId, revoked_at: '2026-01-01T00:00:00Z' },
  } as never)
  await flushPromises()
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  localStorage.clear()
  clearCurrentDeviceId()
})

afterEach(() => {
  stub.restore()
  window.history.pushState({}, '', '/')
})

describe('D3 device.revoked 比对设备', () => {
  it('登录后记住本机设备 ID（is_current 的那台），登出时清掉', async () => {
    loginStub()
    const auth = useAuthStore()
    await auth.login({ email: 'a@b.c', password: 'password-8', deviceName: 'x', platform: 'web' })
    await flushPromises()

    expect(getCurrentDeviceId()).toBe('d-self')
    expect(localStorage.getItem('am.device')).toBe('d-self')

    auth.resetToGuest()
    expect(getCurrentDeviceId()).toBeNull()
    expect(localStorage.getItem('am.device')).toBeNull()
  })

  it('下线别的设备：本机保持登录，只通知设备列表刷新，不弹被下线提示', async () => {
    loginStub()
    const auth = useAuthStore()
    await auth.login({ email: 'a@b.c', password: 'password-8', deviceName: 'x', platform: 'web' })
    await flushPromises()

    const notified: string[] = []
    const unsubscribe = onSyncDeviceRevoked((deviceId) => notified.push(deviceId))
    try {
      await emitDeviceRevoked('d-other')

      expect(notified).toEqual(['d-other'])
      expect(auth.isAuthenticated).toBe(true)
      expect(auth.status).toBe('authed')
      expect(stub.getTokens().accessToken).toBe('access-1')
      expect(toast.error).not.toHaveBeenCalled()
    } finally {
      unsubscribe()
    }
  })

  it('被下线的是本机：清登录态、弹提示（复现 D3 的对照面）', async () => {
    loginStub()
    const auth = useAuthStore()
    await auth.login({ email: 'a@b.c', password: 'password-8', deviceName: 'x', platform: 'web' })
    await flushPromises()

    const notified: string[] = []
    const unsubscribe = onSyncDeviceRevoked((deviceId) => notified.push(deviceId))
    try {
      await emitDeviceRevoked('d-self')

      expect(notified).toEqual([])
      expect(auth.status).toBe('guest')
      expect(auth.user).toBeNull()
      expect(stub.getTokens().accessToken).toBeNull()
      expect(toast.error).toHaveBeenCalledWith('这台设备已被下线，请重新登录')
    } finally {
      unsubscribe()
    }
  })

  it('记不住本机设备 ID 时兜底判定：设备列表还有当前设备 → 不登出', async () => {
    // 模拟本地标记被清：本机 ID 未知，但会话仍在（有访问令牌）
    stub.on('GET', '/auth/devices', () =>
      envelope({
        list: [deviceDto('d-alive', true)],
        total: 1,
        page: 1,
        page_size: 100,
      }),
    )
    const auth = useAuthStore()
    auth.user = {
      id: 'u-1',
      email: 'user@example.com',
      nickname: '小明',
      avatarFileId: null,
      role: 'user',
      status: 'active',
      mustChangePassword: false,
      createdAt: '2026-01-01T00:00:00Z',
    }
    auth.status = 'authed'

    const notified: string[] = []
    const unsubscribe = onSyncDeviceRevoked((deviceId) => notified.push(deviceId))
    try {
      await emitDeviceRevoked('d-other')

      expect(notified).toEqual(['d-other'])
      expect(auth.status).toBe('authed')
      expect(toast.error).not.toHaveBeenCalled()
    } finally {
      unsubscribe()
    }
  })

  it('记不住本机设备 ID 且列表里没有当前设备（本机已被吊销）→ 按本机被下线处理', async () => {
    // 本机被吊销后不进设备列表：is_current 一台都找不到
    stub.on('GET', '/auth/devices', () =>
      envelope({ list: [deviceDto('d-other', false)], total: 1, page: 1, page_size: 100 }),
    )
    const auth = useAuthStore()
    stub.setTokens({ accessToken: 'access-1' })
    auth.status = 'authed'

    await emitDeviceRevoked('d-unknown')

    expect(auth.status).toBe('guest')
    expect(stub.getTokens().accessToken).toBeNull()
    expect(toast.error).toHaveBeenCalled()
  })

  it('兜底查询失败（网络/服务错误）→ 保守按本机被下线处理', async () => {
    stub.on('GET', '/auth/devices', () => jsonResponse(errorEnvelope(50000, '服务开小差了'), 500))
    const auth = useAuthStore()
    stub.setTokens({ accessToken: 'access-1' })
    auth.status = 'authed'

    await emitDeviceRevoked('d-unknown')

    expect(auth.status).toBe('guest')
    expect(toast.error).toHaveBeenCalled()
  })

  it('载荷缺 device_id 且本机 ID 已知：保守按本机被下线处理', async () => {
    loginStub()
    const auth = useAuthStore()
    await auth.login({ email: 'a@b.c', password: 'password-8', deviceName: 'x', platform: 'web' })
    await flushPromises()

    await emitDeviceRevoked(null)

    expect(auth.status).toBe('guest')
    expect(toast.error).toHaveBeenCalled()
  })
})

describe('D3 401 兜底跳转的 redirect 去重', () => {
  /** 当前页面上让一次业务请求吃到 401（无会话标记 → 走 onUnauthorized） */
  async function expectUnauthorizedNavigatedTo(expected: string) {
    const navigate = vi.fn()
    configureApiClient({
      baseUrl: '/api/v1',
      fetchImpl: (async () =>
        jsonResponse(errorEnvelope(40100, '请先登录'), 401)) as unknown as typeof fetch,
      navigate,
      makeRequestId: () => 'req-test',
    })
    await expect(apiGet('/whatever')).rejects.toMatchObject({ status: 401 })
    expect(navigate).toHaveBeenCalledWith(expected)
  }

  it('当前已在登录页（带旧 redirect）：不再嵌套出 /login?redirect=%2Flogin…', async () => {
    window.history.pushState({}, '', '/login?redirect=%2Fsettings')
    localStorage.removeItem('am.session')
    await expectUnauthorizedNavigatedTo('/login')
  })

  it('站内普通页面：正常带上 redirect', async () => {
    window.history.pushState({}, '', '/settings/account')
    localStorage.removeItem('am.session')
    await expectUnauthorizedNavigatedTo('/login?redirect=%2Fsettings%2Faccount')
  })

  it('改密页同样不作回跳目标（会形成循环）', async () => {
    window.history.pushState({}, '', '/first-password?redirect=%2Fstats')
    localStorage.removeItem('am.session')
    await expectUnauthorizedNavigatedTo('/login')
  })
})
