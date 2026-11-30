import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ApiError,
  DEFAULT_BASE_URL,
  apiRequest,
  cleanupLegacyRefreshKeys,
  configureApiClient,
  getAccessToken,
  hasSession,
  refreshSession,
  resetApiClient,
  saveTokens,
} from '../api/client'
import { markDraftSessionActive, saveDraft } from '@/lib/chat/draft-store'

/** 会话标记与旧版本遗留键（Cookie 化迁移要清掉的） */
const SESSION_KEY = 'am.session'
const LEGACY_KEYS = ['am.refresh', 'am.refresh_expires_at', 'am.refresh-lock']

/**
 * 符合 Web Locks 语义的桩：独占锁，回调返回的 promise 结算后才释放，
 * 后到的调用方排队串行进入。jsdom 没有 navigator.locks；真实浏览器里锁是
 * 异步授予的——这正是「等锁期间刷新已结算、进锁后又重复刷新」缺陷的根源，
 * 桩必须还原「串行授予」才测得到。
 */
function installWebLocks() {
  let held = false
  const queue: Array<() => void> = []
  const stub = {
    request: (_name: string, fn: () => Promise<string>) =>
      new Promise<string>((resolve, reject) => {
        const acquire = () => {
          void fn()
            .then(resolve, reject)
            .finally(() => {
              const next = queue.shift()
              if (next) next()
              else held = false
            })
        }
        if (held) {
          queue.push(acquire)
        } else {
          held = true
          acquire()
        }
      }),
  }
  Object.defineProperty(navigator, 'locks', { configurable: true, value: stub })
  return () => {
    delete (navigator as unknown as { locks?: unknown }).locks
  }
}

/** 各用例若装了锁桩，afterEach 统一卸载 */
let restoreLocks: (() => void) | null = null

interface Tokens {
  accessToken: string | null
}

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

/** 契约信封：成功 { code:0, message, data }；错误为平铺 { code, message, data } */
const okEnvelope = (data: unknown) => jsonResponse({ code: 0, message: '成功', data })

/** 刷新成功的响应 data：Cookie 化后只有 access_token，refresh_token 为 null */
const refreshOk = () =>
  okEnvelope({
    access_token: 'access-2',
    refresh_token: null,
    access_token_expires_in: 7200,
    refresh_token_expires_in: 2592000,
  })

