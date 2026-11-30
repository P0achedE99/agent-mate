/**
 * 待办接口（todo 组，H5）。
 *
 * 传输对象转成驼峰客户端模型；due_at / remind_at 是带时区的 ISO-8601，
 * 客户端不换算时区，展示与编辑都交给本地 Date。列表按服务端默认排序
 * （提醒时间升序、无提醒靠后、再按创建时间）。
 */
import { apiDelete, apiGet, apiPatch, apiPost } from './client'
import type { components } from './schema'

type TaskDto = components['schemas']['Task']
type RepeatRuleDto = components['schemas']['RepeatRule']

export type TaskStatus = components['schemas']['Task']['status']
export type TaskDeliveryStatus = components['schemas']['Task']['delivery_status']
export type TaskSource = components['schemas']['Task']['source']
export type RepeatFreq = RepeatRuleDto['freq']

/** 重复提醒规则（与契约 RepeatRule 一致；until 与 count 至多给一个） */
export interface RepeatRule {
  freq: RepeatFreq
  interval: number
  until?: string
  count?: number
}

export interface TaskItem {
  id: string
  title: string
  notes: string
  /** 到期时间；null 表示没有到期时间 */
  dueAt: string | null
  /** 提醒时间；null 表示不提醒 */
  remindAt: string | null
  repeatRule: RepeatRule | null
  status: TaskStatus
  /** none 无提醒时间；failed 且长时间不变化表示已超过自动重试上限 */
  deliveryStatus: TaskDeliveryStatus
  /** 已经成功提醒过几次 */
  deliveredCount: number
  lastDeliveredAt: string | null
  source: TaskSource
  completedAt: string | null
  createdAt: string
  updatedAt: string
}

export interface TaskListQuery {
  /** 按状态过滤，缺省 pending；all 表示全部 */
  status?: TaskStatus | 'all'
  /** 模糊匹配标题与备注 */
  q?: string
  /** 到期时间下界（带时区 ISO-8601） */
  from?: string
  /** 到期时间上界（带时区 ISO-8601） */
  to?: string
  page?: number
  pageSize?: number
}

export interface Paged<T> {
  list: T[]
  total: number
  page: number
  pageSize: number
}

/** 创建入参（remindAt 省略时后端取 due_at；显式 null 表示不提醒） */
export interface TaskCreateInput {
  title: string
  notes?: string
  dueAt?: string | null
  remindAt?: string | null
  repeatRule?: RepeatRule | null
}

/** 修改入参：全部字段可选，至少提供一个；显式 null 表示清除 */
export interface TaskUpdateInput {
  title?: string
  notes?: string | null
  dueAt?: string | null
  remindAt?: string | null
  repeatRule?: RepeatRule | null
}

/** 一句话解析结果：一份合法的创建入参（未落库），缺标题或时间为 null */
export interface TaskParseResult {
  title: string | null
  notes?: string
  dueAt?: string | null
  remindAt?: string | null
  repeatRule?: RepeatRule | null
}

function mapRepeatRule(dto: RepeatRuleDto | null): RepeatRule | null {
  if (!dto) return null
  return {
    freq: dto.freq,
    interval: dto.interval ?? 1,
    ...(dto.until !== undefined ? { until: dto.until } : {}),
    ...(dto.count !== undefined ? { count: dto.count } : {}),
  }
}

