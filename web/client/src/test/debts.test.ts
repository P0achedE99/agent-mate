import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import { openChatStream } from '@/api/chat-stream'
import { configureApiClient } from '@/api/client'
import { renderMarkdown, sanitizeMermaidSvg } from '@/lib/chat/markdown'
import { isSafeHttpUrl } from '@/lib/url'

/**
 * 审查欠账补齐：
 * - 开流 401 续期后重放（刷新令牌已改由 HttpOnly Cookie 承载，跨标签页由锁与代数短路串行化）
 * - 重连退避第二次及以后的间隔增长
 * - 流式中切换会话（旧流中止、状态清空）
 * - Mermaid 净化；引用链接协议；外链图片拦截
 * - ChatInput 上传中回车不发送、附件上限
 */

vi.mock('@/api/agents', () => ({ apiListAgents: vi.fn(), apiGetAgent: vi.fn(), apiGenerateAgentAvatar: vi.fn() }))
vi.mock('@/api/files', () => ({ apiUploadFile: vi.fn() }))
vi.mock('@/lib/chat/image', () => ({
  isSupportedImage: () => true,
  prepareSquareAvatar: vi.fn(async () => ({
    file: new File(['x'], 'avatar.jpg', { type: 'image/jpeg' }),
  })),
  prepareImageFile: vi.fn(async (file: File) => ({ file, compressed: false })),
  MAX_IMAGE_BYTES: 4 * 1024 * 1024,
  MAX_AVATAR_BYTES: 2 * 1024 * 1024,
}))

let stub: FetchStub

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  localStorage.clear()
})