describe('接口客户端 401 刷新与重放', () => {
  let tokens: Tokens
  let unauthorizedCount: number

  beforeEach(() => {
    localStorage.clear()
  })

  afterEach(() => {
    restoreLocks?.()
    restoreLocks = null
    resetApiClient()
    vi.restoreAllMocks()
  })

  function setup(fetchMock: ReturnType<typeof vi.fn>, opts: { session?: boolean } = {}) {
    tokens = { accessToken: 'stale-access' }
    unauthorizedCount = 0
    if (opts.session !== false) {
      localStorage.setItem(SESSION_KEY, '1')
    }
    configureApiClient({
      baseUrl: DEFAULT_BASE_URL,
      fetchImpl: fetchMock as unknown as typeof fetch,
      getTokens: () => tokens,
      setTokens: (pair) => {
        tokens = { accessToken: pair.accessToken }
      },
      clearTokens: () => {
        tokens = { accessToken: null }
        localStorage.removeItem(SESSION_KEY)
      },
      onUnauthorized: () => {
        unauthorizedCount += 1
      },
      makeRequestId: () => 'req-test',
    })
  }

  it('请求自动带访问令牌、X-Request-Id 与 credentials', async () => {
    const fetchMock = vi.fn().mockResolvedValue(okEnvelope({ ok: true }))
    setup(fetchMock)

    const { data } = await apiRequest<{ ok: boolean }>('/messages')
    expect(data).toEqual({ ok: true })

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe('/api/v1/messages')
    expect(init.credentials).toBe('include')
    const headers = init.headers as Record<string, string>
    expect(headers.Authorization).toBe('Bearer stale-access')
    expect(headers['X-Request-Id']).toBe('req-test')
  })

  it('401 后经 Cookie 刷新（无请求体令牌）并重放原请求一次', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ code: 10002, message: '请先登录', data: null }, 401))
      .mockResolvedValueOnce(refreshOk())
      .mockResolvedValueOnce(okEnvelope({ done: true }))
    setup(fetchMock)

    const { data } = await apiRequest<{ done: boolean }>('/tasks')
    expect(data).toEqual({ done: true })
    expect(fetchMock).toHaveBeenCalledTimes(3)

    const [refreshUrl, refreshInit] = fetchMock.mock.calls[1] as [string, RequestInit]
    // 契约：POST /auth/token/refresh，携带 Cookie、不带请求体刷新令牌
    expect(refreshUrl).toBe('/api/v1/auth/token/refresh')
    expect(refreshInit.method).toBe('POST')
    expect(refreshInit.credentials).toBe('include')
    expect(JSON.parse(String(refreshInit.body))).toEqual({})

    const [replayUrl, replayInit] = fetchMock.mock.calls[2] as [string, RequestInit]
    expect(replayUrl).toBe('/api/v1/tasks')
    expect((replayInit.headers as Record<string, string>).Authorization).toBe('Bearer access-2')

    expect(tokens.accessToken).toBe('access-2')
    expect(unauthorizedCount).toBe(0)
  })

  it('刷新链路不向 localStorage 写任何刷新令牌，只落非敏感会话标记', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ code: 10002, message: '请先登录', data: null }, 401))
      .mockResolvedValueOnce(refreshOk())
    setup(fetchMock, { session: false })

    // 走默认 setTokens（登录态建立路径）：先配置再手动触发一次登录态写入
    resetApiClient()
    const fetch2 = vi.fn().mockResolvedValue(refreshOk())
    configureApiClient({
      baseUrl: DEFAULT_BASE_URL,
      fetchImpl: fetch2 as unknown as typeof fetch,
      makeRequestId: () => 'req-test',
    })
    await expect(refreshSession()).rejects.toMatchObject({ code: 'no_session' })

    localStorage.setItem(SESSION_KEY, '1')
    const access = await refreshSession()
    expect(access).toBe('access-2')
    // 只落 am.session=1：刷新令牌相关键一个都不写
    expect(localStorage.getItem(SESSION_KEY)).toBe('1')
    for (const key of LEGACY_KEYS) {
      expect(localStorage.getItem(key)).toBeNull()
    }
    expect(localStorage.getItem('am.refresh_expires_at')).toBeNull()
  })

  it('应用启动清理旧版本的刷新令牌键', () => {
    localStorage.setItem('am.refresh', 'old-refresh-token')
    localStorage.setItem('am.refresh_expires_at', '1700000000')
    localStorage.setItem('am.refresh-lock', '123')
    localStorage.setItem('am.draft.u-1.c-1', JSON.stringify({ text: '正文', attachments: [] }))

    cleanupLegacyRefreshKeys()

    for (const key of LEGACY_KEYS) {
      expect(localStorage.getItem(key)).toBeNull()
    }
    // 无关键不动
    expect(localStorage.getItem('am.draft.u-1.c-1')).not.toBeNull()
  })

  it('并发多个 401 只发起一次刷新，全部请求都重放', async () => {
    let call = 0
    const fetchMock = vi.fn((_url: string | URL, _init?: RequestInit) => {
      call += 1
      if (call <= 2) return Promise.resolve(jsonResponse({ code: 10002, message: '' }, 401))
      if (call === 3) return Promise.resolve(refreshOk())
      return Promise.resolve(okEnvelope({ ok: true }))
    })
    setup(fetchMock)

    const [a, b] = await Promise.all([
      apiRequest<{ ok: boolean }>('/a'),
      apiRequest<{ ok: boolean }>('/b'),
    ])

    expect(a.data).toEqual({ ok: true })
    expect(b.data).toEqual({ ok: true })
    const refreshCalls = fetchMock.mock.calls.filter((args) =>
      String(args[0]).includes('/auth/token/refresh'),
    )
    expect(refreshCalls).toHaveLength(1)
    expect(fetchMock).toHaveBeenCalledTimes(5) // 2×401 + 1×刷新 + 2×重放
  })

  it('Web Locks 可用时并发 3 个 401 仍只发起一次刷新（刷新成功）', async () => {
    restoreLocks = installWebLocks()
    // 重放必须携带刷新出的新令牌才放行：错误的实现会给等锁调用方再刷一次或
    // 拿旧令牌重放，都会在这里现形（旧令牌 401 / 刷新计数变多）
    const fetchMock = vi.fn((url: string | URL, init?: RequestInit) => {
      const path = String(url)
      if (path.includes('/auth/token/refresh')) return Promise.resolve(refreshOk())
      const auth = (init?.headers as Record<string, string>).Authorization
      if (auth === 'Bearer access-2') return Promise.resolve(okEnvelope({ ok: true }))
      return Promise.resolve(jsonResponse({ code: 10002, message: '' }, 401))
    })
    setup(fetchMock)

    const [a, b, c] = await Promise.all([
      apiRequest<{ ok: boolean }>('/a'),
      apiRequest<{ ok: boolean }>('/b'),
      apiRequest<{ ok: boolean }>('/c'),
    ])

    expect(a.data).toEqual({ ok: true })
    expect(b.data).toEqual({ ok: true })
    expect(c.data).toEqual({ ok: true })
    const refreshCalls = fetchMock.mock.calls.filter((args) =>
      String(args[0]).includes('/auth/token/refresh'),
    )
    expect(refreshCalls).toHaveLength(1)
    expect(fetchMock).toHaveBeenCalledTimes(7) // 3×401 + 1×刷新 + 3×重放
  })

  it('Web Locks 可用时并发 3 个 401 只发起一次刷新（刷新 401 判死后不补发）', async () => {
    restoreLocks = installWebLocks()
    const fetchMock = vi.fn((url: string | URL) => {
      if (String(url).includes('/auth/token/refresh')) {
        return Promise.resolve(jsonResponse({ code: 40102, message: '登录已过期', data: null }, 401))
      }
      return Promise.resolve(jsonResponse({ code: 10002, message: '' }, 401))
    })
    setup(fetchMock)

    await Promise.allSettled([
      apiRequest('/a'),
      apiRequest('/b'),
      apiRequest('/c'),
    ])

    // 第一个拿到锁的调用方刷新失败并判死会话；其余等锁的调用方不再补发刷新
    const refreshCalls = fetchMock.mock.calls.filter((args) =>
      String(args[0]).includes('/auth/token/refresh'),
    )
    expect(refreshCalls).toHaveLength(1)
    expect(unauthorizedCount).toBe(1)
    expect(tokens.accessToken).toBeNull()
    expect(hasSession()).toBe(false)
  })

  it('续期的未知异常（如锁请求被中止）按可重试处理：不清会话、不跳登录', async () => {
    Object.defineProperty(navigator, 'locks', {
      configurable: true,
      value: { request: () => Promise.reject(new DOMException('锁请求被中止', 'AbortError')) },
    })
    restoreLocks = () => {
      delete (navigator as unknown as { locks?: unknown }).locks
    }
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ code: 10002, message: '' }, 401))
    setup(fetchMock)

    await expect(apiRequest('/secure')).rejects.toMatchObject({
      status: 0,
      retryable: true,
      code: 'refresh_retryable',
    })
    expect(tokens.accessToken).toBe('stale-access')
    expect(hasSession()).toBe(true)
    expect(unauthorizedCount).toBe(0)
  })

  it('localStorage 写不进（隐私模式）时用内存会话标记兜底：401 后仍尝试续期', async () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('写入被拒绝')
    })
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ code: 10002, message: '', data: null }, 401))
      .mockResolvedValueOnce(refreshOk())
      .mockResolvedValueOnce(okEnvelope({ done: true }))
    // 走默认 setTokens/clearTokens（含内存兜底），不注入自定义实现
    const unauthorized = vi.fn()
    configureApiClient({
      baseUrl: DEFAULT_BASE_URL,
      fetchImpl: fetchMock as unknown as typeof fetch,
      onUnauthorized: unauthorized,
      navigate: vi.fn(),
      makeRequestId: () => 'req-test',
    })
    saveTokens({ accessToken: 'stale-access' })
    // 会话标记写盘失败，但内存兜底应让 hasSession 仍判定可恢复
    expect(hasSession()).toBe(true)

    const { data } = await apiRequest<{ done: boolean }>('/secure')
    expect(data).toEqual({ done: true })
    expect(fetchMock).toHaveBeenCalledTimes(3) // 401 + 刷新 + 重放（而不是直接判死）
    expect(getAccessToken()).toBe('access-2')
    expect(unauthorized).not.toHaveBeenCalled()
  })

  it('刷新 403 的错误信封带服务端原因：对外文案取信封 message 而非笼统的「登录已过期」', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      jsonResponse({ code: 11110, message: '账号已被停用，请联系管理员', data: null }, 403),
    )
    configureApiClient({
      baseUrl: DEFAULT_BASE_URL,
      fetchImpl: fetchMock as unknown as typeof fetch,
      makeRequestId: () => 'req-test',
    })
    localStorage.setItem(SESSION_KEY, '1')

    await expect(refreshSession()).rejects.toMatchObject({
      status: 403,
      message: '账号已被停用，请联系管理员',
      code: 'refresh_failed',
    })
  })

  it('默认 401 兜底跳转前清掉全部草稿并封锁写入（不经过 auth store 的路径）', async () => {
    // 跳转抽成了可注入的 navigate：测试传 spy，不再替换 window.location
    const navigate = vi.fn()
    localStorage.setItem('am.draft.u-1.c-1', JSON.stringify({ text: '要被清掉的草稿', attachments: [] }))
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ code: 10002, message: '请先登录', data: null }, 401))
      .mockResolvedValueOnce(
        jsonResponse({ code: 40102, message: '登录已过期', data: null }, 401),
      )
    // 与 setup() 的差别：不覆盖 onUnauthorized，走默认实现（封锁草稿写入 → 清草稿 → navigate）
    tokens = { accessToken: 'stale-access' }
    localStorage.setItem(SESSION_KEY, '1')
    configureApiClient({
      baseUrl: DEFAULT_BASE_URL,
      fetchImpl: fetchMock as unknown as typeof fetch,
      getTokens: () => tokens,
      setTokens: (pair) => {
        tokens = { accessToken: pair.accessToken }
      },
      clearTokens: () => {
        tokens = { accessToken: null }
        localStorage.removeItem(SESSION_KEY)
      },
      navigate,
      makeRequestId: () => 'req-test',
    })

    try {
      await expect(apiRequest('/secure')).rejects.toMatchObject({ status: 401 })
      expect(localStorage.getItem('am.draft.u-1.c-1')).toBeNull()
      expect(navigate).toHaveBeenCalledTimes(1)
      expect(navigate.mock.calls[0]![0]).toContain('/login')
      // 跳转引发的卸载补写会被封锁：saveDraft 静默丢弃，草稿不会被写回
      saveDraft('u-1', 'c-1', { text: '跳转后再想写回的内容', attachments: [] })
      expect(localStorage.getItem('am.draft.u-1.c-1')).toBeNull()
    } finally {
      markDraftSessionActive()
    }
  })

  it('刷新确定性失败（401）：清会话、触发未授权回调并抛出 ApiError', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ code: 10002, message: '请先登录', data: null }, 401))
      .mockResolvedValueOnce(
        jsonResponse({ code: 40102, message: '登录已过期，请重新登录', data: null }, 401),
      )
    setup(fetchMock)

    await expect(apiRequest('/secure')).rejects.toMatchObject({
      name: 'ApiError',
      status: 401,
    })
    expect(tokens.accessToken).toBeNull()
    expect(hasSession()).toBe(false)
    expect(unauthorizedCount).toBe(1)
  })

  it('刷新确定性失败（403 停用/注销）：同样清会话并跳登录', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ code: 10002, message: '请先登录', data: null }, 401))
      .mockResolvedValueOnce(
        jsonResponse({ code: 11110, message: '账号已被停用，请联系管理员', data: null }, 403),
      )
    setup(fetchMock)

    await expect(apiRequest('/secure')).rejects.toMatchObject({ status: 401 })
    expect(tokens.accessToken).toBeNull()
    expect(hasSession()).toBe(false)
    expect(unauthorizedCount).toBe(1)
  })

  it('429 与网络错误按可重试处理：不清会话、不触发跳转回调', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ code: 10002, message: '请先登录', data: null }, 401))
      .mockResolvedValueOnce(
        jsonResponse({ code: 42900, message: '请求太频繁了，请稍后再试', data: null }, 429),
      )
    setup(fetchMock)

    await expect(apiRequest('/secure')).rejects.toMatchObject({
      status: 429,
      retryable: true,
    })
    expect(tokens.accessToken).toBe('stale-access')
    expect(hasSession()).toBe(true)
    expect(unauthorizedCount).toBe(0)

    // 网络中断（刷新请求抛错）：同样保留会话（抛错带刷新侧的 status=0）
    const failing = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ code: 10002, message: '', data: null }, 401))
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
    setup(failing)
    await expect(apiRequest('/secure')).rejects.toMatchObject({
      status: 0,
      retryable: true,
    })
    expect(tokens.accessToken).toBe('stale-access')
    expect(hasSession()).toBe(true)
    expect(unauthorizedCount).toBe(0)
  })

  it('业务错误正常抛出 ApiError 并携带服务端业务码与中文 message', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValue(
        jsonResponse({ code: 40902, message: '该渠道仍被智能体使用', data: null }, 409),
      )
    setup(fetchMock)

    let caught: unknown
    try {
      await apiRequest('/x')
    } catch (e) {
      caught = e
    }
    expect(caught).toBeInstanceOf(ApiError)
    const error = caught as ApiError
    expect(error.status).toBe(409)
    expect(error.code).toBe('40902')
    expect(error.message).toBe('该渠道仍被智能体使用')
    expect(fetchMock).toHaveBeenCalledTimes(1) // 非 401 不触发刷新
  })

  it('refreshSession：无会话标记直接失败；有则经 Cookie 续期', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      okEnvelope({
        access_token: 'access-x',
        refresh_token: null,
        access_token_expires_in: 7200,
        refresh_token_expires_in: 2592000,
      }),
    )
    tokens = { accessToken: null }
    configureApiClient({
      baseUrl: DEFAULT_BASE_URL,
      fetchImpl: fetchMock as unknown as typeof fetch,
      getTokens: () => tokens,
      setTokens: (pair) => {
        tokens = { accessToken: pair.accessToken }
        localStorage.setItem(SESSION_KEY, '1')
      },
      clearTokens: () => {
        tokens = { accessToken: null }
        localStorage.removeItem(SESSION_KEY)
      },
      onUnauthorized: () => {
        unauthorizedCount += 1
      },
      makeRequestId: () => 'req-test',
    })

    await expect(refreshSession()).rejects.toMatchObject({ code: 'no_session' })

    localStorage.setItem(SESSION_KEY, '1')
    const access = await refreshSession()
    expect(access).toBe('access-x')
    expect(tokens.accessToken).toBe('access-x')
    // 刷新请求不带请求体令牌，靠 Cookie
    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(JSON.parse(String(init.body))).toEqual({})
    expect(init.credentials).toBe('include')
  })
})
