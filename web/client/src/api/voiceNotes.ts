/**
 * 口述速记接口（voice-notes 组，V1–V3 + 会议纪要）。
 *
 * 传输对象转成驼峰客户端模型；创建接口 202 受理，转写由 Worker 异步完成。
 * audio_urls 是按段顺序的预签名回听地址（约 10 分钟有效期），生成失败的段为 null。
 * 会议纪要（minutes）走对话模型，逐条结果在 results 里给 ok 与 reason。
 */
import { ApiError, apiDelete, apiGet, apiPatch, apiPost, apiPut } from './client'
import type { components } from './schema'

type VoiceNoteDto = components['schemas']['VoiceNote']

export type VoiceNoteStatus = components['schemas']['VoiceNoteStatus']
export type VoiceNoteSource = components['schemas']['VoiceNoteSource']
export type VoiceNoteRefineStatus = components['schemas']['VoiceNoteRefineStatus']
export type VoiceNoteMinutes = components['schemas']['VoiceNoteMinutes']
export type VoiceNoteMinutesActionItem = components['schemas']['VoiceNoteMinutesActionItem']
export type VoiceNoteMinutesTodoItemResult = components['schemas']['VoiceNoteMinutesTodoItemResult']

export interface VoiceNoteItem {
  id: string
  title: string
  status: VoiceNoteStatus
  /** 来源：audio 录音转写，text 直接粘贴的文字速记；旧快照缺省按 audio */
  source: VoiceNoteSource
  /** 转写失败的中文原因；成功或处理中为 null */
  errorMessage: string | null
  segmentCount: number
  /** 各段时长之和（毫秒） */
  durationMs: number
  /** 转写全文，段与段之间用换行拼接；未就绪时为空串 */
  text: string
  refinedText: string | null
  refineStatus: VoiceNoteRefineStatus
  refineInstruction: string | null
  tags: string[]
  /** 按段顺序的预签名回听地址（带有效期）；生成失败的段为 null */
  audioUrls: (string | null)[]
  /** 是否已有会议纪要 */
  hasMinutes: boolean
  createdAt: string
  updatedAt: string
  transcribedAt: string | null
}

export interface VoiceNoteListQuery {
  /** 按标题与转写文字模糊搜索 */
  q?: string
  /** 按标签精确过滤（匹配其中一个） */
  tag?: string
  status?: VoiceNoteStatus
  page?: number
  pageSize?: number
}

export interface Paged<T> {
  list: T[]
  total: number
  page: number
  pageSize: number
}

/** 一段录音的提交信息：文件 ID 来自 POST /files（purpose=audio） */
export interface VoiceNoteSegmentInput {
  fileId: string
  /** 本段时长（毫秒），客户端上报 */
  durationMs?: number
}

export interface VoiceNoteCreateInput {
  segments: VoiceNoteSegmentInput[]
  /** 省略时后端默认取当天日期加当天序号 */
  title?: string
  tags?: string[]
}

export interface VoiceNoteUpdateInput {
  title?: string
  /** 用户修正后的转写全文（最多 10 万字）；只在就绪时允许修改 */
  text?: string
  /** 整组替换的新标签 */
  tags?: string[]
}

function mapVoiceNote(dto: VoiceNoteDto): VoiceNoteItem {
  return {
    id: dto.id,
    title: dto.title,
    status: dto.status,
    // 旧响应可能缺 source：按录音速记处理（缺省即历史行为）
    source: dto.source ?? 'audio',
    errorMessage: dto.error_message ?? null,
    segmentCount: dto.segment_count,
    durationMs: Number(dto.duration_ms),
    text: dto.text,
    refinedText: dto.refined_text ?? null,
    refineStatus: dto.refine_status,
    refineInstruction: dto.refine_instruction ?? null,
    tags: [...dto.tags],
    audioUrls: [...(dto.audio_urls ?? [])],
    hasMinutes: dto.has_minutes ?? false,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
    transcribedAt: dto.transcribed_at ?? null,
  }
}

