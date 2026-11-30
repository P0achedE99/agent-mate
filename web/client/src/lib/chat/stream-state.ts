/**
 * 对话流事件归并：把 ChatStreamEvent 序列归并成一条助手消息的草稿状态。
 *
 * 事件契约（openapi.yaml ChatStreamEvent）：以 message.start 开始，
 * message.done 或 error 结束，ping 为心跳；thinking.delta / message.delta
 * 是文本增量；tool.call → tool.result 按 call_id 配对；usage 是用量；
 * knowledge.hit 命中的知识库分块并入引用；attachment.status 是文档附件的
 * 提取结果（目标用户消息，原样记在草稿上，由视图写回消息表）；
 * confirm.required 是敏感工具的待确认事件（与 tool.call 同形），登记客户端
 * 确认态挂在工具调用记录上，回答经确认接口提交，tool.result 到达即清除。
 *
 * 纯函数：applyStreamEvent 返回新对象，不改动入参；未知事件安全忽略。
 */
import type { ChatStreamEvent } from '@/api/chat-stream'
import type {
  Attachment,
  ChatMessage,
  Citation,
  MessageUsage,
  ToolCallConfirmState,
  ToolCallRecord,
} from '@/api/conversations'
import { mapCitation } from '@/api/conversations'

export type FinishReason = 'stop' | 'length' | 'tool_limit' | 'cancelled'

/** 敏感操作的确认等待窗口：与服务端「最长等 5 分钟，超时按拒绝」对齐 */
export const CONFIRM_WINDOW_MS = 5 * 60 * 1000

/** applyStreamEvent 的可选参数（测试注入时钟用） */
export interface StreamEventOptions {
  /** confirm.required 登记确认态时的时刻（毫秒）；缺省取当前时间 */
  now?: number
}

/** 流事件 attachment.status 里单个文档附件的提取结果（camelCase 形状） */
export interface AttachmentTextStatus {
  fileId: string
  textStatus: 'ready' | 'failed'
  pageCount: number
  charCount: number
}

/** 流事件 attachment.status 的数据：文档附件提取结果已写回的用户消息与各附件状态 */
export interface AttachmentStatusData {
  messageId: string
  attachments: AttachmentTextStatus[]
}

/** 草稿状态：streaming 表示流进行中，done 表示流已终结 */
export interface StreamDraft {
  phase: 'idle' | 'streaming' | 'done'
  messageId: string | null
  model: string | null
  reasoning: string
  content: string
  toolCalls: ToolCallRecord[]
  citations: Citation[]
  usage: MessageUsage | null
  finishReason: FinishReason | null
  error: { code: number; message: string } | null
  /**
   * 最近一次 attachment.status 事件的内容。事件目标是用户消息而非本条助手
   * 草稿，视图读到它后按 message_id（解析乐观临时 ID）+ file_id 写回消息表
   */
  attachmentStatus: AttachmentStatusData | null
  /**
   * 旁观接入路径（另一台设备发起的生成）为 true：confirm.required 只展示
   * 只读卡，不在本机重复弹确认——另一个设备可能已经回答
   */
  confirmReadonly: boolean
}

export function createStreamDraft(options: { confirmReadonly?: boolean } = {}): StreamDraft {
  return {
    phase: 'idle',
    messageId: null,
    model: null,
    reasoning: '',
    content: '',
    toolCalls: [],
    citations: [],
    usage: null,
    finishReason: null,
    error: null,
    attachmentStatus: null,
    confirmReadonly: options.confirmReadonly ?? false,
  }
}

/** 消息状态推导：cancelled → stopped，error → failed，其余 → completed */
export function draftStatus(draft: StreamDraft): 'generating' | 'completed' | 'stopped' | 'failed' {
  if (draft.phase !== 'done') return 'generating'
  if (draft.error) return 'failed'
  return draft.finishReason === 'cancelled' ? 'stopped' : 'completed'
}

function upsertToolCall(toolCalls: ToolCallRecord[], record: ToolCallRecord): ToolCallRecord[] {
  const index = toolCalls.findIndex((t) => t.callId === record.callId)
  if (index === -1) return [...toolCalls, record]
  const next = [...toolCalls]
  next[index] = record
  return next
}

/**
 * 停止生成：在途确认一律按拒绝（服务端语义），本地先把待确认卡置为已停止；
 * 已提交（answered，确认卡提交成功时回写到记录上）与已失效（invalid）的
 * 卡片保持原状态，等 tool.result 收起。
 */
export function markConfirmsStopped(draft: StreamDraft): StreamDraft {
  let changed = false
  const toolCalls = draft.toolCalls.map((call) => {
    if (call.confirm?.status !== 'pending') return call
    changed = true
    return { ...call, confirm: { ...call.confirm, status: 'stopped' as const } }
  })
  return changed ? { ...draft, toolCalls } : draft
}

