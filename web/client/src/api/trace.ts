/**
 * 运行轨迹接口（调试模式开启时生成的生成过程记录，契约见 openapi.yaml
 * 的 getMessageTrace）。读取要求当前用户偏好 debug_mode 打开，否则一律
 * 404；生成时调试没打开的消息也没有轨迹（同样 404），调用方按 404 展示
 * 「没有轨迹」而不是错误。
 *
 * 传输对象转成驼峰的客户端模型；统一信封 { code, message, data } 在
 * client 层解包，这里直接拿 data。
 */
import { apiGet } from './client'
import type { components } from './schema'

type TraceDto = components['schemas']['MessageTrace']
type TracePayloadDto = components['schemas']['MessageTracePayload']
type TraceContextDto = components['schemas']['MessageTraceContext']
type TraceSegmentDto = components['schemas']['MessageTraceSegment']
type TraceMemoryDto = components['schemas']['MessageTraceMemory']
type TraceKnowledgeChunkDto = components['schemas']['MessageTraceKnowledgeChunk']
type TraceSkillDto = components['schemas']['MessageTraceSkill']
type TraceEventDto = components['schemas']['MessageTraceEvent']
type TraceRoundDto = components['schemas']['MessageTraceRound']
type TraceToolCallDto = components['schemas']['MessageTraceToolCall']
type TraceTotalsDto = components['schemas']['MessageTraceTotals']

/** 系统提示词的一个分段（名称 + 字符数） */
export interface TraceSegment {
  name: string
  chars: number
}

/** 注入的一条记忆（内容预览） */
export interface TraceMemory {
  id: string
  type: string
  preview: string
}

/** 注入的一个知识库分块（预览 + 相似度得分） */
export interface TraceKnowledgeChunk {
  knowledgeBaseId: string
  documentId: string
  chunkId: string
  score: number | null
  preview: string
}

/** 注入正文的一条技能包 */
export interface TraceSkill {
  id: string | null
  name: string
}

/** 历史回放统计 */
export interface TraceHistory {
  replayedMessages: number
  estimatedTokens: number
  trimmedMessages: number
  summaryUsed: boolean
}

/** 一条诊断事件（名称 + 中文说明） */
export interface TraceEvent {
  name: string
  detail: string
}

/** 上下文组装快照：本轮生成「往上下文里注入了什么」的完整记录 */
export interface TraceContext {
  systemPromptSegments: TraceSegment[]
  memories: TraceMemory[]
  knowledgeChunks: TraceKnowledgeChunk[]
  skills: TraceSkill[]
  history: TraceHistory
  systemPrompt: string
  events: TraceEvent[]
}

/** 一次工具调用的全文记录（结果超长被服务端截断到 4 KB） */
export interface TraceToolCall {
  callId: string
  toolName: string
  arguments: Record<string, unknown>
  success: boolean
  /** 是否被跳过（未执行）：到达工具轮数上限或运行被停止 */
  skipped: boolean
  result: string
  resultTruncated: boolean
  durationMs: number
}

/** 一轮模型调用及其工具执行 */
export interface TraceRound {
  round: number
  model: string
  inputTokens: number
  outputTokens: number
  cost: string | null
  durationMs: number
  finishReason: string
  toolCalls: TraceToolCall[]
}

/** 整次生成的汇总 */
export interface TraceTotals {
  rounds: number
  maxRounds: number
  inputTokens: number
  outputTokens: number
  cost: string | null
  durationMs: number
  finalStatus: 'completed' | 'stopped' | 'failed'
  error: string | null
}

/** 一次生成的运行轨迹本体 */
export interface TracePayload {
  context: TraceContext
  rounds: TraceRound[]
  totals: TraceTotals
}

/** 一条助手消息的运行轨迹（含落库时间） */
export interface MessageTrace {
  messageId: string
  conversationId: string
  createdAt: string
  trace: TracePayload
}

function mapContext(dto: TraceContextDto): TraceContext {
  return {
    systemPromptSegments: (dto.system_prompt_segments ?? []).map((s: TraceSegmentDto) => ({
      name: s.name,
      chars: s.chars,
    })),
    memories: (dto.memories ?? []).map((m: TraceMemoryDto) => ({
      id: m.id,
      type: m.type,
      preview: m.preview,
    })),
    knowledgeChunks: (dto.knowledge_chunks ?? []).map((k: TraceKnowledgeChunkDto) => ({
      knowledgeBaseId: k.knowledge_base_id,
      documentId: k.document_id,
      chunkId: k.chunk_id,
      score: k.score ?? null,
      preview: k.preview,
    })),
    skills: (dto.skills ?? []).map((s: TraceSkillDto) => ({ id: s.id ?? null, name: s.name })),
    history: {
      replayedMessages: dto.history?.replayed_messages ?? 0,
      estimatedTokens: dto.history?.estimated_tokens ?? 0,
      trimmedMessages: dto.history?.trimmed_messages ?? 0,
      summaryUsed: dto.history?.summary_used ?? false,
    },
    systemPrompt: dto.system_prompt,
    events: (dto.events ?? []).map((e: TraceEventDto) => ({ name: e.name, detail: e.detail })),
  }
}

function mapRound(dto: TraceRoundDto): TraceRound {
  return {
    round: dto.round,
    model: dto.model,
    inputTokens: dto.input_tokens,
    outputTokens: dto.output_tokens,
    cost: dto.cost ?? null,
    durationMs: dto.duration_ms,
    finishReason: dto.finish_reason,
    toolCalls: (dto.tool_calls ?? []).map((c: TraceToolCallDto) => ({
      callId: c.call_id,
      toolName: c.tool_name,
      arguments: (c.arguments ?? {}) as Record<string, unknown>,
      success: c.success ?? false,
      skipped: c.skipped ?? false,
      result: c.result ?? '',
      resultTruncated: c.result_truncated ?? false,
      durationMs: c.duration_ms ?? 0,
    })),
  }
}

function mapTrace(dto: TraceDto): MessageTrace {
  const payload: TracePayloadDto = dto.trace
  return {
    messageId: dto.message_id,
    conversationId: dto.conversation_id,
    createdAt: dto.created_at,
    trace: {
      context: mapContext(payload.context),
      rounds: (payload.rounds ?? []).map(mapRound),
      totals: mapTotals(payload.totals),
    },
  }
}

function mapTotals(dto: TraceTotalsDto): TraceTotals {
  return {
    rounds: dto.rounds,
    maxRounds: dto.max_rounds,
    inputTokens: dto.input_tokens,
    outputTokens: dto.output_tokens,
    cost: dto.cost ?? null,
    durationMs: dto.duration_ms,
    finalStatus: dto.final_status,
    error: dto.error ?? null,
  }
}

/**
 * 读取一条助手消息的运行轨迹。debug_mode 关闭或生成时没有记录时后端返回
 * 404（ApiError.status === 404），调用方据此展示「没有轨迹」文案。
 */
export async function apiGetMessageTrace(
  conversationId: string,
  messageId: string,
): Promise<MessageTrace> {
  const data = await apiGet<TraceDto>(
    `/conversations/${encodeURIComponent(conversationId)}/messages/${encodeURIComponent(messageId)}/trace`,
  )
  return mapTrace(data)
}
