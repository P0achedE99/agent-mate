/**
 * 统一收件箱接口（inbox 组，M4）。
 *
 * 收件箱是站内通知的「待办视图」：按 kind 分类（reminder/confirm/automation/
 * feed/notice），state 三态（open 未处理未归档、resolved 已处理未归档、
 * archived 已归档）。排序服务端已定（未处理的待确认与提醒置顶），客户端不再排。
 * 动作（act）按通知 type 分发：只有提醒（complete/snooze）在网页端直接可操作，
 * 待确认的批准/驳回要回对话里做（后端 409/13905），前端不给入口。
 *
 * unread 口径说明：列表的 unread_count 是全部未读（含已归档，与 /notifications
 * 一致）；summary 的 unread 是收件箱内（未归档）未读——角标统一用 summary。
 */
import { apiGet, apiPost } from './client'
import type { components } from './schema'
import type { Paged } from './auth'

type InboxItemDto = components['schemas']['InboxItem']
type InboxSummaryDto = components['schemas']['InboxSummary']

export type InboxKind = components['schemas']['InboxItem']['kind']
export type InboxState = components['schemas']['InboxItem']['state']
export type InboxResolution = NonNullable<components['schemas']['InboxItem']['resolution']>
export type InboxAction = components['schemas']['InboxActRequest']['action']

export interface InboxItem {
  id: string
  /** 原始通知类型（开放字符串，如 reminder_due） */
  type: string
  kind: InboxKind
  state: InboxState
  /** 处理结论；未处理为 null */
  resolution: InboxResolution | null
  title: string
  body: string
  /** 附加数据对象（原样透传）；无附加数据为 null */
  data: Record<string, unknown> | null
  /** 已读时间，未读为 null */
  readAt: string | null
  /** 处理时间，未处理为 null */
  resolvedAt: string | null
  createdAt: string
  /** 当前可执行的动作清单；已处理的为空 */
  actions: InboxAction[]
}

export interface InboxSummary {
  /** 收件箱内（未归档）未读条数；侧栏与铃铛角标的口径 */
  unread: number
  /** 未处理且未归档的条数 */
  openTotal: number
  openConfirms: number
  openReminders: number
  /** 未归档通知按分类的条数（含已处理）；没有通知的分类不出现 */
  byKind: Record<string, number>
}

export interface InboxListQuery {
  kind?: InboxKind
  /** 缺省不限状态（含已归档）；页面固定三选一 */
  state?: InboxState
  /** 按原始通知类型过滤（如 reminder_due），与 kind 可同时给 */
  type?: string
  page?: number
  pageSize?: number
}

/** 批量归档入参：全部字段可选，整体省略表示不限筛选 */
export interface InboxArchiveAllInput {
  kind?: InboxKind | null
  state?: InboxState | null
  type?: string | null
}

export interface InboxActInput {
  action: InboxAction
  /** 推迟的分钟数，仅 snooze 用；缺省 60，最大 1440 */
  snoozeMinutes?: number
}

function mapItem(dto: InboxItemDto): InboxItem {
  return {
    id: dto.id,
    type: dto.type,
    kind: dto.kind,
    state: dto.state,
    resolution: dto.resolution ?? null,
    title: dto.title,
    body: dto.body,
    data: (dto.data as Record<string, unknown> | null) ?? null,
    readAt: dto.read_at ?? null,
    resolvedAt: dto.resolved_at ?? null,
    createdAt: dto.created_at,
    actions: [...(dto.actions ?? [])],
  }
}

function mapSummary(dto: InboxSummaryDto): InboxSummary {
  return {
    unread: dto.unread,
    openTotal: dto.open_total,
    openConfirms: dto.open_confirms,
    openReminders: dto.open_reminders,
    byKind: { ...dto.by_kind },
  }
}