/** 应用一个流事件，返回新的草稿对象 */
export function applyStreamEvent(
  draft: StreamDraft,
  event: ChatStreamEvent,
  options: StreamEventOptions = {},
): StreamDraft {
  const data = (event as { data?: unknown }).data as Record<string, unknown> | undefined
  switch (event.event) {
    case 'message.start': {
      if (!data) return draft
      return {
        ...draft,
        phase: 'streaming',
        messageId: String(data.message_id ?? ''),
        model: data.model != null ? String(data.model) : draft.model,
      }
    }
    case 'thinking.delta': {
      const delta = typeof data?.delta === 'string' ? data.delta : ''
      if (!delta) return draft
      return { ...draft, reasoning: draft.reasoning + delta }
    }
    case 'message.delta': {
      const delta = typeof data?.delta === 'string' ? data.delta : ''
      if (!delta) return draft
      return { ...draft, content: draft.content + delta }
    }
    case 'knowledge.hit': {
      const chunks = Array.isArray(data?.chunks) ? (data.chunks as Citation[]) : []
      if (chunks.length === 0) return draft
      // 按 chunk_id 去重（联网引用没有 chunk_id，按 url 去重），保持后端给出的
      // 顺序：自动检索与工具检索可能先后命中同一分块，不去重会让卡片序号
      // 与正文 [n] 标注错位。收尾另有落库消息的 citations 兜底
      const seenChunks = new Set(
        draft.citations.map((c) => c.chunkId).filter((id): id is string => id !== null),
      )
      const seenUrls = new Set(
        draft.citations
          .filter((c) => c.chunkId === null)
          .map((c) => c.url)
          .filter((url): url is string => url !== null),
      )
      const merged: Citation[] = []
      for (const chunk of chunks) {
        const citation = mapCitation(chunk)
        if (citation.chunkId !== null) {
          if (seenChunks.has(citation.chunkId)) continue
          seenChunks.add(citation.chunkId)
        } else if (citation.url !== null) {
          if (seenUrls.has(citation.url)) continue
          seenUrls.add(citation.url)
        }
        merged.push(citation)
      }
      if (merged.length === 0) return draft
      return { ...draft, citations: [...draft.citations, ...merged] }
    }
    case 'attachment.status': {
      if (!data || typeof data.message_id !== 'string') return draft
      const raw = Array.isArray(data.attachments) ? data.attachments : []
      // 解析层只保证 data 是对象（chat-stream.ts），逐项防御性转换，脏数据跳过；
      // 提取失败（failed）同样写入：卡片要能显示「无法读取」
      const statuses: AttachmentTextStatus[] = []
      for (const item of raw) {
        const candidate = item as {
          file_id?: unknown
          text_status?: unknown
          page_count?: unknown
          char_count?: unknown
        }
        if (
          typeof candidate.file_id !== 'string' ||
          (candidate.text_status !== 'ready' && candidate.text_status !== 'failed')
        ) {
          continue
        }
        statuses.push({
          fileId: candidate.file_id,
          textStatus: candidate.text_status,
          pageCount: Number(candidate.page_count ?? 0),
          charCount: Number(candidate.char_count ?? 0),
        })
      }
      return {
        ...draft,
        attachmentStatus: { messageId: data.message_id, attachments: statuses },
      }
    }
    case 'tool.call':
    case 'confirm.required': {
      if (!data || typeof data.call_id !== 'string') return draft
      const existing = draft.toolCalls.find((t) => t.callId === data.call_id)
      // confirm.required 登记待确认态（倒计时按事件到达时刻起算）；重复事件
      // 保留已有确认态（断线续传会重放未答复的 confirm.required，重置起点
      // 会让倒计时比服务端窗口更长）。确认态只挂内存草稿：tool.result 即清除
      const confirm: ToolCallConfirmState | null =
        event.event === 'confirm.required'
          ? (existing?.confirm ?? {
              status: 'pending',
              approved: null,
              requestedAt: options.now ?? Date.now(),
              error: null,
              readonly: draft.confirmReadonly,
            })
          : (existing?.confirm ?? null)
      return {
        ...draft,
        toolCalls: upsertToolCall(draft.toolCalls, {
          callId: data.call_id,
          toolName: typeof data.tool_name === 'string' ? data.tool_name : '',
          arguments: (data.arguments ?? {}) as Record<string, unknown>,
          // 乱序容错：result 先到时保留其结果
          success: existing?.success ?? null,
          resultSummary: existing?.resultSummary ?? null,
          ...(confirm ? { confirm } : {}),
        }),
      }
    }
    case 'tool.result': {
      if (!data || typeof data.call_id !== 'string') return draft
      const existing = draft.toolCalls.find((t) => t.callId === data.call_id)
      const record: ToolCallRecord = {
        callId: data.call_id,
        toolName: existing?.toolName ?? '',
        arguments: existing?.arguments ?? {},
        success: data.success === true,
        resultSummary: typeof data.summary === 'string' ? data.summary : null,
        // 结果已定：确认态清除（undefined 让记录回到落库同形），确认卡收起为
        // 普通过程行，拒绝/超时的摘要原样显示
        confirm: undefined,
      }
      return { ...draft, toolCalls: upsertToolCall(draft.toolCalls, record) }
    }
    case 'usage': {
      if (!data) return draft
      return {
        ...draft,
        usage: {
          inputTokens: Number(data.input_tokens ?? 0),
          outputTokens: Number(data.output_tokens ?? 0),
          cost: typeof data.cost === 'string' ? data.cost : null,
        },
      }
    }
    case 'message.done': {
      if (!data) return draft
      const reason = data.finish_reason as FinishReason | undefined
      return {
        ...draft,
        phase: 'done',
        finishReason: reason ?? 'stop',
      }
    }
    case 'error': {
      if (!data) return draft
      return {
        ...draft,
        phase: 'done',
        error: {
          code: Number(data.code ?? 0),
          message: typeof data.message === 'string' ? data.message : '生成失败，请稍后再试',
        },
      }
    }
    // ping 与未识别的事件（含 M1 未用的 task.update / confirm 类扩展）不改变状态
    default:
      return draft
  }
}

