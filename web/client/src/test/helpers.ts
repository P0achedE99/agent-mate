/** 测试共用：内存令牌 + 可编程的 fetch 桩（模拟契约信封） */
import { configureApiClient, resetApiClient } from '@/api/client'
import { vi } from 'vitest'

export interface FetchCall {
  url: string
  method: string
  headers: Record<string, string>
  body: unknown
  /** 透传给 fetch 的 AbortSignal：断言「停止时在途请求被中断」用 */
  signal: AbortSignal | null
}

export function envelope(data: unknown) {
  return { code: 0, message: '成功', data }
}

export function errorEnvelope(code: number, message: string) {
  return { code, message, data: null }
}

export function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

interface Handler {
  match: (method: string, url: string) => boolean
  /** 可以直接返回信封对象（自动包成 JSON Response），也可以返回 Response 本身 */
  respond: (call: FetchCall) => unknown | Promise<unknown>
}

export interface FetchStub {
  calls: FetchCall[]
  fetchMock: ReturnType<typeof vi.fn>
  on(method: string, path: string, respond: Handler['respond']): void
  /** 兼容旧用例的 refreshToken 字段：Cookie 化后被忽略，不落任何存储 */
  setTokens(next: { accessToken: string | null; refreshToken?: string | null }): void
  getTokens(): { accessToken: string | null }
  readonly unauthorizedCount: number
  restore(): void
}

/**
 * 带路由的 fetch 桩：记录每次调用，按注册顺序第一个匹配的处理器响应。
 */
export function installFetchStub(extraConfig: Record<string, unknown> = {}): FetchStub {
  const calls: FetchCall[] = []
  const handlers: Handler[] = []
  let tokens: { accessToken: string | null } = { accessToken: null }
  let unauthorized = 0

  const fetchMock = vi.fn(async (input: string | URL, init?: RequestInit) => {
    const url = String(input)
    const call: FetchCall = {
      url,
      method: init?.method ?? 'GET',
      headers: (init?.headers as Record<string, string>) ?? {},
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body,
      signal: init?.signal ?? null,
    }
    calls.push(call)
    // 匹配时忽略 query string，按路径后缀对齐
    const path = url.split('?')[0]
    const handler = [...handlers].reverse().find((h) => h.match(call.method, path))
    if (!handler) return jsonResponse(errorEnvelope(40400, '测试桩未覆盖该请求'), 404)
    const result = await handler.respond(call)
    // 信封对象自动包成 200 响应；需要自定义状态码时直接返回 Response
    return result instanceof Response ? result : jsonResponse(result)
  })

  configureApiClient({
    baseUrl: '/api/v1',
    fetchImpl: fetchMock as unknown as typeof fetch,
    ...extraConfig,
    getTokens: () => tokens,
    setTokens: (pair) => {
      // 刷新令牌走 HttpOnly Cookie，这里只存访问令牌；
      // 与真实客户端同口径：登录态建立即落非敏感会话标记
      tokens = { accessToken: pair.accessToken }
      try {
        localStorage.setItem('am.session', '1')
      } catch {
        /* 忽略 */
      }
    },
    clearTokens: () => {
      tokens = { accessToken: null }
      // 与真实客户端同口径：清理本地会话标记（刷新 Cookie 由服务端清）
      try {
        localStorage.removeItem('am.session')
      } catch {
        /* 忽略 */
      }
    },
    onUnauthorized: () => {
      unauthorized += 1
    },
    makeRequestId: () => 'req-test',
  })

  return {
    calls,
    fetchMock,
    on(method: string, path: string, respond: Handler['respond']) {
      handlers.push({
        match: (m, url) => m === method && url.endsWith(path),
        respond,
      })
    },
    setTokens(next: { accessToken: string | null; refreshToken?: string | null }) {
      tokens = { accessToken: next.accessToken }
    },
    getTokens: () => tokens,
    get unauthorizedCount() {
      return unauthorized
    },
    restore() {
      resetApiClient()
      vi.restoreAllMocks()
    },
  }
}
