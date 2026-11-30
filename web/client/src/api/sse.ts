/**
 * 服务器发送事件（SSE）读取工具。
 *
 * 基于 fetch + ReadableStream 自行解析 `event:` / `data:` / `id:` 字段，
 * 不用 EventSource，因为要带 Authorization 头并复用统一的鉴权逻辑。
 * 支持 AbortController 中断与 Last-Event-ID 续传。
 */

export interface SseEvent {
  /** 事件 id（`id:` 字段），用于断线续传 */
  id?: string
  /** 事件名，缺省为 message */
  event: string
  /** 多行 data 以 \n 连接 */
  data: string
}

export interface SseParser {
  /** 喂入一个分片（可能任意位置截断一行或一个事件） */
  push(chunk: string): void
  /** 丢弃半截事件缓冲 */
  reset(): void
  /** 最近一次收到的事件 id */
  lastEventId: string
}

/**
 * 按 WHATWG 规范解析事件流：
 * - 事件以空行结束；`data:` 多行在派发时用 \n 连接；
 * - 冒号后紧跟的一个空格会被剥离；
 * - `:` 开头的行是注释；
 * - data 缓冲为空时不派发事件。
 */
export function createSseParser(onEvent: (event: SseEvent) => void): SseParser {
  let buffer = ''
  let dataLines: string[] = []
  let eventName = ''
  let eventId: string | undefined
  let lastEventId = ''

  const dispatch = () => {
    if (dataLines.length === 0) return
    const event: SseEvent = { event: eventName || 'message', data: dataLines.join('\n') }
    if (eventId !== undefined) {
      event.id = eventId
      lastEventId = eventId
    }
    onEvent(event)
  }

  const resetCurrentEvent = () => {
    dataLines = []
    eventName = ''
    eventId = undefined
  }

  const processLine = (rawLine: string) => {
    if (rawLine === '') {
      dispatch()
      resetCurrentEvent()
      return
    }
    if (rawLine.startsWith(':')) return // 注释行
    const colon = rawLine.indexOf(':')
    const field = colon === -1 ? rawLine : rawLine.slice(0, colon)
    let value = colon === -1 ? '' : rawLine.slice(colon + 1)
    if (value.startsWith(' ')) value = value.slice(1)

    if (field === 'data') dataLines.push(value)
    else if (field === 'event') eventName = value
    else if (field === 'id' && !value.includes('\u0000')) eventId = value
    // retry 字段暂不处理：客户端不做自动重连，由调用方决定
  }

  return {
    get lastEventId() {
      return lastEventId
    },
    push(chunk: string) {
      // 统一换行：\r\n、裸 \r 都当作行结束
      buffer += chunk.replace(/\r\n|\r/g, '\n')
      let newline = buffer.indexOf('\n')
      while (newline !== -1) {
        processLine(buffer.slice(0, newline))
        buffer = buffer.slice(newline + 1)
        newline = buffer.indexOf('\n')
      }
    },
    reset() {
      buffer = ''
      resetCurrentEvent()
    },
  }
}

export interface ConnectSseOptions {
  url: string
  /** 额外请求头（如 Authorization） */
  headers?: Record<string, string>
  /** 首次连接即带上 Last-Event-ID */
  lastEventId?: string
  signal?: AbortSignal
  onEvent: (event: SseEvent) => void
  onOpen?: (response: Response) => void
  fetchImpl?: typeof fetch
  /** 请求方法；缺省 GET。发送消息/重新生成的流是 POST */
  method?: string
  /** 请求体（配合 method: POST 传 JSON 字符串） */
  body?: string
  /**
   * 非 2xx 响应的兜底：提供时由它决定如何抛错（如解析统一错误信封）；
   * 不提供时按默认行为抛普通错误。
   */
  onErrorResponse?: (response: Response) => unknown
}

/**
 * 打开 SSE 连接并阻塞式读取，直到流结束或被中断。
 * 中断时抛出原始 AbortError，调用方用 signal.aborted 区分。
 */
export async function connectSse(options: ConnectSseOptions): Promise<void> {
  const { url, headers = {}, lastEventId, signal, onEvent, onOpen } = options
  const fetchImpl = options.fetchImpl ?? fetch

  const requestHeaders: Record<string, string> = {
    Accept: 'text/event-stream',
    'Cache-Control': 'no-cache',
    ...headers,
  }
  if (lastEventId) requestHeaders['Last-Event-ID'] = lastEventId

  const response = await fetchImpl(url, {
    headers: requestHeaders,
    signal,
    method: options.method ?? 'GET',
    ...(options.body !== undefined ? { body: options.body } : {}),
  })
  if (!response.ok || !response.body) {
    if (options.onErrorResponse) await options.onErrorResponse(response)
    throw new Error(`SSE 连接失败（HTTP ${response.status}）`)
  }
  onOpen?.(response)

  const parser = createSseParser(onEvent)
  const reader = response.body.getReader()
  const decoder = new TextDecoder('utf-8')

  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      // 流式解码：多字节字符跨分片时不会乱码
      parser.push(decoder.decode(value, { stream: true }))
    }
    parser.push(decoder.decode())
  } finally {
    reader.releaseLock()
    parser.reset()
  }
}
