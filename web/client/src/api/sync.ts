/**
 * 同步通道（GET /api/v1/events）客户端。
 *
 * 要带 Authorization 头，所以用 fetch 流式读取（不能用原生 EventSource）。
 * 自动重连：指数退避（1s 起、上限 30s），连接成功即重置；页面重新可见时
 * 立即重连；重连一律带 Last-Event-ID 让服务端补发错过的事件。
 *
 * 事件按名字分发给注册的处理器，通道不理解业务语义，事件取舍由调用方决定。
 * knowledge_document.updated 是知识库文档处理进度的推送；notification.received
 * 与 automation.completed 由通知中心、自动化页经订阅表消费；device.revoked
 * 由调用方处理后可调用 close() 结束通道；agent_task.progress 由自主任务页经
 * 订阅表消费（stores/sync 分发）；ping 目前没有对应界面，分发后无人处理即被忽略。
 */
import { apiUrl, getAccessToken, refreshSession } from './client'
import { connectSse } from './sse'
import type { components } from './schema'

export type SyncStreamEvent = components['schemas']['SyncStreamEvent']

export interface SyncHandlers {
  onEvent?: (event: SyncStreamEvent) => void
  /** 连接状态变化（connecting / open / closed / waiting），界面可提示重连中 */
  onStateChange?: (state: SyncConnectionState) => void
  /** 测试注入 */
  fetchImpl?: typeof fetch
}

export type SyncConnectionState = 'idle' | 'connecting' | 'open' | 'waiting' | 'closed'

const BACKOFF_INITIAL_MS = 1000
const BACKOFF_MAX_MS = 30_000
/** 连接稳定存活该时长后，才把退避重置回初值：短暂「连上即断」不重置 */
const STABLE_MS = 10_000
/** 页面可见时超过该时长没有任何帧就主动重连（服务端心跳 25 秒，留足余量） */
const IDLE_RECONNECT_MS = 90_000
/** 建立连接（等到响应头）的超时 */
const OPEN_TIMEOUT_MS = 15_000

export interface SyncChannel {
  /** 启动通道（幂等） */
  start(): void
  /** 关闭通道：登出或 device.revoked 后调用，不再重连 */
  close(): void
  /** 当前状态 */
  state: SyncConnectionState
}