export function buildInboxListQuery(query: InboxListQuery): string {
  const params = new URLSearchParams()
  if (query.kind) params.set('kind', query.kind)
  if (query.state) params.set('state', query.state)
  if (query.type) params.set('type', query.type)
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

export async function apiListInbox(query: InboxListQuery = {}): Promise<Paged<InboxItem>> {
  const data = await apiGet<{
    list: InboxItemDto[]
    total: number
    page: number
    page_size: number
    unread_count: number
  }>(`/inbox${buildInboxListQuery(query)}`)
  return {
    list: data.list.map(mapItem),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiGetInboxSummary(): Promise<InboxSummary> {
  return mapSummary(await apiGet<InboxSummaryDto>('/inbox/summary'))
}

/** 标记一条为已读（幂等） */
export async function apiMarkInboxRead(id: string): Promise<InboxItem> {
  return mapItem(await apiPost<InboxItemDto>(`/inbox/${id}/read`))
}

/** 全部已读（幂等） */
export async function apiMarkAllInboxRead(): Promise<void> {
  await apiPost('/inbox/read-all')
}

/** 归档一条（未处理的提醒与待确认不会被归档，后端保持原状） */
export async function apiArchiveInboxItem(id: string): Promise<InboxItem> {
  return mapItem(await apiPost<InboxItemDto>(`/inbox/${id}/archive`))
}

/** 从归档移回收件箱 */
export async function apiRestoreInboxItem(id: string): Promise<InboxItem> {
  return mapItem(await apiPost<InboxItemDto>(`/inbox/${id}/restore`))
}

/**
 * 批量归档：入参整体省略或空对象表示不限筛选（后端跳过未处理的提醒与待确认）。
 * 返回本次归档的条数。
 */
export async function apiArchiveAllInbox(input: InboxArchiveAllInput = {}): Promise<number> {
  const data = await apiPost<{ archived_count: number }>(
    '/inbox/archive-all',
    buildArchiveAllBody(input),
  )
  return data.archived_count
}

/**
 * 执行动作：提醒 complete / snooze（snoozeMinutes 缺省 60）；approve / reject
 * 属对话通道、网页端未接线（后端 409/13905），仅供类型完整。
 */
export async function apiActOnInboxItem(id: string, input: InboxActInput): Promise<InboxItem> {
  return mapItem(
    await apiPost<InboxItemDto>(`/inbox/${id}/act`, {
      action: input.action,
      ...(input.snoozeMinutes !== undefined ? { snooze_minutes: input.snoozeMinutes } : {}),
    }),
  )
}

/**
 * 收件箱项 → 跳转目标；返回 null 表示留在本页。
 * 优先 data.conversation_id（有会话上下文的通知回到原对话）；否则提醒 → 待办
 * 页、自动化 → 自动化页；动态与通用通知没有独立页面，不跳。
 */
export function inboxItemTarget(item: InboxItem): string | null {
  const conversationId = item.data?.conversation_id
  if (typeof conversationId === 'string' && conversationId) return `/c/${conversationId}`
  if (item.kind === 'reminder') return '/todos'
  if (item.kind === 'automation') return '/automations'
  return null
}

/**
 * 批量归档的请求体构造：只携带明确给出的筛选项（省略的维度不传，语义是
 * 「不限」），三个维度都没给时是空对象——契约允许整体省略。
 */
export function buildArchiveAllBody(input: InboxArchiveAllInput): Record<string, unknown> {
  const body: Record<string, unknown> = {}
  if (input.kind !== undefined) body.kind = input.kind
  if (input.state !== undefined) body.state = input.state
  if (input.type !== undefined) body.type = input.type
  return body
}

/** 页签分类的固定展示顺序（notice 不设独立页签，落在「全部」里） */
export const INBOX_TAB_KINDS: InboxKind[] = ['reminder', 'confirm', 'automation', 'feed']

export interface InboxTab {
  /** 页签对应的列表筛选；'all' 表示不按分类过滤 */
  kind: InboxKind | 'all'
  /** 该分类未归档条数（含已处理）；「全部」是各分类之和 */
  count: number
}

/**
 * 分类计数 → 页签列表：摘要的 by_kind 只含「有通知的分类」，缺的分类补 0；
 * 「全部」的计数是各分类之和（by_kind 就是未归档的全集，notice 也在其中）。
 */
export function inboxTabs(summary: Pick<InboxSummary, 'byKind'>): InboxTab[] {
  const byKind = summary.byKind ?? {}
  let all = 0
  for (const count of Object.values(byKind)) all += count
  return [
    { kind: 'all', count: all },
    ...INBOX_TAB_KINDS.map((kind) => ({ kind, count: byKind[kind] ?? 0 })),
  ]
}