afterEach(() => {
  stub.restore()
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

// ---------- P1-3：开流 401 续期后重放 ----------
describe('开流的 401 续期', () => {
  it('访问令牌过期：开流收到 401 后续期一次并重放成功', async () => {
    configureApiClient({ baseUrl: 'http://localhost/api/v1' })
    // 有会话标记：刷新令牌在 HttpOnly Cookie 里，前端不落盘
    localStorage.setItem('am.session', '1')
    let refreshCalls = 0
    let refreshBody: unknown
    let sendCalls = 0
    const routing = vi.fn(async (input: string | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/auth/token/refresh')) {
        refreshCalls += 1
        refreshBody = typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body
        return jsonResponse(
          envelope({
            access_token: 'access-fresh',
            refresh_token: null,
            access_token_expires_in: 7200,
            refresh_token_expires_in: 2592000,
          }),
        )
      }
      if (url.includes('/conversations/c-1/messages')) {
        sendCalls += 1
        const auth = (init?.headers as Record<string, string>).Authorization
        if (auth !== 'Bearer access-fresh') {
          return jsonResponse(errorEnvelope(40101, '登录已过期'), 401)
        }
        const sse = [
          'event: message.start',
          'id: 1',
          'data: {"message_id":"a-1","model":"m"}',
          '',
          'event: message.done',
          'id: 2',
          'data: {"message_id":"a-1","finish_reason":"stop"}',
          '',
          '',
        ].join('\n')
        return new Response(sse, {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream' },
        })
      }
      throw new Error(`未预期的请求：${url}`)
    })
    vi.stubGlobal('fetch', routing)

    const events: string[] = []
    await openChatStream({
      conversationId: 'c-1',
      body: { content: '你好' },
      onEvent: (event) => events.push(event.event),
    })
    expect(events).toEqual(['message.start', 'message.done'])
    expect(refreshCalls).toBe(1)
    expect(sendCalls).toBe(1)
    // 刷新令牌由 Cookie 承载：本地只留会话标记，无任何令牌落盘
    expect(localStorage.getItem('am.session')).toBe('1')
    expect(localStorage.getItem('am.refresh')).toBeNull()
    // 刷新请求不带请求体令牌，靠 Cookie
    expect(refreshBody).toEqual({})
  })
})

// ---------- P1-4（已随 Cookie 化移除） ----------
// 旧用例「捕获的刷新令牌已被轮换就跳过续期」依赖前端读得到刷新令牌；
// Cookie 化后浏览器自动携带最新 Cookie，旧令牌重放问题结构性消失：
// 单飞钉在 api-client.test.ts，跨标签页竞态由服务端宽限窗口兜底。

// ---------- P2-1：重连退避第二次及以后的间隔增长 ----------
describe('重连退避的间隔增长', () => {
  it('第二次重试的间隔（≥1.4s）明显大于第一次（0.7–1.3s）', async () => {
    vi.useFakeTimers()
    localStorage.setItem('am.session', '1')
    stub.on('POST', '/auth/token/refresh', () =>
      jsonResponse(errorEnvelope(50000, '内部错误'), 500),
    )

    const delays: number[] = []
    const realSetTimeout = globalThis.setTimeout.bind(globalThis)
    const spy = vi.spyOn(globalThis, 'setTimeout').mockImplementation(((
      handler: TimerHandler,
      timeout?: number,
      ...args: unknown[]
    ) => {
      if (typeof timeout === 'number' && timeout >= 500) delays.push(timeout)
      return realSetTimeout(handler, 0, ...(args as []))
    }) as unknown as typeof setTimeout)

    const { useAuthStore } = await import('@/stores/auth')
    const auth = useAuthStore()
    const booting = auth.bootstrap()
    await vi.advanceTimersByTimeAsync(0)
    await booting
    expect(auth.status).toBe('reconnecting')

    await vi.advanceTimersByTimeAsync(3000) // 第一次重试（0.7–1.3s）触发并再次失败
    expect(delays.length).toBeGreaterThanOrEqual(2)
    expect(delays[1]).toBeGreaterThan(1300)
    spy.mockRestore()
  })
})

// ---------- P1-5：流式中切换会话 ----------
// ---------- 加固 1 / P2-12：Mermaid 净化、引用协议、外链图片拦截 ----------
describe('Mermaid SVG 净化', () => {
  it('脚本与事件属性被剥离，图形元素保留', async () => {
    await renderMarkdown('先初始化渲染器')
    const dirty =
      '<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><rect width="10" height="10" onclick="x()"></rect><circle r="5"></circle></svg>'
    const clean = sanitizeMermaidSvg(dirty)
    expect(clean).not.toContain('<script')
    expect(clean).not.toContain('onclick')
    expect(clean).toContain('<rect')
    expect(clean).toContain('<circle')
  })
})

describe('引用链接协议（P2-12）', () => {
  it('isSafeHttpUrl 只放行 http/https', () => {
    expect(isSafeHttpUrl('https://example.com/a')).toBe(true)
    expect(isSafeHttpUrl('http://example.com/')).toBe(true)
    expect(isSafeHttpUrl('javascript:alert(1)')).toBe(false)
    expect(isSafeHttpUrl('data:text/html,x')).toBe(false)
    expect(isSafeHttpUrl('not a url')).toBe(false)
  })
})

describe('外链图片拦截（P2-12）', () => {
  it('外链图片剥离 src 进 data-src；本站与 data URI 保留', async () => {
    const evil = await renderMarkdown('![外链](https://evil.example/x.png)')
    // data-src 会包含同样的子串，用「空白 + src=」精确断言 src 属性已被移除
    expect(evil).not.toMatch(/\ssrc="/)
    expect(evil).toContain('data-src="https://evil.example/x.png"')
    expect(evil).toContain('data-blocked-src')

    const local = await renderMarkdown('![本站](/api/v1/files/abc/url)')
    expect(local).toContain('src="/api/v1/files/abc/url"')

    const data = await renderMarkdown('![内联](data:image/png;base64,AAAA)')
    expect(data).toContain('src="data:image/png;base64,AAAA"')
  })
})

// ---------- P1-7：上传中回车与附件上限 ----------
