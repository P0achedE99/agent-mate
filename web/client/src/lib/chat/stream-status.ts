/**
 * 流式消息的状态行推导（首字前给用户可感的进度，产品口径：只暴露
 * 「思考中 / 调用工具中」两个阶段，不暴露「正在检索知识库」这类内部阶段名——
 * 知识库检索对用户不可见，命中结果走引用卡片展示）。
 *
 * 纯函数：只读入参、返回新值，供 MessageItem 每次渲染推导，便于表驱动单测。
 */
import type { ToolCallRecord } from '@/api/conversations'

/** 状态行阶段：thinking 思考中 / tooling 调用工具中 */
export type StreamPhase = 'thinking' | 'tooling'

export interface StreamStatusInput {
  /** 本条消息正在流式生成（message.start 之后、done 之前） */
  streaming: boolean
  /** 已收到的正文；空白增量不算正文（避免状态行被一个空白分片提前闪灭） */
  content: string
  /** 工具调用记录（含尚未返回结果的与待确认的） */
  toolCalls: Pick<ToolCallRecord, 'success' | 'confirm'>[]
}

/**
 * 推导当前应显示的状态行阶段：
 * - 非流式（历史消息 / 已结束）→ null 不显示；
 * - 正文已开始（首字到达）→ null 不显示，让位给正文实时渲染；
 * - 有工具调用尚未全部返回结果（或处于待确认态）→ 调用工具中；
 * - 其余（含工具结果已回、正文未出的轮次间隙）→ 思考中。
 */
export function deriveStreamStatus(input: StreamStatusInput): StreamPhase | null {
  if (!input.streaming) return null
  if (input.content.trim().length > 0) return null
  // success === null 即「尚未返回」；confirm 非空即处于确认窗口（此刻必然
  // 也无结果，双条件是为确认态单独命中时不依赖 success 的取值）
  const toolInFlight = input.toolCalls.some((call) => call.success === null || call.confirm != null)
  return toolInFlight ? 'tooling' : 'thinking'
}
