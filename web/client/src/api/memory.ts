/**
 * 长期记忆接口（memory 组，E 节）。
 *
 * 传输对象转成驼峰客户端模型；导出接口的响应不是统一响应包，直接返回 blob。
 */
import { apiDelete, apiGet, apiPatch, apiPost, apiPut } from './client'
import type { components } from './schema'
import { downloadBlob } from '@/lib/download'

type MemoryDto = components['schemas']['Memory']
type MemorySettingsDto = components['schemas']['MemorySettings']
type UserProfileDto = components['schemas']['UserProfile']

export type MemoryType = components['schemas']['MemoryType']
export type MemoryStatus = components['schemas']['MemoryStatus']
export type MemoryScope = components['schemas']['MemoryScope']

export interface MemoryItem {
  id: string
  type: MemoryType
  content: string
  /** 敏感信息（健康、财务、感情、他人隐私等），仅明确要求时保存 */
  sensitive: boolean
  /** 用户明确要求保存 */
  explicit: boolean
  pinned: boolean
  status: MemoryStatus
  /** 所属记忆池：global 全局 / isolated 某个智能体独立 */
  scope: MemoryScope
  /** 所属智能体 ID；全局池记忆为 null */
  agentId: string | null
  /** 来源会话 ID；手动新增为 null */
  sourceConversationId: string | null
  createdAt: string
  updatedAt: string
  lastUsedAt: string | null
}

export interface MemoryListQuery {
  type?: MemoryType
  status?: MemoryStatus
  q?: string
  pinned?: boolean
  page?: number
  pageSize?: number
  /** 指定自建智能体的独立记忆池；缺省查全局池 */
  agentId?: string
}

export interface Paged<T> {
  list: T[]
  total: number
  page: number
  pageSize: number
}

function mapMemory(dto: MemoryDto): MemoryItem {
  return {
    id: dto.id,
    type: dto.type,
    content: dto.content,
    sensitive: dto.sensitive,
    explicit: dto.explicit,
    pinned: dto.pinned,
    status: dto.status,
    scope: dto.scope ?? 'global',
    agentId: dto.agent_id ?? null,
    sourceConversationId: dto.source_conversation_id ?? null,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
    lastUsedAt: dto.last_used_at ?? null,
  }
}

export interface MemorySettings {
  enabled: boolean
  counts: { profile: number; preference: number; ongoing: number; event: number; total: number }
}

/** 记忆设置与各类型生效中条数（无设置记录视为开启） */
export async function apiGetMemorySettings(): Promise<MemorySettings> {
  const data = await apiGet<MemorySettingsDto>('/memory/settings')
  return { enabled: data.enabled, counts: { ...data.counts } }
}

/** 修改记忆总开关 */
export async function apiUpdateMemorySettings(enabled: boolean): Promise<MemorySettings> {
  const data = await apiPut<MemorySettingsDto>('/memory/settings', { enabled })
  return { enabled: data.enabled, counts: { ...data.counts } }
}

