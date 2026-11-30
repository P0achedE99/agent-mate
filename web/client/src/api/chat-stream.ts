/**
 * 对话流（发送消息 / 重新生成）的 SSE 客户端。
 *
 * 两个接口都是 POST + JSON 请求体，响应是 text/event-stream；
 * 事件负载结构与 schema.d.ts 生成的 ChatStreamEvent 一致，
 * 但解析层只看 event 名与 data JSON，结构错误时 data 为 undefined 透传给上层。
 *
 * 开流前的校验错误（409 会话锁、429 并发超限、422 参数）以普通 JSON 信封
 * 返回，这里翻译成 ApiError 抛出，message 可直接展示。
 */
import { ApiError, apiUrl, getAccessToken, refreshSession } from './client'
import { connectSse, type SseEvent } from './sse'
import type { components } from './schema'

export type ChatStreamEvent = components['schemas']['ChatStreamEvent']

export type SendMessageBody = components['schemas']['SendMessageRequest']

export interface OpenChatStreamOptions {
  conversationId: string
  /** 重新生成的目标消息 ID；缺省表示发送新消息 */
  regenerateMessageId?: string
  body?: SendMessageBody
  /** 断线续传：上次收到的事件 ID */
  lastEventId?: string
  signal?: AbortSignal
  /** sseEvent 携带原始事件 id（Last-Event-ID 续传用），结构损坏时 data 为 undefined */
  onEvent: (event: ChatStreamEvent, sseEvent: SseEvent) => void
  /** 测试注入 */
  fetchImpl?: typeof fetch
}

function streamPath(options: OpenChatStreamOptions): string {
  if (options.regenerateMessageId) {
    return `/conversations/${options.conversationId}/messages/${options.regenerateMessageId}/regenerate`
  }
  return `/conversations/${options.conversationId}/messages`
}

/** 非 2xx：解析统一错误信封，抛出可直接展示的 ApiError */
async function raiseStreamError(response: Response): Promise<never> {
  let message = `请求失败（HTTP ${response.status}）`
  let code: string | undefined
  try {
    const contentType = response.headers.get('content-type') ?? ''
    if (contentType.includes('application/json')) {
      const body = (await response.json()) as { code?: number; message?: string }
      if (typeof body.code === 'number') code = String(body.code)
      message = body.message ?? message
    }
  } catch {
    /* 错误体解析失败时退回默认消息 */
  }
  throw new ApiError(message, response.status, code)
}

/**
 * 打开一次对话流并阻塞读取到流结束。事件经 onEvent 逐条派发；
 * 每个事件的自增 id 由解析器记录，需要续传时调用方取 lastEventId 回传。
 */
export async function openChatStream(options: OpenChatStreamOptions): Promise<void> {
  // P1-3：访问令牌缺失（闲置过期）先续期，避免必败的一次开流
  if (!getAccessToken()) {
    try {
      await refreshSession()
    } catch {
      /* 没有刷新令牌时照常尝试，让服务端给出明确 401 走下面的重试 */
    }
  }
  let authRetried = false
  for (;;) {
    const token = getAccessToken()
    const headers: Record<string, string> = {}
    if (token) headers.Authorization = `Bearer ${token}`
    try {
      await connectSse({
        url: apiUrl(streamPath(options)),
        method: 'POST',
        headers,
        body: options.body === undefined ? undefined : JSON.stringify(options.body),
        lastEventId: options.lastEventId,
        signal: options.signal,
        onEvent: (sseEvent) => {
          let payload: unknown
          try {
            payload = sseEvent.data ? JSON.parse(sseEvent.data) : undefined
          } catch {
            payload = undefined
          }
          options.onEvent({ event: sseEvent.event, data: payload } as ChatStreamEvent, sseEvent)
        },
        onErrorResponse: raiseStreamError,
        fetchImpl: options.fetchImpl,
      })
      return
    } catch (error) {
      // P1-3：401 说明访问令牌过期——续期一次后重放
      if (error instanceof ApiError && error.status === 401 && !authRetried) {
        authRetried = true
        await refreshSession()
        continue
      }
      throw error
    }
  }
}

/**
 * 契约扩展 E7：接入进行中的回答（等 openapi.yaml 收录后改用生成类型）。
 *
 * GET /conversations/{conversationId}/messages/{messageId}/stream：
 * 只读接口，不受会话 409 影响。事件名与数据结构和发送消息的流一致，
 * 以 message.start 开始、message.done 或 error 结束后服务端立即关流；
 * 支持 Last-Event-ID 续传；非本人会话/消息返回 404；生成已结束且事件流
 * 过期时只发一个终止事件。401 走「续期一次后重放」（与发送流一致）；
 * 404 原样抛给调用方静默处理。
 */
export interface OpenJoinStreamOptions {
  conversationId: string
  messageId: string
  lastEventId?: string
  signal?: AbortSignal
  onEvent: (event: ChatStreamEvent, sseEvent: SseEvent) => void
  fetchImpl?: typeof fetch
}

export async function openMessageJoinStream(options: OpenJoinStreamOptions): Promise<void> {
  if (!getAccessToken()) {
    try {
      await refreshSession()
    } catch {
      /* 没令牌也照常尝试，让服务端给出明确 401 走下面的续期重试 */
    }
  }
  let authRetried = false
  for (;;) {
    const token = getAccessToken()
    const headers: Record<string, string> = {}
    if (token) headers.Authorization = `Bearer ${token}`
    try {
      await connectSse({
        url: apiUrl(
          `/conversations/${options.conversationId}/messages/${options.messageId}/stream`,
        ),
        headers,
        lastEventId: options.lastEventId,
        signal: options.signal,
        onEvent: (sseEvent) => {
          let payload: unknown
          try {
            payload = sseEvent.data ? JSON.parse(sseEvent.data) : undefined
          } catch {
            payload = undefined
          }
          options.onEvent({ event: sseEvent.event, data: payload } as ChatStreamEvent, sseEvent)
        },
        onErrorResponse: raiseStreamError,
        fetchImpl: options.fetchImpl,
      })
      return
    } catch (error) {
      if (error instanceof ApiError && error.status === 401 && !authRetried) {
        authRetried = true
        await refreshSession()
        continue
      }
      throw error
    }
  }
}