function mapTask(dto: TaskDto): TaskItem {
  return {
    id: dto.id,
    title: dto.title,
    notes: dto.notes,
    dueAt: dto.due_at ?? null,
    remindAt: dto.remind_at ?? null,
    repeatRule: mapRepeatRule(dto.repeat_rule),
    status: dto.status,
    deliveryStatus: dto.delivery_status,
    deliveredCount: dto.delivered_count,
    lastDeliveredAt: dto.last_delivered_at ?? null,
    source: dto.source,
    completedAt: dto.completed_at ?? null,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

function repeatRuleToDto(rule: RepeatRule | null | undefined): RepeatRuleDto | null | undefined {
  if (rule === undefined) return undefined
  if (rule === null) return null
  return {
    freq: rule.freq,
    interval: rule.interval,
    ...(rule.until !== undefined ? { until: rule.until } : {}),
    ...(rule.count !== undefined ? { count: rule.count } : {}),
  }
}

function taskToDto(input: TaskCreateInput) {
  return {
    title: input.title,
    ...(input.notes !== undefined ? { notes: input.notes } : {}),
    ...(input.dueAt !== undefined ? { due_at: input.dueAt } : {}),
    ...(input.remindAt !== undefined ? { remind_at: input.remindAt } : {}),
    ...(input.repeatRule !== undefined
      ? { repeat_rule: repeatRuleToDto(input.repeatRule) }
      : {}),
  }
}

export async function apiListTasks(query: TaskListQuery = {}): Promise<Paged<TaskItem>> {
  const params = new URLSearchParams()
  if (query.status) params.set('status', query.status)
  if (query.q) params.set('q', query.q)
  if (query.from) params.set('from', query.from)
  if (query.to) params.set('to', query.to)
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{ list: TaskDto[]; total: number; page: number; page_size: number }>(
    `/tasks${qs ? `?${qs}` : ''}`,
  )
  return {
    list: data.list.map(mapTask),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiCreateTask(input: TaskCreateInput): Promise<TaskItem> {
  return mapTask(await apiPost<TaskDto>('/tasks', taskToDto(input)))
}

export async function apiGetTask(taskId: string): Promise<TaskItem> {
  return mapTask(await apiGet<TaskDto>(`/tasks/${taskId}`))
}

/** 至少提供一个字段由调用方保证（空 patch 后端会 422） */
export async function apiUpdateTask(taskId: string, patch: TaskUpdateInput): Promise<TaskItem> {
  const body: Record<string, unknown> = {}
  if (patch.title !== undefined) body.title = patch.title
  if (patch.notes !== undefined) body.notes = patch.notes
  if (patch.dueAt !== undefined) body.due_at = patch.dueAt
  if (patch.remindAt !== undefined) body.remind_at = patch.remindAt
  if (patch.repeatRule !== undefined) body.repeat_rule = repeatRuleToDto(patch.repeatRule)
  return mapTask(await apiPatch<TaskDto>(`/tasks/${taskId}`, body))
}

export async function apiDeleteTask(taskId: string): Promise<void> {
  await apiDelete(`/tasks/${taskId}`)
}

/** 完成任务（幂等）；完成后不再投递提醒 */
export async function apiCompleteTask(taskId: string): Promise<TaskItem> {
  return mapTask(await apiPost<TaskDto>(`/tasks/${taskId}/complete`))
}

/** 重新打开任务（done/cancelled → pending）；提醒时间在过去时会补发提醒 */
export async function apiReopenTask(taskId: string): Promise<TaskItem> {
  return mapTask(await apiPost<TaskDto>(`/tasks/${taskId}/reopen`))
}

/** 推迟提醒：1-10080 分钟（最长 7 天）；没有提醒时间的任务后端会 422 */
export async function apiSnoozeTask(taskId: string, minutes: number): Promise<TaskItem> {
  return mapTask(await apiPost<TaskDto>(`/tasks/${taskId}/snooze`, { minutes }))
}

/** 一句话解析（不落库）；解析不出标题或时间时对应字段为 null */
export async function apiParseTask(text: string): Promise<TaskParseResult> {
  const dto = await apiPost<components['schemas']['TaskCreateRequest']>('/tasks/parse', { text })
  return {
    title: dto.title ?? null,
    ...(dto.notes !== undefined ? { notes: dto.notes } : {}),
    ...(dto.due_at !== undefined ? { dueAt: dto.due_at ?? null } : {}),
    ...(dto.remind_at !== undefined ? { remindAt: dto.remind_at ?? null } : {}),
    ...(dto.repeat_rule !== undefined
      ? { repeatRule: mapRepeatRule(dto.repeat_rule ?? null) ?? undefined }
      : {}),
  }
}
