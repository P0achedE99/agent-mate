import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { configureApiClient, resetApiClient } from '@/api/client'
import { openChatStream } from '@/api/chat-stream'

/**
 * 对话流客户端：POST + Accept 头 + 请求体；SSE 半包、多行 data、
 * 事件 id 记录、统一错误信封（409/429）翻译成 ApiError。
 */

function streamResponse(
  chunks: string[],
  status = 200,
  contentType = 'text/event-stream',
): Response {
  const encoder = new TextEncoder()
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk))
      controller.close()
    },
  })
  return new Response(body, { status, headers: { 'Content-Type': contentType } })
}

interface CapturedEvent {
  event: string
  data: unknown
  sseId?: string
}

function run(options?: Partial<Parameters<typeof openChatStream>[0]>) {
  const events: CapturedEvent[] = []
  const fetchMock = vi.fn(async () => streamResponse(options?.__chunks ?? []))
  const pending = openChatStream({
    conversationId: 'c-1',
    body: { content: '你好' },
    onEvent: (event, sseEvent) =>
      events.push({ event: event.event, data: event.data, sseId: sseEvent.id }),
    fetchImpl: fetchMock as unknown as typeof fetch,
    ...options,
  })
  return { events, fetchMock, pending }
}

beforeEach(() => {
  configureApiClient({
    baseUrl: '/api/v1',
    getTokens: () => ({ accessToken: 'unit-test-secret' }),
    setTokens: () => {},
    clearTokens: () => {},
    onUnauthorized: () => {},
    makeRequestId: () => 'req-test',
  })
})

afterEach(() => {
  resetApiClient()
  vi.restoreAllMocks()
})

// 类型辅助：给测试参数塞分片用
declare module '@/api/chat-stream' {
  interface OpenChatStreamOptions {
    __chunks?: string[]
  }
}

describe('openChatStream', () => {
  it('POST 发送消息：路径、Accept、Authorization、JSON 请求体', async () => {
    const { fetchMock, pending } = run({
      __chunks: ['event: message.done\ndata: {"message_id":"a","finish_reason":"stop"}\n\n'],
    })
    await pending
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toBe('/api/v1/conversations/c-1/messages')
    expect(init.method).toBe('POST')
    const headers = init.headers as Record<string, string>
    expect(headers.Accept).toBe('text/event-stream')
    expect(headers.Authorization).toBe('Bearer unit-test-secret')
    expect(JSON.parse(init.body as string)).toEqual({ content: '你好' })
  })

  it('重新生成：路径带 messageId，同 Accept 头，续传场景请求体可省略', async () => {
    const { fetchMock, pending } = run({
      regenerateMessageId: 'm-9',
      body: undefined,
      __chunks: ['event: ping\ndata: {}\n\n'],
    })
    await pending
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toBe('/api/v1/conversations/c-1/messages/m-9/regenerate')
    expect(init.method).toBe('POST')
    expect(init.body).toBeUndefined()
  })

  it('断线续传：带 Last-Event-ID 头', async () => {
    const { fetchMock, pending } = run({
      lastEventId: '42',
      __chunks: ['event: ping\n\n'],
    })
    await pending
    const [, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    expect((init.headers as Record<string, string>)['Last-Event-ID']).toBe('42')
  })

  it('事件派发：message.start / delta / done 全链路，事件 id 透传', async () => {
    const { events, pending } = run({
      __chunks: [
        'event: message.start\nid: 1\ndata: {"message_id":"a-1","model":"deepseek-chat"}\n\n',
        // 半包：data 一行被从中间截断，与下一分片拼回
        'event: message.delta\nid: 2\ndata: {"delta":"你',
        '好"}\n\n',
        ': 注释行\n\n',
        'event: message.done\nid: 3\ndata: {"message_id":"a-1","finish_reason":"stop"}\n\n',
      ],
    })
    await pending
    expect(events.map((e) => e.event)).toEqual(['message.start', 'message.delta', 'message.done'])
    expect(events[1]).toMatchObject({ data: { delta: '你好' }, sseId: '2' })
    expect(events[2]).toMatchObject({ data: { finish_reason: 'stop' }, sseId: '3' })
  })

  it('多行 data 以 \n 连接后再 JSON 解析（非法 JSON 时 data 为 undefined；心跳 data:{} 正常解析）', async () => {
    const { events, pending } = run({
      __chunks: [
        'event: message.delta\ndata: {"delta":"第一行\ndata: 不是JSON"}\n\n',
        'event: ping\ndata: {}\n\n',
      ],
    })
    await pending
    expect(events[0]).toMatchObject({ event: 'message.delta', data: undefined })
    expect(events[1]).toMatchObject({ event: 'ping', data: {} })
  })

  it('409 会话锁：错误信封翻译成 ApiError，message 可直接展示', async () => {
    const fetchMock = vi.fn(
      async () =>
        new Response(
          JSON.stringify({
            code: 40903,
            message: '上一条回复还在生成中，请稍候或先停止生成',
            data: null,
          }),
          {
            status: 409,
            headers: { 'Content-Type': 'application/json' },
          },
        ),
    )
    await expect(
      openChatStream({
        conversationId: 'c-1',
        body: { content: '你好' },
        onEvent: () => {},
        fetchImpl: fetchMock as unknown as typeof fetch,
      }),
    ).rejects.toMatchObject({
      status: 409,
      code: '40903',
      message: '上一条回复还在生成中，请稍候或先停止生成',
    })
  })

  it('429 限流同样走错误信封；非 JSON 错误体退回默认消息', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(new Response('too many', { status: 429 }))
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ code: 42901, message: '并发生成已达上限', data: null }), {
          status: 429,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
    await expect(
      openChatStream({
        conversationId: 'c-1',
        body: { content: 'a' },
        onEvent: () => {},
        fetchImpl: fetchMock as unknown as typeof fetch,
      }),
    ).rejects.toMatchObject({ status: 429, message: '请求失败（HTTP 429）' })
    await expect(
      openChatStream({
        conversationId: 'c-1',
        body: { content: 'a' },
        onEvent: () => {},
        fetchImpl: fetchMock as unknown as typeof fetch,
      }),
    ).rejects.toMatchObject({ status: 429, message: '并发生成已达上限' })
  })
})

describe('openChatStream 与流式归并联动（半包 + 多行 data）', () => {
  it('分片任意截断也不丢事件、不乱序', async () => {
    const full =
      'event: message.start\nid: 1\ndata: {"message_id":"a-9","model":"m"}\n\nevent: message.delta\nid: 2\ndata: {"delta":"半包"}\n\n'
    // 每个字符一片，模拟最坏情况
    const chunks = full.split('')
    const { events, pending } = run({ __chunks: chunks })
    await pending
    expect(events).toHaveLength(2)
    expect(events[0]).toMatchObject({ data: { message_id: 'a-9' } })
    expect(events[1]).toMatchObject({ data: { delta: '半包' }, sseId: '2' })
  })
})