/**
 * 把 attachment.status 的提取结果按 file_id 合并进一条用户消息。
 * 只改能对上 file_id 的附件；message_id 的解析（含乐观临时 ID 换正式 ID）
 * 由调用方完成，这里不再校验，否则临时消息场景会漏更新。
 */
export function applyAttachmentStatus(
  message: ChatMessage,
  status: AttachmentStatusData,
): ChatMessage {
  if (status.attachments.length === 0) return message
  let changed = false
  const attachments = message.attachments.map((attachment) => {
    const found = status.attachments.find((item) => item.fileId === attachment.fileId)
    if (!found) return attachment
    changed = true
    const next: Attachment = {
      ...attachment,
      textStatus: found.textStatus,
      pageCount: found.pageCount,
      charCount: found.charCount,
    }
    return next
  })
  return changed ? { ...message, attachments } : message
}

/**
 * 收尾替换（message.created / 刷新拉到的落库消息）时的附件状态合并。
 * 用户消息的 message.created 快照发布于提取开始前（text_status 尚未写回，
 * 为 null），可能晚于 attachment.status 到达；直接整条替换会把已收到的事件
 * 结果冲掉。状态只会从「无」到「有」单向变化：落库快照带值（如刷新后重新
 * 拉取）以落库为准，快照为空则保留本地已有状态。
 */
export function mergeAttachmentStatus(incoming: ChatMessage, existing?: ChatMessage): ChatMessage {
  if (!existing) return incoming
  const attachments = incoming.attachments.map((attachment) => {
    if (attachment.textStatus !== null) return attachment
    const previous = existing.attachments.find((item) => item.fileId === attachment.fileId)
    if (!previous || previous.textStatus === null) return attachment
    return {
      ...attachment,
      textStatus: previous.textStatus,
      pageCount: previous.pageCount,
      charCount: previous.charCount,
    }
  })
  return { ...incoming, attachments }
}

/**
 * 增量归并器：把连续的文本增量攒起来，按帧回调批量应用，
 * 避免每个 SSE 分片都触发一次完整渲染。
 */
export interface DeltaCoalescer {
  push(event: ChatStreamEvent): void
  /** 立即把攒着的增量刷给回调 */
  flush(): void
  /** 是否还有未刷出的增量 */
  hasPending(): boolean
  dispose(): void
}

const DELTA_EVENTS = new Set(['thinking.delta', 'message.delta'])

export function createDeltaCoalescer(
  flush: (buffered: ChatStreamEvent[]) => void,
  schedule: (callback: () => void) => void = defaultSchedule,
): DeltaCoalescer {
  let buffer: ChatStreamEvent[] = []
  let scheduled = false

  const runFlush = () => {
    scheduled = false
    if (buffer.length === 0) return
    const batch = buffer
    buffer = []
    flush(batch)
  }

  return {
    push(event) {
      buffer.push(event)
      if (scheduled) return
      scheduled = true
      schedule(runFlush)
    },
    flush() {
      if (scheduled) {
        // 测试与卸载场景：不等帧回调，立即刷出
        scheduled = false
      }
      runFlush()
    },
    hasPending() {
      return buffer.length > 0
    },
    dispose() {
      scheduled = false
      buffer = []
    },
  }
}

/** 非增量事件直接同步处理；增量事件走动画帧归并 */
export function defaultSchedule(callback: () => void): void {
  if (typeof requestAnimationFrame === 'function') requestAnimationFrame(callback)
  else setTimeout(callback, 16)
}

export function isDeltaEvent(event: ChatStreamEvent): boolean {
  return DELTA_EVENTS.has(event.event)
}