export function createSyncChannel(handlers: SyncHandlers): SyncChannel {
  const controller = new AbortController()
  let closed = false
  let started = false
  let connecting = false
  let backoffMs = BACKOFF_INITIAL_MS
  let lastEventId = ''
  let state: SyncConnectionState = 'idle'
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null
  let openedAt = 0
  let lastFrameAt = 0
  let renewRetries = 0
  /** fetch 是否接受当前 realm 的 AbortSignal（不匹配时自动降级） */
  let passSignalToFetch = true

  const preferredFetch = handlers.fetchImpl ?? fetch

  function setState(next: SyncConnectionState) {
    if (state === next) return
    state = next
    handlers.onStateChange?.(next)
  }

  async function connectOnce(): Promise<void> {
    if (closed || connecting) return
    connecting = true
    setState('connecting')
    void preferredFetch
    // 访问令牌缺失（如闲置过期）先续期再连，避免必然 401
    if (!getAccessToken()) {
      try {
        await refreshSession()
      } catch {
        /* 没令牌也照常尝试，让服务端给出明确 401 走下面的续期重试 */
      }
    }
    const token = getAccessToken()
    const headers: Record<string, string> = {}
    if (token) headers.Authorization = `Bearer ${token}`
    // 建连超时只约束到响应头，收到响应头就解除
    const openController = new AbortController()
    const openTimer = setTimeout(() => openController.abort(), OPEN_TIMEOUT_MS)
    let authRetry = false
    try {
      await connectSse({
        url: apiUrl('/events'),
        headers,
        lastEventId: lastEventId || undefined,
        signal: controller.signal,
        // 建连超时经 openController 注入；若运行环境把 AbortController 换成了
        // 与 fetch 不同源的实现（jsdom 测试环境），首次失败后自动降级为不带
        // signal 的请求（此时建连超时与 close 的立即中止退化，由重连兜底）
        fetchImpl: (input, init) => {
          const base = init ?? {}
          // 降级时必须把 connectSse 传入的 signal 一并剥掉，否则仍然跨 realm
          const requestInit = passSignalToFetch
            ? { ...base, signal: base.signal ?? openController.signal }
            : (() => {
                const { signal: _ignored, ...rest } = base
                return rest
              })()
          const pending = fetch(String(input), requestInit)
          pending.catch((error) => {
            if (String(error?.message ?? '').includes('AbortSignal')) passSignalToFetch = false
          })
          return pending
        },
        onOpen: () => {
          openedAt = Date.now()
          lastFrameAt = openedAt
          setState('open')
        },
        onEvent: (sseEvent) => {
          lastFrameAt = Date.now()
          if (sseEvent.id) lastEventId = sseEvent.id
          let payload: unknown
          try {
            payload = sseEvent.data ? JSON.parse(sseEvent.data) : undefined
          } catch {
            payload = undefined
          }
          // 处理器抛异常不能向外传播：外层是 SSE 读循环，冒泡会把整条
          // 连接判为故障而断开重连；记日志后继续读后续事件
          try {
            handlers.onEvent?.({ event: sseEvent.event, data: payload } as SyncStreamEvent)
          } catch (error) {
            if (import.meta.env.DEV) {
              console.warn(`[sync] 事件 ${sseEvent.event} 分发失败，已跳过`, error)
            }
          }
        },
        onErrorResponse: (response) => {
          // 401 说明访问令牌过期——续期一次后立即重连，不算退避故障
          if (response.status === 401 && renewRetries < 2) {
            renewRetries += 1
            authRetry = true
            return refreshSession().then(
              () => undefined,
              () => undefined,
            )
          }
          throw new Error(`SSE 连接失败（HTTP ${response.status}）`)
        },
      })
      // 服务端正常关流（如网关超时）：按可重连处理
      scheduleReconnect()
    } catch {
      scheduleReconnect()
    } finally {
      clearTimeout(openTimer)
      connecting = false
      if (authRetry) {
        // 续期后立即重连（不受退避影响），最多连续两次
        setTimeout(() => void connectOnce(), 0)
      } else if (openedAt > 0 && Date.now() - openedAt > STABLE_MS) {
        // 连接稳定存活过一段时间，才重置退避与续期计数
        renewRetries = 0
        backoffMs = BACKOFF_INITIAL_MS
      }
    }
  }

  function scheduleReconnect() {
    if (closed) return
    setState('waiting')
    if (reconnectTimer) clearTimeout(reconnectTimer)
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null
      void connectOnce()
    }, backoffMs)
    backoffMs = Math.min(backoffMs * 2, BACKOFF_MAX_MS)
  }

  function onVisible() {
    // 页面重新可见：未连接就立即重连；已连接但空闲超过阈值（半开连接）也重连
    if (closed || document.visibilityState !== 'visible') return
    if (connecting) return
    if (state === 'open' && Date.now() - lastFrameAt < IDLE_RECONNECT_MS) return
    if (reconnectTimer) {
      clearTimeout(reconnectTimer)
      reconnectTimer = null
    }
    if (state === 'open') controller.abort()
    void connectOnce()
  }

  // 空闲巡检：页面可见时每 30 秒检查一次是否有帧
  const idleTimer = setInterval(() => {
    if (closed || document.visibilityState !== 'visible' || connecting) return
    if (state === 'open' && Date.now() - lastFrameAt > IDLE_RECONNECT_MS) {
      controller.abort()
      void connectOnce()
    }
  }, 30_000)

  return {
    start() {
      if (started || closed) return
      started = true
      document.addEventListener('visibilitychange', onVisible)
      void connectOnce()
    },
    close() {
      if (closed) return
      closed = true
      if (reconnectTimer) clearTimeout(reconnectTimer)
      clearInterval(idleTimer)
      document.removeEventListener('visibilitychange', onVisible)
      controller.abort()
      setState('closed')
    },
    get state() {
      return state
    },
  }
}
