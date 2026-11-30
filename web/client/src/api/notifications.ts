/**
 * 站内通知接口（notifications 组，N7 / T1）。
 *
 * 通知类型是开放字符串（reminder_due / budget_alert / automation_finished /
 * subagent_report / system …），未知类型按通用样式展示；附加数据 data 原样透传。
 * 列表响应里的 unread_count 是该用户的全部未读数（不受筛选与翻页影响）。
 */
import { apiDelete, apiGet, apiPatch, apiPost } from './client'
import type { components } from './schema'

type NotificationDto = components['schemas']['Notification']

export interface NotificationItem {
  id: string
  type: string
  title: string
  body: string
  /** 附加数据对象；无附加数据为 null */
  data: Record<string, unknown> | null
  /** 已读时间，未读为 null */
  readAt: string | null
  createdAt: string
}

export interface NotificationListQuery {
  /** 只看未读 */
  unreadOnly?: boolean
  page?: number
  pageSize?: number
}

export interface NotificationPage {
  list: NotificationItem[]
  /** 当前筛选条件下的总数 */
  total: number
  page: number
  pageSize: number
  /** 该用户的全部未读数（不受筛选影响），角标口径恒定 */
  unreadCount: number
}

export interface NotificationClearInput {
  /** 只清理这个时刻之前创建的通知；缺省不限时间 */
  before?: string
  /** 只清理已读（缺省 true）；false 且未给 before 时后端拒绝 */
  readOnly?: boolean
}

/** DTO → 客户端模型；sync store 分发 notification.received 时复用同一映射 */
export function mapNotification(dto: NotificationDto): NotificationItem {
  return {
    id: dto.id,
    type: dto.type,
    title: dto.title,
    body: dto.body,
    data: (dto.data as Record<string, unknown> | null) ?? null,
    readAt: dto.read_at ?? null,
    createdAt: dto.created_at,
  }
}

export async function apiListNotifications(
  query: NotificationListQuery = {},
): Promise<NotificationPage> {
  const params = new URLSearchParams()
  if (query.unreadOnly) params.set('unread_only', 'true')
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{
    list: NotificationDto[]
    total: number
    page: number
    page_size: number
    unread_count: number
  }>(`/notifications${qs ? `?${qs}` : ''}`)
  return {
    list: data.list.map(mapNotification),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
    unreadCount: data.unread_count,
  }
}

/** 标记一条为已读（幂等）；已读的通知原样返回，不覆盖已有已读时间 */
export async function apiMarkNotificationRead(id: string): Promise<NotificationItem> {
  return mapNotification(await apiPatch<NotificationDto>(`/notifications/${id}/read`, {}))
}

/** 全部已读（幂等） */
export async function apiMarkAllNotificationsRead(): Promise<void> {
  await apiPost('/notifications/read-all')
}

/** 删除一条通知 */
export async function apiDeleteNotification(id: string): Promise<void> {
  await apiDelete(`/notifications/${id}`)
}

/**
 * 清理旧通知：缺省只清已读、不限时间（未读是待办信号，后端不允许一键清空全部未读）。
 */
export async function apiClearNotifications(input: NotificationClearInput = {}): Promise<void> {
  const body: Record<string, unknown> = {}
  if (input.before !== undefined) body.before = input.before
  if (input.readOnly !== undefined) body.read_only = input.readOnly
  await apiPost('/notifications/clear', Object.keys(body).length ? body : undefined)
}

/**
 * 通知 → 跳转目标；返回 null 表示没有可跳转的落点（留在本页）。
 * 已知约定：到期提醒 data.task_id 指向待办；带会话的通知 data.conversation_id 指向会话。
 */
export function notificationTarget(item: NotificationItem): string | null {
  const taskId = item.data?.task_id
  if (typeof taskId === 'string' && taskId) return '/todos'
  const conversationId = item.data?.conversation_id
  if (typeof conversationId === 'string' && conversationId) return `/c/${conversationId}`
  return null
}