export async function apiListVoiceNotes(query: VoiceNoteListQuery = {}): Promise<Paged<VoiceNoteItem>> {
  const params = new URLSearchParams()
  if (query.q) params.set('q', query.q)
  if (query.tag) params.set('tag', query.tag)
  if (query.status) params.set('status', query.status)
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{ list: VoiceNoteDto[]; total: number; page: number; page_size: number }>(
    `/voice-notes${qs ? `?${qs}` : ''}`,
  )
  return {
    list: data.list.map(mapVoiceNote),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

/** 创建速记（202 受理）：返回 status=pending 的速记，转写异步进行 */
export async function apiCreateVoiceNote(input: VoiceNoteCreateInput): Promise<VoiceNoteItem> {
  const dto = await apiPost<VoiceNoteDto>('/voice-notes', {
    segments: input.segments.map((segment) => ({
      file_id: segment.fileId,
      ...(segment.durationMs !== undefined ? { duration_ms: segment.durationMs } : {}),
    })),
    ...(input.title !== undefined ? { title: input.title } : {}),
    ...(input.tags !== undefined ? { tags: input.tags } : {}),
  })
  return mapVoiceNote(dto)
}

export async function apiGetVoiceNote(noteId: string): Promise<VoiceNoteItem> {
  return mapVoiceNote(await apiGet<VoiceNoteDto>(`/voice-notes/${noteId}`))
}

/** 文字速记的提交入参：正文必填（1–4000 字），标题与标签可选 */
export interface VoiceNoteTextCreateInput {
  /** 省略时后端默认取当天日期加当天序号 */
  title?: string
  text: string
  tags?: string[]
}

/**
 * 以一段文字创建速记（201，同步完成）：无录音段，返回即 status=ready，
 * 正文就是转写全文；正文为空或超 4000 字返回 422/13307。
 */
export async function apiCreateVoiceNoteFromText(
  input: VoiceNoteTextCreateInput,
): Promise<VoiceNoteItem> {
  const dto = await apiPost<VoiceNoteDto>('/voice-notes/from-text', {
    text: input.text,
    ...(input.title !== undefined ? { title: input.title } : {}),
    ...(input.tags !== undefined ? { tags: input.tags } : {}),
  })
  return mapVoiceNote(dto)
}

export async function apiUpdateVoiceNote(
  noteId: string,
  patch: VoiceNoteUpdateInput,
): Promise<VoiceNoteItem> {
  const dto = await apiPatch<VoiceNoteDto>(`/voice-notes/${noteId}`, patch as Record<string, unknown>)
  return mapVoiceNote(dto)
}

export async function apiDeleteVoiceNote(noteId: string): Promise<void> {
  await apiDelete(`/voice-notes/${noteId}`)
}

/** 失败重试（202 受理）：从未完成的段续传转写 */
export async function apiRetryVoiceNote(noteId: string): Promise<VoiceNoteItem> {
  return mapVoiceNote(await apiPost<VoiceNoteDto>(`/voice-notes/${noteId}/retry`))
}

/**
 * 交给助手整理（202 受理）：instruction 省略或为空时用默认要求。
 * 请求体可整体省略，这里仅在提供了非空指令时才带字段。
 */
export async function apiRefineVoiceNote(
  noteId: string,
  instruction?: string,
): Promise<VoiceNoteItem> {
  const trimmed = instruction?.trim()
  return mapVoiceNote(
    await apiPost<VoiceNoteDto>(
      `/voice-notes/${noteId}/refine`,
      trimmed ? { instruction: trimmed } : undefined,
    ),
  )
}

// ---- 会议纪要 ----

/** 没有纪要（404/13311）时返回 null；其余错误原样抛出 */
export async function apiGetVoiceNoteMinutes(noteId: string): Promise<VoiceNoteMinutes | null> {
  try {
    return await apiGet<VoiceNoteMinutes>(`/voice-notes/${noteId}/minutes`)
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null
    throw e
  }
}

/** 生成（同步，可能要几十秒）；重新生成会覆盖已编辑的内容 */
export async function apiGenerateVoiceNoteMinutes(noteId: string): Promise<VoiceNoteMinutes> {
  const data = await apiPost<components['schemas']['VoiceNoteMinutesGenerateData']>(
    `/voice-notes/${noteId}/minutes/generate`,
  )
  return data.minutes
}

/** 整份提交（整体替换）；待办事项的 id / todo_id 原样回传 */
export async function apiUpdateVoiceNoteMinutes(
  noteId: string,
  body: components['schemas']['VoiceNoteMinutesUpdateRequest'],
): Promise<VoiceNoteMinutes> {
  return apiPut<VoiceNoteMinutes>(`/voice-notes/${noteId}/minutes`, body)
}

export interface VoiceNoteMinutesTodosResult {
  /** 逐条结果（部分失败仍是 200；已创建的不回滚） */
  results: VoiceNoteMinutesTodoItemResult[]
  /** 纪要的最新状态（todo_id 已回写） */
  minutes: VoiceNoteMinutes
}

/** 把纪要待办事项建成待办：itemIds 省略（或空数组）= 全部还没建成待办的事项 */
export async function apiCreateVoiceNoteMinutesTodos(
  noteId: string,
  itemIds?: string[],
): Promise<VoiceNoteMinutesTodosResult> {
  const body = itemIds && itemIds.length > 0 ? { item_ids: itemIds } : undefined
  const data = await apiPost<components['schemas']['VoiceNoteMinutesTodosData']>(
    `/voice-notes/${noteId}/minutes/todos`,
    body,
  )
  return { results: data.results ?? [], minutes: data.minutes }
}

/** 删除纪要；删除后可重新生成 */
export async function apiDeleteVoiceNoteMinutes(noteId: string): Promise<void> {
  await apiDelete(`/voice-notes/${noteId}/minutes`)
}
