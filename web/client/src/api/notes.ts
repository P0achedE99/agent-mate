/**
 * 笔记接口（note 组，M4）。
 *
 * 笔记是 Markdown 纯文本，最多 2000 条（422/15001）。来源（source）只在从
 * 对话消息收藏时出现：前端用它渲染「来自对话」链接跳回原对话；手工创建为
 * null 且不可修改。列表与全局搜索按 updated_at 倒序（服务端排序）。
 * from-message 的 excerpt 必须是源消息正文的子串且 ≤ 2000 字（422/15002），
 * 省略时存整条回答。
 */
import { apiDelete, apiGet, apiPatch, apiPost } from './client'
import type { components } from './schema'
import type { Paged } from './auth'

type NoteDto = components['schemas']['Note']
type NoteTagDto = components['schemas']['NoteTag']

export interface NoteSource {
  conversationId: string
  messageId: string
}

export interface NoteItem {
  id: string
  title: string
  /** Markdown 纯文本原样存储 */
  content: string
  tags: string[]
  /** 来源定位；手工创建为 null */
  source: NoteSource | null
  createdAt: string
  updatedAt: string
}

export interface NoteTagItem {
  tag: string
  noteCount: number
}

export interface NoteListQuery {
  /** 精确匹配一个标签（区分大小写）；省略时不过滤 */
  tag?: string
  /** 按标题与正文模糊匹配（后端上限 100 字） */
  q?: string
  page?: number
  pageSize?: number
}

export interface NoteCreateInput {
  title: string
  content: string
  tags?: string[]
}

/** 修改入参：只更新出现的字段；tags 传数组整组替换，省略不变 */
export interface NotePatchInput {
  title?: string
  content?: string
  tags?: string[]
}

export interface NoteFromMessageInput {
  conversationId: string
  /** 必须是该会话里的助手消息 */
  messageId: string
  /** 从消息正文里截取的一段（必须是正文的子串，≤ 2000 字）；省略存整条 */
  excerpt?: string
  title?: string
  tags?: string[]
}