export async function apiListMemories(query: MemoryListQuery = {}): Promise<Paged<MemoryItem>> {
  const params = new URLSearchParams()
  if (query.type) params.set('type', query.type)
  if (query.status) params.set('status', query.status)
  if (query.q) params.set('q', query.q)
  if (query.pinned !== undefined) params.set('pinned', String(query.pinned))
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  if (query.agentId) params.set('agent_id', query.agentId)
  const qs = params.toString()
  const data = await apiGet<{ list: MemoryDto[]; total: number; page: number; page_size: number }>(
    `/memories${qs ? `?${qs}` : ''}`,
  )
  return {
    list: data.list.map(mapMemory),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export interface MemoryCreateInput {
  type: MemoryType
  content: string
  /** 写入某个 isolated 自建智能体的独立池；缺省写全局池（global 智能体带 ID 会 422） */
  agentId?: string
}

/** 手动新增：视为明确要求保存，保存后立即生效并置顶；硬拦截（密码等）返回 422 */
export async function apiCreateMemory(input: MemoryCreateInput): Promise<MemoryItem> {
  const dto = await apiPost<MemoryDto>('/memories', {
    type: input.type,
    content: input.content,
    ...(input.agentId ? { agent_id: input.agentId } : {}),
  })
  return mapMemory(dto)
}

export interface MemoryUpdateInput {
  content?: string
  type?: MemoryType
  pinned?: boolean
  status?: MemoryStatus
}

export async function apiUpdateMemory(id: string, patch: MemoryUpdateInput): Promise<MemoryItem> {
  const dto = await apiPatch<MemoryDto>(`/memories/${id}`, patch as Record<string, unknown>)
  return mapMemory(dto)
}

export async function apiDeleteMemory(id: string): Promise<void> {
  await apiDelete(`/memories/${id}`)
}

/** 全部清空：返回实际删除的条数（含归档与禁用） */
export async function apiClearMemories(): Promise<number> {
  const data = await apiPost<{ deleted: number }>('/memories/clear')
  return data.deleted
}

/**
 * 导出生效中的记忆为 JSON 文件下载（非统一响应包）。
 * objectURL 生命周期走全站统一的 downloadBlob（延迟释放）。
 */
export async function exportMemories(): Promise<void> {
  const response = await fetch('/api/v1/memories/export')
  if (!response.ok) throw new Error(`导出失败（HTTP ${response.status}）`)
  const blob = await response.blob()
  downloadBlob(blob, 'memories.json')
}

export interface MemorySource {
  conversationId: string
  conversationTitle: string
  conversationDeleted: boolean
  messageId: string
  snippet: string
}

/** 记忆来源：从哪个会话、哪条消息提炼而来 */
export async function apiGetMemorySource(id: string): Promise<MemorySource> {
  const data = await apiGet<components['schemas']['MemorySource']>(`/memories/${id}/source`)
  return {
    conversationId: data.conversation_id,
    conversationTitle: data.conversation_title,
    conversationDeleted: data.conversation_deleted,
    messageId: data.message_id,
    snippet: data.snippet,
  }
}

// ---- 用户画像（memory/profile 组） ----

/** 用户画像：由记忆自动汇总的 Markdown，可手动修正 */
export interface UserProfile {
  /** Markdown 纯文本；尚无画像时为空串 */
  content: string
  /** auto 自动生成 / manual 用户手动修正（修正后每日整理不覆盖） */
  source: 'auto' | 'manual'
  /** 最近一次模型自动生成时间；从未生成过为 null */
  generatedAt: string | null
  /** 最近一次更新时间；尚无画像记录为 null */
  updatedAt: string | null
}

function mapProfile(dto: UserProfileDto): UserProfile {
  return {
    content: dto.content ?? '',
    source: dto.source,
    generatedAt: dto.generated_at ?? null,
    updatedAt: dto.updated_at ?? null,
  }
}

/** 当前用户的画像（尚无画像时 content 为空串） */
export async function apiGetMemoryProfile(): Promise<UserProfile> {
  return mapProfile(await apiGet<UserProfileDto>('/memory/profile'))
}

/**
 * 手动修正画像（Markdown，≤ 4000 字，允许空串清空内容）；修正后 source=manual，
 * 每日自动整理不再覆盖。超长或命中硬拦截返回 422。
 */
export async function apiUpdateMemoryProfile(content: string): Promise<UserProfile> {
  return mapProfile(await apiPut<UserProfileDto>('/memory/profile', { content }))
}

/**
 * 立即重新生成画像。画像已被手动修改时返回 409/11606，需 force=true 才覆盖；
 * 没有可用的对话模型返回 422/11602。
 */
export async function apiRegenerateMemoryProfile(force = false): Promise<UserProfile> {
  const dto = await apiPost<UserProfileDto>('/memory/profile/regenerate', { force })
  return mapProfile(dto)
}
