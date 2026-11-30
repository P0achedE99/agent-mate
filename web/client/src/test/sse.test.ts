import { describe, expect, it, vi } from 'vitest'
import { connectSse, createSseParser, type SseEvent } from '../api/sse'

function collect() {
  const events: SseEvent[] = []
  const parser = createSseParser((event) => events.push(event))
  return { events, parser }
}

describe('SSE 解析器', () => {
  it('分片任意位置截断也能解析出完整事件', () => {
    const { events, parser } = collect()
    parser.push('event: message\nda')
    parser.push('ta: {"a":1}\n\nid')
    parser.push(': 2\n')
    parser.push('event: done\ndata: over\n\n')
    expect(events).toEqual([
      { event: 'message', data: '{"a":1}' },
      { event: 'done', data: 'over', id: '2' },
    ])
    expect(parser.lastEventId).toBe('2')
  })

  it('多行 data 派发时用换行连接', () => {
    const { events, parser } = collect()
    parser.push('data: 第一行\ndata: 第二行\n\n')
    expect(events).toEqual([{ event: 'message', data: '第一行\n第二行' }])
  })

  it('无冒号的行按规范整行作为字段名处理，非 data 字段则忽略', () => {
    const { events, parser } = collect()
    parser.push('data plain\n') // 字段名 "data plain"（无值），不是 data 字段
    parser.push('data: 带空格\n\n') // 冒号后的一个空格被剥离
    expect(events).toEqual([{ event: 'message', data: '带空格' }])
  })

  it('注释行与空 data 不派发事件', () => {
    const { events, parser } = collect()
    parser.push(': 心跳\n\n')
    parser.push('event: only-name\n\n')
    parser.push('\n\n')
    expect(events).toEqual([])
  })

  it('CRLF 与裸 CR 都当作行结束', () => {
    const { events, parser } = collect()
    parser.push('data: a\r\ndata: b\rdata: c\n\n')
    expect(events).toEqual([{ event: 'message', data: 'a\nb\nc' }])
  })
})

function streamResponse(chunks: string[]): Response {
  const encoder = new TextEncoder()
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk))
      controller.close()
    },
  })
  return new Response(body, {
    status: 200,
    headers: { 'Content-Type': 'text/event-stream' },
  })
}

describe('connectSse', () => {
  it('流式读取并派发事件，支持 Last-Event-ID 头', async () => {
    const fetchMock = vi.fn().mockResolvedValue(streamResponse(['data: 你好\n\ndata: 完\n\n']))
    const events: SseEvent[] = []

    await connectSse({
      url: '/api/v1/chat/stream',
      lastEventId: 'evt-42',
      fetchImpl: fetchMock as unknown as typeof fetch,
      onEvent: (event) => events.push(event),
    })

    expect(events).toEqual([
      { event: 'message', data: '你好' },
      { event: 'message', data: '完' },
    ])
    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    const headers = init.headers as Record<string, string>
    expect(headers['Last-Event-ID']).toBe('evt-42')
    expect(headers.Accept).toBe('text/event-stream')
  })

  it('非 2xx 响应抛错', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response('{}', { status: 500 }))
    await expect(
      connectSse({
        url: '/x',
        fetchImpl: fetchMock as unknown as typeof fetch,
        onEvent: () => {},
      }),
    ).rejects.toThrow('SSE 连接失败（HTTP 500）')
  })

  it('流中断时异常向上传播（模拟 AbortController 生效后的读取失败）', async () => {
    const controller = new AbortController()
    const encoder = new TextEncoder()
    let streamController: ReadableStreamDefaultController<Uint8Array> | undefined
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        streamController = c
        c.enqueue(encoder.encode('data: first\n\n'))
      },
    })
    const fetchMock = vi.fn().mockResolvedValue(new Response(body, { status: 200 }))

    const pending = connectSse({
      url: '/x',
      signal: controller.signal,
      fetchImpl: fetchMock as unknown as typeof fetch,
      onEvent: () => {
        // 收到第一条后立刻中断：真实 fetch 会令 read() 以 AbortError 拒绝
        controller.abort()
        streamController?.error(
          Object.assign(new Error('The operation was aborted.'), { name: 'AbortError' }),
        )
      },
    })

    await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
    // signal 原样传给了 fetch
    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(init.signal).toBe(controller.signal)
  })
})