function mapNote(dto: NoteDto): NoteItem {
  return {
    id: dto.id,
    title: dto.title,
    content: dto.content,
    tags: [...(dto.tags ?? [])],
    source: dto.source
      ? { conversationId: dto.source.conversation_id, messageId: dto.source.message_id }
      : null,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

export function buildNoteListQuery(query: NoteListQuery): string {
  const params = new URLSearchParams()
  if (query.tag) params.set('tag', query.tag)
  if (query.q) params.set('q', query.q.slice(0, 100))
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

export async function apiListNotes(query: NoteListQuery = {}): Promise<Paged<NoteItem>> {
  const data = await apiGet<{
    list: NoteDto[]
    total: number
    page: number
    page_size: number
  }>(`/notes${buildNoteListQuery(query)}`)
  return {
    list: data.list.map(mapNote),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiListNoteTags(): Promise<NoteTagItem[]> {
  const data = await apiGet<{ list: NoteTagDto[]; total: number }>('/notes/tags')
  return (Array.isArray(data.list) ? data.list : []).map((dto) => ({
    tag: dto.tag,
    noteCount: dto.note_count,
  }))
}

export async function apiCreateNote(input: NoteCreateInput): Promise<NoteItem> {
  const dto = await apiPost<NoteDto>('/notes', {
    title: input.title,
    content: input.content,
    ...(input.tags !== undefined ? { tags: input.tags } : {}),
  })
  return mapNote(dto)
}

export async function apiUpdateNote(noteId: string, patch: NotePatchInput): Promise<NoteItem> {
  const body: Record<string, unknown> = {}
  if (patch.title !== undefined) body.title = patch.title
  if (patch.content !== undefined) body.content = patch.content
  if (patch.tags !== undefined) body.tags = patch.tags
  return mapNote(await apiPatch<NoteDto>(`/notes/${noteId}`, body))
}

export async function apiDeleteNote(noteId: string): Promise<void> {
  await apiDelete(`/notes/${noteId}`)
}

/**
 * 从对话里的助手消息收藏笔记：excerpt 缺省存整条回答。源消息不合法（不存在
 * / 不是助手消息 / 不是自己的会话）后端按 404/422 拒绝，excerpt 不是子串按
 * 422/15002 拒绝——发送前用 validateNoteExcerpt 先拦一道。
 */
export async function apiCreateNoteFromMessage(input: NoteFromMessageInput): Promise<NoteItem> {
  const dto = await apiPost<NoteDto>('/notes/from-message', {
    conversation_id: input.conversationId,
    message_id: input.messageId,
    ...(input.excerpt !== undefined ? { excerpt: input.excerpt } : {}),
    ...(input.title !== undefined ? { title: input.title } : {}),
    ...(input.tags !== undefined ? { tags: input.tags } : {}),
  })
  return mapNote(dto)
}

/** 每条笔记最多 10 个标签（与后端一致） */
export const NOTE_TAG_MAX_COUNT = 10
/** 每个标签最长 20 字（与后端一致） */
export const NOTE_TAG_MAX_LENGTH = 20
/** from-message 的 excerpt 上限（与后端一致；超出按 422/15000 拒绝） */
export const NOTE_EXCERPT_MAX_LENGTH = 2000

/**
 * 标签输入解析：整段输入按逗号 / 顿号 / 分号 / 换行拆开，逐段去首尾空白、
 * 去重、丢弃空段。不加单段长度与个数上限——那是「确认添加」时的校验职责
 * （addNoteTag），这里只负责把一行输入变成候选标签。
 */

export function parseTagInput(raw: string): string[] {
  const seen = new Set<string>()
  const tags: string[] = []
  for (const part of raw.split(/[,，;；、\n]/)) {
    const tag = part.trim()
    if (!tag || seen.has(tag)) continue
    seen.add(tag)
    tags.push(tag)
  }
  return tags
}

/**
 * 「回车添加」的单标签校验：去首尾空白后判空、判超长、判重复、判个数。
 * 返回 error 键为文案键后缀（notes.tagError.*），ok 时返回去空白后的标签。
 */
export function addNoteTag(
  raw: string,
  existing: string[],
): { ok: true; tag: string } | { ok: false; error: 'empty' | 'tooLong' | 'duplicate' | 'tooMany' } {
  const tag = raw.trim()
  if (!tag) return { ok: false, error: 'empty' }
  if (tag.length > NOTE_TAG_MAX_LENGTH) return { ok: false, error: 'tooLong' }
  if (existing.includes(tag)) return { ok: false, error: 'duplicate' }
  if (existing.length >= NOTE_TAG_MAX_COUNT) return { ok: false, error: 'tooMany' }
  return { ok: true, tag }
}

/**
 * 划选片段的校验与提取（存为笔记用）：选区非空、去首尾空白后不超过 2000 字、
 * 且是消息正文原文的子串才可作为 excerpt；否则回退存整条，reason 说明原因
 * （none 没有选区、tooLong 超长、notSubstring 与正文对不上——Markdown 渲染
 * 后的文本常带不进原文的排版差异）。
 */
export function resolveNoteExcerpt(
  content: string,
  selection: string | null | undefined,
): { mode: 'excerpt'; excerpt: string } | { mode: 'whole'; reason: 'none' | 'tooLong' | 'notSubstring' } {
  const excerpt = (selection ?? '').trim()
  if (!excerpt) return { mode: 'whole', reason: 'none' }
  if (excerpt.length > NOTE_EXCERPT_MAX_LENGTH) return { mode: 'whole', reason: 'tooLong' }
  if (!content.includes(excerpt)) return { mode: 'whole', reason: 'notSubstring' }
  return { mode: 'excerpt', excerpt }
}
